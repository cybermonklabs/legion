package cievents

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func apply(t *testing.T, pool *store.Pool, msg Message) Applied {
	t.Helper()
	applied, err := applyErr(t.Context(), pool, msg)
	if err != nil {
		t.Fatalf("apply message %d: %v", msg.StreamSeq, err)
	}
	return applied
}

func applyErr(ctx context.Context, pool *store.Pool, msg Message) (Applied, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return Applied{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	applied, err := CheckRunHandler().Apply(ctx, tx, msg)
	if err != nil {
		return Applied{}, err
	}
	return applied, tx.Commit(ctx)
}

func readHead(t *testing.T, pool *store.Pool, repo, sha string) Head {
	t.Helper()
	head, err := Read(t.Context(), pool, repo, sha)
	if err != nil {
		t.Fatalf("read %s@%s: %v", repo, sha, err)
	}
	evidence, err := ReadEvidence(t.Context(), pool, repo, sha)
	if err != nil {
		t.Fatalf("read the evidence of %s@%s: %v", repo, sha, err)
	}
	if evidence.Known != head.Known ||
		!slices.EqualFunc(evidence.Runs, head.Runs, func(a, b cievidence.CheckRun) bool { return reflect.DeepEqual(a, b) }) ||
		!slices.EqualFunc(evidence.Statuses, head.Statuses, func(a, b cievidence.Status) bool { return reflect.DeepEqual(a, b) }) {
		t.Errorf("the evidence of %s@%s is\n%+v\nand its record holds known %t, runs %+v, statuses %+v",
			repo, sha, evidence, head.Known, head.Runs, head.Statuses)
	}
	return head
}

func withStatus(status string, conclusion any, completedAt any) func(body, checkRun map[string]any) {
	return func(_, checkRun map[string]any) {
		checkRun["status"], checkRun["conclusion"], checkRun["completed_at"] = status, conclusion, completedAt
	}
}

const completedAt = "2019-05-15T15:29:41Z"

// The check_run handler stores a delivery whole: GitHub's id, repository, head, name, App id and
// slug, suite id, status, conclusion, start and completion times, URL, and the output's title and
// summary cut together to 2,000 characters (cievidence.CutOutput); with the message's publish time
// as first stored, first and last delivered and last message, and its stream position and claim.
// A reader reads it back as the head's one run, whole.
func TestACheckRunDeliveryIsStoredWhole(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	run := newTestRun(7201)
	body := recorded(t, "completed", run, func(_, checkRun map[string]any) {
		checkRun["completed_at"] = completedAt
		checkRun["output"] = map[string]any{"title": "Lint", "summary": "3 warnings", "text": strings.Repeat("t", 5000)}
	})
	applied := apply(t, pool, delivery(t, body, 12))
	if want := (Applied{Repo: testRepo, SHA: run.sha, Changed: true}); applied != want {
		t.Errorf("Applied = %+v, want %+v", applied, want)
	}

	var sent struct {
		CheckRun struct {
			Name, Status, Conclusion string
			StartedAt                time.Time `json:"started_at"`
			HTMLURL                  string    `json:"html_url"`
		} `json:"check_run"`
	}
	if err := json.Unmarshal(body, &sent); err != nil {
		t.Fatal(err)
	}
	got := mustStored(t, pool, run.id)
	completed, _ := time.Parse(time.RFC3339, completedAt)
	for _, check := range []struct {
		field     string
		got, want any
	}{
		{"repository_id", got.RepositoryID, int64(testRepoID)},
		{"repo", got.Repo, testRepo},
		{"head_sha", got.HeadSHA, run.sha},
		{"name", got.Name, sent.CheckRun.Name},
		{"app_id", got.AppID, int64(testApp)},
		{"app_slug", got.AppSlug, testAppSlug},
		{"check_suite_id", got.CheckSuiteID, run.suite},
		{"status", got.Status, "completed"},
		{"conclusion", got.Conclusion, sent.CheckRun.Conclusion},
		{"started_at", timeText(got.StartedAt), timeText(&sent.CheckRun.StartedAt)},
		{"completed_at", timeText(got.CompletedAt), timeText(&completed)},
		{"html_url", got.HTMLURL, sent.CheckRun.HTMLURL},
		{"output_title", got.OutputTitle, "Lint"},
		{"output_summary", got.OutputSummary, "3 warnings"},
		{"unresolved, body_omitted, gone", fmt.Sprint(got.Unresolved, got.BodyOmitted, got.Gone), "false false false"},
		{"first_stored_at", timeText(&got.FirstStoredAt), timeText(new(at(12)))},
		{"first_delivery_at", timeText(got.FirstDeliveryAt), timeText(new(at(12)))},
		{"last_delivery_at", timeText(got.LastDeliveryAt), timeText(new(at(12)))},
		{"last_message_at", timeText(&got.LastMessageAt), timeText(new(at(12)))},
		{"read facts", fmt.Sprintf("%v %v %v %v %v", deref(got.ReadAt), deref(got.ReadStatus), deref(got.ReadPhase), deref(got.ReadBoundary), deref(got.ReadBoundaryEpoch)), "null null null null null"},
		{"stream position", fmt.Sprint(got.StreamEpoch, got.StreamSeq), fmt.Sprint(testEpoch, 12)},
		{"delivery", got.Delivery, "delivery-12"},
	} {
		if check.got != check.want {
			t.Errorf("%s = %v, want %v", check.field, check.got, check.want)
		}
	}

	holdSuite(t, pool, run)
	head := readHead(t, pool, testRepo, run.sha)
	want := cievidence.CheckRun{
		ID: run.id, AppID: testApp, AppSlug: testAppSlug, Name: sent.CheckRun.Name, Status: cievidence.RunCompleted,
		Conclusion: cievidence.Conclusion(sent.CheckRun.Conclusion), StartedAt: sent.CheckRun.StartedAt, CompletedAt: completed,
		URL: sent.CheckRun.HTMLURL, CheckSuiteID: run.suite, Output: cievidence.Output{Title: "Lint", Summary: "3 warnings"},
		Seq: 12, Epoch: testEpoch,
	}
	if len(head.Runs) != 1 || fmt.Sprintf("%+v", head.Runs[0]) != fmt.Sprintf("%+v", want) {
		t.Errorf("the head reads runs %+v, want [%+v]", head.Runs, want)
	}
	if !head.Known || !head.Whole() || head.Generation != 12 {
		t.Errorf("the head reads known %t, whole %t, generation %d: want true, true, 12", head.Known, head.Whole(), head.Generation)
	}

	long := newTestRun(7202)
	apply(t, pool, delivery(t, recorded(t, "completed", long, func(_, checkRun map[string]any) {
		checkRun["output"] = map[string]any{"title": "Lint", "summary": strings.Repeat("é", 3000)}
	}), 13))
	cut := mustStored(t, pool, long.id)
	if n := utf8.RuneCountInString(cut.OutputTitle) + utf8.RuneCountInString(cut.OutputSummary); n != cievidence.OutputRunes ||
		cut.OutputTitle != "Lint" || cut.OutputSummary != strings.Repeat("é", cievidence.OutputRunes-4) {
		t.Errorf("a 3,000-character summary is stored as a title of %d and a summary of %d characters (%d together), want 2,000 together",
			utf8.RuneCountInString(cut.OutputTitle), utf8.RuneCountInString(cut.OutputSummary), n)
	}
}

func permutations(n int) [][]int {
	if n == 1 {
		return [][]int{{0}}
	}
	var out [][]int
	for _, rest := range permutations(n - 1) {
		for i := 0; i <= len(rest); i++ {
			order := append(append(append([]int{}, rest[:i]...), n-1), rest[i:]...)
			out = append(out, order)
		}
	}
	return out
}

// The queued, in-progress and completed deliveries of one run, in each of their 6 arrival orders,
// leave the one row the completed delivery alone leaves: the source's order (cievidence.CompareRun),
// never the order of arrival, decides.
func TestCheckRunOrderIsTheSourcesInEveryArrivalOrder(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	sameURL := func(_, checkRun map[string]any) {
		checkRun["html_url"] = "https://github.com/octo-org/octo-repo/actions/runs/1/job/2"
	}
	bodies := func(run testRun) [][]byte {
		return [][]byte{
			recorded(t, "created", run, func(b, c map[string]any) { sameURL(b, c); withStatus("queued", nil, nil)(b, c) }),
			recorded(t, "created", run, func(b, c map[string]any) { sameURL(b, c); withStatus("in_progress", nil, nil)(b, c) }),
			recorded(t, "completed", run, func(b, c map[string]any) { sameURL(b, c); withStatus("completed", "failure", completedAt)(b, c) }),
		}
	}
	reference := newTestRun(7300)
	apply(t, pool, delivery(t, bodies(reference)[2], 1))
	want := mustStored(t, pool, reference.id).state()
	for i, order := range permutations(3) {
		run := newTestRun(7301 + int64(i))
		run.suite = reference.suite
		messages := bodies(run)
		for k, index := range order {
			apply(t, pool, delivery(t, messages[index], uint64(10+k)))
		}
		if got := mustStored(t, pool, run.id).state(); got != want {
			t.Errorf("arrival order %v leaves %s, want %s", order, got, want)
		}
	}
}

// Two completed deliveries of one run that differ, in either order, leave it unresolved from the
// second message's publish time, and the head's reader names it among the gaps, touching its name
// alone.
func TestTwoDifferentCompletedDeliveriesOfOneRunLeaveItUnresolved(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	for i, conclusions := range [][2]string{{"success", "failure"}, {"failure", "success"}} {
		run := newTestRun(7401 + int64(i))
		apply(t, pool, delivery(t, recorded(t, "completed", run, withStatus("completed", conclusions[0], completedAt)), 10))
		apply(t, pool, delivery(t, recorded(t, "completed", run, withStatus("completed", conclusions[1], completedAt)), 11))
		got := mustStored(t, pool, run.id)
		if !got.Unresolved || !sameTime(got.UnresolvedAt, at(11)) {
			t.Errorf("%s then %s: unresolved %t at %s, want true at %s", conclusions[0], conclusions[1], got.Unresolved,
				timeText(got.UnresolvedAt), at(11).Format(time.RFC3339))
		}
		holdSuite(t, pool, run)
		head := readHead(t, pool, testRepo, run.sha)
		want := Gap{SuiteID: run.suite, Name: got.Name, Reason: GapUnresolved}
		if len(head.Missing) != 1 || head.Missing[0] != want || head.Whole() {
			t.Errorf("%s then %s: the head's gaps are %+v (whole %t), want [%+v]", conclusions[0], conclusions[1], head.Missing, head.Whole(), want)
		}
		if gap, ok := head.Touched(got.Name); !ok || gap != want {
			t.Errorf("the unresolved run's name is touched %t by %+v, want by %+v", ok, gap, want)
		}
		if gap, ok := head.Touched("another check"); ok {
			t.Errorf("another name is touched by %+v, want by no gap", gap)
		}
	}
}

// A repair answer is ordered as a read answer with its boundary, the stream's last sequence when
// the read began (plan D19), whichever reaches the intake first:
//
//	(a) a completed answer (boundary 10), then an in-progress delivery (sequence 12): completed stays;
//	(b) the in-progress delivery (sequence 9), then the completed answer: completed;
//	(c) a held completed failure (sequence 8), or an unresolved run, then a completed success
//	    answer (boundary 10): the answer settles it, success and not unresolved;
//	(d) a success answer (boundary 10), then a completed failure delivery (sequence 14): unresolved;
//	(e) an answer and a delivery of the same state, in either order: one row, unchanged by the
//	    second;
//	(f) a delivery published before the read (sequence 9) and applied after the answer, as a replay
//	    keeps its parked position: settled by the read.
func TestARepairAnswerAndADeliveryOfOneRunEndAsTheSourcesOrderSaysInEitherOrder(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	readTime := at(10).Add(500 * time.Millisecond)
	completedBody := func(run testRun, conclusion string) []byte {
		return recorded(t, "completed", run, withStatus("completed", conclusion, completedAt))
	}
	inProgress := func(run testRun) []byte { return recorded(t, "created", run, withStatus("in_progress", nil, nil)) }
	answer := func(run testRun, body []byte, boundary, seq uint64) Message {
		return repairOf(t, readAnswer(run, restAnswer(t, body), boundary, readTime), seq)
	}
	want := func(row string, run testRun, status, conclusion string, unresolved bool) storedRun {
		t.Helper()
		got := mustStored(t, pool, run.id)
		if got.Status != status || got.Conclusion != conclusion || got.Unresolved != unresolved {
			t.Errorf("row %s: the run is %s/%s, unresolved %t; want %s/%s, unresolved %t", row, got.Status, got.Conclusion,
				got.Unresolved, status, conclusion, unresolved)
		}
		return got
	}

	a := newTestRun(7501)
	apply(t, pool, answer(a, completedBody(a, "success"), 10, 11))
	apply(t, pool, delivery(t, inProgress(a), 12))
	if got := want("a", a, "completed", "success", false); got.ReadBoundary == nil || *got.ReadBoundary != 10 {
		t.Errorf("row a: the state's read boundary is %v, want 10", deref(got.ReadBoundary))
	}

	b := newTestRun(7502)
	apply(t, pool, delivery(t, inProgress(b), 9))
	apply(t, pool, answer(b, completedBody(b, "success"), 10, 11))
	want("b", b, "completed", "success", false)

	c := newTestRun(7503)
	apply(t, pool, delivery(t, completedBody(c, "failure"), 8))
	apply(t, pool, answer(c, completedBody(c, "success"), 10, 11))
	want("c", c, "completed", "success", false)

	c2 := newTestRun(7504)
	apply(t, pool, delivery(t, completedBody(c2, "failure"), 7))
	apply(t, pool, delivery(t, completedBody(c2, "success"), 8))
	want("c, unresolved first", c2, "completed", "failure", true)
	apply(t, pool, answer(c2, completedBody(c2, "success"), 10, 11))
	if got := want("c, unresolved first", c2, "completed", "success", false); got.UnresolvedAt != nil {
		t.Errorf("row c: the settled run keeps unresolved_at %s", timeText(got.UnresolvedAt))
	}

	d := newTestRun(7505)
	apply(t, pool, answer(d, completedBody(d, "success"), 10, 11))
	apply(t, pool, delivery(t, completedBody(d, "failure"), 14))
	if got := want("d", d, "completed", "success", true); !sameTime(got.UnresolvedAt, at(14)) {
		t.Errorf("row d: unresolved at %s, want %s", timeText(got.UnresolvedAt), at(14).Format(time.RFC3339))
	}

	for i, answerFirst := range []bool{true, false} {
		e := newTestRun(7506 + int64(i))
		first, second := answer(e, completedBody(e, "success"), 10, 11), delivery(t, completedBody(e, "success"), 14)
		if !answerFirst {
			first, second = delivery(t, completedBody(e, "success"), 9), answer(e, completedBody(e, "success"), 10, 11)
		}
		apply(t, pool, first)
		held := mustStored(t, pool, e.id)
		before := held.state()
		if applied := apply(t, pool, second); applied.Changed {
			t.Errorf("row e (answer first %t): the second message of the same state reports a change", answerFirst)
		}
		got := want("e", e, "completed", "success", false)
		if got.state() != before {
			t.Errorf("row e (answer first %t): the second message changed the run from %s to %s", answerFirst, before, got.state())
		}
		wantSeq, wantClaim := held.StreamSeq, held.Delivery
		if answerFirst {
			wantSeq, wantClaim = 14, "delivery-14"
		}
		if got.StreamSeq != wantSeq || got.Delivery != wantClaim || deref(got.ReadBoundary) != int64(10) {
			t.Errorf("row e (answer first %t): the row holds (%d, %q, boundary %v), want (%d, %q, boundary 10)",
				answerFirst, got.StreamSeq, got.Delivery, deref(got.ReadBoundary), wantSeq, wantClaim)
		}
		if !answerFirst && (!sameTime(got.ReadAt, readTime) || got.ReadStatus == nil || *got.ReadStatus != 200) {
			t.Errorf("row e: the equal answer recorded its read at %s, status %v; want %s, 200", timeText(got.ReadAt), deref(got.ReadStatus), readTime)
		}
	}

	f := newTestRun(7508)
	apply(t, pool, answer(f, completedBody(f, "success"), 10, 11))
	replayed := delivery(t, completedBody(f, "failure"), 9)
	replayed.Replayed = true
	apply(t, pool, replayed)
	want("f", f, "completed", "success", false)
}

// A payload's explicit null clears the value the record holds, and a member the payload does not
// carry leaves it (plan D4): an in-progress delivery with no output and no URL keeps the queued
// one's; a completed delivery whose output title is null clears the title and stores its summary;
// and an output of null clears both.
func TestANullOutputClearsAndAnAbsentMemberKeeps(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	run := newTestRun(7601)
	queued := recorded(t, "created", run, func(b, c map[string]any) {
		withStatus("queued", nil, nil)(b, c)
		c["output"] = map[string]any{"title": "Build", "summary": "Queued behind 3 jobs"}
	})
	apply(t, pool, delivery(t, queued, 10))
	url := mustStored(t, pool, run.id).HTMLURL
	apply(t, pool, delivery(t, recorded(t, "created", run, func(b, c map[string]any) {
		withStatus("in_progress", nil, nil)(b, c)
		delete(c, "output")
		delete(c, "html_url")
	}), 11))
	if got := mustStored(t, pool, run.id); got.Status != "in_progress" || got.OutputTitle != "Build" ||
		got.OutputSummary != "Queued behind 3 jobs" || got.HTMLURL != url {
		t.Errorf("after a delivery with no output and no URL the run is %s with output %q %q and URL %q, want in_progress keeping %q %q and %q",
			got.Status, got.OutputTitle, got.OutputSummary, got.HTMLURL, "Build", "Queued behind 3 jobs", url)
	}
	apply(t, pool, delivery(t, recorded(t, "completed", run, func(b, c map[string]any) {
		withStatus("completed", "success", completedAt)(b, c)
		c["output"] = map[string]any{"title": nil, "summary": "All 12 jobs passed"}
	}), 12))
	if got := mustStored(t, pool, run.id); got.OutputTitle != "" || got.OutputSummary != "All 12 jobs passed" {
		t.Errorf("after a null title the output is %q %q, want %q %q", got.OutputTitle, got.OutputSummary, "", "All 12 jobs passed")
	}

	cleared := newTestRun(7602)
	apply(t, pool, delivery(t, recorded(t, "created", cleared, func(b, c map[string]any) {
		withStatus("queued", nil, nil)(b, c)
		c["output"] = map[string]any{"title": "Build", "summary": "Queued"}
	}), 10))
	apply(t, pool, delivery(t, recorded(t, "created", cleared, func(b, c map[string]any) {
		withStatus("in_progress", nil, nil)(b, c)
		c["output"] = nil
	}), 11))
	if got := mustStored(t, pool, cleared.id); got.OutputTitle != "" || got.OutputSummary != "" {
		t.Errorf("after an output of null the output is %q %q, want both empty", got.OutputTitle, got.OutputSummary)
	}
}

// One head is one head however its repository is spelled: runs stored under Octo-Org/Octo-Repo and
// octo-org/octo-repo (the second from a repair answer, which names no repository id) read back
// together under either spelling, and so does a run stored under the repository's earlier name,
// matched by its repository id (plan D4).
func TestOneHeadSpelledTwoWaysIsOneHead(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	upper := newTestRun(7701)
	upper.repo = "Octo-Org/Octo-Repo"
	lower := newTestRun(7702)
	lower.sha = upper.sha
	renamed := newTestRun(7703)
	renamed.sha, renamed.repo = upper.sha, "octo-org/old-name"
	other := newTestRun(7704)

	upperApplied := apply(t, pool, delivery(t, recorded(t, "completed", upper, nil), 10))
	lowerApplied := apply(t, pool, repairOf(t, readAnswer(lower, restAnswer(t, recorded(t, "completed", lower, nil)), 10, at(11)), 11))
	apply(t, pool, delivery(t, recorded(t, "completed", renamed, nil), 12))
	apply(t, pool, delivery(t, recorded(t, "completed", other, nil), 13))
	if upperApplied.Repo != testRepo || lowerApplied.Repo != testRepo {
		t.Errorf("the two spellings apply to heads %q and %q, want both %q", upperApplied.Repo, lowerApplied.Repo, testRepo)
	}
	for _, spelling := range []string{"Octo-Org/Octo-Repo", "octo-org/octo-repo", "OCTO-ORG/OCTO-REPO"} {
		head := readHead(t, pool, spelling, upper.sha)
		var ids []int64
		for _, run := range head.Runs {
			ids = append(ids, run.ID)
		}
		if fmt.Sprint(ids) != fmt.Sprint([]int64{upper.id, lower.id, renamed.id}) {
			t.Errorf("%s@%s reads runs %v, want [%d %d %d]", spelling, upper.sha, ids, upper.id, lower.id, renamed.id)
		}
	}
}

// A NUL byte, which Postgres text refuses (SQLSTATE 22021), is stripped from every string the
// handler stores, so the run is stored and its message is never parked as poison.
func TestANulByteIsStrippedNotParked(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	run := newTestRun(7801)
	body := recorded(t, "completed", run, func(_, checkRun map[string]any) {
		checkRun["name"] = "lint\u0000er"
		checkRun["output"] = map[string]any{"title": "a\u0000", "summary": "b\u0000c"}
	})
	if _, err := applyErr(ctx, pool, delivery(t, body, 10)); err != nil {
		t.Fatalf("a delivery holding NUL bytes is refused: %v", err)
	}
	if got := mustStored(t, pool, run.id); got.Name != "linter" || got.OutputTitle != "a" || got.OutputSummary != "bc" {
		t.Errorf("stored name %q, output %q %q: want %q, %q %q", got.Name, got.OutputTitle, got.OutputSummary, "linter", "a", "bc")
	}
}

// clean cuts a string with a byte that is no UTF-8 to its valid prefix and removes U+0000; a valid
// string, U+FFFD among it, is kept.
func TestTextIsCutToItsValidPrefixAndLosesItsNulBytes(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"lint":         "lint",
		"li\x00nt\x00": "lint",
		"ab\xffcd":     "ab",
		"é\xc3":        "é",
		"ok \uFFFD ok": "ok \uFFFD ok",
		"\x00\xff\x00": "",
	} {
		if got := clean(in); got != want {
			t.Errorf("clean(%q) = %q, want %q", in, got, want)
		}
	}
}

// A marker envelope (contracts.GithubCIMarker), which stands for a delivery whose body the lane left
// out, stores the run it names as body_omitted: a run the record lacks as a row of its id and head
// alone, which the reader leaves out of the runs and names as a gap touching every name; a run the
// record holds keeps its state and is a gap of its own name. A read answer of the run clears it, and
// only one whose read began after the marker was in the stream.
func TestAMarkerEnvelopeStoresTheRunBodyOmitted(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	marker := func(body []byte, seq uint64) Message { return markerOf(t, body, seq) }

	lacking := newTestRun(7901)
	apply(t, pool, marker(recorded(t, "completed", lacking, nil), 10))
	got := mustStored(t, pool, lacking.id)
	if !got.BodyOmitted || got.HeadSHA != lacking.sha || got.Repo != testRepo || got.Status != "" || !got.FirstStoredAt.Equal(at(10)) {
		t.Errorf("a marker of a run the record lacks stores body_omitted %t, head %q, repo %q, status %q, first stored %s",
			got.BodyOmitted, got.HeadSHA, got.Repo, got.Status, got.FirstStoredAt)
	}
	head := readHead(t, pool, testRepo, lacking.sha)
	if want := (Gap{Reason: GapBodyOmitted}); !head.Known || len(head.Runs) != 0 || len(head.Missing) != 1 || head.Missing[0] != want {
		t.Errorf("the head of a marker alone reads known %t, runs %+v, gaps %+v: want known, no run, [%+v]", head.Known, head.Runs, head.Missing, want)
	}
	if _, ok := head.Touched("any check"); !ok {
		t.Error("a marker whose run's name is unknown touches no name, want every name")
	}

	held := newTestRun(7902)
	apply(t, pool, delivery(t, recorded(t, "created", held, withStatus("queued", nil, nil)), 10))
	apply(t, pool, marker(recorded(t, "completed", held, nil), 11))
	got = mustStored(t, pool, held.id)
	if !got.BodyOmitted || got.Status != "queued" {
		t.Errorf("a marker of a held run leaves it body_omitted %t, %s: want true, queued", got.BodyOmitted, got.Status)
	}
	holdSuite(t, pool, held)
	head = readHead(t, pool, testRepo, held.sha)
	if want := (Gap{SuiteID: held.suite, Name: got.Name, Reason: GapBodyOmitted}); len(head.Missing) != 1 || head.Missing[0] != want || len(head.Runs) != 1 {
		t.Errorf("the held run's head reads gaps %+v and %d runs, want [%+v] and 1", head.Missing, len(head.Runs), want)
	}

	completed := restAnswer(t, recorded(t, "completed", held, withStatus("completed", "success", completedAt)))
	apply(t, pool, repairOf(t, readAnswer(held, completed, 10, at(11)), 12))
	if got := mustStored(t, pool, held.id); !got.BodyOmitted || got.Status != "completed" {
		t.Errorf("a read begun before the marker leaves body_omitted %t (%s), want true, completed", got.BodyOmitted, got.Status)
	}
	apply(t, pool, repairOf(t, readAnswer(held, completed, 12, at(13)), 13))
	if got := mustStored(t, pool, held.id); got.BodyOmitted {
		t.Error("a read begun after the marker leaves the run body_omitted")
	}
	if head := readHead(t, pool, testRepo, held.sha); !head.Whole() {
		t.Errorf("the read run's head still reads gaps %+v", head.Missing)
	}
}

func TestAMarkerWithCheckRunSummaryRemainsBodyOmitted(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	run := newTestRun(7903)
	msg := markerOf(t, recorded(t, "completed", run, nil), 10)
	var payload map[string]any
	if err := json.Unmarshal([]byte(msg.Envelope.Payload), &payload); err != nil {
		t.Fatal(err)
	}
	payload["check_run"] = map[string]any{"name": "build", "status": "completed", "conclusion": "success"}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	msg.Envelope.Payload = string(body)
	apply(t, pool, msg)
	if got := mustStored(t, pool, run.id); !got.BodyOmitted || got.Repo != testRepo || got.HeadSHA != run.sha {
		t.Fatalf("stored marker = %+v, want body omitted with its repository and head", got)
	}
}

// A repair answer's boundary epoch, carried through the payload's JSON as an integer of
// microseconds (contracts.RepairInput.BoundaryEpoch), compares equal to the epoch the rows keep, the
// same integer: an answer of boundary 60 in the epoch a run was stored at sequence 50 settles it,
// one of boundary 40 does not, and the state's read boundary is stored in that epoch.
func TestARepairAnswersEpochThroughJSONComparesEqualToTheRows(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	for _, tc := range []struct {
		boundary   uint64
		conclusion string
		unresolved bool
	}{{60, "failure", false}, {40, "success", true}} {
		run := newTestRun(8001 + int64(tc.boundary))
		apply(t, pool, delivery(t, recorded(t, "completed", run, withStatus("completed", "success", completedAt)), 50))
		failed := restAnswer(t, recorded(t, "completed", run, withStatus("completed", "failure", completedAt)))
		apply(t, pool, repairOf(t, readAnswer(run, failed, tc.boundary, at(61)), 61))
		got := mustStored(t, pool, run.id)
		if got.Conclusion != tc.conclusion || got.Unresolved != tc.unresolved {
			t.Errorf("boundary %d: the run is %s, unresolved %t; want %s, unresolved %t", tc.boundary, got.Conclusion, got.Unresolved,
				tc.conclusion, tc.unresolved)
		}
		if got.StreamEpoch != testEpoch {
			t.Errorf("boundary %d: the row's epoch is %d, want %d", tc.boundary, got.StreamEpoch, testEpoch)
		}
		if !tc.unresolved && (got.ReadBoundaryEpoch == nil || *got.ReadBoundaryEpoch != testEpoch) {
			t.Errorf("boundary %d: the state's read boundary epoch is %v, want %d", tc.boundary, deref(got.ReadBoundaryEpoch), testEpoch)
		}
	}
}

// GitHub's 404 or 410 to a read of the run itself marks the run gone: its state stays, the read is
// recorded, and the head's reader names a gap touching every name of the run's suite. A 404 while
// minting the installation's token is a failed read, never gone. A delivery of the run, or a 200
// answer to a read of it, clears gone (plan D7).
func TestA404ReadMarksTheRunGoneUntilADeliveryOrA200Answer(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	failedRead := func(run testRun, status int, phase string, readAt time.Time, seq uint64) Message {
		in := readAnswer(run, nil, seq-1, readAt)
		in.Reason, in.Status, in.Phase = contracts.RepairReadFailed, status, phase
		return repairOf(t, in, seq)
	}
	for i, status := range []int{404, 410} {
		run := newTestRun(8101 + int64(i))
		sibling := newTestRun(8111 + int64(i))
		sibling.sha, sibling.suite = run.sha, run.suite
		apply(t, pool, delivery(t, recorded(t, "created", run, withStatus("queued", nil, nil)), 10))
		apply(t, pool, delivery(t, recorded(t, "created", sibling, func(b, c map[string]any) {
			withStatus("queued", nil, nil)(b, c)
			c["name"] = "the sibling"
		}), 11))
		before := mustStored(t, pool, run.id)
		apply(t, pool, failedRead(run, status, contracts.RepairPhaseObject, at(12), 13))
		got := mustStored(t, pool, run.id)
		if !got.Gone || got.ReadStatus == nil || int(*got.ReadStatus) != status || !sameTime(got.ReadAt, at(12)) || got.Status != before.Status {
			t.Errorf("%d: the run is gone %t, read %v at %s, %s: want gone, %d at %s, its state kept", status, got.Gone, deref(got.ReadStatus),
				timeText(got.ReadAt), got.Status, status, at(12).Format(time.RFC3339))
		}
		head := readHead(t, pool, testRepo, run.sha)
		for _, name := range []string{got.Name, "the sibling"} {
			if gap, ok := head.Touched(name); !ok || gap.Reason != GapGone {
				t.Errorf("%d: the gone run's suite's name %q is touched %t by %+v, want by a gone gap", status, name, ok, gap)
			}
		}
		apply(t, pool, delivery(t, recorded(t, "created", run, withStatus("in_progress", nil, nil)), 14))
		if got := mustStored(t, pool, run.id); got.Gone {
			t.Errorf("%d: a delivery of the gone run leaves it gone", status)
		}
	}

	token := newTestRun(8121)
	apply(t, pool, delivery(t, recorded(t, "created", token, withStatus("queued", nil, nil)), 10))
	apply(t, pool, failedRead(token, 404, contracts.RepairPhaseToken, at(12), 13))
	if got := mustStored(t, pool, token.id); got.Gone || got.ReadStatus == nil || *got.ReadStatus != 404 {
		t.Errorf("a 404 while minting the token leaves the run gone %t, read status %v: want not gone, 404", got.Gone, deref(got.ReadStatus))
	}

	answered := newTestRun(8122)
	apply(t, pool, delivery(t, recorded(t, "created", answered, withStatus("queued", nil, nil)), 10))
	apply(t, pool, failedRead(answered, 410, contracts.RepairPhaseObject, at(12), 13))
	queued := restAnswer(t, recorded(t, "created", answered, withStatus("queued", nil, nil)))
	apply(t, pool, repairOf(t, readAnswer(answered, queued, 14, at(15)), 15))
	if got := mustStored(t, pool, answered.id); got.Gone || got.ReadStatus == nil || *got.ReadStatus != 200 {
		t.Errorf("a 200 answer leaves the run gone %t, read status %v: want not gone, 200", got.Gone, deref(got.ReadStatus))
	}
}

// The build registers the check_run and check_suite handlers (effects ci_check_run and
// ci_check_suite, version 2), the workflow_run handler (ci_workflow_run, version 1), the status
// handler (ci_status, version 1), each the only handler of its kind in this package, and on
// workflow_job the record's handler (ci_workflow_job, version 1) then the job-log handler
// (ci_job_log_owed, version 1). Mutants: the status handler not registered (parked statuses are
// never replayed; fails); the job-log handler not registered (no failed job owes a read; fails).
func TestTheBuildRegistersEachCIHandler(t *testing.T) {
	t.Parallel()
	for _, want := range [][]Handler{{CheckRunHandler()}, {CheckSuiteHandler()}, {WorkflowRunHandler()}, {StatusHandler()},
		{WorkflowJobHandler(), JobLogOwedHandler()}} {
		handlers := Default().Handlers(want[0].Kind)
		same := len(handlers) == len(want)
		for i := 0; same && i < len(want); i++ {
			same = handlers[i].Effect == want[i].Effect && handlers[i].Version == want[i].Version
		}
		if !same {
			t.Errorf("the build's registry holds %+v for %s, want the handlers %+v in that order", handlers, want[0].Kind, want)
		}
	}
	if h := CheckRunHandler(); h.Kind != contracts.GithubCheckRun || h.Effect != "ci_check_run" || h.Version != 2 {
		t.Errorf("the check_run handler is kind %q, effect %q, version %d: want check_run, ci_check_run, 2", h.Kind, h.Effect, h.Version)
	}
	if h := CheckSuiteHandler(); h.Kind != contracts.GithubCheckSuite || h.Effect != "ci_check_suite" || h.Version != 2 {
		t.Errorf("the check_suite handler is kind %q, effect %q, version %d: want check_suite, ci_check_suite, 2", h.Kind, h.Effect, h.Version)
	}
	if h := WorkflowRunHandler(); h.Kind != contracts.GithubWorkflowRun || h.Effect != "ci_workflow_run" || h.Version != 1 {
		t.Errorf("the workflow_run handler is kind %q, effect %q, version %d: want workflow_run, ci_workflow_run, 1", h.Kind, h.Effect, h.Version)
	}
	if h := StatusHandler(); h.Kind != contracts.GithubStatusKind || h.Effect != "ci_status" || h.Version != 1 {
		t.Errorf("the status handler is kind %q, effect %q, version %d: want status, ci_status, 1", h.Kind, h.Effect, h.Version)
	}
	if h := WorkflowJobHandler(); h.Kind != contracts.GithubWorkflowJob || h.Effect != "ci_workflow_job" || h.Version != 1 {
		t.Errorf("the workflow_job handler is kind %q, effect %q, version %d: want workflow_job, ci_workflow_job, 1",
			h.Kind, h.Effect, h.Version)
	}
}
