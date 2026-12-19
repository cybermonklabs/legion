package github_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/intake/github"
	"github.com/sjawhar/envoy/internal/metrics"
)

// serveCapture writes a captured answer: its status, its headers with each api.github.com URL
// pointed at base, and its body.
func serveCapture(t testing.TB, w http.ResponseWriter, capture *http.Response, base string) {
	t.Helper()
	for name, values := range capture.Header {
		for _, value := range values {
			w.Header().Add(name, strings.ReplaceAll(value, "https://api.github.com", base))
		}
	}
	w.WriteHeader(capture.StatusCode)
	body, err := io.ReadAll(capture.Body)
	if err != nil {
		t.Error(err)
	}
	capture.Body = io.NopCloser(strings.NewReader(string(body)))
	_, _ = w.Write(body)
}

// restClient is a client of base for the reads, recorded on a recorder of its own.
func restClient(t *testing.T, base string, transport http.RoundTripper, clk clock.Clock, log *lineLog) *github.Client {
	t.Helper()
	recorder := github.NewRecorder(github.RecorderConfig{AppID: "123456", Installations: rigInstallations, Clock: clk, Logger: log.Logger(), Metrics: github.NewMetrics(metrics.New())})
	client, err := github.NewClient(github.ClientConfig{Transport: recorder.Transport(transport, github.CallRead, github.AuthInstallationToken), APIBase: base, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// The GitHub client reads a list to its last page and obeys GitHub's limits (R10, R13): a head's
// check runs across the two pages GitHub answered for it, each page by the Link header's next
// target, every check run of the list read once; and a 429 with Retry-After, a 403 that names a
// secondary limit, and an answer that leaves no request before its reset each hold the next send
// for the time GitHub names, on the client's clock.
func TestTheGitHubClientFollowsEveryPage(t *testing.T) {
	t.Parallel()
	t.Run("every page", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var served []string
		var server *httptest.Server
		server = githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			served = append(served, r.URL.RequestURI())
			mu.Unlock()
			switch {
			case r.URL.Path == "/repos/acme/proofs/commits/head/check-runs":
				serveCapture(t, w, readCapture(t, "head-two-pages-check-runs-page-1.txt"), server.URL)
			case strings.HasPrefix(r.URL.Path, "/repositories/") && r.URL.Query().Get("page") == "2":
				serveCapture(t, w, readCapture(t, "head-two-pages-check-runs-page-2.txt"), server.URL)
			default:
				githubtest.Unexpected(t, w, r)
			}
		}})
		log := &lineLog{}
		client := restClient(t, server.URL, server.Client().Transport, clock.Real(), log)
		total, read, pages := 0, map[int64]bool{}, 0
		err := client.Pages(context.Background(), "/repos/{owner}/{repo}/commits/{ref}/check-runs", "acme", "/repos/acme/proofs/commits/head/check-runs?per_page=100", func(page github.Answer) error {
			pages++
			var list struct {
				TotalCount int `json:"total_count"`
				CheckRuns  []struct {
					ID int64 `json:"id"`
				} `json:"check_runs"`
			}
			if err := json.Unmarshal(page.Body, &list); err != nil {
				return err
			}
			total = list.TotalCount
			for _, run := range list.CheckRuns {
				if read[run.ID] {
					t.Errorf("check run %d read twice", run.ID)
				}
				read[run.ID] = true
			}
			return nil
		})
		if err != nil {
			t.Fatalf("the list was not read: %v", err)
		}
		if pages != 2 || total == 0 || len(read) != total {
			t.Fatalf("read %d check runs on %d pages (served %v), want the list's %d on its 2 pages", len(read), pages, served, total)
		}
		if lines := log.Lines(t, github.CallLine, ""); len(lines) != 2 {
			t.Errorf("wrote %d call lines, want one for each page", len(lines))
		}
	})

	start := time.Unix(1796642593-30, 0).UTC()
	for _, row := range []struct {
		name, capture string
		// wait is the time GitHub names: Retry-After's, the minute a secondary limit without
		// one asks for, and the time to X-RateLimit-Reset where no request is left.
		wait time.Duration
	}{
		{"Retry-After", "ratelimit-429.txt", 60 * time.Second},
		{"a secondary limit", "ratelimit-403-secondary.txt", time.Minute},
		{"no request left before the reset", "", 30 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			clk := clocktest.New(start)
			var mu sync.Mutex
			var sent []time.Time
			server := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				sent = append(sent, clk.Now())
				first := len(sent) == 1
				mu.Unlock()
				switch {
				case first && row.capture != "":
					serveCapture(t, w, readCapture(t, row.capture), "")
				case first:
					// The last request before the reset: answered, and none left.
					w.Header().Set("X-RateLimit-Remaining", "0")
					w.Header().Set("X-RateLimit-Reset", "1796642593")
					_, _ = w.Write([]byte(`{}`))
				default:
					_, _ = w.Write([]byte(`{}`))
				}
			}})
			client := restClient(t, server.URL, server.Client().Transport, clk, &lineLog{})
			done := make(chan error, 1)
			go func() {
				_, err := client.Get(context.Background(), "/repos/{owner}/{repo}", "acme", "/repos/acme/proofs")
				if err == nil && row.capture == "" {
					_, err = client.Get(context.Background(), "/repos/{owner}/{repo}", "acme", "/repos/acme/proofs")
				}
				done <- err
			}()
			armed := clk.AwaitArmed(t, "the client's wait for the limit's end", 1)
			if got := armed[0].Sub(start); got != row.wait {
				t.Fatalf("the client waits %s, want the %s GitHub names", got, row.wait)
			}
			mu.Lock()
			early := len(sent)
			mu.Unlock()
			if early != 1 {
				t.Fatalf("sent %d calls before the limit ended, want the one GitHub limited", early)
			}
			clk.Advance(row.wait)
			if err := <-done; err != nil {
				t.Fatalf("the call after the wait failed: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(sent) != 2 || sent[1].Before(start.Add(row.wait)) {
				t.Fatalf("calls sent at %v, want the second at %s or later", sent, start.Add(row.wait))
			}
		})
	}
}
