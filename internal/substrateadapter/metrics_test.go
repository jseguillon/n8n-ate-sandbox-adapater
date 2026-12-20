package substrateadapter

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

func checkMetrics(t *testing.T, registry *prometheus.Registry, expected ...string) {
	t.Helper()
	response := httptest.NewRecorder()
	promhttp.HandlerFor(registry, promhttp.HandlerOpts{}).ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
	if response.Code != 200 {
		t.Fatal(response.Code)
	}
	body := response.Body.String()
	for _, line := range expected {
		if !strings.Contains(body, "\n"+line+"\n") {
			t.Errorf("missing metric %s", line)
		}
	}
	for _, value := range []string{"registry.example", "f11d5c09", "runner_id", "build failed", "1.2.3.4"} {
		if strings.Contains(body, value) {
			t.Errorf("unexpected request value %q", value)
		}
	}
}
