// Adapter metrics describe decisions that neither peer can infer from RPC status.
package substrateadapter

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

type decisions struct {
	wait     *prometheus.HistogramVec
	rejected *prometheus.CounterVec
	bindings *prometheus.CounterVec
}

// EnableMetrics registers a private set of counters before serving requests.
func (s *Server) EnableMetrics() *prometheus.Registry {
	registry := prometheus.NewRegistry()
	s.metrics = &decisions{
		wait: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "sandbox_adapter_lock_wait_seconds", Help: "Elapsed time until lock acquisition or cancellation, excluding the operation itself.",
			Buckets: []float64{0.00001, 0.0001, 0.001, 0.01, 0.1, 0.5, 1, 5, 10, 30, 60},
		}, []string{"lock", "outcome"}),
		rejected: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "sandbox_adapter_rejections_total", Help: "Requests rejected by adapter compatibility, admission or ownership checks.",
		}, []string{"reason"}),
		bindings: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "sandbox_adapter_workspace_bindings_total", Help: "Successful CreateSandbox responses by Actor origin and workspace egress.",
		}, []string{"origin", "egress"}),
	}
	registry.MustRegister(s.metrics.rejected, s.metrics.bindings, s.metrics.wait, collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	return registry
}

func (d *decisions) reject(reason string) {
	if d != nil {
		d.rejected.WithLabelValues(reason).Inc()
	}
}

func (d *decisions) bind(origin, egress string) {
	if d != nil {
		d.bindings.WithLabelValues(origin, egress).Inc()
	}
}

func (d *decisions) observeWait(lock string, start time.Time, err error) {
	outcome := "acquired"
	if err != nil {
		outcome = "canceled"
	}
	d.wait.WithLabelValues(lock, outcome).Observe(time.Since(start).Seconds())
}
