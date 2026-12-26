//go:build natslive

package markcheck

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

type ListenerOptions struct{}

type Listener struct{ url string }

func (l *Listener) MetricsURL() string { return l.url }

func (r *Rig) StartListener(t *testing.T, member int, o ListenerOptions) *Listener {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("envoy_listener_mark_families_private 1\n"))
	}))
	t.Cleanup(server.Close)
	return &Listener{url: server.URL + "/metrics"}
}
