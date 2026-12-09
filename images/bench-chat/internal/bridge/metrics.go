package bridge

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

type metrics struct {
	reg          *prometheus.Registry
	turns        *prometheus.CounterVec
	turnDuration *prometheus.HistogramVec
	tokens       *prometheus.CounterVec
	cost         *prometheus.CounterVec
	toolCalls    *prometheus.CounterVec
	sessions     *prometheus.CounterVec
	refused      *prometheus.CounterVec
	authFailures *prometheus.CounterVec
	tasks        prometheus.Counter
	cleanups     *prometheus.CounterVec
	syncs        *prometheus.CounterVec
}

func newMetrics(l *limiter) *metrics {
	m := &metrics{
		reg: prometheus.NewRegistry(),
		turns: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "bench_chat_turns_total", Help: "Chat turns by model and outcome (ok, capped, stopped, error, limit).",
		}, []string{"model", "outcome"}),
		turnDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "bench_chat_turn_duration_seconds", Help: "Wall-clock time of a chat turn, queue excluded.",
			Buckets: []float64{5, 15, 30, 60, 120, 300, 600, 900, 1200, 1800, 2400},
		}, []string{"model", "outcome"}),
		tokens: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "bench_chat_tokens_total", Help: "Tokens reported by the CLI's result event.",
		}, []string{"model", "kind"}),
		cost: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "bench_chat_cost_usd_total", Help: "Cost the CLI reports (list price; the subscription is not billed per token).",
		}, []string{"model"}),
		toolCalls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "bench_chat_tool_calls_total", Help: "Tool calls made by chat agents.",
		}, []string{"model"}),
		sessions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "bench_chat_sessions_started_total", Help: "Turns by how they reached a session: new, resume, reseed (divergence, TTL, lost), restore.",
		}, []string{"kind"}),
		refused: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "bench_chat_refused_total", Help: "Chat requests answered without running the agent.",
		}, []string{"reason"}),
		authFailures: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "bench_chat_auth_failures_total", Help: "Requests rejected with 401.",
		}, []string{"reason"}),
		tasks: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "bench_chat_task_requests_total", Help: "Background-task requests answered locally by the bench-task decoy.",
		}),
		cleanups: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "bench_chat_cleanups_total", Help: "TTL cleanups of idle chats.",
		}, []string{"result"}),
		syncs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "bench_chat_record_syncs_total", Help: "Transcript syncs to the record (hestia).",
		}, []string{"op", "result"}),
	}
	m.reg.MustRegister(m.turns, m.turnDuration, m.tokens, m.cost, m.toolCalls, m.sessions, m.refused,
		m.authFailures, m.tasks, m.cleanups, m.syncs,
		collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "bench_chat_turns_running", Help: "Turns running now."},
			func() float64 { r, _ := l.counts(); return float64(r) }),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "bench_chat_turns_queued", Help: "Turns waiting for a slot."},
			func() float64 { _, q := l.counts(); return float64(q) }),
	)
	return m
}

func (m *metrics) handler() http.Handler {
	return promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{})
}
