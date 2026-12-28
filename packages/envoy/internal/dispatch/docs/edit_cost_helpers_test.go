package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unsafe"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The edit-cost helpers share the expected-failure marker, block-work JSON contract and
// reflection calls used by tests that job.sh copies into its comparison checkout.
// Expected failures must first assert through an API that checkout provides. Recorder reads
// follow that assertion; recorder-specific tests require their methods directly.

// failAsExpectedAtBase emits `EDITCOST-EXPECTED <check> <row>` before failing.
// scripts/edit-cost-job/verdict distinguishes that expected comparison failure from other errors.
func failAsExpectedAtBase(tb testing.TB, check, row, format string, args ...any) {
	tb.Helper()
	tb.Fatalf("EDITCOST-EXPECTED %s %s: %s", check, row, fmt.Sprintf(format, args...))
}

// baseForkOf reads a private fork field by reflection, returning nil for a nil write or a
// type with no such field. The copied comparison tests compile against either write shape.
func baseForkOf(write *liveWrite) *crdt.Doc {
	if write == nil {
		return nil
	}
	field := reflect.ValueOf(write).Elem().FieldByName("fork")
	if !field.IsValid() {
		return nil
	}
	fork, _ := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Interface().(*crdt.Doc)
	return fork
}

// blockWork is the tests' own JSON shape for Service.BlockWorkForTest, avoiding a dependency
// on its implementation types in copied comparison tests.
// Counts are per top-level block id; reading a block twice counts two reads:
//
//		{
//		  "read":     {"<block id>": 1},
//		  "copied":   {"<block id>": 1},
//		  "rendered": [{"block": "<block id>", "tag": "index"}],
//		  "read_back_rendered": {"<block id>": 2},
//		  "whole":    [{"site": "treeOf", "cause": "refused content"}],
//		  "streamed": [{"site": "token"}],
//		  "loaded":   [{"tag": "cold load"}]
//		}
//
//	  - read: each top-level block read into a *pmdoc.Node, inside a speculation or from the
//	    write's stored state.
//	  - copied: each block an operation copied.
//	  - rendered: one row per splice render of a block, the read-back answer or the index (tag
//	    `index`), and the room's commit note's splice of a published commit (tag `note`).
//	  - read_back_rendered: the renders inside ReadBackBlock, attributed to the block it reads
//	    back rather than the synthetic lead paragraph readAlone adds. Each read-back is counted.
//	  - whole: one row per whole read of a document (treeOf, treeOfUnshared, ReadInTransaction,
//	    ReadUnshared) and per whole render, each tagged with the site that made it and the cause it
//	    took the whole path for, the cause empty where there is none.
//	  - streamed: one row per streaming pass over the whole document (the token, a locator), which
//	    reads and allocates nothing in proportion.
//	  - loaded: one row per decode of a stored history, tagged `cold load`, `write's stored state`
//	    or `shadow`.
type blockWork struct {
	Read             map[string]int    `json:"read"`
	Copied           map[string]int    `json:"copied"`
	Rendered         []blockWorkRender `json:"rendered"`
	ReadBackRendered map[string]int    `json:"read_back_rendered"`
	Whole            []blockWorkWhole  `json:"whole"`
	Streamed         []blockWorkPass   `json:"streamed"`
	Loaded           []blockWorkLoad   `json:"loaded"`
}

// blockWorkRender is one render of one top-level block, with the tag of the site that made it:
// empty for a splice or a touched-block read-back, `index` for the index's render, `note` for the
// room's commit note.
type blockWorkRender struct {
	Block string `json:"block"`
	Tag   string `json:"tag,omitempty"`
}

// blockWorkWhole is one whole read or whole render of a document, with the site that made it and
// the cause the path was taken for.
type blockWorkWhole struct {
	Site  string `json:"site"`
	Cause string `json:"cause,omitempty"`
}

// blockWorkPass is one streaming pass over the whole document, with the site that made it.
type blockWorkPass struct {
	Site string `json:"site"`
}

// blockWorkLoad is one decode of a stored history, with the tag of what decoded it: `cold load`,
// `write's stored state` or `shadow`.
type blockWorkLoad struct {
	Tag string `json:"tag"`
}

// readBlockWork decodes BlockWorkForTest and reports false when that method is unavailable.
// Answer tests call it only after their caller-visible assertions; recorder-specific rows
// explicitly require it.
func readBlockWork(tb testing.TB, service *Service) (blockWork, bool) {
	tb.Helper()
	method, held := serviceMethodForTest(service, "BlockWorkForTest")
	if !held {
		return blockWork{}, false
	}
	if want := reflect.TypeOf(func() []byte { return nil }); method.Type() != want {
		tb.Fatalf("BlockWorkForTest is %v; the recorder's contract is %v", method.Type(), want)
	}
	encoded, _ := method.Call(nil)[0].Interface().([]byte)
	var work blockWork
	if err := json.Unmarshal(encoded, &work); err != nil {
		tb.Fatalf("decode the block work %s: %v", encoded, err)
	}
	return work, true
}

// plus is what two records of the recorder counted together, in the order they were read: the
// recorder starts afresh at each agent edit (startBlockWork), so a row whose subject is what
// two edits of one document did between them sums them (editWorkRow.across). The zero record
// adds nothing.
func (w blockWork) plus(later blockWork) blockWork {
	sum := blockWork{
		Rendered: append(append([]blockWorkRender(nil), w.Rendered...), later.Rendered...),
		Whole:    append(append([]blockWorkWhole(nil), w.Whole...), later.Whole...),
		Streamed: append(append([]blockWorkPass(nil), w.Streamed...), later.Streamed...),
		Loaded:   append(append([]blockWorkLoad(nil), w.Loaded...), later.Loaded...),
	}
	for _, counts := range []map[string]int{w.Read, later.Read} {
		for id, count := range counts {
			if sum.Read == nil {
				sum.Read = map[string]int{}
			}
			sum.Read[id] += count
		}
	}
	for _, counts := range []map[string]int{w.Copied, later.Copied} {
		for id, count := range counts {
			if sum.Copied == nil {
				sum.Copied = map[string]int{}
			}
			sum.Copied[id] += count
		}
	}
	for _, counts := range []map[string]int{w.ReadBackRendered, later.ReadBackRendered} {
		for id, count := range counts {
			if sum.ReadBackRendered == nil {
				sum.ReadBackRendered = map[string]int{}
			}
			sum.ReadBackRendered[id] += count
		}
	}
	return sum
}

// callServiceHookForTest invokes a method by name and reports false when it is unavailable.
// Reflection lets copied tests reach optional hooks without importing their implementation.
// reflect.Value.MethodByName finds only exported methods, so hooks are exported *Service
// methods ending in ForTest. Their contracts are:
//
//   - BlockWorkForTest() []byte: the block-work recorder, in the JSON blockWork decodes
//     (readBlockWork).
//   - SetAfterSpeculativeMutationForTest(func()): runs the function after a write's speculative
//     mutation and before anything else reads its state, allowing a panic there; nil disables
//     the hook (TestARefusedOrRolledBackEditLeavesTheLiveRoomUnchanged).
//   - SetWholeRenderSiteForTest(site string): makes the next edit render the document whole at
//     site, `read-back` or `writtenRendering`, which the recorder must then hold in `whole` with
//     that site (TestTheRecorderSeesAWholeRenderOnEveryPath).
//   - LayoutFlagsForTest(room string) []byte: JSON `{"<block id>": true}`, the per-block flag the
//     room's layout holds for a block whose content the transaction reader refuses
//     (TestEveryTextContentTypeHasAFlagRow).
//   - LayoutAddedBytesForTest(room string) []byte: JSON
//     `{"blocks": N, "bytes": N, "parts": {"<part>": N}}`: per-block metadata bytes by part,
//     with parts summing to bytes (TestTheLayoutsAddedBytesOnTheProseFixture).
//   - AskWordingDigestForTest(wording []byte) []byte: the digest of one ask wording, the JSON of
//     a model.AskEditPrevious in and the digest out, so two wordings the exact comparison calls
//     equal carry one digest (TestTheAskWordingDigestMatchesAsTheWordingMatch, which stands the
//     exact comparison in for it where the method is missing).
func callServiceHookForTest(tb testing.TB, service *Service, name string, args ...any) ([]reflect.Value, bool) {
	tb.Helper()
	method, held := serviceMethodForTest(service, name)
	if !held {
		return nil, false
	}
	values := make([]reflect.Value, 0, len(args))
	for _, arg := range args {
		values = append(values, reflect.ValueOf(arg))
	}
	return method.Call(values), true
}

// serviceMethodForTest is service's method name, and false where this tree's service has none.
func serviceMethodForTest(service *Service, name string) (reflect.Value, bool) {
	method := reflect.ValueOf(service).MethodByName(name)
	if !method.IsValid() {
		return reflect.Value{}, false
	}
	return method, true
}

// stampLatestVersionRenderer writes renderer as the renderer version of every stored version of
// artifactID, so a row chooses whether its latest version is this build's, another build's or
// no build's (pmdoc.OtherRenderer): the version createDocument wrote stamps none.
//
// A row whose subject is the edit's own work stamps this build's renderer version before the
// edit it measures: the first edit after a version no renderer version stamped, or another's,
// reads and renders that version whole with cause `other renderer`. Rows measuring that
// re-read keep the stamp their fixture was built with.
func stampLatestVersionRenderer(t *testing.T, service *Service, artifactID string, renderer int) {
	t.Helper()
	if _, err := service.store.Pool.Exec(context.Background(), `
		update artifact_versions set renderer_version = $2 where artifact_id = $1
	`, artifactID, renderer); err != nil {
		t.Fatalf("stamp the stored versions with renderer version %d: %v", renderer, err)
	}
}

// serviceTree is the tree service holds of artifactID.
func serviceTree(service *Service, artifactID string) (tree *pmdoc.Node, err error) {
	err = joinedWrite(service, func(ctx context.Context) (err error) {
		tree, err = service.docTree(ctx, artifactID, pmdoc.CurrentSchemaContext())
		return err
	})
	return tree, err
}

// seedVersionTotals stores the totals of the rendering service holds of artifactID, as the index
// pass of the version an edit starts from records them (recordVersionTotals), so the edit a test
// measures next starts from a rendering whose totals are stored rather than owing its block index,
// which TestAnEditOfAVersionWithNoTotalsIndexesAsTheOwedIndex holds on its own. A rendering the
// measure refuses - a guarded document, whose blocks do not read as their own bytes - stores
// nothing, as the index pass stores nothing for it, and the edit takes its whole path for the
// guard's cause. A tree whose versions store no totals seeds none (seedTreeTotals).
func seedVersionTotals(tb testing.TB, service *Service, artifactID string) {
	tb.Helper()
	if seedTreeTotals == nil {
		return
	}
	tree, err := serviceTree(service, artifactID)
	if err != nil {
		tb.Logf("seed no totals of document %s: %v", artifactID, err)
		return
	}
	if err := seedTreeTotals(tb, service.store.Pool, artifactID, tree); err != nil {
		tb.Logf("seed no totals of document %s: %v", artifactID, err)
	}
}

// seedTreeTotals stores the totals of tree's rendering as artifactID's, under its newest version,
// and answers the refusal of a rendering the measure refuses, for which it stores nothing.
// version_totals_test.go installs it. job.sh lists that file in copySkipped, so in the base tree,
// whose versions store no totals, it stays nil.
var seedTreeTotals func(tb testing.TB, pool *store.Pool, artifactID string, tree *pmdoc.Node) error

// dropTreeTotals deletes every totals row of artifactID, leaving its rendering with none, as a
// version written before versions stored totals leaves it. version_totals_test.go installs it, and
// in the base tree, which has no totals table, it stays nil, as seedTreeTotals does.
var dropTreeTotals func(tb testing.TB, pool *store.Pool, artifactID string) error

// indexSeededVersion versions and indexes the document a helper seeded over createDocument's
// placeholder version 1 (seedServiceText: SeedText, which writes no version), before a row
// measures an edit of it, through the production writers a create's seed is versioned and indexed
// by: the part of WriteDocumentText that follows its seed (Ledger.QueueVersion,
// Ledger.WroteVersion, RecordWrittenTaskProgress and Service.IndexDocumentReferences, which
// indexes the version in the same transaction), then the block-index reconciliation that pays
// what a version's write leaves owed (Service.ReconcileBlockIndex). The fixture records no version
// event, so what the index stated is appended at none (graphstore.NoEvent). A stored document's
// next edit then indexes the blocks it changed against the rows that version left. Unversioned,
// the seed would make the row's own edit the document's first indexing, which covers the
// unindexed placeholder too: refs.textSince reconstructs that version with a whole render of it to
// date the texts it holds, which is the work of the first indexing, not of the edit a row
// measures. A document whose version 1 already is its text, or that holds a later version, is left
// as it stands.
func indexSeededVersion(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	if latestVersionNumber(t, service, artifactID) != 1 {
		return
	}
	markdown := documentText(t, service, artifactID)
	if markdown == versionMarkdown(t, service.store, artifactID, 1) {
		return
	}
	// The schema version the row records is the tree's, as a version write takes it from the tree
	// it rendered (writeVersionTx): a guarded document's markdown does not read back.
	tree, err := serviceTree(service, artifactID)
	if err != nil {
		t.Fatalf("read the seeded document: %v", err)
	}
	if err := joinedWrite(service, func(ctx context.Context) error {
		ledger := ledgerFrom(ctx)
		tx, _ := txFromContext(ctx)
		version, err := ledger.QueueVersion(ctx, artifactID, markdown, []model.Actor{{Kind: "user", ID: "seed"}}, nil, pmdoc.DocumentSince(tree))
		if err != nil {
			return err
		}
		if err := editCostWroteVersion(ledger, artifactID, version, markdown); err != nil {
			return err
		}
		if readBack := ledger.ReadBackOf(artifactID, markdown); readBack != nil {
			if err := RecordTaskProgress(ctx, tx, artifactID, readBack); err != nil {
				return err
			}
		} else {
			progress, err := pmdoc.CountTasksMarkdown(markdown)
			if err != nil {
				return err
			}
			if err := recordTaskProgress(ctx, tx, artifactID, progress); err != nil {
				return err
			}
		}
		_, stated, err := service.IndexDocumentReferences(ctx, artifactID, version.Number, markdown)
		if err != nil {
			return err
		}
		return causeInWritePhase(ctx, tx, stated, graphstore.NoEvent)
	}); err != nil {
		t.Fatalf("version the seeded document: %v", err)
	}
	for range 4 {
		if tick := reconcileBlockIndex(t, service, ""); tick.Documents == 0 {
			break
		}
	}
}

// editCostWroteVersion adapts Ledger.WroteVersion signatures with and without a markdown
// argument, so job.sh can copy the same test into both comparison checkouts.
func editCostWroteVersion(ledger *Ledger, artifactID string, version model.Version, markdown string) error {
	switch wrote := any(ledger.WroteVersion).(type) {
	case func(string, model.Version):
		wrote(artifactID, version)
	case func(string, model.Version, string):
		wrote(artifactID, version, markdown)
	default:
		return fmt.Errorf("the tree's Ledger.WroteVersion is a %T, which editCostWroteVersion does not know", wrote)
	}
	return nil
}

// requireIndexedEditSeed checks the setup of an edit-cost row, before its measured
// edit: the seed has a current-renderer version and its block index has caught up.
func requireIndexedEditSeed(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	var version int
	var renderer *int
	var indexed bool
	if err := service.store.Pool.QueryRow(context.Background(), `
		select v.number, v.renderer_version, exists (
			select 1 from document_indexed_versions i
			where i.artifact_id = v.artifact_id and i.version = v.number
		)
		from artifact_versions v where v.artifact_id = $1
		order by v.number desc limit 1
	`, artifactID).Scan(&version, &renderer, &indexed); err != nil {
		t.Fatalf("read the indexed seed's version: %v", err)
	}
	if renderer == nil || *renderer != pmdoc.RendererVersion || !indexed {
		t.Fatalf("seed version %d has renderer %v and indexed=%t, want renderer %d and its index complete",
			version, renderer, indexed, pmdoc.RendererVersion)
	}
	t.Logf("seed version=%d renderer=%d indexed=%t resident=%t",
		version, *renderer, indexed, service.srv.GetDoc(artifactID) != nil)
}

// editCostCreatedRoom makes the measured document through the production create,
// including version 1 and its index, with no placeholder version in its history.
// Reconciliation belongs to that create's setup, not to the edit being measured.
func editCostCreatedRoom(t *testing.T, markdown string) (*Service, string) {
	t.Helper()
	fixture := newCreatedDocuments(t)
	fixture.service.settle = stagedAhead
	artifact, _ := fixture.create(t, "DOC-1", "edit-cost", markdown)
	for range 4 {
		if tick := reconcileBlockIndex(t, fixture.service, ""); tick.Documents == 0 {
			break
		}
	}
	return fixture.service, artifact.ID
}

// editCostBrowserWrite runs a joined write authored by editCostBrowser. change receives the
// first paragraph text opening with prefix and its transaction. The callback adapter supports
// both applyLive signatures used by job.sh's comparison checkouts: a document/transact pair
// and an existing speculation transaction whose document lock is already held.
func editCostBrowserWrite(service *Service, artifactID, prefix string, change func(*crdt.Transaction, *crdt.YXmlText)) error {
	write := func(txn *crdt.Transaction) error {
		text := openingTextInTransaction(txn, prefix)
		if text == nil {
			return fmt.Errorf("no paragraph of the document opens with %q", prefix)
		}
		change(txn, text)
		return nil
	}
	return joinedWrite(service, func(ctx context.Context) error {
		switch apply := any(service.applyLive).(type) {
		case func(context.Context, string, model.Actor, func(*crdt.Transaction, pmdoc.ValidDocument) error) error:
			return apply(ctx, artifactID, editCostBrowser, func(txn *crdt.Transaction, _ pmdoc.ValidDocument) error {
				return write(txn)
			})
		case func(context.Context, string, model.Actor, func(*crdt.Doc, pmdoc.ValidDocument, func(func(*crdt.Transaction))) error) error:
			return apply(ctx, artifactID, editCostBrowser, func(_ *crdt.Doc, _ pmdoc.ValidDocument, transact func(func(*crdt.Transaction))) error {
				var err error
				transact(func(txn *crdt.Transaction) { err = write(txn) })
				return err
			})
		default:
			return fmt.Errorf("applyLive is a %T, which editCostBrowserWrite does not know", apply)
		}
	})
}

// openingTextInTransaction is the Yjs text that opens the first top-level paragraph whose text
// starts with prefix, read inside txn, which holds the document's write lock: every read it makes
// takes none of its own (crdt.Transaction). It is nil when no paragraph opens so.
func openingTextInTransaction(txn *crdt.Transaction, prefix string) *crdt.YXmlText {
	for _, child := range txn.GetXmlFragment(fragmentName).Children() {
		element, ok := child.(*crdt.YXmlElement)
		if !ok || element.NodeName != "paragraph" {
			continue
		}
		children := element.Children()
		if len(children) == 0 {
			continue
		}
		if text, ok := children[0].(*crdt.YXmlText); ok && strings.HasPrefix(pmdoc.TextInTransaction(text), prefix) {
			return text
		}
	}
	return nil
}
