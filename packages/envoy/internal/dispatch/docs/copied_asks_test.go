package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const copiedAsksDocument = "Context\n\n" +
	":::ask{#copy-answered urgency=\"med\" multiple=\"false\"}\nShip on Monday?\n\n- Yes: Monday.\n- No: Later.\n:::\n\n" +
	":::ask{#copy-resolved urgency=\"med\" multiple=\"false\"}\nWrite the changelog?\n:::\n\n" +
	":::ask{#copy-open urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"

// copiedAskSource settles document's three ask blocks, answers the first and resolves the second
// as their routes store them - on each ask's node and its row (answerAskOnItsNode,
// resolveAskOnItsNode) - and returns the block ids' asks.
func copiedAskSource(t *testing.T, service *Service, document string) map[string]string {
	t.Helper()
	seedServiceText(t, service, document, copiedAsksDocument)
	settleCurrentGeneration(t, service, document)
	ctx := context.Background()
	ids := map[string]string{}
	rows, err := service.store.Pool.Query(ctx, `select block_id, id::text from asks where block_artifact_id = $1`, document)
	if err != nil {
		t.Fatalf("read source asks: %v", err)
	}
	for rows.Next() {
		var block, id string
		if err := rows.Scan(&block, &id); err != nil {
			t.Fatalf("scan source ask: %v", err)
		}
		ids[block] = id
	}
	rows.Close()
	if len(ids) != 3 {
		t.Fatalf("source asks = %v, want three", ids)
	}
	answerAskOnItsNode(t, service, ids["copy-answered"], model.AskAnswer{User: "alice", Selected: []string{"Yes"}, At: time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)})
	resolveAskOnItsNode(t, service, ids["copy-resolved"], model.AskResolution{Kind: "resolved", Reason: "Waived.", Actor: model.Actor{Kind: "user", ID: "alice"}, At: time.Now().UTC()})
	return ids
}

// answerAskOnItsNode answers the ask askID with answer as the answer route stores it: through the
// one writer of an ask's answer state (asks.Settle), on the ask's node and its row, in a
// transaction of its own. It writes no block: the route's write of the block's kept state
// (KeepAskBlockInStep) is no part of what the copy tests read.
func answerAskOnItsNode(t *testing.T, service *Service, askID string, answer model.AskAnswer) {
	t.Helper()
	change := asks.Answered(answer)
	change.Who, change.At = model.Actor{Kind: "user", ID: answer.User}, answer.At
	settleAskOnItsNode(t, service, askID, change)
}

// resolveAskOnItsNode resolves the ask askID with resolution as the resolve route stores it, on
// the ask's node and its row (answerAskOnItsNode).
func resolveAskOnItsNode(t *testing.T, service *Service, askID string, resolution model.AskResolution) {
	t.Helper()
	change := asks.Resolved(resolution)
	change.Who, change.At = resolution.Actor, resolution.At
	settleAskOnItsNode(t, service, askID, change)
}

// settleAskOnItsNode writes change on the ask askID through asks.Settle in a transaction of its own.
func settleAskOnItsNode(t *testing.T, service *Service, askID string, change asks.Change) {
	t.Helper()
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the answer state's write: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := asks.Settle(ctx, tx, askID, change); err != nil {
		t.Fatalf("write the answer state of ask %s: %v", askID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the answer state's write: %v", err)
	}
}

func asksOn(t *testing.T, service *Service, document string) int {
	t.Helper()
	var count int
	if err := service.store.Pool.QueryRow(context.Background(), `select count(*) from asks where block_artifact_id = $1`, document).Scan(&count); err != nil {
		t.Fatalf("count asks: %v", err)
	}
	return count
}

// requireCopiedStates fails t unless the document, as an agent reads it (asAgentReadsIt): its
// markdown and one line per entry of its asks member, holds each of want.
func requireCopiedStates(t *testing.T, service *Service, document string, want ...string) {
	t.Helper()
	text := asAgentReadsIt(t, service, document)
	for _, part := range want {
		if !strings.Contains(text, part) {
			t.Fatalf("copy text lacks %q:\n%s", part, text)
		}
	}
}

// documentAddress is the address settlement names a copy's source document by (refs.ArtifactRef).
func documentAddress(t *testing.T, service *Service, document string) string {
	t.Helper()
	var issueKey *string
	var project, slug, kind string
	var primary bool
	if err := service.store.Pool.QueryRow(context.Background(), `
		select issue_key, coalesce(project_key, ''), slug, kind, is_primary from artifacts where id = $1
	`, document).Scan(&issueKey, &project, &slug, &kind, &primary); err != nil {
		t.Fatalf("read the source document's address: %v", err)
	}
	return refs.ArtifactRef(issueKey, project, nil, slug, kind, primary)
}

// copiedFrom is how the asks entry of a copy names source, the ask copied from, on document.
func copiedFrom(t *testing.T, service *Service, source, document string) string {
	t.Helper()
	return `copied_from="` + source + `" copied_from_document="` + documentAddress(t, service, document) + `"`
}

// copiedSourceStates are the asks entries of a copy of copiedAsksDocument showing the states
// copiedAskSource leaves its sources on original in, each naming its source ask and document.
func copiedSourceStates(t *testing.T, service *Service, original string, asks map[string]string) []string {
	t.Helper()
	return []string{
		`#copy-answered state="answered" answered_by="alice" answered_at="2026-10-08T12:00:00Z" selected=["Yes"] ` + copiedFrom(t, service, asks["copy-answered"], original) + "\n",
		`#copy-resolved state="resolved" ` + copiedFrom(t, service, asks["copy-resolved"], original) + "\n",
		`#copy-open state="open" ` + copiedFrom(t, service, asks["copy-open"], original) + "\n",
	}
}

// A second document of the same issue written with the first's ask blocks (the spec seed's write,
// SeedText) opens no ask: each block shows the state and answer of the ask it was copied from and
// names it, and a later settlement of the copy shows a later answer to its source.
func TestADocumentCopiedOnItsIssueShowsItsSourcesAsksAndOpensNone(t *testing.T) {
	t.Parallel()
	service, original := newTestService(t)
	service.settle = stagedAhead
	asks := copiedAskSource(t, service, original)
	copied := createIssueDocument(t, service.store, 1, "# Copy")
	seedServiceText(t, service, copied, copiedAsksDocument)
	settleCurrentGeneration(t, service, copied)
	if count := asksOn(t, service, copied); count != 0 {
		t.Fatalf("the copy opened %d asks, want none", count)
	}
	requireCopiedStates(t, service, copied, copiedSourceStates(t, service, original, asks)...)

	region := "us-east-1"
	answerAskOnItsNode(t, service, asks["copy-open"], model.AskAnswer{User: "bob", Selected: []string{}, Text: &region, At: time.Date(2026, 10, 9, 9, 0, 0, 0, time.UTC)})
	editLiveTree(t, service, copied, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children[0].Children[0].Text = "Context, revisited"
		return tree
	})
	settleCurrentGeneration(t, service, copied)
	requireCopiedStates(t, service, copied,
		`#copy-open state="answered" answered_by="bob" answered_at="2026-10-09T09:00:00Z" selected=[] answer="us-east-1" `+copiedFrom(t, service, asks["copy-open"], original)+"\n")
	if count := asksOn(t, service, copied); count != 0 {
		t.Fatalf("the copy opened %d asks after its source was answered, want none", count)
	}
}

// A copy names its source's document as the source ask's node holds it - the far end of the ask's
// part_of, the record of where the ask is - and not as the source's row names it: once a claim of
// the node's part_of states it part of another document of the issue, a copy settled after that
// names the other document. A source whose row names no node yet, which the boot step's backfill
// marks, has no part_of to read, and its copy names the document its row does.
func TestACopysSourceDocumentIsTheSourceAsksPartOf(t *testing.T) {
	t.Parallel()
	service, original := newTestService(t)
	service.settle = time.Hour
	ctx := context.Background()
	source := copiedAskSource(t, service, original)["copy-open"]
	elsewhere := createIssueDocument(t, service.store, 1, "# Elsewhere")
	var elsewhereKey string
	if err := service.store.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1`, elsewhere).Scan(&elsewhereKey); err != nil {
		t.Fatalf("read the other document's address: %v", err)
	}
	arms, params, err := graphstore.WriteArms(1, nil, nil, []graphstore.Claim{{
		FromKind: graphstore.KindAsk, FromID: source, Kind: graphstore.TuplePartOf,
		ToKind: graphstore.KindArtifact, ToID: elsewhereKey,
		At: time.Now().UTC(), Who: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: graphstore.NoEvent,
	}})
	if err != nil {
		t.Fatalf("build the move of the source ask's node: %v", err)
	}
	if _, err := service.store.Pool.Exec(ctx, "with "+arms+"\nselect 1", params...); err != nil {
		t.Fatalf("state the source ask's node part of the other document: %v", err)
	}
	openCopyOf := func(document string) string {
		return `#copy-open state="open" ` + copiedFrom(t, service, source, document) + "\n"
	}

	copied := createIssueDocument(t, service.store, 1, "# Copy")
	seedServiceText(t, service, copied, copiedAsksDocument)
	settleCurrentGeneration(t, service, copied)
	requireCopiedStates(t, service, copied, openCopyOf(elsewhere))

	if _, err := service.store.Pool.Exec(ctx, `update asks set node_kind = null, node_address = null where id = $1::uuid`, source); err != nil {
		t.Fatalf("leave the source ask's row naming no node: %v", err)
	}
	editLiveTree(t, service, copied, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children[0].Children[0].Text = "Context, revisited"
		return tree
	})
	settleCurrentGeneration(t, service, copied)
	requireCopiedStates(t, service, copied, openCopyOf(original))
}

// openAskBlocksOn is the block ids of document's open asks, in order.
func openAskBlocksOn(t *testing.T, service *Service, document string) string {
	t.Helper()
	var blocks *string
	if err := service.store.Pool.QueryRow(context.Background(), `
		select string_agg(block_id, ',' order by block_id) from asks where block_artifact_id = $1 and state = 'open'
	`, document).Scan(&blocks); err != nil {
		t.Fatalf("read the document's open asks: %v", err)
	}
	if blocks == nil {
		return ""
	}
	return *blocks
}

// A second document of an issue that uses the first's block id and question for a question of its
// own, with other options, is no copy: it asks something else, and opens its own ask.
func TestABlockAskingTheSameQuestionWithOtherOptionsUnderTheSameIDOpensItsOwnAsk(t *testing.T) {
	t.Parallel()
	service, original := newTestService(t)
	service.settle = stagedAhead
	seedServiceText(t, service, original, ":::ask{#decision urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- REST: Matches the platform.\n- gRPC: Streams.\n:::\n")
	settleCurrentGeneration(t, service, original)
	second := createIssueDocument(t, service.store, 1, "# Second")
	seedServiceText(t, service, second, ":::ask{#decision urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- NATS: Already deployed.\n- Kafka: Durable.\n:::\n")
	settleCurrentGeneration(t, service, second)
	if blocks := openAskBlocksOn(t, service, second); blocks != "decision" {
		t.Fatalf("the second document's open asks = %q, want its own decision", blocks)
	}
	text, err := service.Text(context.Background(), second)
	if err != nil {
		t.Fatalf("read the second document: %v", err)
	}
	if strings.Contains(text, "copied_from") {
		t.Fatalf("the second document names a source it was not copied from:\n%s", text)
	}
}

// A block cut from one document and pasted into another is no copy: settlement retracted the ask
// its first document indexed when the block left it, so the second opens an ask of its own.
func TestABlockMovedFromADocumentWhoseAskSettlementRetractedOpensItsOwnAsk(t *testing.T) {
	t.Parallel()
	service, original := newTestService(t)
	service.settle = stagedAhead
	moved := ":::ask{#moved urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"
	seedServiceText(t, service, original, "Context\n\n"+moved)
	settleCurrentGeneration(t, service, original)
	editLiveTree(t, service, original, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = tree.Children[:1]
		return tree
	})
	settleCurrentGeneration(t, service, original)
	var resolution string
	if err := service.store.Pool.QueryRow(context.Background(), `
		select state || ' ' || coalesce(resolution->>'kind', '') from asks where block_artifact_id = $1 and block_id = 'moved'
	`, original).Scan(&resolution); err != nil {
		t.Fatalf("read the moved block's first ask: %v", err)
	}
	if resolution != "resolved retracted" {
		t.Fatalf("the first document's ask = %q, want it retracted by settlement", resolution)
	}
	pasted := createIssueDocument(t, service.store, 1, "# Pasted")
	seedServiceText(t, service, pasted, moved)
	settleCurrentGeneration(t, service, pasted)
	if blocks := openAskBlocksOn(t, service, pasted); blocks != "moved" {
		t.Fatalf("the pasted document's open asks = %q, want its own moved", blocks)
	}
}

// A copied block whose question the copy rewords is a new question, and opens an ask.
func TestACopiedAskBlockRewordedOnTheCopyOpensAnAsk(t *testing.T) {
	t.Parallel()
	service, original := newTestService(t)
	service.settle = stagedAhead
	copiedAskSource(t, service, original)
	copied := createIssueDocument(t, service.store, 1, "# Copy")
	seedServiceText(t, service, copied, strings.Replace(copiedAsksDocument, "Which region?", "Which regions?", 1))
	settleCurrentGeneration(t, service, copied)
	if blocks := openAskBlocksOn(t, service, copied); blocks != "copy-open" || asksOn(t, service, copied) != 1 {
		t.Fatalf("the copy opened asks for %q, want only the reworded copy-open", blocks)
	}
}

// A project document copied from another of its project's documents opens no ask, while a
// document of another issue carrying the same block ids is no copy and opens its own.
func TestCopiedAskSourcesAreTheDocumentOwnersOwn(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	service.settle = stagedAhead
	original := createProjectDocument(t, service.store, "# Original")
	asks := copiedAskSource(t, service, original)
	copied := createProjectDocument(t, service.store, "# Copy")
	seedServiceText(t, service, copied, copiedAsksDocument)
	settleCurrentGeneration(t, service, copied)
	if count := asksOn(t, service, copied); count != 0 {
		t.Fatalf("the project copy opened %d asks, want none", count)
	}
	requireCopiedStates(t, service, copied, copiedSourceStates(t, service, original, asks)...)

	elsewhere := createIssueDocument(t, service.store, 2, "# Elsewhere")
	seedServiceText(t, service, elsewhere, copiedAsksDocument)
	settleCurrentGeneration(t, service, elsewhere)
	if count := asksOn(t, service, elsewhere); count != 3 {
		t.Fatalf("another issue's document opened %d asks, want its own three", count)
	}
}

// The copies of an ask are found by its block's opener as the rendering writes it
// (pmdoc.TypedBlockIDAttribute), an id written `id="…"` included: a document of the same owner
// whose latest version holds the block is a copy, and one holding another block is not. Nor is one
// holding a plan task under the ask's block id, whose opener, `:::plan_task{…}`, holds `ask{` and
// the id but not askOpenerMark.
func TestTheCopiesOfAnAskAreFoundByItsBlockIDAsWritten(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	ask := func(id string) string {
		return ":::ask{" + pmdoc.TypedBlockIDAttribute(id) + " urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"
	}
	for _, id := range []string{"plain", "a b", `a"b`, "100%_done"} {
		t.Run(id, func(t *testing.T) {
			source := createIssueDocument(t, service.store, 1, "Context\n\n"+ask(id))
			copied := createIssueDocument(t, service.store, 1, "Copy\n\n"+ask(id))
			createIssueDocument(t, service.store, 1, "Other\n\n"+ask(id+"-other"))
			createIssueDocument(t, service.store, 1, "Plan\n\n:::plan_task{"+pmdoc.TypedBlockIDAttribute(id)+"}\nRead the version.\n:::\n")
			ctx := context.Background()
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(ctx)
			issue := "DOC-1"
			found, err := copiesOf(ctx, tx, documentAsks{artifactID: source, owner: artifactOwner{IssueKey: &issue}, asks: []model.Ask{{BlockID: &id}}})
			if err != nil {
				t.Fatalf("copiesOf: %v", err)
			}
			if !slices.Equal(found, []string{copied}) {
				t.Fatalf("copies of the ask under %q = %v, want only %s", id, found, copied)
			}
		})
	}
}

// openAsksUnder is the documents holding an open ask under blockID, in the test's own database.
func openAsksUnder(t *testing.T, service *Service, blockID string) []string {
	t.Helper()
	rows, err := service.store.Pool.Query(context.Background(), `
		select block_artifact_id::text from asks
		where block_id = $1 and state = 'open' order by block_artifact_id
	`, blockID)
	if err != nil {
		t.Fatalf("read open asks under %s: %v", blockID, err)
	}
	defer rows.Close()
	var documents []string
	for rows.Next() {
		var document string
		if err := rows.Scan(&document); err != nil {
			t.Fatalf("scan open ask under %s: %v", blockID, err)
		}
		documents = append(documents, document)
	}
	return documents
}

// newTestServiceOnFakeClock is newTestService on a fake clock (Deps.Clock) with production's
// settle delay (DefaultSettle). The fake stands at the moment the service started until the test
// moves it, so a settlement armed on the settle timer runs only once the test moves the fake a
// settle delay past its arming, on the timer's goroutine, and the move returns once it has. The
// service is shut down through the shared wait (docstest.Shutdown), with its drain ending at the
// test's give-up on the wall clock.
func newTestServiceOnFakeClock(t *testing.T) (*Service, *clocktest.Fake, string) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	fake := clocktest.New(time.Now())
	deps := testServiceDeps(database)
	deps.Settle, deps.Clock = DefaultSettle, fake
	deps.ShutdownDrainDeadline = clock.DeadlineAt(testwait.GiveUpAt(t))
	service := New(deps)
	service.SetFormGate(formKept)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, testwait.Context(t), service); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	return service, fake, artifactID
}

// cutSourceArmingCopies cuts original down to its first keep blocks and settles it: that
// settlement retracts the ask of each open block the cut took out and, once it commits, arms the
// settlement of every copy it marked owed, a settle delay on. It requires the settlement of each
// of copies armed, and answers the moment they are due. Before the cut it moves fake a settle
// delay on from the moment it has stood at since newTestServiceOnFakeClock started the service,
// which runs every settlement the test's writes have armed so far: each document's, which
// settleCurrentGeneration has settled already. So a copy's settlement is armed for the moment it
// answers only by the arming the retraction made, not by the one its own seed made, which that
// move has run. The cut, a browser's edit (editLiveTree), arms original's own settlement for the
// moment the copies' are due, as nothing moves fake between the cut and the retraction's commit,
// so the wait counts that timer beside the copies'. That settlement finds nothing owed when it
// runs: settleCurrentGeneration has settled the cut already, and that is the settlement whose
// retraction armed the copies.
func cutSourceArmingCopies(t *testing.T, service *Service, fake *clocktest.Fake, original string, keep int, copies ...string) time.Time {
	t.Helper()
	fake.Advance(DefaultSettle)
	editLiveTree(t, service, original, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = tree.Children[:keep]
		return tree
	})
	settleCurrentGeneration(t, service, original)
	due := fake.Now().Add(DefaultSettle)
	for _, copy := range copies {
		state := service.room(copy)
		state.mu.Lock()
		armed := service.isSettleTimerArmed(state.settle)
		state.mu.Unlock()
		if !armed {
			t.Fatalf("the retraction armed no settlement of the copy %s", copy)
		}
	}
	fake.AwaitArmedCountAt(t, "the copies' settlements, which the retraction arms a settle delay on, and the source edit's own,", due, len(copies)+1)
	return due
}

// cutSourceAndSettleCopies cuts original down to its first keep blocks, which arms the settlement
// of each of copies (cutSourceArmingCopies), and moves fake to the moment they are due. That move
// runs every settlement armed for that moment, each on its timer's goroutine, one after another in
// the order they were armed, and returns once the last has.
func cutSourceAndSettleCopies(t *testing.T, service *Service, fake *clocktest.Fake, original string, keep int, copies ...string) {
	t.Helper()
	fake.Set(cutSourceArmingCopies(t, service, fake, original, keep, copies...))
}

// requireOneOpenAskOn waits for what the settlement a retraction armed on document leaves once that
// settlement has run (on a fake clock the test runs it with cutSourceAndSettleCopies): exactly
// one open ask under blockID on the issue, on document. It fails naming the asks it read last.
func requireOneOpenAskOn(t *testing.T, service *Service, blockID, document string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("one open ask under %s, on the copy %s", blockID, document), func() ([]string, bool) {
		open := openAsksUnder(t, service, blockID)
		return open, len(open) == 1 && open[0] == document
	})
}

// A block pasted into a second document and then cut from its first, the destination settling
// first, is a copy until the cut: settlement of the first retracts its ask and settles the copy,
// which opens the block's own ask. The question is open in exactly one place throughout.
func TestABlockPastedThenCutOpensItsAskOnTheDocumentItWasPastedInto(t *testing.T) {
	t.Parallel()
	service, fake, original := newTestServiceOnFakeClock(t)
	moved := ":::ask{#moved urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"
	seedServiceText(t, service, original, "Context\n\n"+moved)
	settleCurrentGeneration(t, service, original)
	pasted := createIssueDocument(t, service.store, 1, "# Pasted")
	seedServiceText(t, service, pasted, moved)
	settleCurrentGeneration(t, service, pasted)
	if count := asksOn(t, service, pasted); count != 0 {
		t.Fatalf("the pasted block opened %d asks while its first document held it, want none", count)
	}
	cutSourceAndSettleCopies(t, service, fake, original, 1, pasted)
	requireOneOpenAskOn(t, service, "moved", pasted)
}

// A copy of a document whose open ask's block later leaves the source opens that block's own ask
// once settlement retracts the source's, while its answered and resolved blocks, whose sources are
// closed and not retracted, go on showing them and open none.
func TestACopyOpensItsOwnAskWhenItsOpenSourceLeavesItsDocument(t *testing.T) {
	t.Parallel()
	service, fake, original := newTestServiceOnFakeClock(t)
	asks := copiedAskSource(t, service, original)
	copied := createIssueDocument(t, service.store, 1, "# Copy")
	seedServiceText(t, service, copied, copiedAsksDocument)
	settleCurrentGeneration(t, service, copied)
	requireCopiedStates(t, service, copied, copiedSourceStates(t, service, original, asks)...)
	cutSourceAndSettleCopies(t, service, fake, original, 3, copied)
	requireOneOpenAskOn(t, service, "copy-open", copied)
	if count := asksOn(t, service, copied); count != 1 {
		t.Fatalf("the copy holds %d asks, want only the open block's own", count)
	}
	requireCopiedStates(t, service, copied, copiedSourceStates(t, service, original, asks)[:2]...)
}

// Of two asks under one block id asking the same thing, a copy shows the earlier asked: here an
// answered one, though the later one, which a second document reworded into the same question,
// is open.
func TestACopyOfTwoMatchingAsksShowsTheEarlierAsked(t *testing.T) {
	t.Parallel()
	service, original := newTestService(t)
	service.settle = stagedAhead
	block := func(question string) string {
		return ":::ask{#tie urgency=\"med\" multiple=\"false\"}\n" + question + "\n:::\n"
	}
	seedServiceText(t, service, original, block("Which region?"))
	settleCurrentGeneration(t, service, original)
	var earlier string
	if err := service.store.Pool.QueryRow(context.Background(), `select id::text from asks where block_artifact_id = $1`, original).Scan(&earlier); err != nil {
		t.Fatalf("read the earlier ask: %v", err)
	}
	answerAskOnItsNode(t, service, earlier, model.AskAnswer{User: "alice", Selected: []string{}, Text: new("eu-west-1"), At: time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)})
	later := createIssueDocument(t, service.store, 1, "# Later")
	seedServiceText(t, service, later, block("Which regions?"))
	settleCurrentGeneration(t, service, later)
	editLiveTree(t, service, later, replaceRun("Which regions?", "Which region?"))
	settleCurrentGeneration(t, service, later)
	if blocks := openAskBlocksOn(t, service, later); blocks != "tie" {
		t.Fatalf("the later document's open asks = %q, want its own tie, reworded", blocks)
	}
	copied := createIssueDocument(t, service.store, 1, "# Copy")
	seedServiceText(t, service, copied, block("Which region?"))
	settleCurrentGeneration(t, service, copied)
	if count := asksOn(t, service, copied); count != 0 {
		t.Fatalf("the copy opened %d asks, want none", count)
	}
	requireCopiedStates(t, service, copied,
		`#tie state="answered" answered_by="alice" answered_at="2026-10-08T12:00:00Z" selected=[] answer="eu-west-1" `+copiedFrom(t, service, earlier, original)+"\n")
}

// A copy taken before its source was reworded asks what the source asked then, which the source's
// ask.edited event records: it is a copy of that ask, opens none, and shows its state.
func TestACopyOfASourcesEarlierWordingShowsItsStateAndOpensNoAsk(t *testing.T) {
	t.Parallel()
	service, original := newTestService(t)
	service.settle = stagedAhead
	asks := copiedAskSource(t, service, original)
	editLiveTree(t, service, original, replaceRun("Which region?", "Which regions?"))
	settleCurrentGeneration(t, service, original)
	var question string
	if err := service.store.Pool.QueryRow(context.Background(), `select question from asks where id = $1`, asks["copy-open"]).Scan(&question); err != nil || question != "Which regions?" {
		t.Fatalf("the source's question = %q (%v), want it reworded", question, err)
	}
	copied := createIssueDocument(t, service.store, 1, "# Copy")
	seedServiceText(t, service, copied, copiedAsksDocument)
	settleCurrentGeneration(t, service, copied)
	if count := asksOn(t, service, copied); count != 0 {
		t.Fatalf("the copy of the earlier wording opened %d asks, want none", count)
	}
	requireCopiedStates(t, service, copied, copiedSourceStates(t, service, original, asks)...)
}

// shipBlock is an ask block whose source tests reword: its question and its options both change.
const shipBlock = ":::ask{#ship urgency=\"med\" multiple=\"false\"}\nShip on Monday?\n\n- Yes: Monday.\n- No: Later.\n:::\n"

// blockAskOn reads the ask of blockID on document.
func blockAskOn(t *testing.T, service *Service, document, blockID string) model.Ask {
	t.Helper()
	ask, err := ScanAsk(service.store.Pool.QueryRow(context.Background(),
		`select `+AskColumns+` from asks a where a.block_artifact_id = $1 and a.block_id = $2`, document, blockID))
	if err != nil {
		t.Fatalf("read the ask of %s: %v", blockID, err)
	}
	return ask
}

// rewordShip rewords the ship block on original to a question with other options, settles it, and
// returns its ask as reworded.
func rewordShip(t *testing.T, service *Service, original string) model.Ask {
	t.Helper()
	editLiveTree(t, service, original, func(tree *pmdoc.Node) *pmdoc.Node {
		return replaceRun("Yes: Monday.", "Tuesday: Ship it.")(replaceRun("Ship on Monday?", "Ship on Tuesday?")(tree))
	})
	settleCurrentGeneration(t, service, original)
	source := blockAskOn(t, service, original, "ship")
	if source.Question != "Ship on Tuesday?" || len(source.Options) != 2 || source.Options[0].Label != "Tuesday" {
		t.Fatalf("the source asks %q with %v, want it reworded with new options", source.Question, source.Options)
	}
	return source
}

// A copy taken while its source was open asks the source's wording of then. Once the source is
// reworded with other options and then answered or resolved, that state is a decision on a question
// the copy does not ask, so the copy is no copy of it: its next settlement, which the answer or the
// resolution owes it, opens the block's own ask on the copy as for any new block, rather than
// writing a decision on the reworded question into the record.
func TestAnAnswerOrResolutionOfACopysSourceAfterARewordingOpensTheCopysOwnAsk(t *testing.T) {
	t.Parallel()
	for _, closing := range []string{"answered", "resolved"} {
		t.Run(closing, func(t *testing.T) {
			t.Parallel()
			service, original := newTestService(t)
			service.settle = stagedAhead
			seedServiceText(t, service, original, "Context\n\n"+shipBlock)
			settleCurrentGeneration(t, service, original)
			source := blockAskOn(t, service, original, "ship")
			copied := createIssueDocument(t, service.store, 1, "# Copy")
			seedServiceText(t, service, copied, "Record\n\n"+shipBlock)
			settleCurrentGeneration(t, service, copied)
			requireCopiedStates(t, service, copied, `#ship state="open" `+copiedFrom(t, service, source.ID, original)+"\n")

			source = rewordShip(t, service, original)
			var answer *model.AskAnswer
			if closing == "answered" {
				answer = &model.AskAnswer{User: "alice", Selected: []string{"Tuesday"}, At: time.Date(2026, 10, 9, 9, 0, 0, 0, time.UTC)}
			}
			if err := closeSource(context.Background(), service, original, "ship", source, answer, nil); err != nil {
				t.Fatal(err)
			}
			if owed := copyOwed(t, service, copied); owed != 1 {
				t.Fatalf("the copy owes %d settlements after its source was %s, want one", owed, closing)
			}
			settleCurrentGeneration(t, service, copied)
			// As an agent reads the copy (asAgentReadsIt), whose asks member shows a copy's source's
			// state and names the source: no byte of the copy holds either.
			if text := asAgentReadsIt(t, service, copied); strings.Contains(text, `state="`+closing+`"`) || strings.Contains(text, "copied_from") {
				t.Fatalf("the copy of the earlier wording shows its source %s on the reworded question:\n%s", closing, text)
			}
			requireCopiedStates(t, service, copied, `:::ask{#ship urgency="med" multiple="false"}`+"\nShip on Monday?", `#ship state="open"`+"\n")
			if blocks := openAskBlocksOn(t, service, copied); blocks != "ship" {
				t.Fatalf("the copy's open asks = %q, want its own ship", blocks)
			}
		})
	}
}

// tuesdayBlock is shipBlock reworded, its question and options both changed.
const tuesdayBlock = ":::ask{#ship urgency=\"med\" multiple=\"false\"}\nShip on Tuesday?\n\n- Tuesday: Ship it.\n- No: Later.\n:::\n"

// mondayAnswered is the ship block on its source, and its asks entry once its ask was answered Yes
// at mondayAnswer.
var mondayAnswered = []string{
	`:::ask{#ship urgency="med" multiple="false"}` + "\nShip on Monday?\n\n- Yes: Monday.\n- No: Later.\n:::",
	`#ship state="answered" answered_by="alice" answered_at="2026-10-09T09:00:00Z" selected=["Yes"]` + "\n",
}

var mondayAnswer = model.AskAnswer{User: "alice", Selected: []string{"Yes"}, At: time.Date(2026, 10, 9, 9, 0, 0, 0, time.UTC)}

// decidedShip is how a test closes the ship block's ask, answered with mondayAnswer or resolved as
// closing names (closeSource's answer, nil for a resolution), and the block and its asks entry
// once its source carries that decision on the Monday wording.
func decidedShip(closing string) (*model.AskAnswer, []string) {
	if closing == "answered" {
		return &mondayAnswer, mondayAnswered
	}
	return nil, []string{
		`:::ask{#ship urgency="med" multiple="false"}` + "\nShip on Monday?\n\n- Yes: Monday.\n- No: Later.\n:::",
		`#ship state="resolved"` + "\n",
	}
}

// askEditsOf counts the ask.edited events of ask.
func askEditsOf(t *testing.T, service *Service, ask string) int {
	t.Helper()
	var count int
	if err := service.store.Pool.QueryRow(context.Background(),
		`select count(*) from events where type = 'ask.edited' and payload->>'id' = $1`, ask).Scan(&count); err != nil {
		t.Fatalf("count the ask's edits: %v", err)
	}
	return count
}

// A decided ask's wording is fixed. A document edit or an upload that rewords an answered or
// resolved ask's block leaves its row as it was decided, appends no ask.edited, and settlement
// writes the decided wording back into the block beside its decision, logging that it did.
func TestADocumentEditOfADecidedAsksWordingIsWrittenBackAndLeavesItsRow(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelInfo)
	writes := map[string]func(t *testing.T, service *Service, document string){
		"live edit": func(t *testing.T, service *Service, document string) {
			editLiveTree(t, service, document, func(tree *pmdoc.Node) *pmdoc.Node {
				return replaceRun("Yes: Monday.", "Tuesday: Ship it.")(replaceRun("Ship on Monday?", "Ship on Tuesday?")(tree))
			})
		},
		"upload": func(t *testing.T, service *Service, document string) {
			if _, err := joinedReplaceText(service, document, "Context\n\n"+tuesdayBlock, model.Actor{Kind: "session", ID: "uploader"}); err != nil {
				t.Fatalf("upload the reworded document: %v", err)
			}
		},
	}
	for _, closing := range []string{"answered", "resolved"} {
		for name, write := range writes {
			t.Run(closing+"/"+name, func(t *testing.T) {
				t.Parallel()
				service, original := newTestServiceTo(t, logger)
				service.settle = stagedAhead
				seedServiceText(t, service, original, "Context\n\n"+shipBlock)
				settleCurrentGeneration(t, service, original)
				source := blockAskOn(t, service, original, "ship")
				answer, opener := decidedShip(closing)
				if err := closeSource(context.Background(), service, original, "ship", source, answer, nil); err != nil {
					t.Fatal(err)
				}
				write(t, service, original)
				settleCurrentGeneration(t, service, original)

				decided := blockAskOn(t, service, original, "ship")
				if decided.State != closing || decided.Question != "Ship on Monday?" || len(decided.Options) != 2 || decided.Options[0].Label != "Yes" {
					t.Fatalf("the %s ask reads %s %q %v after the document reworded it, want it as it was decided", closing, decided.State, decided.Question, decided.Options)
				}
				if edits := askEditsOf(t, service, source.ID); edits != 0 {
					t.Fatalf("the %s ask has %d ask.edited events, want none", closing, edits)
				}
				requireCopiedStates(t, service, original, opener...)
				if line := logs.Lines(source.ID); !strings.Contains(line, "wrote a decided ask's wording back into its block") || !strings.Contains(line, original) {
					t.Fatalf("the repair logged %q, want its line naming the ask and the document", line)
				}
			})
		}
	}
}

// rewordAsAnEarlierRelease writes the Tuesday wording into ask's row, as a task of the release
// before LEGION-651 did when its settlement found the ship block reworded on document (that
// release's reconcileAskBlocks), whatever the ask's state: the row takes the block's question and
// options with edited_at, its question is indexed again, and an ask.edited records the wording it
// replaced, under the document's owner row.
func rewordAsAnEarlierRelease(t *testing.T, service *Service, document string, ask model.Ask) {
	t.Helper()
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the earlier release's rewording: %v", err)
	}
	defer tx.Rollback(ctx)
	owner, _, err := lockArtifactOwner(ctx, tx, document)
	if err != nil {
		t.Fatalf("lock the document's owner row: %v", err)
	}
	previous := model.NewAskEditPrevious(ask)
	ask.Question = "Ship on Tuesday?"
	ask.Options = []model.AskOption{{Label: "Tuesday", Description: "Ship it."}, {Label: "No", Description: "Later."}}
	options, _ := json.Marshal(ask.Options)
	var editedAt time.Time
	if err := tx.QueryRow(ctx, `update asks set question = $2, options = $3, edited_at = now() where id = $1 returning edited_at`,
		ask.ID, ask.Question, options).Scan(&editedAt); err != nil {
		t.Fatalf("reword the decided ask's row: %v", err)
	}
	ask.EditedAt = askTimestamp(&editedAt)
	changes, writeRefs, err := planAskReferences(ctx, tx, refs.NewReader(ctx, tx, ask.Author, "ask", ask.ID, service.origins), ask.ID, ask.Question)
	if err != nil {
		t.Fatalf("plan the reworded question's references: %v", err)
	}
	if err := store.RunWrite(ctx, tx, writeRefs); err != nil {
		t.Fatalf("index the reworded question: %v", err)
	}
	if _, err := service.events.Append(ctx, tx, documentAskEvent(owner, document, "ask.edited", SettlementActor,
		model.NewAskEditEventPayload(ask, previous, SettlementActor, changes, document))); err != nil {
		t.Fatalf("append the rewording's ask.edited: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the earlier release's rewording: %v", err)
	}
}

// A task of the release before LEGION-651, still running during a rolling deploy after this
// release's boot restored every decided ask, takes a document's rewording of an answered or
// resolved ask into its row: the row asks the new wording beside the decision made on the old. The
// document's next settlement on this release gives the row back the wording the decision was given
// on, writes it back into the block, and logs the ask, its document and the restored question;
// the boot's restoration then finds nothing left to restore.
func TestASettlementRestoresADecidedAskAnEarlierReleaseReworded(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelInfo)
	for _, closing := range []string{"answered", "resolved"} {
		t.Run(closing, func(t *testing.T) {
			t.Parallel()
			service, original := newTestServiceTo(t, logger)
			service.settle = stagedAhead
			seedServiceText(t, service, original, "Context\n\n"+shipBlock)
			settleCurrentGeneration(t, service, original)
			answer, opener := decidedShip(closing)
			if err := closeSource(context.Background(), service, original, "ship", blockAskOn(t, service, original, "ship"), answer, nil); err != nil {
				t.Fatal(err)
			}
			source := blockAskOn(t, service, original, "ship")
			editLiveTree(t, service, original, func(tree *pmdoc.Node) *pmdoc.Node {
				return replaceRun("Yes: Monday.", "Tuesday: Ship it.")(replaceRun("Ship on Monday?", "Ship on Tuesday?")(tree))
			})
			rewordAsAnEarlierRelease(t, service, original, source)

			settleCurrentGeneration(t, service, original)
			decided := blockAskOn(t, service, original, "ship")
			if decided.State != closing || decided.Question != "Ship on Monday?" || len(decided.Options) != 2 || decided.Options[0].Label != "Yes" {
				t.Fatalf("the %s ask reads %s %q %v after its document's settlement, want the wording it was decided on", closing, decided.State, decided.Question, decided.Options)
			}
			requireCopiedStates(t, service, original, opener...)
			line := logs.Lines(source.ID)
			if !strings.Contains(line, "restored a decided ask's wording") || !strings.Contains(line, original) || !strings.Contains(line, `question="Ship on Monday?"`) {
				t.Fatalf("the settlement logged %q, want a line naming the ask, its document and the restored question", line)
			}
			if strings.Contains(line, "Tuesday") {
				t.Fatalf("the settlement logged the wording it replaced: %q", line)
			}
			restored, copies, err := service.RestoreDecidedWordings(context.Background())
			if err != nil || restored != 0 || copies != 0 {
				t.Fatalf("the boot's restoration after the settlement restored %d asks and marked %d copies owed (%v), want none", restored, copies, err)
			}
		})
	}
}

// A copy that settles while an earlier release's rewording of its decided source is still in the
// source's row matches the reworded question, and shows the decision beside it. Restoring the
// source's decided wording, at its document's settlement or at boot, marks the copy owed, and the
// copy's next settlement opens the block's own ask, the reworded question being one no decision
// answered. A second restoration finds nothing left, and the copy owes nothing more.
func TestARestorationOfACopysSourceSettlesTheCopyAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, closing := range []string{"answered", "resolved"} {
		for _, restoration := range []string{"settlement", "boot"} {
			t.Run(closing+"/"+restoration, func(t *testing.T) {
				t.Parallel()
				service, original := newTestService(t)
				service.settle = stagedAhead
				seedServiceText(t, service, original, "Context\n\n"+shipBlock)
				settleCurrentGeneration(t, service, original)
				answer, _ := decidedShip(closing)
				if err := closeSource(ctx, service, original, "ship", blockAskOn(t, service, original, "ship"), answer, nil); err != nil {
					t.Fatal(err)
				}
				source := blockAskOn(t, service, original, "ship")
				editLiveTree(t, service, original, func(tree *pmdoc.Node) *pmdoc.Node {
					return replaceRun("Yes: Monday.", "Tuesday: Ship it.")(replaceRun("Ship on Monday?", "Ship on Tuesday?")(tree))
				})
				rewordAsAnEarlierRelease(t, service, original, source)

				copied := createIssueDocument(t, service.store, 1, "# Copy")
				seedServiceText(t, service, copied, "Record\n\n"+tuesdayBlock)
				settleCurrentGeneration(t, service, copied)
				requireCopiedStates(t, service, copied, `#ship state="`+closing+`"`)

				switch restoration {
				case "settlement":
					settleCurrentGeneration(t, service, original)
				case "boot":
					if restored, copies, err := service.RestoreDecidedWordings(ctx); err != nil || restored != 1 || copies != 1 {
						t.Fatalf("the boot's restoration restored %d asks and marked %d copies owed (%v), want the source and its copy", restored, copies, err)
					}
				}
				if owed := copyOwed(t, service, copied); owed != 1 {
					t.Fatalf("the copy owes %d settlements once its source's wording was restored at %s, want one", owed, restoration)
				}
				settleCurrentGeneration(t, service, copied)
				text, err := service.Text(ctx, copied)
				if err != nil {
					t.Fatalf("read the copy: %v", err)
				}
				if strings.Contains(text, `state="`+closing+`"`) || strings.Contains(text, "copied_from") {
					t.Fatalf("the copy of the reworded question still shows its source %s once the source was restored:\n%s", closing, text)
				}
				requireCopiedStates(t, service, copied, `:::ask{#ship urgency="med" multiple="false"}`+"\nShip on Tuesday?", `#ship state="open"`+"\n")
				if blocks := openAskBlocksOn(t, service, copied); blocks != "ship" {
					t.Fatalf("the copy's open asks = %q, want its own ship", blocks)
				}

				if restored, copies, err := service.RestoreDecidedWordings(ctx); err != nil || restored != 0 || copies != 0 {
					t.Fatalf("a second restoration restored %d asks and marked %d copies owed (%v), want none", restored, copies, err)
				}
				if owed := copyOwed(t, service, copied); owed != 0 {
					t.Fatalf("the copy owes %d settlements after a second restoration, want none", owed)
				}
				if again, err := service.Text(ctx, copied); err != nil || again != text {
					t.Fatalf("the copy changed after a second restoration (%v):\n%s", err, again)
				}
			})
		}
	}
}

// The boot's restoration of a decided ask's wording marks the ask's own document owed, as it marks
// the ask's copies: the document's block still asks the rewording an earlier release took into
// the row, beside the decision, and nothing else settles the document until someone edits it. The
// one settlement the boot arms writes the decided wording back into the block, and a second
// restoration finds nothing to restore and marks nothing.
func TestTheBootsRestorationSettlesTheRestoredAsksOwnDocument(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, closing := range []string{"answered", "resolved"} {
		t.Run(closing, func(t *testing.T) {
			t.Parallel()
			service, original := newTestService(t)
			service.settle = stagedAhead
			seedServiceText(t, service, original, "Context\n\n"+shipBlock)
			settleCurrentGeneration(t, service, original)
			answer, opener := decidedShip(closing)
			if err := closeSource(ctx, service, original, "ship", blockAskOn(t, service, original, "ship"), answer, nil); err != nil {
				t.Fatal(err)
			}
			source := blockAskOn(t, service, original, "ship")
			editLiveTree(t, service, original, func(tree *pmdoc.Node) *pmdoc.Node {
				return replaceRun("Yes: Monday.", "Tuesday: Ship it.")(replaceRun("Ship on Monday?", "Ship on Tuesday?")(tree))
			})
			rewordAsAnEarlierRelease(t, service, original, source)
			// The earlier release's settlement that took the rewording into the row committed, so
			// the document owed nothing when this release booted: once the browser edit's own
			// appends, which mark the row, have landed, the row goes.
			waitForLandedAppends(t, service, original)
			if _, err := service.store.Pool.Exec(ctx, `delete from doc_settlements_pending where artifact_id = $1`, original); err != nil {
				t.Fatalf("settle the document as the earlier release did: %v", err)
			}

			if restored, copies, err := service.RestoreDecidedWordings(ctx); err != nil || restored != 1 || copies != 0 {
				t.Fatalf("the boot's restoration restored %d asks and marked %d copies owed (%v), want the source and no copy", restored, copies, err)
			}
			if owed := copyOwed(t, service, original); owed != 1 {
				t.Fatalf("the restored ask's own document owes %d settlements after the boot, want one", owed)
			}
			settleCurrentGeneration(t, service, original)
			requireCopiedStates(t, service, original, opener...)
			text, err := service.Text(ctx, original)
			if err != nil {
				t.Fatalf("read the document: %v", err)
			}
			if strings.Contains(text, "Tuesday") {
				t.Fatalf("the document's block still asks the rewording after the settlement the boot armed:\n%s", text)
			}
			if owed := copyOwed(t, service, original); owed != 0 {
				t.Fatalf("the document owes %d settlements after it settled, want none", owed)
			}
			if restored, copies, err := service.RestoreDecidedWordings(ctx); err != nil || restored != 0 || copies != 0 {
				t.Fatalf("a second restoration restored %d asks and marked %d copies owed (%v), want none", restored, copies, err)
			}
			if owed := copyOwed(t, service, original); owed != 0 {
				t.Fatalf("the document owes %d settlements after a second restoration, want none", owed)
			}
		})
	}
}

// A block taken for a copy opens no ask and reaches nobody's Inbox, so settlement logs each block
// it writes a copy's attributes into, naming the copy, its source ask, the source's document and
// the state it shows, and never the question. A later settlement that leaves the copy's blocks as
// they are logs nothing more, and one that shows a change of a source's state logs that block
// again. The test writes them while another build serves (serveTwoBuilds), for its pages
// (rollWindowAskAttributes); on a fleet of one build a copy keeps its provenance, and its source's
// state where that is not open, alone (keptAskState).
func TestASettlementLogsEachBlockItTakesForACopyOnce(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelInfo)
	service, original := newTestServiceTo(t, logger)
	serveTwoBuilds(t, service.store)
	service.settle = stagedAhead
	asks := copiedAskSource(t, service, original)
	copied := createIssueDocument(t, service.store, 1, "# Copy")
	seedServiceText(t, service, copied, copiedAsksDocument)
	settleCurrentGeneration(t, service, copied)
	classified := func() []string {
		var lines []string
		for line := range strings.Lines(logs.Lines("settled an ask block as a copy")) {
			if strings.Contains(line, "artifact="+copied) {
				lines = append(lines, line)
			}
		}
		return lines
	}
	lines := classified()
	if len(lines) != 3 {
		t.Fatalf("the copy's first settlement logged %d copy lines, want one per copied block:\n%s", len(lines), strings.Join(lines, ""))
	}
	source := documentAddress(t, service, original)
	for block, state := range map[string]string{"copy-answered": "answered", "copy-resolved": "resolved", "copy-open": "open"} {
		found := false
		for _, line := range lines {
			if strings.Contains(line, "block="+block+" ") {
				found = strings.Contains(line, "source_ask="+asks[block]) && strings.Contains(line, source) &&
					strings.Contains(line, "source_state="+state)
			}
		}
		if !found {
			t.Fatalf("no copy line names %s, its source %s on %s and the state %s:\n%s", block, asks[block], source, state, strings.Join(lines, ""))
		}
	}
	for _, question := range []string{"Ship on Monday", "Write the changelog", "Which region"} {
		if strings.Contains(strings.Join(lines, ""), question) {
			t.Fatalf("a copy line logged the question %q:\n%s", question, strings.Join(lines, ""))
		}
	}

	editLiveTree(t, service, copied, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children[0].Children[0].Text = "Context, revisited"
		return tree
	})
	settleCurrentGeneration(t, service, copied)
	if again := classified(); len(again) != 3 {
		t.Fatalf("a settlement that left the copy's blocks as they were logged %d copy lines more, want none:\n%s", len(again)-3, strings.Join(again, ""))
	}

	region := "us-east-1"
	answerAskOnItsNode(t, service, asks["copy-open"], model.AskAnswer{User: "bob", Selected: []string{}, Text: &region, At: time.Date(2026, 10, 9, 9, 0, 0, 0, time.UTC)})
	editLiveTree(t, service, copied, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children[0].Children[0].Text = "Context, again"
		return tree
	})
	settleCurrentGeneration(t, service, copied)
	after := classified()
	if len(after) != 4 || !strings.Contains(after[3], "block=copy-open ") || !strings.Contains(after[3], "source_state=answered") {
		t.Fatalf("the settlement after the open source was answered logged %d copy lines more, want one naming copy-open answered:\n%s", len(after)-3, strings.Join(after, ""))
	}
}

// A copy of a decided ask's source is a copy only of what was decided. Once its source's own
// document rewords the answered ask, a copy of the reworded text holds a question no decision
// answered and opens its own ask, and a copy of the wording that was answered shows the answer.
func TestACopyOfADecidedAsksEditedTextOpensItsOwnAskAndACopyOfItsDecidedWordingShowsTheDecision(t *testing.T) {
	t.Parallel()
	service, original := newTestService(t)
	service.settle = stagedAhead
	seedServiceText(t, service, original, "Context\n\n"+shipBlock)
	settleCurrentGeneration(t, service, original)
	source := blockAskOn(t, service, original, "ship")
	if err := closeSource(context.Background(), service, original, "ship", source, &mondayAnswer, nil); err != nil {
		t.Fatal(err)
	}
	editLiveTree(t, service, original, func(tree *pmdoc.Node) *pmdoc.Node {
		return replaceRun("Yes: Monday.", "Tuesday: Ship it.")(replaceRun("Ship on Monday?", "Ship on Tuesday?")(tree))
	})
	settleCurrentGeneration(t, service, original)

	reworded := createIssueDocument(t, service.store, 1, "# Reworded copy")
	seedServiceText(t, service, reworded, "Record\n\n"+tuesdayBlock)
	settleCurrentGeneration(t, service, reworded)
	// As an agent reads the copy (asAgentReadsIt), whose asks member shows a copy's source's state
	// and names the source: no byte of the copy holds either.
	if text := asAgentReadsIt(t, service, reworded); strings.Contains(text, `state="answered"`) || strings.Contains(text, "copied_from") {
		t.Fatalf("the copy of the reworded text shows the decision on the question it replaced:\n%s", text)
	}
	requireCopiedStates(t, service, reworded, `:::ask{#ship urgency="med" multiple="false"}`+"\nShip on Tuesday?", `#ship state="open"`+"\n")
	if blocks := openAskBlocksOn(t, service, reworded); blocks != "ship" {
		t.Fatalf("the copy of the reworded text's open asks = %q, want its own ship", blocks)
	}

	decided := createIssueDocument(t, service.store, 1, "# Decided copy")
	seedServiceText(t, service, decided, "Record\n\n"+shipBlock)
	settleCurrentGeneration(t, service, decided)
	if count := asksOn(t, service, decided); count != 0 {
		t.Fatalf("the copy of the decided wording opened %d asks, want none", count)
	}
	requireCopiedStates(t, service, decided,
		`#ship state="answered" answered_by="alice" answered_at="2026-10-09T09:00:00Z" selected=["Yes"] `+copiedFrom(t, service, source.ID, original)+"\n")
}

// A copy taken while its source was open stays a copy of it across the source's retraction and
// restoration, which reopen the wording it asked, and stops being one once the restored source
// is reworded and the new wording answered: the copy then opens its own ask.
func TestACopyOfARestoredSourceRewordedAndAnsweredOpensItsOwnAsk(t *testing.T) {
	t.Parallel()
	service, original := newTestService(t)
	service.settle = stagedAhead
	seedServiceText(t, service, original, "Context\n\n"+shipBlock)
	settleCurrentGeneration(t, service, original)
	source := blockAskOn(t, service, original, "ship")
	copied := createIssueDocument(t, service.store, 1, "# Copy")
	seedServiceText(t, service, copied, "Record\n\n"+shipBlock)
	settleCurrentGeneration(t, service, copied)
	shown := `#ship state="open" ` + copiedFrom(t, service, source.ID, original) + "\n"
	requireCopiedStates(t, service, copied, shown)

	editLiveTree(t, service, original, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = tree.Children[:1]
		return tree
	})
	settleCurrentGeneration(t, service, original)
	if retracted := blockAskOn(t, service, original, "ship"); !settlementRetracted(retracted) {
		t.Fatalf("the source reads %s after its block left, want settlement's retraction", retracted.State)
	}
	editLiveTree(t, service, original, appendBlocks(t, shipBlock))
	settleCurrentGeneration(t, service, original)
	if restored := blockAskOn(t, service, original, "ship"); restored.State != "open" {
		t.Fatalf("the source reads %s after its block came back, want it restored open", restored.State)
	}
	settleCurrentGeneration(t, service, copied)
	if count := asksOn(t, service, copied); count != 0 {
		t.Fatalf("the copy opened %d asks beside its restored source, want none", count)
	}
	requireCopiedStates(t, service, copied, shown)

	source = rewordShip(t, service, original)
	answer := model.AskAnswer{User: "alice", Selected: []string{"Tuesday"}, At: time.Date(2026, 10, 9, 10, 0, 0, 0, time.UTC)}
	if err := closeSource(context.Background(), service, original, "ship", source, &answer, nil); err != nil {
		t.Fatal(err)
	}
	settleCurrentGeneration(t, service, copied)
	// As an agent reads the copy (asAgentReadsIt), whose asks member shows a copy's source's state
	// and names the source: no byte of the copy holds either.
	if text := asAgentReadsIt(t, service, copied); strings.Contains(text, `state="answered"`) || strings.Contains(text, "copied_from") {
		t.Fatalf("the copy of the restored source's earlier wording shows the answer to its new one:\n%s", text)
	}
	if blocks := openAskBlocksOn(t, service, copied); blocks != "ship" {
		t.Fatalf("the copy's open asks = %q, want its own ship", blocks)
	}
}

// A copy whose block a person retypes to a callout under the same id is no copy any more (R3:
// copied_from is a tuple from the copy to the ask it was copied from), so the settlement after the
// retype retracts the copied_from the block's node held. It does so where the document still holds
// another ask block, whose own claim names no other block, and where it holds none, which leaves
// the settlement no ask block to claim at all.
func TestACopyRetypedToACalloutStatesNoCopiedFrom(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, beside string }{
		{name: "beside another ask block", beside: "\n:::ask{#own urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"},
		{name: "as the document's last ask block"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service, original := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, original, "Context\n\n"+shipBlock)
			settleCurrentGeneration(t, service, original)
			source := blockAskOn(t, service, original, "ship")
			copied := createIssueDocument(t, service.store, 1, "# Copy")
			seedServiceText(t, service, copied, "Record\n\n"+shipBlock+test.beside)
			settleCurrentGeneration(t, service, copied)
			if blockType, stated := copiedFromStated(t, service, copied, "ship"); blockType != "ask" || stated != source.ID {
				t.Fatalf("the copy's block ship is a %s block whose node states copied_from %q, want an ask block copied from %s", blockType, stated, source.ID)
			}

			editLiveTree(t, service, copied, func(tree *pmdoc.Node) *pmdoc.Node {
				retyped, err := pmdoc.RetypeBlock(tree, "ship", "callout", nil)
				if err != nil {
					t.Fatalf("retype the copy's block ship to a callout: %v", err)
				}
				return retyped
			})
			settleCurrentGeneration(t, service, copied)
			if blockType, stated := copiedFromStated(t, service, copied, "ship"); blockType != "callout" || stated != "" {
				t.Fatalf("the retyped block ship is a %s block whose node states copied_from %q, want a callout whose node states none", blockType, stated)
			}
			if test.beside != "" {
				if blockType, stated := copiedFromStated(t, service, copied, "own"); blockType != "ask" || stated != "" {
					t.Fatalf("the copy's own block is a %s block whose node states copied_from %q, want an ask block that is no copy", blockType, stated)
				}
			}
		})
	}
}

// A copy whose block an agent's document edit takes out of the document is no copy any more (R3),
// and the edit's own write ends the copied_from its block's node held. The edit indexes its version
// in its own transaction, which deletes the block's row and states its node gone, and no settlement
// after it reads the block at all (claimCopies reads the rows), so the index pass of that write
// retracts the relation (refs' heldCopiedFrom), under the version's event. The edit runs as
// POST /api/v1/artifacts/{id}/edits runs it: the edit, its version, the version's event and what
// the version's index stated under that event, in one transaction. The block's node holds no
// copied_from right after the edit, and none once the settlement after it has run.
func TestACopyAnAgentsEditDropsStatesNoCopiedFrom(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, original := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, original, "Context\n\n"+shipBlock)
	settleCurrentGeneration(t, service, original)
	source := blockAskOn(t, service, original, "ship")
	copied := createIssueDocument(t, service.store, 1, "# Copy")
	seedServiceText(t, service, copied, "Record\n\n"+shipBlock)
	settleCurrentGeneration(t, service, copied)
	if blockType, stated := copiedFromStated(t, service, copied, "ship"); blockType != "ask" || stated != source.ID {
		t.Fatalf("the copy's block ship is a %s block whose node states copied_from %q, want an ask block copied from %s", blockType, stated, source.ID)
	}
	var refKey string
	if err := service.store.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1`, copied).Scan(&refKey); err != nil {
		t.Fatalf("read the copy's address: %v", err)
	}
	node := refs.BlockAddress(refKey, "ship")
	requireNoCopiedFrom := func(when string) {
		t.Helper()
		stated, err := graphstore.CurrentOut(ctx, service.store.Pool, refs.BlockNodeKind, node, []string{graphstore.TupleCopiedFrom})
		if err != nil {
			t.Fatalf("read the copied_from the node of block ship states %s: %v", when, err)
		}
		if len(stated) != 0 {
			t.Errorf("%s the node of the dropped block ship states %+v, want no copied_from", when, stated)
		}
	}

	agent := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the agent's edit: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if edit, err := service.ApplyOps(joined, copied, []model.EditOp{{Op: "delete", Block: "ship"}}, agent, nil); err != nil || !edit.Changed {
		t.Fatalf("the agent's delete of the copy's block ship changed %v: %v", edit.Changed, err)
	}
	written, err := service.SnapshotVersion(joined, copied, agent)
	if err != nil || !written.Wrote {
		t.Fatalf("version the agent's delete (wrote %v): %v", written.Wrote, err)
	}
	issue := "DOC-1"
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		if err := service.events.QueueAppend(b, model.Event{
			IssueKey: &issue, Type: "artifact.version", Actor: agent,
			Payload: map[string]any{"artifact_id": copied, "version": map[string]any{"number": written.Version.Number}},
		}, func(model.Event) {}); err != nil {
			return err
		}
		graphstore.QueueCaused(b, written.Blocks, graphstore.LatestEvent)
		return nil
	}); err != nil {
		t.Fatalf("queue the version's event: %v", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the agent's edit: %v", err)
	}
	var rows int
	if err := service.store.Pool.QueryRow(ctx, `
		select count(*) from document_blocks where artifact_id = $1 and block_id = 'ship'
	`, copied).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("the copy's block index holds %d rows of ship after the edit (%v), want none: the edit indexes its own version", rows, err)
	}
	requireNoCopiedFrom("after the agent's edit,")
	settleCurrentGeneration(t, service, copied)
	requireNoCopiedFrom("after the settlement that follows the edit,")
}

// copiedFromStated is the type block blockID of document has in the document's block index, and
// the ask that block's node states it was copied from now (graphstore.CurrentOut: the newest
// copied_from tuple of each far end, while it asserts), "" where it states none.
func copiedFromStated(t *testing.T, service *Service, document, blockID string) (blockType, source string) {
	t.Helper()
	ctx := context.Background()
	var node string
	if err := service.store.Pool.QueryRow(ctx, `
		select type, coalesce(node_address, '') from document_blocks where artifact_id = $1 and block_id = $2
	`, document, blockID).Scan(&blockType, &node); err != nil {
		t.Fatalf("read block %s of the document's block index: %v", blockID, err)
	}
	if node == "" {
		t.Fatalf("block %s of the document's block index names no node", blockID)
	}
	stated, err := graphstore.CurrentOut(ctx, service.store.Pool, refs.BlockNodeKind, node, []string{graphstore.TupleCopiedFrom})
	if err != nil {
		t.Fatalf("read the copied_from the node of block %s states: %v", blockID, err)
	}
	if len(stated) > 1 {
		t.Fatalf("the node of block %s states %d copied_from tuples, want one at most: %+v", blockID, len(stated), stated)
	}
	if len(stated) == 1 {
		source = stated[0].ToID
	}
	return blockType, source
}

// pendingSettlements counts the documents that owe a settlement no settlement has committed.
func pendingSettlements(t *testing.T, service *Service) int {
	t.Helper()
	var count int
	if err := service.store.Pool.QueryRow(context.Background(), `select count(*) from doc_settlements_pending`).Scan(&count); err != nil {
		t.Fatalf("count pending settlements: %v", err)
	}
	return count
}

// Three copies of one open ask whose block then leaves its document share one ask: retracting the
// source settles every copy, the first to settle opens the block's own ask, and the other two are
// copies of that ask and name it, never the retracted source, so the question waits in one place in
// one person's Inbox. The copies are an issue's documents, so what orders their settlements is the
// issue's owner lock, which each takes first (lockArtifactOwner); no copy lock does
// (lockProjectCopies). The retraction arms the three copies' settlements (cutSourceArmingCopies),
// and the test runs them itself, each on a goroutine of its own at the generation that arming left
// (settleRoom), all three at once. Each is held past its reconciliation until the others have
// reconciled too or wait on the owner lock: without the lock all three would read their copy
// sources before any committed, and each would open an ask. The fake stays short of the moment the
// armed timers are due, so none of them settles a copy again, and the source edit's own settlement,
// armed for that moment too, never runs, which changes nothing: it would find nothing owed. Which
// copy settles first is not fixed, so the test names none.
func TestThreeCopiesOfARetractedAskShareTheOneAskTheFirstOpens(t *testing.T) {
	t.Parallel()
	service, fake, original := newTestServiceOnFakeClock(t)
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
	cutSourceArmingCopies(t, service, fake, original, 1, copies...)

	reconciled := newSettlementBarrier(t, service, len(copies), ownerLockOrder)
	service.afterSettleReconcile = reconciled.hook
	settling := settleRoomsAtOnce(t, service, copies)
	reconciled.open(t)
	testwait.Returns(t, "the three copies' settlements to return once the barrier opened", settling.Wait)
	service.afterSettleReconcile = nil
	requireCopiesShareOneAsk(t, service, copies)
}

// requireCopiesShareOneAsk requires what the settlements of copies leave once each has returned:
// one open ask under shared, on a copy that the other copies name (sharesOneAsk), and no
// settlement pending. It fails naming what it read.
func requireCopiesShareOneAsk(t *testing.T, service *Service, copies []string) {
	t.Helper()
	open := openAsksUnder(t, service, "shared")
	shown := map[string]string{}
	for _, copy := range copies {
		shown[copy] = asAgentReadsIt(t, service, copy)
	}
	pending := pendingSettlements(t, service)
	if len(open) != 1 || pending != 0 || !sharesOneAsk(t, service, copies, open[0], shown) {
		t.Fatalf("open asks under shared = %v, pending settlements = %d, want one open ask on a copy that the other copies name, none pending; copies:\n%v", open, pending, shown)
	}
}

// sharesOneAsk reports whether opener, a copy holding the block's one open ask, is one of copies
// and every other copy names that ask in copied_from and never the retracted source, as each copy
// reads to an agent (shown, asAgentReadsIt).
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

// copyLockWait is the LIKE pattern of a statement waiting on a project's copy lock.
const copyLockWait = "%" + projectCopiesLock + "%"

// ownerLockWait is the LIKE pattern of a statement waiting on an owner lock: store.LockOwner's
// statement names its result owner_lock.
const ownerLockWait = "%as owner_lock%"

// orderingLock is a lock that orders sibling settlements, so while a barrier holds the settlement
// that took it the others wait on it: its name, for the barrier's reading, and the LIKE pattern of
// the statement a settlement waiting on it runs (lockWaits).
type orderingLock struct{ name, wait string }

var (
	// copyLockOrder orders the copy bookkeeping of a project's documents (lockProjectCopies).
	copyLockOrder = orderingLock{name: "the project's copy lock", wait: copyLockWait}
	// ownerLockOrder orders every settlement of an issue's documents, each of which takes it first
	// (lockArtifactOwner).
	ownerLockOrder = orderingLock{name: "the issue's owner lock", wait: ownerLockWait}
)

// settlementBarrier holds each settlement that calls its hook (afterSettleLock,
// afterSettleReconcile) until the test opens it, which the test does once all n have called it or
// wait on the lock that orders them (lock). The hook runs on settlement's goroutine, where no wait
// may fail the test, so it holds the settlement and does nothing else: the wait for the n is the
// test goroutine's (open), which fails naming what it read last. A settlement that calls the hook
// once the barrier is open goes straight on. The hook also lets its settlement go once the shared
// wait's context ends (testwait.Context), at the give-up or as the test ends, before the service's
// shutdown, so a row that fails before it opens the barrier leaves no settlement held.
type settlementBarrier struct {
	service *Service
	n       int
	lock    orderingLock
	arrived atomic.Int32
	gate    chan struct{}
	ended   <-chan struct{}
}

func newSettlementBarrier(t *testing.T, service *Service, n int, lock orderingLock) *settlementBarrier {
	t.Helper()
	return &settlementBarrier{service: service, n: n, lock: lock, gate: make(chan struct{}), ended: testwait.Context(t).Done()}
}

// hook is the settlement hook: it counts the settlement in and holds it until the barrier opens.
func (b *settlementBarrier) hook(string) {
	b.arrived.Add(1)
	select {
	case <-b.gate:
	case <-b.ended:
	}
}

// open waits until each of the n settlements has called the hook or waits on the barrier's lock,
// then lets every settlement it holds go on.
func (b *settlementBarrier) open(t *testing.T) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d settlements to reach the barrier or wait on %s", b.n, b.lock.name), func() (string, bool) {
		waiting := lockWaits(t, context.Background(), b.service.store, b.lock.wait)
		reached := int(b.arrived.Load())
		return fmt.Sprintf("%d at the barrier, %d waiting on %s", reached, waiting, b.lock.name), reached+waiting >= b.n
	})
	close(b.gate)
}

// roomGeneration is document's room generation once its live updates are durable, the generation a
// settlement of it runs at (settleCurrentGeneration). Its two waits are on the room's idle signal
// (waitForPendingUpdates, waitForDurableAppends) and go through the shared wait, whose one bound is
// the test binary's deadline (testwait.Returns, testwait.Context).
func roomGeneration(t *testing.T, service *Service, document string) uint64 {
	t.Helper()
	ctx := testwait.Context(t)
	for _, wait := range []struct {
		what  string
		until func(context.Context, string) error
	}{
		{"live updates to reach persistence", service.waitForPendingUpdates},
		{"live updates to become durable", service.waitForDurableAppends},
	} {
		var err error
		testwait.Returns(t, wait.what, func() { err = wait.until(ctx, document) })
		if err != nil {
			t.Fatalf("wait for %s: %v", wait.what, err)
		}
	}
	state := service.room(document)
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.roomGeneration
}

// settleRoomsAtOnce starts a settlement of each of rooms on a goroutine of its own, at the
// generation its live updates left (roomGeneration, read before any starts), and returns the group
// the goroutines count in. The caller installs its settlement hooks first, which hold them.
func settleRoomsAtOnce(t *testing.T, service *Service, rooms []string) *sync.WaitGroup {
	t.Helper()
	generations := make([]uint64, len(rooms))
	for index, room := range rooms {
		generations[index] = roomGeneration(t, service, room)
	}
	settling := new(sync.WaitGroup)
	for index, room := range rooms {
		settling.Go(func() { service.settleRoom(room, generations[index]) })
	}
	return settling
}

// Three copies of one open ask on a project's documents, settling at once after settlement retracts
// the ask, open one ask between them. A project document's owner row is the document itself, so no
// row orders its siblings' settlements; the project's copy lock does. Each settlement is held past
// its room lock until all three hold theirs, and past its reconciliation until the others have
// reconciled too or wait on the copy lock: without the lock all three would read their copy sources
// before any committed, and each would open an ask.
func TestThreeProjectCopiesOfARetractedAskSettlingAtOnceShareOneAsk(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	service.settle = stagedAhead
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

	locked := newSettlementBarrier(t, service, len(copies), copyLockOrder)
	reconciled := newSettlementBarrier(t, service, len(copies), copyLockOrder)
	service.afterSettleLock = locked.hook
	service.afterSettleReconcile = reconciled.hook
	settling := settleRoomsAtOnce(t, service, copies)
	locked.open(t)
	reconciled.open(t)
	testwait.Returns(t, "the three copies' settlements to return once the barriers opened (a deadlock on the project's copy lock never does)", settling.Wait)
	service.afterSettleLock, service.afterSettleReconcile = nil, nil
	requireCopiesShareOneAsk(t, service, copies)
}

// A copy settling while its source is answered: the answer runs in the answer route's order (the
// source's owner row and ask row, then SettleCopiesOf, which marks the copy owed and holds its
// pending row, then the source's block, then the ask.answered event), and the copy's settlement,
// whose block the copy no longer holds, takes no copy lock and so runs beside it. The settlement
// deletes its own pending row before it appends an event, so it waits for the answer holding no
// lock the answer needs, and both finish. Its events lock only the copy's own row, which the
// answer, appending on its source's owner, never takes, so a settlement that deleted the row after
// them would wait for the answer too; what fails this test is a lock the two come to share in
// opposite orders.
func TestACopySettlingWhileItsSourceIsAnsweredWaitsForTheAnswerAndNeitherFails(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	service.settle = stagedAhead
	ctx := testwait.Context(t)
	shared := ":::ask{#shared urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"
	original := createProjectDocument(t, service.store, "# Original")
	seedServiceText(t, service, original, "Context\n\n"+shared)
	settleCurrentGeneration(t, service, original)
	source := blockAskOn(t, service, original, "shared")
	copied := createProjectDocument(t, service.store, "# Copy")
	seedServiceText(t, service, copied, "Kept\n\n"+shared)
	settleCurrentGeneration(t, service, copied)
	requireCopiedStates(t, service, copied, `copied_from="`+source.ID+`"`)
	// The copy's live text drops the block while its latest version still holds it, so the answer
	// marks the copy owed and the copy's settlement has no copy to read the source of.
	editLiveTree(t, service, copied, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = tree.Children[:1]
		return tree
	})
	generation := roomGeneration(t, service, copied)

	settled := make(chan error, 1)
	if err := answerSource(ctx, service, original, source, func() error {
		go func() {
			service.settleRoom(copied, generation)
			settled <- nil
		}()
		return queuedOnLock(service.store, "%delete from doc_settlements_pending%", settled)
	}); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the copy's settlement to finish", settled)
	state := service.room(copied)
	state.mu.Lock()
	failures := state.settleFailures
	state.mu.Unlock()
	if failures != 0 {
		t.Fatalf("the copy's settlement failed %d time(s) beside the answer, want none", failures)
	}
	var text string
	if err := service.store.Pool.QueryRow(ctx, `
		select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, copied).Scan(&text); err != nil {
		t.Fatalf("read the copy's latest version: %v", err)
	}
	if strings.Contains(text, "#shared") {
		t.Fatalf("the copy's settlement did not version its text without the block:\n%s", text)
	}
}

// answerSource answers source, the ask of the block shared on the project document original, as
// closeSource does, with eu-west-1. between runs right after SettleCopiesOf.
func answerSource(ctx context.Context, service *Service, original string, source model.Ask, between func() error) error {
	region := "eu-west-1"
	answer := model.AskAnswer{User: "alice", Selected: []string{}, Text: &region, At: time.Date(2026, 10, 9, 9, 0, 0, 0, time.UTC)}
	return closeSource(ctx, service, original, "shared", source, &answer, between)
}

// closeSource answers source, the ask of blockID on original, with answer, or resolves it when
// answer is nil, in its route's order (closeAskTx, the answer's WriteBlock, the resolve's Apply)
// and its two phases: the source's owner lock and its read of the ask row, then SettleCopiesOf,
// which takes the project's copy lock and queues the copies' pending rows, then the answer or the
// resolution through the one writer of an ask's answer state (Ledger.PlanSettle, WriteAskResolution:
// on the ask's node, then its row), the source's block kept in step with it
// (KeepAskBlockInStep: the roll window's attributes while another build serves, the ones a version
// keeps on a fleet of one build) and the ask.answered or ask.resolved event, with what the answer
// or the resolution states on the ask's node right after it, queued as a route joined to the
// ledger queues its own writes, and commits: the write phase writes the copies' pending rows first.
// between, when set, runs while the write phase stands right after those rows, holding the copy
// lock and the copies' pending rows: the batch waits there on a gate lock this helper holds
// (closeSourceGate) until between has returned, so the statements after the rows run only then.
// It returns its error rather than failing the test, so it can run off the test's goroutine. Once
// the commit runs beside between, every path opens the gate and takes the commit's result before
// this returns: between reports its failure as its error, which this returns, rather than ending
// the test, and the waits here return theirs at the shared wait's give-up (testwait.InHelper,
// testwait.ReceiveInHelper). From then on the transaction is the committing goroutine's, which
// ends it once the commit returns, so not even a return at the give-up, with the commit still
// running, rolls it back under the commit.
func closeSource(ctx context.Context, service *Service, original, blockID string, source model.Ask, answer *model.AskAnswer, between func() error) error {
	alice := model.Actor{Kind: "user", ID: "alice"}
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin closing the source: %w", err)
	}
	closing, ledger := service.Join(ctx, tx)
	// The transaction and its ledger are this function's to end, by discarding the ledger and then
	// rolling back, until it hands them to the goroutine that commits them beside between (handedOver).
	handedOver := false
	defer func() {
		if !handedOver {
			ledger.Discard()
			_ = tx.Rollback(context.Background())
		}
	}()
	owner, _, err := lockArtifactOwner(ctx, tx, original)
	if err != nil {
		return fmt.Errorf("lock the source's owner: %w", err)
	}
	// The route reads the ask under the owner's lock, with no row lock (readAskForTransition).
	if _, err := tx.Exec(ctx, `select 1 from asks where id = $1`, source.ID); err != nil {
		return fmt.Errorf("read the source ask: %w", err)
	}
	if err := service.SettleCopiesOf(closing, source); err != nil {
		return fmt.Errorf("mark the copies owed: %w", err)
	}
	var gate *pgxpool.Conn
	openGate := func() error { return nil }
	if between != nil {
		if gate, err = service.store.Pool.Acquire(ctx); err != nil {
			return fmt.Errorf("acquire the gate's connection: %w", err)
		}
		defer gate.Release()
		if _, err := gate.Exec(ctx, `select pg_advisory_lock($1)`, closeSourceGate); err != nil {
			return fmt.Errorf("hold the gate: %w", err)
		}
		opened := false
		openGate = func() error {
			if opened {
				return nil
			}
			opened = true
			_, err := gate.Exec(context.Background(), `select pg_advisory_unlock($1)`, closeSourceGate)
			return err
		}
		defer openGate()
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			b.Queue("pass the gate", `select pg_advisory_xact_lock($1) as close_source_gate`, closeSourceGate)
			return nil
		}); err != nil {
			return fmt.Errorf("queue the gate: %w", err)
		}
	}
	eventType := "ask.resolved"
	var held graphstore.Uncaused
	if answer != nil {
		eventType = "ask.answered"
		change := asks.Answered(*answer)
		change.Who, change.At, change.Held = alice, answer.At, &held
		settled, err := ledger.PlanSettle(closing, source.ID, change)
		if err != nil {
			return fmt.Errorf("plan the source's answer: %w", err)
		}
		if err := ledger.Queue(settled.Queue); err != nil {
			return fmt.Errorf("queue the source's answer: %w", err)
		}
		source.State, source.Answer, source.Resolution = settled.Ask.State, settled.Ask.Answer, settled.Ask.Resolution
	} else if source, err = WriteAskResolution(closing, tx, source, "resolved", "Waived.", alice, &held); err != nil {
		return fmt.Errorf("resolve the source ask: %w", err)
	}
	source.BlockID, source.BlockArtifactID = &blockID, &original
	if err := service.KeepAskBlockInStep(closing, source, alice); err != nil {
		return fmt.Errorf("keep the source's block in step: %w", err)
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		if err := service.events.QueueAppend(b, documentAskEvent(
			owner, original, eventType, alice, model.NewAskEventPayload(source, model.ReferenceChanges{}, original),
		), func(model.Event) {}); err != nil {
			return err
		}
		graphstore.QueueCaused(b, held, graphstore.LatestEvent)
		return nil
	}); err != nil {
		return fmt.Errorf("queue the source's close: %w", err)
	}
	if between == nil {
		if err := ledger.Commit(ctx); err != nil {
			return fmt.Errorf("commit closing the source: %w", err)
		}
		return nil
	}
	committed := make(chan error, 1)
	handedOver = true
	go func() {
		err := ledger.Commit(ctx)
		ledger.Discard()
		_ = tx.Rollback(context.Background())
		committed <- err
	}()
	reached := func() error {
		var failure error
		if err := testwait.InHelper("closeSource", "the close's write phase to reach the gate", func() bool {
			select {
			case err := <-committed:
				committed <- err
				failure = fmt.Errorf("the close committed (%v) before its write phase reached the gate", err)
				return true
			default:
			}
			waiting, err := storetest.CountLockWaits(ctx, service.store, "%close_source_gate%")
			if err != nil {
				failure = err
				return true
			}
			return waiting > 0
		}); err != nil {
			return err
		}
		return failure
	}
	// Whatever happens here, the gate opens before this returns, and the commit's result is taken
	// before it too, except at the shared wait's give-up (testwait.ReceiveInHelper).
	reachErr := reached()
	var betweenErr error
	if reachErr == nil {
		betweenErr = between()
	}
	openErr := openGate()
	commitErr, receiveErr := testwait.ReceiveInHelper("closeSource", "the close's commit to return once its gate opened", committed)
	switch {
	case reachErr != nil:
		return reachErr
	case betweenErr != nil:
		return betweenErr
	case openErr != nil:
		return fmt.Errorf("open the gate: %w", openErr)
	case receiveErr != nil:
		return receiveErr
	case commitErr != nil:
		return fmt.Errorf("commit closing the source: %w", commitErr)
	}
	return nil
}

// closeSourceGate is the advisory lock closeSource's write phase waits on while between runs.
const closeSourceGate int64 = 0x434C4F5345474154

// queuedOnLock waits until a statement matching like waits on a lock, for closeSource's between,
// which may not end the test: the close's commit is running beside it, and closeSource opens its
// gate and takes the commit's result only once between has returned, so between hands its failure
// back for closeSource to return then. The failure is the waiting operation's result, when
// returned yields it before any such statement waits; a failed read of the lock waits; or the
// shared wait's give-up (testwait.InHelper).
func queuedOnLock(database *store.Store, like string, returned <-chan error) error {
	var failure error
	if err := testwait.InHelper("closeSource's between", "a statement matching "+like+" to wait on a lock", func() bool {
		select {
		case err := <-returned:
			failure = fmt.Errorf("the operation returned (%v) before any statement matching %s waited on a lock", err, like)
			return true
		default:
		}
		waiting, err := storetest.CountLockWaits(context.Background(), database, like)
		if err != nil {
			failure = fmt.Errorf("count the statements waiting on a lock matching %s: %w", like, err)
			return true
		}
		return waiting > 0
	}); err != nil {
		return err
	}
	return failure
}

// A copy settling while its source is answered, with the copy's block still in it, so both take the
// project's copy lock (the copy's settlement to read its source, the answer to mark the copy owed),
// in either order. Whichever takes it first finishes holding nothing the other holds while it waits
// there: the answer holds the source's owner and ask rows, which settlement only reads, and the
// settlement holds the copy's owner row, which the answer's mark of the copy's pending row reaches
// only through a foreign key's `for key share`. Both finish, nothing is owed once the settlement
// after the answer has run, and the copy shows its source's answer as an agent reads it, rendered
// from the source's ask, while the copy's latest version holds only what a version keeps of it, on
// a fleet of one build: the source's state, who answered and when, and the copy's provenance, from
// the source's node (keptAskState), never the answer's words.
func TestACopyAndItsSourcesAnswerTakingTheCopyLockInEitherOrderBothFinish(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"answer first", "settlement first"} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			service, _ := newTestService(t)
			service.settle = stagedAhead
			ctx := testwait.Context(t)
			shared := ":::ask{#shared urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"
			original := createProjectDocument(t, service.store, "# Original")
			seedServiceText(t, service, original, "Context\n\n"+shared)
			settleCurrentGeneration(t, service, original)
			source := blockAskOn(t, service, original, "shared")
			copied := createProjectDocument(t, service.store, "# Copy")
			seedServiceText(t, service, copied, "Kept\n\n"+shared)
			settleCurrentGeneration(t, service, copied)
			requireCopiedStates(t, service, copied, `state="open" `+copiedFrom(t, service, source.ID, original))
			answeredCopy := `state="answered" answered_by="alice" answered_at="2026-10-09T09:00:00Z" selected=[] answer="eu-west-1" ` +
				copiedFrom(t, service, source.ID, original)
			keptCopy := ":::ask{#shared urgency=\"med\" multiple=\"false\" state=\"answered\" answered_by=\"alice\" answered_at=\"2026-10-09T09:00:00Z\" " +
				copiedFrom(t, service, source.ID, original) + "}\nWhich region?\n:::\n"
			// The copy owes a settlement and still holds the block, so that settlement reads its source
			// under the copy lock.
			editLiveTree(t, service, copied, replaceRun("Kept", "Kept again"))
			generation := roomGeneration(t, service, copied)

			settled := make(chan error, 1)
			settle := func() {
				service.settleRoom(copied, generation)
				settled <- nil
			}
			switch order {
			case "answer first":
				// The answer holds the copy lock and the copy's pending row while the copy's settlement
				// waits on the lock, then appends its event and commits.
				if err := answerSource(ctx, service, original, source, func() error {
					go settle()
					return queuedOnLock(service.store, copyLockWait, settled)
				}); err != nil {
					t.Fatal(err)
				}
				awaitDone(t, "the copy's settlement", settled)
				// The answer's commit armed the copy's settlement again (scheduleSettle), which moves
				// the room's generation, so the settlement it held off, which read the source as the
				// answer left it, stops at its supersession check or versions the copy first, and
				// leaves the rest to the settlement the answer armed, which runs here.
				settleCurrentGeneration(t, service, copied)
			case "settlement first":
				// The copy's settlement holds the copy lock, reconciled, while the answer waits on it.
				// The hook counts each settlement of the copy that reaches it and holds the first
				// alone; a row that fails while it is held lets it go in its cleanup, which runs
				// before the service's shutdown. Once the first has returned and the hook is taken
				// out, the count must be one: a second settlement of the copy that reached the hook
				// while it was installed fails the row.
				reconciled, proceed := make(chan struct{}), make(chan struct{})
				letSettlementGo := sync.OnceFunc(func() { close(proceed) })
				testcleanup.Add(t, letSettlementGo)
				var reconciles atomic.Int32
				service.afterSettleReconcile = func(room string) {
					if room == copied && reconciles.Add(1) == 1 {
						close(reconciled)
						<-proceed
					}
				}
				go settle()
				testwait.Until(t, "the copy's settlement to reconcile", func() (bool, bool) {
					select {
					case <-reconciled:
						return true, true
					case <-settled:
						t.Fatal("the copy's settlement returned without reconciling")
					default:
					}
					return false, false
				})
				answered := make(chan error, 1)
				go func() { answered <- answerSource(ctx, service, original, source, nil) }()
				waitForLockWait(t, ctx, service.store, copyLockWait, answered)
				letSettlementGo()
				awaitDone(t, "the copy's settlement", settled)
				service.afterSettleReconcile = nil
				if n := reconciles.Load(); n != 1 {
					t.Fatalf("%d settlements of the copy reached the reconcile hook while it was installed, want the one it held", n)
				}
				awaitDone(t, "the answer", answered)
				// The settlement read the source before the answer, and the copy owes the settlement
				// the answer marked. The copy shows the answer to an agent at once, read from the
				// source's node, before that settlement writes the kept state into the copy's bytes.
				requireCopiedStates(t, service, copied, answeredCopy)
				if owed := copyOwed(t, service, copied); owed != 1 {
					t.Fatalf("the copy owes %d settlements after the answer, want the one it marked", owed)
				}
				settleCurrentGeneration(t, service, copied)
			}
			state := service.room(copied)
			state.mu.Lock()
			failures := state.settleFailures
			state.mu.Unlock()
			if failures != 0 {
				t.Fatalf("the copy's settlement failed %d time(s) beside the answer, want none", failures)
			}
			var markdown string
			if err := service.store.Pool.QueryRow(ctx, `
				select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1
			`, copied).Scan(&markdown); err != nil {
				t.Fatalf("read the copy's latest version: %v", err)
			}
			if !strings.Contains(markdown, "\n"+keptCopy) {
				t.Fatalf("the copy's latest version reads:\n%s\nwant its block whole, holding its source's kept state from the source's node and none of the answer's words:\n%s", markdown, keptCopy)
			}
			requireCopiedStates(t, service, copied, answeredCopy)
			if count, owed := asksOn(t, service, copied), copyOwed(t, service, copied); count != 0 || owed != 0 {
				t.Fatalf("the copy holds %d asks and owes %d settlements, want none of either", count, owed)
			}
		})
	}
}

// awaitDone waits for what, which sends its result on done, failing the test on an error.
func awaitDone(t *testing.T, what string, done <-chan error) {
	t.Helper()
	if err := testwait.Receive(t, what+" to finish", done); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// copyOwed is how many pending settlements document owes: 0 or 1.
func copyOwed(t *testing.T, service *Service, document string) int {
	t.Helper()
	var owed int
	if err := service.store.Pool.QueryRow(context.Background(), `
		select count(*) from doc_settlements_pending where artifact_id = $1
	`, document).Scan(&owed); err != nil {
		t.Fatalf("read the document's pending settlement: %v", err)
	}
	return owed
}

// The earliest asked match is the source whichever wording it matched on: ask A asks a question
// first and is reworded twice, ask B is asked later and reworded into A's first wording, and a copy
// asking that wording is a copy of A, though only B asks it now.
func TestACopyNamesTheEarliestAskedMatchThoughALaterAskAsksItsWordingNow(t *testing.T) {
	t.Parallel()
	service, original := newTestService(t)
	service.settle = stagedAhead
	block := func(question string) string {
		return ":::ask{#tie urgency=\"med\" multiple=\"false\"}\n" + question + "\n:::\n"
	}
	seedServiceText(t, service, original, block("Question X?"))
	settleCurrentGeneration(t, service, original)
	editLiveTree(t, service, original, replaceRun("Question X?", "Question Y?"))
	settleCurrentGeneration(t, service, original)
	editLiveTree(t, service, original, replaceRun("Question Y?", "Question W?"))
	settleCurrentGeneration(t, service, original)
	var earlier string
	if err := service.store.Pool.QueryRow(context.Background(), `select id::text from asks where block_artifact_id = $1`, original).Scan(&earlier); err != nil {
		t.Fatalf("read the earlier ask: %v", err)
	}
	later := createIssueDocument(t, service.store, 1, "# Later")
	seedServiceText(t, service, later, block("Question Z?"))
	settleCurrentGeneration(t, service, later)
	editLiveTree(t, service, later, replaceRun("Question Z?", "Question X?"))
	settleCurrentGeneration(t, service, later)
	var question string
	if err := service.store.Pool.QueryRow(context.Background(), `select question from asks where block_artifact_id = $1 and state = 'open'`, later).Scan(&question); err != nil || question != "Question X?" {
		t.Fatalf("the later document's own ask asks %q (%v), want A's first wording", question, err)
	}
	copied := createIssueDocument(t, service.store, 1, "# Copy")
	seedServiceText(t, service, copied, block("Question X?"))
	settleCurrentGeneration(t, service, copied)
	if count := asksOn(t, service, copied); count != 0 {
		t.Fatalf("the copy opened %d asks, want none", count)
	}
	requireCopiedStates(t, service, copied, `#tie state="open" `+copiedFrom(t, service, earlier, original)+"\n")
}

// copiesOf pairs each ask's block id with the patterns of that block's own opener
// (copyOpenerArgs): a document of the owner that holds the block under the second id, with an ask
// of its own there, and no block under the first id, is no copy of either ask, though its markdown
// matches the second id's patterns and it holds no ask under the first. Only the document holding
// the block under the first id, with no ask of its own, is a copy.
func TestCopiesOfPairsEachAsksBlockIDWithItsOwnOpener(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	ask := func(id string) string {
		return ":::ask{" + pmdoc.TypedBlockIDAttribute(id) + " urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"
	}
	first, second := "pair-first", "pair-second"
	source := createIssueDocument(t, service.store, 1, "Context\n\n"+ask(first)+"\n"+ask(second))
	copied := createIssueDocument(t, service.store, 1, "Copy\n\n"+ask(first))
	own := createIssueDocument(t, service.store, 1, "Own\n\n"+ask(second))
	ctx := context.Background()
	if _, err := service.store.Pool.Exec(ctx, `
		insert into asks (issue_key, author, question, block_id, block_artifact_id)
		values ('DOC-1', '{"kind":"user","id":"alice"}', 'Which region?', $1, $2::uuid)
	`, second, own); err != nil {
		t.Fatalf("open the ask of its own under %q on %s: %v", second, own, err)
	}
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	issue := "DOC-1"
	found, err := copiesOf(ctx, tx, documentAsks{artifactID: source, owner: artifactOwner{IssueKey: &issue}, asks: []model.Ask{{BlockID: &first}, {BlockID: &second}}})
	if err != nil {
		t.Fatalf("copiesOf: %v", err)
	}
	if !slices.Equal(found, []string{copied}) {
		t.Fatalf("copies of the asks under %q and %q = %v, want only %s, and not %s, which holds its own ask under %q", first, second, found, copied, own, second)
	}
}
