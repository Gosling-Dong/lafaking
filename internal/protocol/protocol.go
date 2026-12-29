// Package protocol is a Go port of @mosen/protocol (Apache-2.0, basionwang-bot/mosen).
// It defines the wire frames exchanged between the lafaking server and a paired
// mosen-node over wss, plus the canonical safety caps and origin validators.
//
// Deviation from upstream: ParseClientMessage implements the node->server inbound
// validation that upstream Mosen does not provide (server-side gap closed here).
package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// Canonical caps (mirror of packages/protocol/src/limits.ts).
const (
	UserDeviceConnectPath        = "/api/v1/user-device/connect"
	UserDeviceRevokedHeader      = "x-mosen-device-revoked"
	HostComputerMaxBytes         = 12 << 20
	HostComputerMaxFileBytes     = 8 << 20
	HostComputerDirectUploadMax  = 100 << 20
	HostWebFetchMaxBytes         = 2 << 20
	HostWebFetchMaxTimeoutMs     = 30_000
	UserDeviceMaxMessageBytes    = HostComputerMaxBytes + 4096
	DefaultExecuteTimeoutMs      = 120_000
	DefaultLocalCLITimeoutMs     = 600_000
	LocalCLIPromptMaxBytes       = 256 << 10
	PathMaxLen                   = 4096
	IDMaxLen                     = 64
	ApprovalIDMaxLen             = 128
	CompanionStateApprovalSumLen = 512
)

// BlockedCredentialSegments are credential directories that file helpers must never expose.
var BlockedCredentialSegments = map[string]bool{
	".ssh": true, ".gnupg": true, ".aws": true, ".kube": true,
	".netrc": true, ".npmrc": true, ".docker": true, "keychains": true,
}

// HostCommandSpec mirrors upstream HostCommandSpec.
type HostCommandSpec struct {
	Argv      []string `json:"argv"`
	Cwd       string   `json:"cwd,omitempty"`
	TimeoutMs int64    `json:"timeoutMs,omitempty"`
}

// LocalCliInvocation mirrors upstream LocalCliInvocation.
type LocalCliInvocation struct {
	ToolID    string `json:"toolId"`
	Prompt    string `json:"prompt"`
	Cwd       string `json:"cwd,omitempty"`
	ReadOnly  bool   `json:"readOnly,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
	TimeoutMs int64  `json:"timeoutMs,omitempty"`
}

// DiyHookInvocation mirrors upstream DiyHookInvocation.
type DiyHookInvocation struct {
	HookName  string         `json:"hookName"`
	Input     map[string]any `json:"input"`
	TimeoutMs int64          `json:"timeoutMs,omitempty"`
}

// OutgoingFile is a text file payload for writeFile.
type OutgoingFile struct {
	Path       string `json:"path"`
	Content    string `json:"content"`
	Executable bool   `json:"executable,omitempty"`
}

// HostComputerRequest mirrors upstream HostComputerRequest (tagged union flattened).
type HostComputerRequest struct {
	BotID    string              `json:"botId"`
	RunID    string              `json:"runId,omitempty"`
	Method   string              `json:"method"`
	Command  *HostCommandSpec    `json:"command,omitempty"`
	CLI      *LocalCliInvocation `json:"cli,omitempty"`
	Hook     *DiyHookInvocation  `json:"hook,omitempty"`
	Path     string              `json:"path,omitempty"`
	MaxBytes int64               `json:"maxBytes,omitempty"`
	File     *OutgoingFile       `json:"file,omitempty"`
}

const (
	MethodProvision     = "provision"
	MethodPrepare       = "prepare"
	MethodIsRunning     = "isRunning"
	MethodEnvironment   = "environment"
	MethodListLocalClis = "listLocalClis"
	MethodListHooks     = "listHooks"
	MethodStop          = "stop"
	MethodExecute       = "execute"
	MethodRunLocalCli   = "runLocalCli"
	MethodInvokeHook    = "invokeHook"
	MethodReadFile      = "readFile"
	MethodReadUserFile  = "readUserFile"
	MethodWriteFile     = "writeFile"
)

// MetaMethods never touch the filesystem or process table.
var MetaMethods = map[string]bool{
	MethodProvision: true, MethodPrepare: true, MethodIsRunning: true,
	MethodEnvironment: true, MethodListLocalClis: true, MethodListHooks: true, MethodStop: true,
}

// HostComputerFrame mirrors upstream stdout/stderr/result/error stream frames.
type HostComputerFrame struct {
	Kind    string          `json:"kind"` // stdout | stderr | result | error
	Chunk   string          `json:"chunk,omitempty"`
	Data    json.RawMessage `json:"data,omitempty"`
	Message string          `json:"message,omitempty"`
	Code    string          `json:"code,omitempty"`
}

const (
	FrameStdout = "stdout"
	FrameStderr = "stderr"
	FrameResult = "result"
	FrameError  = "error"
)

// GadgetCompanionState mirrors upstream gadget states.
const (
	StateIdle            = "idle"
	StateThinking        = "thinking"
	StateApprovalPending = "approval-pending"
	StateSpeaking        = "speaking"
	StateDone            = "done"
)

var companionStates = map[string]bool{StateIdle: true, StateThinking: true, StateApprovalPending: true, StateSpeaking: true, StateDone: true}

// GadgetApprovalPrompt mirrors upstream approval card payload.
type GadgetApprovalPrompt struct {
	ApprovalID     string `json:"approvalId"`
	BotName        string `json:"botName"`
	Summary        string `json:"summary"`
	CommandPreview string `json:"commandPreview,omitempty"`
	ExpiresAtISO   string `json:"expiresAtIso"`
}

// RevokeReason values.
const (
	RevokeSessionEnded = "session-ended"
	RevokeTokenRevoked = "token-revoked"
)

// ServerMessage is the server->node envelope (mirrors UserDeviceServerMessage).
type ServerMessage struct {
	Type     string                `json:"type"` // request | cancel | revoked | companion-state
	ID       string                `json:"id,omitempty"`
	Request  *HostComputerRequest  `json:"request,omitempty"`
	Reason   string                `json:"reason,omitempty"`
	State    string                `json:"state,omitempty"`
	Approval *GadgetApprovalPrompt `json:"approval,omitempty"`
}

// ClientMessage is the node->server envelope (mirrors UserDeviceClientMessage).
type ClientMessage struct {
	Type       string             `json:"type"` // frame | approval-decision
	ID         string             `json:"id,omitempty"`
	Frame      *HostComputerFrame `json:"frame,omitempty"`
	ApprovalID string             `json:"approvalId,omitempty"`
	Decision   string             `json:"decision,omitempty"` // approve | reject
}

// ParseClientMessage validates an untrusted inbound JSON message from a node.
// This is the lafaking-side counterpart of upstream parseServerMessage; upstream
// ships no equivalent, so the exact bounds here are lafaking's server contract.
func ParseClientMessage(raw []byte) (*ClientMessage, error) {
	if len(raw) > UserDeviceMaxMessageBytes {
		return nil, fmt.Errorf("message exceeds %d byte cap", UserDeviceMaxMessageBytes)
	}
	var probe struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return nil, errors.New("malformed JSON tunnel message")
	}
	switch probe.Type {
	case "frame":
		var msg struct {
			ID    string             `json:"id"`
			Frame *HostComputerFrame `json:"frame"`
		}
		if err := json.Unmarshal(raw, &msg); err != nil {
			return nil, errors.New("malformed frame message")
		}
		if err := assertNonEmpty(msg.ID, "request id", IDMaxLen); err != nil {
			return nil, err
		}
		f := msg.Frame
		if f == nil {
			return nil, errors.New("missing frame payload")
		}
		switch f.Kind {
		case FrameStdout, FrameStderr:
			if len(f.Chunk) > HostComputerMaxBytes {
				return nil, errors.New("chunk exceeds byte cap")
			}
		case FrameResult:
			if len(f.Data) > HostComputerMaxBytes {
				return nil, errors.New("result data exceeds byte cap")
			}
		case FrameError:
			if err := assertNonEmpty(f.Message, "error message", 4096); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("unknown frame kind: %q", f.Kind)
		}
		return &ClientMessage{Type: "frame", ID: msg.ID, Frame: f}, nil
	case "approval-decision":
		var msg struct {
			ApprovalID string `json:"approvalId"`
			Decision   string `json:"decision"`
		}
		if err := json.Unmarshal(raw, &msg); err != nil {
			return nil, errors.New("malformed approval-decision message")
		}
		if err := assertNonEmpty(msg.ApprovalID, "approvalId", ApprovalIDMaxLen); err != nil {
			return nil, err
		}
		if msg.Decision != "approve" && msg.Decision != "reject" {
			return nil, errors.New("invalid approval decision")
		}
		return &ClientMessage{Type: "approval-decision", ApprovalID: msg.ApprovalID, Decision: msg.Decision}, nil
	default:
		return nil, fmt.Errorf("unknown client message type: %q", probe.Type)
	}
}

// ParseServerMessage validates server->node frames against the upstream contract.
// lafaking uses it in contract tests to guarantee emitted frames would pass the
// official mosen-node parser unchanged.
func ParseServerMessage(raw []byte) (*ServerMessage, error) {
	var probe struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return nil, errors.New("malformed JSON tunnel message")
	}
	switch probe.Type {
	case "cancel":
		var msg ServerMessage
		if err := json.Unmarshal(raw, &msg); err != nil {
			return nil, err
		}
		if err := assertNonEmpty(msg.ID, "request id", IDMaxLen); err != nil {
			return nil, err
		}
		return &msg, nil
	case "revoked":
		var msg ServerMessage
		if err := json.Unmarshal(raw, &msg); err != nil {
			return nil, err
		}
		if msg.Reason != "" && msg.Reason != RevokeSessionEnded && msg.Reason != RevokeTokenRevoked {
			return nil, errors.New("invalid revoke reason")
		}
		return &msg, nil
	case "companion-state":
		var msg ServerMessage
		if err := json.Unmarshal(raw, &msg); err != nil {
			return nil, err
		}
		if !companionStates[msg.State] {
			return nil, errors.New("invalid companion state")
		}
		if msg.Approval != nil {
			a := msg.Approval
			if err := assertNonEmpty(a.ApprovalID, "approvalId", ApprovalIDMaxLen); err != nil {
				return nil, err
			}
			if err := assertNonEmpty(a.BotName, "botName", 120); err != nil {
				return nil, err
			}
			if err := assertNonEmpty(a.Summary, "summary", CompanionStateApprovalSumLen); err != nil {
				return nil, err
			}
			if err := assertNonEmpty(a.ExpiresAtISO, "expiresAtIso", 64); err != nil {
				return nil, err
			}
			a.CommandPreview = truncate(a.CommandPreview, 512)
		}
		return &msg, nil
	case "request":
		var msg ServerMessage
		if err := json.Unmarshal(raw, &msg); err != nil {
			return nil, err
		}
		if err := assertNonEmpty(msg.ID, "request id", IDMaxLen); err != nil {
			return nil, err
		}
		req := msg.Request
		if req == nil {
			return nil, errors.New("missing request payload")
		}
		if err := assertNonEmpty(req.BotID, "botId", 256); err != nil {
			return nil, err
		}
		if req.RunID != "" {
			if err := assertNonEmpty(req.RunID, "runId", 256); err != nil {
				return nil, err
			}
		}
		if err := assertNonEmpty(req.Method, "method", 64); err != nil {
			return nil, err
		}
		if MetaMethods[req.Method] {
			return &msg, nil
		}
		switch req.Method {
		case MethodExecute:
			if req.Command == nil || len(req.Command.Argv) == 0 {
				return nil, errors.New("invalid execute command argv")
			}
			for _, arg := range req.Command.Argv {
				if err := assertNonEmpty(arg, "argv item", 65_536); err != nil {
					return nil, err
				}
			}
		case MethodRunLocalCli:
			if req.CLI == nil {
				return nil, errors.New("invalid cli payload")
			}
			if err := assertNonEmpty(req.CLI.ToolID, "cli.toolId", 64); err != nil {
				return nil, err
			}
			if err := assertNonEmpty(req.CLI.Prompt, "cli.prompt", LocalCLIPromptMaxBytes); err != nil {
				return nil, err
			}
		case MethodInvokeHook:
			if req.Hook == nil || req.Hook.Input == nil {
				return nil, errors.New("invalid invokeHook payload")
			}
			if err := assertNonEmpty(req.Hook.HookName, "hook.hookName", 64); err != nil {
				return nil, err
			}
		case MethodReadFile, MethodReadUserFile:
			if err := assertNonEmpty(req.Path, "path", PathMaxLen); err != nil {
				return nil, err
			}
			if req.MaxBytes > HostComputerMaxFileBytes {
				return nil, errors.New("maxBytes exceeds cap")
			}
		case MethodWriteFile:
			if req.File == nil {
				return nil, errors.New("invalid writeFile payload")
			}
			if len(req.File.Content) > HostComputerMaxBytes {
				return nil, errors.New("file content exceeds maximum byte limit")
			}
			if err := assertNonEmpty(req.File.Path, "file.path", PathMaxLen); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("unsupported host request method: %s", req.Method)
		}
		return &msg, nil
	default:
		return nil, fmt.Errorf("unknown server message type: %q", probe.Type)
	}
}

func assertNonEmpty(v, label string, max int) error {
	if strings.TrimSpace(v) == "" {
		return fmt.Errorf("invalid %s", label)
	}
	if len(v) > max {
		return fmt.Errorf("invalid %s", label)
	}
	return nil
}

func truncate(s string, max int) string {
	if len(s) > max {
		return s[:max]
	}
	return s
}

// ParseSecureServerOrigin mirrors upstream: https required, loopback http allowed,
// no embedded credentials, origin normalized.
func ParseSecureServerOrigin(rawURL string) (*url.URL, error) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, fmt.Errorf("invalid mosen server URL: %q", rawURL)
	}
	if parsed.User != nil {
		return nil, errors.New("server URL must not embed credentials")
	}
	host := strings.Trim(parsed.Hostname(), "[]")
	isLoopback := host == "localhost" || host == "127.0.0.1" || host == "::1"
	allowed := parsed.Scheme == "https" || (parsed.Scheme == "http" && isLoopback)
	if !allowed {
		return nil, errors.New("local device pairing requires an HTTPS server origin (or localhost loopback)")
	}
	return &url.URL{Scheme: parsed.Scheme, Host: parsed.Host}, nil
}

// BuildDeviceTunnelURL mirrors buildDeviceTunnelUrl.
func BuildDeviceTunnelURL(serverURL string) (string, error) {
	origin, err := ParseSecureServerOrigin(serverURL)
	if err != nil {
		return "", err
	}
	wsScheme := "wss"
	if origin.Scheme == "http" {
		wsScheme = "ws"
	}
	return wsScheme + "://" + origin.Host + UserDeviceConnectPath, nil
}
