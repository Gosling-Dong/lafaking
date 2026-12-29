// routines.go wires P1 capabilities into the server: per-bot execution leases
// (P1-2), scheduled routines (P1-3) and structured deliveries (P1-4).
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Gosling-Dong/lafaking/internal/deliver"
	"github.com/Gosling-Dong/lafaking/internal/lease"
	"github.com/Gosling-Dong/lafaking/internal/routine"
)

// ---------- run agent core (shared by HTTP runs and routine executor) ----------

// errBotBusy maps to 409; wraps lease.ErrBusy.
var errBotBusy = errors.New("bot busy: another run holds the execution lease")

// runAgent executes one agent run for a bot, guarded by the per-bot lease,
// and books a delivery card entry for the outcome.
func (s *Server) runAgent(spaceID, botID, input, source string) (*RunRecord, error) {
	bot, err := s.store.GetBot(spaceID, botID)
	if err != nil {
		return nil, err
	}

	run := s.newRun(spaceID, botID, input)
	run.Source = source
	metrics.RunsTotal.Add(1)

	// P1-2: per-bot exclusive execution lease (同一 bot 串行执行)
	if err := s.leases.AcquireForRun(context.Background(), botID, run.ID); err != nil {
		if errors.Is(err, lease.ErrBusy) {
			metrics.LeaseBusyTotal.Add(1)
			holder, _ := s.leases.BusyHolder(context.Background(), botID)
			return run, fmt.Errorf("%w (holder=%s)", errBotBusy, holder)
		}
		return run, err
	}
	defer func() { _ = s.leases.ReleaseAfterRun(context.Background(), botID, run.ID) }()

	loop := s.buildLoop(spaceID, bot, run.ID)
	pre := s.preToolHook(spaceID, bot, run.ID)
	ctx, cancel := context.WithTimeout(context.Background(), loop.Budget.MaxWall+30*time.Second)
	defer cancel()

	res, runErr := loop.Run(ctx, pre, input)
	run.Steps = res.Steps
	run.Output = res.Output
	run.StopReason = res.StopReason
	run.Usage = res.Usage
	run.CostUSD = res.CostUSD
	if runErr != nil {
		metrics.RunsFailed.Add(1)
	}
	if res.StopReason == "budget" {
		metrics.RunsBudgetStopped.Add(1)
	}
	s.mu.Lock()
	s.runs[run.ID] = run
	s.mu.Unlock()

	// P1-4: 巡检卡登记（成功/失败都记录，形成证据链）
	status := "ok"
	if runErr != nil {
		status = "failed"
	}
	item := deliver.CardItem{
		RunID: run.ID, Title: firstLine(input), Status: status,
		Detail: previewJSON(map[string]any{"stopReason": res.StopReason, "error": errString(runErr)}),
		At:     time.Now().UTC(), Source: source,
	}
	// routine 执行产出 Page 文档（Markdown→HTML）
	if strings.HasPrefix(source, "routine:") && res.Output != "" {
		page, perr := s.deliveries.SavePage(spaceID, botID, firstLine(input)+" · "+run.ID, res.Output)
		if perr == nil {
			item.PageID = page.ID
		}
	}
	_, _ = s.deliveries.AppendCard(spaceID, botID, item)

	// P3-3: run 记录持久化（PG 配置时；失败不影响响应）
	if s.records != nil {
		ctxSave, cancelSave := context.WithTimeout(context.Background(), 10*time.Second)
		if err := s.records.Save(ctxSave, "run", run.ID, spaceID, botID, run); err != nil {
			log.Printf("[lafakingd] run %s persist failed: %v", run.ID, err)
		}
		cancelSave()
	}

	return run, runErr
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 60 {
		s = s[:60] + "…"
	}
	return s
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// ---------- routine executor + scheduler ----------

// routineExecutor runs a routine occurrence through the full agent loop.
func (s *Server) routineExecutor(ctx context.Context, r routine.Routine) error {
	metrics.RoutineFires.Add(1)
	rec, err := s.runAgent(r.SpaceID, r.BotID, r.Prompt, "routine:"+r.ID)
	if err != nil {
		metrics.RoutineFailures.Add(1)
		return err
	}
	if rec.StopReason == "budget" {
		metrics.RoutineFailures.Add(1)
		return fmt.Errorf("run %s stopped by budget: %s", rec.ID, rec.StopReason)
	}
	return nil
}

// StartRoutines launches the scheduler loop (called by lafakingd main).
// P3-1: 持久化（重启恢复）+ 多副本选主（Redis 锁；InMemory 单副本默认当选）。
func (s *Server) StartRoutines(ctx context.Context) {
	s.routines.SetLeaderElector(routine.NewLeaseElector(
		leaseElectorStore(s), "leader-"+s.instanceID, 30*time.Second))
	s.routines.Start(ctx, s.routineTick)
}

// leaseElectorStore picks the elector lock store: same backend as run leases
// (Redis when configured) so multi-replica election is truly distributed.
func leaseElectorStore(s *Server) routine.LockStore {
	if s.cfg.RedisAddr != "" {
		return lease.NewRedisStore(s.cfg.RedisAddr)
	}
	return lease.NewInMemoryStore()
}

// loadRoutines restores persisted routines at startup (best-effort).
func (s *Server) loadRoutines() {
	if s.cfg.DataRoot == "" {
		return
	}
	st := routine.NewFileStore(filepath.Join(s.cfg.DataRoot, "routines.json"))
	s.routines.AttachPersistence(st)
	loaded, err := st.Load()
	if err != nil {
		log.Printf("[lafakingd] routine store corrupt, starting empty: %v", err)
		return
	}
	if len(loaded) > 0 {
		_ = s.routines.LoadAll(loaded)
		log.Printf("[lafakingd] restored %d routine(s)", len(loaded))
	}
}

// TickInterval reports the scheduler cadence (for startup logs).
func (s *Server) TickInterval() time.Duration { return s.routineTick }

// ---------- API handlers ----------

type routineReq struct {
	BotID      string `json:"botId"`
	Name       string `json:"name"`
	Prompt     string `json:"prompt"`
	Interval   string `json:"interval"`   // Go duration, e.g. "30m"
	QuietStart int    `json:"quietStart"` // 0-23, optional
	QuietEnd   int    `json:"quietEnd"`   // 0-23, optional
	MaxRetries int    `json:"maxRetries"`
	Backoff    string `json:"backoff"` // optional, default 30s
}

func (s *Server) handleCreateRoutine(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	var req routineReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.BotID == "" || req.Prompt == "" {
		s.apiError(w, http.StatusBadRequest, "botId and prompt required")
		return
	}
	if _, err := s.store.GetBot(u.SpaceID, req.BotID); err != nil {
		s.apiError(w, http.StatusForbidden, err.Error())
		return
	}
	iv, err := time.ParseDuration(req.Interval)
	if err != nil || iv <= 0 {
		s.apiError(w, http.StatusBadRequest, "interval must be a positive duration (e.g. \"30m\")")
		return
	}
	if qs, qe := req.QuietStart, req.QuietEnd; qs < 0 || qs > 23 || qe < 0 || qe > 23 {
		s.apiError(w, http.StatusBadRequest, "quiet hours must be 0-23")
		return
	}
	created, err := s.routines.Add(routine.Routine{
		SpaceID: u.SpaceID, BotID: req.BotID, Name: req.Name, Prompt: req.Prompt,
		Interval: iv, QuietStart: req.QuietStart, QuietEnd: req.QuietEnd,
		MaxRetries: req.MaxRetries, Backoff: parseDur(req.Backoff, 30*time.Second),
	})
	if err != nil {
		s.apiError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func parseDur(s string, def time.Duration) time.Duration {
	if s == "" {
		return def
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return def
	}
	return d
}

func (s *Server) handleListRoutines(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	mine := []routine.Routine{}
	for _, rt := range s.routines.List() {
		if rt.SpaceID == u.SpaceID {
			mine = append(mine, rt)
		}
	}
	writeJSON(w, 200, mine)
}

func (s *Server) handleGetCard(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	botID := r.URL.Query().Get("botId")
	if botID == "" {
		s.apiError(w, http.StatusBadRequest, "botId required")
		return
	}
	if _, err := s.store.GetBot(u.SpaceID, botID); err != nil {
		s.apiError(w, http.StatusForbidden, err.Error())
		return
	}
	card, err := s.deliveries.GetCard(u.SpaceID, botID, r.URL.Query().Get("date"))
	if err != nil {
		s.apiError(w, http.StatusNotFound, "card not found")
		return
	}
	writeJSON(w, 200, card)
}

func (s *Server) handleListCardDates(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	botID := r.URL.Query().Get("botId")
	if botID == "" {
		s.apiError(w, http.StatusBadRequest, "botId required")
		return
	}
	if _, err := s.store.GetBot(u.SpaceID, botID); err != nil {
		s.apiError(w, http.StatusForbidden, err.Error())
		return
	}
	dates, err := s.deliveries.ListCardDates(u.SpaceID, botID)
	if err != nil {
		s.apiError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, 200, dates)
}

func (s *Server) handleListPages(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	pages, err := s.deliveries.ListPages(u.SpaceID, r.URL.Query().Get("botId"))
	if err != nil {
		s.apiError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, 200, pages)
}

func (s *Server) handleGetPage(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	p, err := s.deliveries.GetPage(r.PathValue("id"))
	if err != nil {
		s.apiError(w, http.StatusNotFound, "page not found")
		return
	}
	if p.SpaceID != "" && p.SpaceID != u.SpaceID {
		s.apiError(w, http.StatusForbidden, "page belongs to another space")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(p.HTML))
}

// routineTickEnv lets ops tune tick cadence (default 15s).
func envRoutineTick() time.Duration {
	if v := os.Getenv("LAFACING_ROUTINE_TICK_SEC"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return time.Duration(n) * time.Second
		}
	}
	return 15 * time.Second
}
