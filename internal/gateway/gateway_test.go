package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/Gosling-Dong/lafaking/internal/protocol"
)

type mapTokens map[string]DeviceAuth

func (m mapTokens) LookupDeviceToken(tok string) (DeviceAuth, error) {
	if a, ok := m[tok]; ok {
		return a, nil
	}
	return DeviceAuth{}, errors.New("unknown token")
}

// fakeNode mimics mosen-node: consumes server requests, replies scripted frames.
type fakeNode struct {
	t        *testing.T
	conn     *websocket.Conn
	mu       sync.Mutex
	received []protocol.ServerMessage
}

func (n *fakeNode) send(m any) {
	raw, _ := json.Marshal(m)
	if _, err := n.conn.Write(raw); err != nil {
		n.t.Fatalf("node send: %v", err)
	}
}

func (n *fakeNode) next() protocol.ServerMessage {
	var raw []byte
	n.conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if err := websocket.Message.Receive(n.conn, &raw); err != nil {
		n.t.Fatalf("node recv: %v", err)
	}
	var m protocol.ServerMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		n.t.Fatalf("node unmarshal: %v (%s)", err, raw)
	}
	n.mu.Lock()
	n.received = append(n.received, m)
	n.mu.Unlock()
	return m
}

func testHub(t *testing.T) (*Hub, *httptest.Server) {
	h := NewHub(mapTokens{"tok-good": {DeviceID: "dev-1", SpaceID: "sp1", BotID: "bot1"}})
	mux := http.NewServeMux()
	mux.Handle(protocol.UserDeviceConnectPath, h.Handler())
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return h, srv
}

func dialNode(t *testing.T, srv *httptest.Server, token string) *fakeNode {
	conn, err := dial(wsURL(srv.URL), token)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return &fakeNode{t: t, conn: conn}
}

func parseURL(srvURL string) string {
	u, _ := url.Parse(srvURL)
	return u.Host
}

func wsURL(srvURL string) string {
	return "ws://" + parseURL(srvURL) + protocol.UserDeviceConnectPath
}

func dialConfig(wsURL, token string) *websocket.Config {
	u, _ := url.Parse(wsURL)
	return &websocket.Config{
		Location: u,
		Origin:   &url.URL{Scheme: "http", Host: "127.0.0.1"},
		Version:  13,
		Header:   http.Header{"Authorization": []string{"Bearer " + token}},
	}
}

func TestAuthRejectsBadToken(t *testing.T) {
	_, srv := testHub(t)
	resp, err := http.Get(srv.URL + protocol.UserDeviceConnectPath)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", resp.StatusCode)
	}
	if resp.Header.Get(protocol.UserDeviceRevokedHeader) == "" {
		t.Fatal("revoked header required on 401")
	}
}

func TestExecuteRoundtripAndStreaming(t *testing.T) {
	h, srv := testHub(t)
	node := dialNode(t, srv, "tok-good")

	var streamed []string
	var mu sync.Mutex
	done := make(chan struct{})
	h.OnFrame = func(_ *Session, _ string, f protocol.HostComputerFrame) {
		if f.Kind == protocol.FrameStdout {
			mu.Lock()
			streamed = append(streamed, f.Chunk)
			mu.Unlock()
		}
	}

	go func() {
		req := node.next()
		if req.Type != "request" || req.Request.Method != protocol.MethodExecute {
			t.Errorf("want execute request, got %+v", req)
			close(done)
			return
		}
		node.send(map[string]any{"type": "frame", "id": req.ID, "frame": map[string]any{"kind": "stdout", "chunk": "hello "}})
		node.send(map[string]any{"type": "frame", "id": req.ID, "frame": map[string]any{"kind": "stdout", "chunk": "world"}})
		node.send(map[string]any{"type": "frame", "id": req.ID, "frame": map[string]any{"kind": "result", "data": map[string]any{"exitCode": 0}}})
		close(done)
	}()

	final, err := h.Execute(context.Background(), "dev-1",
		protocol.HostComputerRequest{BotID: "bot1", Method: protocol.MethodExecute, Command: &protocol.HostCommandSpec{Argv: []string{"ls"}}},
		func(f protocol.HostComputerFrame) {})
	<-done
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if final.Kind != protocol.FrameResult {
		t.Fatalf("want result, got %s", final.Kind)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(streamed) != 2 || streamed[0] != "hello " {
		t.Fatalf("streamed frames wrong: %v", streamed)
	}
}

func TestCancelAndTimeout(t *testing.T) {
	h, srv := testHub(t)
	node := dialNode(t, srv, "tok-good")

	go func() {
		req := node.next()
		// node never answers; expects a cancel after server timeout
		m := node.next()
		if m.Type != "cancel" || m.ID != req.ID {
			t.Errorf("want cancel with same id, got %+v", m)
		}
	}()

	start := time.Now()
	_, err := h.Execute(context.Background(), "dev-1",
		protocol.HostComputerRequest{BotID: "bot1", Method: protocol.MethodExecute,
			Command: &protocol.HostCommandSpec{Argv: []string{"sleep"}, TimeoutMs: 120}},
		func(protocol.HostComputerFrame) {})
	if err == nil || err != ErrTimeout {
		t.Fatalf("want ErrTimeout, got %v", err)
	}
	if el := time.Since(start); el > 2*time.Second {
		t.Fatalf("timeout honored too late: %v", el)
	}
	<-time.After(100 * time.Millisecond) // let node goroutine assert cancel
}

func TestContextCancelSendsCancel(t *testing.T) {
	h, srv := testHub(t)
	node := dialNode(t, srv, "tok-good")

	go func() {
		req := node.next()
		m := node.next()
		if m.Type != "cancel" || m.ID != req.ID {
			t.Errorf("want cancel, got %+v", m)
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := h.Execute(ctx, "dev-1",
		protocol.HostComputerRequest{BotID: "bot1", Method: protocol.MethodExecute,
			Command: &protocol.HostCommandSpec{Argv: []string{"sleep"}, TimeoutMs: 10_000}},
		func(protocol.HostComputerFrame) {})
	if err != ErrCanceled {
		t.Fatalf("want ErrCanceled, got %v", err)
	}
	<-time.After(100 * time.Millisecond)
}

func TestRevokeClosesSession(t *testing.T) {
	h, srv := testHub(t)
	node := dialNode(t, srv, "tok-good")

	revoked := make(chan string, 1)
	go func() {
		m := node.next()
		revoked <- m.Type + "/" + m.Reason
	}()
	_ = h.Revoke("dev-1", protocol.RevokeTokenRevoked)
	select {
	case got := <-revoked:
		if got != "revoked/token-revoked" {
			t.Fatalf("got %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("node did not receive revoked frame")
	}
	if h.Get("dev-1") != nil {
		t.Fatal("session must be deregistered after revoke")
	}
	// offline node -> Execute fails fast
	_, err := h.Execute(context.Background(), "dev-1",
		protocol.HostComputerRequest{BotID: "b", Method: protocol.MethodEnvironment},
		func(protocol.HostComputerFrame) {})
	if err != ErrNodeOffline {
		t.Fatalf("want ErrNodeOffline, got %v", err)
	}
}

func TestDuplicateSessionSuperseded(t *testing.T) {
	h, srv := testHub(t)
	first := dialNode(t, srv, "tok-good")
	second := dialNode(t, srv, "tok-good")

	// old conn must get session-ended revoke
	old := first.next()
	if old.Type != "revoked" || old.Reason != protocol.RevokeSessionEnded {
		t.Fatalf("old session got %+v", old)
	}
	// new session works
	go func() {
		req := second.next()
		second.send(map[string]any{"type": "frame", "id": req.ID,
			"frame": map[string]any{"kind": "result", "data": map[string]any{"platform": "darwin"}}})
	}()
	final, err := h.Execute(context.Background(), "dev-1",
		protocol.HostComputerRequest{BotID: "bot1", Method: protocol.MethodEnvironment},
		func(protocol.HostComputerFrame) {})
	if err != nil || final.Kind != protocol.FrameResult {
		t.Fatalf("new session execute: %v %s", err, final.Kind)
	}
}

func TestMalformedMessageClosesConnection(t *testing.T) {
	_, srv := testHub(t)
	node := dialNode(t, srv, "tok-good")
	node.send([]byte(`{"type":"bogus-thing"}`))
	// server must close; subsequent receive should error out
	node.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var raw []byte
	if err := websocket.Message.Receive(node.conn, &raw); err == nil {
		t.Fatal("server must close connection on malformed frames")
	}
}

func TestCompanionState(t *testing.T) {
	h, srv := testHub(t)
	node := dialNode(t, srv, "tok-good")
	err := h.CompanionState("dev-1", protocol.StateApprovalPending, &protocol.GadgetApprovalPrompt{
		ApprovalID: "a1", BotName: "lafa", Summary: "run rm draft", ExpiresAtISO: "2026-12-29T15:00:00Z",
	})
	if err != nil {
		t.Fatalf("companion: %v", err)
	}
	m := node.next()
	if m.Type != "companion-state" || m.Approval == nil || m.Approval.ApprovalID != "a1" {
		t.Fatalf("got %+v", m)
	}
}
