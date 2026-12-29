// manage_api.go exposes routine lifecycle over REST (PATCH/DELETE) and
// per-routine run history.
package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/Gosling-Dong/lafaking/internal/routine"
)

// handleUpdateRoutine: PATCH /api/v1/routines/{id}
// 支持部分更新（name/prompt/interval/quiet/maxRetries/backoff）与
// paused: true|false 的暂停/恢复语义。
func (s *Server) handleUpdateRoutine(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	id := r.PathValue("id")
	var req struct {
		Name       *string `json:"name"`
		Prompt     *string `json:"prompt"`
		Interval   *string `json:"interval"`
		QuietStart *int    `json:"quietStart"`
		QuietEnd   *int    `json:"quietEnd"`
		MaxRetries *int    `json:"maxRetries"`
		Backoff    *string `json:"backoff"`
		Paused     *bool   `json:"paused"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.apiError(w, http.StatusBadRequest, "invalid body")
		return
	}

	cur, ok := s.routines.Get(id)
	if !ok {
		s.apiError(w, http.StatusNotFound, "routine not found")
		return
	}
	if cur.SpaceID != u.SpaceID {
		s.apiError(w, http.StatusForbidden, "routine belongs to another space")
		return
	}

	in := routine.UpdateInput{}
	if req.Name != nil {
		in.Name = req.Name
	}
	if req.Prompt != nil {
		in.Prompt = req.Prompt
	}
	if req.Interval != nil {
		iv, err := time.ParseDuration(*req.Interval)
		if err != nil || iv <= 0 {
			s.apiError(w, http.StatusBadRequest, "interval must be a positive duration")
			return
		}
		in.Interval = &iv
	}
	if req.QuietStart != nil {
		in.QuietStart = req.QuietStart
	}
	if req.QuietEnd != nil {
		in.QuietEnd = req.QuietEnd
	}
	if req.MaxRetries != nil {
		in.MaxRetries = req.MaxRetries
	}
	if req.Backoff != nil {
		b := parseDur(*req.Backoff, 0)
		if b <= 0 && *req.Backoff != "" {
			s.apiError(w, http.StatusBadRequest, "backoff must be a positive duration")
			return
		}
		if b > 0 {
			in.Backoff = &b
		}
	}
	if req.QuietStart != nil || req.QuietEnd != nil {
		qs, qe := cur.QuietStart, cur.QuietEnd
		if req.QuietStart != nil {
			qs = *req.QuietStart
		}
		if req.QuietEnd != nil {
			qe = *req.QuietEnd
		}
		if qs < 0 || qs > 23 || qe < 0 || qe > 23 {
			s.apiError(w, http.StatusBadRequest, "quiet hours must be 0-23")
			return
		}
	}

	// paused 语义优先：true → Pause，false → Resume；否则按字段部分更新
	switch {
	case req.Paused != nil && *req.Paused:
		updated, err := s.routines.Pause(id)
		if writeRoutineErr(w, err) {
			return
		}
		writeJSON(w, 200, updated)
	case req.Paused != nil && !*req.Paused:
		updated, err := s.routines.Resume(id)
		if writeRoutineErr(w, err) {
			return
		}
		writeJSON(w, 200, updated)
	default:
		updated, err := s.routines.Update(id, in)
		if writeRoutineErr(w, err) {
			return
		}
		writeJSON(w, 200, updated)
	}
}

func writeRoutineErr(w http.ResponseWriter, err error) bool {
	if err == nil {
		return false
	}
	if err == routine.ErrNotFound {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	} else {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
	}
	return true
}

// handleDeleteRoutine: DELETE /api/v1/routines/{id}
func (s *Server) handleDeleteRoutine(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	id := r.PathValue("id")
	cur, ok := s.routines.Get(id)
	if !ok {
		s.apiError(w, http.StatusNotFound, "routine not found")
		return
	}
	if cur.SpaceID != u.SpaceID {
		s.apiError(w, http.StatusForbidden, "routine belongs to another space")
		return
	}
	if err := s.routines.Delete(id); err != nil {
		s.apiError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	writeJSON(w, 200, map[string]string{"deleted": id})
}

// handleListRoutineRuns: GET /api/v1/routines/{id}/runs — 该例程触发的运行历史。
// RunRecord.Source 形如 "routine:<id>"；内存与 PG 双通道过滤。
func (s *Server) handleListRoutineRuns(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	id := r.PathValue("id")
	cur, ok := s.routines.Get(id)
	if !ok {
		s.apiError(w, http.StatusNotFound, "routine not found")
		return
	}
	if cur.SpaceID != u.SpaceID {
		s.apiError(w, http.StatusForbidden, "routine belongs to another space")
		return
	}
	prefix := "routine:" + id
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))

	if s.records == nil {
		out := []*RunRecord{}
		s.mu.Lock()
		for _, run := range s.runs {
			if run.SpaceID == u.SpaceID && run.Source == prefix {
				out = append(out, run)
			}
		}
		s.mu.Unlock()
		if limit > 0 && len(out) > limit {
			out = out[:limit]
		}
		writeJSON(w, 200, out)
		return
	}

	metas, err := s.records.List(context.Background(), u.SpaceID, "run", 0)
	if err != nil {
		s.apiError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := []map[string]any{}
	for _, m := range metas {
		var run RunRecord
		found, err := s.records.Get(context.Background(), u.SpaceID, "run", m.ID, &run)
		if err != nil || !found || run.SpaceID != u.SpaceID || run.Source != prefix {
			continue
		}
		out = append(out, map[string]any{
			"id": run.ID, "botId": run.BotID, "input": run.Input, "output": run.Output,
			"stopReason": run.StopReason, "usage": run.Usage, "costUsd": run.CostUSD,
			"createdAt": run.CreatedAt, "stepsCount": len(run.Steps),
		})
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	writeJSON(w, 200, out)
}
