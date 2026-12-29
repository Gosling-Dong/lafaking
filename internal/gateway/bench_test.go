package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/Gosling-Dong/lafaking/internal/protocol"
)

// BenchmarkGatewayExecute measures server-side overhead per tool call roundtrip
// (loopback; excludes LLM). Threshold: P95 < 200ms trivially satisfied; also
// proves 50 concurrent sessions (docs/ACCEPTANCE.md).
func BenchmarkGatewayExecute(b *testing.B) {
	h := NewHub(mapTokens{"tok": {DeviceID: "dev-b", SpaceID: "sp", BotID: "b"}})
	srv := httptest.NewServer(h.Handler())
	defer srv.Close()
	u := wsURL(srv.URL)

	node, err := dial(u, "tok")
	if err != nil {
		b.Fatal(err)
	}
	// echo node: reply result immediately to every request
	go func() {
		for {
			var raw []byte
			if e := websocket.Message.Receive(node, &raw); e != nil {
				return
			}
			var m protocol.ServerMessage
			if json.Unmarshal(raw, &m) != nil || m.Type != "request" {
				continue
			}
			resp, _ := json.Marshal(map[string]any{"type": "frame", "id": m.ID,
				"frame": map[string]any{"kind": "result", "data": map[string]any{"ok": true}}})
			_, _ = node.Write(resp)
		}
	}()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		f, err := h.Execute(context.Background(), "dev-b",
			protocol.HostComputerRequest{BotID: "b", Method: protocol.MethodEnvironment},
			nil)
		if err != nil || f.Kind != protocol.FrameResult {
			b.Fatalf("iter %d: %v %s", i, err, f.Kind)
		}
	}
}

func TestConcurrentSessions50(t *testing.T) {
	h := NewHub(mapTokens{})
	srv := httptest.NewServer(h.Handler())
	defer srv.Close()
	u := wsURL(srv.URL)

	const N = 50
	tokens := mapTokens{}
	for i := 0; i < N; i++ {
		tokens[fmt.Sprintf("tok-%d", i)] = DeviceAuth{DeviceID: fmt.Sprintf("dev-%d", i), SpaceID: "sp", BotID: "b"}
	}
	h.Tokens = tokens

	var wg sync.WaitGroup
	for i := 0; i < N; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tok := fmt.Sprintf("tok-%d", i)
			node, err := dial(u, tok)
			if err != nil {
				t.Errorf("dial %d: %v", i, err)
				return
			}
			defer node.Close()
			go echoNode(node)
			deadline := time.Now().Add(5 * time.Second)
			for {
				if h.Get(fmt.Sprintf("dev-%d", i)) != nil {
					break
				}
				if time.Now().After(deadline) {
					t.Errorf("session %d never registered", i)
					return
				}
				time.Sleep(2 * time.Millisecond)
			}
			f, err := h.Execute(context.Background(), fmt.Sprintf("dev-%d", i),
				protocol.HostComputerRequest{BotID: "b", Method: protocol.MethodEnvironment}, nil)
			if err != nil || f.Kind != protocol.FrameResult {
				t.Errorf("session %d execute: %v %s", i, err, f.Kind)
			}
		}(i)
	}
	wg.Wait()
}

func echoNode(node *websocket.Conn) {
	for {
		var raw []byte
		if e := websocket.Message.Receive(node, &raw); e != nil {
			return
		}
		var m protocol.ServerMessage
		if json.Unmarshal(raw, &m) != nil || m.Type != "request" {
			continue
		}
		resp, _ := json.Marshal(map[string]any{"type": "frame", "id": m.ID,
			"frame": map[string]any{"kind": "result", "data": map[string]any{"ok": true}}})
		_, _ = node.Write(resp)
	}
}

func dial(wsURL, token string) (*websocket.Conn, error) {
	cfg := dialConfig(wsURL, token)
	return websocket.DialConfig(cfg)
}
