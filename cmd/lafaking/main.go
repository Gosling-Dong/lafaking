// lafaking — minimal CLI for the lafaking orchestration API.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

const usage = `lafaking — persistent AI partner CLI

Usage:
  lafaking run --bot <id> "<input>"     run a task
  lafaking bots                          list bots
  lafaking runs [limit]                  list recent runs
  lafaking approvals                     list pending approvals
  lafaking approve <approvalId>          approve
  lafaking reject <approvalId>           reject
  lafaking routines list                 list routines
  lafaking routines create --bot <id> --interval <dur> [--name N] "<prompt>"
  lafaking routines pause <id>           pause a routine
  lafaking routines resume <id>          resume a routine
  lafaking routines delete <id>          delete a routine
  lafaking cards --bot <id>              get today's delivery card
  lafaking pages [botId]                 list generated Pages
  lafaking handoff --bot <id> --direction pull|push --paths a.md,b.md
                                         node⇄sandbox file handoff
  lafaking devices issue <botId> <deviceId>   create node pairing token
  lafaking devices revoke <deviceId>     revoke node token
  lafaking metrics                       Prometheus metrics snapshot

Env: LAFACING_ADDR (default http://127.0.0.1:8080), LAFACING_TOKEN (default dev-root)
`

func main() {
	if len(os.Args) < 2 {
		fmt.Print(usage)
		os.Exit(2)
	}
	addr := getenv("LAFACING_ADDR", "http://127.0.0.1:8080")
	token := getenv("LAFACING_TOKEN", "dev-root")
	c := &client{base: strings.TrimRight(addr, "/"), token: token}

	switch os.Args[1] {
	case "run":
		if len(os.Args) < 5 || os.Args[2] != "--bot" {
			fmt.Print(usage)
			os.Exit(2)
		}
		c.run(os.Args[3], strings.Join(os.Args[4:], " "))
	case "bots":
		c.bots()
	case "approvals":
		c.approvals()
	case "approve":
		need(3)
		c.decide(os.Args[2], true)
	case "reject":
		need(3)
		c.decide(os.Args[2], false)
	case "devices":
		need(4)
		switch os.Args[2] {
		case "issue":
			need(5)
			c.deviceIssue(os.Args[3], os.Args[4])
		case "revoke":
			c.deviceRevoke(os.Args[3])
		default:
			fmt.Print(usage)
			os.Exit(2)
		}
	case "routines":
		need(3)
		switch os.Args[2] {
		case "list":
			c.routines()
		case "create":
			c.routineCreate(os.Args[3:])
		case "pause":
			need(4)
			c.routinePatch(os.Args[3], `{"paused":true}`)
			fmt.Println("paused", os.Args[3])
		case "resume":
			need(4)
			c.routinePatch(os.Args[3], `{"paused":false}`)
			fmt.Println("resumed", os.Args[3])
		case "delete":
			need(4)
			c.routineDelete(os.Args[3])
		default:
			fmt.Print(usage)
			os.Exit(2)
		}
	case "runs":
		limit := "20"
		if len(os.Args) >= 3 {
			limit = os.Args[2]
		}
		c.runs(limit)
	case "cards":
		need(4)
		if os.Args[2] != "--bot" {
			fmt.Print(usage)
			os.Exit(2)
		}
		c.card(os.Args[3])
	case "pages":
		q := ""
		if len(os.Args) >= 3 {
			q = "?botId=" + os.Args[2]
		}
		c.pages(q)
	case "handoff":
		c.handoff(os.Args[2:])
	case "metrics":
		c.metrics()
	default:
		fmt.Print(usage)
		os.Exit(2)
	}
}

func need(n int) {
	if len(os.Args) < n {
		fmt.Print(usage)
		os.Exit(2)
	}
}

type client struct {
	base  string
	token string
}

func (c *client) do(method, path string, body any, out any) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.base+path, rd)
	must(err)
	req.Header.Set("X-Lafaking-Token", c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	must(err)
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		fmt.Fprintf(os.Stderr, "HTTP %d: %s\n", resp.StatusCode, raw)
		os.Exit(1)
	}
	if out != nil {
		must(json.Unmarshal(raw, out))
	} else {
		fmt.Println(string(raw))
	}
}

func (c *client) run(botID, input string) {
	var res struct {
		ID         string `json:"id"`
		Output     string `json:"output"`
		StopReason string `json:"stopReason"`
		Usage      struct {
			InputTokens  int64 `json:"inputTokens"`
			OutputTokens int64 `json:"outputTokens"`
		} `json:"usage"`
		Steps []struct {
			Kind   string `json:"kind"`
			Text   string `json:"text,omitempty"`
			Tool   string `json:"tool,omitempty"`
			Err    string `json:"err,omitempty"`
			Result any    `json:"result,omitempty"`
		} `json:"steps"`
	}
	c.do("POST", "/api/v1/runs", map[string]string{"botId": botID, "input": input}, &res)
	fmt.Printf("run %s [%s] tokens=%d+%d\n", res.ID, res.StopReason, res.Usage.InputTokens, res.Usage.OutputTokens)
	for _, s := range res.Steps {
		switch s.Kind {
		case "tool":
			fmt.Printf("  · tool %s\n", s.Tool)
			if s.Err != "" {
				fmt.Printf("      err: %s\n", s.Err)
			}
		case "approval":
			fmt.Printf("  · approval %s\n", s.Tool)
		case "error":
			fmt.Printf("  · error: %s\n", s.Err)
		default:
			fmt.Printf("  · %s\n", oneLine(s.Text))
		}
	}
	if res.Output != "" {
		fmt.Println("\n" + res.Output)
	}
}

func (c *client) bots() {
	var bots []map[string]any
	c.do("GET", "/api/v1/bots", nil, &bots)
	for _, b := range bots {
		fmt.Printf("%-12s %-12s 审批=%v\n", b["id"], b["name"], b["approvalMode"])
	}
}

func (c *client) approvals() {
	var list []map[string]any
	c.do("GET", "/api/v1/approvals", nil, &list)
	for _, a := range list {
		fmt.Printf("%s [%s] %s\n  %s (expires %s)\n", a["approvalId"], a["state"], a["botName"], a["summary"], a["expiresAt"])
	}
}

func (c *client) decide(id string, approve bool) {
	c.do("POST", "/api/v1/approvals/"+id+"/decide", map[string]bool{"approve": approve},
		map[string]string{})
	fmt.Println("decided", id, time.Now().Format(time.Kitchen))
}

func (c *client) deviceIssue(botID, deviceID string) {
	var res map[string]string
	c.do("POST", "/api/v1/devices", map[string]string{"botId": botID, "deviceId": deviceID}, &res)
	fmt.Println("device token (只显示一次):", res["token"])
	fmt.Println("节点侧: export MOSEN_DEVICE_TOKEN=\"" + res["token"] + "\"")
}

func (c *client) deviceRevoke(deviceID string) {
	c.do("DELETE", "/api/v1/devices/"+deviceID, nil, nil)
	fmt.Println("revoked", deviceID)
}

// ---------- P2/P3 capability commands ----------

func (c *client) routines() {
	var list []map[string]any
	c.do("GET", "/api/v1/routines", nil, &list)
	if len(list) == 0 {
		fmt.Println("(no routines)")
		return
	}
	for _, r := range list {
		fmt.Printf("%-20s %-10s %-14s every=%v paused=%v fails=%v next=%v\n",
			r["id"], r["spaceId"], r["name"], fmtDur(r["interval"]), r["paused"],
			r["consecutiveFailures"], r["nextRunAt"])
	}
}

// fmtDur renders a JSON number (nanoseconds) as a human duration.
func fmtDur(v any) string {
	switch n := v.(type) {
	case float64:
		return time.Duration(n).String()
	default:
		return fmt.Sprint(v)
	}
}

func (c *client) routineCreate(args []string) {
	var bot, interval, name string
	var pos []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--bot":
			i++
			bot = args[i]
		case "--interval":
			i++
			interval = args[i]
		case "--name":
			i++
			name = args[i]
		default:
			pos = append(pos, args[i])
		}
	}
	if bot == "" || interval == "" || len(pos) == 0 {
		fmt.Print(usage)
		os.Exit(2)
	}
	body := map[string]any{"botId": bot, "prompt": pos[0], "interval": interval}
	if name != "" {
		body["name"] = name
	}
	var res map[string]any
	c.do("POST", "/api/v1/routines", body, &res)
	fmt.Printf("routine %s created (next=%v)\n", res["id"], res["nextRunAt"])
}

func (c *client) routinePatch(id, raw string) {
	var rd io.Reader = strings.NewReader(raw)
	req, err := http.NewRequest(http.MethodPatch, c.base+"/api/v1/routines/"+id, rd)
	must(err)
	c.reqOK(req)
}

func (c *client) routineDelete(id string) {
	var out map[string]any
	c.do("DELETE", "/api/v1/routines/"+id, nil, &out)
	fmt.Println("deleted", out["deleted"])
}

func (c *client) runs(limit string) {
	var list []map[string]any
	c.do("GET", "/api/v1/runs?limit="+limit, nil, &list)
	if len(list) == 0 {
		fmt.Println("(no runs)")
		return
	}
	for _, r := range list {
		fmt.Printf("%-18s stop=%-10s bot=%-10s %s\n",
			str(r["id"]), strOr(r["stopReason"], "-"), str(r["botId"]), oneLine(str(r["input"])))
	}
}

func str(v any) string { return fmt.Sprint(v) }

func strOr(v any, def string) string {
	if s := fmt.Sprint(v); s != "" && s != "<nil>" {
		return s
	}
	return def
}

func (c *client) card(botID string) {
	var out map[string]any
	c.do("GET", "/api/v1/deliveries/cards?botId="+botID, nil, &out)
	b, _ := json.MarshalIndent(out, "", "  ")
	fmt.Println(string(b))
}

func (c *client) pages(q string) {
	var list []map[string]any
	c.do("GET", "/api/v1/deliveries/pages"+q, nil, &list)
	if len(list) == 0 {
		fmt.Println("(no pages)")
		return
	}
	for _, p := range list {
		fmt.Printf("%-22s bot=%-10s %s\n", p["id"], p["botId"], oneLine(fmt.Sprint(p["title"])))
	}
}

func (c *client) handoff(args []string) {
	var bot, direction string
	var paths []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--bot":
			i++
			bot = args[i]
		case "--direction":
			i++
			direction = args[i]
		case "--paths":
			i++
			paths = strings.Split(args[i], ",")
		}
	}
	if bot == "" || direction == "" || len(paths) == 0 {
		fmt.Print(usage)
		os.Exit(2)
	}
	var rep struct {
		Copied  []string `json:"copied"`
		Skipped []struct {
			Path   string `json:"path"`
			Reason string `json:"reason"`
		} `json:"skipped"`
		Errors []string `json:"errors"`
	}
	c.do("POST", "/api/v1/handoff", map[string]any{"botId": bot, "direction": direction, "paths": paths}, &rep)
	fmt.Printf("copied %d file(s)\n", len(rep.Copied))
	for _, f := range rep.Copied {
		fmt.Println("  ✓", f)
	}
	for _, s := range rep.Skipped {
		fmt.Println("  skipped", s.Path, s.Reason)
	}
	for _, e := range rep.Errors {
		fmt.Println("  err:", e)
	}
}

func (c *client) metrics() {
	req, err := http.NewRequest(http.MethodGet, c.base+"/metrics", nil)
	must(err)
	c.reqOK(req)
}

// reqOK issues req with auth headers and prints raw body.
func (c *client) reqOK(req *http.Request) {
	req.Header.Set("X-Lafaking-Token", c.token)
	resp, err := http.DefaultClient.Do(req)
	must(err)
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		fmt.Fprintf(os.Stderr, "HTTP %d: %s\n", resp.StatusCode, raw)
		os.Exit(1)
	}
	fmt.Println(string(raw))
}

func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > 120 {
		return s[:120] + "…"
	}
	return s
}

func getenv(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}
