//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
)

// A request that ends while its read of a fill's record runs must not leave the next request a
// not-done answer that no read gave: a search answered not done on a filled deployment reads
// every slice exactly.
func TestAFillReadWhoseRequestEndsStillAnswersTheNextRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var record core.FillRecordReadForTest
		release := make(chan struct{})
		read := func(ctx context.Context) (bool, error) {
			<-release
			if err := ctx.Err(); err != nil {
				return false, err
			}
			return true, nil
		}
		first, end := context.WithCancel(t.Context())
		answered := make(chan core.FillState, 1)
		go func() {
			answered <- core.FillRecordReadStateForTest(&record, first, clock.Real(), read, "read the fill's record")
		}()
		synctest.Wait()
		end()
		close(release)
		<-answered
		synctest.Wait()
		if state := core.FillRecordReadStateForTest(&record, t.Context(), clock.Real(), read, "read the fill's record"); state != core.FillDone {
			t.Fatalf("the request after one that ended during its read of the record answered state %d, though the record says done", state)
		}
	})
}

// Requests that arrive while another request reads a fill's record take that read's answer, not a
// not-done answer of their own.
func TestRequestsThatArriveDuringAFillReadTakeItsAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var record core.FillRecordReadForTest
		release := make(chan struct{})
		read := func(context.Context) (bool, error) {
			<-release
			return true, nil
		}
		answers := make(chan core.FillState, 2)
		for range 2 {
			go func() {
				answers <- core.FillRecordReadStateForTest(&record, t.Context(), clock.Real(), read, "read the fill's record")
			}()
		}
		synctest.Wait()
		close(release)
		for range 2 {
			if state := <-answers; state != core.FillDone {
				t.Fatalf("a request that arrived while another read the record answered state %d, though that read answered done", state)
			}
		}
	})
}

func TestAFillReadThatItsFirstRequestCannotAwaitAnswersTheOthers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var record core.FillRecordReadForTest
		bounds := connwait.Bounds{First: time.Second, Later: time.Second}
		free := make(chan struct{})
		read := func(ctx context.Context) (bool, error) {
			shared := connwait.SharedOf(ctx)
			if shared == nil {
				wait := connwait.Begin(ctx, accesslog.TimingOf(ctx), bounds, connwait.NewPlaces(1), nil)
				defer wait.End(false)
				<-wait.Done()
				return false, wait.Err()
			}
			shared.Begin(bounds)
			<-free
			shared.End(true)
			return true, nil
		}
		state := func() chan core.FillState {
			ctx, answered := t.Context(), make(chan core.FillState, 1)
			accesslog.HandlerOn("/search", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { ctx = r.Context() }), nil, slog.New(slog.DiscardHandler), nil).
				ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/search", nil))
			go func() {
				answered <- core.FillRecordReadStateForTest(&record, ctx, clock.Real(), read, "read the fill's record")
			}()
			synctest.Wait()
			return answered
		}
		first := state()
		time.Sleep(bounds.First / 2)
		second := state()
		if got := <-first; got != core.FillUnread {
			t.Errorf("the request whose wait was refused got state %d, want unread", got)
		}
		close(free)
		if got := <-second; got != core.FillDone {
			t.Errorf("a request whose own wait was not refused got state %d, though the read answered done", got)
		}
	})
}

// A read that failed says nothing of the fill, and neither does the second after it, in which no
// request reads again: each answers unread, so that no search takes the fill for one still running.
func TestAFailedFillReadAnswersUnreadUntilAReadAnswers(t *testing.T) {
	t.Parallel()
	var record core.FillRecordReadForTest
	now := clocktest.New(time.Unix(0, 0))
	reads, failing := 0, true
	read := func(context.Context) (bool, error) {
		reads++
		if failing {
			return false, errors.New("the connection is lost")
		}
		return true, nil
	}
	state := func() core.FillState {
		return core.FillRecordReadStateForTest(&record, t.Context(), now, read, "read the fill's record")
	}
	first := state()
	failing = false
	if second := state(); first != core.FillUnread || second != core.FillUnread || reads != 1 {
		t.Fatalf("a failed read answered state %d and the request after it %d, in %d reads; want both unread in one read", first, second, reads)
	}
	now.Advance(core.FillRecordRereadForTest)
	if third := state(); third != core.FillDone || reads != 2 {
		t.Fatalf("a second after the failed read a request answered state %d in %d reads, want done from a second read", third, reads)
	}
}
