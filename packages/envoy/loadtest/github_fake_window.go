package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

// githubFakeFile is the step file of the GitHub fake's counts at the window's start and end,
// which loadgen run -github-fake writes and judge-input reads.
const githubFakeFile = "github-fake.json"

// githubFakeWindow is githubFakeFile: the fake's URL and its counts read at the measured window's
// start (From) and end (To), or why a read failed (Error), in which case the budgets are
// unmeasured.
type githubFakeWindow struct {
	URL   string             `json:"url"`
	From  *githubfake.Counts `json:"from,omitempty"`
	To    *githubfake.Counts `json:"to,omitempty"`
	Error string             `json:"error,omitempty"`
}

// readGitHubFakeWindow reads the fake's counts at url once until(from) returns and once until(to)
// returns. A wait the run's end cut short, or a read that failed, is the window's Error, with no
// counts: a budget of one end alone would be no window's.
func readGitHubFakeWindow(ctx context.Context, client *http.Client, url string, from, to time.Time, until func(context.Context, time.Time) bool) githubFakeWindow {
	read := func(at time.Time) (*githubfake.Counts, error) {
		if !until(ctx, at) {
			return nil, fmt.Errorf("the run ended before %s", at.UTC().Format(time.RFC3339))
		}
		body, err := getOK(ctx, client, strings.TrimSuffix(url, "/")+githubfake.CountsPath)
		if err != nil {
			return nil, err
		}
		defer func() { _ = body.Close() }()
		var counts githubfake.Counts
		if err := json.NewDecoder(body).Decode(&counts); err != nil {
			return nil, fmt.Errorf("the GitHub fake's counts at %s: %w", at.UTC().Format(time.RFC3339), err)
		}
		return &counts, nil
	}
	window := githubFakeWindow{URL: url}
	fromCounts, err := read(from)
	if err != nil {
		window.Error = err.Error()
		return window
	}
	toCounts, err := read(to)
	if err != nil {
		window.Error = err.Error()
		return window
	}
	window.From, window.To = fromCounts, toCounts
	return window
}
