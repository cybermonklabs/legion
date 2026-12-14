package store

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnInterestStopEndsWithTheReapersContext(t *testing.T) {
	t.Parallel()
	requireTheHeldReapWriteEndsWithTheReapersContext(t, "ses_stop_cancelled", stoppedTestTopic, false)
}

func TestAnInterestDeleteEndsWithTheReapersContext(t *testing.T) {
	t.Parallel()
	requireTheHeldReapWriteEndsWithTheReapersContext(t, "ses_delete_cancelled", "notifications.agent.ses_delete_cancelled", true)
}

// requireTheHeldReapWriteEndsWithTheReapersContext runs one StartReaper pass over sessionID's row,
// its one topic topic, past its allowance, and holds the pass's write of the row before it is
// sent: the stop's update, or the delete when deletes. The reaper's context is cancelled while the
// write is held, and the write is then let go. The context the write was handed must report that
// cancellation at once, the bucket must still hold the row as it was, and the pass must log its
// failure with the context's error.
//
// The reaper's context has no deadline, so the held write is handed that very context rather than
// a child the bus derives for a caller with a deadline (bus.KeyValue.UpdateWithin, DeleteWithin),
// and the test's guards keep their deadlines apart from it.
func requireTheHeldReapWriteEndsWithTheReapersContext(t *testing.T, sessionID, topic string, deletes bool) {
	t.Helper()
	start := time.Now().Truncate(time.Millisecond)
	clk := &manualClock{at: start}
	timers := clocktest.New(start)
	logs := &logtest.Buffer{}
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	reg, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1), WithClock(clk.Now), WithTimerClock(timers), WithLogger(slog.New(slog.NewJSONHandler(logs, nil))))
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	upsertOrFail(t, reg, sessionID, topic)
	raw := rawInterests(t, conn)
	stored := interestRevision(t, raw, sessionID)
	held := &heldReapWrite{
		KeyValue: reg.watcher.KV().Legacy(),
		key:      sessionID,
		deletes:  deletes,
		received: make(chan context.Context, 1),
		release:  make(chan struct{}),
		returned: make(chan error, 1),
	}
	useKV(t, reg, held)
	clk.Set(start.Add(InterestReapAllowance(InterestReapGrace) + time.Millisecond))

	ctx, cancel := context.WithCancel(t.Context())
	done := reg.StartReaper(ctx, func(string) (bool, error) { return false, nil }, interestLastWrite(reg), time.Minute, InterestReapGrace)
	t.Cleanup(func() { cancel(); testwait.Receive(t, "the reaper loop to end", done) })
	// Registered after the loop's cleanup so it runs first: a held write the reaper's context does
	// not end keeps the pass, and so the loop, from returning.
	t.Cleanup(held.letGo)
	timers.AwaitArmedAt(t, "the first reaper tick", start.Add(time.Minute))
	timers.Advance(time.Minute)

	sent := testwait.Receive(t, "the pass's held write of "+sessionID, held.received)
	cancel()
	ended := sent.Err()
	held.letGo()
	testwait.Receive(t, "the held write of "+sessionID+" to return", held.returned)
	testwait.Receive(t, "the reaper loop to end", done)

	if !errors.Is(ended, context.Canceled) {
		t.Errorf("the context the held write of %s was handed reads %v once the reaper's context was cancelled; want %v", sessionID, ended, context.Canceled)
	}
	switch entry, err := raw.Get(sessionID); {
	case err != nil:
		t.Errorf("read the bucket's row of %s after the cancelled pass: %v; want the row it held at revision %d, not deleted", sessionID, err, stored)
	case entry.Revision() != stored:
		t.Errorf("the bucket holds %s's row at revision %d after the cancelled pass; want the row it held at revision %d, not stopped", sessionID, entry.Revision(), stored)
	}
	var failed map[string]any
	for line := range strings.Lines(logs.String()) {
		var fields map[string]any
		if json.Unmarshal([]byte(line), &fields) == nil && fields["msg"] == "reaper cycle failed" {
			failed = fields
		}
	}
	if reason, _ := failed["error"].(string); !strings.Contains(reason, context.Canceled.Error()) {
		t.Errorf("the cancelled pass logged no reaper cycle failed line with the context's error %q; it logged:\n%s", context.Canceled, logs.String())
	}
}

// heldReapWrite is the interest bucket's legacy handle, whose jetstream twin holds the first write
// of key sent through it, an update or, when deletes, a delete: the twin hands the context the
// write was given to received, waits for letGo, sends the write under that same context and hands
// its answer to returned. The legacy handle holds nothing, since a write given its caller's context
// goes through the twin (jetstream_twins_test.go).
type heldReapWrite struct {
	natsgo.KeyValue

	key      string
	deletes  bool
	received chan context.Context
	release  chan struct{}
	returned chan error

	first    sync.Once
	released sync.Once
}

func (kv *heldReapWrite) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &heldReapWriteJS{KeyValue: inner, kv: kv}
}

// letGo releases the held write; a later call does nothing.
func (kv *heldReapWrite) letGo() {
	kv.released.Do(func() { close(kv.release) })
}

// hold reports whether the write of key, a delete when deleting, is the one kv holds, and holds
// it: it hands ctx to received and waits for letGo.
func (kv *heldReapWrite) hold(ctx context.Context, key string, deleting bool) bool {
	if key != kv.key || deleting != kv.deletes {
		return false
	}
	first := false
	kv.first.Do(func() { first = true })
	if !first {
		return false
	}
	kv.received <- ctx
	<-kv.release
	return true
}

type heldReapWriteJS struct {
	jetstream.KeyValue
	kv *heldReapWrite
}

func (j *heldReapWriteJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if !j.kv.hold(ctx, key, false) {
		return j.KeyValue.Update(ctx, key, value, revision)
	}
	stored, err := j.KeyValue.Update(ctx, key, value, revision)
	j.kv.returned <- err
	return stored, err
}

func (j *heldReapWriteJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	if !j.kv.hold(ctx, key, true) {
		return j.KeyValue.Delete(ctx, key, opts...)
	}
	err := j.KeyValue.Delete(ctx, key, opts...)
	j.kv.returned <- err
	return err
}
