package citargets

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const readerHead = "1111111111111111111111111111111111111111"

type readerRun struct {
	id      int64
	attempt int
	status  string
	created time.Time
}

type readerGitHub struct {
	mu         sync.Mutex
	runs       []readerRun
	zip        []byte
	created    time.Time
	expires    time.Time
	onDownload func(g *readerGitHub)
	onListing  func(g *readerGitHub)
	storage    int
}

func (g *readerGitHub) serve(t *testing.T) http.HandlerFunc {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/acme/widgets/installation", func(w http.ResponseWriter, r *http.Request) {
		writeReaderJSON(t, w, map[string]any{"id": 7, "app_slug": "citargets-test", "permissions": map[string]string{"actions": "read"}})
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		writeReaderJSON(t, w, map[string]any{"token": "ghs_fake_7_1", "expires_at": time.Now().Add(time.Hour)})
	})
	mux.HandleFunc("GET /repos/acme/widgets/actions/workflows/ci.yaml/runs", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		rows := []map[string]any{}
		for _, run := range g.runs {
			row := map[string]any{
				"id": run.id, "run_attempt": run.attempt, "head_sha": readerHead, "event": "pull_request", "status": run.status,
				"path": ".github/workflows/ci.yaml", "head_branch": "legion/work", "created_at": run.created.Format(time.RFC3339),
				"run_started_at": run.created.Add(time.Duration(run.attempt) * time.Minute).Format(time.RFC3339),
				"updated_at":     run.created.Add(time.Hour).Format(time.RFC3339),
				"html_url":       fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%d", run.id), "conclusion": nil,
			}
			if run.status == "completed" {
				row["conclusion"] = "success"
			}
			rows = append(rows, row)
		}
		writeReaderJSON(t, w, map[string]any{"total_count": len(rows), "workflow_runs": rows})
	})
	mux.HandleFunc("GET /repos/acme/widgets/actions/runs/{run}/artifacts", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.onListing != nil {
			g.onListing(g)
		}
		writeReaderJSON(t, w, map[string]any{"total_count": 1, "artifacts": []map[string]any{{
			"id": 900, "name": bepArtifact, "size_in_bytes": len(g.zip), "expired": false,
			"digest": fmt.Sprintf("sha256:%x", sha256.Sum256(g.zip)), "created_at": g.created.Format(time.RFC3339),
			"expires_at": g.expires.Format(time.RFC3339), "workflow_run": map[string]any{"id": 500, "head_sha": readerHead},
		}}})
	})
	mux.HandleFunc("GET /repos/acme/widgets/actions/artifacts/{id}/zip", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", githubtest.URL(r, "/storage/"+r.PathValue("id")))
		w.WriteHeader(http.StatusFound)
	})
	mux.HandleFunc("GET /storage/{id}", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.onDownload != nil {
			g.onDownload(g)
		}
		if g.storage != 0 {
			http.Error(w, "unavailable", g.storage)
			return
		}
		if r.PathValue("id") != strconv.Itoa(900) {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(g.zip)
	})
	return mux.ServeHTTP
}

func writeReaderJSON(t *testing.T, w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(body); err != nil {
		t.Errorf("write the fake GitHub answer: %v", err)
	}
}

func newTestReader(t *testing.T, g *readerGitHub) *Reader {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText}, githubtest.Server(t, githubtest.Spec{Handle: g.serve(t)}))
	if err != nil || client == nil {
		t.Fatalf("new client: %v", err)
	}
	return NewReader(client)
}

func newReaderGitHub(raw []byte) *readerGitHub {
	created := time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)
	return &readerGitHub{
		runs:    []readerRun{{id: 500, attempt: 1, status: "completed", created: created}},
		zip:     raw,
		created: created.Add(20 * time.Minute),
		expires: created.Add(90 * 24 * time.Hour),
	}
}

func TestAReadThatSeesANewAttemptAfterItsDownloadKeepsNoSelectorOfTheOldOne(t *testing.T) {
	t.Parallel()
	g := newReaderGitHub(archiveBytes(t, []string{bigReport(16)}, []archiveResult{{label: archiveLabel}}))
	reader := newTestReader(t, g)
	target := Selector{Label: archiveLabel}
	if warm := reader.Read(t.Context(), "acme/widgets", readerHead, []Selector{target}); warm[target].State != Passed {
		t.Fatalf("attempt 1 passed the target, but the first read answered %+v", warm[target])
	}
	g.mu.Lock()
	g.onDownload = func(g *readerGitHub) { g.runs[0].attempt, g.runs[0].status = 2, "in_progress" }
	g.mu.Unlock()
	answers := reader.Read(t.Context(), "acme/widgets", readerHead, []Selector{target, widgetCase})
	for _, selector := range []Selector{target, widgetCase} {
		if got := answers[selector]; got.State != NoResult || !got.Pending || !strings.Contains(got.Detail, "A new attempt of ci run 500 started") {
			t.Fatalf("attempt 2 started during the download, but %s answers %+v; want no result that waits on attempt 2", selector, got)
		}
	}
}

func TestANotRunAnswerEndsWithItsArtifact(t *testing.T) {
	t.Parallel()
	g := newReaderGitHub(archiveBytes(t, []string{bigReport(16)}, []archiveResult{{label: "//pkg:other_test"}}))
	reader := newTestReader(t, g)
	answers := reader.Read(t.Context(), "acme/widgets", readerHead, []Selector{widgetCase})
	if got := answers[widgetCase]; got.State != NotRun || !got.Expires.Equal(g.expires) {
		t.Fatalf("a whole stream that did not select the target answers %+v; want NotRun that expires with its artifact at %s", got, g.expires)
	}
}

func TestAReadFromTheCacheSeesANewAttempt(t *testing.T) {
	t.Parallel()
	target := Selector{Label: archiveLabel}
	for _, row := range []struct {
		name   string
		asked  []Selector
		change func(g *readerGitHub)
	}{
		{name: "an attempt that starts while the artifacts are listed", asked: []Selector{target}, change: func(g *readerGitHub) {
			g.onListing = func(g *readerGitHub) { g.runs[0].attempt, g.runs[0].status = 2, "in_progress" }
		}},
		{name: "an attempt that starts during a download GitHub does not serve", asked: []Selector{target, widgetCase}, change: func(g *readerGitHub) {
			g.storage = http.StatusServiceUnavailable
			g.onDownload = func(g *readerGitHub) { g.runs[0].attempt, g.runs[0].status = 2, "in_progress" }
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			g := newReaderGitHub(archiveBytes(t, []string{bigReport(16)}, []archiveResult{{label: archiveLabel}}))
			reader := newTestReader(t, g)
			if warm := reader.Read(t.Context(), "acme/widgets", readerHead, []Selector{target}); warm[target].State != Passed {
				t.Fatalf("attempt 1 passed the target, but the first read answered %+v", warm[target])
			}
			g.mu.Lock()
			row.change(g)
			g.mu.Unlock()
			answers := reader.Read(t.Context(), "acme/widgets", readerHead, row.asked)
			for _, selector := range row.asked {
				if got := answers[selector]; got.State != NoResult || !got.Pending {
					t.Fatalf("attempt 2 started during the read, but %s answers %+v; want no result that waits on attempt 2", selector, got)
				}
			}
		})
	}
}
