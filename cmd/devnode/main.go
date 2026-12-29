// devnode — 本地模拟节点（联调 Demo）：实现 mosen-node 协议的应答器，
// 用于在没有官方 node-sdk 构建环境时演示/验收网关链路。
// 用法: go run ./cmd/devnode --server http://127.0.0.1:8080 --token msn_dev_xxx [--delay 200ms]
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/websocket"

	"github.com/Gosling-Dong/lafaking/internal/protocol"
)

func main() {
	server := flag.String("server", "http://127.0.0.1:8080", "lafaking server origin")
	token := flag.String("token", "", "device token (msn_dev_...)")
	delay := flag.Duration("delay", 150*time.Millisecond, "artificial latency per request")
	flag.Parse()
	if *token == "" {
		log.Fatal("--token required")
	}
	origin, err := protocol.ParseSecureServerOrigin(*server)
	if err != nil {
		log.Fatal(err)
	}
	wsURL, _ := protocol.BuildDeviceTunnelURL(*server)
	u, _ := url.Parse(wsURL)
	conn, err := websocket.DialConfig(&websocket.Config{
		Location: u,
		Origin:   &url.URL{Scheme: origin.Scheme, Host: origin.Host},
		Version:  13,
		Header:   map[string][]string{"Authorization": {"Bearer " + *token}},
	})
	if err != nil {
		log.Fatalf("dial %s: %v", wsURL, err)
	}
	log.Printf("[devnode] paired to %s, echoing requests (+%s)", wsURL, *delay)
	for {
		var raw []byte
		if err := websocket.Message.Receive(conn, &raw); err != nil {
			log.Fatalf("closed: %v", err)
		}
		var m protocol.ServerMessage
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		switch m.Type {
		case "request":
			log.Printf("[devnode] <- %s %s", m.ID, m.Request.Method)
			go answer(conn, m, *delay)
		case "cancel":
			log.Printf("[devnode] <- cancel %s", m.ID)
		case "revoked":
			log.Printf("[devnode] !! revoked (%s)", m.Reason)
			return
		case "companion-state":
			log.Printf("[devnode] !! state=%s", m.State)
		}
	}
}

func answer(conn *websocket.Conn, m protocol.ServerMessage, delay time.Duration) {
	time.Sleep(delay)
	req := m.Request
	var out map[string]any
	switch req.Method {
	case protocol.MethodEnvironment:
		out = map[string]any{"platform": "devnode", "arch": "sim", "hostname": "devnode.local"}
	case protocol.MethodListLocalClis:
		out = map[string]any{"clis": []string{"claude", "codex", "gemini"}}
	case protocol.MethodExecute:
		stdout := strings.Join(req.Command.Argv, " ") + " (devnode simulated)"
		send(conn, m.ID, map[string]any{"kind": "stdout", "chunk": stdout + "\n"})
		out = map[string]any{"exitCode": 0}
	case protocol.MethodReadFile:
		out = map[string]any{"content": "# devnode workspace sample file\n"}
	default:
		out = map[string]any{"ok": true}
	}
	send(conn, m.ID, map[string]any{"kind": "result", "data": out})
}

func send(conn *websocket.Conn, id string, frame map[string]any) {
	raw, _ := json.Marshal(map[string]any{"type": "frame", "id": id, "frame": frame})
	if _, err := conn.Write(raw); err != nil {
		fmt.Println("send:", err)
	}
}
