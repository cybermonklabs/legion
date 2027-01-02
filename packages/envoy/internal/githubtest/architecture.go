package githubtest

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

type ArchitectureGitHub struct {
	URL string

	held        chan struct{}
	release     chan struct{}
	heldOnce    sync.Once
	releaseOnce sync.Once

	mu          sync.Mutex
	head        string
	heads       map[string]string
	commits     map[string]map[string]string
	holdBlobsOf string
	served      []string
}

func ServeArchitecture(t *testing.T, head string, commits map[string]map[string]string) *ArchitectureGitHub {
	t.Helper()
	fake := &ArchitectureGitHub{held: make(chan struct{}), release: make(chan struct{}), head: head, heads: map[string]string{}, commits: commits}
	giveUp := testwait.Context(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"id":77,"app_slug":"multiprocess","permissions":{"contents":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_multiprocess","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, r.PathValue("owner")+"/"+r.PathValue("repo"))
	})
	headOf := func(r *http.Request) string {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return cmp.Or(fake.heads[r.PathValue("owner")+"/"+r.PathValue("repo")], fake.head)
	}
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/ref/heads/{branch}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"ref":%q,"object":{"type":"commit","sha":%q}}`, "refs/heads/"+r.PathValue("branch"), headOf(r))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{branch}", func(w http.ResponseWriter, r *http.Request) {
		head := headOf(r)
		if r.Header.Get("Accept") == "application/vnd.github.sha" {
			_, _ = io.WriteString(w, head)
			return
		}
		_, _ = fmt.Fprintf(w, `{"sha":%q}`, head)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/trees/{ref}", func(w http.ResponseWriter, r *http.Request) {
		commit, dir, _ := strings.Cut(r.PathValue("ref"), ":")
		if dir == ".dispatch" {
			if err := json.NewEncoder(w).Encode(map[string]any{"sha": "dispatch-" + commit, "truncated": false, "tree": []map[string]any{
				{"path": "architecture", "mode": "040000", "type": "tree", "sha": "tree-" + commit},
			}}); err != nil {
				t.Errorf("encode .dispatch tree: %v", err)
			}
			return
		}
		fake.mu.Lock()
		files := fake.commits[commit]
		fake.mu.Unlock()
		entries := []map[string]any{}
		for _, name := range slices.Sorted(maps.Keys(files)) {
			entries = append(entries, map[string]any{
				"path": name, "mode": "100644", "type": "blob", "sha": commit + "." + name, "size": len(files[name]),
			})
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"sha": "tree-" + commit, "truncated": false, "tree": entries}); err != nil {
			t.Errorf("encode tree: %v", err)
		}
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/blobs/{sha}", func(w http.ResponseWriter, r *http.Request) {
		commit, name, _ := strings.Cut(r.PathValue("sha"), ".")
		fake.mu.Lock()
		content, ok := fake.commits[commit][name]
		hold := commit == fake.holdBlobsOf
		fake.mu.Unlock()
		if hold {
			fake.heldOnce.Do(func() { close(fake.held) })
			select {
			case <-fake.release:
			case <-r.Context().Done():
			case <-giveUp.Done():
			}
		}
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{
			"content": base64.StdEncoding.EncodeToString([]byte(content)), "encoding": "base64",
		}); err != nil {
			t.Errorf("encode blob: %v", err)
		}
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "[]")
	})
	fake.URL = Server(t, Spec{Record: fake.record, Handle: mux.ServeHTTP})
	t.Cleanup(fake.ReleaseBlobs)
	return fake
}

func (f *ArchitectureGitHub) HoldBlobs(commit string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.holdBlobsOf = commit
}

func (f *ArchitectureGitHub) MoveHead(commit string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.head = commit
}

func (f *ArchitectureGitHub) MoveHeadOf(repo, commit string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.heads[repo] = commit
}

func (f *ArchitectureGitHub) BlobsHeld() <-chan struct{} { return f.held }

func (f *ArchitectureGitHub) ReleaseBlobs() { f.releaseOnce.Do(func() { close(f.release) }) }

func (f *ArchitectureGitHub) record(r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.served = append(f.served, r.URL.Path)
}

// ReadsOf counts the requests served about repo, such as GET /repos/acme/arch/commits/main.
func (f *ArchitectureGitHub) ReadsOf(repo string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	reads := 0
	for _, path := range f.served {
		if strings.HasPrefix(path, "/repos/"+repo+"/") || path == "/repos/"+repo {
			reads++
		}
	}
	return reads
}
