package server

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMetricsRenderFormat(t *testing.T) {
	metrics.RunsTotal.Add(3)
	metrics.RunsFailed.Add(1)
	metrics.HandoffFilesCopied.Add(7)
	metrics.NodesOnline.Store(2)

	out := metrics.render()
	for _, want := range []string{
		"lafaking_runs_total 3",
		"lafaking_runs_failed_total 1",
		"lafaking_runs_budget_stopped_total 0",
		"lafaking_routine_fires_total 0",
		"lafaking_approvals_created_total 0",
		"lafaking_approvals_decided_total 0",
		"lafaking_lease_busy_total 0",
		"lafaking_handoff_total 0",
		"lafaking_handoff_files_copied_total 7",
		"lafaking_nodes_online 2",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("metrics output missing %q\n%s", want, out)
		}
	}
	if !strings.Contains(out, "# TYPE lafaking_nodes_online gauge") {
		t.Errorf("missing gauge TYPE line")
	}
}

func TestMetricsHandler(t *testing.T) {
	s, _ := testServer(t)
	w := httptest.NewRecorder()
	s.handleMetricsView(w, nil)
	if w.Code != 200 {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "text/plain") {
		t.Errorf("content-type = %q", ct)
	}
	if !strings.Contains(w.Body.String(), "lafaking_runs_total") {
		t.Errorf("body missing lafaking_runs_total: %s", w.Body.String())
	}
	// 节点 gauge 已实时刷新（无在线设备 → 0）
	if !strings.Contains(w.Body.String(), "lafaking_nodes_online 0") {
		t.Errorf("gauge not refreshed: %s", w.Body.String())
	}
}
