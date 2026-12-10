package metrics

import (
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"time"
)

// Serve serves r's /metrics on addr, the caller's ENVOY_METRICS_ADDR. An empty address starts
// nothing and returns nil. It binds before returning, so a bind failure refuses the caller's
// start, and logs the actual address, including the port the kernel chose for port 0. The caller
// closes the returned server when its run ends.
func Serve(r *Registry, addr string) (*http.Server, error) {
	if addr == "" {
		return nil, nil
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("bind ENVOY_METRICS_ADDR: %w", err)
	}
	mux := http.NewServeMux()
	mux.Handle("/metrics", r.Handler())
	server := &http.Server{Addr: listener.Addr().String(), Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			log.Printf("metrics server stopped: %v", err)
		}
	}()
	log.Printf("metrics listening on %s", server.Addr)
	return server, nil
}
