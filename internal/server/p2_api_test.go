package server

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// ---------- P2-1: handoff API ----------

func TestHandoffAPIValidation(t *testing.T) {
	_, ts := testServer(t)
	// direction 非法
	code, res := api(t, ts, DevUserToken, "POST", "/api/v1/handoff", map[string]any{
		"botId": "demo", "direction": "sideways", "paths": []string{"a.md"},
	})
	if code != 400 {
		t.Fatalf("bad direction: %d %v", code, res)
	}
	// 跨空间 bot
	code, _ = api(t, ts, DevUserToken, "POST", "/api/v1/handoff", map[string]any{
		"botId": "ghost", "direction": "pull", "paths": []string{"a.md"},
	})
	if code != 403 {
		t.Fatalf("cross-space: %d", code)
	}
	// 无在线设备
	code, res = api(t, ts, DevUserToken, "POST", "/api/v1/handoff", map[string]any{
		"botId": "demo", "direction": "pull", "paths": []string{"a.md"},
	})
	if code != 422 {
		t.Fatalf("no device: %d %v", code, res)
	}
}

func TestHandoffAPIPullWithPairedDevice(t *testing.T) {
	s, ts := testServer(t)
	pairNode(t, s, ts, "demo", "dev-handoff")

	code, res := api(t, ts, DevUserToken, "POST", "/api/v1/handoff", map[string]any{
		"botId": "demo", "direction": "pull", "paths": []string{"notes/state.md"},
	})
	// devnode 模拟节点对 readFile 固定返回 sample 内容 → 应成功拷入沙箱
	if code != 200 {
		t.Fatalf("pull: %d %v", code, res)
	}
	rep := obj(t, res)
	if rep["direction"] != "node->sandbox" || len(arr(t, rep["copied"])) != 1 {
		t.Fatalf("report: %v", rep)
	}
	// 租约已释放：紧接一个正常 run 不应 409
	code, _ = api(t, ts, DevUserToken, "POST", "/api/v1/runs",
		map[string]string{"botId": "demo", "input": "hello"})
	if code != 200 {
		t.Fatalf("post-handoff run: %d", code)
	}
}

func TestHandoffAPIBlockedPath(t *testing.T) {
	s, ts := testServer(t)
	pairNode(t, s, ts, "demo", "dev-handoff2")

	code, res := api(t, ts, DevUserToken, "POST", "/api/v1/handoff", map[string]any{
		"botId": "demo", "direction": "pull", "paths": []string{".ssh/id_rsa"},
	})
	// 单文件被守卫拒绝 → copied 空 → 422
	if code != 422 {
		t.Fatalf("blocked path: %d %v", code, res)
	}
	if !strings.Contains(res.(map[string]any)["errors"].([]any)[0].(string), "blocked credential") {
		t.Fatalf("errors: %v", res)
	}
	_ = s
}

func TestHandoffAPIConflictWithRun(t *testing.T) {
	s, ts := testServer(t)
	pairNode(t, s, ts, "demo", "dev-handoff3")
	// 人为占租约
	if err := s.leases.AcquireForRun(context.Background(), "demo", "run-external"); err != nil {
		t.Fatal(err)
	}
	code, _ := api(t, ts, DevUserToken, "POST", "/api/v1/handoff", map[string]any{
		"botId": "demo", "direction": "pull", "paths": []string{"a.md"},
	})
	if code != http.StatusConflict {
		t.Fatalf("want 409, got %d", code)
	}
}

// ---------- P2-2: templates API ----------

func TestTemplatesAPI(t *testing.T) {
	_, ts := testServer(t)
	// 模板列表
	code, res := api(t, ts, DevUserToken, "GET", "/api/v1/deliveries/templates", nil)
	if code != 200 || len(arr(t, res)) != 2 {
		t.Fatalf("templates: %d %v", code, res)
	}
	// 先产生一次 run（生成卡片），再渲染日报
	code, _ = api(t, ts, DevUserToken, "POST", "/api/v1/runs",
		map[string]string{"botId": "demo", "input": "巡检一次"})
	if code != 200 {
		t.Fatalf("run: %d", code)
	}
	code, res = api(t, ts, DevUserToken, "POST", "/api/v1/deliveries/pages/render", map[string]any{
		"botId": "demo", "template": "daily-inspection",
	})
	if code != 201 {
		t.Fatalf("render: %d %v", code, res)
	}
	pageID := obj(t, res)["id"].(string)
	code, _ = api(t, ts, DevUserToken, "GET", "/api/v1/deliveries/pages/"+pageID, nil)
	if code != 200 {
		t.Fatalf("page: %d", code)
	}
	// 未知模板
	code, _ = api(t, ts, DevUserToken, "POST", "/api/v1/deliveries/pages/render", map[string]any{
		"botId": "demo", "template": "nope",
	})
	if code != 422 {
		t.Fatalf("unknown template: %d", code)
	}
	// 无卡片日期
	code, _ = api(t, ts, DevUserToken, "POST", "/api/v1/deliveries/pages/render", map[string]any{
		"botId": "demo", "template": "daily-inspection", "date": "2020-01-01",
	})
	if code != 404 {
		t.Fatalf("missing card: %d", code)
	}
}
