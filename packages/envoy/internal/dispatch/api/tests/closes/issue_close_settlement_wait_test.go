//go:build testhooks

package closes_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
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
	around func(settle func() error) error
}

func (d *aroundCloseSettlementDocs) SettleIssueDocuments(ctx context.Context, issue string) error {
	return d.around(func() error { return d.API.SettleIssueDocuments(ctx, issue) })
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
			settlement.around = func(settle func() error) error {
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
