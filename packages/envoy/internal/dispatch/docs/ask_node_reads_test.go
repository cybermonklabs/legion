package docs

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// If this test fails because it is brittle, delete it.
func TestACopysIDResolvesThroughItsNodesCopiedFromWhateverItsLineHolds(t *testing.T) {
	t.Parallel()
	service, original := newTestService(t)
	service.settle = time.Hour
	ctx := context.Background()
	seedServiceText(t, service, original, "Context\n\n"+shipBlock)
	settleCurrentGeneration(t, service, original)
	source := blockAskOn(t, service, original, "ship")
	copied := createIssueDocument(t, service.store, 1, "# Copy")
	seedServiceText(t, service, copied, "Record\n\n"+shipBlock)
	began := time.Now()
	settleCurrentGeneration(t, service, copied)
	provenance := " " + copiedFrom(t, service, source.ID, original)
	latest := latestVersionMarkdown(t, service, copied)
	if !strings.Contains(latest, provenance) {
		t.Fatalf("the copy's settled version reads:\n%s\nwant its opener naming its source,%s", latest, provenance)
	}
	finished := time.Now()
	copyVersion := latestVersionNumber(t, service, copied)
	if indexed := blockIndexAt(t, service.store, copied); indexed != nil {
		t.Fatalf("the copy's first settlement indexed %d, want a genuinely owed copy", *indexed)
	}
	var cause int64
	var who model.Actor
	if err := service.store.Pool.QueryRow(ctx, `
		select id, actor from events where type = 'artifact.version'
		and payload->>'artifact_id' = $1 and (payload->'version'->>'number')::int = $2
	`, copied, copyVersion).Scan(&cause, &who); err != nil {
		t.Fatalf("read the copy's original settlement cause: %v", err)
	}
	other := createIssueDocument(t, service.store, 1, "# Another source")
	otherQuestion := strings.Replace(shipBlock, source.Question, "Which rival proposal should we choose?", 1)
	if otherQuestion == shipBlock {
		t.Fatal("the competing source fixture did not change its question")
	}
	seedServiceText(t, service, other, "Record\n\n"+otherQuestion)
	settleCurrentGeneration(t, service, other)
	competitor := blockAskOn(t, service, other, "ship")
	if result, err := service.store.Pool.Exec(ctx, `
		update asks rival set question = original.question, options = original.options,
			multiple = original.multiple, urgency = original.urgency,
			created_at = original.created_at - interval '1 second'
		from asks original where rival.id = $1 and original.id = $2
	`, competitor.ID, source.ID); err != nil || result.RowsAffected() != 1 {
		t.Fatalf("make a competing source with identical content and an earlier date: %v", err)
	}
	editLiveTree(t, service, copied, func(tree *pmdoc.Node) *pmdoc.Node {
		delete(firstAsk(tree).Attrs.Block, "copied_from")
		return tree
	})
	if _, held := firstAsk(liveTree(t, service, copied)).Attrs.Block["copied_from"]; held {
		t.Fatal("the client edit did not remove the opener marker")
	}
	settleCurrentGeneration(t, service, copied)
	if got := firstAsk(liveTree(t, service, copied)).Attrs.Block["copied_from"]; got != source.ID {
		t.Fatalf("while still owed the second settlement restored copied_from=%v, want %s", got, source.ID)
	}
	editLiveTree(t, service, copied, replaceRun("Record", "Record again"))
	settleCurrentGeneration(t, service, copied)
	if indexed := blockIndexAt(t, service.store, copied); indexed != nil {
		t.Fatalf("a later small version indexed %d across the copy's owed predecessor", *indexed)
	}
	latest = latestVersionMarkdown(t, service, copied)
	latestCopyVersion := latestVersionNumber(t, service, copied)
	if latestCopyVersion <= copyVersion {
		t.Fatalf("the subsequent edit left the latest version at %d, want a write after %d", latestCopyVersion, copyVersion)
	}
	var owned int
	if err := service.store.Pool.QueryRow(ctx, `select count(*) from asks where block_artifact_id = $1 and block_id = 'ship'`, copied).Scan(&owned); err != nil || owned != 0 {
		t.Fatalf("the copy's later settlements recorded %d independent asks (%v), want none", owned, err)
	}
	requireCopyClaim := func() graphstore.Tuple {
		t.Helper()
		blockType, stated := copiedFromStated(t, service, copied, "ship")
		if blockType != "ask" || stated != source.ID {
			t.Fatalf("the copied block is %s and states %q, want ask copied from %s", blockType, stated, source.ID)
		}
		var node string
		if err := service.store.Pool.QueryRow(ctx, `select node_address from document_blocks where artifact_id = $1 and block_id = 'ship'`, copied).Scan(&node); err != nil {
			t.Fatal(err)
		}
		tuples, err := graphstore.CurrentOut(ctx, service.store.Pool, refs.BlockNodeKind, node, []string{graphstore.TupleCopiedFrom})
		if err != nil || len(tuples) != 1 {
			t.Fatalf("copy claims = %+v (%v), want one", tuples, err)
		}
		history, err := graphstore.History(ctx, service.store.Pool, refs.BlockNodeKind, node, graphstore.TupleCopiedFrom)
		if err != nil || len(history) != 1 {
			t.Fatalf("the durable copy history = %+v (%v), want exactly the original claim", history, err)
		}
		claim := tuples[0]
		if cause == 0 || claim.SourceEvent != cause || !claim.Who.SameAs(who) ||
			claim.At.Before(began.Truncate(time.Microsecond)) || claim.At.After(finished.Truncate(time.Microsecond)) {
			t.Fatalf("copy claim event %d, actor %+v and time %s, want original event %d, actor %+v and settlement in [%s, %s]", claim.SourceEvent, claim.Who, claim.At, cause, who, began, finished)
		}
		return claim
	}
	reconcileBlockIndex(t, service, "")
	if indexed := blockIndexAt(t, service.store, copied); indexed == nil || *indexed != latestCopyVersion {
		t.Fatalf("the drain's copy index = %v, want %d", derefOrNil(indexed), latestCopyVersion)
	}
	first := requireCopyClaim()
	reconcileBlockIndex(t, service, "")
	if second := requireCopyClaim(); second.Seq != first.Seq {
		t.Fatalf("a second drain replaced the original copy claim %d with %d", first.Seq, second.Seq)
	}
	number := latestVersionNumber(t, service, copied) + 1
	if _, err := service.store.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, $2, $3, '[{"kind":"session","id":"session-0123456789abcdef"}]')
	`, copied, number, strings.Replace(latest, provenance, "", 1)); err != nil {
		t.Fatalf("write the upload's version of the copy: %v", err)
	}
	if stored := latestVersionMarkdown(t, service, copied); strings.Contains(stored, "copied_from") {
		t.Fatalf("the upload's version reads:\n%s\nwant no copied_from on the copy's opener", stored)
	}
	meta, err := refs.QuestionMap(ctx, service.store.Pool, model.Actor{}, copied, refs.NewQuestionBlocksCache())
	if err != nil {
		t.Fatalf("read the copy's question map: %v", err)
	}
	if meta.HasPendingCopies() {
		meta, err = refs.QuestionMapCopies(ctx, service.store.Pool, model.Actor{}, meta)
		if err != nil {
			t.Fatalf("read the copy's source: %v", err)
		}
	}
	questions := meta.Questions
	if want := text.Extract("dispatch://DOC-1/ask/"+source.ID, text.Origins{})[0]; questions["ship"] != want {
		t.Fatalf("the copy's question map = %#v; want ship resolving to its source %#v through its node's copied_from", questions, want)
	}
}

func TestAnOwedCopyRemovedBeforeDrainLeavesNoGraphClaim(t *testing.T) {
	t.Parallel()
	service, original := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, original, "Context\n\n"+shipBlock)
	settleCurrentGeneration(t, service, original)
	source := blockAskOn(t, service, original, "ship")
	copied := createIssueDocument(t, service.store, 1, "# Copy")
	seedServiceText(t, service, copied, "Record\n\n"+shipBlock)
	settleCurrentGeneration(t, service, copied)
	if indexed := blockIndexAt(t, service.store, copied); indexed != nil {
		t.Fatalf("the first copy settlement indexed version %d, want the copy truly owed", *indexed)
	}
	if opener := askOpeningLine(latestVersionMarkdown(t, service, copied), "ship"); !strings.Contains(opener, copiedFrom(t, service, source.ID, original)) {
		t.Fatalf("the owed copy has no validated source in its stored opener: %q", opener)
	}
	ctx := t.Context()
	var address string
	if err := service.store.Pool.QueryRow(ctx, `select ref_key || '#ship' from artifacts where id = $1`, copied).Scan(&address); err != nil {
		t.Fatal(err)
	}
	requireNoCopyClaim := func() {
		t.Helper()
		history, err := graphstore.History(ctx, service.store.Pool, refs.BlockNodeKind, address, graphstore.TupleCopiedFrom)
		if err != nil || len(history) != 0 {
			t.Fatalf("the unindexed copy stated provenance %+v (%v), want none", history, err)
		}
		if node, found, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, service.store.Pool, refs.BlockNodeKind, address); err != nil || found {
			t.Fatalf("the unindexed copy has graph node %+v (found %t, %v), want none", node, found, err)
		}
	}
	requireNoCopyClaim()
	editLiveTree(t, service, copied, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = tree.Children[:1]
		return tree
	})
	settleCurrentGeneration(t, service, copied)
	if strings.Contains(latestVersionMarkdown(t, service, copied), "#ship") {
		t.Fatal("the settled copy still holds the deleted ask block")
	}
	reconcileBlockIndex(t, service, "")
	latest := latestVersionNumber(t, service, copied)
	if indexed := blockIndexAt(t, service.store, copied); indexed == nil || *indexed != latest {
		t.Fatalf("the drain indexed %v, want the version %d that removed the copy", derefOrNil(indexed), latest)
	}
	requireNoCopyClaim()
}

func TestAnOwedCopyWhoseSourceChangesOwnerCannotPublishAClaim(t *testing.T) {
	t.Parallel()
	service, original := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, original, "Context\n\n"+shipBlock)
	settleCurrentGeneration(t, service, original)
	source := blockAskOn(t, service, original, "ship")
	copied := createIssueDocument(t, service.store, 1, "# Copy")
	seedServiceText(t, service, copied, "Record\n\n"+shipBlock)
	settleCurrentGeneration(t, service, copied)
	if indexed := blockIndexAt(t, service.store, copied); indexed != nil {
		t.Fatalf("the copy settlement indexed version %d, want it owed", *indexed)
	}
	if opener := askOpeningLine(latestVersionMarkdown(t, service, copied), "ship"); !strings.Contains(opener, copiedFrom(t, service, source.ID, original)) {
		t.Fatalf("the owed copy does not name its accepted source: %q", opener)
	}
	other := createIssueDocument(t, service.store, 2, "# Another issue")
	if result, err := service.store.Pool.Exec(t.Context(), `
		update asks set block_artifact_id = $2, issue_key = 'DOC-2' where id = $1
	`, source.ID, other); err != nil || result.RowsAffected() != 1 {
		t.Fatalf("move the source to the other issue: %v", err)
	}
	reconcileBlockIndex(t, service, "")
	if typ, sourceID := copiedFromStated(t, service, copied, "ship"); typ != "ask" || sourceID != "" {
		t.Fatalf("the drain published %s copied from %q, want the real ask block with no claim to the departed source", typ, sourceID)
	}
}

func deferredCopySource(t *testing.T, blockID string) (*Service, string, model.Ask) {
	t.Helper()
	service, original := newTestService(t)
	service.settle = time.Hour
	block := strings.Replace(shipBlock, "#ship", "#"+blockID, 1)
	seedServiceText(t, service, original, "Context\n\n"+block)
	settleCurrentGeneration(t, service, original)
	return service, original, blockAskOn(t, service, original, blockID)
}

func TestAnOwedMarkerlessCopyKeepsItsCauseThroughAnAdjacentNamedVersion(t *testing.T) {
	t.Parallel()
	service, _, source := deferredCopySource(t, "ship")
	copied := createIssueDocument(t, service.store, 1, "# Copy")
	ctx := t.Context()
	for i, schema := range []int{pmdoc.SchemaVersion(), answersLeftTheMarkdown() - 1} {
		reg, err := processes.Register(ctx, service.store.Pool, processes.Instance{
			Commit: []string{"comparison-current", "comparison-preceding"}[i], SigningKeys: signingKeyFingerprints(t), SchemaVersion: schema, SchemaCreatable: schema,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := reg.Deregister(context.Background()); err != nil {
				t.Error(err)
			}
		})
	}
	if legacy, err := anotherBuildServes(ctx, service.store.Pool); err != nil || !legacy {
		t.Fatalf("the legacy ask schema is live = %t (%v), want true", legacy, err)
	}
	seedServiceText(t, service, copied, "Record\n\n"+shipBlock)
	editLiveTree(t, service, copied, appendToAsk(readingNode()))
	began := time.Now().Truncate(time.Microsecond)
	settleCurrentGeneration(t, service, copied)
	finished := time.Now().Truncate(time.Microsecond)
	first := latestVersionNumber(t, service, copied)
	if opener := askOpeningLine(latestVersionMarkdown(t, service, copied), "ship"); strings.Contains(opener, "copied_from") {
		t.Fatalf("the invalid legacy opener contains a copy marker: %q", opener)
	}
	if indexed := blockIndexAt(t, service.store, copied); indexed != nil {
		t.Fatalf("the copy's first settlement indexed %d, want it owed", *indexed)
	}
	var event int64
	var actor model.Actor
	if err := service.store.Pool.QueryRow(ctx, `
		select id, actor from events where type='artifact.version' and payload->>'artifact_id'=$1
		and (payload->'version'->>'number')::int=$2`, copied, first).Scan(&event, &actor); err != nil {
		t.Fatal(err)
	}
	read, err := service.TextWithAsks(ctx, copied, false)
	if err != nil || len(read.Asks) != 1 || read.Asks[0].CopiedFrom != source.ID {
		t.Fatalf("the ordinary text read of the still-owed copy = %+v (%v), want its source %s", read.Asks, err, source.ID)
	}
	if _, err := joinedApplyOps(service, copied, []model.EditOp{
		{Op: "replace", Find: "Record", With: "Record updated"},
	}, agentVersionActor, nil); err != nil {
		t.Fatalf("edit outside the invalid copy: %v", err)
	}
	next, err := namedVersion(t, service, copied, "adjacent version before any new settlement", agentVersionActor)
	if err != nil || !next.Wrote || next.Version.Number != first+1 {
		t.Fatalf("the markerless adjacent version = %d (wrote %t, %v), want %d", next.Version.Number, next.Wrote, err, first+1)
	}
	var carried int64
	if err := service.store.Pool.QueryRow(ctx, `
		select source_event from document_block_copy_claims where artifact_id=$1 and version=$2 and block_id='ship'`, copied, first+1).Scan(&carried); err != nil || carried != event {
		t.Fatalf("the adjacent markerless version's saved source event = %d (%v), want original %d", carried, err, event)
	}
	settleCurrentGeneration(t, service, copied)
	reconcileBlockIndex(t, service, "")
	if typ, copiedFrom := copiedFromStated(t, service, copied, "ship"); typ != "ask" || copiedFrom != source.ID {
		t.Fatalf("the drained markerless block is %s copied from %q, want ask copied from %s", typ, copiedFrom, source.ID)
	}
	var actual model.Actor
	var at time.Time
	var actualEvent int64
	if err := service.store.Pool.QueryRow(ctx, `
		select c.source_event, c.who, c.at from graph_tuples c
		join document_blocks d on d.node_kind=c.from_kind and d.node_address=c.from_id
		where d.artifact_id=$1 and d.block_id='ship' and c.kind='copied_from' and c.asserted`,
		copied).Scan(&actualEvent, &actual, &at); err != nil || actualEvent != event || !actual.SameAs(actor) || at.Before(began) || at.After(finished) {
		t.Fatalf("the published markerless claim has event %d actor %+v and time %v (%v), want original %d %+v and time in [%v,%v]", actualEvent, actual, at, err, event, actor, began, finished)
	}
}

func TestAnOwedCopyDoesNotCarryItsClaimThroughStoredChangedWording(t *testing.T) {
	t.Parallel()
	service, original, source := deferredCopySource(t, "ship")
	copied := createIssueDocument(t, service.store, 1, "# Copy")
	seedServiceText(t, service, copied, "Record\n\n"+shipBlock)
	settleCurrentGeneration(t, service, copied)
	first := latestVersionNumber(t, service, copied)
	changed := strings.Replace(latestVersionMarkdown(t, service, copied), source.Question, "Do we have a different question?", 1)
	tree, err := pmdoc.ParseRendering(changed)
	if err != nil {
		t.Fatal(err)
	}
	markdown, offsets, err := renderTreeWithOffsets(tree)
	if err != nil {
		t.Fatal(err)
	}
	if err := joinedWrite(service, func(ctx context.Context) error {
		tx, _ := txFromContext(ctx)
		saved, err := service.writeVersionTx(ctx, tx, copied, renderedTree{markdown: markdown, tree: tree, offsets: offsets}, agentVersionActor,
			&versionWrite{authors: []model.Actor{agentVersionActor}, named: true, summary: new("retained opener from the older producer")})
		if err == nil && saved.version.Number != first+1 {
			t.Fatalf("the changed question was written as v%d, want v%d", saved.version.Number, first+1)
		}
		return err
	}); err != nil {
		t.Fatalf("write the changed question with the retained opener: %v", err)
	}
	if !strings.Contains(latestVersionMarkdown(t, service, copied), "Do we have a different question?") {
		t.Fatal("the changed stored question is absent")
	}
	if opener := askOpeningLine(latestVersionMarkdown(t, service, copied), "ship"); !strings.Contains(opener, copiedFrom(t, service, source.ID, original)) {
		t.Fatalf("the changed question lost the old opener marker, so this control would prove nothing: %q", opener)
	}
	var staged int
	if err := service.store.Pool.QueryRow(t.Context(), `
		select version from document_block_copy_claims where artifact_id=$1 and block_id='ship'`, copied).Scan(&staged); err != nil || staged != first {
		t.Fatalf("saved copy proof reached version %d (%v), want only its validated v%d", staged, err, first)
	}
}

func TestAnOwedCopyWhoseSourceIsRetractedCannotPublishAClaim(t *testing.T) {
	t.Parallel()
	service, original, source := deferredCopySource(t, "ship")
	reconcileBlockIndex(t, service, "")
	copied := createIssueDocument(t, service.store, 1, "# Copy")
	seedServiceText(t, service, copied, "Record\n\n"+shipBlock)
	settleCurrentGeneration(t, service, copied)
	if indexed := blockIndexAt(t, service.store, copied); indexed != nil {
		t.Fatalf("the copy settlement indexed version %d, want it owed", *indexed)
	}
	editLiveTree(t, service, original, removeBlockWithID("ship"))
	settleCurrentGeneration(t, service, original)
	if retracted := blockAskOn(t, service, original, "ship"); !settlementRetracted(retracted) || retracted.ID != source.ID {
		t.Fatalf("the copied source is %+v, want the same ask retracted by settlement", retracted)
	}
	reconcileBlockIndex(t, service, "")
	if typ, copiedFrom := copiedFromStated(t, service, copied, "ship"); typ != "ask" || copiedFrom != "" {
		t.Fatalf("the drain published %s copied from %q, want a real ask block without a claim to the retracted source", typ, copiedFrom)
	}
}

func TestAnOwedCopyCannotPublishAgainstAnEarlierCalloutWithTheSameID(t *testing.T) {
	t.Parallel()
	service, _, source := deferredCopySource(t, "ship")
	copied := createIssueDocument(t, service.store, 1, "# Copy")
	seedServiceText(t, service, copied, "Record\n\n:::callout{#ship kind=\"note\" title=\"\"}\nAn earlier callout.\n:::\n")
	settleCurrentGeneration(t, service, copied)
	reconcileBlockIndex(t, service, "")
	if typ, claim := copiedFromStated(t, service, copied, "ship"); typ != "callout" || claim != "" {
		t.Fatalf("the earlier projection is %s copied from %q, want callout with no claim", typ, claim)
	}
	service.blockIndexBound = 1
	replacement, err := pmdoc.ParseRendering("Record\n\n" + shipBlock)
	if err != nil {
		t.Fatal(err)
	}
	editLiveTree(t, service, copied, func(*pmdoc.Node) *pmdoc.Node { return replacement })
	settleCurrentGeneration(t, service, copied)
	if index := blockIndexAt(t, service.store, copied); index != nil {
		t.Fatalf("the replacement is indexed at %d, want the ask owed", *index)
	}
	if typ, claim := copiedFromStated(t, service, copied, "ship"); typ != "callout" || claim != "" {
		t.Fatalf("while owed the earlier projection is %s copied from %q, want callout with no claim", typ, claim)
	}
	reconcileBlockIndex(t, service, "")
	if typ, claim := copiedFromStated(t, service, copied, "ship"); typ != "ask" || claim != source.ID {
		t.Fatalf("the drained projection is %s copied from %q, want ask copied from %s", typ, claim, source.ID)
	}
}

func TestAnOwedCopyPastTheNodeAddressBoundStillSettles(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(31, 47))
	raw := make([]byte, max(6000, refs.MaxBlockNodeBytes+1))
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	for i := range raw {
		raw[i] = alphabet[rng.IntN(len(alphabet))]
	}
	blockID := string(raw)
	service, original, source := deferredCopySource(t, blockID)
	copied := createIssueDocument(t, service.store, 1, "# Copy")
	seedServiceText(t, service, copied, "Record\n\n"+strings.Replace(shipBlock, "#ship", "#"+blockID, 1))
	settleCurrentGeneration(t, service, copied)
	if err := service.roomFailure(copied); err != nil {
		t.Fatalf("an unaddressable copy failed to settle: %v", err)
	}
	if opener := askOpeningLine(latestVersionMarkdown(t, service, copied), blockID); !strings.Contains(opener, copiedFrom(t, service, source.ID, original)) {
		t.Fatal("the settled document lost its accepted copy")
	}
	var staged int
	if err := service.store.Pool.QueryRow(t.Context(), `select count(*) from document_block_copy_claims where artifact_id=$1`, copied).Scan(&staged); err != nil || staged != 0 {
		t.Fatalf("the accepted but unaddressable copy left %d pending graph claims (%v), want none", staged, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheTextsAsksReadTheAnswerOffTheAsksNodeNotItsRow(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	ctx := context.Background()
	seedServiceText(t, service, artifactID, "Context\n\n"+shipBlock)
	settleCurrentGeneration(t, service, artifactID)
	ask := blockAskOn(t, service, artifactID, "ship")
	rowAnswer, err := json.Marshal(model.AskAnswer{User: "bob", Selected: []string{"Yes"}, At: time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatalf("encode the row's answer: %v", err)
	}
	if _, err := service.store.Pool.Exec(ctx, `update asks set state = 'answered', answer = $2 where id = $1`, ask.ID, rowAnswer); err != nil {
		t.Fatalf("answer the ask's row alone, as the release before writes it: %v", err)
	}
	read, err := service.TextWithAsks(ctx, artifactID, false)
	if err != nil {
		t.Fatalf("read the text: %v", err)
	}
	if len(read.Asks) != 1 || read.Asks[0].State != asks.StateOpen || read.Asks[0].AnsweredBy != "" {
		t.Fatalf("the text's asks with the row answered by bob and the node open = %s, want ship open with no answerer, as its node holds it", askLines(read.Asks))
	}

	answerAskOnItsNode(t, service, ask.ID, model.AskAnswer{User: "alice", Selected: []string{"No"}, At: time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)})
	if read, err = service.TextWithAsks(ctx, artifactID, false); err != nil {
		t.Fatalf("read the text: %v", err)
	}
	const answered = `#ship state="answered" answered_by="alice" answered_at="2026-11-20T10:00:00Z" selected=["No"]` + "\n"
	if got := askLines(read.Asks); got != answered {
		t.Fatalf("the text's asks once the node holds alice's answer = %s, want %s", got, answered)
	}
}

func TestTheTextsAsksRefuseAnAnswerStateTheNodeHoldsOutsideTheThree(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	ctx := context.Background()
	seedServiceText(t, service, artifactID, "Context\n\n"+shipBlock)
	settleCurrentGeneration(t, service, artifactID)
	ask := blockAskOn(t, service, artifactID, "ship")
	if _, err := service.store.Pool.Exec(ctx, `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('ask', $1, 'answer_state', 'value', 'half-answered', now(), '{"kind":"user","id":"alice"}'::jsonb, 0, true)
	`, ask.ID); err != nil {
		t.Fatalf("state an answer_state of none of the three on the ask's node: %v", err)
	}
	if read, err := service.TextWithAsks(ctx, artifactID, false); !errors.Is(err, asks.ErrNodeAnswerUnreadable) {
		t.Fatalf("the text of a document whose ask's node holds the answer state half-answered = %s, %v, want ErrNodeAnswerUnreadable", askLines(read.Asks), err)
	}
}
