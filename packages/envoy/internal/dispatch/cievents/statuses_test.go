package cievents

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type snapshotProbe struct {
	*store.Pool
	between func()
	fired   bool
}

func (p *snapshotProbe) fire(sql string) {
	if !p.fired && strings.Contains(sql, "ci_receipt_uncovered") {
		p.fired = true
		p.between()
	}
}

func (p *snapshotProbe) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	p.fire(sql)
	return p.Pool.Query(ctx, sql, args...)
}

func (p *snapshotProbe) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := p.Pool.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return probedTx{Tx: tx, probe: p}, nil
}

type probedTx struct {
	pgx.Tx
	probe *snapshotProbe
}

func (t probedTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	t.probe.fire(sql)
	return t.Tx.Query(ctx, sql, args...)
}

// A read of a head's record takes its facts and its receipt debts from one snapshot: a repair that
// commits a newer status and settles its receipt between the read's status query and its receipt
// query leaves the read either the old status behind the unanswered receipt or the new status, never
// the old status with no receipt left to hold it.
// Mutant: each query of the read on its own snapshot (the old success reads whole; fails).
func TestAReadTakesFactsAndReceiptDebtsFromOneSnapshot(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	var seq sequence
	sha := strings.Repeat("b", 40)
	insertPullRequest(t, pool, 1, sha, "open")
	old := testStatus{sha, "ci/x", "success", 101, stamp(10), botA}
	newer := testStatus{sha, "ci/x", "failure", 102, stamp(20), botA}
	applyEach(t, pool, old.delivery(t, seq.take()))
	if _, err := pool.Exec(ctx, `insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid,
		stream_epoch, raw_seq, received_at, raw_stream) values (lower($1), 1, $2, 'status', 0, 'ci/x', 0, 'newer-status', $3, 6, $4, $5)`,
		testRepo, sha, testEpoch, at(150), cievidence.CopiesStream); err != nil {
		t.Fatal(err)
	}
	probe := &snapshotProbe{Pool: pool, between: func() {
		applyEach(t, pool, newer.delivery(t, seq.take()))
		if _, err := pool.Exec(ctx, `update ci_receipt_debts set answered_through = raw_seq where delivery_guid = 'newer-status'`); err != nil {
			t.Fatal(err)
		}
	}}
	head, err := Read(ctx, probe, testRepo, sha)
	if err != nil {
		t.Fatal(err)
	}
	if !probe.fired {
		t.Fatalf("control: the repair never committed between the read's queries")
	}
	gap, held := head.Touched("ci/x")
	statuses := statusesOf(head, "ci/x")
	before := held && gap.Reason == GapCICopyNotApplied
	after := !held && reflect.DeepEqual(statuses, []cievidence.Status{newer.served()})
	if !before && !after {
		t.Errorf("a read across the repair's commit gives gap %+v (%t) and statuses %+v; want the receipt's gap, or the newer status whole", gap, held, statuses)
	}
}

// Only evidence of the context's state after a lane gap clears status_before_lane_gap: a status
// GitHub created after the gap's end, or a successful read begun after it that holds the context at
// the held status or a newer one. A delivery that arrives after the gap carries GitHub's state when
// it created that status, so an older status, the held one again, or a newer one GitHub created
// before the gap's end leaves the mark, as does a failed read and a read that answers an older status
// than the held one; a newer status created after the gap's end, or a successful read of the context
// begun after it that answers the held status, clears the mark.
// Mutants: every delivery of the context advancing its freshness (the older status clears the mark;
// fails); a newer status taken as fresh by its delivery time (the one created before the gap's end
// clears it; fails); a failed read taken as fresh (fails); a read of an older status taken as fresh
// (fails); a successful read not taken as fresh (the second head stays marked; fails); a freshness
// change reported as no change, which owes no check states (fails).
func TestOnlyAStatusCreatedOrReadAfterAGapClearsIt(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	sha, read := strings.Repeat("c", 40), strings.Repeat("e", 40)
	insertPullRequest(t, pool, 1, sha, "open")
	insertPullRequest(t, pool, 2, read, "open")
	held := testStatus{sha, "ci/x", "success", 102, stamp(20), botA}
	readHeld := testStatus{read, "ci/x", "success", 202, stamp(20), botA}
	applyEach(t, pool, held.delivery(t, seq.take()), readHeld.delivery(t, seq.take()))
	insertLaneGap(t, pool, at(200))
	marked := func(sha string) bool {
		t.Helper()
		gap, ok := readHead(t, pool, testRepo, sha).Touched("ci/x")
		return ok && gap.Reason == GapStatusBeforeLaneGap
	}
	if !marked(sha) || !marked(read) {
		t.Fatalf("control: a status stored before the gap is not marked")
	}
	seq.next = 300
	applyEach(t, pool, testStatus{sha, "ci/x", "pending", 101, stamp(10), botA}.delivery(t, seq.take()))
	if !marked(sha) {
		t.Errorf("an older status delivered after the gap cleared the mark")
	}
	applyEach(t, pool, held.delivery(t, seq.take()))
	if !marked(sha) {
		t.Errorf("the held status delivered again after the gap cleared the mark")
	}
	applyEach(t, pool, testStatus{sha, "ci/x", "failure", 103, stamp(30), botA}.delivery(t, seq.take()))
	if !marked(sha) {
		t.Errorf("a newer status GitHub created before the gap's end, delivered after it, cleared the mark")
	}
	applyEach(t, pool, repairOf(t, contracts.RepairInput{
		Kind: contracts.GithubStatusKind, Repo: testRepo, ObjectName: "ci/x", Need: "5", HeadSHA: sha,
		Reason: contracts.RepairOverdue, Boundary: 300, BoundaryEpoch: testEpoch, ReadAt: at(310), Status: http.StatusBadGateway,
		Phase: contracts.RepairPhaseObject,
	}, seq.take()))
	if !marked(sha) {
		t.Errorf("a failed read begun after the gap cleared the mark")
	}
	applyEach(t, pool, testStatus{sha, "ci/x", "success", 104, stamp(250), botA}.delivery(t, seq.take()))
	if marked(sha) {
		t.Errorf("a newer status GitHub created after the gap's end left the mark")
	}
	applyEach(t, pool, statusAnswer(t, read, "ci/x", []testStatus{{read, "ci/x", "pending", 201, stamp(10), botA}}, 300, at(303), seq.take()))
	if !marked(read) {
		t.Errorf("a read begun after the gap that answers an older status than the held one cleared the mark")
	}
	if applied := applyEach(t, pool, statusAnswer(t, read, "ci/x", []testStatus{readHeld}, 300, at(305), seq.take())); !applied.Changed {
		t.Errorf("a read that clears the mark reports no change, so the issue's check states are not owed")
	}
	if marked(read) {
		t.Errorf("a successful read of the context begun after the gap left the mark")
	}
}

type sender struct {
	login string
	id    int64
}

var (
	botA     = &sender{"bot-a[bot]", 5}
	accountB = &sender{"account-b", 7}
	ghost    = &sender{"ghost", 10137}
)

type testStatus struct {
	sha, context, state string
	id                  int64
	created             time.Time
	by                  *sender
}

func (s testStatus) rest() contracts.StatusListEntry {
	createdAt, _ := githubTime(s.created).(string)
	return contracts.StatusListEntry{
		ID: &s.id, State: &s.state, Context: &s.context, CreatedAt: &createdAt,
		TargetURL: new(new("https://example.invalid/" + s.context)), Description: new(new(s.state + " " + s.context)),
	}
}

func (s testStatus) delivery(t *testing.T, seq uint64) Message {
	t.Helper()
	body := map[string]any{"id": s.id, "sha": s.sha, "name": testRepo, "context": s.context, "state": s.state,
		"created_at": githubTime(s.created), "target_url": "https://example.invalid/" + s.context, "description": s.state + " " + s.context,
		"branches": []any{}, "repository": testRepository("main")}
	if s.by != nil {
		body["sender"] = map[string]any{"login": s.by.login, "id": s.by.id}
	}
	return deliveryOf(t, contracts.GithubStatusKind, mustJSON(t, body), seq)
}

func (s testStatus) served() cievidence.Status {
	return cievidence.Status{ID: s.id, Context: s.context, State: cievidence.StatusState(s.state), CreatedAt: s.created.UTC(),
		TargetURL: "https://example.invalid/" + s.context, Description: s.state + " " + s.context}
}

func statusAnswer(t *testing.T, sha, context string, statuses []testStatus, boundary uint64, readAt time.Time, seq uint64) Message {
	t.Helper()
	listed := make([]contracts.StatusListEntry, len(statuses))
	for i, s := range statuses {
		listed[i] = s.rest()
	}
	return repairOf(t, contracts.RepairInput{
		Kind: contracts.GithubStatusKind, Repo: testRepo, ObjectName: context, Need: "5", HeadSHA: sha,
		Reason: contracts.RepairOverdue, Boundary: boundary, BoundaryEpoch: testEpoch, ReadAt: readAt, Status: 200,
		Phase: contracts.RepairPhaseObject, Body: contracts.StatusListAnswerBody(listed),
	}, seq)
}

func statusMarker(t *testing.T, sha, context string, seq uint64) Message {
	t.Helper()
	owner, repo, _ := strings.Cut(testRepo, "/")
	payload := mustJSON(t, map[string]any{"body_omitted": "past the hub's max payload of 1048576 bytes", "body_bytes": 2_000_000,
		"event": "status", "action": "", "delivery": fmt.Sprintf("delivery-%d", seq), "repository": testRepo,
		"object_name": context, "head_sha": sha})
	subject := contracts.GithubCICopySubject(owner, repo, contracts.GithubStatusKind, "success")
	return Message{Subject: subject, Kind: contracts.GithubStatusKind, StreamEpoch: testEpoch, StreamSeq: seq, PublishedAt: at(seq),
		ID: fmt.Sprintf("delivery-%d", seq), Envelope: contracts.Envelope{Topic: subject, Payload: string(payload)}}
}

func byLaneGap(gap Gap) bool { return gap.Reason == GapStatusBeforeLaneGap }

func statusesOf(head Head, context string) []cievidence.Status {
	var statuses []cievidence.Status
	for _, status := range head.Statuses {
		if status.Context == context {
			statuses = append(statuses, status)
		}
	}
	return statuses
}

// The newest status of each context is kept in every state, pending included, and with no creator:
// success, then a newer pending; an older failure leaves pending; at an equal created_at the higher
// id wins; newer statuses whose sender is ghost or absent replace it the same way.
func TestTheNewestStatusOfEachContextIsKeptPendingIncludedWithNoCreator(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	sha := strings.Repeat("a", 40)
	steps := []struct {
		name string
		in   testStatus
		want testStatus
	}{
		{"success", testStatus{sha, "ci/x", "success", 10, stamp(100), botA}, testStatus{sha, "ci/x", "success", 10, stamp(100), botA}},
		{"a newer pending", testStatus{sha, "ci/x", "pending", 11, stamp(110), botA}, testStatus{sha, "ci/x", "pending", 11, stamp(110), botA}},
		{"an older failure", testStatus{sha, "ci/x", "failure", 9, stamp(90), accountB}, testStatus{sha, "ci/x", "pending", 11, stamp(110), botA}},
		{"an equal time and a higher id", testStatus{sha, "ci/x", "success", 12, stamp(110), accountB}, testStatus{sha, "ci/x", "success", 12, stamp(110), accountB}},
		{"a newer one from ghost", testStatus{sha, "ci/x", "failure", 13, stamp(120), ghost}, testStatus{sha, "ci/x", "failure", 13, stamp(120), nil}},
		{"a newer one with no sender", testStatus{sha, "ci/x", "error", 14, stamp(130), nil}, testStatus{sha, "ci/x", "error", 14, stamp(130), nil}},
	}
	for _, step := range steps {
		applyEach(t, pool, step.in.delivery(t, seq.take()))
		head := readHead(t, pool, testRepo, sha)
		if got, want := statusesOf(head, "ci/x"), []cievidence.Status{step.want.served()}; !reflect.DeepEqual(got, want) {
			t.Errorf("after %s the context holds %+v, want %+v", step.name, got, want)
		}
	}
	if head := readHead(t, pool, testRepo, sha); !head.Whole() || !head.Known {
		t.Errorf("the head = known %t, gaps %s; want known and whole", head.Known, gapText(head))
	}
	var columns []string
	rows, err := pool.Query(t.Context(), `select column_name from information_schema.columns
		where table_name = 'ci_commit_statuses' and column_name like '%creator%' order by column_name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		columns = append(columns, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(columns) != 0 {
		t.Errorf("ci_commit_statuses has the creator columns %v, want none", columns)
	}
}

func insertPullRequest(t *testing.T, pool *store.Pool, number int, sha, state string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into pull_request_heads (repo, number, head_sha, state) values ($1, $2, $3, $4)`,
		testRepo, number, sha, state); err != nil {
		t.Fatal(err)
	}
}

func insertLaneGap(t *testing.T, pool *store.Pool, gapTo time.Time) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at)
		values ($1, 1, 1, $2, $3, $3)`, testEpoch, gapTo.Add(-time.Hour), gapTo); err != nil {
		t.Fatal(err)
	}
}

func mergeGroupRun(t *testing.T, pool *store.Pool, run, suite int64, sha string, storedAt time.Time, seq uint64) {
	t.Helper()
	attempt := newTestAttempt(run, 1, suite, sha, stamp(5))
	attempt.event, attempt.branch = "merge_group", "gh-readonly-queue/main/pr-1-"+sha[:8]
	msg := attempt.delivery(t, seq)
	msg.PublishedAt = storedAt
	applyEach(t, pool, msg)
}

// A status context that nothing proves since the greatest gap_to of the recorded lane gaps reads as an
// incomplete read at an open pull request's current head and at a merge-group head (a merge_group
// workflow run stored in the last 30 days), and not at a former head, a merged head, or a head whose
// merge-group run is older than 30 days. A newer status that GitHub created after the gap ends it at
// both, and an answer that holds a status of the context, from a read begun after the gap, at the
// open head alone; no message of another context does. No other message ends it: each subtest names
// one, sees the context stay held, then ends the hold, which a read begun before the gap that
// arrives last does not bring back. Mutants: the gap rule removed; the rule kept to open pull
// requests' current heads (the merge-group head's context is not touched); the greatest gap_to read
// as the last row's (fails at the second gap row); any message of the context ends the hold.
func TestAStatusOlderThanARecordedGapIsAnIncompleteRead(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	heads := map[string]string{
		"open current": strings.Repeat("1", 40), "merge group": strings.Repeat("2", 40), "former": strings.Repeat("3", 40),
		"merged": strings.Repeat("4", 40), "old merge group": strings.Repeat("5", 40),
	}
	insertPullRequest(t, pool, 1, heads["open current"], "open")
	insertPullRequest(t, pool, 2, strings.Repeat("6", 40), "open")
	insertPullRequest(t, pool, 3, heads["merged"], "merged")
	now := time.Now().UTC()
	mergeGroupRun(t, pool, 9101, 8101, heads["merge group"], now.Add(-48*time.Hour), seq.take())
	mergeGroupRun(t, pool, 9102, 8102, heads["old merge group"], now.Add(-31*24*time.Hour), seq.take())
	for _, sha := range heads {
		applyEach(t, pool, testStatus{sha, "ci/x", "success", int64(seq.next) + 100, stamp(10), botA}.delivery(t, seq.take()),
			testStatus{sha, "ci/z", "success", int64(seq.next) + 100, stamp(10), botA}.delivery(t, seq.take()))
	}
	insertLaneGap(t, pool, at(200))
	insertLaneGap(t, pool, at(150))
	seq.next = 170
	applyEach(t, pool, testStatus{heads["open current"], "ci/z", "success", 400, stamp(15), botA}.delivery(t, seq.take()))
	touched := map[string]bool{"open current": true, "merge group": true, "former": false, "merged": false, "old merge group": false}
	for name, sha := range heads {
		head := readHead(t, pool, testRepo, sha)
		for _, context := range []string{"ci/x", "ci/z"} {
			gap, ok := head.Touched(context)
			if ok != touched[name] || ok && gap.Reason != GapStatusBeforeLaneGap {
				t.Errorf("%s head: Touched(%q) = %+v, %t; want touched %t by %s", name, context, gap, ok, touched[name], GapStatusBeforeLaneGap)
			}
		}
	}

	seq.next = 300
	for i, name := range []string{"open current", "merge group"} {
		applyEach(t, pool, testStatus{heads[name], "ci/x", "success", int64(500 + i), stamp(250), botA}.delivery(t, seq.take()))
		if gap, ok := readHead(t, pool, testRepo, heads[name]).Touched("ci/x"); ok {
			t.Errorf("%s head: ci/x after a newer status is still touched by %+v", name, gap)
		}
	}

	deliver := func(t *testing.T, s testStatus, seq uint64) Message { return s.delivery(t, seq) }
	answer := func(readAt uint64) func(*testing.T, testStatus, uint64) Message {
		return func(t *testing.T, s testStatus, seq uint64) Message {
			return statusAnswer(t, s.sha, s.context, []testStatus{s}, seq-1, at(readAt), seq)
		}
	}
	answerWithNoID := func(t *testing.T, s testStatus, seq uint64) Message {
		status := s.rest()
		status.ID = nil
		return repairOf(t, contracts.RepairInput{
			Kind: contracts.GithubStatusKind, Repo: testRepo, ObjectName: s.context, Need: "5", HeadSHA: s.sha,
			Reason: contracts.RepairBodyOmitted, Boundary: seq - 1, BoundaryEpoch: testEpoch, ReadAt: at(seq - 1), Status: 200,
			Phase: contracts.RepairPhaseObject, Body: contracts.StatusListAnswerBody([]contracts.StatusListEntry{status}),
		}, seq)
	}
	newer := func(s testStatus) testStatus {
		s.id, s.created = s.id+1, s.created.Add(time.Second)
		return s
	}
	for i, c := range []struct {
		name, head           string
		before, after, proof func(*testing.T, testStatus, uint64) Message
		afterSeq, proofSeq   uint64
	}{
		{
			name: "a failed answer", head: "open current", before: deliver, afterSeq: 320, proof: answer(310), proofSeq: 311,
			after: func(t *testing.T, s testStatus, seq uint64) Message {
				return repairOf(t, contracts.RepairInput{
					Kind: contracts.GithubStatusKind, Repo: testRepo, ObjectName: s.context, Need: "5", HeadSHA: s.sha,
					Reason: contracts.RepairOverdue, Boundary: seq - 1, BoundaryEpoch: testEpoch, ReadAt: at(seq - 1), Status: 502,
					Phase: contracts.RepairPhaseObject,
				}, seq)
			},
		},
		{
			name: "an answer with no status of the context", head: "open current", before: deliver, afterSeq: 320, proof: answer(330), proofSeq: 331,
			after: func(t *testing.T, s testStatus, seq uint64) Message {
				return statusAnswer(t, s.sha, s.context, nil, seq-1, at(seq-1), seq)
			},
		},
		{
			name: "an older status that arrives late", head: "open current", before: deliver, afterSeq: 320, proof: answer(330), proofSeq: 331,
			after: func(t *testing.T, s testStatus, seq uint64) Message {
				s.id, s.state, s.created = s.id-1, "pending", s.created.Add(-time.Second)
				return s.delivery(t, seq)
			},
		},
		{
			name: "an answer whose read began before the gap", head: "open current", before: deliver, afterSeq: 320, proof: answer(330), proofSeq: 331,
			after: answer(199),
		},
		{
			name: "the same status delivered again", head: "open current", before: deliver, afterSeq: 320, proof: answer(330), proofSeq: 331,
			after: deliver,
		},
		{
			name: "the delivery of a status that a read stored with no id", head: "open current", afterSeq: 320, proof: answer(330), proofSeq: 331,
			before: answerWithNoID, after: deliver,
		},
		{
			name: "a marker", head: "open current", before: deliver, afterSeq: 320, proof: answer(330), proofSeq: 331,
			after: func(t *testing.T, s testStatus, seq uint64) Message { return statusMarker(t, s.sha, s.context, seq) },
		},
		{
			name: "an answer with the same status and no id at a merge-group head", head: "merge group", before: deliver, afterSeq: 320, proofSeq: 331,
			after: answerWithNoID,
			proof: func(t *testing.T, s testStatus, seq uint64) Message {
				s.id, s.created = s.id+1, stamp(250)
				return s.delivery(t, seq)
			},
		},
		{
			name: "an answer with a newer status, whose read began before the gap, at a merge-group head", head: "merge group", before: deliver,
			afterSeq: 320, proofSeq: 331,
			after: func(t *testing.T, s testStatus, seq uint64) Message { return answer(199)(t, newer(s), seq) },
			proof: func(t *testing.T, s testStatus, seq uint64) Message {
				higher := newer(s)
				higher.id++
				return answer(330)(t, higher, seq)
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			old := testStatus{heads[c.head], fmt.Sprintf("ci/%d", i), "success", int64(600 + 10*i), stamp(50), botA}
			held := func() bool {
				return slices.ContainsFunc(readHead(t, pool, testRepo, old.sha).Touching(old.context), byLaneGap)
			}
			applyEach(t, pool, c.before(t, old, uint64(100+i)))
			if !held() {
				t.Fatalf("%s head: a status stored before the gap is not held", c.head)
			}
			applyEach(t, pool, c.after(t, old, c.afterSeq))
			if !held() {
				t.Errorf("%s head: %s ended the hold of a status older than the gap: the record serves %+v", c.head, c.name,
					statusesOf(readHead(t, pool, testRepo, old.sha), old.context))
			}
			if applied := applyEach(t, pool, c.proof(t, old, c.proofSeq)); held() || !applied.EvidenceChanged() {
				t.Errorf("%s head: after the read or the status that proves it the context is held %t and its evidence changed %t, want false and true",
					c.head, held(), applied.EvidenceChanged())
			}
			applyEach(t, pool, answer(199)(t, old, 340))
			if held() {
				t.Errorf("%s head: an answer of a read begun before the gap brought the hold back", c.head)
			}
		})
	}
	for _, name := range []string{"open current", "merge group"} {
		if _, ok := readHead(t, pool, testRepo, heads[name]).Touched("ci/z"); !ok {
			t.Errorf("%s head: ci/z, which nothing read again, is no longer touched", name)
		}
	}
}

// A row that the release before the two times wrote holds neither, also for a status that came after
// the gap. It holds nothing while no gap is recorded, reads as held once one is, and a read begun
// after the gap ends that.
func TestAStatusWithNoProvedTimeIsHeldOnceAGapIsRecorded(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	status := testStatus{strings.Repeat("7", 40), "ci/x", "success", 700, stamp(10), botA}
	insertPullRequest(t, pool, 7, status.sha, "open")
	applyEach(t, pool, status.delivery(t, 300))
	if _, err := pool.Exec(ctx, `update ci_commit_statuses set newer_at = null, status_read_at = null`); err != nil {
		t.Fatal(err)
	}
	if gap, ok := readHead(t, pool, testRepo, status.sha).Touched(status.context); ok {
		t.Fatalf("with no gap recorded the context is touched by %+v", gap)
	}
	insertLaneGap(t, pool, at(200))
	if gap, ok := readHead(t, pool, testRepo, status.sha).Touched(status.context); !ok || gap.Reason != GapStatusBeforeLaneGap {
		t.Errorf("once a gap is recorded Touched = %+v, %t; want %s", gap, ok, GapStatusBeforeLaneGap)
	}
	applyEach(t, pool, statusAnswer(t, status.sha, status.context, []testStatus{status}, 300, at(310), 311))
	if gap, ok := readHead(t, pool, testRepo, status.sha).Touched(status.context); ok {
		t.Errorf("after a read begun after the gap the context is touched by %+v", gap)
	}
}

// The first status that an answer brings to a context, with no row or with a marker alone, is not
// held by a gap that the read began after, at an open head and at a merge-group head. One whose
// read began before the gap is held at both. Until an answer comes, a marker alone is held by its
// marker and not by the gap. Mutants: newer_at moves only over a held status; the gap holds a
// context with no status.
func TestTheFirstStatusOfAnAnswerIsHeldOnlyByAGapAfterItsRead(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	heads := map[string]string{"open current": strings.Repeat("8", 40), "merge group": strings.Repeat("9", 40)}
	insertPullRequest(t, pool, 8, heads["open current"], "open")
	mergeGroupRun(t, pool, 9108, 8108, heads["merge group"], time.Now().UTC().Add(-48*time.Hour), 50)
	insertLaneGap(t, pool, at(200))
	for name, sha := range heads {
		for i, c := range []struct {
			context string
			marker  bool
			readAt  uint64
			held    bool
		}{
			{"ci/no-row", false, 310, false},
			{"ci/marker", true, 310, false},
			{"ci/no-row-read-before", false, 199, true},
			{"ci/marker-read-before", true, 199, true},
		} {
			if c.marker {
				applyEach(t, pool, statusMarker(t, sha, c.context, uint64(100+i)))
				gaps := readHead(t, pool, testRepo, sha).Touching(c.context)
				if len(gaps) == 0 || gaps[0].Reason != GapBodyOmitted || slices.ContainsFunc(gaps, byLaneGap) {
					t.Errorf("%s head: %s with a marker alone is touched by %+v, want %s and not %s", name, c.context, gaps,
						GapBodyOmitted, GapStatusBeforeLaneGap)
				}
			}
			first := testStatus{sha, c.context, "success", int64(800 + i), stamp(10), botA}
			applyEach(t, pool, statusAnswer(t, sha, c.context, []testStatus{first}, 310, at(c.readAt), 311))
			held := slices.ContainsFunc(readHead(t, pool, testRepo, sha).Touching(c.context), byLaneGap)
			if held != c.held {
				t.Errorf("%s head: %s, first answered by a read begun at %d, is held %t by a gap that ended at 200, want %t",
					name, c.context, c.readAt, held, c.held)
			}
		}
	}
}

// A lane gap that a covered loss range holds no longer marks the statuses stored before it. The
// listener stores a delivery's receipt before its copy, so a loss range of the copy stream whose
// receipt coverage was proved at or after the range was observed (ci_loss_recovery ready or
// finished, with a receipt stream epoch) holds a receipt for each copy the gap lost: a context with
// no receipt in it had no delivery and its stored status is current, and a context whose receipt is
// still unanswered reads ci_copy_not_applied instead, as does a stored context GitHub matches to
// the receipt's context without case. The window evidence stamp reads the same end.
// A listener of an earlier release could store a copy with no receipt, so a range covers only under
// the lane's latest activation, when that activation is above the generation this release migrated
// at (ci_lane_receipt_first), was published after that migration, and came more than 5 minutes
// before the range's earliest copy, the margin the lane holds facts after an activation to.
// A gap that no covered range holds whole keeps the mark: a waiting, unknown or legacy range,
// coverage proved before the range was observed or with no receipt stream epoch, a range of another
// stream epoch or that misses part of the gap, an older or a later gap with no range, a gap row that
// records no extent, a gap of unknown extent (a consumer or stream re-created under it), an
// activation no newer than the migration, published before it or with no publish time, after the
// range's earliest copy or within 5 minutes before it, and a suspended lane.
// Mutants: the covered range left out of the rule (ci/y stays marked; fails); the observed time not
// compared (the early coverage clears it; fails); the gap read as covered by a range that holds
// part of it (fails); the stamp left on every gap (its end stays; fails); the latest gap taken
// before the covered ones are left out (the older gap's end is lost; fails); the activation not
// compared with the migration's generation, the migration's time or the range's earliest copy
// (fails); no margin after the activation (the copy 4 minutes after it clears the gap; fails); a gap
// row with no recorded extent, or of unknown extent, read as covered (fails); a receipt's context
// matched with case (CI/Y's receipt leaves ci/y's success served; fails).
func TestALaneGapThatACoveredLossRangeHoldsLeavesItsStatusesWhole(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	var seq sequence
	sha := strings.Repeat("7", 40)
	insertPullRequest(t, pool, 1, sha, "open")
	applyEach(t, pool, testStatus{sha, "ci/x", "success", 101, stamp(10), botA}.delivery(t, seq.take()),
		testStatus{sha, "ci/y", "success", 102, stamp(10), botA}.delivery(t, seq.take()))
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	observed, receiptEpoch := at(200), testEpoch+1
	exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at) values ($1, 5, 7, $2, $3, $3)`,
		testEpoch, at(100), observed)
	marked := func(context string) bool {
		t.Helper()
		gap, ok := readHead(t, pool, testRepo, sha).Touched(context)
		return ok && gap.Reason == GapStatusBeforeLaneGap
	}
	stamped := func() *time.Time {
		t.Helper()
		var gapTo *time.Time
		if err := pool.QueryRow(ctx, `select gap_to from ci_window_evidence_stamp($1, $2)`, testRepo, sha).Scan(&gapTo); err != nil {
			t.Fatal(err)
		}
		return gapTo
	}
	type lossRange struct {
		epoch, first, last int64
		phase              string
		coveredAt          *time.Time
		coveredEpoch       int64
	}
	insertRange := func(r lossRange) {
		t.Helper()
		exec(`insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase,
			receipt_covered_at, receipt_covered_epoch) values ($1, $2, $3, $3, $4, $5, $6, $7, $8)`,
			r.epoch, r.first, r.last, at(100), observed, r.phase, r.coveredAt, r.coveredEpoch)
	}
	later, early := at(260), at(199)
	if !marked("ci/x") || !marked("ci/y") {
		t.Fatalf("control: the gap does not mark the statuses stored before it")
	}
	insertRange(lossRange{testEpoch, 5, 7, "ready", &later, receiptEpoch})
	if !marked("ci/y") || stamped() == nil {
		t.Errorf("a gap row that records no extent, as a build before this one writes it, no longer marks ci/y under a covered range")
	}
	exec(`delete from ci_loss_recovery`)
	exec(`update ci_event_gaps set unmeasured = false`)
	for _, row := range []struct {
		name string
		r    lossRange
	}{
		{"a waiting range", lossRange{testEpoch, 5, 7, "waiting", nil, 0}},
		{"an unknown range", lossRange{testEpoch, 5, 7, "unknown", &later, receiptEpoch}},
		{"a legacy ready range", lossRange{testEpoch, 5, 7, "ready", nil, 0}},
		{"coverage proved before the range was observed", lossRange{testEpoch, 5, 7, "ready", &early, receiptEpoch}},
		{"a range of another stream epoch", lossRange{testEpoch + 2, 5, 7, "ready", &later, receiptEpoch}},
		{"a range of part of the gap", lossRange{testEpoch, 5, 6, "ready", &later, receiptEpoch}},
		{"a range that misses the gap's start", lossRange{testEpoch, 6, 8, "ready", &later, receiptEpoch}},
		{"coverage with no receipt stream epoch", lossRange{testEpoch, 5, 7, "ready", &later, 0}},
	} {
		insertRange(row.r)
		if !marked("ci/x") || !marked("ci/y") {
			t.Errorf("with %s, the statuses stored before the gap are not marked %s", row.name, GapStatusBeforeLaneGap)
		}
		if got := stamped(); got == nil || !got.Equal(observed) {
			t.Errorf("with %s, the window evidence stamp's gap end is %v, want %v", row.name, got, observed)
		}
		exec(`delete from ci_loss_recovery`)
	}
	for _, phase := range []string{"ready", "finished"} {
		insertRange(lossRange{testEpoch, 4, 8, phase, &later, receiptEpoch})
		if marked("ci/x") || marked("ci/y") {
			t.Errorf("a %s range with receipt coverage holds the gap, but a status stored before it is still marked", phase)
		}
		if got := stamped(); got != nil {
			t.Errorf("a %s covered range holds the only gap, but the window evidence stamp's gap end is %v", phase, got)
		}
		exec(`delete from ci_loss_recovery`)
	}
	insertRange(lossRange{testEpoch, 5, 7, "ready", &later, receiptEpoch})
	exec(`update ci_event_gaps set unmeasured = true`)
	if !marked("ci/y") || stamped() == nil {
		t.Errorf("a gap of unknown extent that a covered range holds no longer marks ci/y")
	}
	exec(`update ci_event_gaps set unmeasured = false`)
	exec(`delete from ci_loss_recovery`)
	insertRange(lossRange{testEpoch, 5, 7, "ready", &later, receiptEpoch})
	exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid,
		stream_epoch, raw_seq, received_at, raw_stream) values (lower($1), 1, $2, 'status', 0, 'ci/x', 0, 'lost-status', $3, 6, $4, $5)`,
		testRepo, sha, testEpoch, at(150), cievidence.CopiesStream)
	head := readHead(t, pool, testRepo, sha)
	if gap, ok := head.Touched("ci/x"); !ok || gap.Reason != GapCICopyNotApplied {
		t.Errorf("ci/x, whose receipt in the covered gap is unanswered, reads %+v, %t; want %s", gap, ok, GapCICopyNotApplied)
	}
	if gap, ok := head.Touched("ci/y"); ok || len(statusesOf(head, "ci/y")) != 1 {
		t.Errorf("ci/y, with no receipt in the covered gap, reads %+v and statuses %+v; want its stored status whole", gap, statusesOf(head, "ci/y"))
	}
	exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid,
		stream_epoch, raw_seq, received_at, raw_stream) values (lower($1), 1, $2, 'status', 0, 'CI/Y', 0, 'lost-case-variant', $3, 6, $4, $5)`,
		testRepo, sha, testEpoch, at(150), cievidence.CopiesStream)
	if statuses := statusesOf(readHead(t, pool, testRepo, sha), "ci/y"); len(statuses) != 0 {
		t.Errorf("ci/y, whose context GitHub matches without case to CI/Y's unanswered receipt, still serves %+v", statuses)
	}
	exec(`delete from ci_receipt_debts where delivery_guid = 'lost-case-variant'`)
	exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, unmeasured) values ($1, 9, 9, $2, $3, $3, false)`,
		testEpoch, at(280), at(300))
	if !marked("ci/y") {
		t.Errorf("a later gap with no loss range does not mark ci/y")
	}
	if got := stamped(); got == nil || !got.Equal(at(300)) {
		t.Errorf("with a later uncovered gap, the window evidence stamp's gap end is %v, want %v", got, at(300))
	}
	exec(`delete from ci_event_gaps where first_seq = 9`)
	exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, unmeasured) values ($1, 2, 2, $2, $3, $3, false)`,
		testEpoch, at(20), at(150))
	if !marked("ci/y") {
		t.Errorf("an older gap with no loss range does not mark ci/y beside a newer covered gap")
	}
	if got := stamped(); got == nil || !got.Equal(at(150)) {
		t.Errorf("with an older uncovered gap and a newer covered one, the window evidence stamp's gap end is %v, want %v", got, at(150))
	}
	exec(`delete from ci_event_gaps where first_seq = 2`)
	exec(`delete from ci_receipt_debts`)
	if marked("ci/y") || stamped() != nil {
		t.Fatalf("control: ci/y is marked, or the stamp holds a gap end, under the covered gap and the activation after the migration")
	}
	exec(`update ci_lane_receipt_first set generation = 1`)
	if !marked("ci/y") || stamped() == nil {
		t.Errorf("a covered range under an activation no newer than this release's migration clears the gap")
	}
	laneControl := func(generation int64, op string, recordedAt time.Time) {
		t.Helper()
		exec(`insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, published_at)
			values ($1, $2, $3, 'test', $4, $5, $1, $6, '{}', (select migrated_at from ci_lane_receipt_first) + interval '1 hour')`,
			generation, op, fmt.Sprintf("covered-gap-%d", generation), recordedAt, testEpoch, fmt.Sprintf("lane-control:%d:covered-gap", generation))
	}
	laneControl(2, "activate", at(150))
	if !marked("ci/y") {
		t.Errorf("a covered range whose copies may predate the latest activation clears the gap")
	}
	exec(`update ci_lane_controls set recorded_at = $1 where generation = 2`, at(100).Add(-4*time.Minute))
	if !marked("ci/y") {
		t.Errorf("a covered range whose earliest copy is 4 minutes after the activation clears the gap, within the 5-minute margin")
	}
	exec(`update ci_lane_controls set recorded_at = $1 where generation = 2`, at(100).Add(-6*time.Minute))
	if marked("ci/y") || stamped() != nil {
		t.Errorf("a covered range whose earliest copy is 6 minutes after an activation newer than this release's migration keeps the gap")
	}
	exec(`update ci_lane_controls set published_at = (select migrated_at from ci_lane_receipt_first) - interval '1 second' where generation = 2`)
	if !marked("ci/y") {
		t.Errorf("a covered range under an activation published before this release's migration, and applied after it, clears the gap")
	}
	exec(`update ci_lane_controls set published_at = (select migrated_at from ci_lane_receipt_first) + interval '1 minute' where generation = 2`)
	if !marked("ci/y") {
		t.Errorf("a covered range under an activation published a minute after this release's migration, within the clocks' 5-minute margin, clears the gap")
	}
	exec(`update ci_lane_controls set published_at = null where generation = 2`)
	if !marked("ci/y") {
		t.Errorf("a covered range under an activation that records no publish time, as a build before this one writes it, clears the gap")
	}
	exec(`update ci_lane_controls set published_at = (select migrated_at from ci_lane_receipt_first) + interval '1 hour' where generation = 2`)
	laneControl(3, "suspend", at(300))
	if !marked("ci/y") {
		t.Errorf("a covered range while the lane is suspended clears the gap")
	}
}

// A loss range that starts at a copy stream's first sequence counts its copies from the stream's
// creation, not from the time Dispatch first observed the stream: a stream created within 5 minutes
// after the activation may hold copies a listener of an earlier release wrote, however late Dispatch
// saw it, so its gap keeps marking; one created more than 5 minutes after the activation clears.
// Mutant: the range's earliest time taken as recorded (the stream created 2 minutes after the
// activation clears its gap; fails).
func TestALossRangeFromAStreamsFirstCopyCountsFromTheStreamsCreation(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	var seq sequence
	sha := strings.Repeat("9", 40)
	insertPullRequest(t, pool, 1, sha, "open")
	applyEach(t, pool, testStatus{sha, "ci/z", "success", 101, stamp(10), botA}.delivery(t, seq.take()))
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	activated := at(100)
	exec(`insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, published_at)
		values (2, 'activate', 'first-copy', 'test', $1, $2, 2, 'lane-control:2:first-copy', '{}', (select migrated_at from ci_lane_receipt_first) + interval '1 hour')`, activated, testEpoch)
	observed := activated.Add(10 * time.Minute)
	for _, row := range []struct {
		name    string
		created time.Time
		marked  bool
	}{
		{"2 minutes after the activation", activated.Add(2 * time.Minute), true},
		{"6 minutes after the activation", activated.Add(6 * time.Minute), false},
	} {
		epoch := row.created.UnixMicro()
		exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, unmeasured) values ($1, 1, 3, $2, $3, $3, false)`,
			epoch, observed, observed.Add(time.Minute))
		exec(`insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase,
			receipt_covered_at, receipt_covered_epoch) values ($1, 1, 3, 3, $2, $3, 'ready', $4, $5)`,
			epoch, observed, observed.Add(time.Minute), observed.Add(2*time.Minute), testEpoch+1)
		gap, ok := readHead(t, pool, testRepo, sha).Touched("ci/z")
		if marked := ok && gap.Reason == GapStatusBeforeLaneGap; marked != row.marked {
			t.Errorf("with the copy stream created %s, ci/z marked %t, want %t", row.name, marked, row.marked)
		}
		exec(`delete from ci_loss_recovery`)
		exec(`delete from ci_event_gaps`)
	}
}

// A dedicated receipt with no receipt_first mark was stored by a listener of an earlier release,
// which stores a copy before its receipt and so can store a copy that no receipt names. Dispatch
// records the latest such receipt of any kind, a merge queue's pull request or merge group included,
// though the repair reads no object of those kinds, and one stored at or after five minutes before
// the lane's latest activation keeps every loss range under that activation from covering; one
// stored earlier, or a marked receipt, changes nothing.
// Mutants: the mark not read (fails); the mark read only for the kinds the repair reads (the late
// pull request receipt leaves the gap clear; fails); the activation time not compared (the receipt
// from before the activation marks the gap; fails).
func TestAReceiptOfACopyFirstListenerAfterTheActivationKeepsTheGap(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	var seq sequence
	sha := strings.Repeat("d", 40)
	insertPullRequest(t, pool, 1, sha, "open")
	applyEach(t, pool, testStatus{sha, "ci/y", "success", 101, stamp(10), botA}.delivery(t, seq.take()))
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, unmeasured) values ($1, 5, 7, $2, $3, $3, false)`,
		testEpoch, at(100), at(200))
	exec(`insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase,
		receipt_covered_at, receipt_covered_epoch) values ($1, 5, 7, 7, $2, $3, 'ready', $4, $5)`, testEpoch, at(100), at(200), at(260), testEpoch+1)
	marked := func() bool {
		t.Helper()
		gap, ok := readHead(t, pool, testRepo, sha).Touched("ci/y")
		return ok && gap.Reason == GapStatusBeforeLaneGap
	}
	if marked() {
		t.Fatalf("control: the covered gap marks ci/y")
	}
	var activated time.Time
	if err := pool.QueryRow(ctx, `select recorded_at from ci_lane_controls order by generation desc limit 1`).Scan(&activated); err != nil {
		t.Fatal(err)
	}
	apply := func(raw Raw) {
		t.Helper()
		if r := applyCommitted(t, pool, NewRegistry(), raw)[0]; r.Refused != "" || r.Parked != "" {
			t.Fatalf("apply the receipt at %d: %+v", raw.StreamSeq, r)
		}
	}
	early := splitReceipt(t, 91, "copy-first-before", 700, 5, 1, 900)
	early.PublishedAt = activated.Add(-10 * time.Minute)
	apply(early)
	if marked() {
		t.Errorf("a copy-first receipt stored before the activation marks the covered gap")
	}
	subject := cievidence.ReceiptsSubjectPrefix + "octo-org.octo-repo.check_run.completed"
	payload := fmt.Sprintf(`{"repository":{"full_name":"octo-org/octo-repo","id":1},"head_sha":%q,"kind":"check_run","object_id":93,"raw_stream":%q,"raw_epoch":700,"raw_sequence":7,"receipt_first":true}`,
		readerSHA, cievidence.CopiesStream)
	first := envelopeRaw(t, contracts.Envelope{Source: "envoy", SourceEventID: "receipt-first", Topic: subject, Payload: payload,
		DedupeKey: contracts.GitHubCIReceiptDedupeKey("receipt-first")}, 900, 2)
	first.Stream, first.PublishedAt = cievidence.ReceiptsStream, activated.Add(time.Hour)
	apply(first)
	if marked() {
		t.Errorf("a receipt-first receipt stored after the activation marks the covered gap")
	}
	pullRequest := cievidence.ReceiptsSubjectPrefix + "octo-org.octo-repo.pull_request.enqueued"
	late := envelopeRaw(t, contracts.Envelope{Source: "envoy", SourceEventID: "copy-first-after", Topic: pullRequest,
		Payload: fmt.Sprintf(`{"repository":{"full_name":"octo-org/octo-repo","id":1},"head_sha":%q,"kind":"pull_request","object_id":7,"raw_stream":%q,"raw_epoch":700,"raw_sequence":6}`,
			readerSHA, cievidence.CopiesStream),
		DedupeKey: contracts.GitHubCIReceiptDedupeKey("copy-first-after")}, 900, 3)
	late.Stream, late.PublishedAt = cievidence.ReceiptsStream, activated.Add(time.Hour)
	apply(late)
	if !marked() {
		t.Errorf("a copy-first pull request receipt stored after the activation leaves the covered gap clear")
	}
}

// A cold-start status read (`ci-backfill --statuses-only`) whose copy boundary, in the copy stream
// incarnation the receipt names, is at or past the receipt's sequence was made after that delivery
// reached the listener, so it settles the receipt like the repair's own read, and the context reads
// the status it read: a supported recovery for a receipt the repair cannot answer. A read whose
// boundary is before the receipt, or in another copy incarnation, settles nothing.
// Mutants: cold-start reads not settling dedicated receipts (ci/x stays ci_copy_not_applied; fails);
// the boundary not compared (the read before the receipt settles it; fails); the incarnation not
// compared (the read of another copy incarnation settles it; fails).
func TestAColdStartStatusReadPastAReceiptSettlesIt(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	var seq sequence
	sha := strings.Repeat("6", 40)
	insertPullRequest(t, pool, 1, sha, "open")
	applyEach(t, pool, testStatus{sha, "ci/x", "success", 101, stamp(10), botA}.delivery(t, seq.take()))
	copyEpoch := testEpoch + 5
	if _, err := pool.Exec(ctx, `insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid,
		stream_epoch, raw_seq, received_at, raw_stream) values (lower($1), 1, $2, 'status', 0, 'ci/x', 0, 'lost-status', $3, 6, $4, $5)`,
		testRepo, sha, copyEpoch, at(150), cievidence.CopiesStream); err != nil {
		t.Fatal(err)
	}
	newer := testStatus{sha, "ci/x", "failure", 102, stamp(50), botA}
	registry := NewRegistry(StatusHandler())
	read := func(boundary uint64, epoch int64, readAt time.Time) {
		t.Helper()
		raw := envelopeRaw(t, contracts.GithubCIRepairEnvelope(contracts.RepairInput{
			Kind: contracts.GithubStatusKind, Repo: testRepo, ObjectName: "ci/x", HeadSHA: sha,
			Reason: contracts.RepairColdStart, Boundary: boundary, BoundaryEpoch: epoch, ReadAt: readAt, BackfillStartedAt: readAt, Status: 200,
			Phase: contracts.RepairPhaseObject, Body: contracts.StatusListAnswerBody([]contracts.StatusListEntry{newer.rest()}),
		}), testEpoch+100, seq.take())
		raw.Stream = bus.Stream
		if r := applyCommitted(t, pool, registry, raw)[0]; r.Refused != "" || r.Parked != "" {
			t.Fatalf("apply the cold-start read with boundary %d: %+v", boundary, r)
		}
	}
	notApplied := func() bool {
		t.Helper()
		gap, ok := readHead(t, pool, testRepo, sha).Touched("ci/x")
		return ok && gap.Reason == GapCICopyNotApplied
	}
	if !notApplied() {
		t.Fatalf("control: ci/x with an unanswered receipt does not read %s", GapCICopyNotApplied)
	}
	read(5, copyEpoch, stamp(60))
	if !notApplied() {
		t.Errorf("a cold-start read whose copy boundary 5 is before the receipt's copy 6 settled the receipt")
	}
	read(9, copyEpoch+1, stamp(61))
	if !notApplied() {
		t.Errorf("a cold-start read of another copy incarnation settled the receipt")
	}
	read(6, copyEpoch, stamp(62))
	head := readHead(t, pool, testRepo, sha)
	if gap, ok := head.Touched("ci/x"); ok || !reflect.DeepEqual(statusesOf(head, "ci/x"), []cievidence.Status{newer.served()}) {
		t.Errorf("a cold-start read at the receipt's copy left gap %+v (%t) and statuses %+v; want the status it read", gap, ok, statusesOf(head, "ci/x"))
	}
}

// A status receipt names the status it was stored for by its creation time and its GitHub id
// (status_created_at, status_id), and the receipt row keeps both, so a read settles that receipt
// only when its answer holds a status of the same context, spelled as the receipt spells it, that
// is no older: a read whose boundary reaches the receipt began after the listener had the delivery,
// but its answer can still show the status held before it, one GitHub created in the same second,
// or one whose context differs in case, which the record does not take. A receipt of a newer status
// takes no coverage from the answer of an older one, and a receipt of an earlier listener names no
// status and settles as before.
// Mutants: the status not kept on the row (fails); an answer holding only the earlier status
// settles the receipt (ci/x reads the held success whole; fails); the id not compared (the status
// of the same second settles it; fails); the context matched without case (fails); a later receipt
// taking the earlier answer's coverage (fails).
func TestAStatusReceiptSettlesOnlyOnAnAnswerHoldingItsStatus(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	var seq sequence
	sha := strings.Repeat("5", 40)
	insertPullRequest(t, pool, 1, sha, "open")
	held := testStatus{sha, "ci/x", "success", 101, stamp(10), botA}
	lost := testStatus{sha, "ci/x", "failure", 102, stamp(50), botA}
	applyEach(t, pool, held.delivery(t, seq.take()))
	copyEpoch := testEpoch + 5
	subject := cievidence.ReceiptsSubjectPrefix + "octo-org.octo-repo.status.failure"
	receiptOf := func(delivery string, status testStatus, seq uint64) Raw {
		t.Helper()
		payload := fmt.Sprintf(`{"repository":{"full_name":%q,"id":1},"head_sha":%q,"kind":"status","context":"ci/x","raw_stream":%q,"raw_sequence":6,"raw_epoch":%d,"receipt_first":true,"status_created_at":%q,"status_id":%d}`,
			testRepo, sha, cievidence.CopiesStream, copyEpoch, status.created.UTC().Format(time.RFC3339), status.id)
		raw := envelopeRaw(t, contracts.Envelope{Source: "envoy", SourceEventID: delivery, Topic: subject, Payload: payload,
			DedupeKey: contracts.GitHubCIReceiptDedupeKey(delivery)}, testEpoch+1, seq)
		raw.Stream = cievidence.ReceiptsStream
		return raw
	}
	receipt := receiptOf("lost-status", lost, 1)
	if r := applyCommitted(t, pool, NewRegistry(), receipt)[0]; r.Refused != "" || r.Parked != "" {
		t.Fatalf("apply the status receipt: %+v", r)
	}
	var created *time.Time
	var id *int64
	if err := pool.QueryRow(ctx, `select status_created_at, status_id from ci_receipt_debts where delivery_guid = 'lost-status'`).Scan(&created, &id); err != nil ||
		created == nil || !created.Equal(lost.created) || id == nil || *id != lost.id {
		t.Fatalf("the receipt row keeps status_created_at %v and status_id %v, %v; want %v and %d", created, id, err, lost.created, lost.id)
	}
	registry := NewRegistry(StatusHandler())
	read := func(answer testStatus, context string, readAt time.Time) {
		t.Helper()
		observation := answer.rest()
		observation.Context = &context
		raw := envelopeRaw(t, contracts.GithubCIRepairEnvelope(contracts.RepairInput{
			Kind: contracts.GithubStatusKind, Repo: testRepo, ObjectName: "ci/x", HeadSHA: sha,
			Reason: contracts.RepairColdStart, Boundary: 6, BoundaryEpoch: copyEpoch, ReadAt: readAt, BackfillStartedAt: readAt, Status: 200,
			Phase: contracts.RepairPhaseObject, Body: contracts.StatusListAnswerBody([]contracts.StatusListEntry{observation}),
		}), testEpoch+100, seq.take())
		raw.Stream = bus.Stream
		if r := applyCommitted(t, pool, registry, raw)[0]; r.Refused != "" || r.Parked != "" {
			t.Fatalf("apply the read of %s: %+v", answer.state, r)
		}
	}
	notApplied := func() bool {
		t.Helper()
		gap, ok := readHead(t, pool, testRepo, sha).Touched("ci/x")
		return ok && gap.Reason == GapCICopyNotApplied
	}
	if !notApplied() {
		t.Fatalf("control: ci/x with an unanswered receipt does not read %s", GapCICopyNotApplied)
	}
	read(held, "ci/x", stamp(60))
	if !notApplied() {
		t.Errorf("a read whose answer holds only the status held before the receipt's settled the receipt")
	}
	read(testStatus{sha, "ci/x", "success", 103, lost.created, botA}, "CI/X", stamp(61))
	if !notApplied() {
		t.Errorf("a read whose answer spells the context in another case, which the record does not take, settled the receipt")
	}
	read(testStatus{sha, "ci/x", "success", 100, lost.created, botA}, "ci/x", stamp(62))
	if !notApplied() {
		t.Errorf("a read whose answer holds an older status GitHub created in the receipt's second settled the receipt")
	}
	read(lost, "ci/x", stamp(63))
	head := readHead(t, pool, testRepo, sha)
	if gap, ok := head.Touched("ci/x"); ok || !reflect.DeepEqual(statusesOf(head, "ci/x"), []cievidence.Status{lost.served()}) {
		t.Errorf("a read holding the receipt's status left gap %+v (%t) and statuses %+v; want that status", gap, ok, statusesOf(head, "ci/x"))
	}
	later := testStatus{sha, "ci/x", "failure", 104, stamp(80), botA}
	if r := applyCommitted(t, pool, NewRegistry(), receiptOf("later-status", later, 2))[0]; r.Refused != "" || r.Parked != "" {
		t.Fatalf("apply the later status receipt: %+v", r)
	}
	if !notApplied() {
		t.Errorf("a receipt of a status newer than the answered one took that answer's coverage")
	}
}

// The loss repair reads one commit status through GitHub's GraphQL, whose StatusContext names the
// context's current status and carries no numeric id (its only id is a node id), so the reader's
// answer holds none. Such an answer settles no receipt of its own second where its read began less
// than sameSecondWait after it. The receipt settles before that on an answer that names the receipt's
// status id as the newest of its second, which a statuses-only backfill can supply. An id-less
// read of that second with another state does not replace the held status under its id.
// Mutants: an id-less answer of the receipt's second settling it (fails); an answer with an id
// settling nothing (ci/x keeps reading ci_copy_not_applied; fails); an id-less read of the held
// status's second replacing it under the held id (ci/x reads success; fails); the reader's answer
// carrying an id again (the test's own check of the reader fails).
func TestAStatusReceiptSettlesOnTheContextsCurrentStatusOnlyWithItsID(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	sha := strings.Repeat("6", 40)
	insertPullRequest(t, pool, 1, sha, "open")
	lost := testStatus{sha, "ci/x", "failure", 102, stamp(50), botA}
	copyEpoch := testEpoch + 5
	payload := fmt.Sprintf(`{"repository":{"full_name":%q,"id":1},"head_sha":%q,"kind":"status","context":"ci/x","raw_stream":%q,"raw_sequence":6,"raw_epoch":%d,"receipt_first":true,"status_created_at":%q,"status_id":%d}`,
		testRepo, sha, cievidence.CopiesStream, copyEpoch, lost.created.UTC().Format(time.RFC3339), lost.id)
	receipt := envelopeRaw(t, contracts.Envelope{Source: "envoy", SourceEventID: "lost-status-no-id",
		Topic: cievidence.ReceiptsSubjectPrefix + "octo-org.octo-repo.status.failure", Payload: payload,
		DedupeKey: contracts.GitHubCIReceiptDedupeKey("lost-status-no-id")}, testEpoch+1, 1)
	receipt.Stream = cievidence.ReceiptsStream
	if r := applyCommitted(t, pool, NewRegistry(), receipt)[0]; r.Refused != "" || r.Parked != "" {
		t.Fatalf("apply the status receipt: %+v", r)
	}
	registry := NewRegistry(StatusHandler())
	read := func(s testStatus, readAt time.Time) {
		t.Helper()
		answer := fmt.Sprintf(`{"data":{"repository":{"object":{"status":{"context":{"context":%q,"state":%q,`+
			`"description":null,"targetUrl":null,"createdAt":%q}}}}}}`,
			s.context, strings.ToUpper(s.state), s.created.UTC().Format(time.RFC3339))
		statuses, err := statusContextAsList([]byte(answer))
		if err != nil || len(statuses) != 1 {
			t.Fatalf("the reader's answer holds %v, %v; want one status", statuses, err)
		}
		if id := statuses[0].ID; id != nil {
			t.Fatalf("the reader's answer names the id %d; GitHub's GraphQL status context carries none", *id)
		}
		raw := envelopeRaw(t, contracts.GithubCIRepairEnvelope(contracts.RepairInput{
			Kind: contracts.GithubStatusKind, Repo: testRepo, ObjectName: s.context, HeadSHA: sha,
			Reason: contracts.RepairColdStart, Boundary: 6, BoundaryEpoch: copyEpoch, ReadAt: readAt, BackfillStartedAt: readAt, Status: 200,
			Phase: contracts.RepairPhaseObject, Body: contracts.StatusListAnswerBody(statuses),
		}), testEpoch+100, seq.take())
		raw.Stream = bus.Stream
		if r := applyCommitted(t, pool, registry, raw)[0]; r.Refused != "" || r.Parked != "" {
			t.Fatalf("apply the read of the %s status: %+v", s.state, r)
		}
	}
	notApplied := func() bool {
		t.Helper()
		gap, ok := readHead(t, pool, testRepo, sha).Touched("ci/x")
		return ok && gap.Reason == GapCICopyNotApplied
	}
	if !notApplied() {
		t.Fatalf("control: ci/x with an unanswered receipt does not read %s", GapCICopyNotApplied)
	}
	read(testStatus{sha, "ci/x", "success", 0, stamp(40), botA}, stamp(60))
	if !notApplied() {
		t.Errorf("an answer with no id, holding a status GitHub created before the receipt's, settled the receipt")
	}
	read(testStatus{sha, "ci/x", "failure", 0, lost.created, botA}, stamp(61))
	if !notApplied() {
		t.Errorf("an answer with no id, holding a status of the receipt's own second, settled the receipt")
	}
	byID := envelopeRaw(t, contracts.GithubCIRepairEnvelope(contracts.RepairInput{
		Kind: contracts.GithubStatusKind, Repo: testRepo, ObjectName: "ci/x", HeadSHA: sha,
		Reason: contracts.RepairColdStart, Boundary: 6, BoundaryEpoch: copyEpoch, ReadAt: stamp(62), BackfillStartedAt: stamp(62), Status: 200,
		Phase: contracts.RepairPhaseObject, Body: contracts.StatusListAnswerBody([]contracts.StatusListEntry{lost.rest()}),
	}), testEpoch+100, seq.take())
	byID.Stream = bus.Stream
	if r := applyCommitted(t, pool, registry, byID)[0]; r.Refused != "" || r.Parked != "" {
		t.Fatalf("apply the read of the status by its id: %+v", r)
	}
	if gap, ok := readHead(t, pool, testRepo, sha).Touched("ci/x"); ok {
		t.Errorf("the receipt's status read with its id left ci/x reading %+v", gap)
	}
	read(testStatus{sha, "ci/x", "success", 0, lost.created, botA}, stamp(63))
	if got := statusesOf(readHead(t, pool, testRepo, sha), "ci/x"); !reflect.DeepEqual(got, []cievidence.Status{lost.served()}) {
		t.Errorf("an id-less read of the held status's second with another state left ci/x at %+v, want the held status %+v", got, lost.served())
	}
}

// An id-less answer of the held status's second from a read begun less than sameSecondWait after it
// is not known to be the last status of that second (lastOfItsSecond), so it replaces
// nothing, whatever boundary its read began at: the late answer of a read begun before the held
// position, with another state, keeps the held status. Only an id-less answer begun at or after the
// held position that repeats the held status's state, target and description confirms it.
// Mutants: the no-replacement rule kept only for a read begun at or after the held position (the
// earlier read's success replaces the held failure; fails); an id-less repeat confirming the held
// status whatever its boundary (known_at moves to the earlier read's time; fails).
func TestAnIDLessReadOfTheHeldSecondReplacesNothingWhateverItsBoundary(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	var seq sequence
	sha := strings.Repeat("d", 40)
	idless := func(s testStatus, boundary uint64, readAt time.Time) Message {
		t.Helper()
		listed := s.rest()
		listed.ID = nil
		return repairOf(t, contracts.RepairInput{
			Kind: contracts.GithubStatusKind, Repo: testRepo, ObjectName: s.context, Need: receiptNeed, HeadSHA: sha,
			Reason: contracts.RepairOverdue, Boundary: boundary, BoundaryEpoch: testEpoch, ReadAt: readAt, Status: 200,
			Phase: contracts.RepairPhaseObject, Body: contracts.StatusListAnswerBody([]contracts.StatusListEntry{listed}),
		}, seq.take())
	}
	knownAt := func() time.Time {
		t.Helper()
		var known time.Time
		if err := pool.QueryRow(ctx, `select known_at from ci_commit_statuses where head_sha = $1 and context = 'ci/t'`, sha).Scan(&known); err != nil {
			t.Fatal(err)
		}
		return known
	}
	held := testStatus{sha, "ci/t", "failure", 0, stamp(50), nil}
	applyEach(t, pool, idless(held, 20, stamp(60)))
	if got := statusesOf(readHead(t, pool, testRepo, sha), "ci/t"); !reflect.DeepEqual(got, []cievidence.Status{held.served()}) {
		t.Fatalf("control: the first id-less answer left ci/t at %+v, want %+v", got, held.served())
	}
	applyEach(t, pool, idless(testStatus{sha, "ci/t", "success", 0, stamp(50), nil}, 19, stamp(61)))
	if got := statusesOf(readHead(t, pool, testRepo, sha), "ci/t"); !reflect.DeepEqual(got, []cievidence.Status{held.served()}) {
		t.Errorf("an id-less success of the held failure's second, from a read begun at boundary 19 before the held position 20, left ci/t at %+v; want the held failure %+v",
			got, held.served())
	}
	applyEach(t, pool, idless(held, 19, stamp(70)))
	if got := knownAt(); !got.Equal(stamp(60)) {
		t.Errorf("an id-less repeat of the held failure from boundary 19, before the held position 20, moved known_at to %s; want %s", got, stamp(60))
	}
	applyEach(t, pool, idless(held, 20, stamp(80)))
	if got := knownAt(); !got.Equal(stamp(80)) {
		t.Errorf("control: an id-less repeat of the held failure begun at the held position left known_at at %s; want %s", got, stamp(80))
	}
}

// An id-less answer whose read began at least sameSecondWait after the second it names holds the last
// status of that second. It replaces a held status of the second that differs, also one with an id,
// and a delivery of the second then replaces nothing, whatever its id, also where the answer only
// repeated the held status. A read that names ids can still replace what it stored. An earlier answer
// does none of this. An answer of the held second clears a marker of the context only from a read
// begun that long after the marker was stored: the marker's status can be of a later second, which
// GitHub's answer does not show yet.
// Mutants: the late answer older than the held id (the success stays; fails); the second final only
// where the answer stored a status anew (success 102 replaces failure 101; fails); the second final
// for an early answer (its delivery replaces nothing; fails); the marker kept (fails); the marker
// cleared by any answer that is late for the held second (its status is served; fails).
func TestALateIDLessReadHoldsTheLastStatusOfItsSecond(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	second := stamp(50)
	early, late := second.Add(sameSecondWait-time.Second), second.Add(sameSecondWait)
	const sent, read = "delivery", "read"
	type message struct {
		by    string
		state string
		id    int64
		at    time.Time
	}
	marker := message{by: "marker", at: second.Add(5 * time.Second)}
	laterMarker := message{by: "marker", at: second.Add(time.Hour)}
	for i, row := range []struct {
		name     string
		messages []message
		state    string
		id       int64
	}{
		{"a late answer replaces a held id", []message{{sent, "success", 101, time.Time{}}, {read, "failure", 0, late}}, "failure", 0},
		{"no delivery replaces what it stored", []message{{sent, "success", 101, time.Time{}}, {read, "failure", 0, late},
			{sent, "success", 101, time.Time{}}, {sent, "success", 103, time.Time{}}}, "failure", 0},
		{"no delivery comes back over what it stored alone", []message{{read, "failure", 0, late}, {sent, "success", 101, time.Time{}}}, "failure", 0},
		{"no delivery replaces what it confirmed", []message{{sent, "failure", 101, time.Time{}}, {read, "failure", 0, late},
			{sent, "success", 102, time.Time{}}}, "failure", 101},
		{"a later read with ids replaces it", []message{{sent, "success", 101, time.Time{}}, {read, "failure", 0, late},
			{read, "success", 103, late.Add(time.Hour)}}, "success", 103},
		{"an early answer replaces nothing", []message{{sent, "success", 101, time.Time{}}, {read, "failure", 0, early}}, "success", 101},
		{"a delivery replaces what an early answer stored", []message{{read, "failure", 0, early}, {sent, "success", 102, time.Time{}}}, "success", 102},
		{"a delivery replaces what an early answer confirmed", []message{{sent, "failure", 101, time.Time{}}, {read, "failure", 0, early},
			{sent, "success", 102, time.Time{}}}, "success", 102},
		{"a late answer clears the marker and replaces", []message{{sent, "success", 101, time.Time{}}, marker, {read, "failure", 0, early},
			{read, "failure", 0, marker.at.Add(sameSecondWait)}}, "failure", 0},
		{"a late answer clears the marker and confirms", []message{{sent, "success", 101, time.Time{}}, marker, {read, "success", 0, marker.at.Add(sameSecondWait)}}, "success", 101},
		{"an early answer leaves the marker", []message{{sent, "success", 101, time.Time{}}, marker, {read, "success", 0, early}}, "", 0},
		{"an answer of an old second leaves a marker that was just stored", []message{{sent, "success", 101, time.Time{}}, laterMarker,
			{read, "success", 0, laterMarker.at.Add(sameSecondWait - time.Second)}}, "", 0},
		{"an answer of an old second clears the marker after its wait", []message{{sent, "success", 101, time.Time{}}, laterMarker,
			{read, "success", 0, laterMarker.at.Add(time.Minute)}, {read, "success", 0, laterMarker.at.Add(sameSecondWait)}}, "success", 101},
		{"an answer of a later second clears the marker at once", []message{{sent, "success", 101, stamp(40)}, laterMarker,
			{read, "failure", 0, laterMarker.at.Add(time.Minute)}}, "failure", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var seq sequence
			sha := fmt.Sprintf("%040x", i+1)
			for _, m := range row.messages {
				status := testStatus{sha, "ci/x", m.state, m.id, second, botA}
				if m.by == sent && !m.at.IsZero() {
					status.created = m.at
				}
				switch m.by {
				case sent:
					applyEach(t, pool, status.delivery(t, seq.take()))
				case read:
					listed := status.rest()
					if m.id == 0 {
						listed.ID = nil
					}
					at := seq.take()
					applyEach(t, pool, repairOf(t, contracts.RepairInput{
						Kind: contracts.GithubStatusKind, Repo: testRepo, ObjectName: "ci/x", Need: "5", HeadSHA: sha,
						Reason: contracts.RepairBodyOmitted, Boundary: at - 1, BoundaryEpoch: testEpoch, ReadAt: m.at, Status: 200,
						Phase: contracts.RepairPhaseObject, Body: contracts.StatusListAnswerBody([]contracts.StatusListEntry{listed}),
					}, at))
				default:
					marked := statusMarker(t, sha, "ci/x", seq.take())
					marked.PublishedAt = m.at
					applyEach(t, pool, marked)
				}
			}
			held := statusesOf(readHead(t, pool, testRepo, sha), "ci/x")
			if row.state == "" {
				if len(held) != 0 {
					t.Fatalf("the context serves %+v, want its marker's gap alone", held)
				}
				return
			}
			if len(held) != 1 || held[0].State != cievidence.StatusState(row.state) || held[0].ID != row.id {
				t.Fatalf("the context serves %+v, want %s with id %d", held, row.state, row.id)
			}
		})
	}
}

// Success 101 of ci/x was created before a lane gap, so the gap holds it. An id-less read of five
// minutes after it, begun after the gap, repeats it and frees the context at once. Its second stays
// open: failure 102 of that second is delivered next, and the context reads failed. The gap holds the
// failure in its turn, since no read has shown that it is the last status from before the gap.
// Mutants: an early answer confirming nothing (the gap stays; fails); an early answer closing its
// second (the success stays; fails).
func TestAnEarlyAnswerFreesTheContextAndLeavesItsSecondOpen(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	second := stamp(50)
	insertPullRequest(t, pool, 1, readerSHA, "open")
	success := testStatus{readerSHA, "ci/x", "success", 101, second, botA}
	applyEach(t, pool, success.delivery(t, 1))
	insertLaneGap(t, pool, second.Add(time.Minute))
	if gap, ok := readHead(t, pool, testRepo, readerSHA).Touched("ci/x"); !ok || gap.Reason != GapStatusBeforeLaneGap {
		t.Fatalf("after the gap ci/x reads gap %+v (%t), want %s", gap, ok, GapStatusBeforeLaneGap)
	}
	listed := success.rest()
	listed.ID = nil
	applyEach(t, pool, repairOf(t, contracts.RepairInput{
		Kind: contracts.GithubStatusKind, Repo: testRepo, ObjectName: "ci/x", Need: "12", HeadSHA: readerSHA,
		Reason: contracts.RepairOverdue, Boundary: 4, BoundaryEpoch: testEpoch, ReadAt: second.Add(5 * time.Minute), Status: 200,
		Phase: contracts.RepairPhaseObject, Body: contracts.StatusListAnswerBody([]contracts.StatusListEntry{listed}),
	}, 5))
	want := func(when, state string, id int64, reason string) {
		t.Helper()
		head := readHead(t, pool, testRepo, readerSHA)
		held := statusesOf(head, "ci/x")
		if gap, _ := head.Touched("ci/x"); gap.Reason != reason || len(held) != 1 || held[0].State != cievidence.StatusState(state) || held[0].ID != id {
			t.Fatalf("%s ci/x reads gap %+v and statuses %+v, want %s with id %d and the gap %q", when, gap, held, state, id, reason)
		}
	}
	want("after the early answer", "success", 101, "")
	failure := testStatus{readerSHA, "ci/x", "failure", 102, second, botA}.delivery(t, 6)
	failure.PublishedAt = second.Add(6 * time.Minute)
	applyEach(t, pool, failure)
	want("after failure 102 is delivered", "failure", 102, GapStatusBeforeLaneGap)
}

// A delivery's receipt row keeps the status version (its GitHub creation time and id) as soon as
// any receipt of that delivery names one, whatever sequence that receipt names: a listener of this
// release that takes a delivery again after a listener of the release before it names the version
// the earlier receipt could not, and the row settles only on an answer holding that status or a
// newer one from then on.
// Mutants: the version taken only with a lower sequence (the row keeps no version and the older
// answer settles it; fails); the version overwritten by a receipt that names none (the same).
func TestAReceiptNamingTheStatusVersionFillsADeliverysRow(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	var seq sequence
	sha := strings.Repeat("7", 40)
	insertPullRequest(t, pool, 1, sha, "open")
	lost := testStatus{sha, "ci/x", "failure", 402, stamp(50), botA}
	copyEpoch := testEpoch + 5
	receipt := func(rawSequence uint64, receiptSeq uint64, version bool) Raw {
		t.Helper()
		payload := fmt.Sprintf(`{"repository":{"full_name":%q,"id":1},"head_sha":%q,"kind":"status","context":"ci/x","raw_stream":%q,"raw_sequence":%d,"raw_epoch":%d,"receipt_first":true`,
			testRepo, sha, cievidence.CopiesStream, rawSequence, copyEpoch)
		if version {
			payload += fmt.Sprintf(`,"status_created_at":%q,"status_id":%d`, lost.created.UTC().Format(time.RFC3339), lost.id)
		}
		raw := envelopeRaw(t, contracts.Envelope{Source: "envoy", SourceEventID: "two-listeners",
			Topic: cievidence.ReceiptsSubjectPrefix + "octo-org.octo-repo.status.failure", Payload: payload + "}",
			DedupeKey: contracts.GitHubCIReceiptDedupeKey("two-listeners")}, testEpoch+1, receiptSeq)
		raw.Stream = cievidence.ReceiptsStream
		return raw
	}
	for _, raw := range []Raw{receipt(6, 1, false), receipt(7, 2, true)} {
		if r := applyCommitted(t, pool, NewRegistry(), raw)[0]; r.Refused != "" || r.Parked != "" {
			t.Fatalf("apply the receipt at %d: %+v", raw.StreamSeq, r)
		}
	}
	var created *time.Time
	var id *int64
	if err := pool.QueryRow(ctx, `select status_created_at, status_id from ci_receipt_debts where delivery_guid = 'two-listeners'`).
		Scan(&created, &id); err != nil {
		t.Fatalf("read the debt: %v", err)
	}
	if created == nil || !created.Equal(lost.created) || id == nil || *id != lost.id {
		t.Fatalf("the row of a delivery receipted twice keeps status_created_at %v and status_id %v; want %v and %d",
			created, id, lost.created, lost.id)
	}
	older := testStatus{sha, "ci/x", "success", 401, stamp(49), botA}
	raw := envelopeRaw(t, contracts.GithubCIRepairEnvelope(contracts.RepairInput{
		Kind: contracts.GithubStatusKind, Repo: testRepo, ObjectName: "ci/x", HeadSHA: sha,
		Reason: contracts.RepairColdStart, Boundary: 7, BoundaryEpoch: copyEpoch, ReadAt: stamp(60), BackfillStartedAt: stamp(60), Status: 200,
		Phase: contracts.RepairPhaseObject, Body: contracts.StatusListAnswerBody([]contracts.StatusListEntry{older.rest()}),
	}), testEpoch+100, seq.take())
	raw.Stream = bus.Stream
	if r := applyCommitted(t, pool, NewRegistry(StatusHandler()), raw)[0]; r.Refused != "" || r.Parked != "" {
		t.Fatalf("apply the read of the older status: %+v", r)
	}
	if gap, ok := readHead(t, pool, testRepo, sha).Touched("ci/x"); !ok || gap.Reason != GapCICopyNotApplied {
		t.Errorf("after an answer holding only an older status ci/x reads %+v (touched %t), want %s", gap, ok, GapCICopyNotApplied)
	}
}

// A status's known_at belongs to the status the record holds: a read confirms the status it
// answered, and a delivery that replaces that status with a newer one takes the new status's
// GitHub creation time, never the read's. So a lane gap that ends after the replacement's creation
// marks the context again, since no read has confirmed the status the record now holds.
// Mutants: known_at kept as the greatest the row ever held (the replacement reads whole, and the
// gap marks nothing; fails); known_at taken from the read for any status (the same).
func TestAReplacedStatusTakesItsOwnKnownAt(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	var seq sequence
	sha := strings.Repeat("9", 40)
	insertPullRequest(t, pool, 1, sha, "open")
	first := testStatus{sha, "ci/x", "success", 501, stamp(10), botA}
	applyEach(t, pool, first.delivery(t, seq.take()))
	registry := NewRegistry(StatusHandler())
	raw := envelopeRaw(t, contracts.GithubCIRepairEnvelope(contracts.RepairInput{
		Kind: contracts.GithubStatusKind, Repo: testRepo, ObjectName: "ci/x", HeadSHA: sha,
		Reason: contracts.RepairColdStart, Boundary: 6, BoundaryEpoch: testEpoch + 5, ReadAt: stamp(100),
		BackfillStartedAt: stamp(100), Status: 200, Phase: contracts.RepairPhaseObject,
		Body: contracts.StatusListAnswerBody([]contracts.StatusListEntry{first.rest()}),
	}), testEpoch+100, seq.take())
	raw.Stream = bus.Stream
	if r := applyCommitted(t, pool, registry, raw)[0]; r.Refused != "" || r.Parked != "" {
		t.Fatalf("apply the confirming read: %+v", r)
	}
	knownAt := func() time.Time {
		t.Helper()
		var known *time.Time
		if err := pool.QueryRow(ctx, `select known_at from ci_commit_statuses where repo = $1 and head_sha = $2 and context = 'ci/x'`,
			testRepo, sha).Scan(&known); err != nil || known == nil {
			t.Fatalf("read ci/x's known_at: %v, %v", known, err)
		}
		return known.UTC()
	}
	if got := knownAt(); !got.Equal(stamp(100).UTC()) {
		t.Fatalf("control: a read at %s left known_at %s", stamp(100).UTC(), got)
	}
	replacement := testStatus{sha, "ci/x", "failure", 502, stamp(20), botA}
	applyEach(t, pool, replacement.delivery(t, seq.take()))
	if got := knownAt(); !got.Equal(stamp(20).UTC()) {
		t.Errorf("the status GitHub created at %s took known_at %s, the read's; want its own creation time",
			stamp(20).UTC(), got)
	}
	if _, err := pool.Exec(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, unmeasured)
		values ($1, 11, 12, $2, $3, $3, false)`, testEpoch, stamp(25), stamp(30)); err != nil {
		t.Fatal(err)
	}
	if gap, ok := readHead(t, pool, testRepo, sha).Touched("ci/x"); !ok || gap.Reason != GapStatusBeforeLaneGap {
		t.Errorf("after a gap ending at %s ci/x reads %+v (touched %t), want %s", stamp(30).UTC(), gap, ok, GapStatusBeforeLaneGap)
	}
}

// An answer applied before a delivery's row learned the status version proved nothing about that
// version: a read holding an older status settles an unversioned row, and the retry that names
// the version reopens the debt, so the context reads ci_copy_not_applied again until an answer
// holds the named status or a newer one. The coverage an applied copy gives is not a debt and
// stays.
// Mutants: the learned version left on an answered row (ci/x reads whole; fails); the row cleared
// of the copy's coverage as well (a delivery the record applied would read not whole; fails).
func TestALearnedStatusVersionReopensADebtAnEarlierAnswerCovered(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	var seq sequence
	sha := strings.Repeat("b", 40)
	insertPullRequest(t, pool, 1, sha, "open")
	lost := testStatus{sha, "ci/x", "failure", 602, stamp(50), botA}
	older := testStatus{sha, "ci/x", "success", 601, stamp(40), botA}
	copyEpoch := testEpoch + 5
	receipt := func(rawSequence, receiptSeq uint64, version bool) Raw {
		t.Helper()
		payload := fmt.Sprintf(`{"repository":{"full_name":%q,"id":1},"head_sha":%q,"kind":"status","context":"ci/x","raw_stream":%q,"raw_sequence":%d,"raw_epoch":%d,"receipt_first":true`,
			testRepo, sha, cievidence.CopiesStream, rawSequence, copyEpoch)
		if version {
			payload += fmt.Sprintf(`,"status_created_at":%q,"status_id":%d`, lost.created.UTC().Format(time.RFC3339), lost.id)
		}
		raw := envelopeRaw(t, contracts.Envelope{Source: "envoy", SourceEventID: "answered-first",
			Topic: cievidence.ReceiptsSubjectPrefix + "octo-org.octo-repo.status.failure", Payload: payload + "}",
			DedupeKey: contracts.GitHubCIReceiptDedupeKey("answered-first")}, testEpoch+1, receiptSeq)
		raw.Stream = cievidence.ReceiptsStream
		return raw
	}
	apply := func(raw Raw, registry *Registry) {
		t.Helper()
		if r := applyCommitted(t, pool, registry, raw)[0]; r.Refused != "" || r.Parked != "" {
			t.Fatalf("apply %s at %d: %+v", raw.Stream, raw.StreamSeq, r)
		}
	}
	apply(receipt(6, 1, false), NewRegistry())
	answer := envelopeRaw(t, contracts.GithubCIRepairEnvelope(contracts.RepairInput{
		Kind: contracts.GithubStatusKind, Repo: testRepo, ObjectName: "ci/x", HeadSHA: sha,
		Reason: contracts.RepairColdStart, Boundary: 6, BoundaryEpoch: copyEpoch, ReadAt: stamp(60),
		BackfillStartedAt: stamp(60), Status: 200, Phase: contracts.RepairPhaseObject,
		Body: contracts.StatusListAnswerBody([]contracts.StatusListEntry{older.rest()}),
	}), testEpoch+100, seq.take())
	answer.Stream = bus.Stream
	apply(answer, NewRegistry(StatusHandler()))
	if _, ok := readHead(t, pool, testRepo, sha).Touched("ci/x"); ok {
		t.Fatalf("control: the answer did not settle the unversioned receipt, so nothing is reopened below")
	}
	apply(receipt(7, 2, true), NewRegistry())
	if gap, ok := readHead(t, pool, testRepo, sha).Touched("ci/x"); !ok || gap.Reason != GapCICopyNotApplied {
		t.Errorf("once the row names the lost status, ci/x reads %+v (touched %t), want %s", gap, ok, GapCICopyNotApplied)
	}
	var answered int64
	if err := pool.QueryRow(ctx, `select answered_through from ci_receipt_debts where delivery_guid = 'answered-first'`).Scan(&answered); err != nil {
		t.Fatal(err)
	}
	if answered != 0 {
		t.Errorf("the row keeps answered_through %d from the answer that proved no version, want 0", answered)
	}
}

// A status's known_at is proved for one version of the status, and the record keeps which one
// (`known_status_created_at`, `known_status_id`). A Dispatch of the release before this one writes
// a status without touching them, so a status it stores over a confirmed one no longer carries
// that confirmation: the lane gap rule reads the status's own creation time, and a gap that ends
// after it marks the context again. A message that proves nothing of its own, a failed read here,
// leaves that as it is: it can neither confirm the status the record now holds nor hand it the
// time a read of another status was begun at.
// Mutants: known_at read whatever version it was proved for (the gap marks nothing; fails); the
// version pair not written with known_at (the control read below fails); the pair written for
// whatever version the row holds, rather than the one the read proved (the failed read below
// clears the mark; fails).
func TestAnEarlierReleasesStatusWriteDropsTheConfirmedFreshness(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	var seq sequence
	sha := strings.Repeat("c", 40)
	insertPullRequest(t, pool, 1, sha, "open")
	first := testStatus{sha, "ci/x", "success", 701, stamp(10), botA}
	applyEach(t, pool, first.delivery(t, seq.take()))
	raw := envelopeRaw(t, contracts.GithubCIRepairEnvelope(contracts.RepairInput{
		Kind: contracts.GithubStatusKind, Repo: testRepo, ObjectName: "ci/x", HeadSHA: sha,
		Reason: contracts.RepairColdStart, Boundary: 6, BoundaryEpoch: testEpoch + 5, ReadAt: stamp(100),
		BackfillStartedAt: stamp(100), Status: 200, Phase: contracts.RepairPhaseObject,
		Body: contracts.StatusListAnswerBody([]contracts.StatusListEntry{first.rest()}),
	}), testEpoch+100, seq.take())
	raw.Stream = bus.Stream
	if r := applyCommitted(t, pool, NewRegistry(StatusHandler()), raw)[0]; r.Refused != "" || r.Parked != "" {
		t.Fatalf("apply the confirming read: %+v", r)
	}
	var knownCreated *time.Time
	var knownID *int64
	if err := pool.QueryRow(ctx, `select known_status_created_at, known_status_id from ci_commit_statuses
		where repo = $1 and head_sha = $2 and context = 'ci/x'`, testRepo, sha).Scan(&knownCreated, &knownID); err != nil {
		t.Fatalf("read the version known_at was proved for: %v", err)
	}
	if knownCreated == nil || !knownCreated.Equal(first.created) || knownID == nil || *knownID != first.id {
		t.Fatalf("control: the read left known_status_created_at %v and known_status_id %v, want %v and %d",
			knownCreated, knownID, first.created, first.id)
	}
	if _, err := pool.Exec(ctx, `update ci_commit_statuses set status_id = 702, state = 'failure', created_at = $3,
		last_message_at = $3 where repo = $1 and head_sha = $2 and context = 'ci/x'`, testRepo, sha, stamp(20)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, unmeasured)
		values ($1, 21, 22, $2, $3, $3, false)`, testEpoch, stamp(25), stamp(30)); err != nil {
		t.Fatal(err)
	}
	if gap, ok := readHead(t, pool, testRepo, sha).Touched("ci/x"); !ok || gap.Reason != GapStatusBeforeLaneGap {
		t.Errorf("a status an earlier release stored over the confirmed one reads %+v (touched %t), want %s", gap, ok, GapStatusBeforeLaneGap)
	}
	applyEach(t, pool, repairOf(t, contracts.RepairInput{
		Kind: contracts.GithubStatusKind, Repo: testRepo, ObjectName: "ci/x", Need: "5", HeadSHA: sha,
		Reason: contracts.RepairOverdue, Boundary: 300, BoundaryEpoch: testEpoch, ReadAt: stamp(110), Status: http.StatusBadGateway,
		Phase: contracts.RepairPhaseObject,
	}, seq.take()))
	if gap, ok := readHead(t, pool, testRepo, sha).Touched("ci/x"); !ok || gap.Reason != GapStatusBeforeLaneGap {
		t.Errorf("after a failed read the status an earlier release stored reads %+v (touched %t), want %s", gap, ok, GapStatusBeforeLaneGap)
	}
	var knownAt *time.Time
	if err := pool.QueryRow(ctx, `select known_at from ci_commit_statuses where repo = $1 and head_sha = $2 and context = 'ci/x'`,
		testRepo, sha).Scan(&knownAt); err != nil {
		t.Fatal(err)
	}
	if knownAt != nil {
		t.Errorf("the row keeps known_at %s, proved for a status it no longer holds; want none", knownAt.UTC())
	}
}

// A delivery taken again after its copy stream was replaced holds a receipt row in each copy
// stream incarnation. A read that settles its row in one incarnation was made after the delivery
// reached the listener, so it settles the delivery: its row in the replaced incarnation reads
// settled too, and the context reads the status the read holds. It settles no other delivery:
// another delivery's row of the context in the replaced incarnation stays unread, and so does a
// later delivery's receipt into that incarnation, which takes no answered sequence from it there.
// An answer a build before this one applies during the roll records no settlement, and its
// answered row settles the delivery all the same.
// Mutants: only the answered incarnation's row settled (the replaced row keeps ci/x
// ci_copy_not_applied; fails); every row of the context settled whatever its delivery (the other
// delivery reads settled; fails); the delivery's replaced row answered through the read's boundary
// (the later delivery takes that sequence and reads settled; fails); an answered row of the
// delivery read as settling only itself (the rolled delivery stays unread; fails); the settlement
// record never written (the row of the settled delivery reads unread once its answered sibling is
// gone; fails).
func TestAnAnswerSettlesEveryReceiptRowOfItsDeliveryAndNoOther(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	var seq sequence
	sha := strings.Repeat("7", 40)
	insertPullRequest(t, pool, 1, sha, "open")
	applyEach(t, pool, testStatus{sha, "ci/x", "success", 101, stamp(10), botA}.delivery(t, seq.take()))
	replaced, current := testEpoch+5, testEpoch+6
	registry := NewRegistry(StatusHandler())
	apply := func(raw Raw) {
		t.Helper()
		if r := applyCommitted(t, pool, registry, raw)[0]; r.Refused != "" || r.Parked != "" {
			t.Fatalf("apply the message at %d: %+v", raw.StreamSeq, r)
		}
	}
	receipt := func(delivery, context string, epoch int64, rawSeq uint64) {
		t.Helper()
		payload := fmt.Sprintf(`{"repository":{"full_name":"octo-org/octo-repo","id":1},"head_sha":%q,"kind":"status","context":%q,"raw_stream":%q,"raw_epoch":%d,"raw_sequence":%d,"receipt_first":true}`,
			sha, context, cievidence.CopiesStream, epoch, rawSeq)
		raw := envelopeRaw(t, contracts.Envelope{Source: "envoy", SourceEventID: delivery, Topic: cievidence.ReceiptsSubjectPrefix + "octo-org.octo-repo.status.success",
			Payload: payload, DedupeKey: contracts.GitHubCIReceiptDedupeKey(delivery)}, testEpoch+200, seq.take())
		raw.Stream = cievidence.ReceiptsStream
		apply(raw)
	}
	unread := func() string {
		t.Helper()
		var got string
		if err := pool.QueryRow(ctx, `select coalesce(string_agg(delivery_guid || '@' || (stream_epoch - $2), ' ' order by delivery_guid, stream_epoch), '')
			from ci_receipt_uncovered where head_sha = $1`, sha, testEpoch).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	receipt("taken-again", "ci/x", replaced, 6)
	receipt("taken-again", "ci/x", current, 3)
	if _, err := pool.Exec(ctx, `update ci_receipt_debts set status_created_at = $2, status_id = 102
		where delivery_guid = 'taken-again' and stream_epoch = $1`, replaced, stamp(50)); err != nil {
		t.Fatal(err)
	}
	receipt("present", "ci/other", replaced, 7)
	if got := unread(); got != "present@5 taken-again@5 taken-again@6" {
		t.Fatalf("control: the receipts read unread as %q, want one row of the delivery in each incarnation and the other delivery's", got)
	}
	newer := testStatus{sha, "ci/x", "failure", 102, stamp(50), botA}
	read := func(observed testStatus, readAt time.Time) {
		t.Helper()
		answer := envelopeRaw(t, contracts.GithubCIRepairEnvelope(contracts.RepairInput{
			Kind: contracts.GithubStatusKind, Repo: testRepo, ObjectName: "ci/x", HeadSHA: sha,
			Reason: contracts.RepairColdStart, Boundary: 3, BoundaryEpoch: current, ReadAt: readAt, BackfillStartedAt: readAt, Status: 200,
			Phase: contracts.RepairPhaseObject, Body: contracts.StatusListAnswerBody([]contracts.StatusListEntry{observed.rest()}),
		}), testEpoch+100, seq.take())
		answer.Stream = bus.Stream
		apply(answer)
	}
	read(newer, stamp(60))
	head := readHead(t, pool, testRepo, sha)
	if gap, ok := head.Touched("ci/x"); ok || !reflect.DeepEqual(statusesOf(head, "ci/x"), []cievidence.Status{newer.served()}) {
		t.Errorf("a read that settles the delivery in one incarnation left gap %+v (%t) and statuses %+v, unread %q; want the status it read",
			gap, ok, statusesOf(head, "ci/x"), unread())
	}
	var settled string
	if err := pool.QueryRow(ctx, `select coalesce(string_agg(delivery_guid || '/' || context, ' ' order by delivery_guid), '')
		from ci_receipt_settlements where head_sha = $1`, sha).Scan(&settled); err != nil {
		t.Fatal(err)
	}
	if settled != "taken-again/ci/x" {
		t.Errorf("the read recorded the settlements %q, want the answered delivery's object alone", settled)
	}
	if _, err := pool.Exec(ctx, `update ci_receipt_debts set status_created_at = $2, status_id = 103
		where delivery_guid = 'taken-again' and stream_epoch = $1`, replaced, stamp(50)); err != nil {
		t.Fatal(err)
	}
	if got := unread(); !strings.Contains(got, "taken-again@5") {
		t.Errorf("the settlement covered an unproved status version, unread %q", got)
	}
	newest := testStatus{sha, "ci/x", "success", 103, stamp(50), botA}
	read(newest, stamp(70))
	head = readHead(t, pool, testRepo, sha)
	if gap, ok := head.Touched("ci/x"); ok || !reflect.DeepEqual(statusesOf(head, "ci/x"), []cievidence.Status{newest.served()}) {
		t.Errorf("a newer answer at the same copy boundary left gap %+v (%t) and statuses %+v, unread %q",
			gap, ok, statusesOf(head, "ci/x"), unread())
	}
	receipt("other", "ci/x", replaced, 4)
	receipt("later", "ci/x", replaced, 2)
	if got := unread(); got != "later@5 other@5 present@5" {
		t.Errorf("after the read settled taken-again, the unread receipts are %q; want the other deliveries' and the one stored before the read", got)
	}
	receipt("rolled", "ci/rolled", replaced, 9)
	receipt("rolled", "ci/rolled", current, 5)
	if _, err := pool.Exec(ctx, `update ci_receipt_debts set answered_through = raw_seq
		where delivery_guid = 'rolled' and stream_epoch = $1`, current); err != nil {
		t.Fatal(err)
	}
	if got := unread(); strings.Contains(got, "rolled") {
		t.Errorf("an answer a build before this one writes, which records no settlement, left %q unread; want the delivery settled by its answered row", got)
	}
	if _, err := pool.Exec(ctx, `delete from ci_receipt_debts where delivery_guid = 'taken-again' and stream_epoch = $1`, current); err != nil {
		t.Fatal(err)
	}
	if got := unread(); strings.Contains(got, "taken-again") {
		t.Errorf("the row of the settled delivery reads unread as %q once its answered sibling is gone; want the settlement record keeping it settled", got)
	}

	receipt("timestamp-only", "ci/clock", replaced, 18)
	receipt("timestamp-only", "ci/clock", current, 12)
	if _, err := pool.Exec(ctx, `update ci_receipt_debts set status_created_at = $2, status_id = 0
		where delivery_guid = 'timestamp-only' and stream_epoch = $1`, replaced, stamp(170)); err != nil {
		t.Fatal(err)
	}
	answer := testStatus{sha, "ci/clock", "success", 0, stamp(170), botA}.rest()
	answer.ID = nil
	timestampOnly := envelopeRaw(t, contracts.GithubCIRepairEnvelope(contracts.RepairInput{
		Kind: contracts.GithubStatusKind, Repo: testRepo, ObjectName: "ci/clock", HeadSHA: sha,
		Reason: contracts.RepairColdStart, Boundary: 12, BoundaryEpoch: current, ReadAt: stamp(180), BackfillStartedAt: stamp(180), Status: 200,
		Phase: contracts.RepairPhaseObject, Body: contracts.StatusListAnswerBody([]contracts.StatusListEntry{answer}),
	}), testEpoch+100, seq.take())
	timestampOnly.Stream = bus.Stream
	apply(timestampOnly)
	if got := unread(); !strings.Contains(got, "timestamp-only@5") || strings.Contains(got, "timestamp-only@6") {
		t.Errorf("an answer without a numeric ID must leave the same-second receipt unread in the replaced epoch alone, got %q", got)
	}
}

// The merge window's view of a head is current only while the lane gap end it was read at still
// marks the same statuses: a view read before a covered loss range cleared the gap no longer is, so
// a delayed write of it cannot replace the view read after the clear, which is current.
// Mutant: only a later gap end checked (the view read before the clear stays current; fails).
func TestAWindowViewReadBeforeACoveredGapClearsIsNotCurrent(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	sha := strings.Repeat("8", 40)
	insertPullRequest(t, pool, 1, sha, "open")
	applyEach(t, pool, testStatus{sha, "ci/x", "success", 101, stamp(10), botA}.delivery(t, 1))
	if _, err := pool.Exec(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, unmeasured)
		values ($1, 5, 7, $2, $3, $3, false)`, testEpoch, at(100), at(200)); err != nil {
		t.Fatal(err)
	}
	view := func() string {
		t.Helper()
		var v string
		if err := pool.QueryRow(ctx, `select jsonb_build_object('evidence', to_jsonb(e) || jsonb_build_object('lane_gap_rule', 'known_at'), 'stream_epoch', 0)::text
			from ci_window_evidence_stamp($1, $2) e`, testRepo, sha).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	current := func(v string) bool {
		t.Helper()
		var ok bool
		if err := pool.QueryRow(ctx, `select ci_window_evidence_current($1, $2, $3::jsonb)`, testRepo, sha, v).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	before := view()
	if !current(before) {
		t.Fatalf("control: the view read under the gap is not current while the gap stands: %s", before)
	}
	if _, err := pool.Exec(ctx, `insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase,
		receipt_covered_at, receipt_covered_epoch) values ($1, 5, 7, 7, $2, $3, 'ready', $4, $5)`, testEpoch, at(100), at(200), at(260), testEpoch+1); err != nil {
		t.Fatal(err)
	}
	after := view()
	if current(before) {
		t.Errorf("the view read before the covered range cleared the gap is still current: %s", before)
	}
	if !current(after) {
		t.Errorf("the view read after the covered range cleared the gap is not current: %s", after)
	}
}

// A status marker is an incomplete read of its context (plan D5): a marker of ci/legacy stores the
// context body_omitted with no status, and Touched("ci/legacy") names the marker's gap; a held
// success of a context is kept in the record under a later marker, for the repair to compare with,
// but Read serves no status of it while the marker's gap stands (Verification v19 c-one-writer (5)),
// nor after an answer with no status of the context or a failed answer; another context is
// untouched; a later delivery, or an answer begun after the marker that holds the context's status,
// clears the mark. GitHub's GraphQL read of one context gives no status id, and GitHub documents no
// order of a context's statuses within one second, while the marker dropped its status's id: such an
// answer at the held status's created_at, begun less than sameSecondWait after the marker was
// stored, does not clear the marker, even where it
// repeats the held status's state, target and description, and keeps the held status either way; an
// answer that names the held status by its id as the context's newest clears it.
// Mutants: the marker dropped (the context reads whole; fails); an answer with no id ordered by id
// (the held success stays; fails); the held status served under its marker (fails); an id-less
// answer of another state at the held second taken as newer under the held id, or clearing the
// marker (fails); an id-less answer repeating the held status clearing the marker (fails); an answer
// naming the held status by its id leaving the marker (fails).
func TestAStatusMarkerIsAnIncompleteReadOfItsContext(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	sha := strings.Repeat("c", 40)
	applyEach(t, pool, testStatus{sha, "ci/other", "success", 30, stamp(10), botA}.delivery(t, seq.take()),
		statusMarker(t, sha, "ci/legacy", seq.take()))
	head := readHead(t, pool, testRepo, sha)
	if gap, ok := head.Touched("ci/legacy"); !ok || gap.Reason != GapBodyOmitted || gap.Name != "ci/legacy" {
		t.Fatalf("Touched(ci/legacy) after its marker = %+v, %t; want the marker's gap", gap, ok)
	}
	if len(statusesOf(head, "ci/legacy")) != 0 {
		t.Errorf("a marker with no status held serves %+v, want no status", statusesOf(head, "ci/legacy"))
	}
	if gap, ok := ownRecord(head).Touched("ci/other"); ok {
		t.Errorf("another context is touched by %+v", gap)
	}
	applyEach(t, pool, statusAnswer(t, sha, "ci/legacy", []testStatus{{sha, "ci/other", "success", 30, stamp(10), botA}}, 2, stamp(30), seq.take()))
	if _, ok := readHead(t, pool, testRepo, sha).Touched("ci/legacy"); !ok {
		t.Fatal("an answer with no status of the context cleared its marker")
	}
	legacy := testStatus{sha, "ci/legacy", "success", 31, stamp(20), accountB}
	applyEach(t, pool, statusAnswer(t, sha, "ci/legacy", []testStatus{legacy}, 2, stamp(40), seq.take()))
	head = readHead(t, pool, testRepo, sha)
	if gap, ok := head.Touched("ci/legacy"); ok {
		t.Errorf("an answer begun after the marker holding the context's status left %+v", gap)
	}
	if got := statusesOf(head, "ci/legacy"); !reflect.DeepEqual(got, []cievidence.Status{legacy.served()}) {
		t.Errorf("the context after the answer holds %+v, want %+v", got, legacy.served())
	}

	heldMarker := seq.take()
	applyEach(t, pool, statusMarker(t, sha, "ci/legacy", heldMarker))
	head = readHead(t, pool, testRepo, sha)
	if _, ok := head.Touched("ci/legacy"); !ok || len(statusesOf(head, "ci/legacy")) != 0 {
		t.Fatalf("a marker of a held context = statuses %+v, touched %t; want no status served and touched",
			statusesOf(head, "ci/legacy"), ok)
	}
	applyEach(t, pool, statusAnswer(t, sha, "ci/legacy", nil, heldMarker, stamp(45), seq.take()))
	head = readHead(t, pool, testRepo, sha)
	if _, ok := head.Touched("ci/legacy"); !ok || len(statusesOf(head, "ci/legacy")) != 0 {
		t.Fatalf("an answer with no status of a held context = statuses %+v, touched %t; want no status served and touched",
			statusesOf(head, "ci/legacy"), ok)
	}
	applyEach(t, pool, repairOf(t, contracts.RepairInput{
		Kind: contracts.GithubStatusKind, Repo: testRepo, ObjectName: "ci/legacy", Need: "5", HeadSHA: sha,
		Reason: contracts.RepairBodyOmitted, Boundary: heldMarker, BoundaryEpoch: testEpoch, ReadAt: stamp(46), Status: 502,
		Phase: contracts.RepairPhaseObject,
	}, seq.take()))
	head = readHead(t, pool, testRepo, sha)
	if _, ok := head.Touched("ci/legacy"); !ok || len(statusesOf(head, "ci/legacy")) != 0 {
		t.Fatalf("a failed answer of a held context = statuses %+v, touched %t; want no status served and touched",
			statusesOf(head, "ci/legacy"), ok)
	}
	newer := testStatus{sha, "ci/legacy", "failure", 32, stamp(50), accountB}
	applyEach(t, pool, newer.delivery(t, seq.take()))
	head = readHead(t, pool, testRepo, sha)
	if gap, ok := head.Touched("ci/legacy"); ok || !reflect.DeepEqual(statusesOf(head, "ci/legacy"), []cievidence.Status{newer.served()}) {
		t.Errorf("a later delivery left gap %+v (%t) and statuses %+v; want cleared and %+v", gap, ok, statusesOf(head, "ci/legacy"), newer.served())
	}

	held := testStatus{sha, "ci/legacy", "success", 33, stamp(60), accountB}
	applyEach(t, pool, held.delivery(t, seq.take()))
	marker := seq.take()
	applyEach(t, pool, statusMarker(t, sha, "ci/legacy", marker))
	failure := testStatus{sha, "ci/legacy", "failure", 0, stamp(60), accountB}
	noID := failure.rest()
	noID.ID = nil
	applyEach(t, pool, repairOf(t, contracts.RepairInput{
		Kind: contracts.GithubStatusKind, Repo: testRepo, ObjectName: "ci/legacy", Need: "5", HeadSHA: sha,
		Reason: contracts.RepairBodyOmitted, Boundary: marker, BoundaryEpoch: testEpoch, ReadAt: stamp(70), Status: 200,
		Phase: contracts.RepairPhaseObject, Body: contracts.StatusListAnswerBody([]contracts.StatusListEntry{noID}),
	}, seq.take()))
	head = readHead(t, pool, testRepo, sha)
	if _, ok := head.Touched("ci/legacy"); !ok || len(statusesOf(head, "ci/legacy")) != 0 {
		t.Errorf("an answer with no id and another state at the held status's created_at, begun at the marker, = statuses %+v, touched %t; want no status served and touched",
			statusesOf(head, "ci/legacy"), ok)
	}
	// The marker dropped its status's id, and GitHub documents no order of a context's statuses
	// within one second: an early id-less answer repeating the held status at its second cannot show that
	// the marker's status is not a newer one of that second, so it keeps the marker.
	repeated := held.rest()
	repeated.ID = nil
	applyEach(t, pool, repairOf(t, contracts.RepairInput{
		Kind: contracts.GithubStatusKind, Repo: testRepo, ObjectName: "ci/legacy", Need: "5", HeadSHA: sha,
		Reason: contracts.RepairBodyOmitted, Boundary: marker, BoundaryEpoch: testEpoch, ReadAt: stamp(80), Status: 200,
		Phase: contracts.RepairPhaseObject, Body: contracts.StatusListAnswerBody([]contracts.StatusListEntry{repeated}),
	}, seq.take()))
	head = readHead(t, pool, testRepo, sha)
	if _, ok := head.Touched("ci/legacy"); !ok || len(statusesOf(head, "ci/legacy")) != 0 {
		t.Errorf("an answer with no id repeating the held status at its created_at, begun at the marker, = statuses %+v, touched %t; want the marker kept and no status served",
			statusesOf(head, "ci/legacy"), ok)
	}
	// The REST status list names each status with its id, newest first: the held status as the
	// newest of the context, read after the marker, shows the marker's status is no newer, so it
	// clears the marker.
	applyEach(t, pool, repairOf(t, contracts.RepairInput{
		Kind: contracts.GithubStatusKind, Repo: testRepo, ObjectName: "ci/legacy", Need: "5", HeadSHA: sha,
		Reason: contracts.RepairBodyOmitted, Boundary: marker, BoundaryEpoch: testEpoch, ReadAt: stamp(90), Status: 200,
		Phase: contracts.RepairPhaseObject, Body: contracts.StatusListAnswerBody([]contracts.StatusListEntry{held.rest()}),
	}, seq.take()))
	head = readHead(t, pool, testRepo, sha)
	if gap, ok := head.Touched("ci/legacy"); ok || !reflect.DeepEqual(statusesOf(head, "ci/legacy"), []cievidence.Status{held.served()}) {
		t.Errorf("control: an answer with the held status's id, begun at the marker, left gap %+v (%t) and statuses %+v; want cleared and %+v",
			gap, ok, statusesOf(head, "ci/legacy"), held.served())
	}
}

// A status answer the intake parked counts as a read of its context (plan D6, D7): RecordParkedRead
// writes the context's read_at with read_status 0, and nothing for another context.
func TestAParkedStatusAnswerIsRecordedAsAReadOfItsContext(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	var seq sequence
	sha := strings.Repeat("d", 40)
	applyEach(t, pool, testStatus{sha, "ci/x", "success", 40, stamp(10), botA}.delivery(t, seq.take()),
		testStatus{sha, "ci/z", "success", 41, stamp(10), botA}.delivery(t, seq.take()))
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	answer := &contracts.CIRepair{Repair: true, Kind: contracts.GithubStatusKind, Repo: testRepo, ObjectName: "ci/x", HeadSHA: sha,
		Reason: contracts.RepairOverdue, ReadAt: stamp(60), Phase: contracts.RepairPhaseObject}
	if err := RecordParkedRead(ctx, tx, Message{Repair: answer, PublishedAt: stamp(61)}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for context, want := range map[string]*time.Time{"ci/x": new(stamp(60)), "ci/z": nil} {
		var readAt *time.Time
		if err := pool.QueryRow(ctx, `select read_at from ci_commit_statuses where head_sha = $1 and context = $2`, sha, context).Scan(&readAt); err != nil {
			t.Fatal(err)
		}
		if (readAt == nil) != (want == nil) || readAt != nil && !readAt.Equal(*want) {
			t.Errorf("%s's read_at = %v, want %v", context, readAt, want)
		}
	}
}
