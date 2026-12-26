package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

const mintClass = "POST /app/installations/{installation}/access_tokens"

// The run reads the GitHub fake's counts once the measured window opens and once it closes, so
// the budgets hold what the fake was asked in the window alone: a token mint before the window
// is in both reads, and one inside it in the second alone.
func TestTheRunReadsTheFakesCountsAtTheWindowsStartAndEnd(t *testing.T) {
	t.Parallel()
	fake, err := githubfake.New(githubfake.Options{Repositories: []string{"acme/widgets"}, Latency: githubfake.LatencyNone})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(fake)
	defer server.Close()
	client := &http.Client{Transport: &http.Transport{}, Timeout: 10 * time.Second}
	mint := func() {
		req, err := http.NewRequest(http.MethodPost, server.URL+"/app/installations/101/access_tokens", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer header.claims.signature")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	from, to := winStart, winStart.Add(time.Hour)
	var waited []time.Time
	until := func(_ context.Context, at time.Time) bool {
		waited = append(waited, at)
		mint()
		return true
	}
	got := readGitHubFakeWindow(context.Background(), client, server.URL, from, to, until)
	if got.Error != "" || got.From == nil || got.To == nil {
		t.Fatalf("the reads failed: %+v", got)
	}
	if len(waited) != 2 || !waited[0].Equal(from) || !waited[1].Equal(to) {
		t.Errorf("the reads waited for %v, want the window's start and then its end", waited)
	}
	if n := got.From.Requests[mintClass][githubfake.TokenAppJWT]; n != 1 {
		t.Errorf("the read at the window's start counted %d mints, want the 1 before it", n)
	}
	if n := got.To.Requests[mintClass][githubfake.TokenAppJWT]; n != 2 {
		t.Errorf("the read at the window's end counted %d mints, want 2", n)
	}
	if got.URL != server.URL {
		t.Errorf("the file names %q, want the fake's URL %q", got.URL, server.URL)
	}

	server.Close()
	failed := readGitHubFakeWindow(context.Background(), client, server.URL, from, to, func(context.Context, time.Time) bool { return true })
	if failed.Error == "" || failed.From != nil {
		t.Errorf("a fake that does not answer gave %+v, want the read's error and no counts", failed)
	}
}
