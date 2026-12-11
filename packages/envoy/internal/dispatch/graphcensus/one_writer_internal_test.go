package graphcensus

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// OneWriterArchitectureRepo is the source the atomicity proof imports through the real importer.
const OneWriterArchitectureRepo = "one-writer/architecture"

const oneWriterArchitectureCommit = "1111111111111111111111111111111111111111"

var oneWriterArchitectureFiles = map[string]string{
	"server.md": "---\ntitle: Server\n---\nThe server.\n",
	"api.md":    "---\ntitle: HTTP API\nparent: server\ndepends_on: [store]\npaths: [internal/api]\n---\nThe API.\n",
	"store.md":  "---\ntitle: Store\nexternal: true\n---\nThe store.\n",
}

// All fake App clients of this proof use one key, not one RSA generation per source or database.
var oneWriterAppKey = sync.OnceValues(func() (string, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})), nil
})

// OneWriterImporter supplies a fake GitHub transport, not a fake projection writer: Sync still
// executes architecture.Importer's ordinary transaction and event path under the injected errors.
func OneWriterImporter(t *testing.T, database *store.Store, installation int64) *architecture.Importer {
	t.Helper()
	encode := func(w http.ResponseWriter, value any) {
		if err := json.NewEncoder(w).Encode(value); err != nil {
			t.Errorf("encode the architecture fixture: %v", err)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		encode(w, map[string]any{"id": installation, "app_slug": "dispatch-test", "permissions": map[string]string{"contents": "read"}})
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		encode(w, map[string]any{"token": "ghs_one_writer_fixture", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{branch}", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") == "application/vnd.github.sha" {
			w.Header().Set("Content-Type", "application/vnd.github.sha")
			_, _ = fmt.Fprint(w, oneWriterArchitectureCommit)
			return
		}
		encode(w, map[string]any{"sha": oneWriterArchitectureCommit})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/trees/{ref}", func(w http.ResponseWriter, _ *http.Request) {
		names := make([]string, 0, len(oneWriterArchitectureFiles))
		for name := range oneWriterArchitectureFiles {
			names = append(names, name)
		}
		slices.Sort(names)
		entries := make([]map[string]any, len(names))
		for i, name := range names {
			entries[i] = map[string]any{"path": name, "mode": "100644", "type": "blob", "sha": "blob-" + name, "size": len(oneWriterArchitectureFiles[name])}
		}
		encode(w, map[string]any{"sha": "one-writer-tree", "truncated": false, "tree": entries})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/blobs/{sha}", func(w http.ResponseWriter, r *http.Request) {
		content, found := oneWriterArchitectureFiles[strings.TrimPrefix(r.PathValue("sha"), "blob-")]
		if !found {
			http.NotFound(w, r)
			return
		}
		encode(w, map[string]any{"content": base64.StdEncoding.EncodeToString([]byte(content)), "encoding": "base64"})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { githubtest.Unexpected(t, w, r) })
	key, err := oneWriterAppKey()
	if err != nil {
		t.Fatalf("make the fake App key: %v", err)
	}
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.test", PEM: key}, githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP}))
	if err != nil {
		t.Fatalf("make the architecture App client: %v", err)
	}
	importer := architecture.NewImporter(database, client, events.NewBroker())
	t.Cleanup(importer.Close)
	return importer
}
