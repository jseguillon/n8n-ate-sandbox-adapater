// The optional scrape listener is separate from the authenticated runtime API.
package main

import (
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/jseguillon/n8n-ate-sandbox-adapater/internal/substrateadapter"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

func startMetrics(address string, adapter *substrateadapter.Server) (*http.Server, error) {
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.HandlerFor(adapter.EnableMetrics(), promhttp.HandlerOpts{MaxRequestsInFlight: 4}))
	server := &http.Server{Handler: mux, ReadTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192}
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("Metrics listener stopped", "error", err)
		}
	}()
	return server, nil
}
