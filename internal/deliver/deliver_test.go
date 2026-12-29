package deliver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	return NewStore(t.TempDir())
}

func TestAppendAndGetCard(t *testing.T) {
	s := newTestStore(t)
	at := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	c1, err := s.AppendCard("sp-1", "demo", CardItem{
		RunID: "run-1", Title: "巡检节点", Status: "ok", Detail: "3 项通过", At: at, Source: "routine:rt-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(c1.Items) != 1 || c1.Date != "2026-12-29" {
		t.Fatalf("card: %+v", c1)
	}
	// 追加第二条（合并而非覆盖）
	if _, err := s.AppendCard("sp-1", "demo", CardItem{
		RunID: "run-2", Title: "写入记忆", Status: "failed", Detail: "conflict", At: at.Add(time.Hour), Source: "run",
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetCard("sp-1", "demo", "2026-12-29")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Items) != 2 || got.Items[1].Status != "failed" {
		t.Fatalf("merged card: %+v", got)
	}
	// 未存在的日期
	if _, err := s.GetCard("sp-1", "demo", "2020-01-01"); err == nil {
		t.Fatal("want ErrNotFound")
	}
}

func TestListCardDates(t *testing.T) {
	s := newTestStore(t)
	if dates, _ := s.ListCardDates("sp-1", "demo"); len(dates) != 0 {
		t.Fatalf("empty store dates=%v", dates)
	}
	d1 := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	d2 := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	s.AppendCard("sp-1", "demo", CardItem{RunID: "r1", Title: "t", Status: "ok", At: d2})
	s.AppendCard("sp-1", "demo", CardItem{RunID: "r2", Title: "t", Status: "ok", At: d1})
	dates, err := s.ListCardDates("sp-1", "demo")
	if err != nil {
		t.Fatal(err)
	}
	if len(dates) != 2 || dates[0] != "2026-12-28" || dates[1] != "2026-12-29" {
		t.Fatalf("dates=%v", dates)
	}
}

func TestSaveGetPage(t *testing.T) {
	s := newTestStore(t)
	p, err := s.SavePage("sp-1", "demo", "每日巡检报告", "# 巡检\n\n- 节点 **在线**\n- 3 项通过\n\n```bash\necho ok\n```")
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.GetPage(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.HTML, "<h1>巡检</h1>") {
		t.Fatalf("missing heading: %s", got.HTML)
	}
	if !strings.Contains(got.HTML, "<strong>在线</strong>") {
		t.Fatalf("missing bold: %s", got.HTML)
	}
	if !strings.Contains(got.HTML, "<pre><code>echo ok\n</code></pre>") {
		t.Fatalf("missing code block: %s", got.HTML)
	}
	if got.BotID != "demo" || got.Title != "每日巡检报告" {
		t.Fatalf("meta: %+v", got)
	}
	if _, err := s.GetPage("pg-missing"); err == nil {
		t.Fatal("want ErrNotFound")
	}
}

func TestListPagesFilter(t *testing.T) {
	s := newTestStore(t)
	s.SavePage("sp-1", "demo", "A", "a")
	s.SavePage("sp-1", "autopilot", "B", "b")
	all, _ := s.ListPages("sp-1", "")
	if len(all) != 2 {
		t.Fatalf("all=%v", all)
	}
	onlyDemo, _ := s.ListPages("sp-1", "demo")
	if len(onlyDemo) != 1 || onlyDemo[0]["title"] != "A" {
		t.Fatalf("demo pages=%v", onlyDemo)
	}
	// 跨空间过滤
	other, _ := s.ListPages("sp-9", "")
	if len(other) != 0 {
		t.Fatalf("cross-space leak: %v", other)
	}
}

func TestRenderMarkdownBasics(t *testing.T) {
	md := "## 标题\n\n段落文本，含 `code` 与 <script>alert(1)</script>。\n\n- 项 1\n- 项 2\n"
	html := RenderMarkdown(md)
	if strings.Contains(html, "<script>alert") {
		t.Fatal("XSS not escaped")
	}
	if !strings.Contains(html, "<h2>标题</h2>") || !strings.Contains(html, "<ul><li>项 1</li><li>项 2</li></ul>") {
		t.Fatalf("structure: %s", html)
	}
}

func TestPageFileOnDisk(t *testing.T) {
	s := newTestStore(t)
	p, _ := s.SavePage("sp-1", "demo", "T", "# ok")
	if _, err := os.Stat(filepath.Join(s.root, "deliveries", "pages", p.ID+".html")); err != nil {
		t.Fatalf("html file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.root, "deliveries", "pages", p.ID+".meta.json")); err != nil {
		t.Fatalf("meta file: %v", err)
	}
}
