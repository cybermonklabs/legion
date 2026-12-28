package docs

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// createdEditCostDocument is a service logging to logger, settling only where a test asks
// (stagedAhead), holding one document of issue DOC-1 holding "# First" as document creation
// writes it (CreateDocument): its version 1 written through the version path, which records the
// state the seed holds (Ledger.QueueVersion), indexed in the create's transaction, and its totals
// recorded by the block-index reconciliation, as a create leaves them.
func createdEditCostDocument(t *testing.T, logger *slog.Logger) (*Service, string) {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee) values ('DOC', 'Documents', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('DOC-1', 'DOC', 1, 'Document', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("create the test project and its issue: %v", err)
	}
	service := newTestServiceOnTo(t, database, logger)
	service.settle = stagedAhead
	project, issue := "DOC", "DOC-1"
	var artifact model.Artifact
	if err := joinedWrite(service, func(ctx context.Context) error {
		var err error
		artifact, _, err = CreateDocument(ctx, service, NewArtifact{
			Project: &project, IssueKey: &issue, RefPrefix: issue, Slug: "document", Name: "document.md",
			CreatedBy: model.Actor{Kind: "user", ID: "alice"},
		}, "# First")
		return err
	}); err != nil {
		t.Fatalf("create the document: %v", err)
	}
	for range 4 {
		if tick := reconcileBlockIndex(t, service, ""); tick.Documents == 0 && tick.Totals == 0 {
			break
		}
	}
	return service, artifact.ID
}

// aheadVersion is one version as its write records it (storeVersionState): its stored text, the
// totals stored of that text, and its document_version_states row.
type aheadVersion struct {
	markdown string
	totals   pmdoc.DocumentTotals
	row      storedVersionState
}

// writeAheadVersion is the version a write of doc's state records. transform, where not nil, is
// the writer's transform between the state's tree and the tree it renders, answering that tree
// and the ordinals of the blocks it changed (versionState.transformed).
func writeAheadVersion(t *testing.T, doc *crdt.Doc, transform func(*pmdoc.Node) (*pmdoc.Node, []int)) aheadVersion {
	t.Helper()
	tree, err := treeOf(doc)
	if err != nil {
		t.Fatalf("read the version's tree: %v", err)
	}
	stored, transformed := tree, []int(nil)
	if transform != nil {
		stored, transformed = transform(tree)
	}
	markdown, _, layout, err := pmdoc.RenderWithLayout(stored)
	if err != nil {
		t.Fatalf("render the version: %v", err)
	}
	measured, err := layout.WithMeasuredTotals(markdown, func(index int) (*pmdoc.Node, error) { return stored.Children[index], nil })
	if err != nil {
		t.Fatalf("measure the version's totals: %v", err)
	}
	totals, _ := measured.DocumentTotals()
	blocks, held := layout.VersionBlocks(markdown)
	if !held {
		t.Fatal("the version's layout records no blocks of its markdown")
	}
	ends, spreads, flags := blocks.Encode()
	state := versionStateOf(doc).withOrdinals(transformed)
	return aheadVersion{markdown: markdown, totals: totals, row: storedVersionState{
		rendererVersion: pmdoc.RendererVersion, stateVector: state.stateVector, deleteSet: state.deleteSet,
		ends: ends, spreads: spreads, transformed: pmdoc.EncodeOrdinals(state.transformed), flags: flags,
	}}
}

// reload is doc as a room's load of its stored state holds it: its state encoded and decoded into
// a document of its own.
func reload(t *testing.T, doc *crdt.Doc) *crdt.Doc {
	t.Helper()
	loaded := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(loaded, crdt.EncodeStateAsUpdateV1(doc, nil), nil); err != nil {
		t.Fatalf("reload the document: %v", err)
	}
	return loaded
}

// loadAhead is what a load of doc, a state ahead of version, takes (totalsAheadOf, with the old
// blocks cut from the version's text as versions.TextCuts cuts them), the cause it declines with,
// and a fresh measure of every block of the load's rendering. It fails the test where the walk's
// counts do not match the version's blocks: the guard that declines as "no version state".
func loadAhead(t *testing.T, doc *crdt.Doc, version aheadVersion) (pmdoc.DocumentTotals, string, pmdoc.DocumentTotals) {
	t.Helper()
	tree, err := treeOf(doc)
	if err != nil {
		t.Fatalf("read the load's tree: %v", err)
	}
	rendering, err := layoutRenderingOf(tree)
	if err != nil {
		t.Fatalf("render the load: %v", err)
	}
	read := func(index int) (*pmdoc.Node, error) { return tree.Children[index], nil }
	measured, err := rendering.layout.WithMeasuredTotals(rendering.markdown, read)
	if err != nil {
		t.Fatalf("measure the load's totals: %v", err)
	}
	fresh, _ := measured.DocumentTotals()
	change, ok := changeSinceVersion(doc, &version.row)
	if !ok || change.versionBlocks != change.blocks.Blocks() || change.loadBlocks != len(tree.Children) {
		t.Fatalf("the walk does not describe the load (the %q guard): ok=%t, version blocks %d of %d, load blocks %d of %d",
			wholeCauseNoVersionState, ok, change.versionBlocks, change.blocks.Blocks(), change.loadBlocks, len(tree.Children))
	}
	old := func(ordinal int) (string, bool) {
		from, length := change.blocks.Cut(ordinal)
		return version.markdown[from : from+length], true
	}
	layout, cause := rendering.layout.WithTotalsSince(rendering.markdown, read, change.blocks, version.totals, change.runs, old)
	if cause != "" {
		return pmdoc.DocumentTotals{}, cause, fresh
	}
	derived, held := layout.DocumentTotals()
	if !held {
		t.Fatal("the load's layout holds no totals and no cause")
	}
	return derived, "", fresh
}

// seededDoc is a document holding markdown's tree, as a seed writes it.
func seededDoc(t *testing.T, markdown string) *crdt.Doc {
	t.Helper()
	tree, err := parseInput(markdown)
	if err != nil {
		t.Fatalf("parse %q: %v", markdown, err)
	}
	doc, err := documentOfTree(pmdoc.CurrentSchemaContext(), tree, nil, nil)
	if err != nil {
		t.Fatalf("write %q: %v", markdown, err)
	}
	return doc
}

// rewrite writes the tree change makes of doc's tree into doc, as a browser's editor writes a
// change (pmdoc.Update: unchanged types are kept).
func rewrite(t *testing.T, doc *crdt.Doc, change func(tree *pmdoc.Node)) {
	t.Helper()
	tree, err := treeOf(doc)
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}
	change(tree)
	fragment := doc.GetXmlFragment(fragmentName)
	if err := doc.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
		t.Fatalf("write the change: %v", err)
	}
}

// block is the one top-level block markdown parses as.
func block(t *testing.T, markdown string) *pmdoc.Node {
	t.Helper()
	tree, err := parseInput(markdown)
	if err != nil || len(tree.Children) != 1 {
		t.Fatalf("parse %q as one block: %v", markdown, err)
	}
	return tree.Children[0]
}

// unholdSpreads takes the spread off every top-level list of doc, as the browser's editor writes a
// list it has not been told the spacing of.
func unholdSpreads(t *testing.T, doc *crdt.Doc) {
	t.Helper()
	fragment := doc.GetXmlFragment(fragmentName)
	children := fragment.Children()
	doc.Transact(func(txn *crdt.Transaction) {
		for _, child := range children {
			if element, ok := child.(*crdt.YXmlElement); ok && strings.HasSuffix(element.NodeName, "_list") {
				element.DeleteAttribute(txn, "spread")
			}
		}
	})
}

// aheadCorpus is the documents the random sequences change: multi-byte text before the blocks
// they change, lists, a nested quote, a table, code, tasks and headings.
var aheadCorpus = []string{
	"Ünïcödé — ✓ 😀 opens the document.\n\nAlpha paragraph.\n\nBravo paragraph.\n\nCharlie paragraph.\n",
	"# Title\n\n- one\n- two\n\n- three\n\nA paragraph between.\n\n1. first\n2. second\n\n> quoted\n>\n> > nested quote\n",
	"Lead 中文 text.\n\n| a | b |\n| - | - |\n| 1 | 2 |\n\n```go\nfunc main() {}\n```\n\n- [ ] open task\n- [x] done task\n\n## Closing heading\n",
}

// Totals a load takes by the delta of the blocks changed since a version equal a fresh measure of
// every block of its rendering: over random runs of changed, inserted and deleted blocks on each
// document of the corpus, with every top-level list's spread held and unheld, and over the cases
// the walk must name: a delete inside a kept block, a whole block removed, a late delete under an
// ancestor deleted at the version, a change in the second child of a merged deleted run, an
// attribute changed on a top-level block, an update of the marks map alone, and a version whose
// writer transformed a block's text. The walk's counts always match the version's blocks.
func TestTotalsAheadOfAVersionEqualAFreshMeasure(t *testing.T) {
	t.Parallel()
	check := func(t *testing.T, name string, doc *crdt.Doc, version aheadVersion) {
		t.Helper()
		derived, cause, fresh := loadAhead(t, reload(t, doc), version)
		if cause != "" {
			t.Fatalf("%s: the load declined with %q, want its totals", name, cause)
		}
		if !reflect.DeepEqual(derived, fresh) {
			t.Fatalf("%s: the totals taken by delta are\n%+v\nwant a fresh measure's\n%+v", name, derived, fresh)
		}
	}
	t.Run("random changes", func(t *testing.T) {
		rng := rand.New(rand.NewPCG(7430, 100645))
		for at, markdown := range aheadCorpus {
			for _, unheld := range []bool{false, true} {
				doc := seededDoc(t, markdown)
				if unheld {
					unholdSpreads(t, doc)
				}
				for step := range 12 {
					version := writeAheadVersion(t, doc, nil)
					for range 1 + rng.IntN(3) {
						rewrite(t, doc, func(tree *pmdoc.Node) {
							index := rng.IntN(len(tree.Children))
							switch rng.IntN(4) {
							case 0:
								tree.Children[index] = block(t, "Changed ü paragraph "+string(rune('a'+step))+".")
							case 1:
								if len(tree.Children) > 2 {
									tree.Children = append(tree.Children[:index], tree.Children[index+1:]...)
								}
							case 2:
								inserted := block(t, "- inserted item")
								tree.Children = append(tree.Children[:index], append([]*pmdoc.Node{inserted}, tree.Children[index:]...)...)
							default:
								tree.Children[index] = block(t, "Paragraph ✓ number "+string(rune('a'+step)))
							}
						})
					}
					if unheld {
						unholdSpreads(t, doc)
					}
					check(t, "corpus "+string(rune('0'+at)), doc, version)
				}
			}
		}
	})
	t.Run("a late delete under an ancestor deleted at the version", func(t *testing.T) {
		doc := seededDoc(t, "Alpha.\n\n> quoted one\n>\n> quoted two\n\nOmega.\n")
		peer := reload(t, doc)
		before := doc.StateVector()
		rewrite(t, doc, func(tree *pmdoc.Node) { tree.Children = append(tree.Children[:1], tree.Children[2:]...) })
		version := writeAheadVersion(t, doc, nil)
		// The peer, which has not seen the quote's delete, deletes a paragraph inside it.
		rewrite(t, peer, func(tree *pmdoc.Node) { tree.Children[1].Children = tree.Children[1].Children[:1] })
		if err := crdt.ApplyUpdateV1(doc, crdt.EncodeStateAsUpdateV1(peer, before), nil); err != nil {
			t.Fatalf("apply the peer's late delete: %v", err)
		}
		check(t, "late delete", doc, version)
	})
	t.Run("a change in the second child of a merged deleted run", func(t *testing.T) {
		doc := seededDoc(t, "Alpha.\n\nOmega.\n")
		fragment := doc.GetXmlFragment(fragmentName)
		doc.Transact(func(txn *crdt.Transaction) {
			fragment.Insert(txn, 1, crdt.NewYXmlElement("paragraph"), crdt.NewYXmlElement("paragraph"))
		})
		doc.Transact(func(txn *crdt.Transaction) { fragment.Delete(txn, 1, 1) })
		version := writeAheadVersion(t, doc, nil)
		doc.Transact(func(txn *crdt.Transaction) { fragment.Delete(txn, 1, 1) })
		crdt.RunGC(doc)
		check(t, "merged run", doc, version)
	})
	t.Run("an attribute changed on a top-level block", func(t *testing.T) {
		doc := seededDoc(t, "Alpha.\n\n# Heading\n\nOmega.\n")
		version := writeAheadVersion(t, doc, nil)
		heading := doc.GetXmlFragment(fragmentName).Children()[1].(*crdt.YXmlElement)
		doc.Transact(func(txn *crdt.Transaction) { heading.SetAttributeValue(txn, "level", float64(3)) })
		check(t, "attribute", doc, version)
	})
	t.Run("an update of the marks map alone", func(t *testing.T) {
		doc := seededDoc(t, aheadCorpus[0])
		version := writeAheadVersion(t, doc, nil)
		doc.Transact(func(txn *crdt.Transaction) { txn.GetMap(marksMapName).Set(txn, "mark", "anchor") })
		check(t, "marks map", doc, version)
		derived, _, _ := loadAhead(t, reload(t, doc), version)
		if !reflect.DeepEqual(derived, version.totals) {
			t.Fatalf("the marks map's update moved the totals from\n%+v\nto\n%+v", version.totals, derived)
		}
	})
	t.Run("a version whose writer transformed a block", func(t *testing.T) {
		doc := seededDoc(t, aheadCorpus[0])
		version := writeAheadVersion(t, doc, func(tree *pmdoc.Node) (*pmdoc.Node, []int) {
			stored := *tree
			stored.Children = append([]*pmdoc.Node(nil), tree.Children...)
			stored.Children[2] = block(t, "- [ ] Alpha as the writer stored it, a **task** with `code`.")
			return &stored, []int{2}
		})
		rewrite(t, doc, func(tree *pmdoc.Node) { tree.Children[3] = block(t, "Bravo changed.") })
		check(t, "transformed", doc, version)
	})
}

// A load ahead of a version whose render says a block's bytes do not stand alone declines with the
// cause an agent edit's splice of that render declines a change of a block with (AgentSplice),
// and with no other: a block the narrowed rule flags ("verbatim text"), and a rule opening the
// document ("a rule first or becoming first").
func TestALoadAheadOfAVersionWhoseBlocksDoNotStandAloneDeclines(t *testing.T) {
	t.Parallel()
	paragraph := func(text string) *pmdoc.Node {
		return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: text}}}
	}
	for _, row := range []struct {
		name  string
		first *pmdoc.Node
		cause string
	}{
		{
			// An inline HTML node opening a comment the paragraph never closes, which leaks into
			// the blocks after it.
			name: "a flagged block",
			first: &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{
				{Type: "text", Text: "Opening "},
				{Type: "html", Attrs: pmdoc.Attrs{Core: pmdoc.HTMLAttrs{Value: pmdoc.Some("<!--")}}},
				{Type: "text", Text: " paragraph."},
			}},
			cause: "verbatim text",
		},
		{
			name:  "a rule opening the document",
			first: &pmdoc.Node{Type: "hr"},
			cause: "a rule first or becoming first",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			tree := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{row.first, paragraph("Alpha paragraph."), paragraph("Bravo paragraph.")}}
			doc, err := documentOfTree(pmdoc.CurrentSchemaContext(), tree, nil, nil)
			if err != nil {
				t.Fatalf("write the document: %v", err)
			}
			read, err := treeOf(doc)
			if err != nil {
				t.Fatalf("read the version's tree: %v", err)
			}
			markdown, offsets, layout, err := pmdoc.RenderWithLayout(read)
			if err != nil {
				t.Fatalf("render the version: %v", err)
			}
			version := writeAheadVersion(t, doc, nil)
			changed := paragraph("Alpha changed.")
			_, _, _, _, oracle, _ := layout.AgentSplice(markdown, offsets, []pmdoc.BlockRun{{Edit: pmdoc.BlockKept, Blocks: 1}, {Edit: pmdoc.BlockChanged, Blocks: 1}, {Edit: pmdoc.BlockKept, Blocks: 1}}, func(index int) (*pmdoc.Node, error) {
				if index == 1 {
					return changed, nil
				}
				return read.Children[index], nil
			})
			if oracle != row.cause {
				t.Fatalf("an agent edit's splice of the version declines with %q, want %q", oracle, row.cause)
			}
			rewrite(t, doc, func(tree *pmdoc.Node) { tree.Children[1] = changed })
			if _, cause, _ := loadAhead(t, reload(t, doc), version); cause != row.cause {
				t.Fatalf("the load declined with %q, want %q", cause, row.cause)
			}
		})
	}
}

// A version's text is cut on its bytes: each block's run as the version's own render cut it, and
// a run that starts inside a multi-byte character, from the stored text of the version through
// the accessor (versions.TextCuts).
func TestTextCutsCutAVersionsTextOnBytes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Ünïcödé — ✓ 😀 opens it.\n\nAlpha paragraph.\n\n中文 closes it.\n")
	stored := versionMarkdown(t, database, artifactID, 1)
	tree, err := parseInput(stored)
	if err != nil {
		t.Fatalf("parse the version: %v", err)
	}
	rendered, _, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil || rendered != stored {
		t.Fatalf("render the version again: %v (same text: %t)", err, rendered == stored)
	}
	blocks, held := layout.VersionBlocks(stored)
	if !held {
		t.Fatal("the version's layout records no blocks")
	}
	var cuts []versions.Cut
	for ordinal := range blocks.Blocks() {
		from, length := blocks.Cut(ordinal)
		cuts = append(cuts, versions.Cut{From: from, Length: length})
	}
	cuts = append(cuts, versions.Cut{From: 1, Length: 3})
	got, err := versions.TextCuts(context.Background(), database.Pool, artifactID, 1, cuts)
	if err != nil {
		t.Fatalf("cut the version: %v", err)
	}
	if len(got) != len(cuts) {
		t.Fatalf("the cut answered %d runs, want %d", len(got), len(cuts))
	}
	for at, cut := range cuts {
		if want := []byte(stored)[cut.From : cut.From+cut.Length]; string(got[at]) != string(want) {
			t.Errorf("cut %d (%+v) is %q, want %q", at, cut, got[at], want)
		}
	}
}

// Each path that writes a version records the state its text was rendered from: the stored
// document right after the write holds exactly the row's state vector and delete set, and the
// version's stored text, cut by the row's block ends, is that state's rendering block by block
// but at the ordinals the row records as transformed. A conversion writes through creation's
// path (WriteDocumentText, created), and a decision restore through the snapshot's and the
// settlement's.
func TestEveryVersionPathRecordsTheStateItsTextRenders(t *testing.T) {
	t.Parallel()
	agent := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	for _, row := range []struct {
		name string
		// write writes the version and answers the service and the document it wrote.
		write func(t *testing.T) (*Service, string)
		// transforms says the path's writer strips a block of the version, so the row must name it.
		transforms bool
	}{
		{name: "creation", write: func(t *testing.T) (*Service, string) { return createdEditCostDocument(t, nil) }},
		{name: "agent edit", write: func(t *testing.T) (*Service, string) {
			service, artifactID := createdEditCostDocument(t, nil)
			seedServiceText(t, service, artifactID, "Alpha paragraph holds words.\n\nBravo paragraph.\n")
			if _, err := editCostApply(service, artifactID, []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"}}, nil); err != nil {
				t.Fatalf("edit: %v", err)
			}
			return service, artifactID
		}},
		{name: "agent edit stripping a stored ask attribute", transforms: true, write: func(t *testing.T) (*Service, string) {
			service, artifactID := editCostRoom(t, editCostAskDocument)
			// A browser forges stored attributes onto an ask block whose ask no answer closed: the
			// version strips them (storableVersionRendering).
			editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				loose := blockByID(tree, "loose")
				if loose == nil {
					t.Fatal("the document lost its ask block")
				}
				loose.Attrs.Block["state"], loose.Attrs.Block["answered_by"] = "answered", "mallory"
				return tree
			})
			if _, err := editCostApply(service, artifactID, []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"}}, nil); err != nil {
				t.Fatalf("edit: %v", err)
			}
			return service, artifactID
		}},
		{name: "snapshot", write: func(t *testing.T) (*Service, string) {
			service, artifactID := createdEditCostDocument(t, nil)
			seedServiceText(t, service, artifactID, "Alpha paragraph.\n\nBravo paragraph.\n")
			if err := joinedWrite(service, func(ctx context.Context) error {
				_, err := service.SnapshotVersion(ctx, artifactID, agent)
				return err
			}); err != nil {
				t.Fatalf("snapshot: %v", err)
			}
			return service, artifactID
		}},
		{name: "named version", write: func(t *testing.T) (*Service, string) {
			service, artifactID := createdEditCostDocument(t, nil)
			seedServiceText(t, service, artifactID, "Alpha paragraph.\n\nBravo paragraph.\n")
			if err := joinedWrite(service, func(ctx context.Context) error {
				_, err := service.NamedVersion(ctx, artifactID, "named", agent)
				return err
			}); err != nil {
				t.Fatalf("named version: %v", err)
			}
			return service, artifactID
		}},
		{name: "settlement", write: func(t *testing.T) (*Service, string) {
			service, artifactID := createdEditCostDocument(t, nil)
			seedServiceText(t, service, artifactID, "Alpha paragraph.\n\nBravo paragraph.\n")
			settleCurrentGeneration(t, service, artifactID)
			return service, artifactID
		}},
		{name: "upload", write: func(t *testing.T) (*Service, string) {
			service, artifactID := createdEditCostDocument(t, nil)
			if err := joinedWrite(service, func(ctx context.Context) error {
				_, err := WriteDocumentText(ctx, service, artifactID, "Uploaded ✓ paragraph.\n\n- one\n- two\n", agent, nil, false, nil)
				return err
			}); err != nil {
				t.Fatalf("upload: %v", err)
			}
			return service, artifactID
		}},
		{name: "rebuild", write: func(t *testing.T) (*Service, string) {
			service, artifactID := createdEditCostDocument(t, nil)
			markdown := "Rebuilt ✓ paragraph.\n\n> quoted\n"
			// A rebuild replaces only a history that cannot load, of a document no room holds.
			closeDocumentRoom(t, service, artifactID)
			corruptStoredHistory(t, service.store, artifactID)
			if _, _, err := rebuildDocument(t, service, artifactID, &markdown); err != nil {
				t.Fatalf("rebuild: %v", err)
			}
			return service, artifactID
		}},
		{name: "test hook", write: func(t *testing.T) (*Service, string) {
			service, _ := createdEditCostDocument(t, nil)
			// The hook writes a tree only into a document that holds nothing.
			project, issue := "DOC", "DOC-1"
			var artifact model.Artifact
			if err := joinedWrite(service, func(ctx context.Context) error {
				var err error
				artifact, _, err = CreateDocument(ctx, service, NewArtifact{
					Project: &project, IssueKey: &issue, RefPrefix: issue, Slug: "seeded", Name: "seeded.md",
					CreatedBy: model.Actor{Kind: "user", ID: "alice"},
				}, "")
				return err
			}); err != nil {
				t.Fatalf("create the empty document: %v", err)
			}
			tree := identifiedFixture(t, "Seeded ✓ paragraph.\n\n- one\n- two\n")
			markdown, err := renderTree(tree)
			if err != nil {
				t.Fatalf("render the seeded tree: %v", err)
			}
			update, err := encodeDocumentTree(tree)
			if err != nil {
				t.Fatalf("encode the seeded tree: %v", err)
			}
			if _, err := service.SeedStoredVersionForTest(context.Background(), artifact.ID, markdown, update, SeedUncounted); err != nil {
				t.Fatalf("seed the version and its tree: %v", err)
			}
			return service, artifact.ID
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := row.write(t)
			closeDocumentRoom(t, service, artifactID)
			if transformed := assertVersionRecordsItsState(t, service, artifactID); row.transforms && len(transformed) == 0 {
				t.Fatal("the version's row names no transformed block, want the stripped ask block")
			}
		})
	}
}

// assertVersionRecordsItsState holds artifactID's latest version to the state its row records
// (TestEveryVersionPathRecordsTheStateItsTextRenders), the stored document being that state, and
// answers the ordinals the row records as transformed.
func assertVersionRecordsItsState(t *testing.T, service *Service, artifactID string) []int {
	t.Helper()
	ctx := context.Background()
	var number int
	var state storedVersionState
	if err := service.store.Pool.QueryRow(ctx, `
		select v.number, s.renderer_version, s.state_vector, s.delete_set, s.block_ends, s.spread_blocks, s.transformed_blocks, s.render_flags
		  from artifact_versions v
		  join document_version_states s on s.artifact_id = v.artifact_id and s.version = v.number
		 where v.artifact_id = $1 and v.number = (select max(number) from artifact_versions where artifact_id = $1)`,
		artifactID).Scan(&number, &state.rendererVersion, &state.stateVector, &state.deleteSet, &state.ends, &state.spreads, &state.transformed, &state.flags); err != nil {
		t.Fatalf("read the latest version's state row: %v", err)
	}
	loaded, err := service.loadStoredDocument(ctx, artifactID)
	if err != nil {
		t.Fatalf("load the stored document: %v", err)
	}
	stateVector, err := crdt.DecodeStateVectorV1(state.stateVector)
	if err != nil {
		t.Fatalf("decode the row's state vector: %v", err)
	}
	if !reflect.DeepEqual(stateVector, loaded.Doc.StateVector()) {
		t.Fatalf("the row's state vector is %v, want the stored document's %v", stateVector, loaded.Doc.StateVector())
	}
	deleteSet, err := crdt.DecodeIDSet(state.deleteSet)
	if err != nil {
		t.Fatalf("decode the row's delete set: %v", err)
	}
	docDeletes := crdt.DeleteSetFromDoc(loaded.Doc)
	if !crdt.ExcludeIDSet(deleteSet, docDeletes).IsEmpty() || !crdt.ExcludeIDSet(docDeletes, deleteSet).IsEmpty() {
		t.Fatal("the row's delete set is not the stored document's")
	}
	tree, err := treeOf(loaded.Doc)
	if err != nil {
		t.Fatalf("read the stored document: %v", err)
	}
	rendering, err := layoutRenderingOf(tree)
	if err != nil {
		t.Fatalf("render the stored document: %v", err)
	}
	blocks, err := pmdoc.DecodeVersionBlocks(state.ends, state.spreads, state.flags)
	if err != nil {
		t.Fatalf("decode the row's blocks: %v", err)
	}
	transformed, err := pmdoc.DecodeOrdinals(state.transformed)
	if err != nil {
		t.Fatalf("decode the row's transformed blocks: %v", err)
	}
	stored := versionMarkdown(t, service.store, artifactID, number)
	now, rendered := rendering.layout.VersionBlocks(rendering.markdown)
	if !rendered || now.Blocks() != blocks.Blocks() {
		t.Fatalf("the state renders %d blocks, the version's row records %d", now.Blocks(), blocks.Blocks())
	}
	for ordinal := range blocks.Blocks() {
		from, length := blocks.Cut(ordinal)
		at, size := now.Cut(ordinal)
		if stored[from:from+length] != rendering.markdown[at:at+size] && !slices.Contains(transformed, ordinal) {
			t.Errorf("block %d of the version is %q, the state renders %q, and the row records no transform of it", ordinal, stored[from:from+length], rendering.markdown[at:at+size])
		}
	}
	return transformed
}

// A document holds one state row, its latest version's: the write of its second version replaces
// the first version's row, and the row holds the state the second version's text renders.
func TestASecondVersionReplacesTheFirstVersionsStateRow(t *testing.T) {
	t.Parallel()
	service, artifactID := createdEditCostDocument(t, nil)
	first := latestVersionNumber(t, service, artifactID)
	if rows := stateRowVersions(t, service, artifactID); !slices.Equal(rows, []int{first}) {
		t.Fatalf("after version %d the document's state rows are of versions %v, want that version's alone", first, rows)
	}
	uploadVersion(t, service, artifactID, "Second ✓ paragraph.\n\n- one\n- two\n")
	second := latestVersionNumber(t, service, artifactID)
	if second <= first {
		t.Fatalf("the upload wrote no version after version %d", first)
	}
	if rows := stateRowVersions(t, service, artifactID); !slices.Equal(rows, []int{second}) {
		t.Fatalf("after version %d the document's state rows are of versions %v, want that version's alone", second, rows)
	}
	closeDocumentRoom(t, service, artifactID)
	assertVersionRecordsItsState(t, service, artifactID)
}

// A state write of a version earlier than the document's row leaves the row as it is.
func TestAnEarlierVersionsStateLeavesTheLaterVersionsRow(t *testing.T) {
	t.Parallel()
	service, artifactID := createdEditCostDocument(t, nil)
	first := latestVersionNumber(t, service, artifactID)
	uploadVersion(t, service, artifactID, "Second ✓ paragraph.\n")
	second := latestVersionNumber(t, service, artifactID)
	doc := seededDoc(t, "Earlier paragraph.\n")
	tree, err := treeOf(doc)
	if err != nil {
		t.Fatalf("read the earlier state's tree: %v", err)
	}
	markdown, _, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil {
		t.Fatalf("render the earlier state: %v", err)
	}
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the earlier version's state write: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := storeVersionState(ctx, tx, artifactID, first, markdown, layout, versionStateOf(doc)); err != nil {
		t.Fatalf("store version %d's state after version %d's: %v", first, second, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the earlier version's state write: %v", err)
	}
	if rows := stateRowVersions(t, service, artifactID); !slices.Equal(rows, []int{second}) {
		t.Fatalf("the document's state rows are of versions %v, want version %d's alone", rows, second)
	}
	closeDocumentRoom(t, service, artifactID)
	assertVersionRecordsItsState(t, service, artifactID)
}

type queuedStateTx struct{ pgx.Tx }

// The state a queued version records of a write whose rendering holds no layout renders the
// write's tree whole for its layout, counted on that write with the cause "no rendering"; a write
// that took no state to record renders nothing, and a tree holding a block the edit never read is
// rendered by no one and records no state.
func TestAQueuedVersionsStateRenderIsCountedOnItsWrite(t *testing.T) {
	t.Parallel()
	tree, err := pmdoc.Parse("Alpha paragraph.\n\nBravo paragraph.\n")
	if err != nil {
		t.Fatal(err)
	}
	pmdoc.EnsureBlockIDs(tree)
	markdown, err := documentMarkdown(tree)
	if err != nil {
		t.Fatal(err)
	}
	state := &versionState{stateVector: []byte{0}, deleteSet: []byte{0}}
	for _, row := range []struct {
		name   string
		tree   *pmdoc.SparseDocument
		state  *versionState
		work   int
		causes []string
		queued int
	}{
		{name: "a whole tree", tree: pmdoc.WholeDocument(tree), state: state, work: 1, causes: []string{wholeCauseNoRendering}, queued: 1},
		{name: "a write that took no state", tree: pmdoc.WholeDocument(tree)},
		{name: "a tree holding a block the edit never read", tree: sparseHolding(t, tree, 0), state: state},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			write := (&Service{}).newLiveWrite("document", pmdoc.CurrentSchemaContext())
			write.tree, write.markdown, write.renderedSchema, write.versionState = row.tree, markdown, pmdoc.CurrentSchemaContext(), row.state
			ctx, ledger := queueWrites(context.Background(), queuedStateTx{})
			ledger.live = map[string]*liveWrite{"document": write}
			if err := ledger.queueVersionState(ctx, "document", 2, markdown); err != nil {
				t.Fatalf("queue the version's state: %v", err)
			}
			if write.wholeWork != row.work || !slices.Equal(write.wholeCauses, row.causes) {
				t.Errorf("the write counted %d whole renders with causes %q, want %d with %q", write.wholeWork, write.wholeCauses, row.work, row.causes)
			}
			if len(ledger.queue) != row.queued {
				t.Errorf("the ledger queued %d writes, want %d", len(ledger.queue), row.queued)
			}
		})
	}
}

func uploadVersion(t *testing.T, service *Service, artifactID, markdown string) {
	t.Helper()
	if err := joinedWrite(service, func(ctx context.Context) error {
		_, err := WriteDocumentText(ctx, service, artifactID, markdown, editCostActor, nil, false, nil)
		return err
	}); err != nil {
		t.Fatalf("upload %q: %v", markdown, err)
	}
}

func stateRowVersions(t *testing.T, service *Service, artifactID string) []int {
	t.Helper()
	rows, err := service.store.Pool.Query(context.Background(),
		`select version from document_version_states where artifact_id = $1 order by version`, artifactID)
	if err != nil {
		t.Fatalf("read the document's state rows: %v", err)
	}
	numbers, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatalf("read the document's state rows: %v", err)
	}
	return numbers
}
