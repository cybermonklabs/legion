//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type closeCreditsBefore struct {
	row      string
	revision map[string]int
}

func closeCreditsStand(t *testing.T, rig closeEvidenceRig) closeCreditsBefore {
	t.Helper()
	before := closeCreditsBefore{row: closeEvidenceWithoutReadTime(t, rig), revision: map[string]int{}}
	for _, issue := range []string{rig.Issue, rig.other} {
		before.revision[issue] = apitest.ReadMarkedIssueState(t, rig.Database, issue).LastSeq
	}
	return before
}

func (before closeCreditsBefore) wantKept(t *testing.T, rig closeEvidenceRig) {
	t.Helper()
	if after := closeEvidenceWithoutReadTime(t, rig); after != before.row {
		t.Errorf("the close changed the stored pull request:\nbefore %s\nafter  %s", before.row, after)
	}
	for issue, revision := range before.revision {
		if got := apitest.ReadMarkedIssueState(t, rig.Database, issue).LastSeq; got != revision {
			t.Errorf("the close moved %s from revision %d to %d", issue, revision, got)
		}
		if got := rig.EventCount(t, issue, model.IssuePullRequestAttributionChanged.Type()) + rig.EventCount(t, issue, delivery.FinalizedEventType); got != 0 {
			t.Errorf("the close left %d pull request events on %s, want none", got, issue)
		}
	}
	if rig.Status(t) == "done" || rig.Events(t, "issue.closed") != 0 {
		t.Errorf("the close left %s %s, want open", rig.Issue, rig.Status(t))
	}
}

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

func atTheCreditOfAClose(t *testing.T, rig closeEvidenceRig, at func()) *atomic.Bool {
	t.Helper()
	var reached atomic.Bool
	gate := storetest.NewStatementGate()
	(*api.ServerDepsForTest(rig.Served)).Store = storetest.TracedStore(t, rig.Database, gate)
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.HasPrefix(data.SQL, "savepoint ")
	}, func(context.Context, *pgx.Conn) {
		at()
		reached.Store(true)
	})
	return &reached
}

func TestAVerifiedCloseThatItsCreditRefusesKeepsNoCredit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project, fetched, base string
		code                         apicode.Code
	}{
		{name: "the pull request is open again", project: "VCFH", fetched: "open", base: "main", code: apicode.ClosePullRequestOpen},
		{name: "the merge delivers nothing", project: "VCFI", fetched: "merged", base: "release", code: apicode.CloseDeliveryMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseEvidenceRig(t, tc.project, "closed", tc.fetched, false, true, true)
			apitest.SeedExec(t, rig.Database, "leave the issue without a delivery of its own",
				`delete from pull_request_heads where repo = $1 and number = 70`, rig.repo)
			var pulls []map[string]any
			if err := json.Unmarshal(*rig.answer, &pulls); err != nil {
				t.Fatal(err)
			}
			pulls[0]["base"].(map[string]any)["ref"] = tc.base
			answer, err := json.Marshal(pulls)
			if err != nil {
				t.Fatal(err)
			}
			*rig.answer = answer
			before := closeCreditsStand(t, rig)
			for attempt := 1; attempt <= 2; attempt++ {
				refused := testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), before.revision[rig.Issue]),
					tc.code, rig.repo+"#91")
				if refused.Revision != int64(before.revision[rig.Issue]) {
					t.Errorf("refusal %d names revision %d, want %d", attempt, refused.Revision, before.revision[rig.Issue])
				}
				before.wantKept(t, rig)
				if got := rig.CloseRecords(t); got != attempt {
					t.Errorf("after refusal %d the issue has %d close records", attempt, got)
				}
			}
		})
	}
}

func TestARefusalThatOnlyTheClosingTransactionSeesKeepsNoCredit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, project, stored string }{
		{name: "closed", project: "VCFJ", stored: "closed"},
		{name: "open", project: "VCFK", stored: "open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseEvidenceRig(t, tc.project, tc.stored, "merged", false, true, true)
			child := apitest.CreateOutcomeIssue(t, rig.Handler, rig.Project, "The child that opens during the close")
			before := closeCreditsStand(t, rig)
			reached := atTheCreditOfAClose(t, rig, func() {
				apitest.SeedExec(t, rig.Database, "open a child below the closing issue",
					`update issues set parent_key = $2 where key = $1`, child, rig.Issue)
			})
			response := rig.Close(t, rig.Daemon, uuid.NewString(), before.revision[rig.Issue])
			if !reached.Load() {
				t.Fatalf("the close answered %d %s and wrote no credit", response.Code, response.Body.String())
			}
			testserver.WantCloseRefused(t, response, apicode.CloseChildOpen, child)
			before.wantKept(t, rig)
			if got := rig.CloseRecords(t); got != 1 {
				t.Errorf("the refusal left %d close records, want one", got)
			}
			unread := int64(0)
			if tc.stored == "open" {
				unread = 1
			}
			if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
				where repo = $1 and number = 91 and checked_at is null`, rig.repo); got != unread {
				t.Errorf("the refusal left %d unread rows of the %s pull request, want %d", got, tc.stored, unread)
			}
		})
	}
}

func TestACloseThatFailsAfterItsCreditKeepsNoCredit(t *testing.T) {
	t.Parallel()
	rig := newCloseEvidenceRig(t, "VCFL", "closed", "merged", false, true, true)
	before := closeCreditsStand(t, rig)
	closeCheckRefuseWrites(t, rig.Database, "issue_close_requests", "true")
	if response := rig.Close(t, rig.Daemon, uuid.NewString(), before.revision[rig.Issue]); response.Code < http.StatusInternalServerError {
		t.Fatalf("the close whose record storage refuses answered %d %s, want a server error", response.Code, response.Body.String())
	}
	before.wantKept(t, rig)
	apitest.SeedExec(t, rig.Database, "take the record again", `drop trigger refuse_issue_close_requests_write on issue_close_requests`)
	testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), before.revision[rig.Issue]), core.CloseOutcomeClosedForTest)
	wantOneCreditOfEachIssue(t, rig, "91")
}

func TestAnIssueThatMovesDuringItsCloseTakesNoCredit(t *testing.T) {
	t.Parallel()
	rig := newCloseEvidenceRig(t, "VCFM", "closed", "merged", false, true, true)
	before := closeCreditsStand(t, rig)
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		apitest.SeedEvents(t, rig.Database, rig.Issue, 1, 0)
		_, _ = w.Write(*rig.answer)
	})
	rig.discoveryAnswer.Store(&handler)
	expected := before.revision[rig.Issue]
	refused := testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), expected), apicode.CloseRevisionStale)
	if refused.ExpectedRevision != int64(expected) || refused.Revision != int64(expected+1) {
		t.Errorf("the refusal names %+v, want expected revision %d and current %d", refused, expected, expected+1)
	}
	before.revision[rig.Issue]++
	before.wantKept(t, rig)
}

func TestAVerifiedCloseCreditsEachPullRequestItsChecksNeed(t *testing.T) {
	t.Parallel()
	rig := newCloseEvidenceRig(t, "VCFN", "closed", "merged", false, true, true)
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

func refreshCreditedPull(t *testing.T, rig closeEvidenceRig, pool *store.Pool) <-chan error {
	t.Helper()
	deps := api.ServerDepsForTest(rig.Served)
	done := make(chan error, 1)
	go func() {
		done <- deps.Attributor.RefreshPullRequestHead(t.Context(), pool, deps.ResultsGitHubForAPI(), deps.Events, nil, rig.repo, 91, time.Now())
	}()
	return done
}

func TestACloseAndARefreshOfOnePullRequestCreditItOnce(t *testing.T) {
	t.Parallel()
	t.Run("the refresh waits for the close", func(t *testing.T) {
		t.Parallel()
		rig := newCloseEvidenceRig(t, "VCFO", "closed", "merged", false, true, true)
		var refreshed <-chan error
		reached := atTheCreditOfAClose(t, rig, func() {
			refreshed = refreshCreditedPull(t, rig, rig.Database.Pool)
			apitest.AwaitLockWaiters(t, rig.Database, 1)
		})
		response := rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
		if !reached.Load() {
			t.Fatalf("the close answered %d %s and wrote no credit", response.Code, response.Body.String())
		}
		testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
		if err := testwait.Receive(t, "the refresh behind the close", refreshed); err != nil {
			t.Fatalf("the refresh behind the close: %v", err)
		}
		wantOneCreditOfEachIssue(t, rig, "91")
	})
	t.Run("the close waits for the refresh", func(t *testing.T) {
		t.Parallel()
		rig := newCloseEvidenceRig(t, "VCFQ", "closed", "merged", false, true, true)
		expected := rig.Revision(t)
		closed := make(chan *httptest.ResponseRecorder, 1)
		gate := storetest.NewStatementGate()
		traced := storetest.TracedStore(t, rig.Database, gate)
		gate.Arm(func(data pgx.TraceQueryStartData) bool {
			return strings.Contains(data.SQL, "insert into pull_request_heads")
		}, func(context.Context, *pgx.Conn) {
			go func() { closed <- rig.Close(t, rig.Daemon, uuid.NewString(), expected) }()
			apitest.AwaitLockWaiters(t, rig.Database, 1)
		})
		if err := testwait.Receive(t, "the refresh before the close", refreshCreditedPull(t, rig, traced.Pool)); err != nil {
			t.Fatalf("the refresh before the close: %v", err)
		}
		testserver.WantCloseRefused(t, testwait.Receive(t, "the close behind the refresh", closed), apicode.CloseRevisionStale)
		testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
		wantOneCreditOfEachIssue(t, rig, "91")
	})
}
