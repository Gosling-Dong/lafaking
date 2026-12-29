package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/Gosling-Dong/lafaking/internal/protocol"
)

func testServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	s := New(Config{DataRoot: t.TempDir(), ApprovalTTL: 500 * time.Millisecond})
	ts := httptest.NewServer(s.Routes())
	t.Cleanup(ts.Close)
	return s, ts
}

// api decodes JSON into `any` so both objects and arrays round-trip.
func api(t *testing.T, ts *httptest.Server, token, method, path string, body any) (int, any) {
	t.Helper()
	rd := strings.NewReader("")
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	}
	req, _ := http.NewRequest(method, ts.URL+path, rd)
	req.Header.Set("X-Lafaking-Token", token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func obj(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("expected object, got %T: %v", v, v)
	}
	return m
}

func arr(t *testing.T, v any) []any {
	t.Helper()
	a, ok := v.([]any)
	if !ok {
		t.Fatalf("expected array, got %T: %v", v, v)
	}
	return a
}

func pairNode(t *testing.T, s *Server, ts *httptest.Server, botID, deviceID string) {
	t.Helper()
	code, res := api(t, ts, DevUserToken, "POST", "/api/v1/devices",
		map[string]string{"botId": botID, "deviceId": deviceID})
	if code != 200 {
		t.Fatalf("issue device: %d %v", code, res)
	}
	token := obj(t, res)["token"].(string)
	u, _ := url.Parse(ts.URL)
	conn, err := websocket.DialConfig(&websocket.Config{
		Location: &url.URL{Scheme: "ws", Host: u.Host, Path: protocol.UserDeviceConnectPath},
		Origin:   &url.URL{Scheme: "http", Host: "127.0.0.1"},
		Version:  13,
		Header:   http.Header{"Authorization": []string{"Bearer " + token}},
	})
	if err != nil {
		t.Fatalf("node dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	go echoNodeLoop(conn)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && s.hub.Get(deviceID) == nil {
		time.Sleep(10 * time.Millisecond)
	}
	if s.hub.Get(deviceID) == nil {
		t.Fatal("node session never registered")
	}
}

func TestHealth(t *testing.T) {
	_, ts := testServer(t)
	code, body := api(t, ts, DevUserToken, "GET", "/api/v1/health", nil)
	if code != 200 || obj(t, body)["status"] != "ok" {
		t.Fatalf("health: %d %v", code, body)
	}
}

func TestAuthRequired(t *testing.T) {
	_, ts := testServer(t)
	if code, _ := api(t, ts, "wrong-token", "GET", "/api/v1/bots", nil); code != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", code)
	}
}

func TestRunAutoBotWithMemory(t *testing.T) {
	s, ts := testServer(t)
	code, v := api(t, ts, DevUserToken, "POST", "/api/v1/runs",
		map[string]string{"botId": "autopilot", "input": "整理一下今天的要点"})
	if code != 200 {
		t.Fatalf("run: %d %v", code, v)
	}
	run := obj(t, v)
	if run["stopReason"] != "completed" || run["output"] == "" {
		t.Fatalf("run bad: %+v", run)
	}
	sawMemory := false
	for _, st := range arr(t, run["steps"]) {
		m := st.(map[string]any)
		if m["kind"] == "tool" && m["tool"] == "memory_read" {
			sawMemory = true
		}
	}
	if !sawMemory {
		t.Fatal("memory_read step missing")
	}
	e, err := s.memory.Read("autopilot")
	_ = e
	if err != nil {
		t.Fatal(err)
	}
}

func TestRunAskBotApprovalFlow(t *testing.T) {
	s, ts := testServer(t)
	pairNode(t, s, ts, "demo", "dev-demo") // echo node; needed so node_execute exists

	type step struct {
		Kind string `json:"kind"`
		Tool string `json:"tool"`
		Err  string `json:"err"`
	}
	type runOut struct {
		Output     string `json:"output"`
		StopReason string `json:"stopReason"`
		Steps      []step `json:"steps"`
	}
	runCh := make(chan runOut, 1)
	go func() {
		req, _ := http.NewRequest("POST", ts.URL+"/api/v1/runs",
			strings.NewReader(`{"botId":"demo","input":"!ls"}`))
		req.Header.Set("X-Lafaking-Token", DevUserToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return
		}
		defer resp.Body.Close()
		var out runOut
		_ = json.NewDecoder(resp.Body).Decode(&out)
		runCh <- out
	}()

	// wait for approval card, approve in time (TTL=500ms)
	var approvalID string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		code, list := api(t, ts, DevUserToken, "GET", "/api/v1/approvals", nil)
		if code == 200 {
			if items := arr(t, list); len(items) > 0 {
				approvalID = obj(t, items[0])["approvalId"].(string)
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	if approvalID == "" {
		t.Fatal("approval card never appeared")
	}
	code, res := api(t, ts, DevUserToken, "POST", "/api/v1/approvals/"+approvalID+"/decide", map[string]bool{"approve": true})
	if code != 200 || obj(t, res)["state"] != "approved" {
		t.Fatalf("decide: %d %v", code, res)
	}

	out := <-runCh
	if out.StopReason != "completed" {
		t.Fatalf("run must complete after approval, got %s (%+v)", out.StopReason, out)
	}
	sawApproval, sawEcho := false, false
	for _, st := range out.Steps {
		if st.Kind == "approval" {
			sawApproval = true
		}
		if st.Kind == "tool" && st.Tool == "node_execute" && st.Err == "" {
			sawEcho = true
		}
	}
	if !sawApproval || !sawEcho {
		t.Fatalf("evidence chain wrong: approval=%v echo=%v %+v", sawApproval, sawEcho, out.Steps)
	}
}

func TestApprovalRejectBlocksRun(t *testing.T) {
	s, ts := testServer(t)
	pairNode(t, s, ts, "demo", "dev-demo2")

	type runOut struct {
		StopReason string `json:"stopReason"`
		Steps      []struct {
			Kind string `json:"kind"`
			Err  string `json:"err"`
		} `json:"steps"`
	}
	runCh := make(chan runOut, 1)
	go func() {
		req, _ := http.NewRequest("POST", ts.URL+"/api/v1/runs",
			strings.NewReader(`{"botId":"demo","input":"!rm"}`))
		req.Header.Set("X-Lafaking-Token", DevUserToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return
		}
		defer resp.Body.Close()
		var out runOut
		_ = json.NewDecoder(resp.Body).Decode(&out)
		runCh <- out
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		code, list := api(t, ts, DevUserToken, "GET", "/api/v1/approvals", nil)
		if code == 200 && len(arr(t, list)) > 0 {
			id := obj(t, arr(t, list)[0])["approvalId"].(string)
			api(t, ts, DevUserToken, "POST", "/api/v1/approvals/"+id+"/decide", map[string]bool{"approve": false})
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	out := <-runCh
	if out.StopReason != "error" {
		t.Fatalf("rejected run must surface error, got %s", out.StopReason)
	}
	denied := false
	for _, st := range out.Steps {
		if strings.Contains(st.Err, "rejected by human") {
			denied = true
		}
	}
	if !denied {
		t.Fatalf("rejection evidence missing: %+v", out.Steps)
	}
}

func TestCrossTenantForbidden(t *testing.T) {
	s, ts := testServer(t)
	s.store.CreateUser("sp-foreign", "u-foreign", "外乡人")

	code, _ := api(t, ts, "u-foreign", "POST", "/api/v1/runs",
		map[string]string{"botId": "demo", "input": "x"})
	if code != http.StatusForbidden {
		t.Fatalf("cross-space run must be 403, got %d", code)
	}
	code, bots := api(t, ts, "u-foreign", "GET", "/api/v1/bots", nil)
	if code != 200 || len(arr(t, bots)) != 0 {
		t.Fatalf("foreign space must see no bots: %d %v", code, bots)
	}
}

// TestNodePairingE2E = acceptance A1 substitute (Go node simulator; the official
// mosen-node pairing job runs in CI).
func TestNodePairingE2E(t *testing.T) {
	s, ts := testServer(t)
	pairNode(t, s, ts, "autopilot", "dev-e2e")

	code, v := api(t, ts, DevUserToken, "POST", "/api/v1/runs",
		map[string]string{"botId": "autopilot", "input": "!echo hello-node"})
	if code != 200 {
		t.Fatalf("e2e run: %d %v", code, v)
	}
	run := obj(t, v)
	if run["stopReason"] != "completed" {
		t.Fatalf("e2e run: %v", run)
	}
	found := false
	for _, st := range arr(t, run["steps"]) {
		m := st.(map[string]any)
		if m["kind"] == "tool" && m["tool"] == "node_execute" && m["err"] == nil {
			if strings.Contains(fmtSprint(m["result"]), "hello-node") {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("node_execute result missing: %v", run["steps"])
	}

	// revoke -> session gone within 5s requirement (we assert fast)
	code, _ = api(t, ts, DevUserToken, "DELETE", "/api/v1/devices/dev-e2e", nil)
	if code != 200 {
		t.Fatalf("revoke: %d", code)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && s.hub.Get("dev-e2e") != nil {
		time.Sleep(10 * time.Millisecond)
	}
	if s.hub.Get("dev-e2e") != nil {
		t.Fatal("session must be gone after revoke")
	}
}

func echoNodeLoop(conn *websocket.Conn) {
	for {
		var raw []byte
		if err := websocket.Message.Receive(conn, &raw); err != nil {
			return
		}
		var m protocol.ServerMessage
		if json.Unmarshal(raw, &m) != nil || m.Type != "request" {
			continue
		}
		echo := ""
		if m.Request != nil && m.Request.Command != nil {
			echo = strings.Join(m.Request.Command.Argv, " ")
		}
		resp, _ := json.Marshal(map[string]any{"type": "frame", "id": m.ID,
			"frame": map[string]any{"kind": "result", "data": map[string]any{"echo": echo, "exitCode": 0}}})
		_, _ = conn.Write(resp)
	}
}

func fmtSprint(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
