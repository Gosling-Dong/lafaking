// templates_api.go exposes P2-2 templated pages over REST.
package server

import (
	"encoding/json"
	"net/http"

	"github.com/Gosling-Dong/lafaking/internal/deliver"
)

// handleListTemplates: GET /api/v1/deliveries/templates
func (s *Server) handleListTemplates(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, 200, deliver.TemplateMetas())
}

// handleRenderPage: POST /api/v1/deliveries/pages/render
// {"botId":"demo","template":"daily-inspection","date":"2026-12-29"(可选)}
// 从当日巡检卡构建数据并按模板渲染落盘，返回 Page 元数据。
func (s *Server) handleRenderPage(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	var req struct {
		BotID    string `json:"botId"`
		Template string `json:"template"`
		Date     string `json:"date"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.BotID == "" || req.Template == "" {
		s.apiError(w, http.StatusBadRequest, "botId and template required")
		return
	}
	bot, err := s.store.GetBot(u.SpaceID, req.BotID)
	if err != nil {
		s.apiError(w, http.StatusForbidden, err.Error())
		return
	}
	card, err := s.deliveries.GetCard(u.SpaceID, req.BotID, req.Date)
	if err != nil {
		s.apiError(w, http.StatusNotFound, "no card for this date")
		return
	}
	page, err := s.deliveries.SaveTemplatedPage(u.SpaceID, req.Template, deliver.ReportData{
		BotID: bot.ID, BotName: bot.Name, Date: card.Date, Items: card.Items,
	})
	if err != nil {
		s.apiError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, page)
}
