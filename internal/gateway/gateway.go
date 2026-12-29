// Package gateway implements the lafaking node tunnel: the server side of the
// outbound-only wss protocol consumed by the official mosen-node client.
// Endpoint: /api/v1/user-device/connect (Bearer device token).
package gateway

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/websocket"

	"github.com/Gosling-Dong/lafaking/internal/protocol"
)

// DeviceAuth resolved from a device token.
type DeviceAuth struct {
	DeviceID string
	SpaceID  string
	BotID    string
}

// TokenStore resolves bearer tokens (implemented by internal/tenant).
type TokenStore interface {
	LookupDeviceToken(token string) (DeviceAuth, error)
}

type inflightReq struct {
	onFrame  func(protocol.HostComputerFrame)
	done     chan protocol.HostComputerFrame
	created  time.Time
	deadline time.Time
}

// Session is one paired node connection.
type Session struct {
	Auth     DeviceAuth
	Conn     *websocket.Conn
	hub      *Hub
	inflight map[string]*inflightReq
	mu       sync.Mutex
	writeMu  sync.Mutex
	dead     bool
}

func (s *Session) DeviceID() string { return s.Auth.DeviceID }

func (s *Session) send(m protocol.ServerMessage) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_ = s.Conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	_, err = s.Conn.Write(raw)
	return err
}

func (s *Session) shutdown() {
	s.mu.Lock()
	already := s.dead
	s.dead = true
	pending := s.inflight
	s.inflight = map[string]*inflightReq{}
	s.mu.Unlock()
	if already {
		return
	}
	_ = s.Conn.Close()
	for id, inf := range pending {
		inf.onFrame(protocol.HostComputerFrame{Kind: protocol.FrameError, Message: "node session ended", Code: "SESSION_ENDED"})
		select {
		case inf.done <- protocol.HostComputerFrame{Kind: protocol.FrameError, Message: "node session ended", Code: "SESSION_ENDED"}:
		default:
		}
		_ = id
	}
}

// Hub owns all paired sessions and request routing.
type Hub struct {
	Tokens   TokenStore
	mu       sync.Mutex
	sessions map[string]*Session // deviceID -> session

	OnFrame            func(s *Session, reqID string, f protocol.HostComputerFrame)
	OnApprovalDecision func(s *Session, approvalID, decision string)
	OnConnect          func(s *Session)
	OnDisconnect       func(s *Session)
}

func NewHub(ts TokenStore) *Hub {
	return &Hub{Tokens: ts, sessions: map[string]*Session{}}
}

func (h *Hub) Get(deviceID string) *Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sessions[deviceID]
}

// CountOnline returns the number of currently connected node sessions.
func (h *Hub) CountOnline() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.sessions)
}

func (h *Hub) remove(deviceID string, s *Session) {
	h.mu.Lock()
	if h.sessions[deviceID] == s {
		delete(h.sessions, deviceID)
	}
	h.mu.Unlock()
}

func newRequestID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

type authKey struct{}

func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

// Handler authenticates the bearer token before upgrading, then serves the tunnel.
// Uses websocket.Server with nil Handshake so non-browser clients (undici-based
// mosen-node) that omit the Origin header can pair.
func (h *Hub) Handler() http.Handler {
	wsServer := websocket.Server{Handler: websocket.Handler(h.serveWS)}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != protocol.UserDeviceConnectPath {
			http.NotFound(w, r)
			return
		}
		auth, err := h.Tokens.LookupDeviceToken(bearerToken(r))
		if err != nil {
			w.Header().Set(protocol.UserDeviceRevokedHeader, protocol.RevokeTokenRevoked)
			http.Error(w, "invalid device token", http.StatusUnauthorized)
			return
		}
		wsServer.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), authKey{}, auth)))
	})
}

func (h *Hub) serveWS(ws *websocket.Conn) {
	auth := ws.Request().Context().Value(authKey{}).(DeviceAuth)
	s := &Session{Auth: auth, Conn: ws, hub: h, inflight: map[string]*inflightReq{}}

	// single active session per device: supersede the old one
	h.mu.Lock()
	old := h.sessions[auth.DeviceID]
	h.sessions[auth.DeviceID] = s
	h.mu.Unlock()
	if old != nil {
		_ = old.send(protocol.ServerMessage{Type: "revoked", Reason: protocol.RevokeSessionEnded})
		old.shutdown()
		if h.OnDisconnect != nil {
			h.OnDisconnect(old)
		}
	}
	if h.OnConnect != nil {
		h.OnConnect(s)
	}
	defer func() {
		s.shutdown()
		h.remove(auth.DeviceID, s)
		if h.OnDisconnect != nil {
			h.OnDisconnect(s)
		}
	}()

	_ = ws.SetReadDeadline(time.Now().Add(5 * time.Minute))
	for {
		var raw []byte
		if err := websocket.Message.Receive(ws, &raw); err != nil {
			return
		}
		_ = ws.SetReadDeadline(time.Now().Add(5 * time.Minute))
		if len(raw) > protocol.UserDeviceMaxMessageBytes {
			log.Printf("[gateway] device %s oversized message %d bytes, closing", auth.DeviceID, len(raw))
			return
		}
		msg, err := protocol.ParseClientMessage(raw)
		if err != nil {
			log.Printf("[gateway] device %s malformed message: %v, closing", auth.DeviceID, err)
			return // fail-closed on protocol violations
		}
		switch msg.Type {
		case "frame":
			h.dispatchFrame(s, msg.ID, *msg.Frame)
		case "approval-decision":
			if h.OnApprovalDecision != nil {
				h.OnApprovalDecision(s, msg.ApprovalID, msg.Decision)
			}
		}
	}
}

func (h *Hub) dispatchFrame(s *Session, reqID string, f protocol.HostComputerFrame) {
	s.mu.Lock()
	inf, ok := s.inflight[reqID]
	if ok && (f.Kind == protocol.FrameResult || f.Kind == protocol.FrameError) {
		delete(s.inflight, reqID) // terminal frame wins; duplicates dropped (idempotent)
	}
	s.mu.Unlock()
	if !ok {
		return // unknown/duplicate reqID silently dropped
	}
	if h.OnFrame != nil {
		h.OnFrame(s, reqID, f)
	}
	if inf.onFrame != nil {
		inf.onFrame(f)
	}
	if f.Kind == protocol.FrameResult || f.Kind == protocol.FrameError {
		select {
		case inf.done <- f:
		default:
		}
	}
}

// ---------- outbound request API ----------

var (
	ErrNodeOffline = errors.New("node session offline")
	ErrTimeout     = errors.New("node request timed out")
	ErrCanceled    = errors.New("node request canceled")
)

func defaultTimeoutMs(req protocol.HostComputerRequest) int64 {
	capMs := int64(0)
	switch req.Method {
	case protocol.MethodExecute:
		capMs = protocol.DefaultExecuteTimeoutMs
		if req.Command != nil && req.Command.TimeoutMs > 0 && req.Command.TimeoutMs < capMs {
			capMs = req.Command.TimeoutMs
		}
	case protocol.MethodRunLocalCli:
		capMs = protocol.DefaultLocalCLITimeoutMs
		if req.CLI != nil && req.CLI.TimeoutMs > 0 && req.CLI.TimeoutMs < capMs {
			capMs = req.CLI.TimeoutMs
		}
	default:
		capMs = 30_000
	}
	return capMs
}

// Execute sends a request to a paired node and waits for the terminal frame.
// Streaming frames (stdout/stderr) are forwarded to onFrame as they arrive.
func (h *Hub) Execute(ctx context.Context, deviceID string, req protocol.HostComputerRequest, onFrame func(protocol.HostComputerFrame)) (protocol.HostComputerFrame, error) {
	s := h.Get(deviceID)
	if s == nil {
		return protocol.HostComputerFrame{}, ErrNodeOffline
	}
	s.mu.Lock()
	if s.dead {
		s.mu.Unlock()
		return protocol.HostComputerFrame{}, ErrNodeOffline
	}
	id := newRequestID()
	timeoutMs := defaultTimeoutMs(req)
	inf := &inflightReq{
		onFrame:  onFrame,
		done:     make(chan protocol.HostComputerFrame, 1),
		created:  time.Now(),
		deadline: time.Now().Add(time.Duration(timeoutMs) * time.Millisecond),
	}
	s.inflight[id] = inf
	s.mu.Unlock()

	if err := s.send(protocol.ServerMessage{Type: "request", ID: id, Request: &req}); err != nil {
		s.mu.Lock()
		delete(s.inflight, id)
		s.mu.Unlock()
		return protocol.HostComputerFrame{}, ErrNodeOffline
	}

	timer := time.NewTimer(time.Until(inf.deadline))
	defer timer.Stop()
	select {
	case f := <-inf.done:
		if f.Kind == protocol.FrameError {
			return f, errors.New("node error: " + f.Message)
		}
		return f, nil
	case <-timer.C:
		h.Cancel(deviceID, id)
		s.mu.Lock()
		delete(s.inflight, id)
		s.mu.Unlock()
		return protocol.HostComputerFrame{}, ErrTimeout
	case <-ctx.Done():
		h.Cancel(deviceID, id)
		s.mu.Lock()
		delete(s.inflight, id)
		s.mu.Unlock()
		return protocol.HostComputerFrame{}, ErrCanceled
	}
}

// Cancel is idempotent fire-and-forget (unknown ids ignored by spec).
func (h *Hub) Cancel(deviceID, reqID string) {
	if s := h.Get(deviceID); s != nil {
		_ = s.send(protocol.ServerMessage{Type: "cancel", ID: reqID})
	}
}

// CompanionState pushes gadget state (and approval cards) to the node UI.
func (h *Hub) CompanionState(deviceID string, state string, approval *protocol.GadgetApprovalPrompt) error {
	s := h.Get(deviceID)
	if s == nil {
		return ErrNodeOffline
	}
	return s.send(protocol.ServerMessage{Type: "companion-state", State: state, Approval: approval})
}

// Revoke kills a session server-side: revoked message + hard close.
func (h *Hub) Revoke(deviceID, reason string) error {
	s := h.Get(deviceID)
	if s == nil {
		return ErrNodeOffline
	}
	if reason == "" {
		reason = protocol.RevokeTokenRevoked
	}
	err := s.send(protocol.ServerMessage{Type: "revoked", Reason: reason})
	s.shutdown()
	h.remove(deviceID, s)
	if h.OnDisconnect != nil {
		h.OnDisconnect(s)
	}
	return err
}
