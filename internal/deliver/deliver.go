// Package deliver implements P1-4 structured deliverables: per-bot daily
// Follow Cards (每日巡检卡) and Markdown→HTML Pages. 交付物按
// space/bot/date 落盘，API 直接暴露 JSON 与渲染后的 HTML。
package deliver

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// CardItem is one entry on a bot's daily card.
type CardItem struct {
	RunID  string    `json:"runId"`
	Title  string    `json:"title"`
	Status string    `json:"status"` // ok | failed | denied | timeout
	Detail string    `json:"detail,omitempty"`
	At     time.Time `json:"at"`
	PageID string    `json:"pageId,omitempty"` // linked Page when present
	Source string    `json:"source"`           // "run" | "routine:<id>"
}

// Card is the daily follow card for one bot.
type Card struct {
	Date        string     `json:"date"` // YYYY-MM-DD (UTC)
	SpaceID     string     `json:"spaceId"`
	BotID       string     `json:"botId"`
	GeneratedAt time.Time  `json:"generatedAt"`
	Items       []CardItem `json:"items"`
}

// Page is a Markdown-rendered HTML document.
type Page struct {
	ID      string    `json:"id"`
	Title   string    `json:"title"`
	SpaceID string    `json:"spaceId"`
	BotID   string    `json:"botId"`
	Date    string    `json:"date"`
	HTML    string    `json:"-"`
	Created time.Time `json:"created"`
}

// ErrNotFound is returned for missing pages.
var ErrNotFound = errors.New("page not found")

// Store persists cards and pages under <root>/deliveries/.
type Store struct {
	root string
	mu   sync.Mutex
}

func NewStore(root string) *Store { return &Store{root: root} }

func (s *Store) cardPath(spaceID, botID, date string) string {
	return filepath.Join(s.root, "deliveries", spaceID, botID, "cards", date+".json")
}

func (s *Store) pagePath(id string) string {
	return filepath.Join(s.root, "deliveries", "pages", id+".html")
}

func (s *Store) metaPath(id string) string {
	return filepath.Join(s.root, "deliveries", "pages", id+".meta.json")
}

// AppendCard loads (or creates) the bot's card for the item's date and appends.
func (s *Store) AppendCard(spaceID, botID string, item CardItem) (*Card, error) {
	date := item.At.UTC().Format("2006-01-02")
	s.mu.Lock()
	defer s.mu.Unlock()
	card := &Card{Date: date, SpaceID: spaceID, BotID: botID}
	if b, err := os.ReadFile(s.cardPath(spaceID, botID, date)); err == nil {
		if err := jsonUnmarshal(b, card); err != nil {
			return nil, err
		}
	}
	card.GeneratedAt = time.Now().UTC()
	card.Items = append(card.Items, item)
	b, err := jsonMarshal(card)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(s.cardPath(spaceID, botID, date)), 0o755); err != nil {
		return nil, err
	}
	return card, os.WriteFile(s.cardPath(spaceID, botID, date), b, 0o644)
}

// GetCard returns the bot's card for date ("" => today UTC).
func (s *Store) GetCard(spaceID, botID, date string) (*Card, error) {
	if date == "" {
		date = time.Now().UTC().Format("2006-01-02")
	}
	b, err := os.ReadFile(s.cardPath(spaceID, botID, date))
	if err != nil {
		return nil, ErrNotFound
	}
	card := &Card{Date: date, SpaceID: spaceID, BotID: botID}
	if err := jsonUnmarshal(b, card); err != nil {
		return nil, err
	}
	return card, nil
}

// ListCardDates returns dates that have a card for the bot (ascending).
func (s *Store) ListCardDates(spaceID, botID string) ([]string, error) {
	dir := filepath.Join(s.root, "deliveries", spaceID, botID, "cards")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []string{}, nil
		}
		return nil, err
	}
	dates := []string{}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			dates = append(dates, strings.TrimSuffix(e.Name(), ".json"))
		}
	}
	sort.Strings(dates)
	return dates, nil
}

// SavePage renders markdown and stores the HTML file; returns the page.
func (s *Store) SavePage(spaceID, botID, title, markdown string) (*Page, error) {
	id := newPageID()
	p := &Page{
		ID: id, Title: title, BotID: botID,
		Date:    time.Now().UTC().Format("2006-01-02"),
		HTML:    RenderHTML(title, markdown),
		Created: time.Now().UTC(),
	}
	if err := os.MkdirAll(filepath.Dir(s.pagePath(id)), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(s.pagePath(id), []byte(p.HTML), 0o644); err != nil {
		return nil, err
	}
	// index meta (space/bot 归属，供列表与权限过滤)
	meta := s.metaPath(id)
	if err := os.WriteFile(meta, mustJSON(map[string]string{
		"id": p.ID, "spaceId": spaceID, "botId": botID,
		"title": p.Title, "date": p.Date, "created": p.Created.Format(time.RFC3339),
	}), 0o644); err != nil {
		return nil, err
	}
	return p, nil
}

// GetPage returns the rendered HTML (meta + body).
func (s *Store) GetPage(id string) (*Page, error) {
	b, err := os.ReadFile(s.pagePath(id))
	if err != nil {
		return nil, ErrNotFound
	}
	p := &Page{ID: id, HTML: string(b)}
	if mb, err := os.ReadFile(s.metaPath(id)); err == nil {
		var meta map[string]string
		if err := jsonUnmarshal(mb, &meta); err == nil {
			p.Title, p.BotID, p.Date, p.SpaceID = meta["title"], meta["botId"], meta["date"], meta["spaceId"]
			if ts, err := time.Parse(time.RFC3339, meta["created"]); err == nil {
				p.Created = ts
			}
		}
	}
	return p, nil
}

// ListPages returns page metadata, optionally filtered by bot (all spaces of caller must be checked by API layer).
func (s *Store) ListPages(spaceID, botID string) ([]map[string]string, error) {
	dir := filepath.Join(s.root, "deliveries", "pages")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []map[string]string{}, nil
		}
		return nil, err
	}
	out := []map[string]string{}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".meta.json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var meta map[string]string
		if jsonUnmarshal(b, &meta) != nil {
			continue
		}
		if spaceID != "" && meta["spaceId"] != spaceID {
			continue
		}
		if botID != "" && meta["botId"] != botID {
			continue
		}
		out = append(out, meta)
	}
	sort.Slice(out, func(i, j int) bool { return out[i]["date"]+out[i]["id"] > out[j]["date"]+out[j]["id"] })
	return out, nil
}

var pageIDRe = regexp.MustCompile(`[^a-z0-9]+`)

func newPageID() string {
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	return fmt.Sprintf("pg-%s", hex.EncodeToString(rnd[:])) // pg-<8hex>
}

// ---------- Markdown → HTML (minimal, dependency-free) ----------

var (
	mdBold   = regexp.MustCompile(`\*\*([^*]+)\*\*`)
	mdCode   = regexp.MustCompile("`([^`]+)`")
	mdEscape = regexp.MustCompile(`<[^>]*>`)
)

// RenderHTML wraps rendered markdown in a styled standalone document.
func RenderHTML(title, markdown string) string {
	var b strings.Builder
	b.WriteString("<!doctype html><html lang=\"zh\"><head><meta charset=\"utf-8\">")
	b.WriteString("<meta name=\"viewport\" content=\"width=device-width,initial-scale=1\">")
	b.WriteString("<title>" + htmlEsc(title) + "</title><style>")
	b.WriteString("body{font-family:-apple-system,'PingFang SC',sans-serif;max-width:720px;margin:40px auto;padding:0 20px;line-height:1.7;color:#1a1a1a}")
	b.WriteString("h1,h2,h3{border-bottom:1px solid #e5e5e5;padding-bottom:.3em}code{background:#f4f4f4;padding:.15em .35em;border-radius:4px;font-size:.92em}")
	b.WriteString("pre{background:#f4f4f4;padding:12px;border-radius:8px;overflow-x:auto}table{border-collapse:collapse}td,th{border:1px solid #ddd;padding:6px 10px}")
	b.WriteString("li{margin:.2em 0}footer{margin-top:40px;color:#999;font-size:.85em;border-top:1px solid #eee;padding-top:12px}")
	b.WriteString("</style></head><body>")
	b.WriteString(RenderMarkdown(markdown))
	b.WriteString("<footer>lafaking · 结构化交付 · " + time.Now().UTC().Format("2006-01-02 15:04 UTC") + "</footer>")
	b.WriteString("</body></html>")
	return b.String()
}

// RenderMarkdown converts a small markdown subset: headings, lists, fenced
// code, bold, inline code, paragraphs. 无外部依赖，覆盖交付场景常用语法。
func RenderMarkdown(md string) string {
	var b strings.Builder
	lines := strings.Split(md, "\n")
	inCode, inList := false, false
	flushList := func() {
		if inList {
			b.WriteString("</ul>")
			inList = false
		}
	}
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		switch {
		case strings.HasPrefix(line, "```"):
			if inCode {
				b.WriteString("</code></pre>")
				inCode = false
			} else {
				flushList()
				b.WriteString("<pre><code>")
				inCode = true
			}
		case inCode:
			b.WriteString(htmlEsc(line) + "\n")
		case strings.HasPrefix(line, "#"):
			flushList()
			level, text := 1, line
			for len(text) > 0 && text[0] == '#' && level <= 3 {
				level++
				text = text[1:]
			}
			level--
			text = strings.TrimSpace(text)
			b.WriteString(fmt.Sprintf("<h%d>%s</h%d>", level, inline(text), level))
		case strings.HasPrefix(line, "- "):
			if !inList {
				flushList()
				b.WriteString("<ul>")
				inList = true
			}
			b.WriteString("<li>" + inline(strings.TrimPrefix(line, "- ")) + "</li>")
		case strings.TrimSpace(line) == "":
			flushList()
		default:
			flushList()
			b.WriteString("<p>" + inline(line) + "</p>")
		}
	}
	flushList()
	if inCode {
		b.WriteString("</code></pre>")
	}
	return b.String()
}

func inline(s string) string {
	s = mdEscape.ReplaceAllString(s, "")
	s = mdBold.ReplaceAllString(s, "<strong>$1</strong>")
	s = mdCode.ReplaceAllString(s, "<code>$1</code>")
	return s
}

func htmlEsc(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&#34;")
	return r.Replace(s)
}
