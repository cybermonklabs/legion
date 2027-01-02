//go:build testhooks

package closes_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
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
		testserver.CloseCheckResult(t, handler, issue, "k1", "pass", head)
		return err
	}
	apitest.RequireRefused(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, apicode.IssueChecksChanged.V1Name())
	if len(settled) != issuekit.CloseCheckAttempts {
		t.Fatalf("the close settled its documents %d times (%v), want %d", len(settled), settled, issuekit.CloseCheckAttempts)
	}
	for try, err := range settled {
		if !errors.Is(err, store.ErrStepWaited) {
			t.Errorf("try %d of the close settled its document with %v, want %v: the first try used up the time of all", try+1, err, store.ErrStepWaited)
		}
	}
}
