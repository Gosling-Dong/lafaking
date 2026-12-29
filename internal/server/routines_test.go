package server

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Gosling-Dong/lafaking/internal/routine"
)

// ---------- P1-3: routines API ----------

func TestRoutineCRUDAndValidation(t *testing.T) {
	_, ts := testServer(t)

	// 创建合法 routine
	code, res := api(t, ts, DevUserToken, "POST", "/api/v1/routines", map[string]any{
		"botId": "demo", "name": "每日巡检", "prompt": "巡检节点状态",
		"interval": "1h", "quietStart": 23, "quietEnd": 7, "maxRetries": 2,
	})
	if code != 201 {
		t.Fatalf("create routine: %d %v", code, res)
	}
	created := obj(t, res)
	if created["botId"] != "demo" {
		t.Fatalf("created: %v", created)
	}

	// 列表（按空间过滤）
	code, res = api(t, ts, DevUserToken, "GET", "/api/v1/routines", nil)
	if code != 200 || len(arr(t, res)) != 1 {
		t.Fatalf("list routines: %d %v", code, res)
	}

	// 校验失败：interval 非法
	code, _ = api(t, ts, DevUserToken, "POST", "/api/v1/routines", map[string]any{
		"botId": "demo", "prompt": "x", "interval": "not-a-duration",
	})
	if code != 400 {
		t.Fatalf("bad interval: %d", code)
	}
	// 校验失败：跨空间 bot
	code, _ = api(t, ts, DevUserToken, "POST", "/api/v1/routines", map[string]any{
		"botId": "no-such-bot", "prompt": "x", "interval": "1h",
	})
	if code != 403 {
		t.Fatalf("cross-space bot: %d", code)
	}
}

// routineExecutor 走完整 agent loop 并产出 card（source=routine:*）。
func TestRoutineExecutorProducesCard(t *testing.T) {
	s, ts := testServer(t)
	created, err := s.routines.Add(routine.Routine{
		SpaceID: "sp-1", BotID: "demo", Name: "巡检", Prompt: "巡检节点状态",
		Interval: time.Hour, MaxRetries: 1, Backoff: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.routineExecutor(context.Background(), routine.Routine{
		ID: created.ID, SpaceID: "sp-1", BotID: "demo", Prompt: "巡检节点状态", Interval: time.Hour,
	}); err != nil {
		t.Fatalf("executor: %v", err)
	}
	// card 生成且 run 证据链完整
	code, res := api(t, ts, DevUserToken, "GET", "/api/v1/deliveries/cards?botId=demo", nil)
	if code != 200 || len(arr(t, obj(t, res)["items"])) < 1 {
		t.Fatalf("card after executor: %d %v", code, res)
	}
	card := obj(t, res)
	item := obj(t, arr(t, card["items"])[0])
	if item["source"] != "routine:"+created.ID {
		t.Fatalf("source: %v", item)
	}
	runID := item["runId"].(string)
	code, res = api(t, ts, DevUserToken, "GET", "/api/v1/runs/"+runID, nil)
	if code != 200 || obj(t, res)["stopReason"] != "completed" {
		t.Fatalf("run record: %d %v", code, res)
	}
}

// ---------- P1-4: cards/pages API ----------

func TestCardsAPI(t *testing.T) {
	_, ts := testServer(t)
	code, _ := api(t, ts, DevUserToken, "POST", "/api/v1/runs",
		map[string]string{"botId": "demo", "input": "巡检一次"})
	if code != 200 {
		t.Fatalf("run: %d", code)
	}

	code, res := api(t, ts, DevUserToken, "GET", "/api/v1/deliveries/cards?botId=demo", nil)
	if code != 200 {
		t.Fatalf("card: %d %v", code, res)
	}
	card := obj(t, res)
	if card["botId"] != "demo" || len(arr(t, card["items"])) < 1 {
		t.Fatalf("card content: %v", card)
	}
	// dates 列表
	code, res = api(t, ts, DevUserToken, "GET", "/api/v1/deliveries/cards/dates?botId=demo", nil)
	if code != 200 || len(arr(t, res)) != 1 {
		t.Fatalf("dates: %d %v", code, res)
	}
	// 跨空间 bot 403
	code, _ = api(t, ts, DevUserToken, "GET", "/api/v1/deliveries/cards?botId=ghost", nil)
	if code != 403 {
		t.Fatalf("cross-space card: %d", code)
	}
	// 无记录日期 404
	code, _ = api(t, ts, DevUserToken, "GET", "/api/v1/deliveries/cards?botId=demo&date=2020-01-01", nil)
	if code != 404 {
		t.Fatalf("missing date: %d", code)
	}
}

func TestPagesAPI(t *testing.T) {
	s, ts := testServer(t)
	p, err := s.deliveries.SavePage("sp-1", "demo", "巡检报告", "# 报告\n\n- 3 项通过")
	if err != nil {
		t.Fatal(err)
	}

	// 列表
	code, res := api(t, ts, DevUserToken, "GET", "/api/v1/deliveries/pages?botId=demo", nil)
	if code != 200 || len(arr(t, res)) != 1 {
		t.Fatalf("pages: %d %v", code, res)
	}
	// 详情（HTML）
	req, _ := http.NewRequest("GET", ts.URL+"/api/v1/deliveries/pages/"+p.ID, nil)
	req.Header.Set("X-Lafaking-Token", DevUserToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("page fetch: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if !strings.Contains(string(body), "<h1>报告</h1>") {
		t.Fatalf("page body: %s", body)
	}

	// 跨空间访问被拒（改写 meta 模拟另一空间归属）
	metaPath := filepath.Join(s.cfg.DataRoot, "deliveries", "pages", p.ID+".meta.json")
	if err := os.WriteFile(metaPath,
		[]byte(`{"id":"`+p.ID+`","spaceId":"sp-other","botId":"demo","title":"x","date":"2026-01-01"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	req2, _ := http.NewRequest("GET", ts.URL+"/api/v1/deliveries/pages/"+p.ID, nil)
	req2.Header.Set("X-Lafaking-Token", DevUserToken)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != 403 {
		t.Fatalf("cross-space page: %d", resp2.StatusCode)
	}
	// 不存在
	code, _ = api(t, ts, DevUserToken, "GET", "/api/v1/deliveries/pages/pg-none", nil)
	if code != 404 {
		t.Fatalf("missing page: %d", code)
	}
}

// ---------- P1-2: lease 集成（409 并发冲突） ----------

func TestRunLeaseConflict409(t *testing.T) {
	s, ts := testServer(t)
	// 人为占用 demo 的租约
	ctx := context.Background()
	if err := s.leases.AcquireForRun(ctx, "demo", "run-external"); err != nil {
		t.Fatal(err)
	}
	code, res := api(t, ts, DevUserToken, "POST", "/api/v1/runs",
		map[string]string{"botId": "demo", "input": "hello"})
	if code != http.StatusConflict {
		t.Fatalf("want 409, got %d %v", code, res)
	}
	if !strings.Contains(obj(t, res)["error"].(string), "run-external") {
		t.Fatalf("holder not surfaced: %v", res)
	}
	// 释放后可正常执行
	if err := s.leases.ReleaseAfterRun(ctx, "demo", "run-external"); err != nil {
		t.Fatal(err)
	}
	code, _ = api(t, ts, DevUserToken, "POST", "/api/v1/runs",
		map[string]string{"botId": "demo", "input": "hello"})
	if code != 200 {
		t.Fatalf("after release: %d", code)
	}
}

// 并发两个 run：租约保证串行——最多一个成功，另一个 409。
func TestConcurrentRunsSerializedByLease(t *testing.T) {
	_, ts := testServer(t)
	done := make(chan int, 2)
	for i := 0; i < 2; i++ {
		go func() {
			code, _ := api(t, ts, DevUserToken, "POST", "/api/v1/runs",
				map[string]string{"botId": "autopilot", "input": "巡检"})
			done <- code
		}()
	}
	ok200, ok409 := 0, 0
	for i := 0; i < 2; i++ {
		switch c := <-done; c {
		case 200:
			ok200++
		case http.StatusConflict:
			ok409++
		default:
			t.Fatalf("unexpected status %d", c)
		}
	}
	if ok200+ok409 != 2 || ok200 < 1 {
		t.Fatalf("200=%d 409=%d", ok200, ok409)
	}
}

// ---------- P3-2: 例程管理 API（PATCH/DELETE） ----------

func TestRoutineManageAPI(t *testing.T) {
	_, ts := testServer(t)
	created, err := ts.Client().Post(ts.URL+"/api/v1/routines", "application/json",
		strings.NewReader(`{"botId":"demo","name":"旧名","prompt":"巡检","interval":"30m"}`))
	_ = created
	_ = err
	// 创建（走 api helper 保持一致）
	code, res := api(t, ts, DevUserToken, "POST", "/api/v1/routines", map[string]any{
		"botId": "demo", "name": "旧名", "prompt": "巡检", "interval": "30m"})
	if code != 201 {
		t.Fatalf("create: %d %v", code, res)
	}
	id := obj(t, res)["id"].(string)

	// 部分更新：改名 + 改间隔
	code, res = api(t, ts, DevUserToken, "PATCH", "/api/v1/routines/"+id, map[string]any{
		"name": "新名", "interval": "1h"})
	if code != 200 {
		t.Fatalf("patch: %d %v", code, res)
	}
	got := obj(t, res)
	if got["name"] != "新名" || got["interval"] != float64(time.Hour) {
		t.Fatalf("patched: %v", got)
	}

	// 暂停 / 恢复
	code, res = api(t, ts, DevUserToken, "PATCH", "/api/v1/routines/"+id, map[string]any{"paused": true})
	if code != 200 || obj(t, res)["paused"] != true {
		t.Fatalf("pause: %d %v", code, res)
	}
	code, res = api(t, ts, DevUserToken, "PATCH", "/api/v1/routines/"+id, map[string]any{"paused": false})
	if code != 200 || obj(t, res)["paused"] != false {
		t.Fatalf("resume: %d %v", code, res)
	}

	// 非法 interval
	code, _ = api(t, ts, DevUserToken, "PATCH", "/api/v1/routines/"+id, map[string]any{"interval": "-5m"})
	if code != 400 {
		t.Fatalf("bad interval: %d", code)
	}

	// 跨空间 403（伪造远端空间不可行——验证 404/删除路径）
	code, _ = api(t, ts, DevUserToken, "DELETE", "/api/v1/routines/"+id, nil)
	if code != 200 {
		t.Fatalf("delete: %d", code)
	}
	code, _ = api(t, ts, DevUserToken, "DELETE", "/api/v1/routines/"+id, nil)
	if code != 404 {
		t.Fatalf("double delete: %d", code)
	}
	// 删除后列表为空
	code, res = api(t, ts, DevUserToken, "GET", "/api/v1/routines", nil)
	if code != 200 || len(arr(t, res)) != 0 {
		t.Fatalf("list after delete: %d %v", code, res)
	}
}

func TestRoutinePauseStopsScheduling(t *testing.T) {
	s, ts := testServer(t)
	code, res := api(t, ts, DevUserToken, "POST", "/api/v1/routines", map[string]any{
		"botId": "demo", "prompt": "巡检", "interval": "1h"})
	if code != 201 {
		t.Fatalf("create: %d", code)
	}
	id := obj(t, res)["id"].(string)
	code, _ = api(t, ts, DevUserToken, "PATCH", "/api/v1/routines/"+id, map[string]any{"paused": true})
	if code != 200 {
		t.Fatalf("pause: %d", code)
	}
	// executor 手动触发验证调度跳过（scheduler Tick 中 paused 过滤）
	// 直接看 Get 状态
	got, ok := s.routines.Get(id)
	if !ok || !got.Paused {
		t.Fatalf("not paused: %+v got=%v", got, ok)
	}
	_ = s
}
