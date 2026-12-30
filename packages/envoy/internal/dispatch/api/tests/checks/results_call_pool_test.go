//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestALoneReadUsesUpToItsCap(t *testing.T) {
	testResultsCallPool(t, 1, 32)
}

func TestTheProcessKeepsItsResultsCallsUnderItsPool(t *testing.T) {
	testResultsCallPool(t, 3, 64)
}

func testResultsCallPool(t *testing.T, readers, want int) {
	t.Helper()
	_, database, served, github := testserver.ReadThroughGitHub(t, parityRepo)
	calls := &latencyCalls{counts: map[string]int{}}
	release := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	defer letGo()
	arrived := make(chan struct{}, 256)
	github.Answers(func(_, commit string) string {
		defer calls.Begin(commit)()
		arrived <- struct{}{}
		select {
		case <-release:
		case <-t.Context().Done():
		}
		return `[]`
	})
	answers := make(chan error, readers*40)
	for read := range readers {
		reader := served
		if read == 2 {
			reader = api.GateReaderServerForTest(api.NewGateReader(served.Deps, nil))
		}
		ctx := reader.WithResultsCalls(t.Context())
		for index := range 40 {
			commit := fmt.Sprintf("%040x", 0x9000+read*100+index)
			go func() {
				pulls, err := reader.Deps.Attributor.ReadCommitPulls(ctx, database.Pool, reader.Deps.ResultsGitHubForAPI(), nil, parityRepo, commit, time.Now())
				if len(pulls.Heads) != 0 && err == nil {
					err = fmt.Errorf("commit %s returned %d heads, want none", commit, len(pulls.Heads))
				}
				answers <- err
			}()
		}
	}
	for range want {
		testwait.Receive(t, "the bounded calls to reach GitHub", arrived)
	}
	testwait.Span(t, 500*time.Millisecond, "HTTP requests cannot run in a synctest bubble; a call past the pool must reach the stand-in before it is observable")
	peak := calls.maximum()
	letGo()
	for range readers * 40 {
		if err := testwait.Receive(t, "the commit-pulls read to answer after its call is released", answers); err != nil {
			t.Error(err)
		}
	}
	if peak != want {
		t.Errorf("results held %d GitHub page calls at once, want exactly %d", peak, want)
	}
}

func TestCheckRunPagesTakeTheirCallsFromThePool(t *testing.T) {
	t.Parallel()
	_, _, served := testserver.ResultsGitHubServed(t, map[string]bool{parityRepo: true}, nil, "main", func(string, string) (int, string) { return http.StatusOK, "diverged" })
	pool := core.ServerResultsCallsForTest(served.Server)
	for range cap(pool) {
		pool <- struct{}{}
	}
	defer func() {
		for len(pool) != 0 {
			<-pool
		}
	}()
	waiting, cancel := context.WithCancel(served.WithResultsCalls(t.Context()))
	defer cancel()
	answered := make(chan struct{}, 1)
	go func() {
		core.ServerReadCIRunPagesForTest(served.Server, waiting, "acme", "widgets", apitest.HeadCommit, map[string]struct{}{})
		answered <- struct{}{}
	}()
	testwait.Quiet(t, "a read while every process call is held", answered, 500*time.Millisecond, "the read crosses real HTTP boundaries, so a missing pool acquisition is observable only when it answers")
	cancel()
	testwait.Receive(t, "the canceled pool waiter to answer without a free slot", answered)
}

func TestEachResultsReadWaitsForAFreeCall(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, method, path string
		body               map[string]any
		status             int
	}{
		{"a results read", http.MethodGet, "/api/v1/issues/%s/results", nil, http.StatusOK},
		{"the state of a verified close", http.MethodGet, "/api/v2/issues/%s/close", nil, http.StatusOK},
		{"a recorded result", http.MethodPost, "/api/v1/issues/%s/results", apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{"role": "checker"}), http.StatusCreated},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			handler, _, served, github := testserver.ReadThroughGitHub(t, parityRepo)
			issue := testserver.IssueInRepository(t, handler, "POOL", parityRepo, "A read waits for a free GitHub call").Key
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
			testserver.CloseCheckResult(t, handler, issue, "k1", "pass", apitest.HeadCommit)
			testserver.ForgetCommitPullReads(t, served)
			arrived := make(chan struct{}, 16)
			github.Answers(func(string, string) string {
				arrived <- struct{}{}
				return `[]`
			})
			pool := core.ServerResultsCallsForTest(served.Server)
			for range cap(pool) {
				pool <- struct{}{}
			}
			answered := apitest.StartJSONRequest(t, testwait.Context(t), handler, row.method, fmt.Sprintf(row.path, issue), row.body)
			testwait.Quiet(t, "a call to GitHub while every process call is held", arrived, 500*time.Millisecond, "the request crosses real HTTP boundaries, so a read outside the pool is observable only when it reaches the stand-in")
			for range cap(pool) {
				<-pool
			}
			testwait.Receive(t, "the read's call once the process has a free one", arrived)
			apitest.RequireTaken(t, row.name, testwait.Receive(t, "the answer to "+row.name, answered), row.status)
		})
	}
}
