// Package server assembles the lafakingd HTTP surface: REST API, gateway
// tunnel, approval flow, agent orchestration and the minimal web UI.
package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Gosling-Dong/lafaking/internal/agent"
	"github.com/Gosling-Dong/lafaking/internal/approval"
	"github.com/Gosling-Dong/lafaking/internal/deliver"
	"github.com/Gosling-Dong/lafaking/internal/gateway"
	"github.com/Gosling-Dong/lafaking/internal/lease"
	"github.com/Gosling-Dong/lafaking/internal/memory"
	"github.com/Gosling-Dong/lafaking/internal/protocol"
	"github.com/Gosling-Dong/lafaking/internal/routine"
	"github.com/Gosling-Dong/lafaking/internal/sandbox"
	"github.com/Gosling-Dong/lafaking/internal/storepg"
	"github.com/Gosling-Dong/lafaking/internal/tenant"
	"github.com/Gosling-Dong/lafaking/internal/tools"
)

const DevUserToken = "dev-root"

type Config struct {
	DataRoot string
	// LLM settings: empty => deterministic mock provider.
	OpenAICompatBaseURL string
	OpenAICompatAPIKey  string
	OpenAICompatModel   string
	ApprovalTTL         time.Duration
	// RedisAddr enables the distributed lease store (empty => in-memory).
	RedisAddr string
	// PGDSN enables durable run/approval records in Postgres (empty => memory).
	PGDSN string
}

type RunRecord struct {
	ID         string       `json:"id"`
	SpaceID    string       `json:"spaceId"`
	BotID      string       `json:"botId"`
	Input      string       `json:"input"`
	Output     string       `json:"output,omitempty"`
	StopReason string       `json:"stopReason,omitempty"`
	Source     string       `json:"source,omitempty"` // "run" | "routine:<id>" | "handoff-…"
	Steps      []agent.Step `json:"steps,omitempty"`
	Usage      agent.Usage  `json:"usage"`
	CostUSD    float64      `json:"costUsd"`
	CreatedAt  time.Time    `json:"createdAt"`
}

type Server struct {
	cfg         Config
	store       *tenant.InMemoryStore
	hub         *gateway.Hub
	approvals   *approval.Store
	memory      *memory.Store
	sbxPool     *tools.SandboxPool
	provider    agent.Provider
	leases      *lease.Manager
	deliveries  *deliver.Store
	routines    *routine.Scheduler
	routineTick time.Duration
	instanceID  string
	records     *storepg.RecordStore // nil => in-memory only (PG 未配置)
	mu          sync.Mutex
	runs        map[string]*RunRecord
}

// tokenAdapter adapts tenant.DeviceAuth to gateway.DeviceAuth.
type tokenAdapter struct{ s *tenant.InMemoryStore }

func (a tokenAdapter) LookupDeviceToken(tok string) (gateway.DeviceAuth, error) {
	d, err := a.s.LookupDeviceToken(tok)
	if err != nil {
		return gateway.DeviceAuth{}, err
	}
	return gateway.DeviceAuth{DeviceID: d.DeviceID, SpaceID: d.SpaceID, BotID: d.BotID}, nil
}

func New(cfg Config) *Server {
	if cfg.ApprovalTTL == 0 {
		cfg.ApprovalTTL = 5 * time.Minute
	}
	s := &Server{
		cfg: cfg, store: tenant.NewInMemoryStore(),
		approvals: approval.NewStore(),
		memory:    memory.NewStore(cfg.DataRoot),
		runs:      map[string]*RunRecord{},
	}
	s.hub = gateway.NewHub(tokenAdapter{s.store})
	// per-agent isolated sandbox pool (in-memory provider; Docker adapter via env in deploy)
	s.sbxPool = tools.NewSandboxPool(sandboxProvider())
	s.provider = NewProvider(cfg)
	s.deliveries = deliver.NewStore(cfg.DataRoot)
	if cfg.RedisAddr != "" {
		s.leases = lease.NewManager(lease.NewRedisStore(cfg.RedisAddr), 0)
	} else {
		s.leases = lease.NewManager(lease.NewInMemoryStore(), 0)
	}
	s.routines = routine.NewScheduler(s.routineExecutor, nil)
	s.routineTick = envRoutineTick()
	s.instanceID = newID("i")
	if cfg.PGDSN != "" {
		pool, err := storepg.Open(context.Background(), cfg.PGDSN)
		if err != nil {
			log.Printf("[lafakingd] postgres unavailable, records stay in-memory: %v", err)
		} else {
			s.records = storepg.NewRecordStore(pool)
			log.Printf("[lafakingd] durable records: postgres")
		}
	}
	s.loadRoutines() // P3-1: 持久化挂载 + 启动恢复
	s.bootstrap()
	return s
}

func (s *Server) bootstrap() {
	sp := s.store.CreateSpace("默认空间")
	s.store.CreateUser(sp.ID, DevUserToken, "大汉顶梁柱")
	s.store.CreateBot(sp.ID, "demo", "Demo 伙伴", "你是 lafaking 持久化 AI 伙伴。", "ask")
	s.store.CreateBot(sp.ID, "autopilot", "自动驾驶伙伴", "你是 lafaking 持久化 AI 伙伴（Auto 模式）。", "auto")
}

func newID(prefix string) string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return prefix + "-" + hex.EncodeToString(b)
}

// ---------- auth ----------

func (s *Server) userFrom(r *http.Request) (*tenant.User, error) {
	return s.store.UserByToken(bearerToken(r))
}

func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	if v := r.Header.Get("X-Lafaking-Token"); v != "" {
		return v
	}
	return ""
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) apiError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// ---------- routes ----------

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	mux.HandleFunc("GET /api/v1/bots", s.auth(s.handleListBots))
	mux.HandleFunc("POST /api/v1/runs", s.auth(s.handleRun))
	mux.HandleFunc("GET /api/v1/runs", s.auth(s.handleListRuns))
	mux.HandleFunc("GET /api/v1/runs/{id}", s.auth(s.handleGetRun))
	mux.HandleFunc("GET /api/v1/approvals", s.auth(s.handleListApprovals))
	mux.HandleFunc("POST /api/v1/approvals/{id}/decide", s.auth(s.handleDecide))
	mux.HandleFunc("POST /api/v1/devices", s.auth(s.handleIssueDevice))
	mux.HandleFunc("DELETE /api/v1/devices/{id}", s.auth(s.handleRevokeDevice))
	mux.HandleFunc("GET /api/v1/nodes", s.auth(s.handleNodes))
	mux.HandleFunc("POST /api/v1/routines", s.auth(s.handleCreateRoutine))
	mux.HandleFunc("GET /api/v1/routines", s.auth(s.handleListRoutines))
	mux.HandleFunc("PATCH /api/v1/routines/{id}", s.auth(s.handleUpdateRoutine))
	mux.HandleFunc("DELETE /api/v1/routines/{id}", s.auth(s.handleDeleteRoutine))
	mux.HandleFunc("GET /api/v1/routines/{id}/runs", s.auth(s.handleListRoutineRuns))
	mux.HandleFunc("GET /api/v1/deliveries/cards", s.auth(s.handleGetCard))
	mux.HandleFunc("GET /api/v1/deliveries/cards/dates", s.auth(s.handleListCardDates))
	mux.HandleFunc("GET /api/v1/deliveries/pages", s.auth(s.handleListPages))
	mux.HandleFunc("GET /api/v1/deliveries/pages/{id}", s.auth(s.handleGetPage))
	mux.HandleFunc("GET /api/v1/deliveries/templates", s.auth(s.handleListTemplates))
	mux.HandleFunc("POST /api/v1/deliveries/pages/render", s.auth(s.handleRenderPage))
	mux.HandleFunc("POST /api/v1/handoff", s.auth(s.handleHandoff))
	mux.HandleFunc("GET /metrics", s.handleMetricsView) // Prometheus 文本格式，无鉴权
	mux.Handle("GET /", http.FileServer(http.Dir(webDir())))
	mux.Handle("GET /"+strings.TrimPrefix(protocol.UserDeviceConnectPath, "/"), s.hub.Handler()) // hub auths bearer token itself
	return mux
}

func webDir() string {
	if d := env("LAFACING_WEB_DIR"); d != "" {
		return d
	}
	return "web"
}

// sandboxProvider 按环境选择沙箱后端：
// LAFACING_SANDBOX=docker（可用时）→ 每容器隔离；默认内存沙箱。
func sandboxProvider() sandbox.SandboxProvider {
	if env("LAFACING_SANDBOX") == "docker" && sandbox.DockerAvailable() {
		return sandbox.NewDockerProvider(env("LAFACING_SANDBOX_IMAGE"))
	}
	return sandbox.NewInMemoryProvider()
}

func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, err := s.userFrom(r)
		if err != nil {
			s.apiError(w, http.StatusUnauthorized, "invalid user token")
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), userKey{}, u)))
	}
}

type userKey struct{}

func userOf(r *http.Request) *tenant.User { return r.Context().Value(userKey{}).(*tenant.User) }

// ---------- handlers ----------

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, 200, map[string]any{"status": "ok", "time": time.Now().UTC()})
}

func (s *Server) handleListBots(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.store.ListBots(userOf(r).SpaceID))
}

func (s *Server) handleNodes(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	writeJSON(w, 200, s.store.ListDevices(u.SpaceID))
}

type runReq struct {
	BotID string `json:"botId"`
	Input string `json:"input"`
}

func (s *Server) handleRun(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	var req runReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.BotID == "" || req.Input == "" {
		s.apiError(w, http.StatusBadRequest, "botId and input required")
		return
	}
	if _, err := s.store.GetBot(u.SpaceID, req.BotID); err != nil {
		s.apiError(w, http.StatusForbidden, err.Error())
		return
	}
	run, runErr := s.runAgent(u.SpaceID, req.BotID, req.Input, "run")
	if errors.Is(runErr, errBotBusy) {
		s.apiError(w, http.StatusConflict, runErr.Error())
		return
	}
	status := http.StatusOK
	if runErr != nil {
		status = http.StatusUnprocessableEntity
	}
	writeJSON(w, status, run)
}

func (s *Server) newRun(spaceID, botID, input string) *RunRecord {
	run := &RunRecord{ID: newID("run"), SpaceID: spaceID, BotID: botID, Input: input, CreatedAt: time.Now()}
	s.mu.Lock()
	s.runs[run.ID] = run
	s.mu.Unlock()
	return run
}

func (s *Server) handleGetRun(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	run, ok := s.getRunForUser(u.SpaceID, r.PathValue("id"))
	if !ok {
		s.apiError(w, http.StatusNotFound, "run not found")
		return
	}
	writeJSON(w, 200, run)
}

func (s *Server) handleListRuns(w http.ResponseWriter, r *http.Request) {
	s.handleListRunsImpl(w, r)
}

func (s *Server) handleListApprovals(w http.ResponseWriter, r *http.Request) {
	_ = userOf(r)
	writeJSON(w, 200, s.approvals.Pending())
}

func (s *Server) handleDecide(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	id := r.PathValue("id")
	// 空间归属校验：不能跨空间拍别人的审批单
	if a, err := s.approvals.Get(id); err != nil {
		s.apiError(w, http.StatusNotFound, err.Error())
		return
	} else if a.SpaceID != u.SpaceID {
		s.apiError(w, http.StatusForbidden, "approval belongs to another space")
		return
	}
	var req struct {
		Approve bool `json:"approve"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.apiError(w, http.StatusBadRequest, "approve boolean required")
		return
	}
	st, err := s.approvals.Decide(u.SpaceID, id, req.Approve)
	if err != nil {
		s.apiError(w, http.StatusNotFound, err.Error())
		return
	}
	metrics.ApprovalsDecided.Add(1)
	if a, err := s.approvals.Get(id); err == nil {
		s.persistApproval(a) // P3-3: 审批审计快照
	}
	writeJSON(w, 200, map[string]string{"state": string(st)})
}

type deviceReq struct {
	BotID    string `json:"botId"`
	DeviceID string `json:"deviceId"`
}

func (s *Server) handleIssueDevice(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	var req deviceReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.BotID == "" || req.DeviceID == "" {
		s.apiError(w, http.StatusBadRequest, "botId and deviceId required")
		return
	}
	if _, err := s.store.GetBot(u.SpaceID, req.BotID); err != nil {
		s.apiError(w, http.StatusForbidden, err.Error())
		return
	}
	tok, err := s.store.IssueDeviceToken(u.SpaceID, req.DeviceID, req.BotID)
	if err != nil {
		s.apiError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	writeJSON(w, 200, map[string]string{"token": tok, "deviceTokenPrefix": "msn_dev_ (stored hashed)"})
}

func (s *Server) handleRevokeDevice(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	deviceID := r.PathValue("id")
	d, err := s.store.GetDevice(u.SpaceID, deviceID)
	if err != nil {
		s.apiError(w, http.StatusForbidden, err.Error())
		return
	}
	if _, err := s.store.RevokeDevice(u.SpaceID, deviceID); err != nil {
		s.apiError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	_ = s.hub.Revoke(d.DeviceID, protocol.RevokeTokenRevoked) // 5s kill requirement
	writeJSON(w, 200, map[string]string{"revoked": deviceID})
}

// ---------- orchestration glue ----------

func (s *Server) buildLoop(spaceID string, bot *tenant.Bot, runID string) *agent.Loop {
	toolSet := []agent.Tool{
		&tools.MemoryReadTool{Store: s.memory, BotID: bot.ID},
		&tools.MemoryWriteTool{Store: s.memory, BotID: bot.ID},
		&tools.SandboxExecuteTool{Pool: s.sbxPool, BotID: bot.ID},
	}
	// paired node tools: first live device bound to this bot
	for _, d := range s.store.ListDevicesByBot(spaceID, bot.ID) {
		if s.hub.Get(d.DeviceID) != nil {
			toolSet = append(toolSet, tools.NodeTools(s.hub, d.DeviceID)...)
			break
		}
	}
	return agent.NewLoop(s.provider, toolSet,
		agent.WithSystem(bot.SystemPrompt+"\n\n可用工具：\n"+toolCatalog(toolSet)),
	)
}

func toolCatalog(ts []agent.Tool) string {
	l := agent.NewLoop(nil, ts)
	return l.ToolCatalog()
}

// preToolHook implements Ask/Auto/Never.
func (s *Server) preToolHook(spaceID string, bot *tenant.Bot, runID string) agent.PreToolHook {
	return func(ctx context.Context, call agent.ToolCall) (string, error) {
		tool, ok := s.lookupTool(spaceID, bot.ID, call.Name)
		if !ok || !tool.Dangerous() {
			return "", nil // Auto: read-only & on-task proceeds
		}
		switch bot.ApprovalMode {
		case "auto":
			return "", nil
		case "never":
			return "", fmt.Errorf("denied by policy: Never mode blocks %s", call.Name)
		default: // ask
			summary := call.Name + " " + previewJSON(call.Args)
			a := s.approvals.Create(spaceID, bot.ID, runID, bot.Name, summary, previewJSON(call.Args), s.cfg.ApprovalTTL)
			metrics.ApprovalsCreated.Add(1)
			// push approval card to any paired node UI (gadget state)
			for _, d := range s.store.ListDevicesByBot(spaceID, bot.ID) {
				_ = s.hub.CompanionState(d.DeviceID, protocol.StateApprovalPending, &protocol.GadgetApprovalPrompt{
					ApprovalID: a.ID, BotName: bot.Name, Summary: summary,
					CommandPreview: previewJSON(call.Args), ExpiresAtISO: a.ExpiresAt.UTC().Format(time.RFC3339),
				})
			}
			wctx, cancel := context.WithTimeout(ctx, s.cfg.ApprovalTTL)
			defer cancel()
			st, err := s.approvals.Wait(wctx, a.ID)
			if err != nil {
				return a.ID, fmt.Errorf("approval %s: %w", a.ID, err)
			}
			if st != approval.Approved {
				return a.ID, fmt.Errorf("approval %s %s by human", a.ID, st)
			}
			return a.ID, nil
		}
	}
}

func (s *Server) lookupTool(spaceID, botID, name string) (agent.Tool, bool) {
	l := s.buildLoop(spaceID, &tenant.Bot{ID: botID}, "lookup")
	t, ok := l.Tools[name]
	return t, ok
}

func previewJSON(v any) string {
	b, _ := json.Marshal(v)
	s := string(b)
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}
