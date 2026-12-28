package githubapp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
)

func TestReadInstallationRepositoriesByIDBypassesAndPreservesCache(t *testing.T) {
	key, pem := githubtest.Key(t)
	fake := &fakeGitHub{t: t, publicKey: &key.PublicKey, clientID: "Iv1.catalog", installationID: 7}
	fallback := fake.handler()
	repositories := []string{"acme/site_io"}
	reads := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/installation/repositories" {
			fallback.ServeHTTP(w, r)
			return
		}
		reads++
		var rows []map[string]string
		for _, name := range repositories {
			rows = append(rows, map[string]string{"full_name": name})
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{"repositories": rows}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	client, err := New(&auth.AppConfig{ClientID: fake.clientID, PEM: pem}, server.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	cached, err := client.ListInstallationRepositoriesByID(ctx, 7)
	if err != nil || !slices.Equal(cached, []string{"acme/site_io"}) {
		t.Fatalf("warm catalog: %v, %v", cached, err)
	}
	repositories = []string{"acme/site_io", "acme/site.io"}
	fresh, err := client.ReadInstallationRepositoriesByID(ctx, 7)
	if err != nil || !slices.Equal(fresh, []string{"acme/site_io", "acme/site.io"}) {
		t.Fatalf("fresh discovery read used the cached subset: %v, %v", fresh, err)
	}
	cached, err = client.ListInstallationRepositoriesByID(ctx, 7)
	if err != nil || !slices.Equal(cached, []string{"acme/site_io"}) || reads != 2 {
		t.Fatalf("fresh read changed the cache or repeated a fetch: names=%v, error=%v, HTTP reads=%d", cached, err, reads)
	}
}
