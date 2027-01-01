//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func nearCopyChecksOf(t *testing.T, handler http.Handler, query url.Values) model.NearCopyChecksPage {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/near-copy-checks?"+query.Encode(), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("near-copy checks %v: status=%d body=%s", query, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[model.NearCopyChecksPage](t, response)
}

func nearCopyCheckOf(t *testing.T, handler http.Handler, id string) model.NearCopyCheck {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/near-copy-checks/"+id, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("near-copy check %s: status=%d body=%s", id, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[model.NearCopyCheck](t, response)
}

func TestNearCopyChecksRecordEveryAnswerOfTheGate(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewDuplicateTestHandler(t)
	apitest.CreateDuplicateTestProject(t, handler, "TEST")
	title := "Astrolabe calibration drifts after a reseat"

	first := apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": title, "spec": apitest.DuplicateSpecAstrolabe,
	}))
	apitest.RequireDuplicateRefusal(t, apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": title, "spec": apitest.DuplicateSpecAstrolabe,
	}))
	forced := apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": title, "spec": apitest.DuplicateSpecAstrolabe, "force": true,
	}))
	plain := apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Orchard pickers cannot log a crate", "spec": apitest.DuplicateSpecHarvest,
	}))

	page := nearCopyChecksOf(t, handler, url.Values{"project": {"TEST"}})
	if page.Project != "TEST" || page.NextAfter != nil {
		t.Fatalf("page project = %q, next_after = %v", page.Project, page.NextAfter)
	}
	type want struct {
		outcome string
		issue   string
		force   bool
	}
	var got []want
	for _, check := range page.Checks {
		issue := ""
		if check.Issue != nil {
			issue = *check.Issue
		}
		got = append(got, want{check.Outcome, issue, check.Force})
	}
	expected := []want{
		{graphkit.NearCopyPassedForTest, first.Key, false},
		{graphkit.NearCopyRefusedForTest, "", false},
		{graphkit.NearCopyForcedForTest, forced.Key, true},
		{graphkit.NearCopyPassedForTest, plain.Key, false},
	}
	if len(got) != len(expected) {
		t.Fatalf("rows = %+v, want %+v", got, expected)
	}
	for index := range expected {
		if got[index] != expected[index] {
			t.Fatalf("row %d = %+v, want %+v (all rows %+v)", index, got[index], expected[index], got)
		}
	}
	for index, check := range page.Checks {
		if check.ReadMS == nil || *check.ReadMS < 0 || core.DerefForTest(check.ReadStage) != graphkit.NearCopyStageScoreForTest {
			t.Fatalf("row %d holds read_ms set %t, read_stage %q, want a read time and %q",
				index, check.ReadMS != nil, core.DerefForTest(check.ReadStage), graphkit.NearCopyStageScoreForTest)
		}
	}

	refused := page.Checks[1]
	if refused.Spec != nil || refused.Title != title {
		t.Fatalf("refused row on the page = title %q, spec %v, want its title and no spec", refused.Title, refused.Spec)
	}
	if refused.SpecSHA256 != apitest.Sha256Hex(apitest.DuplicateSpecAstrolabe) || refused.Reason != nil || refused.Parent != nil {
		t.Fatalf("refused row = %+v", refused)
	}
	if one := nearCopyCheckOf(t, handler, refused.ID); one.Spec == nil || *one.Spec != apitest.DuplicateSpecAstrolabe ||
		one.ID != refused.ID || one.Outcome != graphkit.NearCopyRefusedForTest || one.ReadMS == nil ||
		*one.ReadMS != *refused.ReadMS || core.DerefForTest(one.ReadStage) != graphkit.NearCopyStageScoreForTest {
		t.Fatalf("refused row read by id = %+v, want it with the spec it refused and the page's read time and step", one)
	}
	if one := nearCopyCheckOf(t, handler, page.Checks[3].ID); one.Spec != nil || one.Issue == nil || *one.Issue != plain.Key {
		t.Fatalf("passed row read by id = %+v, want %s and no spec, which its issue holds", one, plain.Key)
	}
	if len(refused.Candidates) != 1 || refused.Candidates[0].Key != first.Key ||
		refused.Candidates[0].Title != title || refused.Candidates[0].Score < refused.RefuseScore {
		t.Fatalf("refused row's candidates = %+v, want %s at or above %v", refused.Candidates, first.Key, refused.RefuseScore)
	}
	if refused.RefuseScore != graphkit.DuplicateRefuseScoreForTest || refused.NudgeScore != graphkit.DuplicateNudgeScoreForTest {
		t.Fatalf("refused row's bars = %v and %v", refused.RefuseScore, refused.NudgeScore)
	}
	if refused.ActorKind == "" || refused.ActorID == "" {
		t.Fatalf("refused row names no actor: %+v", refused)
	}
	forcedRow := page.Checks[2]
	if forcedRow.Spec != nil || forcedRow.SpecSHA256 != apitest.Sha256Hex(apitest.DuplicateSpecAstrolabe) ||
		len(forcedRow.Candidates) == 0 || forcedRow.Candidates[0].Key != first.Key {
		t.Fatalf("forced row = %+v, want no spec and the issue it went past", forcedRow)
	}
	if plainRow := page.Checks[3]; len(plainRow.Candidates) != 0 || plainRow.Spec != nil {
		t.Fatalf("passed row of a text sharing nothing = %+v", plainRow)
	}
}

func TestNearCopyChecksRecordANudge(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewDuplicateTestHandler(t)
	fixture := apitest.NewDuplicateVocabulary(t, handler, "NUDGE", (graphkit.DuplicateNudgeScoreForTest+graphkit.DuplicateRefuseScoreForTest)/2)

	nudged := apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": fixture.Project, "title": fixture.Title, "spec": fixture.Spec,
	}))
	page := nearCopyChecksOf(t, handler, url.Values{"project": {fixture.Project}})
	if len(page.Checks) == 0 {
		t.Fatalf("project %s holds no near-copy check rows, want the nudged create's last", fixture.Project)
	}
	last := page.Checks[len(page.Checks)-1]
	if last.Outcome != graphkit.NearCopyNudgedForTest || last.Issue == nil || *last.Issue != nudged.Key {
		t.Fatalf("last row = %+v, want %s nudged", last, nudged.Key)
	}
	if len(last.Candidates) == 0 || last.Candidates[0].Key != fixture.Candidate.Key ||
		last.Candidates[0].Score < graphkit.DuplicateNudgeScoreForTest || last.Candidates[0].Score >= graphkit.DuplicateRefuseScoreForTest {
		t.Fatalf("nudged row's candidates = %+v, want %s between the bars", last.Candidates, fixture.Candidate.Key)
	}
}

func TestNearCopyChecksRecordACheckNotMadeAndNoneForAnExternalCreate(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(apitest.FakeClockEpoch)
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: fake})
	apitest.CreateDuplicateTestProject(t, handler, "TEST")
	apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Astrolabe calibration drifts after a reseat",
		"spec": apitest.DuplicateSpecAstrolabe,
	}))
	apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{
		"external": "owner/repo#41", "project": "TEST", "title": "Astrolabe calibration drifts after a reseat",
		"spec": apitest.DuplicateSpecAstrolabe,
	}))

	const bound = 200 * time.Millisecond
	(*api.ServerDuplicateBoundForTest(served)) = bound
	standIn := apitest.GateBoundStandIn{Began: make(chan context.Context, 1)}
	(*api.ServerBeforeDuplicateReadForTest(served)) = standIn.Read
	deadline := fake.Now().Add(bound)
	answered := apitest.CreateIssueOnTheSide(t, handler, map[string]any{
		"project": "TEST", "title": "Astrolabe calibration drifts after a reseat",
		"spec": apitest.DuplicateSpecAstrolabe, "force": true,
	})
	testwait.Receive(t, "the forced create's gate read to begin", standIn.Began)
	fake.AwaitArmedAt(t, "the forced create's gate bound", deadline)
	fake.Set(deadline)
	unchecked := apitest.RequireCreatedIssue(t, testwait.Receive(t, "the forced create to answer unchecked", answered))

	page := nearCopyChecksOf(t, handler, url.Values{"project": {"TEST"}})
	if len(page.Checks) != 2 {
		t.Fatalf("rows = %+v, want the first create's and the unchecked one's, none for the external create", page.Checks)
	}
	row := page.Checks[1]
	if row.Outcome != graphkit.NearCopyNotMadeForTest || row.Reason == nil || *row.Reason != graphkit.NearCopyNotMadeBoundForTest ||
		!row.Force || row.Issue == nil || *row.Issue != unchecked.Key || len(row.Candidates) != 0 {
		t.Fatalf("unchecked row = %+v", row)
	}
	if readMS, stage := row.ReadMS, core.DerefForTest(row.ReadStage); readMS == nil || *readMS != int(bound.Milliseconds()) ||
		stage != graphkit.NearCopyStageConnectForTest {
		t.Fatalf("unchecked row = %+v, want read_stage %q and read_ms %d", row, graphkit.NearCopyStageConnectForTest, bound.Milliseconds())
	}
}

func gateTermReadWaiting(t *testing.T, ctx context.Context, database *store.Store) int {
	t.Helper()
	var pid int
	err := database.Pool.QueryRow(ctx, `
		select l.pid from pg_locks l join pg_stat_activity a on a.pid = l.pid
		 where not l.granted and l.relation = 'search_items'::regclass
		   and l.database = (select oid from pg_database where datname = current_database())
		   and a.query <> '' and starts_with($1::text, a.query)
		 limit 1`, searchkit.RelatedTermSetSQLForTest).Scan(&pid)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0
	}
	if err != nil {
		t.Fatalf("read the waiters on search_items: %v", err)
	}
	return pid
}

func TestNearCopyChecksRecordTheStepAReadWaitedAt(t *testing.T) {
	t.Parallel()
	trace := &apitest.StatementTrace{}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Clock: clocktest.Held(), DuplicateBound: apitest.NearCopyVerdictBound(t), Tracer: trace,
	})
	apitest.CreateDuplicateTestProject(t, handler, "STEP")
	apitest.DrainSearchItems(t, context.Background(), database)
	lockTx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the lock transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = lockTx.Rollback(context.Background()) })
	if _, err := lockTx.Exec(context.Background(), "lock table search_items in access exclusive mode"); err != nil {
		t.Fatalf("lock search_items: %v", err)
	}
	mark := len(trace.Recorded())
	answered := apitest.CreateIssueOnTheSide(t, handler, map[string]any{
		"project": "STEP", "title": "Astrolabe calibration drifts after a reseat", "spec": apitest.DuplicateSpecAstrolabe,
	})
	ctx := testwait.Context(t)
	reader := testwait.Until(t, "the gate's term count to wait for search_items", func() (int, bool) {
		pid := gateTermReadWaiting(t, ctx, database)
		return pid, pid != 0
	})
	var cancelled bool
	if err := database.Pool.QueryRow(ctx, `select pg_cancel_backend($1)`, reader).Scan(&cancelled); err != nil || !cancelled {
		t.Fatalf("cancel the gate's term count on backend %d: cancelled %t, %v", reader, cancelled, err)
	}
	testwait.Until(t, "the cancelled term count to end", func() (string, bool) {
		ended := slices.ContainsFunc(trace.Recorded()[mark:], func(event apitest.StatementTraceEvent) bool {
			return event.Ended && event.Err != nil && int(event.Pid) == reader && event.Sql == searchkit.RelatedTermSetSQLForTest
		})
		return fmt.Sprintf("the term count on backend %d has ended with an error: %t", reader, ended), ended
	})
	if err := lockTx.Rollback(context.Background()); err != nil {
		t.Fatalf("release search_items: %v", err)
	}
	created := apitest.RequireCreatedIssue(t, testwait.Receive(t, "the create's answer", answered))

	page := nearCopyChecksOf(t, handler, url.Values{"project": {"STEP"}})
	if len(page.Checks) != 1 {
		t.Fatalf("rows = %+v, want the one create's", page.Checks)
	}
	row := page.Checks[0]
	if row.Outcome != graphkit.NearCopyNotMadeForTest || core.DerefForTest(row.Reason) != graphkit.NearCopyNotMadeBoundForTest || core.DerefForTest(row.Issue) != created.Key ||
		core.DerefForTest(row.ReadStage) != graphkit.NearCopyStageTermsForTest || row.ReadMS == nil {
		t.Fatalf("row = %+v (reason %q, read_stage %q, read_ms set %t), want %s not made, bound, at %q with a read time",
			row, core.DerefForTest(row.Reason), core.DerefForTest(row.ReadStage), row.ReadMS != nil, created.Key, graphkit.NearCopyStageTermsForTest)
	}
}

func createWaitsForNearCopyChecks(t *testing.T, ctx context.Context, database *store.Store) bool {
	t.Helper()
	var waiting bool
	if err := database.Pool.QueryRow(ctx, `
		select exists (
		  select 1 from pg_locks l
		   where not l.granted and l.relation = 'near_copy_checks'::regclass
		     and l.database = (select oid from pg_database where datname = current_database())
		     and exists (select 1 from pg_locks i
		                  where i.pid = l.pid and i.granted and i.relation = 'issues'::regclass))`,
	).Scan(&waiting); err != nil {
		t.Fatalf("read the waiters on near_copy_checks: %v", err)
	}
	return waiting
}

// If this test fails because it is brittle, delete it.
func TestNearCopyChecksARefusalThatCannotBeRecordedRefusesNothing(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(apitest.FakeClockEpoch)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: fake, DuplicateBound: apitest.NearCopyVerdictBound(t)})
	apitest.CreateDuplicateTestProject(t, handler, "TEST")
	title := "Astrolabe calibration drifts after a reseat"
	first := apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": title, "spec": apitest.DuplicateSpecAstrolabe,
	}))

	lockTx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the lock transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = lockTx.Rollback(context.Background()) })
	if _, err := lockTx.Exec(context.Background(), "lock table near_copy_checks in access exclusive mode"); err != nil {
		t.Fatalf("lock near_copy_checks: %v", err)
	}
	answered := apitest.CreateIssueOnTheSide(t, handler, map[string]any{
		"project": "TEST", "title": title, "spec": apitest.DuplicateSpecAstrolabe,
	})
	firstWrite := awaitNearCopyInsert(t, database)
	end := fake.Now().Add(graphkit.NearCopyRecordTimeoutForTest)
	fake.AwaitArmedAt(t, "the refusal record's bound", end)
	fake.Set(end)
	awaitNearCopyInsertCancelled(t, database, firstWrite)
	ctx := testwait.Context(t)
	testwait.Until(t, "the create's transaction to wait for near_copy_checks", func() (bool, bool) {
		waiting := createWaitsForNearCopyChecks(t, ctx, database)
		return waiting, waiting
	})
	if err := lockTx.Rollback(context.Background()); err != nil {
		t.Fatalf("release near_copy_checks: %v", err)
	}
	response := testwait.Receive(t, "the create's answer once near_copy_checks is released", answered)

	created := apitest.RequireCreatedIssue(t, response)
	suggestions := testserver.CreatedSuggestions(t, response)
	if suggestions.NearCopyCheck != graphkit.NearCopyCheckUnrecordedForTest(model.DuplicateCandidate{Key: first.Key, Title: title}) {
		t.Fatalf("create %s's near_copy_check = %q, want the unrecorded refusal of %s", created.Key,
			suggestions.NearCopyCheck, first.Key)
	}
	if suggestions.LikelyDuplicate != nil || len(suggestions.TitleMatches) != 0 {
		t.Fatalf("an unchecked create named issues as a nudge or a force: %#v %#v",
			suggestions.LikelyDuplicate, suggestions.TitleMatches)
	}
	if _, ok := apitest.RawCreatedPayload(t, handler, created.Key)["forced"]; ok {
		t.Fatalf("an unforced create carries a forced record")
	}
	var rows []model.NearCopyCheck
	for _, row := range nearCopyChecksOf(t, handler, url.Values{"project": {"TEST"}}).Checks {
		if row.Outcome == graphkit.NearCopyRefusedForTest {
			t.Fatalf("a refused row was written for a create that went in: %+v", row)
		}
		if row.Issue != nil && *row.Issue == created.Key {
			rows = append(rows, row)
		}
	}
	if len(rows) != 1 || rows[0].Outcome != graphkit.NearCopyNotMadeForTest || rows[0].Reason == nil ||
		*rows[0].Reason != graphkit.NearCopyNotMadeUnrecordedForTest || len(rows[0].Candidates) == 0 ||
		rows[0].Candidates[0].Key != first.Key {
		t.Fatalf("rows of %s = %+v, want one, not made and unrecorded, naming %s", created.Key, rows, first.Key)
	}
}

func TestNearCopyChecksARefusalRowTheServerCannotConfirmGivesWayToTheCreate(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.NearCopyVerdictOptions(t))
	apitest.CreateDuplicateTestProject(t, handler, "TEST")
	title := "Astrolabe calibration drifts after a reseat"
	first := apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": title, "spec": apitest.DuplicateSpecAstrolabe,
	}))

	const id = "6f1e2d3c-4b5a-4978-8a1b-2c3d4e5f6a7b"
	putUnseenRefusal(t, database, id, title)
	(*api.ServerNearCopyRowIDForTest(served)) = func() string { return id }

	created := apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": title, "spec": apitest.DuplicateSpecAstrolabe,
	}))

	var rows []model.NearCopyCheck
	for _, row := range nearCopyChecksOf(t, handler, url.Values{"project": {"TEST"}}).Checks {
		if row.Outcome == graphkit.NearCopyRefusedForTest {
			t.Fatalf("a refused row stands beside the create it did not stop: %+v", row)
		}
		if row.ID == id {
			rows = append(rows, row)
		}
	}
	if len(rows) != 1 {
		t.Fatalf("rows under %s = %+v, want the one create row that replaced the refusal", id, rows)
	}
	row := rows[0]
	if row.Outcome != graphkit.NearCopyNotMadeForTest || row.Reason == nil || *row.Reason != graphkit.NearCopyNotMadeUnrecordedForTest ||
		row.Issue == nil || *row.Issue != created.Key || row.Spec != nil {
		t.Fatalf("row under %s = %+v, want %s not made, unrecorded, with no spec", id, row, created.Key)
	}
	if len(row.Candidates) == 0 || row.Candidates[0].Key != first.Key {
		t.Fatalf("row under %s names candidates %+v, want %s, the issue the refusal named", id, row.Candidates, first.Key)
	}
}

func putUnseenRefusal(t *testing.T, database *store.Store, id, title string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into near_copy_checks
			(id, project_key, actor_kind, actor_id, outcome, force, title, spec, spec_sha256,
			 candidates, refuse_score, nudge_score)
		values ($1::uuid, 'TEST', 'user', 'alice', 'refused', false, $2, $3, $4, '[]', $5, $6)`,
		id, title, apitest.DuplicateSpecAstrolabe, apitest.Sha256Hex(apitest.DuplicateSpecAstrolabe),
		graphkit.DuplicateRefuseScoreForTest, graphkit.DuplicateNudgeScoreForTest); err != nil {
		t.Fatalf("put the unseen refusal's row in place: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		create function near_copy_checks_lose_refusal() returns trigger language plpgsql as $$
		begin raise exception 'the refusal''s answer was lost'; end $$;
		create trigger near_copy_checks_lose_refusal before insert on near_copy_checks
		  for each row when (new.outcome = 'refused') execute function near_copy_checks_lose_refusal()
	`); err != nil {
		t.Fatalf("make the refusal's write err: %v", err)
	}
}

func TestNearCopyChecksACreateWhoseRowCannotReplaceTheRefusalIsNotAdmitted(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.NearCopyVerdictOptions(t))
	apitest.CreateDuplicateTestProject(t, handler, "TEST")
	title := "Astrolabe calibration drifts after a reseat"
	apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": title, "spec": apitest.DuplicateSpecAstrolabe,
	}))

	const id = "7a2b3c4d-5e6f-4a1b-9c2d-3e4f5a6b7c8d"
	putUnseenRefusal(t, database, id, title)
	if _, err := database.Pool.Exec(t.Context(), `
		create function near_copy_checks_keep_refusal() returns trigger language plpgsql as $$
		begin raise exception 'the refused row cannot be replaced'; end $$;
		create trigger near_copy_checks_keep_refusal before update on near_copy_checks
		  for each row execute function near_copy_checks_keep_refusal()
	`); err != nil {
		t.Fatalf("make the refused row's replacement fail: %v", err)
	}
	(*api.ServerNearCopyRowIDForTest(served)) = func() string { return id }

	response := apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": title, "spec": apitest.DuplicateSpecAstrolabe,
	})
	if response.Code == http.StatusCreated || response.Code == http.StatusConflict {
		t.Fatalf("create whose row could not replace the refusal: status=%d body=%s, want an error",
			response.Code, response.Body.String())
	}
	var issues int
	var outcome string
	var issue *string
	if err := database.Pool.QueryRow(t.Context(), `
		select (select count(*) from issues where project_key = 'TEST'), outcome, issue_key
		  from near_copy_checks where id = $1::uuid
	`, id).Scan(&issues, &outcome, &issue); err != nil {
		t.Fatalf("read TEST's issue count and the row under %s: %v", id, err)
	}
	if issues != 1 {
		t.Fatalf("TEST holds %d issues, want only the first: the create was admitted", issues)
	}
	if outcome != graphkit.NearCopyRefusedForTest || issue != nil {
		t.Fatalf("row under %s = %s naming %v, want the refusal, naming no issue", id, outcome, issue)
	}
}

// If this test fails because it is brittle, delete it.
func TestNearCopyChecksPagesAndRefusesBadQueries(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held(), DuplicateBound: apitest.NearCopyVerdictBound(t)})
	apitest.CreateDuplicateTestProject(t, handler, "TEST")
	apitest.CreateDuplicateTestProject(t, handler, "OTHER")
	for _, title := range []string{"Astrolabe drifts", "Weighbridge loses power", "Orchard crates pile up"} {
		apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{"project": "TEST", "title": title}))
	}
	apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{"project": "OTHER", "title": "Gnomon reseated"}))

	all := nearCopyChecksOf(t, handler, url.Values{"project": {"TEST"}})
	if len(all.Checks) != 3 {
		t.Fatalf("TEST rows = %d, want 3", len(all.Checks))
	}
	first := nearCopyChecksOf(t, handler, url.Values{"project": {"TEST"}, "limit": {"2"}})
	if len(first.Checks) != 2 || first.NextAfter == nil || *first.NextAfter != all.Checks[1].ID {
		t.Fatalf("first page = %+v", first)
	}
	second := nearCopyChecksOf(t, handler, url.Values{"project": {"TEST"}, "limit": {"2"}, "after": {*first.NextAfter}})
	if len(second.Checks) != 1 || second.Checks[0].ID != all.Checks[2].ID || second.NextAfter != nil {
		t.Fatalf("second page = %+v", second)
	}
	after := testserver.DatabaseNow(t, database.Pool).Add(time.Second).UTC().Format(time.RFC3339)
	future := nearCopyChecksOf(t, handler, url.Values{"project": {"TEST"}, "from": {after}})
	if len(future.Checks) != 0 || future.From == nil {
		t.Fatalf("a window after every row = %+v", future)
	}

	other := nearCopyChecksOf(t, handler, url.Values{"project": {"OTHER"}})
	if len(other.Checks) != 1 {
		t.Fatalf("OTHER rows = %d, want 1", len(other.Checks))
	}
	for name, query := range map[string]url.Values{
		"no project":            {},
		"another project's id":  {"project": {"TEST"}, "after": {other.Checks[0].ID}},
		"an id that is no id":   {"project": {"TEST"}, "after": {"TEST-1"}},
		"an empty window":       {"project": {"TEST"}, "from": {"2026-11-15T00:00:00Z"}, "to": {"2026-11-15T00:00:00Z"}},
		"a limit past the most": {"project": {"TEST"}, "limit": {"1001"}},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/near-copy-checks?"+query.Encode(), nil, "alice")
		if response.Code != http.StatusBadRequest {
			t.Errorf("%s: status=%d body=%s, want 400", name, response.Code, response.Body.String())
		}
	}
	for _, id := range []string{"6f1e2d3c-4b5a-4978-8a1b-2c3d4e5f6a7b", "TEST-1"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/near-copy-checks/"+id, nil, "alice")
		if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), `"code":"NEAR_COPY_CHECK_NOT_FOUND"`) {
			t.Errorf("near-copy check %s: status=%d body=%s, want 404 NEAR_COPY_CHECK_NOT_FOUND", id, response.Code, response.Body.String())
		}
	}
}

func TestNearCopyChecksLeaveOutTheComparisonsOfQuestions(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held(), DuplicateBound: apitest.NearCopyVerdictBound(t)})
	apitest.CreateDuplicateTestProject(t, handler, "TEST")
	issue := apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{"project": "TEST", "title": "Astrolabe drifts"}))
	const refused, passed = "00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002"
	apitest.SeedExec(t, database, "two comparisons of questions", `
		insert into near_copy_checks (id, kind, project_key, issue_key, actor_kind, actor_id, outcome, force, detail, title, spec_sha256, refuse_score, nudge_score)
		values ($1, 'ask', 'TEST', $3, 'session', 'an-agent', 'refused', false, '{"question": "May I reseat the gnomon?"}', '', '', 0, 0),
			($2, 'ask', 'TEST', $3, 'session', 'an-agent', 'passed', false, '{}', '', '', 0, 0)`, refused, passed, issue.Key)

	if page := nearCopyChecksOf(t, handler, url.Values{"project": {"TEST"}}); len(page.Checks) != 1 || *page.Checks[0].Issue != issue.Key {
		t.Errorf("/api/v1 lists %+v, want the check of %s alone", page.Checks, issue.Key)
	}
	listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/TEST/near-copy-checks", nil, "alice")
	if page := apitest.DecodeBody[core.Page[model.NearCopyCheck]](t, listed); listed.Code != http.StatusOK || len(page.Items) != 1 || page.Total != 1 {
		t.Errorf("/api/v2 lists %d %s, want one check and the total 1", listed.Code, listed.Body.String())
	}
	for target, want := range map[string]int{
		"/api/v1/near-copy-checks?project=TEST&after=" + refused: http.StatusBadRequest,
		"/api/v2/near-copy-checks/" + refused:                    http.StatusNotFound,
		"/api/v2/near-copy-checks/" + passed:                     http.StatusNotFound,
	} {
		if response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"); response.Code != want || strings.Contains(response.Body.String(), "gnomon") {
			t.Errorf("GET %s: %d %s, want %d as for an id of no check", target, response.Code, response.Body.String(), want)
		}
	}

	rows, err := database.Pool.Query(t.Context(), `select `+graphkit.NearCopyCheckColumns+`, spec from near_copy_checks where project_key = 'TEST' order by created_at, id`)
	if err != nil {
		t.Fatal(err)
	}
	listedBefore, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.NearCopyCheck, error) {
		var check model.NearCopyCheck
		return check, graphkit.ScanNearCopyCheck(row, &check)
	})
	if err != nil || len(listedBefore) != 3 {
		t.Errorf("the list of the release before, which knows no kind, reads %d checks and %v, want all 3", len(listedBefore), err)
	}
}

func nearCopyOutcomesOf(t *testing.T, database *store.Store, issue string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select outcome from near_copy_checks where issue_key = $1 order by created_at, id`, issue)
	if err != nil {
		t.Fatalf("read the rows of %s: %v", issue, err)
	}
	defer rows.Close()
	var outcomes []string
	for rows.Next() {
		var outcome string
		if err := rows.Scan(&outcome); err != nil {
			t.Fatalf("read a row of %s: %v", issue, err)
		}
		outcomes = append(outcomes, outcome)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the rows of %s: %v", issue, err)
	}
	return outcomes
}

type nearCopyInsert struct {
	pid   int
	start time.Time
}

func awaitNearCopyInsert(t *testing.T, database *store.Store) nearCopyInsert {
	t.Helper()
	ctx := testwait.Context(t)
	return testwait.Until(t, "the first near-copy insert waiting for the table lock", func() (nearCopyInsert, bool) {
		var first nearCopyInsert
		err := database.Pool.QueryRow(ctx, `
			select a.pid, a.query_start
			  from pg_locks l join pg_stat_activity a on a.pid = l.pid
			 where l.database = (select oid from pg_database where datname = current_database())
			   and l.relation = 'near_copy_checks'::regclass and not l.granted
			   and a.query like '%insert into near_copy_checks%'
			 order by a.query_start limit 1
		`).Scan(&first.pid, &first.start)
		if errors.Is(err, pgx.ErrNoRows) {
			return first, false
		}
		if err != nil {
			t.Fatalf("read the waiting inserts: %v", err)
		}
		return first, true
	})
}

func awaitNearCopyInsertCancelled(t *testing.T, database *store.Store, first nearCopyInsert) {
	t.Helper()
	ctx := testwait.Context(t)
	testwait.Until(t, "the first near-copy insert to stop after cancellation", func() (bool, bool) {
		var waiting bool
		if err := database.Pool.QueryRow(ctx, `
			select exists (select from pg_stat_activity
			 where pid = $1 and query_start = $2 and state = 'active')
		`, first.pid, first.start).Scan(&waiting); err != nil {
			t.Fatalf("read the first attempt: %v", err)
		}
		return waiting, !waiting
	})
}

func TestNearCopyChecksARowHeldUpPastItsSecondIsWrittenOnceTheLockIsReleased(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(apitest.FakeClockEpoch)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: fake, DuplicateBound: apitest.NearCopyVerdictBound(t)})
	apitest.CreateDuplicateTestProject(t, handler, "TEST")

	lockTx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the lock transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = lockTx.Rollback(context.Background()) })
	if _, err := lockTx.Exec(context.Background(), "lock table near_copy_checks in access exclusive mode"); err != nil {
		t.Fatalf("lock near_copy_checks: %v", err)
	}
	answered := apitest.CreateIssueOnTheSide(t, handler, map[string]any{
		"project": "TEST", "title": "Orchard pickers cannot log a crate", "spec": apitest.DuplicateSpecHarvest,
	})
	firstWrite := awaitNearCopyInsert(t, database)
	end := fake.Now().Add(graphkit.NearCopyRecordTimeoutForTest)
	fake.AwaitArmedAt(t, "the first record attempt's bound", end)
	fake.Set(end)
	created := apitest.RequireCreatedIssue(t, testwait.Receive(t, "the create's answer with the record still blocked", answered))
	if got := api.ServerRelatedRecordRetryingForTest(served).Load(); got != 1 {
		t.Fatalf("records being retried after the create answered = %d, want 1 (its row's first attempt held up by the lock)", got)
	}
	awaitNearCopyInsertCancelled(t, database, firstWrite)
	if err := lockTx.Rollback(context.Background()); err != nil {
		t.Fatalf("release near_copy_checks: %v", err)
	}
	outcomes := testwait.Until(t, "the create's row written after the lock's release", func() ([]string, bool) {
		rows := nearCopyOutcomesOf(t, database, created.Key)
		return rows, len(rows) > 0
	})
	if len(outcomes) != 1 || outcomes[0] != graphkit.NearCopyPassedForTest {
		t.Fatalf("rows of %s = %v, want one, passed", created.Key, outcomes)
	}
}

func TestNearCopyChecksAWriteThatFindsItsOwnRowHasLanded(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.CreateDuplicateTestProject(t, handler, "TEST")
	passed := graphkit.NewNearCopyCheckForTest(core.NearCopyCheckFieldsForTest{Outcome: graphkit.NearCopyPassedForTest})
	row := graphkit.NewNearCopyCheckRowForTest("8b3c4d5e-6f7a-4b2c-8d3e-4f5a6b7c8d9e", "TEST", model.Actor{Kind: "user", ID: "alice"},
		"Orchard pickers cannot log a crate", apitest.DuplicateSpecHarvest, "", passed)
	(*graphkit.NearCopyCheckRowIssueForTest(&row)) = "TEST-9"
	for attempt := 1; attempt <= 2; attempt++ {
		if err := api.ServerWriteNearCopyCheckForTest(served, context.Background(), database.Pool, row, passed); err != nil {
			t.Fatalf("attempt %d of one write: %v", attempt, err)
		}
	}
	if err := api.ServerWriteNearCopyCheckForTest(served, context.Background(), database.Pool, row, graphkit.NewNearCopyCheckForTest(core.NearCopyCheckFieldsForTest{Outcome: graphkit.NearCopyNudgedForTest})); err == nil {
		t.Fatalf("a write of another outcome under %s answered that it landed", graphkit.NearCopyCheckRowIdForTest(&row))
	}
	other := row
	(*graphkit.NearCopyCheckRowIssueForTest(&other)) = "TEST-10"
	if err := api.ServerWriteNearCopyCheckForTest(served, context.Background(), database.Pool, other, passed); err == nil {
		t.Fatalf("a write naming another issue under %s answered that it landed", graphkit.NearCopyCheckRowIdForTest(&row))
	}
	if outcomes := nearCopyOutcomesOf(t, database, "TEST-9"); len(outcomes) != 1 || outcomes[0] != graphkit.NearCopyPassedForTest {
		t.Fatalf("rows of TEST-9 = %v, want the one passed row", outcomes)
	}
	if outcomes := nearCopyOutcomesOf(t, database, "TEST-10"); len(outcomes) != 0 {
		t.Fatalf("rows of TEST-10 = %v, want none", outcomes)
	}
}

func TestNearCopyChecksARowThatCannotBeWrittenIsLoggedAndTheCreateStands(t *testing.T) {
	t.Parallel()
	_, logger := apitest.ServerLog()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Logger: logger})
	apitest.CreateDuplicateTestProject(t, handler, "TEST")
	for _, statement := range []string{
		`create function near_copy_checks_refuse_rows() returns trigger language plpgsql as $$
		begin raise exception 'near_copy_checks takes no row'; end $$`,
		`create trigger near_copy_checks_refuse_rows before insert on near_copy_checks
		  for each row execute function near_copy_checks_refuse_rows()`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("make near_copy_checks refuse every row: %v", err)
		}
	}

	created := apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": "Orchard pickers cannot log a crate", "spec": apitest.DuplicateSpecHarvest,
	}))
	if got := api.ServerRelatedRecordRetryingForTest(served).Load(); got != 0 {
		t.Fatalf("records being retried = %d, want 0: a row the table refuses is not tried again", got)
	}
	if outcomes := nearCopyOutcomesOf(t, database, created.Key); len(outcomes) != 0 {
		t.Fatalf("rows of %s = %v, want none", created.Key, outcomes)
	}
	var issues int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from issues where key = $1`, created.Key).Scan(&issues); err != nil {
		t.Fatalf("count the issue %s: %v", created.Key, err)
	}
	if issues != 1 {
		t.Fatalf("issue %s stands %d times, want once", created.Key, issues)
	}
}
