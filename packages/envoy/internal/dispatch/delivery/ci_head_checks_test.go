package delivery

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ci_head_checks_test.go holds the reader of intake's CI evidence revisions (ci_head_checks.go) to
// its rules: it binds Dispatch's durable on the revisions stream and makes none, stores each
// revision in intake's source order by the contract's own order of observations, writes nothing of
// a revision that is not newer than the head's stored one, acknowledges a revision only once its
// rows commit, applies two revisions of one head one after the other, acknowledges, counts and logs
// a message that is no revision and writes nothing of it, and logs its counts each hour. Each test
// runs on a NATS server and a database of its own, with the stream and the durable taken from
// topology.Declared() through testnats.CIRevisions, with one replica for the fixture's single
// server. It publishes each revision as intake does: its recorded bytes or the contract's own text
// (cievidence.EncodeRevision) on the head's subject.

// TestARevisionIsStoredInIntakesSourceOrder: One run of a head moves through its states in
// intake's revisions, each stored as the revision holds it: queued, in progress, completed. A later
// revision of a new record series, which intake started after its record of the head expired,
// carries the run in progress again, from a webhook GitHub sent late: the contract's order puts
// that observation before the completed one, so the copy keeps the completed run. A read answer of
// the same completed observation then moves the run nowhere and gives it the answer's fields and
// read point, which the copy takes.
func TestARevisionIsStoredInIntakesSourceOrder(t *testing.T) {
	t.Parallel()
	rig := newCIRevisionsRig(t)
	reader := rig.startCIReader(t, rig.pool, nil)
	head := ciTestHead(1)
	answered := ciTestRun(7, cievidence.RunCompleted, cievidence.ConclusionFailure, 3)
	answered.Output = cievidence.Output{Title: "go-checks failed", Summary: "The read answer's summary."}
	answered.Read = &cievidence.ReadPoint{Boundary: 3, ReadAt: ciTestStart.Add(time.Hour)}
	for index, step := range []struct {
		name    string
		carried cievidence.CheckRun
		kept    cievidence.CheckRun
		wrote   int64
	}{
		{"queued", ciTestRun(7, cievidence.RunQueued, "", 1), ciTestRun(7, cievidence.RunQueued, "", 1), 1},
		{"in progress", ciTestRun(7, cievidence.RunInProgress, "", 2), ciTestRun(7, cievidence.RunInProgress, "", 2), 2},
		{"completed", ciTestRun(7, cievidence.RunCompleted, cievidence.ConclusionFailure, 3), ciTestRun(7, cievidence.RunCompleted, cievidence.ConclusionFailure, 3), 3},
		{"in progress again, from a new record series", ciTestRun(7, cievidence.RunInProgress, "", 1), ciTestRun(7, cievidence.RunCompleted, cievidence.ConclusionFailure, 3), 3},
		{"the read answer of the completed run", answered, answered, 5},
	} {
		number := uint64(index + 1)
		rig.publish(t, ciTestRevision(head, number, []cievidence.CheckRun{step.carried}))
		reader.next(t, ciRevisionApplied, "revision "+strconv.FormatUint(number, 10)+": "+step.name)
		wantHeadAt(t, rig.copied(t, head), int64(number), true, true)
		wantCopiedRun(t, rig.copiedRun(t, head), step.kept, false, step.wrote)
	}
}

// TestAnEqualObservationKeepsItsNewSeriesSequence exercises full records across record-series
// resets, not the publisher's handling of a duplicate observation. The copy keeps the incoming
// sequence in either direction for later read boundaries, while an equal ordinary observation
// cannot clear an unresolved run.
func TestAnEqualObservationKeepsItsNewSeriesSequence(t *testing.T) {
	t.Parallel()
	rig := newCIRevisionsRig(t)
	reader := rig.startCIReader(t, rig.pool, nil)
	for index, tc := range []struct {
		name       string
		seq        uint64
		unresolved bool
		olderRead  bool
	}{
		{"a higher sequence", 1, false, true},
		{"a lower sequence from a new series", 10, false, false},
		{"an equal ordinary observation of an unresolved run", 1, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			head := ciTestHead(1400 + index)
			first := ciTestRun(int64(81+index), cievidence.RunCompleted, cievidence.ConclusionSuccess, tc.seq)
			first.Unresolved = tc.unresolved
			rev := ciTestRevision(head, 10, []cievidence.CheckRun{first})
			rev.Settled = !tc.unresolved
			rig.publish(t, rev)
			reader.next(t, ciRevisionApplied, "the prior record series")

			equal := first
			equal.Seq, equal.Unresolved = 2, false
			rev = ciTestRevision(head, 11, []cievidence.CheckRun{equal})
			rev.Settled = !tc.unresolved
			rig.publish(t, rev)
			reader.next(t, ciRevisionApplied, "the equal ordinary observation")
			wantHeadAt(t, rig.copied(t, head), 11, !tc.unresolved, true)
			wantCopiedRun(t, rig.copiedRun(t, head), equal, tc.unresolved, 11)

			if tc.olderRead {
				early := ciTestRun(first.ID, cievidence.RunCompleted, cievidence.ConclusionFailure, 3)
				early.Read = &cievidence.ReadPoint{Boundary: 1, ReadAt: ciTestStart.Add(time.Hour)}
				rev = ciTestRevision(head, 12, []cievidence.CheckRun{early})
				rev.Settled, rev.AnswersRead = false, true
				rig.publish(t, rev)
				reader.next(t, ciRevisionApplied, "the differing read before the new sequence")
				wrote := int64(12)
				if tc.unresolved {
					wrote = 11
				}
				wantHeadAt(t, rig.copied(t, head), 12, false, true)
				wantCopiedRun(t, rig.copiedRun(t, head), equal, true, wrote)
			}

			answered := ciTestRun(first.ID, cievidence.RunCompleted, cievidence.ConclusionFailure, 4)
			answered.Read = &cievidence.ReadPoint{Boundary: 2, ReadAt: ciTestStart.Add(2 * time.Hour)}
			rev = ciTestRevision(head, 13, []cievidence.CheckRun{answered})
			rev.AnswersRead = true
			rig.publish(t, rev)
			reader.next(t, ciRevisionApplied, "the differing read covering the new sequence")
			wantHeadAt(t, rig.copied(t, head), 13, true, true)
			wantCopiedRun(t, rig.copiedRun(t, head), answered, false, 13)
		})
	}
}

// TestAnOlderObservationNeverMovesACheckBack: Revision 1 holds a run of a head completed with a
// failure. Intake's record of the head then expires, and a later revision of the new record series
// carries the same run completed with a pass, an observation GitHub made before the failure and
// sent late. Neither completed observation settles the other by the contract's order, so the copy
// keeps the failure, unresolved, and the results read derives no pass from it: a newer fail stays
// a fail.
func TestAnOlderObservationNeverMovesACheckBack(t *testing.T) {
	t.Parallel()
	rig := newCIRevisionsRig(t)
	reader := rig.startCIReader(t, rig.pool, nil)
	head := ciTestHead(2)
	failed := ciTestRun(25, cievidence.RunCompleted, cievidence.ConclusionFailure, 4)
	failed.CompletedAt = ciTestStart.Add(20 * time.Minute)
	rig.publish(t, ciTestRevision(head, 1, []cievidence.CheckRun{failed}))
	reader.next(t, ciRevisionApplied, "revision 1, the failure")
	passed := ciTestRun(25, cievidence.RunCompleted, cievidence.ConclusionSuccess, 1)
	passed.CompletedAt = ciTestStart.Add(10 * time.Minute)
	rig.publish(t, ciTestRevision(head, 2, []cievidence.CheckRun{passed}))
	reader.next(t, ciRevisionApplied, "revision 2, the old pass of a new record series")

	wantHeadAt(t, rig.copied(t, head), 2, true, true)
	wantCopiedRun(t, rig.copiedRun(t, head), failed, true, 2)
}

// TestARedeliveredRevisionWritesNothingNew: Revisions 1 and 2 of a head are applied. Revision 2
// then comes again, as NATS delivers a revision again whose acknowledgement it never had, and so
// does revision 1: neither is newer than the head's stored revision, so each writes no row, which
// keeps the transaction id that last wrote it (xmin), and each is acknowledged.
func TestARedeliveredRevisionWritesNothingNew(t *testing.T) {
	t.Parallel()
	rig := newCIRevisionsRig(t)
	reader := rig.startCIReader(t, rig.pool, nil)
	head := ciTestHead(3)
	first := ciTestRevision(head, 1, []cievidence.CheckRun{ciTestRun(31, cievidence.RunInProgress, "", 1)},
		ciTestStatus(1, cievidence.StatePending, ciTestStart))
	second := ciTestRevision(head, 2, []cievidence.CheckRun{ciTestRun(31, cievidence.RunCompleted, cievidence.ConclusionSuccess, 2)},
		ciTestStatus(2, cievidence.StateSuccess, ciTestStart.Add(time.Minute)))
	rig.publish(t, first)
	reader.next(t, ciRevisionApplied, "revision 1")
	rig.publish(t, second)
	reader.next(t, ciRevisionApplied, "revision 2")
	written := rig.rowVersions(t, head)

	rig.publish(t, second)
	reader.next(t, ciRevisionNotNewer, "revision 2 again")
	rig.publish(t, first)
	reader.next(t, ciRevisionNotNewer, "revision 1 again")
	rig.awaitDurableSettled(t, cievidence.DispatchDurable)

	if again := rig.rowVersions(t, head); again != written {
		t.Errorf("the copy's rows of %s were written again (xmin of the head, its checks and its statuses %s, then %s); a revision not newer writes nothing", head, written, again)
	}
	wantHeadAt(t, rig.copied(t, head), 2, true, true)
	wantCopiedRun(t, rig.copiedRun(t, head), second.Record.CheckRuns[0], false, 2)
	wantCopiedStatus(t, rig.copiedStatuses(t, head)["deploy/preview"], second.Record.Statuses[0], 2)
}

// TestTheCopyKeepsTheSuitesOfItsNewestRevision exercises suite-only revisions through the
// durable: the newest revision replaces the whole set, even with an empty set, while repeated,
// older and invalid revisions leave the stored rows unchanged. Each invalid revision is the
// contract's own text of a revision whose one suite breaks a suite rule, and the reader's line of
// it names that rule.
func TestTheCopyKeepsTheSuitesOfItsNewestRevision(t *testing.T) {
	t.Parallel()
	rig := newCIRevisionsRig(t)
	reader := rig.startCIReader(t, rig.pool, nil)
	head := ciTestHead(60)
	key := ciKeyOf(head)
	type suiteRow struct {
		cievidence.CheckSuite
		revision int64
		xmin     string
	}
	readSuites := func() []suiteRow {
		t.Helper()
		rows, err := rig.pool.Query(rig.ctx, `
			select check_suite_id, workflow_path, workflow_run_id, attempts, revision, xmin::text
			from ci_head_suites where repo = $1 and head_sha = $2 order by check_suite_id`,
			key.Repo, key.HeadSHA)
		if err != nil {
			t.Fatalf("read the suites of %s: %v", head, err)
		}
		defer rows.Close()
		var suites []suiteRow
		for rows.Next() {
			var suite suiteRow
			var attempts []byte
			if err := rows.Scan(&suite.ID, &suite.WorkflowPath, &suite.WorkflowRunID, &attempts,
				&suite.revision, &suite.xmin); err != nil {
				t.Fatalf("read a stored suite of %s: %v", head, err)
			}
			if err := json.Unmarshal(attempts, &suite.Attempts); err != nil {
				t.Fatalf("decode suite %d's stored attempts %q: %v", suite.ID, attempts, err)
			}
			if suite.Attempts == nil {
				t.Fatalf("suite %d's attempts are %q, want a JSON array, not null", suite.ID, attempts)
			}
			if len(suite.Attempts) == 0 && string(attempts) != "[]" {
				t.Fatalf("suite %d's empty attempts are %q, want []", suite.ID, attempts)
			}
			suites = append(suites, suite)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the suites of %s: %v", head, err)
		}
		return suites
	}
	wantSuites := func(want []cievidence.CheckSuite, revision int64) []suiteRow {
		t.Helper()
		got := readSuites()
		if len(got) != len(want) {
			t.Fatalf("the copy holds suites %+v, want exactly %+v", got, want)
		}
		for i, suite := range got {
			if !reflect.DeepEqual(suite.CheckSuite, want[i]) || suite.revision != revision {
				t.Errorf("stored suite = %+v at revision %d, want %+v at revision %d",
					suite.CheckSuite, suite.revision, want[i], revision)
			}
		}
		return got
	}

	first := ciTestRevision(head, 1, nil)
	first.Record.CheckSuites = []cievidence.CheckSuite{
		{ID: 1, WorkflowPath: ".github/workflows/ci.yaml", WorkflowRunID: 101,
			Attempts: []cievidence.WorkflowAttempt{{Number: 1, StartedAt: ciTestStart}}},
		{ID: 2, WorkflowPath: ".github/workflows/release.yaml", WorkflowRunID: 202,
			Attempts: []cievidence.WorkflowAttempt{{Number: 1, StartedAt: ciTestStart.Add(time.Minute)}}},
	}
	rig.publish(t, first)
	reader.next(t, ciRevisionApplied, "revision 1 with two suites and no checks or statuses")
	wantHeadAt(t, rig.copied(t, head), 1, true, true)
	wantSuites(first.Record.CheckSuites, 1)
	if got := readCIHeadRows(t, rig.ctx, rig.pool, key); got != (ciHeadRows{heads: 1, suites: 2}) {
		t.Fatalf("a suite-only revision wrote rows %+v, want only the head and its suites", got)
	}

	second := ciTestRevision(head, 2, nil)
	updated := first.Record.CheckSuites[0]
	updated.Attempts = []cievidence.WorkflowAttempt{
		first.Record.CheckSuites[0].Attempts[0],
		{Number: 2, StartedAt: ciTestStart.Add(time.Hour)},
	}
	second.Record.CheckSuites = []cievidence.CheckSuite{updated, {ID: 3}}
	rig.publish(t, second)
	reader.next(t, ciRevisionApplied, "revision 2 replaces suite 2 with an id-only suite")
	written := wantSuites([]cievidence.CheckSuite{updated, {ID: 3, Attempts: []cievidence.WorkflowAttempt{}}}, 2)

	for _, revision := range []cievidence.Revision{second, first} {
		rig.publish(t, revision)
		reader.next(t, ciRevisionNotNewer, "a repeated or older revision")
		if got := readSuites(); !reflect.DeepEqual(got, written) {
			t.Errorf("revision %d changed stored suites or their row versions:\ngot %+v\nwant %+v", revision.Seq, got, written)
		}
		wantHeadAt(t, rig.copied(t, head), 2, true, true)
	}

	counted := reader.notRevisions(t)
	for _, breach := range []struct {
		suite  cievidence.CheckSuite
		reason string
	}{
		{cievidence.CheckSuite{ID: 1, WorkflowPath: ".github/workflows/\x00ci.yaml"}, "workflow path holds U+0000"},
		{cievidence.CheckSuite{ID: 0}, "a check suite has the id 0"},
	} {
		invalid := ciTestRevision(head, 3, nil)
		invalid.Record.CheckSuites = []cievidence.CheckSuite{breach.suite}
		sequence := rig.publishOn(t, cievidence.HeadSubject(head), uncheckedRevisionText(t, invalid))
		handled := reader.next(t, ciNotARevision, "invalid suite metadata: "+breach.reason)
		if handled.streamSeq != sequence {
			t.Errorf("the reader skipped stream sequence %d, want %d", handled.streamSeq, sequence)
		}
		// The reader logs the refusal before it reports the message done, so its line is there.
		named := false
		for _, line := range reader.lines(t, ciNotARevisionLine) {
			if refusal, _ := line["error"].(string); line["stream_seq"] == float64(sequence) && strings.Contains(refusal, breach.reason) {
				named = true
			}
		}
		if !named {
			t.Errorf("the reader logged no line %q at stream sequence %d naming %q: %s",
				ciNotARevisionLine, sequence, breach.reason, reader.logs.Lines(ciNotARevisionLine))
		}
		rig.awaitDurableSettled(t, cievidence.DispatchDurable)
		if got := readSuites(); !reflect.DeepEqual(got, written) {
			t.Errorf("invalid suite metadata changed stored suites or their row versions:\ngot %+v\nwant %+v", got, written)
		}
		wantHeadAt(t, rig.copied(t, head), 2, true, true)
	}
	if grew := reader.notRevisions(t) - counted; grew != 2 {
		t.Errorf("%s grew by %d, want 2 invalid suite messages", ciNotARevisionMetric, grew)
	}

	rig.publish(t, ciTestRevision(head, 3, nil))
	reader.next(t, ciRevisionApplied, "revision 3 clears the suites with no checks or statuses")
	rig.awaitDurableSettled(t, cievidence.DispatchDurable)
	wantHeadAt(t, rig.copied(t, head), 3, true, true)
	wantSuites(nil, 3)
}

// uncheckedRevisionText is revision's text as EncodeRevision writes it, its JSON under the kind
// ci-revision compressed with deflate at EncodeRevision's level, written with none of
// EncodeRevision's rules: the text a writer that bypasses EncodeRevision publishes, which only the
// rules DecodeRevision applies to the revision it holds refuse.
func uncheckedRevisionText(t *testing.T, revision cievidence.Revision) []byte {
	t.Helper()
	plain, err := json.Marshal(struct {
		Kind string `json:"kind"`
		cievidence.Revision
	}{Kind: "ci-revision", Revision: revision})
	if err != nil {
		t.Fatalf("encode revision %d of %s: %v", revision.Seq, revision.Head(), err)
	}
	var compressed bytes.Buffer
	writer, err := flate.NewWriter(&compressed, 6)
	if err != nil {
		t.Fatalf("make the deflater of revision %d of %s: %v", revision.Seq, revision.Head(), err)
	}
	if _, err := writer.Write(plain); err != nil {
		t.Fatalf("deflate revision %d of %s: %v", revision.Seq, revision.Head(), err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("end the deflate stream of revision %d of %s: %v", revision.Seq, revision.Head(), err)
	}
	return compressed.Bytes()
}

// rowVersions is the transaction id that last wrote each row of head in the copy (xmin), the head's
// row, then its checks', then its statuses'.
func (rig *ciRevisionsRig) rowVersions(t *testing.T, head cievidence.Head) string {
	t.Helper()
	key := ciKeyOf(head)
	var versions string
	if err := rig.pool.QueryRow(rig.ctx, `
		select (select string_agg(xmin::text, ',') from ci_heads where repo = $1 and head_sha = $2) || '/' ||
			(select string_agg(xmin::text, ',' order by check_run_id) from ci_head_checks where repo = $1 and head_sha = $2) || '/' ||
			(select string_agg(xmin::text, ',' order by context) from ci_head_statuses where repo = $1 and head_sha = $2)`,
		key.Repo, key.HeadSHA).Scan(&versions); err != nil {
		t.Fatalf("read the row versions of %s: %v", head, err)
	}
	return versions
}

// holdAtCommit holds the transaction a statement of which runs on its pool at that transaction's
// commit, until release is closed, and closes held as it holds it: just before the commit is sent,
// the transaction's rows written and not yet committed, or, where afterCommit is set, once the
// commit has gone through, before its caller has the commit's answer.
type holdAtCommit struct {
	afterCommit bool
	once        sync.Once
	held        chan struct{}
	release     chan struct{}
}

func (h *holdAtCommit) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !h.afterCommit && data.SQL == "commit" {
		h.hold()
	}
	return ctx
}

func (h *holdAtCommit) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if h.afterCommit && data.Err == nil && data.CommandTag.String() == "COMMIT" {
		h.hold()
	}
}

// hold closes held and waits for release, the first time it is called.
func (h *holdAtCommit) hold() {
	h.once.Do(func() {
		close(h.held)
		<-h.release
	})
}

// TestARevisionIsAcknowledgedOnlyAfterItsRowsCommit: The reader's transaction of a revision is
// held once its rows are written, just before its commit. Meanwhile no reader of the database sees
// the head, and the durable holds the revision delivered and unacknowledged, which a reader whose
// connection has reached the server would have acknowledged; once the commit goes through, the
// head's rows are there and the revision is acknowledged.
func TestARevisionIsAcknowledgedOnlyAfterItsRowsCommit(t *testing.T) {
	t.Parallel()
	rig := newCIRevisionsRig(t)
	hold := &holdAtCommit{held: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(hold.release) })
	reader := rig.startCIReader(t, storetest.Traced(t, rig.pool, hold, nil), nil)
	// Registered after the reader's stop, so it runs first: a reader held at its commit returns
	// from Run only once the hold is let go.
	t.Cleanup(release)
	head := ciTestHead(4)
	rev := ciTestRevision(head, 1, []cievidence.CheckRun{ciTestRun(41, cievidence.RunCompleted, cievidence.ConclusionSuccess, 1)})
	rig.publish(t, rev)
	testwait.Receive(t, "the reader's transaction of revision 1 to reach its commit", hold.held)

	if got := readCIHeadRows(t, rig.ctx, rig.pool, ciKeyOf(head)); got != (ciHeadRows{}) {
		t.Fatalf("the copy holds %+v of %s before the reader commits its revision", got, head)
	}
	if err := reader.conn.Flush(); err != nil {
		t.Fatalf("flush the reader's connection: %v", err)
	}
	if info := rig.durable(t, cievidence.DispatchDurable); info.NumAckPending != 1 || info.NumPending != 0 {
		t.Fatalf("before the reader's commit the durable holds %d messages awaiting acknowledgement and %d pending, want the revision delivered and unacknowledged: the reader acknowledged it before its rows committed",
			info.NumAckPending, info.NumPending)
	}

	release()
	reader.next(t, ciRevisionApplied, "revision 1, once its commit goes through")
	rig.awaitDurableSettled(t, cievidence.DispatchDurable)
	if got := readCIHeadRows(t, rig.ctx, rig.pool, ciKeyOf(head)); got != (ciHeadRows{heads: 1, checks: 1}) {
		t.Errorf("once the reader committed, the copy holds %+v of %s, want its row and its one check", got, head)
	}
}

// TestAHeadWithNoCheckRunIsHeldApartFromAnUnknownHead: A revision of a head whose record holds
// no check run makes the head held, at its revision, with no run of any name: intake holds the head
// and no run of that name. A head no revision reached is not held, whether a results read enrolled
// it or the copy has never heard of it. A head whose record holds statuses and no check run holds
// them under its row.
func TestAHeadWithNoCheckRunIsHeldApartFromAnUnknownHead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		statuses []cievidence.Status
	}{
		{"a record of no check run and no status", nil},
		{"a record of statuses and no check run", []cievidence.Status{ciTestStatus(1, cievidence.StateSuccess, ciTestStart)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIRevisionsRig(t)
			reader := rig.startCIReader(t, rig.pool, nil)
			held, enrolled, unknown := ciTestHead(51), ciTestHead(52), ciTestHead(53)
			enrollCIHeads(t, rig.ctx, rig.pool, ciTestStart, ciKeyOf(enrolled))
			rig.publish(t, ciTestRevision(held, 1, nil, row.statuses...))
			reader.next(t, ciRevisionApplied, "revision 1 of the head of no check run")

			copies, err := ReadCIHeadCopies(rig.ctx, rig.pool, []CIHead{ciKeyOf(held), ciKeyOf(enrolled), ciKeyOf(unknown)}, []string{"go-checks"})
			if err != nil {
				t.Fatalf("read the copy: %v", err)
			}
			wantHeadAt(t, copies[ciKeyOf(held)], 1, true, true)
			if checks := copies[ciKeyOf(held)].Checks; len(checks) != 0 {
				t.Errorf("the head of no check run holds the checks %+v", checks)
			}
			if copied := copies[ciKeyOf(enrolled)]; !copied.Known || copied.Held {
				t.Errorf("the enrolled head no revision reached is known %t, held %t; want it known and not held, a gap of the copy", copied.Known, copied.Held)
			}
			if copied := copies[ciKeyOf(unknown)]; copied.Known || copied.Held {
				t.Errorf("the head the copy never heard of is known %t, held %t; want neither", copied.Known, copied.Held)
			}
			statuses := rig.copiedStatuses(t, held)
			if len(statuses) != len(row.statuses) {
				t.Fatalf("the head holds %d statuses, want %d: %+v", len(statuses), len(row.statuses), statuses)
			}
			for _, status := range row.statuses {
				wantCopiedStatus(t, statuses[status.Context], status, 1)
			}
		})
	}
}

// TestARecordedRevisionKeepsEveryFieldTheResultsReadTakes: The reader stores the fixture's
// exact payload and keeps each run's App id and slug, check-run and check-suite ids, workflow event,
// name, status, conclusion, start and completion times, URL, output title and summary, unresolved
// state, record sequence and read point, and the run's and head's revision. The chosen revision
// holds a suite and workflow event, a completed run with output, and a queued or in-progress run.
func TestARecordedRevisionKeepsEveryFieldTheResultsReadTakes(t *testing.T) {
	t.Parallel()
	recorded := readRecordedCIRevision(t, 11)
	rev := recorded.revision
	var hasSuiteAndEvent, hasCompletedOutput, hasUnsettled bool
	names := make([]string, 0, len(rev.Record.CheckRuns))
	for _, run := range rev.Record.CheckRuns {
		hasSuiteAndEvent = hasSuiteAndEvent || run.CheckSuiteID != 0 && run.WorkflowEvent != ""
		hasCompletedOutput = hasCompletedOutput || run.Status == cievidence.RunCompleted && run.Output.Title != "" && run.Output.Summary != ""
		hasUnsettled = hasUnsettled || run.Status == cievidence.RunQueued || run.Status == cievidence.RunInProgress
		names = append(names, run.Name)
	}
	if !hasSuiteAndEvent || !hasCompletedOutput || !hasUnsettled {
		t.Fatalf("fixture line 11 has a check-suite id and workflow event %t, completed output title and summary %t, queued or in-progress run %t; want each",
			hasSuiteAndEvent, hasCompletedOutput, hasUnsettled)
	}
	t.Logf("fixture line 11: %s revision %d, %d check runs", rev.Head(), rev.Seq, len(rev.Record.CheckRuns))
	rig := newCIRevisionsRig(t)
	reader := rig.startCIReader(t, rig.pool, nil)
	rig.publishOn(t, recorded.subject, recorded.data)
	reader.next(t, ciRevisionApplied, "the recorded revision of check runs")
	rig.awaitDurableSettled(t, cievidence.DispatchDurable)

	key := ciKeyOf(rev.Head())
	copies, err := ReadCIHeadCopies(rig.ctx, rig.pool, []CIHead{key}, names)
	if err != nil {
		t.Fatalf("read the copy of %s: %v", rev.Head(), err)
	}
	copied := copies[key]
	wantHeadAt(t, copied, int64(rev.Seq), rev.Settled, rev.Complete)
	if len(copied.Checks) != len(rev.Record.CheckRuns) {
		t.Fatalf("the copy holds %d check runs, want the fixture's %d", len(copied.Checks), len(rev.Record.CheckRuns))
	}
	byID := make(map[[2]int64]CopiedCheck, len(copied.Checks))
	for _, check := range copied.Checks {
		byID[[2]int64{check.AppID, check.ID}] = check
	}
	for _, run := range rev.Record.CheckRuns {
		check, ok := byID[[2]int64{run.AppID, run.ID}]
		if !ok {
			t.Errorf("the copy lacks App %d's check run %d", run.AppID, run.ID)
			continue
		}
		// Postgres stores the record's read point to microseconds. GitHub's run fields
		// remain the decoded values, and replay still sends the original payload.
		if run.Read != nil {
			read := *run.Read
			read.ReadAt = read.ReadAt.Truncate(time.Microsecond)
			run.Read = &read
		}
		wantCopiedRun(t, check, run, run.Unresolved, int64(rev.Seq))
	}
}

// TestAStatusIsStoredInGitHubsCreatedAtOrder: Two statuses of one context arrive in two
// revisions of its head, and the copy keeps the newer by GitHub's created_at, whatever its state:
// a newer pending status replaces an older success, and a newer success an older failure. Of two
// statuses created at one moment, the higher status id is the newer.
func TestAStatusIsStoredInGitHubsCreatedAtOrder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		older, newer  cievidence.Status
		newerRevision bool
	}{
		{"a newer pending after an older success",
			ciTestStatus(1, cievidence.StateSuccess, ciTestStart), ciTestStatus(2, cievidence.StatePending, ciTestStart.Add(time.Minute)), true},
		{"a newer success after an older failure",
			ciTestStatus(3, cievidence.StateFailure, ciTestStart), ciTestStatus(4, cievidence.StateSuccess, ciTestStart.Add(time.Minute)), true},
		{"of one created_at, the higher status id",
			ciTestStatus(5, cievidence.StateFailure, ciTestStart), ciTestStatus(6, cievidence.StatePending, ciTestStart), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIRevisionsRig(t)
			reader := rig.startCIReader(t, rig.pool, nil)
			head := ciTestHead(6)
			rig.publish(t, ciTestRevision(head, 1, nil, row.older))
			reader.next(t, ciRevisionApplied, "revision 1, the older status")
			rig.publish(t, ciTestRevision(head, 2, nil, row.newer))
			reader.next(t, ciRevisionApplied, "revision 2, the newer status")
			wantCopiedStatus(t, rig.copiedStatuses(t, head)["deploy/preview"], row.newer, 2)
		})
	}
}

// TestAnOlderStatusNeverMovesAContextBack: Revision 1 holds a context's failure. A later
// revision of a new record series carries an older success of the same context, created before
// the failure: the copy keeps the failure, as revision 1 wrote it, and a newer failure stays a
// failure.
func TestAnOlderStatusNeverMovesAContextBack(t *testing.T) {
	t.Parallel()
	rig := newCIRevisionsRig(t)
	reader := rig.startCIReader(t, rig.pool, nil)
	head := ciTestHead(7)
	failure := ciTestStatus(12, cievidence.StateFailure, ciTestStart.Add(10*time.Minute))
	rig.publish(t, ciTestRevision(head, 1, nil, failure))
	reader.next(t, ciRevisionApplied, "revision 1, the failure")
	rig.publish(t, ciTestRevision(head, 2, nil, ciTestStatus(11, cievidence.StateSuccess, ciTestStart)))
	reader.next(t, ciRevisionApplied, "revision 2, the older success")

	wantHeadAt(t, rig.copied(t, head), 2, true, true)
	wantCopiedStatus(t, rig.copiedStatuses(t, head)["deploy/preview"], failure, 1)
}

// TestARecordedRevisionKeepsEveryFieldOfAStatus: The reader stores the fixture's success
// and then pending status, keeping each context's state, target URL, description, created_at,
// status id, creator login and creator id, and its revision. Each decoded status names a creator,
// so dropping either creator field cannot pass on an empty value in the fixture.
func TestARecordedRevisionKeepsEveryFieldOfAStatus(t *testing.T) {
	t.Parallel()
	rig := newCIRevisionsRig(t)
	reader := rig.startCIReader(t, rig.pool, nil)
	for _, lineNumber := range []int{31, 32} {
		recorded := readRecordedCIRevision(t, lineNumber)
		rev := recorded.revision
		if rev.Head().SHA != "cbbfe0f20fa9e310a8ee618ef1f4974968509cd8" || len(rev.Record.Statuses) == 0 {
			t.Fatalf("fixture line %d must hold the recorded head's statuses, got %s with %d statuses",
				lineNumber, rev.Head(), len(rev.Record.Statuses))
		}
		for _, status := range rev.Record.Statuses {
			if status.CreatorLogin == "" || status.CreatorID == 0 {
				t.Fatalf("fixture line %d status %d has creator login %q and id %d, want both",
					lineNumber, status.ID, status.CreatorLogin, status.CreatorID)
			}
		}
		t.Logf("fixture line %d: %s revision %d, %d statuses", lineNumber, rev.Head(), rev.Seq, len(rev.Record.Statuses))
		rig.publishOn(t, recorded.subject, recorded.data)
		reader.next(t, ciRevisionApplied, "the recorded revision of statuses")
		rig.awaitDurableSettled(t, cievidence.DispatchDurable)

		wantHeadAt(t, rig.copied(t, rev.Head()), int64(rev.Seq), rev.Settled, rev.Complete)
		statuses := rig.copiedStatuses(t, rev.Head())
		if len(statuses) != len(rev.Record.Statuses) {
			t.Fatalf("the copy holds %d statuses, want the fixture's %d", len(statuses), len(rev.Record.Statuses))
		}
		for _, status := range rev.Record.Statuses {
			wantCopiedStatus(t, statuses[status.Context], status, int64(rev.Seq))
		}
	}
}

// holdAfterCIHeadLock holds a reader's transaction once the batch that carries its locked read of
// the head's row (lockCIHeadStatement) has ended, and hands the test that reader's connection then,
// idle in the transaction that holds the lock, so the test can ask the holder's backend what waits
// behind it (heldTx). The package's pauseAfterQuery holds inside the batch, while the batch holds
// the connection and no statement could be sent on it.
type holdAfterCIHeadLock struct {
	once    sync.Once
	held    chan *pgx.Conn
	release chan struct{}
}

// lockedReadBatch marks the context of a batch that carries the locked read.
type lockedReadBatch struct{}

func (h *holdAfterCIHeadLock) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (h *holdAfterCIHeadLock) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (h *holdAfterCIHeadLock) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		if query.SQL == lockCIHeadStatement {
			return context.WithValue(ctx, lockedReadBatch{}, true)
		}
	}
	return ctx
}

func (h *holdAfterCIHeadLock) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (h *holdAfterCIHeadLock) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	if ctx.Value(lockedReadBatch{}) == nil || data.Err != nil {
		return
	}
	h.once.Do(func() {
		h.held <- conn
		<-h.release
	})
}

// heldTx is the transaction of a reader holdAfterCIHeadLock holds, as storetest's lock waits read
// it: each sends QueryRow alone, which runs on the held backend, inside its transaction.
type heldTx struct {
	pgx.Tx
	conn *pgx.Conn
}

func (h heldTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return h.conn.QueryRow(ctx, sql, args...)
}

// TestTwoConsumersOfOneHeadKeepTheNewestRevision: Two processes read the durable. The head's
// row stands at revision 1. The first process's reader is held with revision 2 once it has read the
// head's stored revision under the lock of its row. The second process's reader then takes revision
// 3 and waits for that lock behind the first. Once the first is let go, it writes revision 2 and
// commits, and the second then reads revision 2 as the head's and writes revision 3 over it: the
// head holds revision 3's number, flags and evidence.
func TestTwoConsumersOfOneHeadKeepTheNewestRevision(t *testing.T) {
	t.Parallel()
	rig := newCIRevisionsRig(t)
	head := ciTestHead(8)
	seedCIRevision(t, rig.ctx, rig.pool, ciTestRevision(head, 1, []cievidence.CheckRun{ciTestRun(81, cievidence.RunQueued, "", 1)}))

	hold := &holdAfterCIHeadLock{held: make(chan *pgx.Conn, 1), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(hold.release) })
	first := rig.startCIReader(t, storetest.Traced(t, rig.pool, hold, nil), nil)
	// Registered after the first reader's stop, so it runs first: a reader held after its locked
	// read returns from Run only once the hold is let go.
	t.Cleanup(release)
	second := ciTestRevision(head, 2, []cievidence.CheckRun{ciTestRun(81, cievidence.RunInProgress, "", 2)})
	second.Settled, second.Complete = false, false
	rig.publish(t, second)
	holder := heldTx{conn: testwait.Receive(t, "the first reader to hold the head's row with revision 2", hold.held)}

	secondPool, secondPID := oneConnectionPool(t, rig.pool)
	other := rig.startCIReader(t, secondPool, nil)
	third := ciTestRevision(head, 3, []cievidence.CheckRun{ciTestRun(81, cievidence.RunCompleted, cievidence.ConclusionSuccess, 3)})
	rig.publish(t, third)
	handled, early := storetest.WaitForQueuedBehind(t, holder, secondPID, other.outcomes)
	if early {
		t.Errorf("the second reader finished revision 3 (%s) while the first held the head's row with revision 2: it did not wait for the lock of the head's row",
			ciRevisionOutcomeNames[handled.outcome])
	}

	release()
	first.next(t, ciRevisionApplied, "the first reader's revision 2")
	if !early {
		handled = testwait.Receive(t, "the second reader's revision 3", other.outcomes)
	}
	if handled.outcome != ciRevisionApplied {
		t.Fatalf("the second reader's revision 3 is %s, want applied", ciRevisionOutcomeNames[handled.outcome])
	}
	wantHeadAt(t, rig.copied(t, head), 3, true, true)
	wantCopiedRun(t, rig.copiedRun(t, head), third.Record.CheckRuns[0], false, 3)
}

// seedCIRevision applies rev to the copy in a transaction of its own, as the reader applies a
// revision it takes from the durable at the stream time ciTestStart.
func seedCIRevision(t *testing.T, ctx context.Context, pool *store.Pool, rev cievidence.Revision) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin revision %d of %s: %v", rev.Seq, rev.Head(), err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	applied, err := ApplyCIHeadRevision(ctx, tx, ciHeadRevisionOf(refs.Renames{}, rev, ciTestStart), ciCheckByContract, ciStatusByContract)
	if err != nil || !applied.Applied {
		t.Fatalf("apply revision %d of %s = %+v, %v; want it applied", rev.Seq, rev.Head(), applied, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit revision %d of %s: %v", rev.Seq, rev.Head(), err)
	}
}

// refuseCIHead makes every write of head's row in the copy fail, as a database that refuses the
// write fails it: a trigger of the test's own database raises on it.
func refuseCIHead(t *testing.T, ctx context.Context, pool *store.Pool, head CIHead) {
	t.Helper()
	for _, statement := range []string{
		`create function ci_test_refuse_head() returns trigger language plpgsql as $$
		begin
			raise exception 'this test refuses the write of %', new.head_sha;
		end;
		$$`,
		fmt.Sprintf(`create trigger ci_test_refuse_head before insert or update on ci_heads for each row
			when (new.head_sha = '%s') execute function ci_test_refuse_head()`, head.HeadSHA),
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("refuse the writes of %s@%s: %v", head.Repo, head.HeadSHA, err)
		}
	}
}

// TestEachHourLogsTheConsumersRevisionCounts: The reader logs one line ci_revisions_hour
// for each span it counts over. At the hour's end: in one hour the reader applies a revision, takes
// the same revision again, which is not newer and writes nothing, takes a message on a head's
// subject that is no revision, and fails to write a revision of another head, which the database
// refuses; at the hour's end it logs one line that counts one of each. At a stop: the reader's
// context ends while a revision is still in its hand, its commit gone through and the write held
// before it returns, so the revision is not yet acknowledged; once the write is let go, the reader
// acknowledges the revision and Run returns, and the one line it logged, of the part of the hour
// before the stop, counts the revision applied.
func TestEachHourLogsTheConsumersRevisionCounts(t *testing.T) {
	t.Parallel()
	t.Run("at the hour's end", func(t *testing.T) {
		t.Parallel()
		rig := newCIRevisionsRig(t)
		refused := ciTestHead(92)
		refuseCIHead(t, rig.ctx, rig.pool, ciKeyOf(refused))
		reader := rig.startCIReader(t, rig.pool, nil)
		head := ciTestHead(91)
		rev := ciTestRevision(head, 1, []cievidence.CheckRun{ciTestRun(911, cievidence.RunCompleted, cievidence.ConclusionSuccess, 1)})
		rig.publish(t, rev)
		reader.took(t, "the revision")
		rig.publish(t, rev)
		reader.took(t, "the same revision again")
		rig.publishOn(t, cievidence.HeadSubject(head), []byte(`{}`))
		reader.took(t, "the message that is no revision")
		rig.publish(t, ciTestRevision(refused, 1, nil))
		reader.took(t, "the revision whose write the database refuses")

		wantHourCounts(t, reader.hour(t), [ciRevisionOutcomes]int{ciRevisionApplied: 1, ciRevisionNotNewer: 1, ciNotARevision: 1, ciRevisionFailed: 1})
	})
	t.Run("at a stop with a revision in hand", func(t *testing.T) {
		t.Parallel()
		rig := newCIRevisionsRig(t)
		hold := &holdAtCommit{afterCommit: true, held: make(chan struct{}), release: make(chan struct{})}
		release := sync.OnceFunc(func() { close(hold.release) })
		reader := rig.startCIReader(t, storetest.Traced(t, rig.pool, hold, nil), nil)
		// Registered after the reader's stop, so it runs first: a reader held after its commit
		// returns from Run only once the hold is let go.
		t.Cleanup(release)
		rig.publish(t, ciTestRevision(ciTestHead(93), 1, []cievidence.CheckRun{ciTestRun(931, cievidence.RunCompleted, cievidence.ConclusionSuccess, 1)}))
		testwait.Receive(t, "the reader's commit of the revision to go through", hold.held)

		reader.stop()
		if err := reader.conn.Flush(); err != nil {
			t.Fatalf("flush the reader's connection: %v", err)
		}
		if info := rig.durable(t, cievidence.DispatchDurable); info.NumAckPending != 1 || info.NumPending != 0 {
			t.Fatalf("once the reader's context ended the durable holds %d messages awaiting acknowledgement and %d pending, want the revision delivered and unacknowledged, still in the reader's hand",
				info.NumAckPending, info.NumPending)
		}
		release()
		reader.next(t, ciRevisionApplied, "the revision in hand at the stop, once its write is let go")
		testwait.Receive(t, "the reader's Run to return once the revision in hand is done with", reader.returned)

		lines := reader.lines(t, ciRevisionsHourLine)
		if len(lines) != 1 {
			t.Fatalf("the stopped reader logged %d lines %s, want one, of the part of the hour before its stop: %v", len(lines), ciRevisionsHourLine, lines)
		}
		wantHourCounts(t, lines[0], [ciRevisionOutcomes]int{ciRevisionApplied: 1})
	})
}

// TestTheRevisionsStreamKeepsARevisionUntilDispatchAcknowledgesIt: The revisions stream, as the
// declaration makes it, has no age limit, refuses a publication when full rather than drop a stored
// revision, and keeps each revision until its consumers acknowledge it (interest retention). A
// revision published while no reader runs stays on the stream, pending on the durable; once the
// reader applies it and acknowledges it, the stream holds it no more.
func TestTheRevisionsStreamKeepsARevisionUntilDispatchAcknowledgesIt(t *testing.T) {
	t.Parallel()
	rig := newCIRevisionsRig(t)
	config := rig.stream(t).Config
	if config.MaxAge != 0 {
		t.Errorf("the revisions stream keeps a message for at most %s, want no age limit: an unacknowledged revision would expire", config.MaxAge)
	}
	if config.Discard != natsgo.DiscardNew {
		t.Errorf("the revisions stream discards %s when full, want %s: a full stream would drop a stored revision", config.Discard, natsgo.DiscardNew)
	}
	if config.Retention != natsgo.InterestPolicy {
		t.Errorf("the revisions stream's retention is %s, want %s: a revision would go before its consumer acknowledged it", config.Retention, natsgo.InterestPolicy)
	}

	head := ciTestHead(10)
	seq := rig.publish(t, ciTestRevision(head, 1, []cievidence.CheckRun{ciTestRun(101, cievidence.RunQueued, "", 1)}))
	if state := rig.stream(t).State; state.Msgs != 1 || state.LastSeq != seq {
		t.Fatalf("with no reader running the stream holds %d messages, the last at %d, want the revision at %d", state.Msgs, state.LastSeq, seq)
	}
	if info := rig.durable(t, cievidence.DispatchDurable); info.NumPending != 1 {
		t.Fatalf("with no reader running the durable holds %d messages pending, want the revision", info.NumPending)
	}

	reader := rig.startCIReader(t, rig.pool, nil)
	reader.next(t, ciRevisionApplied, "the revision, once a reader runs")
	rig.awaitDurableSettled(t, cievidence.DispatchDurable)
	testwait.Until(t, "the stream to hold no message once the reader acknowledged the revision", func() (uint64, bool) {
		msgs := rig.stream(t).State.Msgs
		return msgs, msgs == 0
	})
}

// TestAMessageThatIsNotARevisionIsAcknowledgedAndSkipped: Between revisions 1 and 2 of one
// head, the durable takes a message that is no revision: in each row one of the server's own
// answer to a JetStream API request ($JS.API.INFO) whose reply subject was a subject of the stream,
// the JSON object {} on the head's subject, and bytes that are not JSON there. The reader writes
// nothing of it: both revisions are in the copy in their order, and the copy holds no other head.
// It acknowledges it, counts it (envoy_dispatch_ci_not_a_revision_total, and the hour's line), and
// logs it at ERROR with its subject and stream sequence; within 5 seconds of revision 2's commit
// the durable holds nothing pending and nothing unacknowledged. The acknowledgement wait is 2
// minutes, so a message left unacknowledged stays so through those 5 seconds.
func TestAMessageThatIsNotARevisionIsAcknowledgedAndSkipped(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// publish puts the message on the stream at stream sequence 2, and answers its subject.
		publish func(t *testing.T, rig *ciRevisionsRig, head cievidence.Head) string
	}{
		{"the server's answer to $JS.API.INFO", func(t *testing.T, rig *ciRevisionsRig, _ cievidence.Head) string {
			const forged = cievidence.RevisionsSubjectPrefix + "forged"
			if err := rig.conn.PublishRequest("$JS.API.INFO", forged, nil); err != nil {
				t.Fatalf("ask the JetStream API for its info, answered on %s: %v", forged, err)
			}
			testwait.Until(t, "the server's answer to be stored on the stream", func() (uint64, bool) {
				last := rig.stream(t).State.LastSeq
				return last, last == 2
			})
			return forged
		}},
		{"the JSON object {}", func(t *testing.T, rig *ciRevisionsRig, head cievidence.Head) string {
			rig.publishOn(t, cievidence.HeadSubject(head), []byte(`{}`))
			return cievidence.HeadSubject(head)
		}},
		{"bytes that are not JSON", func(t *testing.T, rig *ciRevisionsRig, head cievidence.Head) string {
			rig.publishOn(t, cievidence.HeadSubject(head), []byte("\x00not JSON at all"))
			return cievidence.HeadSubject(head)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIRevisionsRig(t)
			head := ciTestHead(11)
			first := ciTestRevision(head, 1, []cievidence.CheckRun{ciTestRun(111, cievidence.RunInProgress, "", 1)})
			second := ciTestRevision(head, 2, []cievidence.CheckRun{ciTestRun(111, cievidence.RunCompleted, cievidence.ConclusionFailure, 2)})
			rig.publish(t, first)
			subject := row.publish(t, rig, head)
			rig.publish(t, second)

			reader := rig.startCIReader(t, rig.pool, nil)
			counted := reader.notRevisions(t)
			reader.next(t, ciRevisionApplied, "revision 1")
			skipped := reader.took(t, "the message that is no revision")
			reader.next(t, ciRevisionApplied, "revision 2")
			committed := time.Now()
			settled := false
			for !settled {
				info := rig.durable(t, cievidence.DispatchDurable)
				if settled = info.NumAckPending == 0 && info.NumPending == 0; !settled && time.Since(committed) > 5*time.Second {
					t.Fatalf("5 seconds after revision 2's rows committed the durable holds %d messages awaiting acknowledgement and %d pending, want none: the message that is no revision was not acknowledged",
						info.NumAckPending, info.NumPending)
				}
				if !settled {
					testwait.Pause(20 * time.Millisecond)
				}
			}

			if skipped.subject != subject || skipped.streamSeq != 2 {
				t.Errorf("the reader skipped the message on %s at %d, want the one on %s at 2", skipped.subject, skipped.streamSeq, subject)
			}
			wantHeadAt(t, rig.copied(t, head), 2, true, true)
			wantCopiedRun(t, rig.copiedRun(t, head), second.Record.CheckRuns[0], false, 2)
			if heads := rig.headRows(t); heads != 1 {
				t.Errorf("the copy holds %d heads, want only the revisions' one: the message that is no revision wrote a head", heads)
			}
			if grew := reader.notRevisions(t) - counted; grew != 1 {
				t.Errorf("%s grew by %d, want 1", ciNotARevisionMetric, grew)
			}
			logged := false
			for _, line := range reader.lines(t, ciNotARevisionLine) {
				if line["level"] == "ERROR" && line["subject"] == subject && line["stream_seq"] == float64(2) {
					logged = true
				}
			}
			if !logged {
				t.Errorf("the reader logged no ERROR line %q naming the subject %s and the stream sequence 2: %s", ciNotARevisionLine, subject, reader.logs.Lines(ciNotARevisionLine))
			}
			wantHourCounts(t, reader.hour(t), [ciRevisionOutcomes]int{ciRevisionApplied: 2, ciNotARevision: 1})
		})
	}
}

// TestTheFirstRevisionOfAnAskedHeadIsLogged: A results read enrolled a head, and the
// backfill asked intake for it ten minutes ago. The reader's first revision of that head logs one
// line ci_head_backfilled with the repository, the head, the revision number, its complete flag
// and the time since the ask. Its next revision logs none, and neither does the first revision of
// a head the backfill never asked for.
func TestTheFirstRevisionOfAnAskedHeadIsLogged(t *testing.T) {
	t.Parallel()
	rig := newCIRevisionsRig(t)
	asked, unasked := ciTestHead(121), ciTestHead(122)
	askedAt := time.Now().Add(-10 * time.Minute)
	enrollCIHeads(t, rig.ctx, rig.pool, askedAt.Add(-time.Hour), ciKeyOf(asked), ciKeyOf(unasked))
	if _, err := markCIHeadAsked(rig.ctx, rig.pool, ciKeyOf(asked), askedAt); err != nil {
		t.Fatalf("record the ask of %s: %v", asked, err)
	}
	reader := rig.startCIReader(t, rig.pool, nil)
	first := ciTestRevision(asked, 4, nil)
	first.Complete = false
	rig.publish(t, first)
	reader.next(t, ciRevisionApplied, "the asked head's first revision")

	line := reader.line(t, ciHeadBackfilledLine)
	key := ciKeyOf(asked)
	if line["repo"] != key.Repo || line["head"] != key.HeadSHA || line["revision"] != float64(4) || line["complete"] != false {
		t.Errorf("the line %s names %v@%v at revision %v, complete %v; want %s@%s at revision 4, not complete",
			ciHeadBackfilledLine, line["repo"], line["head"], line["revision"], line["complete"], key.Repo, key.HeadSHA)
	}
	if since, _ := line["since_ask"].(float64); time.Duration(since) < 10*time.Minute {
		t.Errorf("the line %s gives %v since the ask, want at least the 10 minutes since it: %v", ciHeadBackfilledLine, time.Duration(since), line)
	}

	rig.publish(t, ciTestRevision(asked, 5, nil))
	reader.next(t, ciRevisionApplied, "the asked head's next revision")
	rig.publish(t, ciTestRevision(unasked, 1, nil))
	reader.next(t, ciRevisionApplied, "the first revision of a head never asked for")
	if lines := reader.lines(t, ciHeadBackfilledLine); len(lines) != 1 {
		t.Errorf("the reader logged %d lines %s, want the one of the asked head's first revision: %v", len(lines), ciHeadBackfilledLine, lines)
	}
}

// TestAnAbsentDurableIsBoundAMinuteLaterAndNoneIsMade: The stream holds no durable of
// Dispatch's. The reader logs the durable's name at ERROR, makes no consumer, and binds again a
// minute later; once provisioning has made the durable, that bind takes the revision waiting on it.
func TestAnAbsentDurableIsBoundAMinuteLaterAndNoneIsMade(t *testing.T) {
	t.Parallel()
	rig := newCIRevisionsStream(t)
	reader := rig.startCIReader(t, rig.pool, nil)
	line := reader.line(t, ciRevisionsUnboundLine)
	if line["level"] != "ERROR" || line["durable"] != cievidence.DispatchDurable {
		t.Errorf("the reader's line of its absent durable is %v, want it at ERROR naming %s", line, cievidence.DispatchDurable)
	}
	reader.clock.AwaitArmed(t, "the end of the reader's hour and its next bind", 2)
	if consumers := rig.stream(t).State.Consumers; consumers != 0 {
		t.Fatalf("the stream holds %d consumers after the reader found its durable absent, want none: the reader makes no consumer", consumers)
	}

	rig.addDurable(t, cievidence.DispatchDurable)
	head := ciTestHead(13)
	rig.publish(t, ciTestRevision(head, 1, nil))
	reader.clock.Advance(time.Minute)
	reader.next(t, ciRevisionApplied, "the revision, once the reader binds the durable a minute later")
	if consumers := rig.stream(t).State.Consumers; consumers != 1 {
		t.Errorf("the stream holds %d consumers, want the durable provisioning made alone", consumers)
	}
}

// TestALostDurableIsBoundAgainUnderTheNameItsFunctionThenGives: The reader takes a revision
// from the durable its name function gives. Provisioning then makes a replacement in the declared
// shape, the function's selection moves to it, and the first durable is deleted. With no restart,
// the reader binds the replacement and takes the next revision from it.
func TestALostDurableIsBoundAgainUnderTheNameItsFunctionThenGives(t *testing.T) {
	t.Parallel()
	rig := newCIRevisionsRig(t)
	var selected atomic.Value
	selected.Store(cievidence.DispatchDurable)
	reader := rig.startCIReader(t, rig.pool, func() string { return selected.Load().(string) })
	head := ciTestHead(14)
	rig.publish(t, ciTestRevision(head, 1, nil))
	reader.next(t, ciRevisionApplied, "revision 1, from the first durable")
	rig.awaitDurableSettled(t, cievidence.DispatchDurable)

	const replacement = cievidence.DispatchDurable + "~next"
	rig.addDurable(t, replacement)
	selected.Store(replacement)
	if err := rig.js.DeleteConsumer(cievidence.RevisionsStream, cievidence.DispatchDurable); err != nil {
		t.Fatalf("delete the first durable: %v", err)
	}
	rig.publish(t, ciTestRevision(head, 2, nil))
	reader.next(t, ciRevisionApplied, "revision 2, from the replacement")
	rig.awaitDurableSettled(t, replacement)
	wantHeadAt(t, rig.copied(t, head), 2, true, true)
}
