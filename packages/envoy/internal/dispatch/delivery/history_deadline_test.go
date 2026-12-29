package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAHistoryDeadlineCutWritesNoPartialCommitPulls(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 8711)
	fake := newFakeGitHub(t)
	h := &servedHistory{repo: deliveryRepo, number: 8711, base: fmt.Sprintf("%040x", 1), title: "Tidy the build", branch: "topic", history: historyOfLength(8711, 1, func(int) string { return "a step\n\nDispatch: " + issue })}
	arrived, release := make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	defer letGo()
	var stopped atomic.Bool
	stopped.Store(true)
	h.fail = func(_ http.ResponseWriter, r *http.Request, what string, _ int) bool {
		if what != "list" || !stopped.Load() {
			return false
		}
		close(arrived)
		select {
		case <-r.Context().Done():
			return true
		case <-release:
			return false
		}
	}
	serveHistory(t, fake, h)
	client := fake.newHoldingClient()
	clock := clocktest.New(time.Now())
	cause := errors.New("the test history deadline")
	stop, cancel := clock.WithTimeoutCause(ctx, 40*time.Second, cause)
	defer cancel()
	var report HistoryStop
	bounded := WithHistoryDeadline(ctx, stop, func(read HistoryStop) { report = read })
	type answer struct {
		pulls CommitPulls
		err   error
	}
	answered := make(chan answer, 1)
	go func() {
		pulls, err := NewAttributor().ReadCommitPulls(bounded, pool, client, nil, deliveryRepo, h.headSHA(), time.Now())
		answered <- answer{pulls, err}
	}()
	testwait.Receive(t, "the commit-message page to reach GitHub", arrived)
	clock.Advance(40 * time.Second)
	read := testwait.Receive(t, "the history deadline to end the read", answered)
	if read.err != nil || len(read.pulls.Heads) != 1 {
		t.Fatalf("cut history: %d rows, %v", len(read.pulls.Heads), read.err)
	}
	if len(read.pulls.Failures) != 1 {
		t.Fatalf("cut history retained %d failed reads, want one", len(read.pulls.Failures))
	}
	failure := read.pulls.Failures[0]
	if failure.Repo != deliveryRepo || failure.Number != 8711 || failure.Head != h.headSHA() ||
		!failure.CutByDeadline() || !errors.Is(failure.Err, cause) {
		t.Errorf("history failure %+v, want %s#8711 at %s with the original deadline cause", failure, deliveryRepo, h.headSHA())
	}
	if report.Repo != deliveryRepo || report.Number != 8711 || report.Calls != 1 {
		t.Errorf("stop report %+v, want one attempt of %s#8711", report, deliveryRepo)
	}
	if n, err := StoreCommitPulls(ctx, pool, events.NewBroker(), read.pulls); n != 0 || !errors.Is(err, cause) {
		t.Errorf("cut store: %d rows, %v; want zero and deadline cause", n, err)
	}
	var rows int
	if err := pool.QueryRow(ctx, `select count(*) from pull_request_heads where repo = $1 and number = 8711`, deliveryRepo).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Errorf("cut history stored %d rows, want none", rows)
	}
	stopped.Store(false)
	letGo()
	if n, atHead, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, client, events.NewBroker(), deliveryRepo, h.headSHA(), time.Now()); err != nil || n != 1 || !atHead {
		t.Fatalf("healthy read: %d rows, atHead=%t, %v", n, atHead, err)
	}
	head := readHead(t, ctx, pool, deliveryRepo, 8711)
	var complete bool
	if err := pool.QueryRow(ctx, `select attribution_complete from pull_request_heads where repo = $1 and number = 8711`, deliveryRepo).Scan(&complete); err != nil {
		t.Fatal(err)
	}
	if head.IssueKey == nil || *head.IssueKey != issue || !complete {
		t.Errorf("healthy head %+v, complete=%t, want complete credit to %s", head, complete, issue)
	}
}

func TestHistoryMeterCountsEachTryWithoutChangingPageCounts(t *testing.T) {
	t.Parallel()
	meter := &historyMeter{}
	ctx := context.WithValue(t.Context(), historyMeterKey{}, meter)
	tries := 0
	_, status, _, err := askGitHubPage(ctx, noPageWaits{}, func(context.Context) ([]byte, int, http.Header, error) {
		tries++
		if tries == 1 {
			return nil, http.StatusBadGateway, nil, nil
		}
		return nil, http.StatusOK, nil, nil
	})
	if err != nil || status != http.StatusOK || meter.calls.Load() != 2 || tries != 2 {
		t.Errorf("one retried page: status=%d error=%v meter=%d tries=%d", status, err, meter.calls.Load(), tries)
	}
}
