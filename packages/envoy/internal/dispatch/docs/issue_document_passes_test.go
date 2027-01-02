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

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
	counts := map[int]int64{}
	for _, count := range []int{3, 30} {
		counter := &storetest.StatementCounter{}
		service := newIssuePassService(t, counter)
		createIssueDocuments(t, service, count)
		start := counter.Count()
		if err := service.SettleIssueDocuments(context.Background(), "DOC-1"); err != nil {
			t.Fatal(err)
		}
		counts[count] = counter.Count() - start
	}
	if counts[3] != counts[30] {
		t.Fatalf("statements with 3 settled documents: %d, with 30: %d; want the same", counts[3], counts[30])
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

func changeIndex(t *testing.T, service *Service, statement, artifactID string) {
	t.Helper()
	if changed, err := service.store.Pool.Exec(context.Background(), statement, artifactID); err != nil || changed.RowsAffected() == 0 {
		t.Fatalf("%s changed %d rows: %v", statement, changed.RowsAffected(), err)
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
