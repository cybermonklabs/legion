package gateway_test

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/githubwire/gatewaywire"
)

// TestADatabaseOutageDegradesButServes: with its database gone, a replica still serves from the
// token and the validators it holds in memory, and says on each answer and in its metric that it
// runs without its database.
func TestADatabaseOutageDegradesButServes(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	pulls := []byte(`[{"number":5}]`)
	r.github.SetBody(http.MethodGet, "/repos/acme/widgets/pulls", http.StatusOK, nil, pulls)
	d := grant("grant-a")
	const path = "/repos/acme/widgets/pulls"

	requireSource(t, "the first read", r.read(d, path), http.StatusOK, gatewaywire.SourceGitHub)
	healthy := r.read(d, path)
	requireSource(t, "its repeat", healthy, http.StatusOK, gatewaywire.SourceRevalidated)
	if degraded := healthy.header.Get(gatewaywire.DegradedHeader); degraded != "" {
		t.Fatalf("an answer with the database up says %s: %q", gatewaywire.DegradedHeader, degraded)
	}

	r.pool.Close()
	var got answer
	if !eventually(func() bool {
		got = r.read(d, path)
		return got.header.Get(gatewaywire.DegradedHeader) != ""
	}) {
		t.Fatalf("with the database gone, the answers never said %s: the last was %d %v", gatewaywire.DegradedHeader, got.status, got.header)
	}
	requireSource(t, "a read with the database gone", got, http.StatusOK, gatewaywire.SourceRevalidated)
	if degraded := got.header.Get(gatewaywire.DegradedHeader); degraded != "database" || !bytes.Equal(got.body, pulls) {
		t.Fatalf("a read with the database gone says %s %q with body %s, want \"database\" and %s", gatewaywire.DegradedHeader, degraded, got.body, pulls)
	}
	if on := metric(t, r.gateway.registry, "github_gateway_degraded", map[string]string{"part": "database"}); on != 1 {
		t.Fatalf("github_gateway_degraded{part=\"database\"} = %v with the database gone, want 1", on)
	}
}
