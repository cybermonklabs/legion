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
)

// The helpers the edit-cost tests of this package share: the marker a
// test of new behaviour fails with at the base, the block-work recorder's JSON contract and its
// reader, and the one way these tests reach what only the head has.
//
// A test of new behaviour runs in both trees and fails at the base on its first row, a named
// assertion through a seam the base has, printed through failAsExpectedAtBase; it reads the
// recorder, if at all, only after that row, and never fails on a method the base does not hold.
// A head-only test runs at the head alone, and its file still compiles at the base because it
// reaches what only the head has by reflection (readBlockWork, callServiceHookForTest), naming no
// head-only symbol.

// failAsExpectedAtBase is the one way a test of new behaviour fails on the assertion the base
// fails on: its message carries the marker `EDITCOST-EXPECTED <check> <row>`, which the baseline
// Job's verdict reads to tell the base's expected failure from any other. check names the check
// the test makes and row the row that failed.
func failAsExpectedAtBase(tb testing.TB, check, row, format string, args ...any) {
	tb.Helper()
	tb.Fatalf("EDITCOST-EXPECTED %s %s: %s", check, row, fmt.Sprintf(format, args...))
}

// baseForkOf is write's fork at the base, read by reflection so that this package compiles at the
// head, whose live write keeps no fork: nil where write is nil or its type has no fork field.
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

// blockWork is what the block-work recorder counted for one path, by top-level block id: the
// tests' own type, decoded from the JSON `Service.BlockWorkForTest()` answers at the head, so no
// file of this package names a symbol only the head has.
//
// This is the schema the head's production code implements, and the contract these tests hold it
// to. Every count is per top-level block id, and a second read of one block is a count of two:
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

// readBlockWork is the recorder's answer at the head, and false in a tree whose service has no
// such method, which is the base. A test calls it only after the row it fails the base on, and
// never fails on the method being missing: a missing method is the base, where the test has
// already failed, and a head-only test says so in the row that reads it.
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

// callServiceHookForTest calls the test method name on service with args and returns what it
// returned, and false where this tree's service holds no such method, which is the base. It is
// how a test reaches a hook only the head has - `afterSpeculativeMutation` and
// `StoredTreesForTest` among them - without naming it, so its file compiles in both trees.
//
// reflect.Value.MethodByName finds exported methods alone, so every hook a test reaches is an
// exported method of *Service whose name ends in ForTest. These are the ones the tests of this
// issue call, and the contract the head implements:
//
//   - BlockWorkForTest() []byte: the block-work recorder, in the JSON blockWork decodes
//     (readBlockWork).
//   - SetAfterSpeculativeMutationForTest(func()): runs the function after a write's speculative
//     mutation and before anything else reads the fork, so a test can panic there; a nil
//     function takes the hook off (TestARefusedOrRolledBackEditLeavesTheLiveRoomUnchanged, whose
//     base row panics in a text observer on the fork instead).
//   - SetWholeRenderSiteForTest(site string): makes the next edit render the document whole at
//     site, `read-back` or `writtenRendering`, which the recorder must then hold in `whole` with
//     that site (TestTheRecorderSeesAWholeRenderOnEveryPath, section 4's control).
//   - LayoutFlagsForTest(room string) []byte: JSON `{"<block id>": true}`, the per-block flag the
//     room's layout holds for a block whose content the transaction reader refuses
//     (TestEveryTextContentTypeHasAFlagRow).
//   - LayoutAddedBytesForTest(room string) []byte: JSON
//     `{"blocks": N, "bytes": N, "parts": {"<part>": N}}`, the bytes the per-block values this
//     issue adds to the room's layout hold, by part, the parts summing to bytes
//     (TestTheLayoutsAddedBytesOnTheProseFixture names each part).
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
// reads and renders that version whole, which is work of the re-read and not of the edit (the
// plan's section 6, `other renderer`). The rows that measure that re-read keep the stamp their
// fixture was built with.
func stampLatestVersionRenderer(t *testing.T, service *Service, artifactID string, renderer int) {
	t.Helper()
	if _, err := service.store.Pool.Exec(context.Background(), `
		update artifact_versions set renderer_version = $2 where artifact_id = $1
	`, artifactID, renderer); err != nil {
		t.Fatalf("stamp the stored versions with renderer version %d: %v", renderer, err)
	}
}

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
	if err := joinedWrite(service, func(ctx context.Context) error {
		ledger := ledgerFrom(ctx)
		tx, _ := txFromContext(ctx)
		version, err := ledger.QueueVersion(ctx, artifactID, markdown, []model.Actor{{Kind: "user", ID: "seed"}}, nil)
		if err != nil {
			return err
		}
		if err := editCostWroteVersion(ledger, artifactID, version, markdown); err != nil {
			return err
		}
		if err := RecordWrittenTaskProgress(ctx, tx, artifactID, ledger.ReadBackOf(artifactID, markdown), markdown); err != nil {
			return err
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

// editCostWroteVersion tells ledger that its transaction wrote version of artifactID, through
// whichever Ledger.WroteVersion the tree holds: this tree's takes the document and the version,
// and the base's also takes the version's markdown. The Job copies this file onto the base tree,
// so the call is made through whichever of the two forms the tree has, and the file compiles and
// runs in both trees.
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

// editCostBrowserWrite has editCostBrowser make one live write to artifactID in its own joined
// transaction: change is handed the text that opens the first top-level paragraph starting with
// prefix, and the transaction to change it in. The Job copies this file onto the base tree, whose
// applyLive hands its callback a document handle and a transact function, where this tree's hands
// the speculation's transaction, whose document lock the speculation already holds; the write is
// made through whichever of the two the tree's applyLive takes, so the file compiles and runs in
// both trees.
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
