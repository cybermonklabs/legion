package cievents

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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

// A status context that nothing newer than the greatest gap_to of the recorded lane gaps proves
// reads as an incomplete read at an open pull request's current head and at a merge-group head (a
// merge_group workflow run stored in the last 30 days), and not at a former head, a merged head, or
// a head whose merge-group run is older than 30 days. A newer status that GitHub made after the
// gap ends it at both, and so does an answer of a read begun after the gap that holds the status
// with its id; one that holds a status with no id ends it at the open head alone; no message of
// another context does. The first status of a context that arrives after the gap is held too where GitHub made
// it before the gap's end. No other message ends it: each
// subtest names one, sees the context stay held, then ends the hold, which a read begun before the
// gap that arrives last does not bring back. Mutants: the gap rule removed; the rule kept to open
// pull requests' current heads (the merge-group head's context is not touched); the greatest gap_to
// read as the last row's (fails at the second gap row); any message of the context ends the hold.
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
		applyEach(t, pool, testStatus{heads[name], "ci/x", "success", int64(500 + i), stamp(210), botA}.delivery(t, seq.take()))
		if gap, ok := readHead(t, pool, testRepo, heads[name]).Touched("ci/x"); ok {
			t.Errorf("%s head: ci/x after a newer status is still touched by %+v", name, gap)
		}
		applyEach(t, pool, testStatus{heads[name], "ci/late", "success", int64(520 + i), stamp(190), botA}.delivery(t, seq.take()))
		if gap, ok := readHead(t, pool, testRepo, heads[name]).Touched("ci/late"); !ok || gap.Reason != GapStatusBeforeLaneGap {
			t.Errorf("%s head: the first status of ci/late came after the gap and GitHub made it before the gap's end: touched %t by %+v, want it held", name, ok, gap)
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
	ahead := func(s testStatus) testStatus {
		s.created = stamp(325)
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
				s.id, s.created = s.id+1, stamp(201)
				return s.delivery(t, seq)
			},
		},
		{
			name: "a newer status that GitHub made before the gap's end, at a merge-group head", head: "merge group", before: deliver, afterSeq: 320, proofSeq: 331,
			after: func(t *testing.T, s testStatus, seq uint64) Message { return newer(s).delivery(t, seq) },
			proof: func(t *testing.T, s testStatus, seq uint64) Message { return answer(330)(t, newer(s), seq) },
		},
		{
			name: "a newer status that GitHub made before the gap's end", head: "open current", before: deliver, afterSeq: 320, proofSeq: 331,
			after: func(t *testing.T, s testStatus, seq uint64) Message { return newer(s).delivery(t, seq) },
			proof: func(t *testing.T, s testStatus, seq uint64) Message { return answerWithNoID(t, newer(s), seq) },
		},
		{
			name: "a status delivered before the gap that GitHub's clock puts after it", head: "open current", afterSeq: 320, proofSeq: 331,
			before: func(t *testing.T, s testStatus, seq uint64) Message { return ahead(s).delivery(t, seq) },
			after:  func(t *testing.T, s testStatus, seq uint64) Message { return ahead(s).delivery(t, seq) },
			proof:  func(t *testing.T, s testStatus, seq uint64) Message { return answer(330)(t, ahead(s), seq) },
		},
		{
			name: "a status delivered before the gap that GitHub's clock puts after it, at a merge-group head", head: "merge group", afterSeq: 320, proofSeq: 331,
			before: func(t *testing.T, s testStatus, seq uint64) Message { return ahead(s).delivery(t, seq) },
			after:  func(t *testing.T, s testStatus, seq uint64) Message { return ahead(s).delivery(t, seq) },
			proof:  func(t *testing.T, s testStatus, seq uint64) Message { return answer(330)(t, ahead(s), seq) },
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

// A status marker is an incomplete read of its context (plan D5): a marker of ci/legacy stores the
// context body_omitted with no status, and Touched("ci/legacy") names the marker's gap; a held
// success of a context is kept in the record under a later marker, for the repair to compare with,
// but Read serves no status of it while the marker's gap stands (Verification v19 c-one-writer (5)),
// nor after an answer with no status of the context or a failed answer; another context is
// untouched; a later delivery, or an answer begun after the marker that holds the context's status,
// clears the mark. GitHub's GraphQL read of one context gives no status id: such an answer at the
// held status's created_at, begun at the marker, is the newer read and keeps the held id (plan §5).
// Mutants: the marker dropped (the context reads whole; fails); an answer with no id ordered by id
// (the held success stays; fails); the held status served under its marker (fails).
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
	want := failure.served()
	want.ID = held.id
	head = readHead(t, pool, testRepo, sha)
	if gap, ok := head.Touched("ci/legacy"); ok || !reflect.DeepEqual(statusesOf(head, "ci/legacy"), []cievidence.Status{want}) {
		t.Errorf("an answer with no id at the held status's created_at, begun at the marker, left gap %+v (%t) and statuses %+v; want cleared and %+v",
			gap, ok, statusesOf(head, "ci/legacy"), want)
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
