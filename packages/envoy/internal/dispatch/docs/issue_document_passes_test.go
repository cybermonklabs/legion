//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

type queryHook struct {
	matches func(sql string) bool
	start   func(context.Context) context.Context
	end     func()
}

type hookedQueryKey struct{}

func (h *queryHook) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !h.matches(data.SQL) {
		return ctx
	}
	if h.start != nil {
		ctx = h.start(ctx)
	}
	return context.WithValue(ctx, hookedQueryKey{}, true)
}

func (h *queryHook) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(hookedQueryKey{}) != nil && h.end != nil {
		h.end()
	}
}

func readsOwedWork(sql string) bool {
	return strings.HasPrefix(strings.TrimSpace(sql), "select") && strings.Contains(sql, "doc_settlements_pending")
}

func listsOwedWork(sql string) bool {
	return readsOwedWork(sql) && strings.Contains(sql, "issue_key")
}

func newIssuePassService(t *testing.T, tracer pgx.QueryTracer) *Service {
	t.Helper()
	database := storetest.Open(t)
	if tracer != nil {
		database = storetest.TracedStore(t, database, tracer)
	}
	deps := testServiceDeps(database)
	deps.Settle, deps.TestHooks, deps.IssueSettleBudget = time.Hour, true, time.Minute
	return newSeamService(t, deps)
}

func createIssueDocuments(t *testing.T, service *Service, count int) []string {
	t.Helper()
	documents := make([]string, count)
	for index := range documents {
		documents[index] = createIssueDocument(t, service.store, 1, "# Settled")
	}
	slices.Sort(documents)
	return documents
}

func seedSettled(t *testing.T, service *Service, markdown string, documents ...string) {
	t.Helper()
	for _, document := range documents {
		seedServiceText(t, service, document, markdown)
		settleCurrentGeneration(t, service, document)
	}
}

func typeUnstored(t *testing.T, service *Service, artifactID, markdown string) {
	t.Helper()
	author := model.Actor{Kind: "user", ID: "typing-author"}
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("open the document to type in it: %v", err)
	}
	service.addConnection(artifactID, 1, author)
	editAsPeer(t, service, artifactID, appendBlocks(t, markdown))
	service.removeConnection(artifactID, 1)
	if !service.hasDurableAppend(artifactID) {
		t.Fatal("the store has the edit already, want it held in this process")
	}
}

func holdEdit(t *testing.T, service *Service, artifactID, markdown string) (store func()) {
	t.Helper()
	if err := service.HoldRoomPersistence(artifactID, time.Hour); err != nil {
		t.Fatal(err)
	}
	release := func() { service.hooks.releasePersistenceHold(artifactID) }
	testcleanup.Add(t, release)
	typeUnstored(t, service, artifactID, markdown)
	return func() {
		release()
		waitForLandedAppends(t, service, artifactID)
	}
}

func requireOwes(t *testing.T, service *Service, artifactID string, want bool) {
	t.Helper()
	if owes, err := settlementPending(context.Background(), service.store.Pool, artifactID); err != nil || owes != want {
		t.Fatalf("document %s owes a settlement: %t, %v; want %t", artifactID, owes, err, want)
	}
}

func TestSettlingAnIssuesDocumentsAsksForThemAtOnce(t *testing.T) {
	t.Parallel()
	type sent struct{ settle, ask int64 }
	counts := map[int]sent{}
	for _, count := range []int{3, 30} {
		counter := &storetest.StatementCounter{}
		service := newIssuePassService(t, counter)
		documents := createIssueDocuments(t, service, count)
		ctx := context.Background()
		start := counter.Count()
		if err := service.SettleIssueDocuments(ctx, "DOC-1"); err != nil {
			t.Fatal(err)
		}
		settled := counter.Count()
		owes, err := IssueOwesSettlement(ctx, service.store.Pool, "DOC-1")
		if err != nil || owes {
			t.Fatalf("an issue of %d settled documents owes a settlement: %t, %v; want false", count, owes, err)
		}
		counts[count] = sent{settle: settled - start, ask: counter.Count() - settled}
		seedServiceText(t, service, documents[count-1], "Context.\n")
		if owes, err := IssueOwesSettlement(ctx, service.store.Pool, "DOC-1"); err != nil || !owes {
			t.Fatalf("an issue whose last document owes a settlement owes one: %t, %v; want true", owes, err)
		}
	}
	if counts[3] != counts[30] {
		t.Fatalf("statements with 3 settled documents: %+v, with 30: %+v; want the same", counts[3], counts[30])
	}
}

func TestSettlingAnIssuesDocumentsKeepsAnEditStoredWhileItAsks(t *testing.T) {
	t.Parallel()
	var store func()
	var once sync.Once
	service := newIssuePassService(t, &queryHook{matches: readsOwedWork, end: func() {
		if store != nil {
			once.Do(store)
		}
	}})
	documents := createIssueDocuments(t, service, 2)
	seedSettled(t, service, "Context.\n", documents...)
	store = holdEdit(t, service, documents[1], freshBlock)
	if err := service.SettleIssueDocuments(context.Background(), "DOC-1"); err != nil {
		t.Fatal(err)
	}
	if ask := blockAskOn(t, service, documents[1], "fresh"); ask.State != "open" {
		t.Fatalf("the question of the edit is %s, want open", ask.State)
	}
	requireOwes(t, service, documents[1], false)
}

func TestSettlingAnIssuesDocumentsWaitsForAnEditThatArrivesWhileAnotherSettles(t *testing.T) {
	t.Parallel()
	service := newIssuePassService(t, nil)
	documents := createIssueDocuments(t, service, 2)
	first, second := documents[0], documents[1]
	seedSettled(t, service, "Context.\n", second)
	seedServiceText(t, service, first, "Context.\n")
	service.AfterSettleLockForTest(onFirst(first, func() {
		if err := service.HoldRoomPersistence(second, 2*time.Second); err != nil {
			t.Error(err)
		}
		typeUnstored(t, service, second, freshBlock)
	}))
	if err := service.SettleIssueDocuments(context.Background(), "DOC-1"); err != nil {
		t.Fatal(err)
	}
	if ask := blockAskOn(t, service, second, "fresh"); ask.State != "open" {
		t.Fatalf("the question that arrived while the first document settled is %s, want open", ask.State)
	}
}

func TestSettlingAnIssuesDocumentsReachesACopyThatItsSettlementMarks(t *testing.T) {
	t.Parallel()
	service := newIssuePassService(t, nil)
	documents := createIssueDocuments(t, service, 4)
	copyBefore, source, copyAfter, asking := documents[0], documents[1], documents[2], documents[3]
	seedSettled(t, service, "Context.\n\n"+regionBlock, source, copyBefore, copyAfter)
	editAsBrowserPeer(t, service, source, 1, model.Actor{Kind: "user", ID: "typing-author"}, removeBlockWithID("region"))
	waitForLandedAppends(t, service, source)
	seedServiceText(t, service, asking, "Context.\n\n"+freshBlock)
	retracted := blockAskOn(t, service, source, "region").ID
	mark := latestEventID(t, service.store)

	if err := service.SettleIssueDocuments(context.Background(), "DOC-1"); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, event := range eventsAfter(t, service.store, mark) {
		if strings.HasPrefix(event.kind, "ask.") {
			got = append(got, event.kind+" "+event.id)
		}
	}
	want := []string{
		"ask.resolved " + retracted,
		"ask.opened " + blockAskOn(t, service, copyAfter, "region").ID,
		"ask.opened " + blockAskOn(t, service, asking, "fresh").ID,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the events of the settlement = %q, want %q", got, want)
	}
	requireOwes(t, service, copyBefore, true)
}

func TestSettlingAnIssuesDocumentsGoesOnPastOneThatFails(t *testing.T) {
	t.Parallel()
	service := newIssuePassService(t, nil)
	documents := createIssueDocuments(t, service, 2)
	stuck, asking := documents[0], documents[1]
	seedServiceText(t, service, stuck, "Context.\n")
	seedServiceText(t, service, asking, "Context.\n\n"+freshBlock)
	stopSettlementShort(service, stuck, func() bool { return true })
	if err := service.SettleIssueDocuments(context.Background(), "DOC-1"); err == nil {
		t.Fatal("settling an issue answered no error for a document that never settles")
	}
	requireOwes(t, service, stuck, true)
	requireOwes(t, service, asking, false)
	if ask := blockAskOn(t, service, asking, "fresh"); ask.State != "open" {
		t.Fatalf("the question of the document after the failed one is %s, want open", ask.State)
	}
}

func TestSettlingAnIssuesDocumentsGoesOnWhereEveryQueryForTheNextOneFails(t *testing.T) {
	t.Parallel()
	var failing atomic.Bool
	var failed atomic.Int32
	service := newIssuePassService(t, &queryHook{matches: listsOwedWork, start: func(ctx context.Context) context.Context {
		if !failing.Load() {
			return ctx
		}
		failed.Add(1)
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		return cancelled
	}})
	documents := createIssueDocuments(t, service, 3)
	seedServiceText(t, service, documents[0], "Context.\n")
	seedSettled(t, service, "Context.\n", documents[1])
	seedServiceText(t, service, documents[2], "Context.\n\n"+freshBlock)
	failing.Store(true)
	if err := service.SettleIssueDocuments(context.Background(), "DOC-1"); err != nil {
		t.Fatal(err)
	}
	if failed.Load() == 0 {
		t.Fatal("no query for the documents that owe work ran")
	}
	for _, document := range documents {
		requireOwes(t, service, document, false)
	}
	if ask := blockAskOn(t, service, documents[2], "fresh"); ask.State != "open" {
		t.Fatalf("the question behind the failed queries is %s, want open", ask.State)
	}
}

func TestSettlingAnIssuesDocumentsSettlesARetiredOneAndLeavesADeletedOne(t *testing.T) {
	t.Parallel()
	service := newIssuePassService(t, nil)
	documents := createIssueDocuments(t, service, 2)
	retired, deleted := documents[0], documents[1]
	seedServiceText(t, service, retired, "Context.\n")
	seedServiceText(t, service, deleted, "Context.\n")
	retireAsItStands(t, service.store, retired, "the first document")
	if err := deleteDocument(context.Background(), service.store, "DOC-1", deleted); err != nil {
		t.Fatal(err)
	}
	if err := service.SettleIssueDocuments(context.Background(), "DOC-1"); err != nil {
		t.Fatal(err)
	}
	requireOwes(t, service, retired, false)
	requireOwes(t, service, deleted, true)
}

func askStateWriteOpens(t *testing.T, service *Service, ctx context.Context, asks []asks.Ask, late *LateStates, copies CopyWrite) []string {
	t.Helper()
	var opened []string
	service.afterForkRead = func(room string) { opened = append(opened, room) }
	defer func() { service.afterForkRead = nil }()
	if err := service.WriteIssueAskStates(ctx, "DOC-1", asks, model.Actor{Kind: "user", ID: "closer"}, late, copies); err != nil {
		t.Fatalf("write the issue's ask states: %v", err)
	}
	slices.Sort(opened)
	return opened
}

func discardedAskStateWriteOpens(t *testing.T, service *Service, asks []asks.Ask, late *LateStates, copies CopyWrite) []string {
	t.Helper()
	tx, ledger := joinProbe(t, service)
	defer func() {
		ledger.Discard()
		_ = tx.Rollback(context.Background())
	}()
	return askStateWriteOpens(t, service, ledger.ReadContext(context.Background()), asks, late, copies)
}

func closeAskStates(t *testing.T, service *Service, asks []asks.Ask) (opened, owing []string) {
	t.Helper()
	_, ledger := joinProbe(t, service)
	opened = askStateWriteOpens(t, service, ledger.ReadContext(context.Background()), asks, nil, CopiesAtSettlement)
	owing = ledger.owedSettlements
	if err := ledger.Commit(context.Background()); err != nil {
		t.Fatalf("commit the states of the questions that end: %v", err)
	}
	for _, document := range owing {
		requireOwes(t, service, document, true)
	}
	return opened, owing
}

func changeIndex(t *testing.T, service *Service, statement, artifactID string) {
	t.Helper()
	if changed, err := service.store.Pool.Exec(context.Background(), statement, artifactID); err != nil || changed.RowsAffected() == 0 {
		t.Fatalf("%s changed %d rows: %v", statement, changed.RowsAffected(), err)
	}
}

func TestWritingIssueAskStatesOpensOnlyTheDocumentsThatCanShowThem(t *testing.T) {
	t.Parallel()
	counter := &storetest.StatementCounter{}
	service := newIssuePassService(t, counter)
	documents := createIssueDocuments(t, service, 8)
	source, copied, behind, unindexed, unsettled, nothing, retired, empty := documents[0], documents[1], documents[2], documents[3], documents[4], documents[5], documents[6], documents[7]
	elsewhere := createIssueDocument(t, service.store, 2, "# Settled")
	closer := model.Actor{Kind: "user", ID: "closer"}
	seedSettled(t, service, "Context.\n\n"+regionBlock, source)
	seedSettled(t, service, "Context.\n\n"+regionBlock+"\n"+transportBlock, copied, behind, unindexed)
	seedSettled(t, service, "Context.\n\n"+regionBlock, retired, elsewhere)
	seedSettled(t, service, "Context.\n\n"+freshBlock, nothing)
	seedSettled(t, service, "", empty)
	seedServiceText(t, service, unsettled, "Context.\n")
	retireAsItStands(t, service.store, retired, "the retired copy")
	changeIndex(t, service, `delete from document_blocks where artifact_id = $1 and block_id = 'region'`, behind)
	changeIndex(t, service, `delete from document_indexed_versions where artifact_id = $1 and version = (select max(number) from artifact_versions where artifact_id = $1)`, behind)
	for _, cleared := range []string{copied, behind, nothing} {
		changeIndex(t, service, `update document_block_versions set version = null where artifact_id = $1`, cleared)
	}
	changeIndex(t, service, `delete from document_blocks where artifact_id = $1`, unindexed)
	region := withdrawnAsk(blockAskOn(t, service, source, "region"), closer)

	withoutBlock := region
	withoutBlock.BlockID = nil
	_, ledger := joinProbe(t, service)
	before := counter.Count()
	if opened := askStateWriteOpens(t, service, ledger.ReadContext(context.Background()), []asks.Ask{withoutBlock}, nil, CopiesNow); len(opened) != 0 || counter.Count() != before {
		t.Errorf("a question with no block opened %q and sent %d statements, want none", opened, counter.Count()-before)
	}
	if opened, want := discardedAskStateWriteOpens(t, service, nil, &LateStates{Ended: []asks.Ask{region}}, CopiesNow), []string{behind, unindexed, unsettled}; !slices.Equal(opened, want) {
		t.Errorf("a repair with no open question opened %q, want %q: the document whose latest version was never indexed, the one with text and no block in the index, and the one that owes a settlement", opened, want)
	}
	if opened, want := discardedAskStateWriteOpens(t, service, []asks.Ask{region}, nil, CopiesNow), []string{source, copied, behind, unindexed, unsettled}; !slices.Equal(opened, want) {
		t.Errorf("a question's state opened %q, want %q: the documents that can show it", opened, want)
	}

	opened, owing := closeAskStates(t, service, []asks.Ask{region})
	if want := []string{source}; !slices.Equal(opened, want) {
		t.Errorf("a question that ends opened %q, want %q: the document that asks it", opened, want)
	}
	if want := []string{copied, behind, unindexed, unsettled}; !slices.Equal(owing, want) {
		t.Errorf("a question that ends left %q a settlement, want %q: the other documents that can show it", owing, want)
	}
	for _, document := range []string{nothing, retired, empty} {
		requireOwes(t, service, document, false)
	}

	writeIssueAskStates(t, service, []asks.Ask{region}, closer, nil)
	for _, document := range append(documents, elsewhere) {
		shown := strings.Contains(storedMarkdown(t, service.store, document), `state="resolved"`)
		if want := slices.Contains([]string{source, copied, behind, unindexed}, document); shown != want {
			t.Errorf("document %d of the issue shows the question as resolved: %t, want %t", slices.Index(documents, document), shown, want)
		}
	}
}

func TestAnIssuesDocumentsAreFoundWithoutTheIndexRowsOfOtherIssues(t *testing.T) {
	t.Parallel()
	service := newIssuePassService(t, nil)
	documents := createIssueDocuments(t, service, 40)
	seedSettled(t, service, "Context.\n", documents...)
	for _, seed := range []string{
		`insert into issues (key, project_key, number, title, created_by, rank)
			select 'DOC-' || n, 'DOC', n, 'Small', '{"kind":"user","id":"alice"}', 'V' || lpad(n::text, 6, '0') from generate_series(1001, 3000) n`,
		`insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			select 'DOC-' || n, 'DOC', 'small', 'small.md', 'doc', '{"kind":"user","id":"alice"}'::jsonb from generate_series(1001, 3000) n`,
		`insert into document_block_versions (artifact_id, version) select id, 1 from artifacts where slug = 'small'`,
		`insert into document_indexed_versions (artifact_id, version) select id, 1 from artifacts where slug = 'small'`,
		`analyze issues, artifacts, document_block_versions, document_indexed_versions`,
	} {
		if _, err := service.store.Pool.Exec(context.Background(), seed); err != nil {
			t.Fatalf("seed the documents of other issues: %v", err)
		}
	}
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		plan := explainPage(t, service.store, mode, loopStatement{sql: issueDocumentsToShow, args: []any{"DOC-1", "{}", "{region}"}})
		if plan.root.ActualRows != 0 {
			t.Errorf("under %s the question opens %v documents, want none, since no document holds it", mode, plan.root.ActualRows)
		}
		for _, table := range []string{"document_block_versions", "document_indexed_versions"} {
			if read, scans := plan.rowsRead(table); read > float64(len(documents)) {
				t.Errorf("under %s the query reads %v rows of %s in %v, want at most one for each of the issue's %d documents", mode, read, table, scans, len(documents))
			}
		}
	}
}

func TestTheCostOfFindingAnIssuesDocumentsDoesNotMultiplyItsQuestionsByItsDocuments(t *testing.T) {
	t.Parallel()
	service := newIssuePassService(t, nil)
	documents := createIssueDocuments(t, service, 40)
	seedSettled(t, service, "Context.\n\n"+regionBlock, documents[0])
	seedSettled(t, service, "Context.\n", documents[1:]...)
	region := withdrawnAsk(blockAskOn(t, service, documents[0], "region"), model.Actor{Kind: "user", ID: "closer"})
	for _, document := range documents {
		changeIndex(t, service, `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select $1::uuid, 'text-' || n, $1::text || '#text-' || n, 'paragraph', '', '', 1, now() from generate_series(1, 200) n`, document)
	}
	asked := []asks.Ask{region}
	for index := range 50_000 {
		block := fmt.Sprintf("question-%d", index)
		asked = append(asked, asks.Ask{ID: block, State: "resolved", BlockID: &block})
	}
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		t.Run(mode, func(t *testing.T) {
			tx, _ := joinProbe(t, service)
			for _, setting := range []string{`set local plan_cache_mode = ` + mode, `set local statement_timeout = '2s'`} {
				if _, err := tx.Exec(context.Background(), setting); err != nil {
					t.Fatalf("%s: %v", setting, err)
				}
			}
			start := time.Now()
			listed, err := documentsToShow(context.Background(), tx, "DOC-1", asked)
			t.Logf("%d questions and %d documents of 200 blocks took %s", len(asked), len(documents), time.Since(start))
			if err != nil {
				t.Fatalf("list the documents of %d questions: %v", len(asked), err)
			}
			if want := documents[:1]; !slices.Equal(listed, want) {
				t.Errorf("the questions opened %q, want %q: the one document that holds one of them", listed, want)
			}
		})
	}
}

func TestWritingIssueAskStatesOpensADocumentThatItsTransactionSettled(t *testing.T) {
	t.Parallel()
	for name, copies := range map[string]CopyWrite{"copies now": CopiesNow, "copies at their settlement": CopiesAtSettlement} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service := newIssuePassService(t, nil)
			documents := createIssueDocuments(t, service, 4)
			settled, asking, source, copying := documents[0], documents[1], documents[2], documents[3]
			seedSettled(t, service, "Context.\n\n"+transportBlock, settled, asking, copying)
			seedSettled(t, service, "Context.\n\n"+regionBlock, source)
			region := withdrawnAsk(blockAskOn(t, service, source, "region"), model.Actor{Kind: "user", ID: "closer"})
			holdEdit(t, service, asking, freshBlock)
			holdEdit(t, service, copying, regionBlock)
			_, ledger := joinProbe(t, service)
			ctx := ledger.ReadContext(context.Background())
			if err := service.PrepareIssueClose(ctx, "DOC-1", nil); err != nil {
				t.Fatalf("settle the held edits in the transaction: %v", err)
			}
			asked := slices.Collect(maps.Values(ledger.Asks.Blocks(asking)))
			asked = slices.DeleteFunc(asked, func(ask asks.Ask) bool { return *ask.BlockID != "fresh" })
			if len(asked) != 1 {
				t.Fatalf("the settlement opened %d questions of the held edit, want one", len(asked))
			}
			asked[0].State = "resolved"
			if opened, want := askStateWriteOpens(t, service, ctx, append(asked, region), nil, copies), []string{asking, source, copying}; !slices.Equal(opened, want) {
				t.Fatalf("the questions opened %q, want %q: the document of the new question, that of the settled one, and the new copy", opened, want)
			}
			for document, block := range map[string]string{asking: "fresh", copying: "region"} {
				if markdown := ledger.live[document].rendered.Markdown; !strings.Contains(markdown, `#`+block+` urgency="med" multiple="false" state="resolved"`) {
					t.Errorf("the transaction left the document of a held edit as %q, want its question resolved", markdown)
				}
			}
		})
	}
}

func TestWritingIssueAskStatesOpensEveryDocumentForABlockIDThatNoIndexHolds(t *testing.T) {
	t.Parallel()
	service := newIssuePassService(t, nil)
	documents := createIssueDocuments(t, service, 3)
	source, copied, other := documents[0], documents[1], documents[2]
	long := strings.Replace(regionBlock, "#region", "#"+strings.Repeat("r", text.MaxBlockIDBytes+1), 1)
	seedSettled(t, service, long+"\n"+freshBlock, source, copied)
	seedSettled(t, service, transportBlock, other)
	closer := model.Actor{Kind: "user", ID: "closer"}
	asked := withdrawnAsk(blockAskOn(t, service, source, strings.Repeat("r", text.MaxBlockIDBytes+1)), closer)
	if opened := discardedAskStateWriteOpens(t, service, []asks.Ask{asked}, nil, CopiesNow); !slices.Equal(opened, documents) {
		t.Errorf("a question whose block id is in no index opened %q, want each document of the issue, %q", opened, documents)
	}
	if opened, owing := closeAskStates(t, service, []asks.Ask{asked}); !slices.Equal(opened, documents[:1]) || !slices.Equal(owing, documents[1:]) {
		t.Errorf("a question that ends and whose block id is in no index opened %q and left %q a settlement, want its own document %q opened and each other one left, %q",
			opened, owing, documents[:1], documents[1:])
	}
	writeIssueAskStates(t, service, []asks.Ask{asked}, closer, nil)
	for _, document := range []string{source, copied} {
		if markdown := storedMarkdown(t, service.store, document); !strings.Contains(markdown, `state="resolved"`) {
			t.Errorf("document %s shows %q, want the question as resolved", document, markdown)
		}
	}
}

func TestJoinedClosePreparationTakesOnlyTheDocumentsThatOweWork(t *testing.T) {
	t.Parallel()
	counts := map[int]int64{}
	for _, count := range []int{3, 30} {
		counter := &storetest.StatementCounter{}
		service := newIssuePassService(t, counter)
		documents := createIssueDocuments(t, service, count)
		seedSettled(t, service, "Context.\n", documents[1])
		if err := service.warmLiveDocument(context.Background(), documents[1]); err != nil {
			t.Fatal(err)
		}
		_, ledger := joinProbe(t, service)
		start := counter.Count()
		if err := service.PrepareIssueClose(ledger.ReadContext(context.Background()), "DOC-1", nil); err != nil {
			t.Fatalf("prepare an issue of %d settled documents: %v", count, err)
		}
		counts[count] = counter.Count() - start
		if joined := slices.Collect(maps.Keys(ledger.live)); len(joined) != 0 {
			t.Errorf("the close of %d settled documents joined %d of them, want none", count, len(joined))
		}
	}
	if counts[3] != counts[30] {
		t.Errorf("statements with 3 settled documents: %d, with 30: %d; want the same", counts[3], counts[30])
	}

	service := newIssuePassService(t, nil)
	documents := createIssueDocuments(t, service, 5)
	stored, held, changed, retired, settled := documents[0], documents[1], documents[2], documents[3], documents[4]
	seedSettled(t, service, "Context.\n", held, changed, settled)
	seedServiceText(t, service, stored, "Context.\n")
	seedServiceText(t, service, retired, "Context.\n")
	retireAsItStands(t, service.store, retired, "the fourth document")
	holdEdit(t, service, held, freshBlock)
	_, ledger := joinProbe(t, service)
	ctx := ledger.ReadContext(context.Background())
	if _, err := service.ApplyOps(ctx, changed, []model.EditOp{{Op: "insert", After: "end", Markdown: "Changed by the close.\n"}}, model.Actor{Kind: "user", ID: "closer"}, nil); err != nil {
		t.Fatalf("change a document in the transaction of the close: %v", err)
	}
	if err := service.PrepareIssueClose(ctx, "DOC-1", nil); err != nil {
		t.Fatalf("prepare the documents that owe work: %v", err)
	}
	var prepared []string
	for _, document := range documents {
		if _, _, ready := ledger.PreparedDocumentMarkdown(document); ready {
			prepared = append(prepared, document)
		}
	}
	if want := []string{stored, held, changed}; !slices.Equal(prepared, want) {
		t.Fatalf("the close prepared %q, want %q: the stored edit, the held one and its own change", prepared, want)
	}
}

func TestJoinedClosePreparationKeepsAnEditStoredWhileItAsks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		matches func(string) bool
	}{
		{"while it lists the documents", listsOwedWork},
		{"while it reads whether the document owes a settlement", func(sql string) bool { return readsOwedWork(sql) && !listsOwedWork(sql) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var store func()
			var once sync.Once
			service := newIssuePassService(t, &queryHook{matches: row.matches, end: func() {
				if store != nil {
					once.Do(store)
				}
			}})
			document := createIssueDocuments(t, service, 1)[0]
			seedSettled(t, service, "Context.\n", document)
			store = holdEdit(t, service, document, freshBlock)
			_, ledger := joinProbe(t, service)
			if err := service.PrepareIssueClose(ledger.ReadContext(context.Background()), "DOC-1", nil); err != nil {
				t.Fatal(err)
			}
			if markdown, _, prepared := ledger.PreparedDocumentMarkdown(document); !prepared || !strings.Contains(markdown, "Should the copy ask this?") {
				t.Fatalf("the close prepared the document: %t, with the text %q; want the edit that was stored meanwhile", prepared, markdown)
			}
		})
	}
}

func TestAReopenFollowsTheDocumentsThatItsOwnTransactionVersionedOrReviewed(t *testing.T) {
	t.Parallel()
	service := newIssuePassService(t, nil)
	documents := createIssueDocuments(t, service, 3)
	versioned, reviewed := documents[0], documents[1]
	seedSettled(t, service, "Context.\n", documents...)
	seedServiceText(t, service, versioned, "Context.\n\nEdited since its version.\n")
	waitForLandedAppends(t, service, versioned)
	tx, ledger := joinProbe(t, service)
	ctx, editor := ledger.ReadContext(context.Background()), model.Actor{Kind: "user", ID: "editor"}
	version, err := service.SnapshotVersion(ctx, versioned, editor)
	if err != nil {
		t.Fatalf("write a version in the transaction: %v", err)
	}
	if err := recordPendingReview(ctx, tx, reviewed, model.ArtifactReview{ArtifactID: reviewed, Version: 1, State: "approved", Actor: editor}); err != nil {
		t.Fatalf("review in the transaction: %v", err)
	}
	followed, err := service.ClosedIssueVersions(ctx, "DOC-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	read := map[string]int{}
	for _, document := range followed {
		read[document.artifactID] = document.version.Number
	}
	stored, _, _ := latestDocumentVersion(t, service.store, reviewed)
	if want := map[string]int{versioned: version.Version.Number, reviewed: stored}; !maps.Equal(read, want) {
		t.Errorf("the reopen reads the versions %v, want %v: those of the two documents that its transaction wrote", read, want)
	}
}
