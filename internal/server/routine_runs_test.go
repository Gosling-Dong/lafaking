package server

import (
	"testing"
)

// TestRoutineRunsAPI — 例程维度运行历史：Source 过滤、跨空间 404、limit。
func TestRoutineRunsAPI(t *testing.T) {
	s, ts := testServer(t)

	code, created := api(t, ts, "dev-root", "POST", "/api/v1/routines",
		map[string]any{"botId": "demo", "name": "历史例程", "prompt": "x", "interval": "1h"})
	if code != 201 {
		t.Fatalf("create routine: %d %v", code, created)
	}
	rtID := obj(t, created)["id"].(string)

	// 直接注入两条 run：一条来自该例程，一条普通 run
	r1, err := s.runAgent("sp-1", "demo", "例程输入", "routine:"+rtID)
	if err != nil {
		t.Fatalf("runAgent routine: %v", err)
	}
	if _, err := s.runAgent("sp-1", "demo", "手动输入", "run"); err != nil {
		t.Fatalf("runAgent manual: %v", err)
	}

	// 全量查询：仅含例程来源
	code, list := api(t, ts, "dev-root", "GET", "/api/v1/routines/"+rtID+"/runs", nil)
	if code != 200 {
		t.Fatalf("list runs: %d %v", code, list)
	}
	got := arr(t, list)
	if len(got) != 1 || got[0].(map[string]any)["id"] != r1.ID {
		t.Fatalf("expected exactly routine run %s, got %v", r1.ID, got)
	}

	// limit 截断
	code, list = api(t, ts, "dev-root", "GET", "/api/v1/routines/"+rtID+"/runs?limit=0", nil)
	if code != 200 || len(arr(t, list)) != 1 {
		t.Fatalf("limit=0 should return all, got %d %v", code, list)
	}

	// 未知例程 404
	if code, _ := api(t, ts, "dev-root", "GET", "/api/v1/routines/rt-nonexistent/runs", nil); code != 404 {
		t.Fatalf("unknown routine: %d", code)
	}
}
