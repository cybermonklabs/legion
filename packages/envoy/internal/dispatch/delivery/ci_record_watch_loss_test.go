package delivery

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// recordWatchNotAttached is the line run writes for a try of the watch that failed.
const recordWatchNotAttached = "dispatch delivery: the CI record watch is not attached; it tries again"

// openReads is how many times bus.OpenKeyValue reads the CI bucket's stream before watch reads its
// age limit on the same subject: the legacy handle's lookup and the jetstream handle's open.
const openReads = 2

// unstorablePull is a pull request number past Postgres's integer, the type of
// pull_request_heads.number, so apply's write of a put of its record fails and ends the watch.
const unstorablePull = 3_000_000_000

// stopAnsweredWithin is how soon after nats.go reports the drop the try whose stop's delete the
// drop lost has ended. It is well under the 5 s nats.go itself waits for the delete's answer
// (bus.KeyWatcher.Stop), which a stop that did not answer at the loss waits out first.
const stopAnsweredWithin = 2 * time.Second

// recordWatchLossRig is the record watch's rig (recordWatchRig) with the watch on a client of its
// own, whose connection reaches the server through a relay (testnats.UnansweredRelay) that can
// hold one read of the CI bucket's stream until the row lets it go, and behind the relay a hold
// (testnats.ReplyHold) that withholds the answer to a request that reached the server and cuts the
// connection; and the lines the watch writes.
type recordWatchLossRig struct {
	*recordWatchRig
	relay   *testnats.UnansweredRelay
	replies *testnats.ReplyHold
	client  *bus.Client
	logs    func() []map[string]any
}

func newRecordWatchLossRig(t *testing.T) *recordWatchLossRig {
	t.Helper()
	url := testnats.URL(t)
	logs := captureIntakeLogs(t)
	r := newRecordWatchRig(t, url)
	r.openBucket()
	clearMarks(t, r.ctx, r.pool)
	replies := testnats.StartReplyHold(t, url)
	t.Cleanup(replies.Restore)
	relay := testnats.StartUnansweredRelayOn(t, replies.URL(), "$JS.API.STREAM.INFO.KV_"+bus.CIStateBucket)
	client, err := bus.Connect([]string{relay.URL()}, bus.WithName(t.Name()), bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatalf("connect the watch's client through the relay and the hold: %v", err)
	}
	t.Cleanup(client.Close)
	return &recordWatchLossRig{recordWatchRig: r, relay: relay, replies: replies, client: client, logs: logs}
}

// start runs the watch on the rig's client until the test ends, marking as the delivery intake's
// watch does (markAll false).
func (r *recordWatchLossRig) start(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(r.ctx)
	ended := make(chan struct{})
	w := &recordWatch{nats: r.client, pool: r.pool, tuning: tuningFor(t)}
	go func() {
		defer close(ended)
		w.run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the record watch to end with its context", ended)
	})
}

// awaitHeldRead waits until the relay holds the read of the CI bucket's stream it was told to hold
// next (UnansweredRelay.HoldNext), which it counts as it takes it.
func (r *recordWatchLossRig) awaitHeldRead(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the relay to hold the watch's next read of the CI bucket's stream", func() (int, bool) {
		sent := r.relay.Sent()
		return sent, sent == 1
	})
}

// awaitNotAttached waits for run's line of a failed try whose error names what, and answers it.
func (r *recordWatchLossRig) awaitNotAttached(t *testing.T, what string) map[string]any {
	t.Helper()
	var found map[string]any
	testwait.Until(t, "the watch's line of a failed try naming "+what, func() ([]map[string]any, bool) {
		lines := r.logs()
		for _, line := range lines {
			if line["msg"] == recordWatchNotAttached && strings.Contains(fmt.Sprint(line["error"]), what) {
				found = line
				return lines, true
			}
		}
		return lines, false
	})
	return found
}

// requireOpenHeadsMarked fails unless both issues holding #70 hold marks, which the rows cleared
// before the try that lost its call: the attach after it marked every issue with an open head.
func (r *recordWatchLossRig) requireOpenHeadsMarked(t *testing.T) {
	t.Helper()
	if marks := marksByIssue(t, r.ctx, r.pool); marks[marksIssue] == 0 || marks[marksLinked] == 0 {
		t.Fatalf("after the watch attached again the marks are %v, want ACME-1 and ACME-2 marked", marks)
	}
}

// dropReported is when nats.go first reported conn's drop (reconnecting, disconnected or closed) to
// a status listener registered now, before the cut, as a goroutine parked on it reads it.
func dropReported(t *testing.T, conn *natsgo.Conn) <-chan time.Time {
	t.Helper()
	reports := conn.StatusChanged(natsgo.RECONNECTING, natsgo.DISCONNECTED, natsgo.CLOSED)
	t.Cleanup(func() { conn.RemoveStatusListener(reports) })
	at := make(chan time.Time, 1)
	go func() {
		if _, open := <-reports; open {
			at <- time.Now()
		}
	}()
	return at
}

// A call of the CI record watch (recordWatch.watch) whose answer the drop of its connection lost
// ends that try of the watch, and run attaches the watch again once the connection is back, which
// marks every issue with an open head. Each row's request reaches the server and a hold withholds
// its answer; the hold then cuts the connection and refuses every reconnect until the row has read
// how the try ended, and then restores it.
//
//   - The read of the bucket's age limit (bus.KeyValue.ReadStreamState) answers the loss at the
//     drop, so run's line for the failed try names it while the connection is still down. The
//     relay lets the open's reads of the same subject through one at a time and holds the read
//     until the hold is armed for its answer alone. A read not waited for beside its connection
//     (bus's watched) waits out its own bound instead, and the row fails at its check of the line.
//   - The stop of the watch (bus.KeyWatcher.Stop), which watch defers, once a put whose write fails
//     has ended the watch: the stop answers the loss at the drop, watch drops its error, and the try
//     has ended within stopAnsweredWithin of nats.go's report of the drop. The stop's delete reached
//     the server, so once the watch attaches again its consumer is the bucket's only record watch
//     consumer: the stopped watch leaves no reader. nats.go's own stop in place of the bus's waits
//     5 s for the delete's answer, and the row fails at its bound.
func TestTheRecordWatchAttachesAgainWhenACallIsLostWithItsConnection(t *testing.T) {
	t.Parallel()
	lost := bus.ErrRequestLostWithConnection.Error()
	for _, row := range []struct {
		name string
		run  func(t *testing.T, r *recordWatchLossRig)
	}{
		{"bus.KeyValue.ReadStreamState", func(t *testing.T, r *recordWatchLossRig) {
			release := make(chan struct{})
			r.relay.HoldNext(release)
			r.start(t)
			for range openReads {
				r.awaitHeldRead(t)
				next := make(chan struct{})
				r.relay.HoldNext(next)
				close(release)
				release = next
			}
			r.awaitHeldRead(t)
			held := r.replies.Hold("$JS.API.STREAM.INFO.KV_" + bus.CIStateBucket)
			close(release)
			testwait.Receive(t, "the hold to withhold the answer to the read of the CI bucket's age limit", held.Withheld())
			r.replies.Cut()
			line := r.awaitNotAttached(t, "read the age limit of the CI bucket")
			if got := fmt.Sprint(line["error"]); !strings.Contains(got, lost) {
				t.Fatalf("the try whose read of the age limit the drop lost failed with %q, want the loss, %q", got, lost)
			}
			if attached, marks := r.attaches.Load(), marksByIssue(t, r.ctx, r.pool); attached != 0 || len(marks) != 0 {
				t.Fatalf("while the connection was down the watch attached %d times and the marks are %v, want no attach and no mark", attached, marks)
			}
			r.replies.Restore()
			r.awaitAttaches(1)
			r.requireOpenHeadsMarked(t)
		}},
		{"bus.KeyWatcher.Stop", func(t *testing.T, r *recordWatchLossRig) {
			r.start(t)
			r.awaitAttaches(1)
			clearMarks(t, r.ctx, r.pool)
			dropped := dropReported(t, r.client.Connection())
			held := r.replies.Hold("$JS.API.CONSUMER.DELETE.KV_" + bus.CIStateBucket + ".")
			r.put(unstorablePull, watchH2, cistore.State{Owner: "acme", Repo: "tools", Number: strconv.Itoa(unstorablePull), SHA: watchH2})
			testwait.Receive(t, "the hold to withhold the answer to the stop's delete of the watch's consumer", held.Withheld())
			r.replies.Cut()
			line := r.awaitNotAttached(t, fmt.Sprintf("acme/tools#%d", unstorablePull))
			ended, stamped := loggedAt([]map[string]any{line}, recordWatchNotAttached)
			if !stamped {
				t.Fatalf("the watch's line %v names no time it was written", line)
			}
			after := ended.Sub(testwait.Receive(t, "nats.go's report of the drop", dropped))
			t.Logf("the try ended %s after nats.go reported the drop", after)
			if after > stopAnsweredWithin {
				t.Fatalf("the try whose stop's delete the drop lost ended %s after nats.go reported the drop, want within %s: the stop waited for the delete's answer rather than answer the loss",
					after, stopAnsweredWithin)
			}
			r.replies.Restore()
			r.awaitAttaches(2)
			r.requireOpenHeadsMarked(t)
			consumers := r.bucketConsumers()
			slices.Sort(consumers)
			if want := []string{"$KV." + bus.CIStateBucket + ".*.*.*.*", "$KV." + bus.CIStateBucket + ".>"}; !slices.Equal(consumers, want) {
				t.Fatalf("the CI bucket's consumers filter %v once the watch attached again, want the listener's copy's and one record watch's, %v", consumers, want)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t, newRecordWatchLossRig(t))
		})
	}
}
