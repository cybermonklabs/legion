package docs

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const copiedKeptBlock = ":::ask{#copy-kept urgency=\"med\" multiple=\"false\"}\nShip on Monday?\n\n- Yes: Monday.\n- No: Later.\n:::\n"

const copiedChangedBlock = ":::ask{#copy-changed urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"

// carolsAnswer is the answer of the source of the copied ask whose state no carry changes, so a
// carry that takes that ask for changed names carol.
var carolsAnswer = model.AskAnswer{User: "carol", Selected: []string{"Yes"}, At: time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)}

// copiedCarryGate is a FormGate double that keeps, for each call, the document it was asked about
// and the people CopiedCarryActors names in the call's context.
type copiedCarryGate struct {
	mu     sync.Mutex
	breaks bool
	calls  []copiedCarryCall
}

type copiedCarryCall struct {
	document model.AskApprovalDocument
	actors   []string
}

func (g *copiedCarryGate) gate(ctx context.Context, _ pgx.Tx, _ *model.AskApproval, document model.AskApprovalDocument) (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, copiedCarryCall{document: document, actors: actorNames(CopiedCarryActors(ctx))})
	return g.breaks, nil
}

func (g *copiedCarryGate) callsOn(artifactID string) []copiedCarryCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	var calls []copiedCarryCall
	for _, call := range g.calls {
		if call.document.ArtifactID == artifactID {
			calls = append(calls, call)
		}
	}
	return calls
}

func actorNames(actors []model.Actor) []string {
	names := make([]string, 0, len(actors))
	for _, actor := range actors {
		names = append(names, actor.Kind+":"+actor.ID)
	}
	slices.Sort(names)
	return names
}

// seedCopiedCarrySource writes the two source asks into original: copy-kept answered by carol and
// copy-changed open.
func seedCopiedCarrySource(t *testing.T, service *Service, original string) (kept, changed model.Ask) {
	t.Helper()
	seedServiceText(t, service, original, "Context\n\n"+copiedKeptBlock+"\n"+copiedChangedBlock)
	settleCurrentGeneration(t, service, original)
	kept = blockAskOn(t, service, original, "copy-kept")
	answerAskOnItsNode(t, service, kept.ID, carolsAnswer)
	return kept, blockAskOn(t, service, original, "copy-changed")
}

// approvedCopyOfTwoAsks is a copy of both source asks, settled, with alice's approval of its
// latest version.
func approvedCopyOfTwoAsks(t *testing.T, service *Service, original string) (copied string, approved int, changed model.Ask) {
	t.Helper()
	kept, changed := seedCopiedCarrySource(t, service, original)
	copied = createIssueDocument(t, service.store, 1, "# Copy")
	seedServiceText(t, service, copied, "Record\n\n"+copiedKeptBlock+"\n"+copiedChangedBlock)
	settleCurrentGeneration(t, service, copied)
	if count := asksOn(t, service, copied); count != 0 {
		t.Fatalf("the copy opened %d asks, want none", count)
	}
	requireCopiedStates(t, service, copied,
		`#copy-kept state="answered" answered_by="carol" answered_at="2026-10-08T12:00:00Z" selected=["Yes"] `+copiedFrom(t, service, kept.ID, original)+"\n",
		`#copy-changed state="open" `+copiedFrom(t, service, changed.ID, original)+"\n")
	approved = latestVersionNumber(t, service, copied)
	approveStoredVersion(t, service.store, copied, approved, "alice")
	return copied, approved, changed
}

// answerCopiedSourceAsBob answers copy-changed's source as bob and settles the copy, which writes
// the version where that copied ask's state changed and copy-kept's did not.
func answerCopiedSourceAsBob(t *testing.T, service *Service, original, copied string, changed model.Ask, approved int) int {
	t.Helper()
	region := "us-east-1"
	answer := model.AskAnswer{User: "bob", Selected: []string{}, Text: &region, At: time.Date(2026, 10, 9, 9, 0, 0, 0, time.UTC)}
	if err := closeSource(context.Background(), service, original, "copy-changed", changed, &answer, nil); err != nil {
		t.Fatal(err)
	}
	settleCurrentGeneration(t, service, copied)
	latest := latestVersionNumber(t, service, copied)
	if latest != approved+1 {
		t.Fatalf("the copy's settlement left version %d, want version %d, the one its source's answer settles into", latest, approved+1)
	}
	before := askServerAttributesOff(versionMarkdown(t, service.store, copied, approved))
	markdown := versionMarkdown(t, service.store, copied, latest)
	if askServerAttributesOff(markdown) != before {
		t.Fatalf("version %d = %s, want version %d's text but for its ask blocks' server-owned attributes", latest, markdown, approved)
	}
	for _, want := range []string{
		`#copy-changed urgency="med" multiple="false" state="answered" answered_by="bob" `,
		`#copy-kept urgency="med" multiple="false" state="answered" answered_by="carol" `,
	} {
		if !strings.Contains(markdown, want) {
			t.Fatalf("version %d = %s, want it to hold %s", latest, markdown, want)
		}
	}
	return latest
}

var storedAskServerAttribute = regexp.MustCompile(` (state|answered_by|answered_at|selected|answer|copied_from|copied_from_document)="[^"]*"`)

func askServerAttributesOff(markdown string) string {
	return storedAskServerAttribute.ReplaceAllString(markdown, "")
}

// carriedOnce runs carryNewestApproval once over rendered, in a transaction it rolls back, and
// answers what its gate saw.
func carriedOnce(t *testing.T, service *Service, artifactID string, number, approved int, rendered renderedTree) []copiedCarryCall {
	t.Helper()
	ctx := withSchemaContext(context.Background(), pmdoc.CurrentSchemaContext())
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	newest, err := NewestReview(ctx, tx, artifactID)
	if err != nil {
		t.Fatalf("read the copy's newest review: %v", err)
	}
	if newest == nil || newest.State != "approved" || newest.Version != approved {
		t.Fatalf("the copy's newest review = %+v, want alice's approval of version %d", newest, approved)
	}
	gate := &copiedCarryGate{}
	if err := carryNewestApproval(ctx, service.logger, tx, service.events, gate.gate, artifactID, number, rendered, nil, *newest, service.origins, decisionStepCases{}, func(model.Event) {}); err != nil {
		t.Fatalf("carry the approval: %v", err)
	}
	carried, err := NewestReview(ctx, tx, artifactID)
	if err != nil {
		t.Fatalf("read the carried review: %v", err)
	}
	if carried == nil || carried.State != "approved" || carried.Version != number || carried.CarriesVersion == nil || *carried.CarriesVersion != approved ||
		carried.Reason == nil || !strings.HasPrefix(*carried.Reason, fmt.Sprintf(carriedReasonPrefix, approved)) {
		t.Fatalf("the newest review after the carry = %+v, want the approval of version %d carried to version %d", carried, approved, number)
	}
	return gate.calls
}

// Both branches of carryNewestApproval read a copied ask's state at the approved version, the
// record branch from the approved version's carry records and the whole-tree branch from its tree,
// and so name the same people for one version.
func TestACopiedAskCarryNamesTheSameActorsOnBothBranches(t *testing.T) {
	t.Parallel()
	service, original := newTestService(t)
	service.settle = time.Hour
	copied, approved, changed := approvedCopyOfTwoAsks(t, service, original)
	// The settlement's own carry must write nothing, so alice's approval of the approved version
	// stays the copy's newest review for the two carries below.
	service.SetFormGate((&copiedCarryGate{breaks: true}).gate)
	number := answerCopiedSourceAsBob(t, service, original, copied, changed, approved)

	markdown := versionMarkdown(t, service.store, copied, number)
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatalf("parse version %d: %v", number, err)
	}
	rendering, offsets, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil || rendering != markdown {
		t.Fatalf("version %d renders %q (%v), want its stored text", number, rendering, err)
	}
	records := carriedOnce(t, service, copied, number, approved, renderedTree{tree: pmdoc.WholeDocument(tree), markdown: markdown, offsets: offsets, layout: layout})
	whole := carriedOnce(t, service, copied, number, approved, renderedTree{tree: pmdoc.WholeDocument(tree), markdown: markdown})
	if len(records) != 1 || len(whole) != 1 {
		t.Fatalf("the gate was asked %d times on the record branch and %d on the whole-tree branch, want once each", len(records), len(whole))
	}
	want := []string{"user:bob"}
	if !slices.Equal(records[0].actors, want) || !slices.Equal(whole[0].actors, want) {
		t.Fatalf("the carry named %v on the record branch and %v on the whole-tree branch, want %v alone on both: carol answered the copied ask whose state stayed as approved", records[0].actors, whole[0].actors, want)
	}
}

// The copy's settlement writes the version its source's answer changed and carries the copy's
// approval across it, naming the source's answerer to the form gate and not the answerer of the
// copied ask whose state stayed as approved.
func TestACopiedAsksCarriedStateWriteNamesItsAnswerer(t *testing.T) {
	t.Parallel()
	service, original := newTestService(t)
	service.settle = time.Hour
	copied, approved, changed := approvedCopyOfTwoAsks(t, service, original)
	gate := &copiedCarryGate{}
	service.SetFormGate(gate.gate)
	number := answerCopiedSourceAsBob(t, service, original, copied, changed, approved)

	if reviews, approvals := carriedReviews(t, service.store, copied); reviews != 2 || approvals != 1 {
		t.Fatalf("the copy holds %d reviews and %d artifact.approved events, want alice's approval and the one its settlement carried", reviews, approvals)
	}
	carried, err := NewestReview(context.Background(), service.store.Pool, copied)
	if err != nil {
		t.Fatalf("read the copy's newest review: %v", err)
	}
	if carried == nil || carried.State != "approved" || carried.Version != number || carried.CarriesVersion == nil || *carried.CarriesVersion != approved {
		t.Fatalf("the copy's newest review = %+v, want the approval of version %d carried to version %d", carried, approved, number)
	}
	calls := gate.callsOn(copied)
	if len(calls) != 1 || calls[0].document.Version != number {
		t.Fatalf("the gate was asked about the copy %+v, want once, about version %d", calls, number)
	}
	if want := []string{"user:bob"}; !slices.Equal(calls[0].actors, want) {
		t.Fatalf("the carry named %v to the gate, want %v alone: carol answered the copied ask whose state stayed as approved", calls[0].actors, want)
	}
}

// An agent's prose edit of a copy reads, copies and renders only the block it edits, as
// TestACarryReadsNoUntouchedBlock holds of a document holding no copy, and carries no approval.
//
//nolint:paralleltest // countRenders records every document render in this process.
func TestAnAgentEditOfADocumentHoldingACopiedAskRendersNoUntouchedBlock(t *testing.T) {
	const prose = "Copy context version 0."
	const content = prose + "\n\n" +
		"::::decision{#d1}\nShip on Friday.\n\n:::reading{#r1}\nFriday morning.\n:::\n::::\n\n" +
		copiedKeptBlock + "\n" +
		":::ask{#q2 urgency=\"low\"}\nShip here?\n\n- Yes: Here.\n- No: Elsewhere.\n:::\n\n" +
		":::check{#k1 subject=\"code\" program=\"worker\"}\nThe check passes.\n:::\n"
	database := storetest.Open(t)
	original := createDocument(t, database, "# Original")
	copied := createDocument(t, database, content)
	tree, err := pmdoc.Parse(content)
	if err != nil {
		t.Fatal(err)
	}
	update, err := encodeDocumentTree(tree)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewPgVersioned(database).AppendUpdate(context.Background(), copied, update); err != nil {
		t.Fatalf("store version 1's document: %v", err)
	}
	service := newTestServiceOn(t, database)
	service.settle = stagedAhead
	kept, _ := seedCopiedCarrySource(t, service, original)
	readPointLoadRoom(t, service, copied)
	settleCurrentGeneration(t, service, copied)
	reconcileBlockIndex(t, service, "")
	requireCopiedStates(t, service, copied,
		`#copy-kept state="answered" answered_by="carol" answered_at="2026-10-08T12:00:00Z" selected=["Yes"] `+copiedFrom(t, service, kept.ID, original)+"\n")
	approved := latestVersionNumber(t, service, copied)
	stampLatestVersionRenderer(t, service, copied, pmdoc.RendererVersion)
	approveStoredVersion(t, database, copied, approved, "alice")
	approvedText := versionMarkdown(t, database, copied, approved)
	edited := editWorkBlockHolding(t, service, copied, prose)
	gate := &copiedCarryGate{}
	service.SetFormGate(gate.gate)
	renders := countRenders(t)

	outcome, err := editCostApply(service, copied, []model.EditOp{{Op: "replace", Find: prose, With: "Copy context version 1."}}, nil)
	if err != nil || !outcome.Changed {
		t.Fatalf("the edit changed=%t, error %v", outcome.Changed, err)
	}
	if latest := latestVersionNumber(t, service, copied); latest != approved+1 {
		t.Fatalf("the edit left version %d, want version %d, which its carry compares", latest, approved+1)
	}
	work, held := readBlockWork(t, service)
	if !held {
		t.Fatal("the service has no block-work recorder")
	}
	editWorkOnlyBlocks(t, "the edit reads", work.Read, edited)
	editWorkOnlyBlocks(t, "the edit copies", work.Copied, edited)
	editWorkOnlyBlocks(t, "the edit renders", editWorkRenderedBlocks(work), edited)
	for _, whole := range work.Whole {
		if whole.Cause != wholeCauseApprovedVersion {
			t.Errorf("whole work %+v, want only the approved version's one render", whole)
		}
	}
	if len(work.Loaded) != 0 {
		t.Errorf("loaded %+v, want no stored history", work.Loaded)
	}
	if count := rendersOf(renders(), approvedText); count > 1 {
		t.Errorf("approved version A rendered %d times, want at most once", count)
	}
	if reviews, approvals := carriedReviews(t, database, copied); reviews != 1 || approvals != 0 {
		t.Errorf("the prose edit left %d reviews and %d carried approval events, want the original review alone", reviews, approvals)
	}
	if calls := gate.callsOn(copied); len(calls) != 0 {
		t.Errorf("the prose edit asked the form gate %+v, want no carry to reach it", calls)
	}
}
