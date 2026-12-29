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
  lafaking approvals                     list pending approvals
  lafaking approve <approvalId>          approve
  lafaking reject <approvalId>           reject
  lafaking devices issue <botId> <deviceId>   create node pairing token
  lafaking devices revoke <deviceId>     revoke node token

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
