//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // installs pmdoc's process-wide block schema.
func TestTheCopiesOfABlockOfEachWaitingTypeAreFound(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.BothWaitingSchema("poll"))
	if types := pmdoc.WaitingTypes(); !slices.Equal(types, []string{"ask", "poll"}) {
		t.Fatalf("the waiting types are %q, want ask then poll", types)
	}
	service, _ := newTestService(t)
	for _, typ := range []string{"ask", "poll"} {
		t.Run(typ, func(t *testing.T) {
			id := typ + "-block"
			block := ":::" + typ + "{#" + id + " urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"
			source := createIssueDocument(t, service.store, 1, "Context\n\n"+block)
			copied := createIssueDocument(t, service.store, 1, "Copy\n\n"+block)
			ctx := context.Background()
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(ctx)
			issue := "DOC-1"
			found, err := copiesOf(ctx, tx, documentAsks{artifactID: source, owner: artifactOwner{IssueKey: &issue}, asks: []asks.Ask{{BlockID: &id}}})
			if err != nil {
				t.Fatalf("copiesOf: %v", err)
			}
			if !slices.Equal(found, []string{copied}) {
				t.Fatalf("copies of the %s block %s = %v, want only %s", typ, id, found, copied)
			}
		})
	}
}

func openAsksUnder(t *testing.T, service *Service, blockID string) []string {
	t.Helper()
	documents, err := readOpenAsksUnder(context.Background(), service, blockID)
	if err != nil {
		t.Fatal(err)
	}
	return documents
}

func pendingSettlements(t *testing.T, service *Service) int {
	t.Helper()
	var count int
	if err := service.store.Pool.QueryRow(context.Background(), `select count(*) from doc_settlements_pending`).Scan(&count); err != nil {
		t.Fatalf("count pending settlements: %v", err)
	}
	return count
}

func TestThreeCopiesOfARetractedAskShareTheOneAskTheFirstOpens(t *testing.T) {
	t.Parallel()
	service, original := newTestService(t)
	shared := ":::ask{#shared urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"
	seedServiceText(t, service, original, "Context\n\n"+shared)
	settleCurrentGeneration(t, service, original)
	var source string
	if err := service.store.Pool.QueryRow(context.Background(), `select id::text from asks where block_artifact_id = $1`, original).Scan(&source); err != nil {
		t.Fatalf("read the source ask: %v", err)
	}
	copies := make([]string, 3)
	for index := range copies {
		copies[index] = createIssueDocument(t, service.store, 1, "# Copy")
		seedServiceText(t, service, copies[index], shared)
		settleCurrentGeneration(t, service, copies[index])
		requireCopiedStates(t, service, copies[index], `copied_from="`+source+`"`)
	}
	editLiveTree(t, service, original, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = tree.Children[:1]
		return tree
	})
	settleCurrentGeneration(t, service, original)

	testwait.Until(t, "one open ask under shared, on a copy that the other two name, and no settlement pending", func() (string, bool) {
		open := openAsksUnder(t, service, "shared")
		shown := map[string]string{}
		for _, copy := range copies {
			shown[copy] = asAgentReadsIt(t, service, copy)
		}
		pending := pendingSettlements(t, service)
		return fmt.Sprintf("open asks under shared = %v, pending settlements = %d; copies:\n%v", open, pending, shown),
			len(open) == 1 && pending == 0 && sharesOneAsk(t, service, copies, open[0], shown)
	})
}

func askUnderShared(t *testing.T, service *Service, question string, artifactID string) string {
	t.Helper()
	seedServiceText(t, service, artifactID, "Context\n\n:::ask{#shared urgency=\"med\" multiple=\"false\"}\n"+question+"\n:::\n")
	settleCurrentGeneration(t, service, artifactID)
	var id string
	if err := service.store.Pool.QueryRow(context.Background(), `select id::text from asks where block_artifact_id = $1`, artifactID).Scan(&id); err != nil {
		t.Fatalf("read the question of document %s: %v", artifactID, err)
	}
	return id
}

func TestTheSourcesOfACopyAreTheQuestionsOfItsIssuesOtherDocuments(t *testing.T) {
	t.Parallel()
	service, first := newTestService(t)
	deleted := createIssueDocument(t, service.store, 1, "# Deleted")
	copied := createIssueDocument(t, service.store, 1, "# Copy")
	want := []string{askUnderShared(t, service, "Which region?", first), askUnderShared(t, service, "Which zone?", deleted)}
	askUnderShared(t, service, "Which rack?", copied)
	askUnderShared(t, service, "Which row?", createIssueDocument(t, service.store, 2, "# Of another issue"))
	ctx := context.Background()
	if _, err := service.store.Pool.Exec(ctx, `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) values ($1, now(), '{"kind":"user","id":"alice"}', 1)
	`, deleted); err != nil {
		t.Fatalf("delete a document: %v", err)
	}
	issue := "DOC-1"
	query, ownerKey := copiedAskSourcesQuery(ctx, artifactOwner{IssueKey: &issue})
	rows, err := service.store.Pool.Query(ctx, query, []string{"shared"}, copied, ownerKey)
	if err != nil {
		t.Fatalf("read the sources: %v", err)
	}
	got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		values, err := row.Values()
		if err != nil {
			return "", err
		}
		return fmt.Sprint(values[0]), nil
	})
	if err != nil {
		t.Fatalf("read the sources: %v", err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the sources of the copy are %v, want %v: the questions of the first and of the deleted document", got, want)
	}
}

func TestTheSourceOfACopyIsReadWithoutTheOtherDocumentsOfItsIssue(t *testing.T) {
	t.Parallel()
	service, original := newTestService(t)
	askUnderShared(t, service, "Which region?", original)
	copied := createIssueDocument(t, service.store, 1, "# Copy")
	ctx := context.Background()
	for _, seed := range []string{
		`insert into issues (key, project_key, number, title, created_by, rank)
			select 'DOC-' || n, 'DOC', n, 'Small', '{"kind":"user","id":"alice"}', 'V' || lpad(n::text, 6, '0') from generate_series(1001, 1800) n`,
		`insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			select 'DOC-' || n, 'DOC', 'small', 'small.md', 'doc', '{"kind":"user","id":"alice"}'::jsonb from generate_series(1001, 1800) n`,
		`insert into asks (issue_key, block_artifact_id, block_id, author, question)
			select issue_key, id, 'small', '{"kind":"user","id":"alice"}', 'Which size?' from artifacts where slug = 'small'`,
		`insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			select 'DOC-1', 'DOC', 'plain-' || n, 'plain.md', 'doc', '{"kind":"user","id":"alice"}'::jsonb from generate_series(1, 60) n`,
		`analyze issues, artifacts, asks`,
	} {
		if _, err := service.store.Pool.Exec(ctx, seed); err != nil {
			t.Fatalf("seed the documents: %v", err)
		}
	}
	issue := "DOC-1"
	query, ownerKey := copiedAskSourcesQuery(ctx, artifactOwner{IssueKey: &issue})
	for _, mode := range []string{"force_generic_plan", "force_custom_plan"} {
		plan := explainPage(t, service.store, mode, loopStatement{sql: query, args: []any{"{shared}", copied, ownerKey}})
		if plan.root.ActualRows != 1 {
			t.Errorf("under %s the copy has %v sources, want the one question of the first document", mode, plan.root.ActualRows)
		}
		if read, scans := plan.rowsRead("artifacts"); read > 5 {
			t.Errorf("under %s the read of one copy's source reads %v documents in %v, want at most 5 of the issue's 62", mode, read, scans)
		}
		if read, scans := plan.rowsRead("asks"); read > 1 {
			t.Errorf("under %s the read of one copy's source reads %v questions in %v, want the issue's only one of the 801", mode, read, scans)
		}
	}
}

func sharesOneAsk(t *testing.T, service *Service, copies []string, opener string, shown map[string]string) bool {
	t.Helper()
	if !slices.Contains(copies, opener) {
		return false
	}
	var ask string
	if err := service.store.Pool.QueryRow(context.Background(), `select id::text from asks where block_artifact_id = $1 and block_id = 'shared'`, opener).Scan(&ask); err != nil {
		t.Fatalf("read the copy's own ask: %v", err)
	}
	for _, copy := range copies {
		if copy == opener {
			if strings.Contains(shown[copy], "copied_from") {
				return false
			}
			continue
		}
		if !strings.Contains(shown[copy], `copied_from="`+ask+`"`) || asksOn(t, service, copy) != 0 {
			return false
		}
	}
	return true
}

func settlementBarrier(t *testing.T, service *Service, n int) func(string) {
	t.Helper()
	var mu sync.Mutex
	arrived := 0
	return func(string) {
		mu.Lock()
		arrived++
		mu.Unlock()
		var unread error
		if err := testwait.InHelper(t.Name(), "every settlement to reach the barrier or the copy lock", func() bool {
			var waiting int
			waiting, unread = storetest.CountLockWaits(context.Background(), service.store, copyLockWait)
			mu.Lock()
			defer mu.Unlock()
			return unread != nil || arrived+waiting >= n
		}); err != nil || unread != nil {
			t.Errorf("settlements never all reached the barrier or the copy lock: %v", errors.Join(err, unread))
		}
	}
}

func TestThreeProjectCopiesOfARetractedAskSettlingAtOnceShareOneAsk(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	service.settle = time.Hour
	shared := ":::ask{#shared urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"
	original := createProjectDocument(t, service.store, "# Original")
	seedServiceText(t, service, original, "Context\n\n"+shared)
	settleCurrentGeneration(t, service, original)
	var source string
	if err := service.store.Pool.QueryRow(context.Background(), `select id::text from asks where block_artifact_id = $1`, original).Scan(&source); err != nil {
		t.Fatalf("read the source ask: %v", err)
	}
	copies := make([]string, 3)
	for index := range copies {
		copies[index] = createProjectDocument(t, service.store, "# Copy")
		seedServiceText(t, service, copies[index], shared)
		settleCurrentGeneration(t, service, copies[index])
		requireCopiedStates(t, service, copies[index], `copied_from="`+source+`"`)
	}
	editLiveTree(t, service, original, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = tree.Children[:1]
		return tree
	})
	settleCurrentGeneration(t, service, original)
	if pending := pendingSettlements(t, service); pending != 3 {
		t.Fatalf("pending settlements after the retraction = %d, want the three copies'", pending)
	}

	generations := make([]uint64, len(copies))
	for index, copy := range copies {
		generations[index] = roomGeneration(t, service, copy)
	}
	service.afterSettleLock = settlementBarrier(t, service, len(copies))
	service.afterSettleReconcile = settlementBarrier(t, service, len(copies))
	var settling sync.WaitGroup
	for index, copy := range copies {
		settling.Go(func() { service.settleRoom(copy, generations[index]) })
	}
	settling.Wait()
	service.afterSettleLock, service.afterSettleReconcile = nil, nil

	open := openAsksUnder(t, service, "shared")
	shown := map[string]string{}
	for _, copy := range copies {
		shown[copy] = asAgentReadsIt(t, service, copy)
	}
	pending := pendingSettlements(t, service)
	if len(open) != 1 || pending != 0 || !sharesOneAsk(t, service, copies, open[0], shown) {
		t.Fatalf("open asks under shared = %v, pending settlements = %d, want one open ask on a copy that the other two name, none pending; copies:\n%v", open, pending, shown)
	}
}

func TestAReadOfAnAsksPastNamesTheEventThatDoesNotDecode(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var event int64
	if err := tx.QueryRow(t.Context(), `
		insert into events (seq, type, actor, payload, notify)
		values (0, 'ask.opened', '{"kind":"user","id":"alice"}', '{"id":"a-1","options":7}', false) returning id
	`).Scan(&event); err != nil {
		t.Fatalf("insert an ask event that does not decode: %v", err)
	}
	_, history := askHistories(t.Context(), tx, []string{"a-1"})
	_, _, prior := asks.BeforeRemovalUnchecked(t.Context(), tx, "a-1")
	for read, err := range map[string]error{"the histories of copied asks": history, "the ask before its block's removal": prior} {
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("event %d (ask.opened)", event)) {
			t.Errorf("%s: %v, want an error that names event %d and its type", read, err, event)
		}
	}
}
