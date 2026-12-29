// handoff_api.go exposes P2-1 node⇄sandbox handoff over REST. 交棒与执行共用
// per-bot 租约：先取租约再搬文件，杜绝工作区双写。
package server

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/Gosling-Dong/lafaking/internal/handoff"
)

type handoffReq struct {
	BotID     string   `json:"botId"`
	DeviceID  string   `json:"deviceId"`  // 可选；缺省取该 bot 第一个在线设备
	Direction string   `json:"direction"` // "pull" (node->sandbox) | "push" (sandbox->node)
	Paths     []string `json:"paths"`
}

func (s *Server) handleHandoff(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	var req handoffReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.BotID == "" || len(req.Paths) == 0 {
		s.apiError(w, http.StatusBadRequest, "botId and paths required")
		return
	}
	if req.Direction != "pull" && req.Direction != "push" {
		s.apiError(w, http.StatusBadRequest, "direction must be \"pull\" (node->sandbox) or \"push\" (sandbox->node)")
		return
	}
	if _, err := s.store.GetBot(u.SpaceID, req.BotID); err != nil {
		s.apiError(w, http.StatusForbidden, err.Error())
		return
	}

	// 设备归属校验：必须在同一空间且绑定同一 bot
	deviceID := req.DeviceID
	if deviceID != "" {
		d, err := s.store.GetDevice(u.SpaceID, deviceID)
		if err != nil || d.BotID != req.BotID {
			s.apiError(w, http.StatusForbidden, "device does not belong to this bot/space")
			return
		}
	} else {
		for _, d := range s.store.ListDevicesByBot(u.SpaceID, req.BotID) {
			if s.hub.Get(d.DeviceID) != nil {
				deviceID = d.DeviceID
				break
			}
		}
	}
	if deviceID == "" {
		s.apiError(w, http.StatusUnprocessableEntity, "no live paired device for this bot")
		return
	}

	// per-bot 执行租约（与 run 同一互斥域）
	runID := "handoff-" + newID("h")
	if err := s.leases.AcquireForRun(context.Background(), req.BotID, runID); err != nil {
		s.apiError(w, http.StatusConflict, "bot busy: "+err.Error())
		return
	}
	defer func() { _ = s.leases.ReleaseAfterRun(context.Background(), req.BotID, runID) }()

	ref, err := s.sbxPool.Ref(context.Background(), req.BotID)
	if err != nil {
		s.apiError(w, http.StatusInternalServerError, "sandbox provision: "+err.Error())
		return
	}

	ho := &handoff.Handoff{Node: s.hub, SBX: s.sbxPool.Provider, Timeout: 10 * time.Second}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	metrics.HandoffTotal.Add(1)
	var rep *handoff.Report
	if req.Direction == "pull" {
		rep = ho.NodeToSandbox(ctx, deviceID, req.BotID, ref, req.Paths)
	} else {
		rep = ho.SandboxToNode(ctx, deviceID, req.BotID, ref, req.Paths)
	}
	metrics.HandoffFilesCopied.Add(int64(len(rep.Copied)))
	s.refreshNodeGauge()

	status := http.StatusOK
	if len(rep.Copied) == 0 {
		status = http.StatusUnprocessableEntity // 全部失败
	}
	writeJSON(w, status, rep)
}
