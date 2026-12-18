//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A retired document is left out of the block index's owed-document pass, which writes nothing for
// it; the window pass windows a retired document that holds block rows or an indexed version, from
// its latest version (windowDocument), and settles the window marker of one with neither, writing
// nothing else for it. A retired document's typing that a save kept, versioning nothing
// (TestTheSaveOfARetiredDocumentsTypingKeepsItAndWritesNoVersion), leaves the document's stored
// state ahead of its latest version with no settlement pending, and no later save writes a version
// of it, so no read of it need ever be that version's text; and an index of a read that is would
// write its block references and mention rows again under this build's reading of the forms. Owed
// a block index all the same - the census's batch mark (graphcensus.BlockBatchMarkStatement) marks
// it as it marks any document, and a version no pass indexed leaves it owed - such a document is
// listed by no pass, counted by no reader of the backlog (owed_documents and oldest_owed_at, which
// the tick reports, and refs.OwedBlockIndexDebts, which the census reports) and indexed by none:
// its block rows, block texts, block references and mention rows stay as they were before its
// retirement, so each block of version 1 still answers its pinned read (`#<block>@v1`,
// refs.BlockTextAt, which api's blockReferenceNode answers with) with its text; and its
// document_block_versions row states no version, keeps its stand and the mark it holds, and may
// take a debt (a null version or a mark), which no reader counts. Its rows of the forms queues
// are settled with no index.
//
// Eight documents are retired, and seven of them cite CORE-2 in a version 1 the block index
// indexed. Two keep typing a save kept at their retirement (retireKeepingTyping), and each holds
// the census's mark and a row of the forms queue (refs_forms_owed): the first, whose windows are
// recorded too, and the second, whose version 2, a list too long to index in its own request
// (deferredItems), is left owed. The other five are retired with no typing, so a read of each is
// its latest version's text: the third holds the census's mark and owes nothing else; the fourth
// holds a version 2 of version 1's text that no pass indexed (nextVersionRow), written as a build
// without the block index writes one, which owes it to the forms queue too; the fifth holds a row
// of the forms queue, as a version an older build indexed without the forms this build reads
// leaves it; the sixth holds a row of the store forms queue (refs_store_forms_owed); and the
// seventh holds a version 2 as the fourth does, and is retired after the tick's listing
// (owedDocuments) lists it and before the pass for it (indexOwedDocument) takes its owner's lock,
// and that pass writes nothing. The eighth holds no block row and no indexed version, as a build
// without the block index leaves a document it wrote (createOwedDocument), and its window marker
// (windows_owed_at) is set: the window listing lists it (refs.DocumentsOwedWindows), and after one
// window pass (windowDocument) the listing does not list it, its marker is settled, no window row
// of it is written or deleted, its embedding_window_states row is as it was, and nothing else of it
// changes - its document_block_versions row apart from the marker, its block rows, block texts,
// block references and mention rows. To the end of the test it stays settled, with no window
// written, its row taking at most a debt, as each retired document's may.
//
// The forms duty's passes (formsDutyPass) settle each row of the forms queues as gone, with the
// row the settle of a forms queue's row relays into the decisions and the store forms queues
// (migrations 20261126040100 and 20261206140100), with no index and without owing the document a
// block index - the document_block_versions row is unchanged. After three ticks of the block index
// and the window pass (windowDocument), no document is listed owed, neither the tick nor the
// census's backlog reader counts a debt, no version was written, no version after version 1 is
// indexed, no row - a block's text, a block row's excerpt, a mention's excerpt or a window - holds
// the typing, and each document is held as above (retiredDocument.assertKept). The forms rows stay
// settled over the ticks, and a later forms pass over rows a write owes again settles them,
// neither owing the block index again - the document_block_versions row is unchanged - nor
// changing what is recorded. The test reads that the census's mark was written, and not that the
// document is listed, since this build leaves a retired document out of its listing.
//
// Then the window pass meets a retired document, owed its windows, in each state its
// document_block_versions row and its block rows can be in (windowEachRetiredState), each held
// window rows and an embedding_window_states row a window pass wrote before its retirement. One
// whose latest version is not indexed and that holds the block rows of version 1 (B), and one
// indexed at a version that holds no block (C), are windowed by the rule every document is: a read
// that fails - newer content for B, any other error for C - answers its error and leaves the
// marker, the window rows and the stamp as they were, and a read of the latest version's text
// writes that version's windows, B's covering its latest version's blocks and holding that
// version's text and C's none, deleting the windows of version 1, stamps the version its blocks
// are indexed at and settles the marker. One that holds neither (D) has its marker settled under
// the owner's lock with no read of its text, whatever that read answers: the latest version's
// text, another text, an empty rendering of stored state, no stored state, a history that does
// not decode, a tree outside the schema (OutsideSchemaCorruptionsForTest), newer content
// (InjectUnknownElementForTest) or any other error. A second service on the database reads through
// a store that answers each D document's read with its outcome, which a read before the pass
// shows, and counts each read (answeredReads): the pass reads none, answers that it windowed
// nothing, and keeps each window row and the embedding_window_states row whole, its block rows,
// block texts, block references and mention rows, and its document_block_versions row apart from
// the marker.
func TestARetiredDocumentWhoseTypingNoVersionHoldsLeavesTheBlockIndexBacklog(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const typed = "Typed as the document is retired."
	const first = "First paragraph cites " + olderReadMention + ".\n"
	database, service := blockIndexService(t)

	windowed := writeIndexedDocument(t, database, service, "retired-typing", first)
	settle(t, database, windowed)
	if _, err := service.windowDocument(ctx, windowed); err != nil {
		t.Fatalf("window the first document's version 1: %v", err)
	}
	if windows := windowTextsOf(t, database, refs.DocumentWindowKind, windowed); len(windows) == 0 {
		t.Fatalf("the window pass recorded no window of the first document's version 1: this test proves nothing of its windows")
	}
	unindexed := writeIndexedDocument(t, database, service, "retired-unindexed", first)
	settle(t, database, unindexed)
	uploadDocumentVersion(t, database, service, unindexed, deferredVersionText())
	if at := blockIndexAt(t, database, unindexed); at != nil && *at >= 2 {
		t.Fatalf("the upload of the second document's version 2 indexed its blocks in its request (at %d), want them owed to the block index", *at)
	}
	// readable writes a document whose version 1 the block index indexes and, with versions 2, a
	// version 2 of the same text that no pass indexes, so a read of it is its latest version's text.
	readable := func(slug string, versions int) string {
		t.Helper()
		document := writeIndexedDocument(t, database, service, slug, first)
		settle(t, database, document)
		if versions == 2 {
			live, _, err := service.TextWithBlocks(ctx, document)
			if err != nil {
				t.Fatalf("read %s: %v", slug, err)
			}
			nextVersionRow(t, database, document, live)
		}
		return document
	}
	raced := &retiredDocument{name: "the seventh document", id: readable("retired-raced", 2), versions: 2}
	documents := []*retiredDocument{
		{name: "the first document", id: windowed, versions: 1, typing: true, marked: true, forms: refs.RefsFormsOwed},
		{name: "the second document", id: unindexed, versions: 2, typing: true, marked: true, forms: refs.RefsFormsOwed},
		{name: "the third document", id: readable("retired-marked", 1), versions: 1, marked: true},
		{name: "the fourth document", id: readable("retired-version-unindexed", 2), versions: 2},
		{name: "the fifth document", id: readable("retired-formless", 1), versions: 1, forms: refs.RefsFormsOwed},
		{name: "the sixth document", id: readable("retired-store-forms", 1), versions: 1, forms: refs.RefsStoreFormsOwed},
		raced,
	}
	// oweForms owes each document that names a forms queue a row of it, as a write of the release
	// before leaves it, whose index of the text reads no form of this build's.
	oweForms := func(when string) {
		t.Helper()
		for _, document := range documents {
			if document.forms.Table() == "" {
				continue
			}
			if _, err := database.Pool.Exec(ctx, `insert into `+document.forms.Table()+` (kind, id) values ('artifact', $1::uuid) on conflict (kind, id) do nothing`,
				document.id); err != nil {
				t.Fatalf("owe %s to %s %s: %v", document.name, document.forms.Table(), when, err)
			}
		}
	}
	oweForms("before its retirement")

	for _, document := range documents {
		if at := blockIndexAt(t, database, document.id); document.versions == 1 && (at == nil || *at != 1) {
			t.Fatalf("%s's block index stands at %v, want version 1", document.name, derefOrNil(at))
		}
		document.held = indexHeldOf(t, database, document.id)
		if row := document.held.mentions[olderReadCORE2]; len(document.held.pairs) == 0 || row.ExcerptText == nil {
			t.Fatalf("%s holds block references %+v and the mention %v of CORE-2, want version 1's citation of it recorded: this test proves nothing of them",
				document.name, document.held.pairs, shownMentions(document.held.mentions))
		}
		document.pinned = pinnedReads(t, database, document.id, document.held.blocks)
		for id, read := range document.pinned {
			if !strings.HasPrefix(read, `"`) {
				t.Fatalf("before its retirement the pinned read of %s's block %s at version 1 answers %s, want its text", document.name, id, read)
			}
		}
		if queues := formsQueuesHolding(t, database, document.id); document.forms.Table() != "" && !slices.Contains(queues, document.forms.Table()) {
			t.Fatalf("before its retirement %s is owed in %v, want a row of %s", document.name, queues, document.forms.Table())
		}

		switch {
		case document == raced:
			// Retired below, once the tick's listing has listed it.
		case document.typing:
			live, _, err := service.TextWithBlocks(ctx, document.id)
			if err != nil {
				t.Fatalf("read %s: %v", document.name, err)
			}
			retireKeepingTyping(t, database, service, document.id, document.name, live+"\n"+typed+"\n", typed, document.versions)
		default:
			retireAsItStands(t, database, document.id, document.name)
		}
	}

	// The forced order: the tick's listing lists the seventh document while it stands, the
	// document is retired after that listing, and the pass for it as listed then takes its owner's
	// lock.
	listing, err := service.owedDocuments(ctx, "")
	if err != nil {
		t.Fatalf("list the documents owed a block index: %v", err)
	}
	listedAt := slices.IndexFunc(listing, func(document owedDocument) bool { return document.id == raced.id })
	if listedAt < 0 || listing[listedAt].version != 2 {
		t.Fatalf("the tick's listing lists %+v, want %s at version 2: this test proves nothing of a retirement after the listing", listing, raced.name)
	}
	racedStand := blockStandRow(t, database, raced.id)
	retireAsItStands(t, database, raced.id, raced.name)
	const racedPass = "the pass for the document as the listing before its retirement listed it"
	if indexed, ahead, err := service.indexOwedDocument(ctx, listing[listedAt], nil); err != nil || indexed || ahead {
		t.Errorf("%s answered indexed=%t and live ahead=%t (%v), want neither and no error", racedPass, indexed, ahead, err)
	}
	assertIndexHeldAsBefore(t, database, raced.id, raced.held, racedPass, raced.name+"'s")
	if stand := blockStandRow(t, database, raced.id); stand != racedStand {
		t.Errorf("%s changed %s's document_block_versions row from %s to %s, want it as it was: the pass writes nothing for a retired document",
			racedPass, raced.name, racedStand, stand)
	}

	// The eighth document is retired holding no block row and no indexed version, as a build
	// without the block index leaves a document it wrote, its window marker set.
	blockless := &retiredDocument{name: "the eighth document",
		id: createOwedDocument(t, database, service, "CORE-1", "", "retired-no-block-index", first, "")}
	oweWindows(t, database, blockless.id, blockless.name)
	retireAsItStands(t, database, blockless.id, blockless.name)
	blocklessWindows := windowHeldOf(t, database, blockless.id)
	blockless.held = indexHeldOf(t, database, blockless.id)
	blockless.stand = blockRowOf(t, database, blockless.id)
	if !blocklessWindows.listed || !blocklessWindows.marked || len(blockless.held.blocks) != 0 || blockless.held.at != nil {
		t.Fatalf("before the window pass %s is listed owed windows %t, marked %t, and holds %d block rows at version %v; want it listed and marked, with no block row and no indexed version: this test proves nothing of its marker",
			blockless.name, blocklessWindows.listed, blocklessWindows.marked, len(blockless.held.blocks), derefOrNil(blockless.held.at))
	}
	if windowed, err := service.windowDocument(ctx, blockless.id); err != nil || windowed {
		t.Errorf("the window pass over %s answered windowed=%t (%v), want nothing windowed and no error", blockless.name, windowed, err)
	}
	blockless.assertWindowSettled(t, database, blocklessWindows, "the window pass", false)
	// formsDocuments is every retired document a forms pass settles a row of: the eighth's version
	// owed it to the forms queue.
	formsDocuments := append(slices.Clone(documents), blockless)

	var marked []string
	for _, document := range documents {
		if document.marked {
			marked = append(marked, document.id)
		}
	}
	if _, err := database.Pool.Exec(ctx, graphcensus.BlockBatchMarkStatement, marked, service.markingRule); err != nil {
		t.Fatalf("mark the documents owed a block index: %v", err)
	}
	for _, document := range documents {
		document.stand = blockRowOf(t, database, document.id)
		if document.marked && !document.stand.marked {
			t.Fatalf("the census's mark left %s with no owed mark: this test proves nothing", document.name)
		}
	}

	// standRows is each document's document_block_versions row as text, which a forms pass that
	// owes no block index leaves as it is.
	standRows := func() map[string]string {
		t.Helper()
		stands := make(map[string]string, len(documents))
		for _, document := range documents {
			stands[document.id] = blockStandRow(t, database, document.id)
		}
		return stands
	}
	stands := standRows()
	gone := formsRowsGone(t, database, formsDocuments)
	assertFormsSettledAsGone(t, formsDutyPass(t, service), gone, "the forms duty's pass")
	for _, document := range documents {
		if queues := formsQueuesHolding(t, database, document.id); len(queues) != 0 {
			t.Errorf("after the forms drain %s is still owed in %v, want its rows settled", document.name, queues)
		}
		if stand := blockStandRow(t, database, document.id); stand != stands[document.id] {
			t.Errorf("the forms drain moved %s's document_block_versions row from %s to %s: it owed the retired document a block index",
				document.name, stands[document.id], stand)
		}
	}

	var tick BlockIndexTick
	for range 3 {
		tick = reconcileBlockIndex(t, service, "")
	}
	var debts int
	if err := database.Pool.QueryRow(ctx, `select count(*) from (`+refs.OwedBlockIndexDebts+`) owed`, service.markingRule).Scan(&debts); err != nil {
		t.Fatalf("read the census's backlog: %v", err)
	}
	for _, document := range documents {
		if listed(t, service, document.id) {
			t.Errorf("after three ticks %s is still listed owed a block index, want a retired document left out of the listing", document.name)
		}
		if queues := formsQueuesHolding(t, database, document.id); len(queues) != 0 {
			t.Errorf("after the block index's ticks %s is owed in %v again, want its forms rows still settled", document.name, queues)
		}
	}
	if tick.OwedDocuments != 0 || !tick.OldestOwedDocumentAt.IsZero() || debts != 0 {
		t.Errorf("after three ticks the backlog counts retired documents (the tick's owed_documents=%d, oldest_owed_at=%s, live_ahead=%d, the census's debts=%d), want none: a retired document is left out of the block index",
			tick.OwedDocuments, refs.OwedTimeText(tick.OldestOwedDocumentAt), tick.LiveAhead, debts)
	}
	for _, document := range documents {
		if _, err := service.windowDocument(ctx, document.id); err != nil {
			t.Fatalf("window %s: %v", document.name, err)
		}
	}
	for _, document := range documents {
		document.assertKept(t, database, "the forms drain, the block index's ticks and the window pass", typed)
	}

	stands = standRows()
	oweForms("after its retirement")
	gone = formsRowsGone(t, database, formsDocuments)
	assertFormsSettledAsGone(t, formsDutyPass(t, service), gone, "the later forms duty's pass")
	for _, document := range documents {
		if queues := formsQueuesHolding(t, database, document.id); len(queues) != 0 {
			t.Errorf("after the later forms pass %s is still owed in %v, want its rows settled", document.name, queues)
		}
		if stand := blockStandRow(t, database, document.id); stand != stands[document.id] {
			t.Errorf("the later forms pass moved %s's document_block_versions row from %s to %s: it owed the retired document a block index again",
				document.name, stands[document.id], stand)
		}
		if listed(t, service, document.id) {
			t.Errorf("after the later forms pass %s is listed owed a block index", document.name)
		}
		document.assertKept(t, database, "the later forms pass", typed)
	}
	blockless.assertWindowSettled(t, database, blocklessWindows, "the forms drain, the block index's ticks, the window passes and the later forms pass", true)

	windowEachRetiredState(t, database, service, first)
}

// windowEachRetiredState is the window pass (windowDocument) over a retired document in each
// state of its document_block_versions row and block rows, a subtest each, on database, whose
// documents service writes, each version 1 holding first
// (TestARetiredDocumentWhoseTypingNoVersionHoldsLeavesTheBlockIndexBacklog): B, its latest
// version not indexed and holding version 1's block rows; C, indexed at a version that holds no
// block; and D, never indexed and holding no block row, for each outcome of a read of its text.
func windowEachRetiredState(t *testing.T, database *store.Store, service *Service, first string) {
	t.Helper()
	ctx := context.Background()
	windowAsItStands := func(document, name string) {
		t.Helper()
		if windowed, err := service.windowDocument(ctx, document); err != nil || !windowed {
			t.Fatalf("the window pass over %s as it stands answered windowed=%t (%v), want its windows written", name, windowed, err)
		}
	}
	b := &retiredDocument{name: "the document in state B", id: writeIndexedDocument(t, database, service, "retired-state-b", first)}
	settle(t, database, b.id)
	windowAsItStands(b.id, b.name)
	uploadDocumentVersion(t, database, service, b.id, deferredVersionText())
	bBefore := retireOwingWindows(t, database, b)
	if len(b.held.blocks) == 0 || b.held.at != nil {
		t.Fatalf("%s holds %d block rows at version %v, want version 1's block rows and no indexed version: this test proves nothing of state B",
			b.name, len(b.held.blocks), derefOrNil(b.held.at))
	}
	c := &retiredDocument{name: "the document in state C", id: writeIndexedDocument(t, database, service, "retired-state-c", first)}
	settle(t, database, c.id)
	windowAsItStands(c.id, c.name)
	uploadDocumentVersion(t, database, service, c.id, "")
	cBefore := retireOwingWindows(t, database, c)
	if len(c.held.blocks) != 0 || c.held.at == nil || *c.held.at != 2 {
		t.Fatalf("%s holds %d block rows at version %v, want no block row at version 2: this test proves nothing of state C",
			c.name, len(c.held.blocks), derefOrNil(c.held.at))
	}

	decodeErr := crdt.ApplyUpdateV1(newDocumentCopy(), []byte{0xff}, nil)
	if decodeErr == nil {
		t.Fatal("an update of one byte 0xff decodes: this test answers no history that does not decode")
	}
	undecodable := fmt.Errorf("%w: decode live document: %w", ErrDocumentUnloadable, decodeErr)
	storeFailure := errors.New("the store cannot read this document")
	outcomes := []struct {
		name string
		// answer is what the second service's store answers a read of the document with.
		answer readAnswer
		// ready, where the store's own read is the outcome, leaves the document's stored state so.
		ready func(document string)
		// is reports whether a read answered the outcome, stored being the latest version's markdown.
		is func(markdown string, blocks []model.ArtifactBlock, hasState bool, err error, stored string) bool
	}{
		{name: "newer content", ready: func(document string) {
			t.Helper()
			if err := service.InjectUnknownElementForTest(ctx, document); err != nil {
				t.Fatalf("write an element this build does not know into %s: %v", document, err)
			}
			if err := service.Evict(ctx, document); err != nil {
				t.Fatalf("store %s's element this build does not know: %v", document, err)
			}
		}, is: func(_ string, _ []model.ArtifactBlock, _ bool, err error, _ string) bool {
			return errors.Is(err, ErrDocNewerContent)
		}},
		{name: "the latest version's text", is: func(markdown string, _ []model.ArtifactBlock, hasState bool, err error, stored string) bool {
			return err == nil && hasState && markdown == stored
		}},
		{name: "another text", answer: readAnswer{from: b.id}, is: func(markdown string, _ []model.ArtifactBlock, hasState bool, err error, stored string) bool {
			return err == nil && hasState && markdown != "" && markdown != stored
		}},
		{name: "an empty rendering of stored state", answer: readAnswer{from: c.id}, is: func(markdown string, blocks []model.ArtifactBlock, hasState bool, err error, _ string) bool {
			return err == nil && hasState && markdown == "" && len(blocks) == 0
		}},
		{name: "no stored state", answer: readAnswer{noState: true}, is: func(_ string, _ []model.ArtifactBlock, hasState bool, err error, _ string) bool {
			return err == nil && !hasState
		}},
		{name: "a history that does not decode", answer: readAnswer{err: undecodable}, is: func(_ string, _ []model.ArtifactBlock, _ bool, err error, _ string) bool {
			return errors.Is(err, ErrDocumentUnloadable)
		}},
		{name: "a tree outside the schema", ready: func(document string) {
			t.Helper()
			if err := service.Evict(ctx, document); err != nil {
				t.Fatalf("close the room of %s: %v", document, err)
			}
			if err := OutsideSchemaCorruptionsForTest[0].Corrupt(ctx, database, document); err != nil {
				t.Fatalf("store %s outside the schema: %v", document, err)
			}
		}, is: func(_ string, _ []model.ArtifactBlock, _ bool, err error, _ string) bool {
			return errors.Is(err, ErrDocOutsideSchema)
		}},
		{name: "any other error", answer: readAnswer{err: storeFailure}, is: func(_ string, _ []model.ArtifactBlock, _ bool, err error, _ string) bool {
			return errors.Is(err, storeFailure) && !errors.Is(err, ErrDocumentUnloadable) && !errors.Is(err, ErrDocOutsideSchema) && !errors.Is(err, ErrDocNewerContent)
		}},
	}
	unindexed := make([]*retiredDocument, len(outcomes))
	unindexedBefore := make([]windowHeld, len(outcomes))
	answers := map[string]readAnswer{c.id: {err: storeFailure}}
	for index, outcome := range outcomes {
		d := &retiredDocument{name: "the document in state D read as " + outcome.name,
			id: createOwedDocument(t, database, service, "CORE-1", "", fmt.Sprintf("retired-state-d-%d", index), first, "")}
		windowAsItStands(d.id, d.name)
		if outcome.ready != nil {
			outcome.ready(d.id)
		}
		unindexedBefore[index] = retireOwingWindows(t, database, d)
		if len(d.held.blocks) != 0 || d.held.at != nil {
			t.Fatalf("%s holds %d block rows at version %v, want no block row and no indexed version: this test proves nothing of state D",
				d.name, len(d.held.blocks), derefOrNil(d.held.at))
		}
		unindexed[index], answers[d.id] = d, outcome.answer
	}
	// B's read answers the stored state of D's document holding newer content.
	answers[b.id] = readAnswer{from: unindexed[0].id}
	reads := &answeredReads{VersionedStore: NewPgVersioned(database), answers: answers, reads: map[string]int{}}
	deps := testServiceDeps(database)
	deps.Persistence, deps.Settle = reads, time.Hour
	reader := newSeamService(t, deps)

	t.Run("D, never indexed and holding no block row", func(t *testing.T) {
		for index, outcome := range outcomes {
			d, before := unindexed[index], unindexedBefore[index]
			t.Run(outcome.name, func(t *testing.T) {
				var stored string
				if err := database.Pool.QueryRow(ctx, `
					select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1
				`, d.id).Scan(&stored); err != nil {
					t.Fatalf("read %s's latest version: %v", d.name, err)
				}
				markdown, blocks, hasState, err := reader.textWithBlocksAndState(ctx, d.id)
				if !outcome.is(markdown, blocks, hasState, err, stored) {
					t.Fatalf("a read of %s answers %q with %d blocks and stored state %t (%v), want %s: this case proves nothing of that read",
						d.name, markdown, len(blocks), hasState, err, outcome.name)
				}
				made := reads.readsOf(d.id)
				if windowed, err := reader.windowDocument(ctx, d.id); err != nil || windowed {
					t.Errorf("the window pass over %s answered windowed=%t (%v), want nothing windowed and no error: no read of its text keeps its marker",
						d.name, windowed, err)
				}
				if read := reads.readsOf(d.id) - made; read != 0 {
					t.Errorf("the window pass over %s read its text %d times, want no read", d.name, read)
				}
				d.assertWindowSettled(t, database, before, "the window pass", false)
			})
		}
	})

	t.Run("B, its latest version not indexed, holding version 1's block rows", func(t *testing.T) {
		t.Run("newer content", func(t *testing.T) {
			made := reads.readsOf(b.id)
			if windowed, err := reader.windowDocument(ctx, b.id); windowed || !errors.Is(err, ErrDocNewerContent) {
				t.Errorf("the window pass over %s, read as newer content, answered windowed=%t (%v), want nothing windowed and ErrDocNewerContent",
					b.name, windowed, err)
			}
			if reads.readsOf(b.id) == made {
				t.Errorf("the window pass over %s made no read of its text, want the read the window rule makes", b.name)
			}
			b.assertWindowsKept(t, database, bBefore, "the window pass on newer content")
		})
		t.Run("the latest version's text", func(t *testing.T) {
			if windowed, err := service.windowDocument(ctx, b.id); err != nil || !windowed {
				t.Fatalf("the window pass over %s answered windowed=%t (%v), want its latest version's windows written", b.name, windowed, err)
			}
			b.assertWindowedByTheRule(t, database, bBefore, "the window pass", "")
			live, liveBlocks, err := service.TextWithBlocks(ctx, b.id)
			if err != nil || !strings.Contains(live, newerReadWords) {
				t.Fatalf("%s reads %q (%v), want its latest version's text", b.name, live, err)
			}
			versionBlocks, holder := artifactBlockIDs(liveBlocks), holderOf(t, service, b.id, olderReadMention)
			covers := windowsOf(t, database, refs.DocumentWindowKind, b.id)
			texts := windowTextsOf(t, database, refs.DocumentWindowKind, b.id)
			holderWindowed := false
			for id, covered := range covers {
				if len(covered) == 0 {
					t.Errorf("window %s of %s covers no block", id, b.name)
				}
				for _, block := range covered {
					if !slices.Contains(versionBlocks, block) {
						t.Errorf("window %s of %s covers block %s, want only its latest version's blocks %v", id, b.name, block, versionBlocks)
					}
					holderWindowed = holderWindowed || block == holder && strings.Contains(texts[id], newerReadWords)
				}
				if strings.Contains(texts[id], strings.TrimSpace(first)) {
					t.Errorf("window %s of %s holds version 1's text %q", id, b.name, texts[id])
				}
			}
			if !holderWindowed {
				t.Errorf("no window of %s covers its latest version's paragraph %s with that paragraph's text: %v covering %v", b.name, holder, texts, covers)
			}
		})
	})

	t.Run("C, indexed at a version holding no block", func(t *testing.T) {
		t.Run("any other error", func(t *testing.T) {
			made := reads.readsOf(c.id)
			if windowed, err := reader.windowDocument(ctx, c.id); windowed || !errors.Is(err, storeFailure) {
				t.Errorf("the window pass over %s, whose read fails, answered windowed=%t (%v), want nothing windowed and the read's error %q",
					c.name, windowed, err, storeFailure)
			}
			if reads.readsOf(c.id) == made {
				t.Errorf("the window pass over %s made no read of its text, want the read the window rule makes", c.name)
			}
			c.assertWindowsKept(t, database, cBefore, "the window pass on a failed read")
		})
		t.Run("the latest version's text", func(t *testing.T) {
			if windowed, err := service.windowDocument(ctx, c.id); err != nil || !windowed {
				t.Fatalf("the window pass over %s answered windowed=%t (%v), want its latest version's windows written", c.name, windowed, err)
			}
			c.assertWindowedByTheRule(t, database, cBefore, "the window pass", "2")
			if windows := windowTextsOf(t, database, refs.DocumentWindowKind, c.id); len(windows) != 0 {
				t.Errorf("after the window pass %s holds the windows %v, want none: its latest version holds no block, and version 1's windows are stale", c.name, windows)
			}
		})
	})
}
