package main

import (
	"net"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jseguillon/n8n-ate-sandbox-adapater/internal/substrateadapter"
)

func TestMetricsListener(t *testing.T) {
	adapter := new(substrateadapter.Server)
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Close() }()
	if _, err = startMetrics(busy.Addr().String(), adapter); err == nil {
		t.Fatal("ignored bind failure")
	}
	server, err := startMetrics("127.0.0.1:0", adapter)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Close() }()
	for _, test := range []struct {
		method, path string
		code         int
	}{
		{"GET", "/metrics", 200}, {"POST", "/metrics", 405}, {"GET", "/debug/pprof/", 404},
	} {
		response := httptest.NewRecorder()
		server.Handler.ServeHTTP(response, httptest.NewRequest(test.method, test.path, nil))
		if response.Code != test.code {
			t.Fatalf("%s %s got %d", test.method, test.path, response.Code)
		}
		if test.code == 200 && !strings.Contains(response.Body.String(), "go_goroutines ") {
			t.Fatal("missing Go collector")
		}
	}
}
