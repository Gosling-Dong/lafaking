// runs_api.go — run 历史查询（PG 持久化时重启后仍可查；无 PG 时内存兜底）。
package server

import (
	"context"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/Gosling-Dong/lafaking/internal/approval"
)

// handleListRuns: GET /api/v1/runs?limit=50 — 按空间（RLS/内存过滤）返回 run 元数据，
// PG 模式下附带完整 payload。
func (s *Server) handleListRunsImpl(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))

	// 无 PG：返回内存中的本空间 runs
	if s.records == nil {
		out := []*RunRecord{}
		s.mu.Lock()
		for _, run := range s.runs {
			if run.SpaceID == u.SpaceID {
				out = append(out, run)
			}
		}
		s.mu.Unlock()
		// 截断
		if limit > 0 && len(out) > limit {
			out = out[:limit]
		}
		writeJSON(w, 200, out)
		return
	}

	metas, err := s.records.List(context.Background(), u.SpaceID, "run", limit)
	if err != nil {
		s.apiError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := []map[string]any{}
	for _, m := range metas {
		var run RunRecord
		found, err := s.records.Get(context.Background(), u.SpaceID, "run", m.ID, &run)
		if err != nil || !found {
			continue
		}
		out = append(out, map[string]any{
			"id":         run.ID,
			"botId":      run.BotID,
			"input":      run.Input,
			"output":     run.Output,
			"stopReason": run.StopReason,
			"usage":      run.Usage,
			"costUsd":    run.CostUSD,
			"createdAt":  run.CreatedAt,
			"stepsCount": len(run.Steps),
		})
	}
	writeJSON(w, 200, out)
}

// handleGetRun 升级：内存未命中且 PG 可用时回源 PG（重启后 run 历史可查）。
func (s *Server) getRunForUser(spaceID, id string) (*RunRecord, bool) {
	s.mu.Lock()
	run, ok := s.runs[id]
	s.mu.Unlock()
	if ok && run.SpaceID == spaceID {
		return run, true
	}
	if s.records != nil {
		var stored RunRecord
		found, err := s.records.Get(context.Background(), spaceID, "run", id, &stored)
		if err == nil && found {
			return &stored, true
		}
	}
	return nil, false
}

// persistApproval 审批审计快照（状态变更后落 PG）。
func (s *Server) persistApproval(a *approval.Approval) {
	if s.records == nil || a == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.records.Save(ctx, "approval", a.ID, a.SpaceID, a.BotID, a); err != nil {
		log.Printf("[lafakingd] approval %s persist failed: %v", a.ID, err)
	}
}
