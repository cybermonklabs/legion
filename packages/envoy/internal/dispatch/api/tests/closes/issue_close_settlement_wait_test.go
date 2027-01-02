//go:build testhooks

package closes_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type aroundCloseSettlementDocs struct {
	docs.API
	around func(issue string, settle func() error) error
}

func (d *aroundCloseSettlementDocs) SettleIssueDocuments(ctx context.Context, issue string) error {
	return d.around(issue, func() error { return d.API.SettleIssueDocuments(ctx, issue) })
}

func TestACloseThatBeginsAgainHasOneTimeToWaitForItsSettlements(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		conflicts int
	}{
		{"because a check changed", 0},
		{"because it met another write", 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			github := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" })
			settlement := &aroundCloseSettlementDocs{}
			handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
				documents := docs.New(docs.Deps{Store: database, Settle: time.Hour, IssueSettleBudget: 100 * time.Millisecond})
				apitest.ShutDownAtEnd(t, documents)
				settlement.API = documents
				return settlement
			}, func(input *api.DepsInput) {
				input.App, input.GitHubAPIBase = github.App, github.GithubAPIBase
			})
			issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A close whose checks change at each try").Key
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
			head := apitest.CloseCheckStoredMerge(t, database, issue)
			testserver.CloseCheckResult(t, handler, issue, "k1", "pass", head)
			var document string
			if err := database.Pool.QueryRow(t.Context(), `
				insert into doc_settlements_pending (artifact_id) select id from artifacts where issue_key = $1 order by id limit 1
				on conflict (artifact_id) do update set stops = 0 returning artifact_id::text`, issue).Scan(&document); err != nil {
				t.Fatalf("let a document of the issue owe its settlement: %v", err)
			}
			busy, err := database.Pool.Begin(context.Background())
			if err != nil {
				t.Fatalf("open the write that keeps the document busy: %v", err)
			}
			defer func() { _ = busy.Rollback(context.Background()) }()
			if err := docs.LockDocumentRoom(t.Context(), busy, document); err != nil {
				t.Fatalf("keep the document busy: %v", err)
			}
			var settled []error
			settlement.around = func(_ string, settle func() error) error {
				err := settle()
				settled = append(settled, err)
				if err := busy.Rollback(context.Background()); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
					t.Errorf("let the document go: %v", err)
				}
				if test.conflicts == 0 {
					testserver.CloseCheckResult(t, handler, issue, "k1", "pass", head)
				}
				return err
			}
			if test.conflicts > 0 {
				apitest.ExpectConflict(t)
				meetAnotherWriteAtTheClose(t, database, test.conflicts)
				apitest.WantStatus(t, "close the issue", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
			} else {
				apitest.RequireRefused(t, closeCheckPatch(t, handler, issue, "done"), http.StatusServiceUnavailable, apicode.IssueChecksChanged.V1Name())
			}
			if len(settled) != 3 {
				t.Fatalf("the close settled its documents %d times (%v), want 3", len(settled), settled)
			}
			for try, err := range settled {
				if !errors.Is(err, store.ErrStepWaited) {
					t.Errorf("try %d of the close settled its document with %v, want %v: the first try used up the time of all", try+1, err, store.ErrStepWaited)
				}
			}
		})
	}
}

func TestACloseOfAWholeTreeWaitsOnceForItsBusyDocumentsAndHoldsNoIssueMeanwhile(t *testing.T) {
	t.Parallel()
	const budget, edit = 2 * time.Second, "An edit that no version holds yet."
	for _, test := range []struct {
		name     string
		children int
		checked  bool
	}{
		{"one issue", 0, false},
		{"one issue whose check has passed", 0, true},
		{"a parent whose check has passed, and its three children", 3, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			github := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" })
			settlement := &aroundCloseSettlementDocs{around: func(_ string, settle func() error) error { return settle() }}
			var documents *docs.Service
			handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
				documents = docs.New(docs.Deps{Store: database, Settle: time.Hour, IssueSettleBudget: budget})
				apitest.ShutDownAtEnd(t, documents)
				settlement.API = documents
				return settlement
			}, func(input *api.DepsInput) {
				input.App, input.GitHubAPIBase = github.App, github.GithubAPIBase
			})
			issues := []string{testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "The issue that is closed").Key}
			for child := range test.children {
				issues = append(issues, childInRepository(t, handler, issues[0], apitest.CloseCheckRepo, fmt.Sprintf("Child %d", child)))
			}
			if test.checked {
				apitest.CloseCheckDocument(t, handler, issues[0], apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
				testserver.CloseCheckResult(t, handler, issues[0], "k1", "pass", apitest.CloseCheckStoredMerge(t, database, issues[0]))
			}
			rows, err := database.Pool.Query(t.Context(), `select id::text from artifacts where issue_key = any($1) order by id`, issues)
			if err != nil {
				t.Fatalf("read the documents of the issues: %v", err)
			}
			held, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("read the documents of the issues: %v", err)
			}
			busy, err := database.Pool.Begin(context.Background())
			if err != nil {
				t.Fatalf("open the write that keeps the documents busy: %v", err)
			}
			defer func() { _ = busy.Rollback(context.Background()) }()
			for _, document := range held {
				apitest.RequireTaken(t, "edit the document", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/edits", map[string]any{
					"actor": apitest.SessionActor(), "ops": []map[string]string{{"op": "insert", "after": "end", "markdown": edit}},
				}), http.StatusOK)
				if err := docs.LockDocumentRoom(t.Context(), busy, document); err != nil {
					t.Fatalf("keep the document busy: %v", err)
				}
			}
			var settled []string
			var waited time.Duration
			var settledAt time.Time
			settlement.around = func(issue string, settle func() error) error {
				apitest.WantStatus(t, "comment on the issue while the close waits", apitest.DispatchRequest(t, handler, http.MethodPost,
					"/api/v1/issues/"+issue+"/comments", map[string]any{"body": "Beside the close."}, "bob"), http.StatusCreated)
				began := time.Now()
				err := settle()
				settled, waited, settledAt = append(settled, issue), waited+time.Since(began), time.Now()
				return err
			}
			requireIssueStateAnswer(t, apitest.DispatchRequest(t, handler, http.MethodPut, apitest.IssueStatePath(issues[0]), map[string]any{
				"state": "done", "include_children": test.children > 0, "reason": "Delivered.",
			}, "alice"), issues[0], "done")
			if inTransaction := time.Since(settledAt); len(held) > 1 && inTransaction >= time.Duration(len(held))*budget {
				t.Errorf("the close took %s after it had settled its issues, as long as a wait of %s for each of %d busy documents", inTransaction, budget, len(held))
			}
			for _, issue := range issues {
				apitest.CloseCheckStatus(t, database, issue, "done", true)
				if !slices.Contains(settled, issue) {
					t.Errorf("the close settled the documents of %v before it held an issue, want those of %s too", settled, issue)
				}
			}
			if most := 3 * budget; waited >= most {
				t.Errorf("the close waited %s for the documents of %d issues, want one wait of %s", waited, len(issues), budget)
			}
			if err := busy.Rollback(context.Background()); err != nil {
				t.Fatalf("let the documents go: %v", err)
			}
			for _, document := range held {
				if !apitest.DocumentOwesSettlement(t, database, document) {
					t.Errorf("document %s owes no settlement after the close that left it", document)
				}
				documents.SettleNow(document)
			}
			for _, document := range held {
				apitest.AwaitSettledOn(t, "the document to settle after the close", func() (string, bool) {
					return document, !apitest.DocumentOwesSettlement(t, database, document)
				})
				var markdown string
				if err := database.Pool.QueryRow(t.Context(), `select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1`, document).Scan(&markdown); err != nil {
					t.Fatalf("read the newest version: %v", err)
				}
				if count := strings.Count(markdown, edit); count != 1 {
					t.Errorf("the newest version of %s holds the edit %d times, want once: %s", document, count, markdown)
				}
			}
		})
	}
}

func meetAnotherWriteAtTheClose(t *testing.T, database *store.Store, times int) {
	t.Helper()
	apitest.SeedExec(t, database, "end the first closes in a conflict", fmt.Sprintf(`
		create sequence closes_met;
		create function meet_another_write() returns trigger language plpgsql security definer as $$
		begin
			if new.status = 'done' and nextval('closes_met') <= %d then
				raise exception 'planted conflict' using errcode = '40001';
			end if;
			return new;
		end $$;
		create trigger meet_another_write before update of status on issues for each row execute function meet_another_write()`, times))
}
