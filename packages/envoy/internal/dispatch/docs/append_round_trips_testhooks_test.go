//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/xidwindowtest"
)

// The room batch's transaction-id window, declared as the per-route window tests declare a
// route's (docs/xid_window_test.go) but measured here instead: the xid rig reads a transaction
// from the BEGIN and COMMIT its backend sent as statements of their own, and this transaction
// sends both inside pipelines (appendRoomTx), so the rig sees no transaction of it at all. What
// the rig would assert of a route - the window holds the write phase's one batch and its COMMIT,
// and nothing else - is asserted here over the trips the recorder saw: every statement that
// writes is in the one pipeline that also commits, so the transaction holds an xid from that
// pipeline's first statement to the commit that ends it, and nothing runs in between.
//
// It is measured over the one path that could hold an id longer, a document whose prune a crash
// left half done: the rest of that prune - the checkpoint taken and the rows above its ceiling
// deleted - is queued with the append's writes, and the extra round trip it costs is the gate
// read again, bounded by the ceiling. Run between the two gate reads instead, those two deletes
// would open the window before the gate's verdict and before the decode a replaced history costs
// it (gateAppend, storedHistoryHolds), which is Go work this transaction must not hold an xid
// across.
func TestARoomsAppendBatchHoldsItsXidForItsWritesPipelineAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, artifactID, recorder := tracedRoomService(t)
	versioned := service.persistence.(*PgVersioned)
	for range 2 {
		if _, err := versioned.AppendUpdatesWithCredit(ctx, artifactID,
			[]BrowserUpdate{{Update: paragraphUpdate(), ContentChanged: true}}); err != nil {
			t.Fatalf("seed the document's history: %v", err)
		}
	}
	head, err := versioned.head(ctx, service.store.Pool, artifactID)
	if err != nil {
		t.Fatalf("read the document's head: %v", err)
	}
	if head < 2 {
		t.Fatalf("the document stands at version %d, want at least 2", head)
	}
	// The checkpoint a crashed prune left, with rows above its ceiling for the recovery queued
	// with the append's writes to delete.
	ceiling := int64(head) - 1
	if _, err := service.store.Pool.Exec(ctx, `
		insert into doc_checkpoints (artifact_id, ceiling) values ($1, $2)
	`, artifactID, ceiling); err != nil {
		t.Fatalf("leave a half-done prune's checkpoint: %v", err)
	}

	recorder.reset()
	stored, err := versioned.AppendUpdatesWithCredit(ctx, artifactID,
		[]BrowserUpdate{{Update: paragraphUpdate(), ContentChanged: true}})
	if err != nil {
		t.Fatalf("append the room's update: %v", err)
	}
	if stored != persistence.Version(ceiling+1) {
		t.Fatalf("the append stored version %d, want %d: the prune's rest did not run with its writes",
			stored, ceiling+1)
	}
	var checkpoints int
	if err := service.store.Pool.QueryRow(ctx,
		`select count(*) from doc_checkpoints where artifact_id = $1`, artifactID).Scan(&checkpoints); err != nil {
		t.Fatalf("count the document's checkpoints: %v", err)
	}
	if checkpoints != 0 {
		t.Fatalf("the append left the prune's checkpoint standing")
	}

	if failure := appendXidWindowFailure(recorder.recorded()); failure != "" {
		t.Fatal(failure)
	}
}

// appendXidWindowFailure judges, over the round trips one room append sent, what the xid rig
// would assert of a route: the transaction's first writing statement and its commit are in the
// same round trip, that trip is the writes pipeline, and nothing of the append's runs between
// them. It answers the failure to report, or "" when the shape holds.
//
// It is a function rather than a run of assertions inside the test so a test can feed it a
// sequence no appendRoomTx sends and watch it red (TestTheRoomAppendXidCheckRedsOnAFedSequence),
// which the test above cannot show of itself: a guard whose rule is never seen to fail guards
// nothing.
func appendXidWindowFailure(trips []roundTrip) string {
	labels := roundTripLabels(trips)
	writing, committing := -1, -1
	for index, trip := range trips {
		if trip.prepare {
			continue
		}
		for _, sql := range trip.sql {
			if xidwindowtest.XidAssigningSQL(sql) && writing < 0 {
				writing = index
			}
			if oneLineSQL(sql) == "commit" {
				committing = index
			}
		}
	}
	if writing < 0 || committing < 0 {
		return fmt.Sprintf("the append sent no write and no commit, so nothing here says where its xid window is:\n\t%s",
			strings.Join(labels, "\n\t"))
	}
	if writing != committing {
		return fmt.Sprintf("the append's first write is round trip %d (%s) and its commit round trip %d (%s), so it holds a transaction id across %d round trip(s) of its own:\n\t%s",
			writing+1, labels[writing], committing+1, labels[committing], committing-writing, strings.Join(labels, "\n\t"))
	}
	if label := labels[writing]; label != "the append's writes (one batch)" {
		return fmt.Sprintf("the append's window is round trip %d, %q, want the writes pipeline:\n\t%s",
			writing+1, label, strings.Join(labels, "\n\t"))
	}
	return ""
}

// The guard's check fed round-trip sequences by hand, each a shape appendRoomTx does not send,
// and the one it does. It needs no database: the check reads the SQL each trip carried and
// nothing else. The gap this transaction's shape keeps out is among them - the commit sent a
// round trip after the writes, which the append's own pipeline rules out - so the check is known
// to red on the one fault this transaction's shape exists to keep out, and on what each red says.
func TestTheRoomAppendXidCheckRedsOnAFedSequence(t *testing.T) {
	t.Parallel()
	lock := `select pg_advisory_lock(hashtext($1))`
	unlock := roundTrip{sql: []string{`select pg_advisory_unlock(hashtext($1))`}}
	insert := `insert into doc_updates (artifact_id, version, update) values ($1, $2, $3)`
	prune := `delete from doc_updates where artifact_id = $1 and version <= $2`
	opening := roundTrip{batch: true, sql: []string{lock, `begin`, appendGateStatement}}
	writes := roundTrip{batch: true, sql: []string{insert}}
	writesAndCommit := roundTrip{batch: true, sql: []string{insert, `commit`}}
	read := roundTrip{sql: []string{appendGateStatement}}
	commit := roundTrip{sql: []string{`commit`}}
	for _, fed := range []struct {
		what  string
		trips []roundTrip
		red   bool
		// says is what the check must name when it reds on the sequence: a guard that reds
		// without naming where the window ran says nothing the next reader can act on.
		says string
	}{
		{"the shape the append sends", []roundTrip{opening, writesAndCommit, unlock}, false, ""},
		{"a commit sent a round trip after the writes", []roundTrip{opening, writes, commit, unlock}, true, "holds a transaction id across"},
		{"a read between the writes and the commit", []roundTrip{opening, writes, read, commit, unlock}, true, "holds a transaction id across"},
		{"a prune's delete in the opening pipeline", []roundTrip{{batch: true, sql: []string{lock, `begin`, prune, appendGateStatement}}, writesAndCommit, unlock}, true, "holds a transaction id across"},
		{"a window that is no pipeline of writes", []roundTrip{{batch: true, sql: []string{lock, `begin`, prune, `commit`}}, unlock}, true, "want the writes pipeline"},
		{"an append that neither wrote nor committed", []roundTrip{opening, read, unlock}, true, "sent no write and no commit"},
	} {
		t.Run(fed.what, func(t *testing.T) {
			failure := appendXidWindowFailure(fed.trips)
			if fed.red && failure == "" {
				t.Fatalf("the check passed %s, so it would pass that of the append itself", fed.what)
			}
			if !fed.red && failure != "" {
				t.Fatalf("the check red on %s, the shape appendRoomTx sends: %s", fed.what, failure)
			}
			if fed.red {
				if !strings.Contains(failure, fed.says) {
					t.Fatalf("the check reds on %s with %q, want it to say %q", fed.what, failure, fed.says)
				}
				t.Logf("the check reds on %s: %s", fed.what, failure)
			}
		})
	}
}

// What xidwindowtest.XidAssigningSQL takes for a statement that assigns a transaction id, and what
// it does not: the rule appendXidWindowFailure judges an append's queued statements by, which
// stands in for the xid rig over a transaction the rig sees nothing of (room_appends.go's
// appendRoomTx). The two an append's own writes do not cover are the pg_current_xact_id() an
// event's write phase takes its id with (events.lockEventOwner) and a trailing row lock: neither
// writes a row, and each opens the window all the same, so a pipeline that queued one before the
// commit would be a gap this guard must see. The call that asks whether an id was assigned
// without assigning one is the near miss they must not drag in.
func TestXidAssigningSQLKnowsWhatTakesATransactionId(t *testing.T) {
	t.Parallel()
	for sql, want := range map[string]bool{
		`insert into doc_updates (artifact_id) values ($1)`:       true,
		"update artifacts\n\t\tset title = $2\n\t\twhere id = $1": true,
		`delete from doc_checkpoints where artifact_id = $1`:      true,
		`select status from issues where key = $1 for update`:     true,
		`select key from issues where key = $1
		for no key update`: true,
		`select 1 from issues where key = $1 for share`:               true,
		`select pg_current_xact_id()`:                                 true,
		`select pg_current_xact_id_if_assigned()`:                     false,
		`select status, closed_at is null from issues where key = $1`: false,
		`select pg_advisory_lock(hashtext($1))`:                       false,
		`begin`:                                                       false,
		`commit`:                                                      false,
	} {
		if got := xidwindowtest.XidAssigningSQL(sql); got != want {
			t.Errorf("xidwindowtest.XidAssigningSQL(%q) = %v, want %v", sql, got, want)
		}
	}
}
