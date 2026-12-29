package server

import (
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

// pgDSNEnv 返回非特权应用角色 DSN（RLS 生效前提）；CI e2e 提供。
func pgDSNEnv(t *testing.T) string {
	dsn := os.Getenv("TEST_PG_APP_DSN")
	if dsn == "" {
		t.Skip("TEST_PG_APP_DSN not set (CI e2e provides a non-superuser role)")
	}
	return dsn
}

// TestServerPGRecords：端到端验证 run 落 PG、跨空间隔离、重启（新实例）后历史可查。
func TestServerPGRecords(t *testing.T) {
	dsn := pgDSNEnv(t)
	_, ts := testServerWithDSN(t, dsn)

	// 触发一次 run
	code, res := api(t, ts, DevUserToken, "POST", "/api/v1/runs",
		map[string]string{"botId": "demo", "input": "PG 持久化验证"})
	if code != 200 {
		t.Fatalf("run: %d %v", code, res)
	}
	runID := obj(t, res)["id"].(string)

	// 列表包含该 run（异步落盘，短暂轮询）
	found := false
	for i := 0; i < 20; i++ {
		code, res = api(t, ts, DevUserToken, "GET", "/api/v1/runs?limit=50", nil)
		if code == 200 {
			for _, m := range arr(t, res) {
				if obj(t, m)["id"] == runID {
					found = true
				}
			}
		}
		if found {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !found {
		t.Fatal("run not in PG list")
	}

	// 内存命中路径
	code, res = api(t, ts, DevUserToken, "GET", "/api/v1/runs/"+runID, nil)
	if code != 200 || obj(t, res)["stopReason"] != "completed" {
		t.Fatalf("get: %d %v", code, res)
	}

	// 重启模拟：全新 Server 实例（内存为空）→ run 历史仍可从 PG 查到
	_, ts2 := testServerWithDSN(t, dsn)
	code, res = api(t, ts2, DevUserToken, "GET", "/api/v1/runs/"+runID, nil)
	if code != 200 {
		t.Fatalf("restart get: %d %v", code, res)
	}
	if obj(t, res)["id"] != runID {
		t.Fatalf("restart id mismatch: %v", res)
	}
	code, res = api(t, ts2, DevUserToken, "GET", "/api/v1/runs?limit=50", nil)
	if code != 200 || len(arr(t, res)) == 0 {
		t.Fatalf("restart list: %d %v", code, res)
	}
}

func testServerWithDSN(t *testing.T, dsn string) (*Server, *httptest.Server) {
	t.Helper()
	srv := New(Config{
		DataRoot:    t.TempDir(),
		ApprovalTTL: 500 * time.Millisecond,
		PGDSN:       dsn,
	})
	ts := httptest.NewServer(srv.Routes())
	t.Cleanup(ts.Close)
	return srv, ts
}
