package cievents

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// INFRA-6722's architect approved the status-list read of a status marker's repair on three
// conditions (dispatch://INFRA-7179/comment/f2cce799-4bb1-488c-8d80-d2cf6c6a55e6): a read the list
// cut, at a failed later page or at 10 pages, proves no absence, so each creator it did not see is
// unknown, its earlier status kept as history and not served as current; another creator's newest
// status on page 2 is found. These tests drive the repair's own reader over a stand-in of GitHub's
// status list and apply its answer as the intake does (INFRA-7179's trace of the record's gap:
// dispatch://INFRA-7179/comment/1400ceb9-3522-44d0-bf4c-24a05fc366bb).

// listed is s as one entry of a commit's status list.
func (s testStatus) listed(t *testing.T) string {
	t.Helper()
	return string(mustJSON(t, s.rest()))
}

// fullPage is a full page of the status list: first, then other contexts' statuses by A up to 100.
func fullPage(t *testing.T, sha string, firstID int64, first ...testStatus) []string {
	t.Helper()
	page := make([]string, 0, statusListPageSize)
	for _, s := range first {
		page = append(page, s.listed(t))
	}
	for id := firstID; len(page) < statusListPageSize; id-- {
		page = append(page, testStatus{sha, "ci/other", "success", id, stamp(50), botA}.listed(t))
	}
	return page
}

// readAndApplyStatusList reads context at sha with the repair's status reader over a stand-in that
// answers the list's pages, and applies its one answer, read at readAt, at seq. It answers the
// requests the read sent.
func readAndApplyStatusList(t *testing.T, pool *store.Pool, sha, context string, readAt time.Time, seq uint64, pages ...[]string) []readerRequest {
	t.Helper()
	rig := newReaderRig(t, statusPages(pages...))
	answers, err := rig.read(t, lanerepair.Object{Kind: contracts.GithubStatusKind, Repo: testRepo, HeadSHA: sha, Name: context})
	if err != nil || len(answers) != 1 {
		t.Fatalf("read the status list: %+v, %v", answers, err)
	}
	answer := answers[0]
	applyEach(t, pool, repairOf(t, contracts.RepairInput{
		Kind: contracts.GithubStatusKind, Repo: testRepo, ObjectName: context, Need: "5", HeadSHA: sha,
		Reason: contracts.RepairBodyOmitted, Boundary: seq - 1, BoundaryEpoch: testEpoch, ReadAt: readAt, Status: answer.Status,
		Phase: answer.Phase, Body: answer.Body,
	}, seq))
	return rig.requests()
}

// statusListAnswer is a repair answer of context at sha holding statuses, read at readAt, its list
// read to its end where complete.
func statusListAnswer(t *testing.T, sha, context string, statuses []testStatus, complete bool, readAt time.Time, seq uint64) Message {
	t.Helper()
	listed := make([]map[string]any, len(statuses))
	for i, s := range statuses {
		listed[i] = s.rest()
	}
	return repairOf(t, contracts.RepairInput{
		Kind: contracts.GithubStatusKind, Repo: testRepo, ObjectName: context, Need: "5", HeadSHA: sha,
		Reason: contracts.RepairBodyOmitted, Boundary: seq - 1, BoundaryEpoch: testEpoch, ReadAt: readAt, Status: 200,
		Phase: contracts.RepairPhaseObject, Body: contracts.StatusListAnswerBody(listed, complete),
	}, seq)
}

// wantCreators checks the head's current creators' statuses and its unknown creators.
func wantCreators(t *testing.T, pool *store.Pool, sha, when string, unknown []UnknownStatusCreator, current ...testStatus) {
	t.Helper()
	head := readHead(t, pool, testRepo, sha)
	want := []cievidence.Status{}
	for _, s := range current {
		want = append(want, s.served())
	}
	got := head.StatusesByCreator
	if got == nil {
		got = []cievidence.Status{}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s: the creators' current statuses = %+v, want %+v", when, got, want)
	}
	gotUnknown := head.UnknownStatusCreators
	if gotUnknown == nil {
		gotUnknown = []UnknownStatusCreator{}
	}
	if unknown == nil {
		unknown = []UnknownStatusCreator{}
	}
	if !reflect.DeepEqual(gotUnknown, unknown) {
		t.Errorf("%s: the unknown creators = %+v, want %+v", when, gotUnknown, unknown)
	}
}

// heldCreatorStatus is the status id and state the record keeps for creator of context at sha.
func heldCreatorStatus(t *testing.T, pool *store.Pool, sha, context string, creator int64) (int64, string) {
	t.Helper()
	var id int64
	var state string
	if err := pool.QueryRow(t.Context(), `select status_id, state from ci_commit_status_by_creator
		where lower(repo) = lower($1) and head_sha = $2 and context = $3 and creator_id = $4`, testRepo, sha, context, creator).
		Scan(&id, &state); err != nil {
		t.Fatalf("read creator %d's kept status of %s: %v", creator, context, err)
	}
	return id, state
}

var unknownB = UnknownStatusCreator{Context: "ci/marked", CreatorID: accountB.id, CreatorLogin: accountB.login}

// Another creator's newest status of the context on page 2 is found, and served as that creator's
// current status: B's held success is replaced by its newer failure listed on page 2, and A's by
// its newer pending on page 1. Mutant: the read stops after page 1 (B unknown, its newer failure
// lost; fails).
func TestStatusListPageTwoCreatorIsFound(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	sha := strings.Repeat("1", 40)
	heldA := testStatus{sha, "ci/marked", "success", 31, stamp(105), botA}
	heldB := testStatus{sha, "ci/marked", "success", 30, stamp(100), accountB}
	applyEach(t, pool, heldB.delivery(t, seq.take()), heldA.delivery(t, seq.take()))
	newerA := testStatus{sha, "ci/marked", "pending", 400, stamp(200), botA}
	newerB := testStatus{sha, "ci/marked", "failure", 35, stamp(150), accountB}
	first := fullPage(t, sha, 399, newerA)
	second := []string{newerB.listed(t), heldB.listed(t)}
	sent := readAndApplyStatusList(t, pool, sha, "ci/marked", stamp(300), seq.take(), first, second)
	if len(sent) != 2 {
		t.Errorf("the read sent %d requests, want the list's two pages", len(sent))
	}
	wantCreators(t, pool, sha, "after a list whose page 2 holds B's newest status", nil, newerA, newerB)
}

// A read whose second page failed proves no absence: B, which it did not see, is unknown, its earlier
// success kept as history and not served as current, and the read writes no row saying B has no
// status; A, which it saw, is current. A newer delivery of B makes B current again. A delivery of B
// published after an incomplete read began keeps B current when that read's answer comes later.
// Mutants: the answer's completeness ignored (B's earlier success served as current; fails); the
// unknown mark ignored by the record's read (fails); a newer status of B leaving the mark (fails).
func TestStatusListFailedPageLeavesCreatorUnknown(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	sha := strings.Repeat("2", 40)
	heldA := testStatus{sha, "ci/marked", "success", 31, stamp(105), botA}
	heldB := testStatus{sha, "ci/marked", "success", 30, stamp(100), accountB}
	applyEach(t, pool, heldB.delivery(t, seq.take()), heldA.delivery(t, seq.take()))
	newerA := testStatus{sha, "ci/marked", "pending", 400, stamp(200), botA}
	readAndApplyStatusList(t, pool, sha, "ci/marked", stamp(300), seq.take(), fullPage(t, sha, 399, newerA), nil)
	wantCreators(t, pool, sha, "after a list whose page 2 failed", []UnknownStatusCreator{unknownB}, newerA)
	if id, state := heldCreatorStatus(t, pool, sha, "ci/marked", accountB.id); id != heldB.id || state != heldB.state {
		t.Errorf("B's kept status = %d %s, want its earlier %d %s kept as history", id, state, heldB.id, heldB.state)
	}
	newestB := testStatus{sha, "ci/marked", "failure", 50, stamp(310), accountB}
	applyEach(t, pool, newestB.delivery(t, seq.take()))
	wantCreators(t, pool, sha, "after a newer delivery of B", nil, newerA, newestB)

	later := strings.Repeat("3", 40)
	laterA := testStatus{later, "ci/marked", "success", 61, stamp(105), botA}
	laterB := testStatus{later, "ci/marked", "success", 60, stamp(100), accountB}
	applyEach(t, pool, laterA.delivery(t, seq.take()))
	readBegan := at(seq.next) // before B's delivery below is published
	applyEach(t, pool, laterB.delivery(t, seq.take()))
	applyEach(t, pool, statusListAnswer(t, later, "ci/marked", []testStatus{laterA}, false, readBegan, seq.take()))
	wantCreators(t, pool, later, "after an incomplete read begun before B's delivery", nil, laterA, laterB)
}

// A list cut at 10 pages proves no absence: the read sends 10 requests and stops, so B, whose status
// is on page 11, is unknown; a later complete read listing B makes B current again. Mutant: the
// bound raised to 11 pages (the read reaches B and serves it as current; fails).
func TestStatusListTenPageCutoffLeavesCreatorUnknown(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	sha := strings.Repeat("4", 40)
	heldA := testStatus{sha, "ci/marked", "success", 31, stamp(105), botA}
	heldB := testStatus{sha, "ci/marked", "success", 30, stamp(100), accountB}
	applyEach(t, pool, heldB.delivery(t, seq.take()), heldA.delivery(t, seq.take()))
	newerA := testStatus{sha, "ci/marked", "pending", 5000, stamp(200), botA}
	pages := [][]string{fullPage(t, sha, 4999, newerA)}
	for next := int64(4899); len(pages) < statusListMaxPages; next -= statusListPageSize {
		pages = append(pages, fullPage(t, sha, next))
	}
	pages = append(pages, []string{heldB.listed(t)})
	sent := readAndApplyStatusList(t, pool, sha, "ci/marked", stamp(300), seq.take(), pages...)
	if len(sent) != statusListMaxPages {
		t.Errorf("the read sent %d requests, want %d, the bound", len(sent), statusListMaxPages)
	}
	wantCreators(t, pool, sha, "after a list cut at 10 pages", []UnknownStatusCreator{unknownB}, newerA)
	applyEach(t, pool, statusListAnswer(t, sha, "ci/marked", []testStatus{newerA, heldB}, true, stamp(400), seq.take()))
	wantCreators(t, pool, sha, "after a complete read listing B", nil, newerA, heldB)
}
