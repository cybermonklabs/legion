//go:build testhooks

package issuestate_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func wantOneCreditOfEachIssue(t *testing.T, rig closeEvidenceRig, number string) {
	t.Helper()
	for _, issue := range []string{rig.Issue, rig.other} {
		if got := apitest.CountRows(t, rig.Database, `select count(*) from events
			where issue_key = $1 and type = $2 and payload->>'number' = $3`, issue, model.IssuePullRequestAttributionChanged.Type(), number); got != 1 {
			t.Errorf("%s has %d credit events of pull request %s, want one", issue, got, number)
		}
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from events
		where issue_key = $1 and type = $2 and payload->>'number' = $3`, rig.Issue, delivery.FinalizedEventType, number); got != 1 {
		t.Errorf("%s has %d finalization events of pull request %s, want one", rig.Issue, got, number)
	}
}

func answerClosePullOnBase(t *testing.T, rig closeEvidenceRig, base string) {
	t.Helper()
	changeAnsweredClosePull(t, rig, func(pull map[string]any) { pull["base"].(map[string]any)["ref"] = base })
}

func changeAnsweredClosePull(t *testing.T, rig closeEvidenceRig, change func(pull map[string]any)) {
	t.Helper()
	var pulls []map[string]any
	if err := json.Unmarshal(*rig.answer, &pulls); err != nil {
		t.Fatal(err)
	}
	change(pulls[0])
	answer, err := json.Marshal(pulls)
	if err != nil {
		t.Fatal(err)
	}
	*rig.answer = answer
}

func TestAVerifiedCloseStoresAnotherMergeBesideItsDelivery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project, base string
		moves               bool
	}{
		{name: "its own pull request merged into the default branch", project: "VCFR", base: "main"},
		{name: "its own pull request merged into another branch", project: "VCFS", base: "release"},
		{name: "another issue's pull request merged into another branch", project: "VCFT", base: "release", moves: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseEvidenceRig(t, tc.project, "closed", "merged", false, tc.moves, true)
			answerClosePullOnBase(t, rig, tc.base)
			testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
			if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
				where repo = $1 and number = 91 and state = 'merged' and base_ref = $2 and issue_key = $3 and checked_at is not null`,
				rig.repo, tc.base, rig.Issue); got != 1 {
				t.Fatalf("the close stored %d merges into %s, want one", got, tc.base)
			}
			if tc.moves {
				wantOneCreditOfEachIssue(t, rig, "91")
				return
			}
			if credits, finalized := rig.Events(t, model.IssuePullRequestAttributionChanged.Type()), rig.Events(t, delivery.FinalizedEventType); credits != 0 || finalized != 1 {
				t.Errorf("the close appended %d credit events and %d finalization events, want none and one", credits, finalized)
			}
		})
	}
}

func TestAVerifiedCloseStoresTheCreditThatAStoredPullRequestLacks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project string
		named, own    bool
	}{
		{name: "of no issue", project: "VCFY"},
		{name: "of another issue", project: "VCFZ", named: true},
		{name: "of the issue being closed", project: "VCGA", named: true, own: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseEvidenceRig(t, tc.project, "merged", "merged", false, !tc.own, tc.own)
			credited := rig.other
			if tc.own {
				credited = rig.Issue
			}
			if !tc.named {
				credited = ""
				changeAnsweredClosePull(t, rig, func(pull map[string]any) {
					pull["title"] = "The work"
					pull["head"].(map[string]any)["ref"] = "fix"
				})
			}
			apitest.SeedExec(t, rig.Database, "storage holds the merge without its credit", `
				update pull_request_heads set head_sha = $2, issue_key = null, attribution_source = default, attribution_complete = false, event_at = null
				where repo = $1 and number = 91`, rig.repo, closeEvidenceHead)
			expected := rig.Revision(t)
			record := testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), expected), core.CloseOutcomeClosedForTest)
			if record.ExpectedRevision != int64(expected) || record.Revision != int64(rig.Revision(t)) {
				t.Errorf("the close answered %+v, want the expected revision %d and the issue's revision %d", record, expected, rig.Revision(t))
			}
			if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
				where repo = $1 and number = 91 and attribution_complete and issue_key is not distinct from nullif($2, '')`, rig.repo, credited); got != 1 {
				t.Errorf("the close stored %d merges credited to %q, want one", got, credited)
			}
		})
	}
}

func TestAVerifiedCloseStoresTheMoveOfAMergeThatItsChecksOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project string
		atMerge       bool
	}{
		{name: "a result names the merge's head", project: "VCEA", atMerge: true},
		{name: "only the read of the merge itself shows the move", project: "VCGS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseEvidenceRig(t, tc.project, "merged", "merged", false, true, false, "k2")
			if tc.atMerge {
				rig.Record(t, "k1", "pass", closeEvidenceHead)
			} else {
				apitest.SeedExec(t, rig.Database, "no result names the merge's head",
					`delete from check_results where check_issue_key = $1 and commit_sha = $2`, rig.Issue, closeEvidenceHead)
				apitest.SeedExec(t, rig.Database, "the stored merge is of an earlier attribution rule, so the close reads it again",
					`update pull_request_heads set attribution_rule = $2 where repo = $1 and number = 91`, rig.repo, delivery.AttributionRuleVersion-1)
			}
			apitest.SeedExec(t, rig.Database, "the stored merge has the head that GitHub answers", `
				update pull_request_heads set head_sha = $2 where repo = $1 and number = 91`, rig.repo, closeEvidenceHead)
			expected := rig.Revision(t)
			record := testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), expected), core.CloseOutcomeClosedForTest)
			if record.ExpectedRevision != int64(expected) || record.Revision != int64(rig.Revision(t)) {
				t.Errorf("the close answered %+v, want the expected revision %d and the issue's revision %d", record, expected, rig.Revision(t))
			}
			if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
				where repo = $1 and number = 91 and state = 'merged' and issue_key = $2 and merged_at is not null`, rig.repo, rig.other); got != 1 {
				t.Errorf("the close stored %d merges for %s, want one", got, rig.other)
			}
			for _, issue := range []string{rig.Issue, rig.other} {
				if got := rig.EventCount(t, issue, model.IssuePullRequestAttributionChanged.Type()); got != 1 {
					t.Errorf("%s has %d credit events, want one", issue, got)
				}
			}
		})
	}
}

func TestAVerifiedCloseRefusesWhatTheAnswerItStoredShows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project, fetched, base string
		moves                        bool
		code                         apicode.Code
	}{
		{name: "another issue's pull request is open again", project: "VCFH", fetched: "open", base: "main", moves: true, code: apicode.ClosePullRequestOpen},
		{name: "its own pull request is open again", project: "VCFU", fetched: "open", base: "main", code: apicode.ClosePullRequestOpen},
		{name: "the merge of another issue's pull request delivers nothing", project: "VCFI", fetched: "merged", base: "release", moves: true, code: apicode.CloseDeliveryMissing},
		{name: "the merge of its own pull request delivers nothing", project: "VCFV", fetched: "merged", base: "release", code: apicode.CloseDeliveryMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseEvidenceRig(t, tc.project, "closed", tc.fetched, false, tc.moves, true)
			apitest.SeedExec(t, rig.Database, "leave the issue without a delivery of its own",
				`delete from pull_request_heads where repo = $1 and number = 70`, rig.repo)
			answerClosePullOnBase(t, rig, tc.base)
			credits, finalized := 0, 0
			if tc.moves {
				credits = 1
			}
			if tc.fetched == "merged" {
				finalized = 1
			}
			for attempt := 1; attempt <= 2; attempt++ {
				expected := rig.Revision(t)
				refused := testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), expected), tc.code, rig.repo+"#91")
				if refused.ExpectedRevision != int64(expected) || refused.Revision != int64(rig.Revision(t)) {
					t.Errorf("refusal %d answered %+v, want the expected revision %d and the issue's revision %d", attempt, refused, expected, rig.Revision(t))
				}
				if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
					where repo = $1 and number = 91 and state = $2 and base_ref = $3 and issue_key = $4 and checked_at is not null`,
					rig.repo, tc.fetched, tc.base, rig.Issue); got != 1 {
					t.Fatalf("refusal %d kept %d rows of GitHub's answer, want one", attempt, got)
				}
				if got := rig.Events(t, model.IssuePullRequestAttributionChanged.Type()); got != credits {
					t.Errorf("after refusal %d %s has %d credit events, want %d", attempt, rig.Issue, got, credits)
				}
				if got := rig.Events(t, delivery.FinalizedEventType); got != finalized {
					t.Errorf("after refusal %d %s has %d finalization events, want %d", attempt, rig.Issue, got, finalized)
				}
				if rig.Status(t) == "done" || rig.CloseRecords(t) != attempt {
					t.Errorf("after refusal %d %s is %s with %d close records", attempt, rig.Issue, rig.Status(t), rig.CloseRecords(t))
				}
			}
		})
	}
}

func atTheStatement(t *testing.T, rig closeEvidenceRig, match func(sql string) bool, at func()) *atomic.Bool {
	t.Helper()
	var reached atomic.Bool
	gate := storetest.NewStatementGate()
	(*api.ServerDepsForTest(rig.Served)).Store = storetest.TracedStore(t, rig.Database, gate)
	gate.Arm(func(data pgx.TraceQueryStartData) bool { return match(data.SQL) }, func(context.Context, *pgx.Conn) {
		at()
		reached.Store(true)
	})
	return &reached
}

func TestAVerifiedCloseWritesNothingAtARevisionThatMovedBeforeItsWrite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, project, stored string }{
		{name: "closed", project: "VCFM", stored: "closed"},
		{name: "open", project: "VCFK", stored: "open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseEvidenceRig(t, tc.project, tc.stored, "merged", false, true, true)
			before, expected := closeEvidenceRow(t, rig), rig.Revision(t)
			reached := atTheStatement(t, rig, func(sql string) bool { return strings.Contains(sql, "insert into pull_request_heads") }, func() {
				apitest.SeedEvents(t, rig.Database, rig.Issue, 1, 0)
			})
			response := rig.Close(t, rig.Daemon, uuid.NewString(), expected)
			if !reached.Load() {
				t.Fatalf("the close answered %d %s and wrote no pull request", response.Code, response.Body.String())
			}
			refused := testserver.WantCloseRefused(t, response, apicode.CloseRevisionStale)
			if refused.ExpectedRevision != int64(expected) || refused.Revision != int64(expected+1) {
				t.Errorf("the refusal names %+v, want expected revision %d and current %d", refused, expected, expected+1)
			}
			if after := closeEvidenceRow(t, rig); after != before {
				t.Errorf("the close changed the stored pull request:\nbefore %s\nafter  %s", before, after)
			}
			for _, issue := range []string{rig.Issue, rig.other} {
				if got := rig.EventCount(t, issue, model.IssuePullRequestAttributionChanged.Type()); got != 0 {
					t.Errorf("the close left %d credit events on %s, want none", got, issue)
				}
			}
			if rig.Status(t) == "done" {
				t.Errorf("the close closed %s at another revision", rig.Issue)
			}
		})
	}
}

func TestAnIssueThatMovesAfterItsCloseWroteStaysOpen(t *testing.T) {
	t.Parallel()
	rig := newCloseEvidenceRig(t, "VCFJ", "closed", "merged", false, true, true)
	expected := rig.Revision(t)
	reached := atTheStatement(t, rig, func(sql string) bool {
		return sql == "select project_key from issues where key = $1" && rig.Events(t, model.IssuePullRequestAttributionChanged.Type()) == 1
	}, func() {
		apitest.SeedEvents(t, rig.Database, rig.Issue, 1, 0)
	})
	response := rig.Close(t, rig.Daemon, uuid.NewString(), expected)
	if !reached.Load() {
		t.Fatalf("the close answered %d %s before another writer moved its issue", response.Code, response.Body.String())
	}
	refused := testserver.WantCloseRefused(t, response, apicode.CloseRevisionStale)
	if refused.ExpectedRevision != int64(expected) || refused.Revision != int64(rig.Revision(t)) {
		t.Errorf("the refusal names %+v, want expected revision %d and current %d", refused, expected, rig.Revision(t))
	}
	if rig.Status(t) == "done" {
		t.Errorf("the close closed %s at another revision", rig.Issue)
	}
	wantOneCreditOfEachIssue(t, rig, "91")
	testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
	wantOneCreditOfEachIssue(t, rig, "91")
}

func TestAVerifiedCloseKeepsItsOwnRevisionThroughAStaleAttempt(t *testing.T) {
	t.Parallel()
	rig := newCloseEvidenceRig(t, "VCFN", "closed", "merged", false, true, true)
	var confirmations atomic.Int64
	(*api.ServerCloseConfirmingForTest(rig.Served)) = func(context.Context, string) func() {
		if confirmations.Add(1) == 1 {
			apitest.SeedExec(t, rig.Database, "another request retracts the older pass", `
				insert into check_result_retractions (result_id, reason, actor)
				select id, 'Another request retracts it.', '{"kind":"user","id":"alice"}'
				from check_results where issue_key = $1 order by created_at, id limit 1`, rig.Issue)
		}
		return nil
	}
	testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
	if got := confirmations.Load(); got < 2 {
		t.Errorf("the close confirmed %d times, want a second confirmation after the retraction", got)
	}
	wantOneCreditOfEachIssue(t, rig, "91")
}

func TestACloseThatFailsAfterItsWriteClosesAtTheNewRevision(t *testing.T) {
	t.Parallel()
	rig := newCloseEvidenceRig(t, "VCFL", "closed", "merged", false, true, true)
	closeCheckRefuseWrites(t, rig.Database, "issue_close_requests", "true")
	if response := rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)); response.Code < http.StatusInternalServerError {
		t.Fatalf("the close whose record storage refuses answered %d %s, want a server error", response.Code, response.Body.String())
	}
	apitest.SeedExec(t, rig.Database, "take the record again", `drop trigger refuse_issue_close_requests_write on issue_close_requests`)
	testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
	wantOneCreditOfEachIssue(t, rig, "91")
}

func TestAVerifiedCloseStoresEachPullRequestItsChecksNeed(t *testing.T) {
	t.Parallel()
	rig := newCloseEvidenceRig(t, "VCFO", "closed", "merged", false, true, true)
	var pulls []map[string]any
	if err := json.Unmarshal(*rig.answer, &pulls); err != nil {
		t.Fatal(err)
	}
	second := apitest.AfterMergePull(rig.Issue, 90, closeEvidenceHead, rig.Issue+"-again", "main", owedMergeCommit, "2026-11-21T07:11:00Z")
	second["updated_at"] = "2026-11-21T07:15:08Z"
	repositoryID, pullID := apitest.TestPullIDs(rig.repo, 90)
	apitest.SeedExec(t, rig.Database, "a second closed pull request of the other issue", `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
			attribution_complete, event_at, checked_at, pull_repository_id, pull_request_id)
		values ($1, 90, $2, 'legion/again', 'main', 'closed', $3, 'title_body', true,
			'2026-11-20T10:15:08Z', now(), $4, $5)`, rig.repo, apitest.NearHeadCommit, rig.other, repositoryID, pullID)
	answer, err := json.Marshal(append(pulls, second))
	if err != nil {
		t.Fatal(err)
	}
	*rig.answer = answer
	testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
	for _, number := range []string{"90", "91"} {
		wantOneCreditOfEachIssue(t, rig, number)
	}
}
