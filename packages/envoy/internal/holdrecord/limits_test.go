package holdrecord_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"

	natsgo "github.com/nats-io/nats.go"
)

const updateCommand = "streams update"

// byteLimits are finite limits whose byte limit is bytes.
func byteLimits(bytes int64) holdrecord.Limits {
	return holdrecord.Limits{MaxBytes: bytes, MaxMsgs: 10, MaxMsgsPerSubject: 1, MaxAge: time.Hour, MaxMsgSize: 100, Replicas: 3}
}

// The last limits of a store are, limit by limit, the larger of the applied and any intended after
// them, 0 or less above every finite one, and none are known while no apply is recorded.
//
// Controls: a Last that answers the applied limits alone; one that compares 0 as the smallest.
func TestTheLastLimitsAreTheLargerOfAppliedAndIntended(t *testing.T) {
	applied, intended := byteLimits(10), byteLimits(5)
	intended.MaxMsgs, intended.MaxAge = 20, 0
	want := byteLimits(10)
	want.MaxMsgs, want.MaxAge = 20, 0
	for _, row := range []struct {
		name  string
		store holdrecord.StoreLimits
		want  holdrecord.Limits
	}{
		{"nothing recorded", holdrecord.StoreLimits{}, holdrecord.Limits{}},
		{"an intent alone", holdrecord.StoreLimits{Intended: &intended}, holdrecord.Limits{}},
		{"applied alone", holdrecord.StoreLimits{Applied: &applied}, applied},
		{"applied, then an intent", holdrecord.StoreLimits{Applied: &applied, Intended: &intended}, want},
	} {
		if got := row.store.Last(); got != row.want {
			t.Errorf("%s: the last limits are %+v, want %+v", row.name, got, row.want)
		}
	}
}

// The limits held commands record follow each hold into the next: a command records its intent only
// while its own intent is the journal's latest, an intent whose command was cut stays beside the
// applied limits through a later hold, a later intent never lowers it, and a confirmed apply
// replaces both.
//
// Controls: a hold start that copies no ledger; an apply recorded at the intent.
func TestTheLimitLedgerFollowsTheHolds(t *testing.T) {
	ctx := context.Background()
	c := newRig(t).client(t)
	last := func(holdID, store string) holdrecord.Limits {
		t.Helper()
		d, _ := journal(t, c, holdID)
		return d.Limits[store].Last()
	}
	require := func(holdID, store string, want holdrecord.Limits) {
		t.Helper()
		if got := last(holdID, store); got != want {
			t.Fatalf("hold %s records %s's last limits %+v, want %+v", holdID, store, got, want)
		}
	}
	record := func(holdID string, write func(context.Context, string, string, map[string]holdrecord.Limits) error, store string, limits holdrecord.Limits) {
		t.Helper()
		if err := write(ctx, holdID, updateCommand, map[string]holdrecord.Limits{store: limits}); err != nil {
			t.Fatalf("record %s's limits in hold %s: %v", store, holdID, err)
		}
	}
	admit := func(holdID string) {
		t.Helper()
		if _, err := c.Admit(ctx, holdID, cmd(updateCommand), nil); err != nil {
			t.Fatalf("admit %s: %v", updateCommand, err)
		}
	}

	hold(t, c, "h-1", holdrecord.WorkflowStreamsUpdate, nil)
	refused(t, "an intent recorded before the command's admission", c.IntendLimits(ctx, "h-1", updateCommand, map[string]holdrecord.Limits{"A": byteLimits(10)}), holdrecord.ErrNoIntent, updateCommand)
	admit("h-1")
	record("h-1", c.IntendLimits, "A", byteLimits(10))
	require("h-1", "A", holdrecord.Limits{})
	record("h-1", c.AppliedLimits, "A", byteLimits(10))
	require("h-1", "A", byteLimits(10))
	record("h-1", c.IntendLimits, "A", byteLimits(20))
	if err := c.AppendStopLeft(ctx, "h-1", updateCommand, "cut", "A"); err != nil {
		t.Fatal(err)
	}
	run(t, c, "h-1", cmd(holdrecord.CommandAbort), nil, nil)
	released, err := c.MoveRow(ctx, row(t, c).Gen, natsgrant.OperatorPhaseReleased, "h-1", "ended")
	if err != nil {
		t.Fatal(err)
	}
	if limits, err := c.PreviousLimits(ctx, released); err != nil || limits["A"].Last() != byteLimits(20) {
		t.Fatalf("the ledger of the hold the released row names is %+v, %v", limits, err)
	}

	hold(t, c, "h-2", holdrecord.WorkflowStreamsUpdate, nil)
	require("h-2", "A", byteLimits(20))
	admit("h-2")
	record("h-2", c.IntendLimits, "A", byteLimits(15))
	require("h-2", "A", byteLimits(20))
	record("h-2", c.AppliedLimits, "A", byteLimits(5))
	require("h-2", "A", byteLimits(5))
}

// The first `streams lower` that leaves a store under a message size limit is dated, once, by the
// broker's clock: a copier counts from that time every message stored before the limit. No other
// command dates one, nor does a lower that leaves the store with no such limit, and the time stays as
// it is through later lowers, later holds and what they record of the store's limits.
//
// The broker's clock here is years from this process's. An HTTP date drops the second's fraction, so
// the time kept is the next second.
//
// Controls: a time of this process's clock; a lower with no message size limit that is dated; a second
// lower that dates it again; an intent, or an update's apply, that drops the time.
func TestTheFirstMessageSizeLimitIsDatedOnceByTheBroker(t *testing.T) {
	const lowerCommand = "streams lower"
	ctx := context.Background()
	r := newRig(t)
	c := r.client(t)
	first := time.Date(2040, 1, 2, 3, 4, 5, 0, time.UTC)
	brokerAt := func(at time.Time) {
		r.Intercept(func(w http.ResponseWriter, _ *http.Request) bool {
			w.Header().Set("Date", at.Format(http.TimeFormat))
			return false
		})
	}
	unsized := byteLimits(10)
	unsized.MaxMsgSize = 0
	apply := func(holdID, command string, limits holdrecord.Limits) {
		t.Helper()
		if _, err := c.Admit(ctx, holdID, cmd(command), nil); err != nil {
			t.Fatalf("admit %s: %v", command, err)
		}
		for _, write := range []func(context.Context, string, string, map[string]holdrecord.Limits) error{c.IntendLimits, c.AppliedLimits} {
			if err := write(ctx, holdID, command, map[string]holdrecord.Limits{"A": limits}); err != nil {
				t.Fatalf("%s in hold %s: %v", command, holdID, err)
			}
		}
		if err := c.AppendDone(ctx, holdID, command, nil); err != nil {
			t.Fatal(err)
		}
	}
	require := func(holdID string, want *time.Time) {
		t.Helper()
		d, _ := journal(t, c, holdID)
		got := d.Limits["A"].MaxMsgSizeSince
		if (got == nil) != (want == nil) || got != nil && !got.Equal(*want) {
			t.Fatalf("hold %s dates the first message size limit %v, want %v", holdID, got, want)
		}
	}
	lowers := func(holdID string, limits holdrecord.Limits) {
		t.Helper()
		hold(t, c, holdID, holdrecord.WorkflowStreamsUpdate, nil)
		run(t, c, holdID, cmd("streams update --barrier-capture"), nil, nil)
		apply(holdID, lowerCommand, limits)
	}

	brokerAt(first.Add(-time.Hour))
	hold(t, c, "h-1", holdrecord.WorkflowStreamsUpdate, nil)
	apply("h-1", updateCommand, byteLimits(10))
	require("h-1", nil)
	release(t, c, "h-1")

	lowers("h-2", unsized)
	require("h-2", nil)
	apply("h-2", updateCommand, unsized)
	release(t, c, "h-2")

	brokerAt(first)
	lowers("h-3", byteLimits(10))
	dated := first.Add(time.Second)
	require("h-3", &dated)
	brokerAt(first.Add(time.Hour))
	apply("h-3", updateCommand, byteLimits(10))
	require("h-3", &dated)
	release(t, c, "h-3")

	lowers("h-4", byteLimits(5))
	require("h-4", &dated)
	apply("h-4", updateCommand, byteLimits(5))
	release(t, c, "h-4")
}

// A broker answer that names no time dates nothing: the lower's record fails rather than hold a time
// of another clock, and leaves the store's intent.
//
// Control: a time of this process's clock where the broker names none.
func TestAMessageSizeLimitIsNotDatedWithoutTheBrokersClock(t *testing.T) {
	const lowerCommand = "streams lower"
	ctx := context.Background()
	r := newRig(t)
	c := r.client(t)
	hold(t, c, "h-1", holdrecord.WorkflowStreamsUpdate, nil)
	run(t, c, "h-1", cmd("streams update --barrier-capture"), nil, nil)
	if _, err := c.Admit(ctx, "h-1", cmd(lowerCommand), nil); err != nil {
		t.Fatal(err)
	}
	limits := map[string]holdrecord.Limits{"A": byteLimits(10)}
	if err := c.IntendLimits(ctx, "h-1", lowerCommand, limits); err != nil {
		t.Fatal(err)
	}
	r.Intercept(func(w http.ResponseWriter, _ *http.Request) bool {
		w.Header()["Date"] = nil
		return false
	})
	if err := c.AppliedLimits(ctx, "h-1", lowerCommand, limits); err == nil || !strings.Contains(err.Error(), "Date") {
		t.Fatalf("an answer with no date gives %v", err)
	}
	r.Intercept(nil)
	if d, _ := journal(t, c, "h-1"); d.Limits["A"].Applied != nil || d.Limits["A"].Intended == nil {
		t.Fatalf("the lower's record is %+v", d.Limits["A"])
	}
}

// A chain of ledgers that breaks leaves no limit known, never a lower one: a hold whose journal was
// not written, and one whose journal reads below its floor. A read the broker does not answer is an
// error, so no hold starts on it.
//
// Control: a hold start that reads an older hold's ledger past the break.
func TestABrokenLimitChainKnowsNoLimit(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	c := r.client(t)
	hold(t, c, "h-1", holdrecord.WorkflowStreamsUpdate, nil)
	if _, err := c.Admit(ctx, "h-1", cmd(updateCommand), nil); err != nil {
		t.Fatal(err)
	}
	if err := c.AppliedLimits(ctx, "h-1", updateCommand, map[string]holdrecord.Limits{"A": byteLimits(10)}); err != nil {
		t.Fatal(err)
	}
	if err := c.AppendDone(ctx, "h-1", updateCommand, nil); err != nil {
		t.Fatal(err)
	}
	release(t, c, "h-1")
	first := row(t, c)
	if limits, err := c.PreviousLimits(ctx, first); err != nil || len(limits) != 1 {
		t.Fatalf("control: the ledger of a whole hold is %v, %v", limits, err)
	}

	// Every read is lost: net/http sends a read again when its reused connection closes unanswered.
	r.Intercept(func(w http.ResponseWriter, req *http.Request) bool {
		return req.Method == http.MethodGet && req.URL.Path == "/v1/nats-hold/records" && lose(nil)(w, req)
	})
	if limits, err := c.PreviousLimits(ctx, first); err == nil {
		t.Fatalf("a read the broker did not answer is the ledger %v, want an error", limits)
	}
	r.Intercept(nil)

	if _, err := r.Pool.Exec(ctx, `delete from nats_hold_records where hold_id = 'h-1'`); err != nil {
		t.Fatal(err)
	}
	if limits, err := c.PreviousLimits(ctx, first); err != nil || len(limits) != 0 {
		t.Fatalf("the ledger of a journal below its floor is %v, %v, want none", limits, err)
	}

	prepared, err := c.MoveRow(ctx, first.Gen, natsgrant.OperatorPhasePrepare, "h-2", "its journal is never written")
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.MoveRow(ctx, prepared.Gen, natsgrant.OperatorPhaseReleased, "h-2", "aborted")
	if err != nil {
		t.Fatal(err)
	}
	if limits, err := c.PreviousLimits(ctx, second); err != nil || len(limits) != 0 {
		t.Fatalf("the ledger of a hold with no journal is %v, %v, want none", limits, err)
	}
}

// The table before `streams lower` joined the streams-update workflow refuses its intent, and admits
// the update alone. The current one admits the barrier's capture, again after it is done, the lower
// only after it, and the final update after the lower or with neither; no command but the final
// update completes the record.
//
// Control: a capture marked final.
func TestTheStreamsUpdateWorkflowRunsItsCommandsInOrder(t *testing.T) {
	const capture, lower = "streams update --barrier-capture", "streams lower"
	w := holdrecord.WorkflowStreamsUpdate
	done := func(commands ...string) holdrecord.Done {
		d := holdrecord.Done{Workflow: w}
		for _, command := range append([]string{holdrecord.CommandSet}, commands...) {
			d.Ops = append(d.Ops, holdrecord.Operation{Command: command, State: holdrecord.StateIntent}, holdrecord.Operation{Command: command, State: holdrecord.StateDone})
		}
		return d
	}
	refused(t, "the old table's lower", holdrecord.DecideBeforeStreamsLower(done(), cmd(lower)), holdrecord.ErrNotAdmitted, "")
	for _, row := range []struct {
		name string
		err  error
		want error
	}{
		{"the old table's update", holdrecord.DecideBeforeStreamsLower(done(), cmd(updateCommand)), nil},
		{"the update alone", holdrecord.Decide(done(), cmd(updateCommand)), nil},
		{"the capture", holdrecord.Decide(done(), cmd(capture)), nil},
		{"the capture again", holdrecord.Decide(done(capture), cmd(capture)), nil},
		{"the lower before the capture", holdrecord.Decide(done(), cmd(lower)), holdrecord.ErrOutOfOrder},
		{"the lower", holdrecord.Decide(done(capture), cmd(lower)), nil},
		{"the lower again", holdrecord.Decide(done(capture, lower), cmd(lower)), holdrecord.ErrAlreadyDone},
		{"the final update", holdrecord.Decide(done(capture, lower), cmd(updateCommand)), nil},
		{"release after the lower", holdrecord.Decide(done(capture, lower), cmd(holdrecord.CommandRelease)), holdrecord.ErrOutOfOrder},
	} {
		if row.want == nil && row.err != nil {
			t.Errorf("%s: %v, want it admitted", row.name, row.err)
		}
		if row.want != nil {
			refused(t, row.name, row.err, row.want, "")
		}
	}
	for command, final := range map[string]bool{capture: false, lower: false, updateCommand: true} {
		if holdrecord.Final(w, command) != final || !holdrecord.Stoppable(w, command) {
			t.Errorf("%s: final %t, stoppable %t", command, holdrecord.Final(w, command), holdrecord.Stoppable(w, command))
		}
	}
}

// The barrier on a stream answers the sequence its leader stored it at, on the stream it was put
// on: a bucket's one key, ENVOY_NOTIFICATIONS' subject, and ENVOY_MAILBOXES' with a 72-hour TTL of
// its own. One stored by another stream is an error, since its sequence is no floor of the stream
// asked for.
//
// Control: a barrier that answers whatever stream stored it.
func TestTheStreamBarrierAnswersItsOwnSequence(t *testing.T) {
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	legacy, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	for _, config := range []*natsgo.StreamConfig{
		{Name: "KV_filled", Subjects: []string{"$KV.filled.>"}, MaxMsgsPerSubject: 1},
		{Name: topology.Stream, Subjects: []string{"notifications.team.>", topology.NotificationsBarrier}},
		{Name: topology.MailboxStream, Subjects: []string{"notifications.envoy.mailbox.>"}, AllowMsgTTL: true},
		{Name: "KV_moved", Subjects: []string{"$KV.elsewhere.>"}},
		{Name: "OTHER", Subjects: []string{"$KV.moved.>"}},
	} {
		if _, err := legacy.AddStream(config); err != nil {
			t.Fatalf("make %s: %v", config.Name, err)
		}
	}
	for _, subject := range []string{"$KV.filled.a", "$KV.filled.b", "notifications.team.a", "notifications.envoy.mailbox.a"} {
		if _, err := legacy.Publish(subject, []byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for stream, want := range map[string]uint64{"KV_filled": 3, topology.Stream: 2, topology.MailboxStream: 2} {
		seq, err := holdrecord.StreamBarrier(ctx, js, stream, "h-1")
		if err != nil || seq != want {
			t.Fatalf("the barrier on %s answered %d, %v, want %d", stream, seq, err, want)
		}
		subject, header, _ := holdrecord.BarrierMessage(stream)
		stored, err := legacy.GetMsg(stream, seq)
		if err != nil || stored.Subject != subject || string(stored.Data) != "h-1" || len(stored.Header) > 0 != (header > 0) {
			t.Fatalf("%s holds %+v, %v at its barrier", stream, stored, err)
		}
		if header > 0 && stored.Header.Get("Nats-TTL") != "72h0m0s" {
			t.Fatalf("%s's barrier holds the header %v", stream, stored.Header)
		}
	}
	for _, stream := range []string{"KV_moved", topology.MeasureStream} {
		if seq, err := holdrecord.StreamBarrier(ctx, js, stream, "h-1"); err == nil {
			t.Errorf("the barrier on %s answered %d", stream, seq)
		}
	}
}
