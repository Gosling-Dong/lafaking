package deliver

import (
	"strings"
	"testing"
	"time"
)

func sampleData() ReportData {
	at := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	return ReportData{
		BotID: "demo", BotName: "Demo 伙伴", Date: "2026-12-29",
		Items: []CardItem{
			{RunID: "run-1", Title: "巡检节点", Status: "ok", At: at, Source: "routine:rt-1"},
			{RunID: "run-2", Title: "写入记忆", Status: "failed", Detail: "conflict", At: at.Add(time.Hour)},
		},
		Runs: []RunEvidence{
			{RunID: "run-1", Input: "巡检节点状态", Output: "一切正常，共 3 项通过。", StopReason: "completed",
				Steps: 3, TokensIn: 35, TokensOut: 40, CostUSD: 0.0002},
		},
	}
}

func TestTemplateMetas(t *testing.T) {
	metas := TemplateMetas()
	if len(metas) != 2 {
		t.Fatalf("metas: %v", metas)
	}
	if metas[0].ID != "daily-inspection" || metas[1].ID != "run-evidence" {
		t.Fatalf("order: %v", metas)
	}
}

func TestSaveTemplatedPageDailyInspection(t *testing.T) {
	s := NewStore(t.TempDir())
	p, err := s.SaveTemplatedPage("sp-1", "daily-inspection", sampleData())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.Title, "巡检日报") {
		t.Fatalf("title: %q", p.Title)
	}
	got, err := s.GetPage(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"通过率", "50%", "巡检节点", "✅ ok", "❌ failed"} {
		if !strings.Contains(got.HTML, want) {
			t.Fatalf("missing %q in:\n%s", want, got.HTML)
		}
	}
}

func TestSaveTemplatedPageRunEvidence(t *testing.T) {
	s := NewStore(t.TempDir())
	p, err := s.SaveTemplatedPage("sp-1", "run-evidence", sampleData())
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.GetPage(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"run-1", "completed", "步骤数：3", "$0.0002", "in 35 / out 40"} {
		if !strings.Contains(got.HTML, want) {
			t.Fatalf("missing %q", want)
		}
	}
	// XSS 防护：输出中注入的 HTML 必须被转义
	d := sampleData()
	d.Runs[0].Output = "<script>alert(1)</script> ok"
	p2, _ := s.SaveTemplatedPage("sp-1", "run-evidence", d)
	h, _ := s.GetPage(p2.ID)
	if strings.Contains(h.HTML, "<script>alert") {
		t.Fatal("XSS not escaped")
	}
}

func TestUnknownTemplateRejected(t *testing.T) {
	s := NewStore(t.TempDir())
	if _, err := s.SaveTemplatedPage("sp-1", "nope", sampleData()); err == nil {
		t.Fatal("unknown template must be rejected")
	}
}

func TestEmptyDataRenders(t *testing.T) {
	s := NewStore(t.TempDir())
	p, err := s.SaveTemplatedPage("sp-1", "daily-inspection", ReportData{BotID: "demo", BotName: "B", Date: "2026-12-29"})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetPage(p.ID)
	if !strings.Contains(got.HTML, "<strong>巡检条目</strong>：0 项") || !strings.Contains(got.HTML, "n/a") {
		t.Fatalf("empty render: %s", got.HTML)
	}
}
