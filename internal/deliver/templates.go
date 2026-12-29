// templates.go implements P2-2 templated Pages: 注册式模板把结构化数据
// （巡检卡、run 证据链）渲染成 Markdown，再经既有 Markdown→HTML 管道产出
// 可分享的 Page 文档。新增模板只需注册一个渲染函数。
package deliver

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// RunEvidence is the per-run evidence record fed to the evidence template.
type RunEvidence struct {
	RunID      string  `json:"runId"`
	Input      string  `json:"input"`
	Output     string  `json:"output"`
	StopReason string  `json:"stopReason"`
	Steps      int     `json:"steps"`
	TokensIn   int     `json:"tokensIn"`
	TokensOut  int     `json:"tokensOut"`
	CostUSD    float64 `json:"costUsd"`
}

// ReportData is the render input for all templates.
type ReportData struct {
	BotID   string        `json:"botId"`
	BotName string        `json:"botName"`
	Date    string        `json:"date"` // YYYY-MM-DD
	Items   []CardItem    `json:"items,omitempty"`
	Runs    []RunEvidence `json:"runs,omitempty"`
}

// TemplateFunc renders data into (title, markdown).
type TemplateFunc func(ReportData) (string, string)

var templateRegistry = map[string]TemplateFunc{
	"daily-inspection": tplDailyInspection,
	"run-evidence":     tplRunEvidence,
}

// TemplateMeta describes a registered template (for API listing).
type TemplateMeta struct {
	ID          string `json:"id"`
	Description string `json:"description"`
}

func TemplateMetas() []TemplateMeta {
	ids := make([]string, 0, len(templateRegistry))
	for id := range templateRegistry {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := []TemplateMeta{}
	desc := map[string]string{
		"daily-inspection": "每日巡检日报：巡检卡条目表格 + 成功率统计",
		"run-evidence":     "Run 证据链文档：输入/输出/步骤/Token/成本明细",
	}
	for _, id := range ids {
		out = append(out, TemplateMeta{ID: id, Description: desc[id]})
	}
	return out
}

// SaveTemplatedPage renders via a registered template and persists the page.
func (s *Store) SaveTemplatedPage(spaceID, tplID string, d ReportData) (*Page, error) {
	tpl, ok := templateRegistry[tplID]
	if !ok {
		return nil, fmt.Errorf("unknown template %q (available: %s)", tplID, strings.Join(ids(templateRegistry), ", "))
	}
	title, markdown := tpl(d)
	return s.SavePage(spaceID, d.BotID, title, markdown)
}

func ids(m map[string]TemplateFunc) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ---------- 内置模板 ----------

// tplDailyInspection 每日巡检日报。
func tplDailyInspection(d ReportData) (string, string) {
	title := fmt.Sprintf("巡检日报 · %s · %s", d.BotName, d.Date)
	var b strings.Builder
	b.WriteString(fmt.Sprintf("# 巡检日报（%s）\n\n", d.Date))
	b.WriteString(fmt.Sprintf("- **Bot**：%s（%s）\n", d.BotName, d.BotID))
	b.WriteString(fmt.Sprintf("- **巡检条目**：%d 项\n", len(d.Items)))

	okN, failN := 0, 0
	for _, it := range d.Items {
		switch it.Status {
		case "ok":
			okN++
		case "failed":
			failN++
		}
	}
	total := len(d.Items)
	rate := "n/a"
	if total > 0 {
		rate = fmt.Sprintf("%.0f%%", float64(okN)/float64(total)*100)
	}
	b.WriteString(fmt.Sprintf("- **通过率**：%s（ok %d / failed %d）\n", rate, okN, failN))

	if total > 0 {
		b.WriteString("\n| # | 条目 | 状态 | Run | 时间 (UTC) |\n|---|---|---|---|---|\n")
		for i, it := range d.Items {
			page := ""
			if it.PageID != "" {
				page = fmt.Sprintf(" · [page](/api/v1/deliveries/pages/%s)", it.PageID)
			}
			b.WriteString(fmt.Sprintf("| %d | %s | %s | %s%s | %s |\n",
				i+1, it.Title, statusBadge(it.Status), it.RunID, page,
				it.At.UTC().Format("15:04:05")))
		}
	}
	b.WriteString(fmt.Sprintf("\n> 生成时间：%s\n", time.Now().UTC().Format("2006-01-02 15:04:05 UTC")))
	return title, b.String()
}

func statusBadge(s string) string {
	switch s {
	case "ok":
		return "✅ ok"
	case "failed":
		return "❌ failed"
	case "denied":
		return "⛔ denied"
	case "timeout":
		return "⏱ timeout"
	}
	return s
}

// tplRunEvidence Run 证据链文档。
func tplRunEvidence(d ReportData) (string, string) {
	title := fmt.Sprintf("证据链 · %s · %s", d.BotName, d.Date)
	var b strings.Builder
	b.WriteString(fmt.Sprintf("# Run 证据链（%s）\n\n", d.Date))
	b.WriteString(fmt.Sprintf("- **Bot**：%s（%s）\n- **Run 数**：%d\n\n", d.BotName, d.BotID, len(d.Runs)))

	for i, rn := range d.Runs {
		b.WriteString(fmt.Sprintf("## Run %d：%s\n\n", i+1, rn.RunID))
		b.WriteString(fmt.Sprintf("- 输入：%s\n", firstLineMD(rn.Input)))
		b.WriteString(fmt.Sprintf("- 停止原因：`%s`\n", rn.StopReason))
		b.WriteString(fmt.Sprintf("- 步骤数：%d\n", rn.Steps))
		b.WriteString(fmt.Sprintf("- Token：in %d / out %d\n", rn.TokensIn, rn.TokensOut))
		b.WriteString(fmt.Sprintf("- 成本：$%.4f\n", rn.CostUSD))
		if rn.Output != "" {
			b.WriteString("\n<details><summary>输出摘要</summary>\n\n")
			b.WriteString(summarizeMD(rn.Output, 400))
			b.WriteString("\n\n</details>\n\n")
		}
	}
	return title, b.String()
}

func firstLineMD(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return summarizeMD(s, 80)
}

func summarizeMD(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}
