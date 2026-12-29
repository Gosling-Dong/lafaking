package storepg

import (
	"context"
	"os"
	"testing"
)

// pgDSN 返回**非特权应用角色** DSN（TEST_PG_APP_DSN）。
// RLS 对超级用户和表 owner 之外的角色才生效；CI 显式创建 lafaking_app
// 普通角色，本地未设置时跳过。
func pgDSN(t *testing.T) string {
	dsn := os.Getenv("TEST_PG_APP_DSN")
	if dsn == "" {
		t.Skip("TEST_PG_APP_DSN not set (CI e2e provides a non-superuser role)")
	}
	return dsn
}

func TestRecordStoreRoundtripAndRLS(t *testing.T) {
	ctx := context.Background()
	pool, err := Open(ctx, pgDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	st := NewRecordStore(pool)

	type demoRun struct {
		ID         string `json:"id"`
		BotID      string `json:"botId"`
		Output     string `json:"output"`
		StopReason string `json:"stopReason"`
	}
	in := demoRun{ID: "run-test-1", BotID: "demo", Output: "ok", StopReason: "completed"}
	if err := st.Save(ctx, "run", in.ID, "sp-1", "demo", in); err != nil {
		t.Fatal("save:", err)
	}

	// 同空间读取
	var out demoRun
	found, err := st.Get(ctx, "sp-1", "run", in.ID, &out)
	if err != nil || !found {
		t.Fatalf("get: found=%v err=%v", found, err)
	}
	if out.Output != "ok" || out.StopReason != "completed" {
		t.Fatalf("payload: %+v", out)
	}

	// upsert 幂等
	in.Output = "updated"
	if err := st.Save(ctx, "run", in.ID, "sp-1", "demo", in); err != nil {
		t.Fatal(err)
	}
	found, _ = st.Get(ctx, "sp-1", "run", in.ID, &out)
	if !found || out.Output != "updated" {
		t.Fatalf("upsert: %v %+v", found, out)
	}

	// 跨空间 RLS：sp-other 读不到
	found, err = st.Get(ctx, "sp-other", "run", in.ID, &out)
	if err != nil {
		t.Fatal(err)
	}
	if found {
		t.Fatal("cross-space read leaked")
	}

	// 列表
	metas, err := st.List(ctx, "sp-1", "run", 10)
	if err != nil || len(metas) == 0 {
		t.Fatalf("list: %v %d", err, len(metas))
	}
	// sp-other 列表为空（RLS）
	metas, err = st.List(ctx, "sp-other", "run", 10)
	if err != nil || len(metas) != 0 {
		t.Fatalf("cross-space list: %v %d", err, len(metas))
	}

	// LoadPayloads
	var loaded []demoRun
	err = st.LoadPayloads(ctx, "sp-1", "run", 10,
		func() any { return &demoRun{} },
		func(v any) { loaded = append(loaded, *(v.(*demoRun))) })
	if err != nil || len(loaded) == 0 {
		t.Fatalf("loadPayloads: %v %d", err, len(loaded))
	}

	// 清理
	_, _ = pool.Exec(ctx, `DELETE FROM server_records WHERE id = 'run-test-1'`)
}
