//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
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
		answered := make(chan core.FillStateForTest, 1)
		go func() {
			answered <- core.FillRecordReadStateForTest(&record, first, clock.Real(), read, "read the fill's record")
		}()
		synctest.Wait()
		end()
		close(release)
		<-answered
		synctest.Wait()
		if state := core.FillRecordReadStateForTest(&record, t.Context(), clock.Real(), read, "read the fill's record"); state != core.FillDoneForTest {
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
		answers := make(chan core.FillStateForTest, 2)
		for range 2 {
			go func() {
				answers <- core.FillRecordReadStateForTest(&record, t.Context(), clock.Real(), read, "read the fill's record")
			}()
		}
		synctest.Wait()
		close(release)
		for range 2 {
			if state := <-answers; state != core.FillDoneForTest {
				t.Fatalf("a request that arrived while another read the record answered state %d, though that read answered done", state)
			}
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
	state := func() core.FillStateForTest {
		return core.FillRecordReadStateForTest(&record, t.Context(), now, read, "read the fill's record")
	}
	first := state()
	failing = false
	if second := state(); first != core.FillUnreadForTest || second != core.FillUnreadForTest || reads != 1 {
		t.Fatalf("a failed read answered state %d and the request after it %d, in %d reads; want both unread in one read", first, second, reads)
	}
	now.Advance(core.FillRecordRereadForTest)
	if third := state(); third != core.FillDoneForTest || reads != 2 {
		t.Fatalf("a second after the failed read a request answered state %d in %d reads, want done from a second read", third, reads)
	}
}
