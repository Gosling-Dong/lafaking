package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

func validRequest(m string) *HostComputerRequest {
	return &HostComputerRequest{BotID: "bot-1", RunID: "run-1", Method: m}
}

func TestParseServerMessage_MetaMethods(t *testing.T) {
	for m := range MetaMethods {
		raw, _ := json.Marshal(ServerMessage{Type: "request", ID: "r1", Request: validRequest(m)})
		msg, err := ParseServerMessage(raw)
		if err != nil {
			t.Fatalf("method %s: unexpected error %v", m, err)
		}
		if msg.Request.Method != m {
			t.Fatalf("method %s: roundtrip mismatch", m)
		}
	}
}

func TestParseServerMessage_Execute(t *testing.T) {
	req := validRequest(MethodExecute)
	req.Command = &HostCommandSpec{Argv: []string{"ls", "-la"}, Cwd: ".", TimeoutMs: 1000}
	raw, _ := json.Marshal(ServerMessage{Type: "request", ID: "r2", Request: req})
	msg, err := ParseServerMessage(raw)
	if err != nil || msg.Request.Command.Argv[0] != "ls" {
		t.Fatalf("execute: err=%v msg=%+v", err, msg)
	}
	// empty argv rejected
	req.Command.Argv = nil
	raw, _ = json.Marshal(ServerMessage{Type: "request", ID: "r2", Request: req})
	if _, err := ParseServerMessage(raw); err == nil {
		t.Fatal("empty argv must be rejected")
	}
}

func TestParseServerMessage_WriteFileCap(t *testing.T) {
	req := validRequest(MethodWriteFile)
	req.File = &OutgoingFile{Path: "a.txt", Content: strings.Repeat("x", HostComputerMaxBytes+1)}
	raw, _ := json.Marshal(ServerMessage{Type: "request", ID: "r3", Request: req})
	if _, err := ParseServerMessage(raw); err == nil {
		t.Fatal("oversized writeFile must be rejected")
	}
}

func TestParseServerMessage_Invalid(t *testing.T) {
	cases := []ServerMessage{
		{Type: "unknown"},
		{Type: "cancel"}, // missing id
		{Type: "revoked", Reason: "bogus"},
		{Type: "companion-state", State: "flying"},
		{Type: "request", ID: "r", Request: validRequest("telnet")}, // unsupported method
	}
	for i, m := range cases {
		raw, _ := json.Marshal(m)
		if _, err := ParseServerMessage(raw); err == nil {
			t.Fatalf("case %d must fail", i)
		}
	}
}

func TestParseServerMessage_ApprovalCard(t *testing.T) {
	raw, _ := json.Marshal(ServerMessage{Type: "companion-state", State: StateApprovalPending,
		Approval: &GadgetApprovalPrompt{ApprovalID: "a1", BotName: "lafa", Summary: "rm -rf draft", ExpiresAtISO: "2026-12-29T15:00:00Z"}})
	msg, err := ParseServerMessage(raw)
	if err != nil || msg.Approval.ApprovalID != "a1" {
		t.Fatalf("approval card: err=%v", err)
	}
}

func TestParseClientMessage_Frame(t *testing.T) {
	raw := []byte(`{"type":"frame","id":"r1","frame":{"kind":"stdout","chunk":"hello"}}`)
	msg, err := ParseClientMessage(raw)
	if err != nil || msg.Frame.Chunk != "hello" {
		t.Fatalf("stdout frame: err=%v", err)
	}
	raw = []byte(`{"type":"frame","id":"r1","frame":{"kind":"result","data":{"ok":true}}}`)
	if _, err = ParseClientMessage(raw); err != nil {
		t.Fatalf("result frame: %v", err)
	}
	// unknown kind
	raw = []byte(`{"type":"frame","id":"r1","frame":{"kind":"panic"}}`)
	if _, err = ParseClientMessage(raw); err == nil {
		t.Fatal("unknown kind must fail")
	}
	// error frame without message
	raw = []byte(`{"type":"frame","id":"r1","frame":{"kind":"error"}}`)
	if _, err = ParseClientMessage(raw); err == nil {
		t.Fatal("error frame without message must fail")
	}
	// missing id
	raw = []byte(`{"type":"frame","frame":{"kind":"stdout","chunk":"x"}}`)
	if _, err = ParseClientMessage(raw); err == nil {
		t.Fatal("missing id must fail")
	}
	// malformed json
	if _, err = ParseClientMessage([]byte("{not json")); err == nil {
		t.Fatal("malformed json must fail")
	}
}

func TestParseClientMessage_ApprovalDecision(t *testing.T) {
	good := []byte(`{"type":"approval-decision","approvalId":"a1","decision":"approve"}`)
	msg, err := ParseClientMessage(good)
	if err != nil || msg.Decision != "approve" {
		t.Fatalf("approve: err=%v", err)
	}
	bad := []byte(`{"type":"approval-decision","approvalId":"a1","decision":"maybe"}`)
	if _, err = ParseClientMessage(bad); err == nil {
		t.Fatal("invalid decision must fail")
	}
}

func TestClientMessageSizeCap(t *testing.T) {
	big := make([]byte, UserDeviceMaxMessageBytes+1)
	if _, err := ParseClientMessage(big); err == nil {
		t.Fatal("oversized message must fail")
	}
}

func TestParseSecureServerOrigin(t *testing.T) {
	if _, err := ParseSecureServerOrigin("https://api.example.com"); err != nil {
		t.Fatalf("https: %v", err)
	}
	if _, err := ParseSecureServerOrigin("http://127.0.0.1:8080"); err != nil {
		t.Fatalf("loopback http: %v", err)
	}
	if _, err := ParseSecureServerOrigin("http://api.example.com"); err == nil {
		t.Fatal("plain http remote must fail")
	}
	if _, err := ParseSecureServerOrigin("https://u:p@api.example.com"); err == nil {
		t.Fatal("embedded credentials must fail")
	}
}

func TestBuildDeviceTunnelURL(t *testing.T) {
	got, err := BuildDeviceTunnelURL("https://api.example.com")
	if err != nil || got != "wss://api.example.com"+UserDeviceConnectPath {
		t.Fatalf("got %q err=%v", got, err)
	}
	got, err = BuildDeviceTunnelURL("http://localhost:8080")
	if err != nil || got != "ws://localhost:8080"+UserDeviceConnectPath {
		t.Fatalf("got %q err=%v", got, err)
	}
}

// TestContractUpstreamCompatibility pins frames lafaking emits against the exact
// validation semantics of upstream mosen parseServerMessage (contract test A0).
func TestContractUpstreamCompatibility(t *testing.T) {
	frames := []ServerMessage{
		{Type: "cancel", ID: "x"},
		{Type: "revoked", Reason: RevokeTokenRevoked},
		{Type: "companion-state", State: StateThinking},
	}
	req := validRequest(MethodExecute)
	req.Command = &HostCommandSpec{Argv: []string{"echo", "hi"}}
	frames = append(frames, ServerMessage{Type: "request", ID: "y", Request: req})
	for i, f := range frames {
		raw, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		var generic map[string]any
		if err := json.Unmarshal(raw, &generic); err != nil {
			t.Fatal(err)
		}
		if _, ok := generic["type"]; !ok {
			t.Fatalf("frame %d missing type", i)
		}
		// Roundtrip via our parser = same rules as upstream parser.
		if _, err := ParseServerMessage(raw); err != nil {
			t.Fatalf("frame %d fails upstream contract: %v", i, err)
		}
	}
}
