package storetest

import (
	"os"
	"strings"
	"testing"
)

// TestServerTemplateFindsTheTemplateOpenUses: the seed's entry to the server's migrated template
// (ServerTemplate) runs Open's own find-or-make path, so once Open has resolved the template in
// this binary, ServerTemplate on the same server answers it found, under the same name, and names
// the server by its host and port alone. A server other than the one the process's template
// connection is open on is refused before any look, naming both, since that connection would
// answer for its own server.
func TestServerTemplateFindsTheTemplateOpenUses(t *testing.T) {
	t.Parallel()
	Open(t)
	templates.Lock()
	want := templates.byKey[openKey].name
	templates.Unlock()

	use, err := ServerTemplate(t.Context(), os.Getenv(DatabaseURLEnv))
	if err != nil {
		t.Fatalf("ServerTemplate on the server Open uses: %v", err)
	}
	if !use.Found || use.Name != want {
		t.Fatalf("ServerTemplate answered %+v; want the template Open uses, %s, found", use, want)
	}
	if use.Server != shared.server.Host || strings.Contains(use.Server, "@") {
		t.Errorf("ServerTemplate named the server %q; want its host and port alone, %s", use.Server, shared.server.Host)
	}
	if use.Took <= 0 {
		t.Errorf("ServerTemplate took %s; want the time of its look", use.Took)
	}

	other := "postgres://" + "nobody" + "@" + "127.0.0.1:1/postgres"
	if _, err := ServerTemplate(t.Context(), other); err == nil || !strings.Contains(err.Error(), "127.0.0.1:1") || !strings.Contains(err.Error(), shared.server.Host) {
		t.Errorf("ServerTemplate on another server answered %v; want a refusal naming 127.0.0.1:1 and %s", err, shared.server.Host)
	}
}
