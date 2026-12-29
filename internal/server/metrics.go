// metrics.go — Prometheus 文本格式可观测端点（零依赖计数器）。
// GET /metrics 无鉴权（仅聚合计数，无业务数据）。
package server

import (
	"fmt"
	"net/http"
	"sync/atomic"
)

// Metrics 聚合运行时计数器（进程生命周期内单调递增）。
type Metrics struct {
	RunsTotal           atomic.Int64
	RunsFailed          atomic.Int64
	RunsBudgetStopped   atomic.Int64
	RoutineFires        atomic.Int64
	RoutineFailures     atomic.Int64
	ApprovalsCreated    atomic.Int64
	ApprovalsDecided    atomic.Int64
	LeaseBusyTotal      atomic.Int64
	HandoffTotal        atomic.Int64
	HandoffFilesCopied  atomic.Int64
	NodesOnline         atomic.Int64
}

var metrics = &Metrics{}

func (m *Metrics) render() string {
	return "# TYPE lafaking_runs_total counter\n" +
		fmt.Sprintf("lafaking_runs_total %d\n", m.RunsTotal.Load()) +
		"# TYPE lafaking_runs_failed_total counter\n" +
		fmt.Sprintf("lafaking_runs_failed_total %d\n", m.RunsFailed.Load()) +
		"# TYPE lafaking_runs_budget_stopped_total counter\n" +
		fmt.Sprintf("lafaking_runs_budget_stopped_total %d\n", m.RunsBudgetStopped.Load()) +
		"# TYPE lafaking_routine_fires_total counter\n" +
		fmt.Sprintf("lafaking_routine_fires_total %d\n", m.RoutineFires.Load()) +
		"# TYPE lafaking_routine_failures_total counter\n" +
		fmt.Sprintf("lafaking_routine_failures_total %d\n", m.RoutineFailures.Load()) +
		"# TYPE lafaking_approvals_created_total counter\n" +
		fmt.Sprintf("lafaking_approvals_created_total %d\n", m.ApprovalsCreated.Load()) +
		"# TYPE lafaking_approvals_decided_total counter\n" +
		fmt.Sprintf("lafaking_approvals_decided_total %d\n", m.ApprovalsDecided.Load()) +
		"# TYPE lafaking_lease_busy_total counter\n" +
		fmt.Sprintf("lafaking_lease_busy_total %d\n", m.LeaseBusyTotal.Load()) +
		"# TYPE lafaking_handoff_total counter\n" +
		fmt.Sprintf("lafaking_handoff_total %d\n", m.HandoffTotal.Load()) +
		"# TYPE lafaking_handoff_files_copied_total counter\n" +
		fmt.Sprintf("lafaking_handoff_files_copied_total %d\n", m.HandoffFilesCopied.Load()) +
		"# TYPE lafaking_nodes_online gauge\n" +
		fmt.Sprintf("lafaking_nodes_online %d\n", m.NodesOnline.Load())
}

func handleMetrics(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = w.Write([]byte(metrics.render()))
}

// handleMetricsView 抓取时实时刷新在线节点 gauge 再输出。
func (s *Server) handleMetricsView(w http.ResponseWriter, _ *http.Request) {
	s.refreshNodeGauge()
	handleMetrics(w, nil)
}

// refreshNodeGauge 刷新在线节点数（直接读 hub 会话表，跨所有空间）。
func (s *Server) refreshNodeGauge() {
	metrics.NodesOnline.Store(int64(s.hub.CountOnline()))
}
