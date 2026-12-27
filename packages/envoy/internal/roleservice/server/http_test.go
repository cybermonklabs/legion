package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/metrics"
)

func TestHealthRemainsAvailableBeforeAuthorityAndReadinessDoesNot(t *testing.T) {
	supervisor := New(Config{Values: Values{Listen: ":9040"}, Metrics: metrics.New()})
	for _, row := range []struct {
		path string
		want int
	}{{"/healthz", 200}, {"/readyz", 503}, {"/metrics", 200}} {
		request := httptest.NewRequest(http.MethodGet, row.path, nil)
		answer := httptest.NewRecorder()
		supervisor.Handler().ServeHTTP(answer, request)
		if answer.Code != row.want {
			t.Fatalf("%s = %d, want %d: %s", row.path, answer.Code, row.want, answer.Body.String())
		}
		if row.path == "/readyz" {
			var health struct {
				Ready      bool   `json:"ready"`
				Generation uint64 `json:"generation"`
			}
			if err := json.Unmarshal(answer.Body.Bytes(), &health); err != nil {
				t.Fatal(err)
			}
			if health.Ready || health.Generation != 0 {
				t.Fatal("missing authority was reported ready")
			}
		}
	}
}
