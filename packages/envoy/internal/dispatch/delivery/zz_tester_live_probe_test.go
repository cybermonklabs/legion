package delivery

// Tester's throwaway live probe for cybermonklabs/legion#12476 (INFRA-8661), never committed: it
// reads one pull request's history from real GitHub through fetchCommitMessagesWithToken, as a
// results read does (a history deadline and the process's memo), and writes no Dispatch state. A
// recording transport keeps every commit sha the comparisons list, so the set read can be compared
// with git's. It runs only with TESTER_LIVE_PROBE_PR set.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

type probeRecorder struct {
	mu       sync.Mutex
	shas     map[string]struct{}
	compares []string
	pulls    []string
	rest     int
	graphql  int
}

func (r *probeRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return resp, err
	}
	body, readErr := io.ReadAll(resp.Body)
	resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(body))
	if readErr != nil {
		return resp, readErr
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if req.URL.Path == "/graphql" {
		r.graphql++
	} else {
		r.rest++
	}
	if strings.Contains(req.URL.Path, "/compare/") && resp.StatusCode == http.StatusOK {
		var page struct {
			AheadBy   *int `json:"ahead_by"`
			Total     int  `json:"total_commits"`
			MergeBase struct {
				SHA string `json:"sha"`
			} `json:"merge_base_commit"`
			Commits []struct {
				SHA string `json:"sha"`
			} `json:"commits"`
		}
		if json.Unmarshal(body, &page) == nil {
			ahead := -1
			if page.AheadBy != nil {
				ahead = *page.AheadBy
			}
			r.compares = append(r.compares, fmt.Sprintf("%s?%s status=%d ahead_by=%d total=%d merge_base=%s listed=%d",
				req.URL.Path, req.URL.RawQuery, resp.StatusCode, ahead, page.Total, page.MergeBase.SHA, len(page.Commits)))
			for _, c := range page.Commits {
				r.shas[c.SHA] = struct{}{}
			}
		}
	} else if strings.Contains(req.URL.Path, "/pulls/") {
		r.pulls = append(r.pulls, fmt.Sprintf("%s?%s status=%d", req.URL.Path, req.URL.RawQuery, resp.StatusCode))
	}
	return resp, nil
}

func TestTesterLiveProbeOfAHistoryPastGitHubsCap(t *testing.T) {
	number, _ := strconv.Atoi(os.Getenv("TESTER_LIVE_PROBE_PR"))
	if number == 0 {
		t.Skip("TESTER_LIVE_PROBE_PR is not set")
	}
	out := os.Getenv("TESTER_LIVE_PROBE_OUT")
	token := []byte(os.Getenv("TESTER_LIVE_PROBE_TOKEN"))
	if len(token) == 0 {
		t.Fatal("TESTER_LIVE_PROBE_TOKEN is not set")
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	recorder := &probeRecorder{shas: map[string]struct{}{}}
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.testerprobe", PEM: pemText}, "https://api.github.com",
		githubapp.WithHTTPClient(&http.Client{Transport: recorder}))
	if err != nil {
		t.Fatal(err)
	}
	tokenFn := func() (string, error) { return strings.TrimSpace(string(token)), nil }

	// As a results read: a 40 s history deadline (the read's GitHub deadline) and the process's
	// memo, which holds the one read past the cap; pages asked eight at a time.
	stop, cancelStop := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancelStop()
	var stops []HistoryStop
	ctx := WithHistoryDeadline(context.Background(), stop, func(s HistoryStop) { stops = append(stops, s) })
	ctx = withHistoryWidth(ctx, 8)
	memo := NewCommitHistories()
	started := time.Now()
	messages, calls, readErr := fetchCommitMessagesWithToken(ctx, clock.Real(), client, tokenFn, "cybermonklabs", "legion", number,
		historyOptions{memo: memo})
	took := time.Since(started)

	recorder.mu.Lock()
	shas := make([]string, 0, len(recorder.shas))
	for sha := range recorder.shas {
		shas = append(shas, sha)
	}
	sort.Strings(shas)
	var report strings.Builder
	fmt.Fprintf(&report, "PROBE pr=%d took=%s calls=%d rest=%d graphql=%d messages=%d distinct_listed_shas=%d err=%v stops=%+v\n",
		number, took.Round(time.Millisecond), calls, recorder.rest, recorder.graphql, len(messages), len(shas), readErr, stops)
	for _, line := range recorder.pulls {
		fmt.Fprintf(&report, "PROBE pull %s\n", line)
	}
	for i, line := range recorder.compares {
		if i < 3 || i >= len(recorder.compares)-3 || !strings.Contains(line, "page=") {
			fmt.Fprintf(&report, "PROBE compare %s\n", line)
		}
	}
	fmt.Fprintf(&report, "PROBE compare responses=%d\n", len(recorder.compares))
	recorder.mu.Unlock()
	t.Log(report.String())
	if out != "" {
		if err := os.WriteFile(out+".report.txt", []byte(report.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(out+".shas.txt", []byte(strings.Join(shas, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
