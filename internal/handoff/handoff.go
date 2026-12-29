// Package handoff implements P2-1 file-level handoff between the paired node
// and the per-agent sandbox workspace (节点⇄沙箱交棒)。两个方向：
//
//	NodeToSandbox:  readFile(node)  → WriteFile(sandbox)
//	SandboxToNode:  ReadFile(sandbox) → writeFile(node)
//
// 所有路径必须落在工作区内（相对路径）、不得命中凭证目录黑名单；大文件按
// MaxFileBytes 截断拒绝。互斥由调用方持有的 per-bot 执行租约保证
// （server.runAgent / handoff API 均先取租约再交棒，杜绝双写）。
package handoff

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/Gosling-Dong/lafaking/internal/protocol"
	"github.com/Gosling-Dong/lafaking/internal/sandbox"
)

// NodeHub is the subset of *gateway.Hub needed for file frames.
type NodeHub interface {
	Execute(ctx context.Context, deviceID string, req protocol.HostComputerRequest, onFrame func(protocol.HostComputerFrame)) (protocol.HostComputerFrame, error)
}

// Handoff executes file-level handoffs.
type Handoff struct {
	Node         NodeHub
	SBX          sandbox.SandboxProvider
	MaxFileBytes int64 // per-file cap; 0 => 1MiB
	Timeout      time.Duration
}

func (h *Handoff) maxFileBytes() int64 {
	if h.MaxFileBytes > 0 {
		return h.MaxFileBytes
	}
	return 1 << 20 // 1MiB
}

func (h *Handoff) timeout() time.Duration {
	if h.Timeout > 0 {
		return h.Timeout
	}
	return 10 * time.Second
}

// Report summarizes one handoff operation.
type Report struct {
	Direction string   `json:"direction"` // node->sandbox | sandbox->node
	DeviceID  string   `json:"deviceId"`
	BotID     string   `json:"botId"`
	Copied    []string `json:"copied"`
	Skipped   []string `json:"skipped"` // path (reason in Errors)
	Errors    []string `json:"errors,omitempty"`
}

// SafePath validates a workspace-relative file path:
// 清洗后必须仍为相对路径、不得包含 ".."、不得命中凭证目录黑名单。
func SafePath(p string) error {
	if strings.TrimSpace(p) == "" {
		return fmt.Errorf("path is required")
	}
	if filepath.IsAbs(p) || path.IsAbs(p) || strings.HasPrefix(p, "/") {
		return fmt.Errorf("path %q must be workspace-relative", p)
	}
	clean := path.Clean(filepath.ToSlash(p))
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return fmt.Errorf("path %q escapes the workspace", p)
	}
	for _, seg := range strings.Split(clean, "/") {
		if protocol.BlockedCredentialSegments[strings.ToLower(seg)] {
			return fmt.Errorf("path %q hits a blocked credential segment (%q)", p, seg)
		}
	}
	return nil
}

func resultPayload(f protocol.HostComputerFrame) (map[string]any, error) {
	if f.Kind == protocol.FrameError {
		return nil, fmt.Errorf("node error: %s", f.Message)
	}
	if f.Kind != protocol.FrameResult || len(f.Data) == 0 {
		return nil, fmt.Errorf("unexpected frame kind %q", f.Kind)
	}
	var m map[string]any
	if err := json.Unmarshal(f.Data, &m); err != nil {
		return nil, err
	}
	return m, nil
}

// NodeToSandbox reads each path from the node and writes it into the sandbox
// workspace. 单文件失败跳过并记录，不中断整批（局部成功语义）。
func (h *Handoff) NodeToSandbox(ctx context.Context, deviceID, botID string, target sandbox.ComputerRef, paths []string) *Report {
	r := &Report{Direction: "node->sandbox", DeviceID: deviceID, BotID: botID, Copied: []string{}, Skipped: []string{}}
	actx := sandbox.AdapterContext{OperationID: "handoff-in-" + target.ID, TraceID: deviceID, BotID: botID, Ctx: ctx}

	for _, p := range paths {
		if err := SafePath(p); err != nil {
			r.Skipped = append(r.Skipped, p)
			r.Errors = append(r.Errors, err.Error())
			continue
		}
		fctx, cancel := context.WithTimeout(ctx, h.timeout())
		frame, err := h.Node.Execute(fctx, deviceID, protocol.HostComputerRequest{
			BotID: botID, Method: protocol.MethodReadFile, Path: p, MaxBytes: h.maxFileBytes(),
		}, nil)
		cancel()
		if err != nil {
			r.Skipped = append(r.Skipped, p)
			r.Errors = append(r.Errors, fmt.Sprintf("%s: %v", p, err))
			continue
		}
		payload, err := resultPayload(frame)
		if err != nil {
			r.Skipped = append(r.Skipped, p)
			r.Errors = append(r.Errors, fmt.Sprintf("%s: %v", p, err))
			continue
		}
		content, _ := payload["content"].(string)
		if int64(len(content)) > h.maxFileBytes() {
			r.Skipped = append(r.Skipped, p)
			r.Errors = append(r.Errors, fmt.Sprintf("%s: exceeds %d bytes", p, h.maxFileBytes()))
			continue
		}
		if err := h.SBX.WriteFile(target, sandbox.PortableFile{Path: p, Content: []byte(content)}, actx); err != nil {
			r.Skipped = append(r.Skipped, p)
			r.Errors = append(r.Errors, fmt.Sprintf("%s: sandbox write: %v", p, err))
			continue
		}
		r.Copied = append(r.Copied, p)
	}
	return r
}

// SandboxToNode reads each path from the sandbox workspace and writes it to
// the node via writeFile (OutgoingFile, text only).
func (h *Handoff) SandboxToNode(ctx context.Context, deviceID, botID string, source sandbox.ComputerRef, paths []string) *Report {
	r := &Report{Direction: "sandbox->node", DeviceID: deviceID, BotID: botID, Copied: []string{}, Skipped: []string{}}
	actx := sandbox.AdapterContext{OperationID: "handoff-out-" + source.ID, TraceID: deviceID, BotID: botID, Ctx: ctx}

	for _, p := range paths {
		if err := SafePath(p); err != nil {
			r.Skipped = append(r.Skipped, p)
			r.Errors = append(r.Errors, err.Error())
			continue
		}
		content, err := h.SBX.ReadFile(source, p, actx)
		if err != nil {
			r.Skipped = append(r.Skipped, p)
			r.Errors = append(r.Errors, fmt.Sprintf("%s: sandbox read: %v", p, err))
			continue
		}
		if int64(len(content)) > h.maxFileBytes() {
			r.Skipped = append(r.Skipped, p)
			r.Errors = append(r.Errors, fmt.Sprintf("%s: exceeds %d bytes", p, h.maxFileBytes()))
			continue
		}
		fctx, cancel := context.WithTimeout(ctx, h.timeout())
		frame, err := h.Node.Execute(fctx, deviceID, protocol.HostComputerRequest{
			BotID: botID, Method: protocol.MethodWriteFile,
			File: &protocol.OutgoingFile{Path: p, Content: string(content)},
		}, nil)
		cancel()
		if err != nil {
			r.Skipped = append(r.Skipped, p)
			r.Errors = append(r.Errors, fmt.Sprintf("%s: %v", p, err))
			continue
		}
		if _, err := resultPayload(frame); err != nil {
			r.Skipped = append(r.Skipped, p)
			r.Errors = append(r.Errors, fmt.Sprintf("%s: %v", p, err))
			continue
		}
		r.Copied = append(r.Copied, p)
	}
	return r
}
