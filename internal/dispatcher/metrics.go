package dispatcher

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/EvgFil26/segbot/internal/domain"
)

// Metrics — метрики dispatcher. nil-безопасен: в тестах можно не создавать.
type Metrics struct {
	Finished     *prometheus.CounterVec
	Duration     *prometheus.HistogramVec
	QueuePending prometheus.Gauge
	LLMRequests  *prometheus.CounterVec
}

// NewMetrics регистрирует метрики в reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		Finished: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "segbot_jobs_finished_total", Help: "Завершённые задачи по статусу и коду ошибки",
		}, []string{"status", "error_code"}),
		Duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "segbot_job_duration_seconds",
			Help:    "Длительность этапов задачи: parse, inference, total",
			Buckets: []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 4, 8, 16, 32, 64, 128},
		}, []string{"stage"}),
		QueuePending: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "segbot_queue_pending", Help: "Сообщения в segbot:jobs, не подтверждённые группой",
		}),
		LLMRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "segbot_llm_requests_total", Help: "Разборы запросов: ok, cache, shortcut, error",
		}, []string{"result"}),
	}
	reg.MustRegister(m.Finished, m.Duration, m.QueuePending, m.LLMRequests)
	return m
}

func (m *Metrics) finished(status domain.JobStatus, code domain.ErrorCode) {
	if m != nil {
		m.Finished.WithLabelValues(string(status), string(code)).Inc()
	}
}

func (m *Metrics) observeStage(stage string, d time.Duration) {
	if m != nil {
		m.Duration.WithLabelValues(stage).Observe(d.Seconds())
	}
}

// ObserveLLM — для prompt.CachedParser.Observe.
func (m *Metrics) ObserveLLM(result string) {
	if m != nil {
		m.LLMRequests.WithLabelValues(result).Inc()
	}
}
