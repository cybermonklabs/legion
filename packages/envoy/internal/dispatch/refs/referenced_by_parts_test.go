package refs

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func init() {
	readsWithoutAViewer["DocumentBlockTexts"] = nodeDetail + " - a page's excerpt reads the whole text of each document block by " +
		"its document and block id, the identity of the node the page's node read already resolved for its reader"
}

type partsCase struct{ name, issue string }

type partsSeed struct {
	database *store.Store
	items    []referencedByItem
	cases    []partsCase
}

func requirePartsAnswerR3(t *testing.T, seed partsSeed) {
	t.Helper()
	ctx := context.Background()
	for _, read := range seed.cases {
		for _, reader := range []referencedByReader{referencedByAlice, referencedByBob} {
			t.Run(read.name+"/"+reader.name, func(t *testing.T) {
				query := referencedByQueryFor(read.issue, ReferencedByHeader, reader)
				requireR3(t, ctx, seed.database.Pool, reader, query, 20, 16, referencedByR3(t, seed.database.Pool, reader, query, 16, seed.items...))
			})
		}
	}
}

func (s *referencedBySeed) placedRisk(id, block, issue string, minute int) {
	s.t.Helper()
	s.storeNode(graphstore.KindRisk, id, "ACME", s.at(minute))
	s.storeTuple(graphstore.KindRisk, id, graphstore.TuplePartOf, BlockNodeKind, block, s.at(minute))
	s.mention(graphstore.KindRisk, id, issue, s.at(minute))
}

func (s *referencedBySeed) indexedDocumentWithID(id, issue, slug string, minute int, paragraphs ...string) string {
	s.t.Helper()
	s.documentWithID(id, issue, slug, s.at(minute))
	s.indexedBlockLinks(id, 1, s.at(minute), paragraphs...)
	return id
}

func TestReferencedByPagesReadEachPartOfARowFromTheItemsTheReaderMayRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	for _, key := range []string{"ACME-1", "ACME-6", "ACME-61", "ACME-62", "ACME-63", "ACME-64", "ACME-65", "ACME-7", "ACME-71",
		"ACME-73", "ACME-9", "ACME-91", "ACME-92", "ACME-10", "ACME-101", "ACME-11", "ACME-111", "ACME-112", "ACME-12", "ACME-121",
		"ACME-13", "ACME-14"} {
		s.issue(key, nil, s.at(0))
	}
	var items []referencedByItem

	movedAway := s.indexedDocumentWithID("ffffffff-ffff-4fff-bfff-ffffffffff61", "ACME-61", "reused-md", 1, "A note moved away.\n")
	s.moveDocument(movedAway, "ACME-62")
	items = append(items, s.reserveDocument(movedAway))
	s.indexedDocumentWithID("00000000-0000-4000-8000-000000000061", "ACME-61", "reused-md", 2, "A note under the reused address.\n")
	s.indexedDocument("ACME-63", "other-md", s.at(3), "Another note.\n")
	left := s.indexedDocumentWithID("ffffffff-ffff-4fff-bfff-ffffffffff64", "ACME-64", "left-md", 4, "A note that left.\n")
	s.moveDocument(left, "ACME-65")
	reusing := s.indexedDocumentWithID("00000000-0000-4000-8000-000000000064", "ACME-64", "left-md", 5, "A note reserved for alice.\n")
	items = append(items, s.reserveDocument(reusing))
	s.placedRisk("55555555-5555-4555-8555-555555555661", "ACME-61/reused-md#b1", "ACME-6", 10)
	s.placedRisk("55555555-5555-4555-8555-555555555662", "ACME-63/other-md#b1", "ACME-6", 11)
	s.placedRisk("55555555-5555-4555-8555-555555555663", "ACME-64/left-md#b1", "ACME-6", 12)

	movedOn := s.indexedDocumentWithID("ffffffff-ffff-4fff-bfff-ffffffffff71", "ACME-71", "reused-md", 20, "A note that moved on.\n")
	s.moveDocument(movedOn, "ACME-73")
	reserved := s.indexedDocumentWithID("00000000-0000-4000-8000-000000000071", "ACME-71", "reused-md", 21, "A note reserved for alice.\n")
	items = append(items, s.reserveDocument(reserved))
	s.placedRisk("55555555-5555-4555-8555-555555555671", "ACME-71/reused-md#b1", "ACME-7", 22)

	keeps, _ := s.indexedDocument("ACME-91", "pinned-md", s.at(30), "A note the moved document keeps.\n")
	s.moveDocument(keeps, "ACME-92")
	items = append(items, s.reserveDocument(keeps))
	removes, _ := s.indexedDocument("ACME-91", "pinned-md", s.at(31), "A note the document removes.\n")
	s.indexedBlockLinks(removes, 2, s.at(32), "A note the document removes, changed.\n")
	s.indexedBlockLinks(removes, 3, s.at(33))
	s.placedRisk("55555555-5555-4555-8555-555555555691", "ACME-91/pinned-md#b1", "ACME-9", 34)

	reservedRemoved, _ := s.indexedDocument("ACME-101", "kept-md", s.at(40), "A note reserved for alice.\n")
	removedAddress := s.blockNode(reservedRemoved, "b1")
	s.reserveBlock(reservedRemoved, "b1")
	s.indexedBlockLinks(reservedRemoved, 2, s.at(41), "A note reserved for alice, changed.\n")
	s.indexedBlockLinks(reservedRemoved, 3, s.at(42))
	items = append(items, referencedByItem{name: "the reserved removed block placement " + removedAddress, hidden: reservedForAlice,
		removal: []referencedByRemoval{referencedByBlockPlacementRemoval(graphstore.KindRisk, "55555555-5555-4555-8555-555555555610", removedAddress)}})
	s.placedRisk("55555555-5555-4555-8555-555555555610", removedAddress, "ACME-10", 43)

	rehomed, _ := s.indexedDocument("ACME-111", "rehomed-md", s.at(50), "A note that moved.\n")
	s.moveDocument(rehomed, "ACME-112")
	s.indexedBlockLinks(rehomed, 2, s.at(51), "A note that moved, indexed again.\n")
	holding, _ := s.indexedDocument("ACME-111", "rehomed-md", s.at(52), "A note reserved for alice.\n")
	hiddenBlock := s.reserveBlock(holding, "b1")
	hiddenBlock.removal = append(hiddenBlock.removal, referencedByBlockPlacementRemoval(graphstore.KindRisk, "55555555-5555-4555-8555-555555555611", "ACME-111/rehomed-md#b1"))
	items = append(items, hiddenBlock)
	s.placedRisk("55555555-5555-4555-8555-555555555611", "ACME-111/rehomed-md#b1", "ACME-11", 53)

	comment := s.comment("ACME-121", nil, s.at(60))
	position := 0
	commentBlock := s.itemBlock(ItemComment, comment, "b1", &position, s.at(60))
	reserveForAuthor(t, s.tx, "comment", comment)
	items = append(items, referencedByItem{name: "the comment " + comment + " reserved for alice", hidden: reservedForAlice,
		removal: []referencedByRemoval{{`delete from comments where id = $1::uuid`, []any{comment}}}})
	s.placedRisk("55555555-5555-4555-8555-555555555612", commentBlock, "ACME-12", 61)
	const lens = "55555555-5555-4555-8555-555555555613"
	s.storeNode(graphstore.KindLens, lens, "ACME", s.at(62))
	s.storeTuple(graphstore.KindLens, lens, graphstore.TuplePartOf, "comment", comment, s.at(62))
	s.mention(graphstore.KindLens, lens, "ACME-13", s.at(62))
	const reservedRisk, riskLens = "55555555-5555-4555-8555-555555555614", "55555555-5555-4555-8555-555555555615"
	s.storeNode(graphstore.KindRisk, reservedRisk, "ACME", s.at(70))
	reserveForAuthor(t, s.tx, graphstore.KindRisk, reservedRisk)
	s.storeTuple(graphstore.KindRisk, reservedRisk, graphstore.TuplePartOf, graphstore.KindIssue, "ACME-1", s.at(70))
	items = append(items, referencedByHiddenNode("the risk "+reservedRisk+" reserved for alice", reservedForAlice, graphstore.KindRisk, reservedRisk))
	s.storeNode(graphstore.KindLens, riskLens, "ACME", s.at(71))
	s.storeTuple(graphstore.KindLens, riskLens, graphstore.TuplePartOf, graphstore.KindRisk, reservedRisk, s.at(71))
	finding, storedFinding := graphstore.FindingID(riskLens, "f1"), StoredKindOf(graphstore.KindLensBlock)
	s.storeNode(storedFinding, finding, "ACME", s.at(72))
	s.storeTuple(storedFinding, finding, graphstore.TuplePartOf, graphstore.KindLens, riskLens, s.at(72))
	s.mention(graphstore.KindLensBlock, finding, "ACME-14", s.at(72))
	s.commit()

	cases := []partsCase{
		{"three risks on a reused address, a readable block and an address a reserved document reuses", "ACME-6"},
		{"a risk on an address a readable document left and a reserved document reuses", "ACME-7"},
		{"a risk on an address a reserved moved document holds and a readable document removed", "ACME-9"},
		{"a risk on a block reserved for alice that its readable document removed", "ACME-10"},
		{"a risk on an address a moved readable block left and a block reserved for alice holds", "ACME-11"},
		{"a risk on a block of a comment reserved for alice", "ACME-12"},
		{"a lens on a comment reserved for alice", "ACME-13"},
		{"a finding of a lens on a risk reserved for alice", "ACME-14"},
	}
	for _, reader := range []referencedByReader{referencedByAlice, referencedByBob} {
		t.Run(reader.name+"/ordinary whole read matches pages", func(t *testing.T) {
			for _, read := range cases {
				t.Run(read.name, func(t *testing.T) {
					query := referencedByQueryFor(read.issue, ReferencedByHeader, reader)
					whole := referencedByOracle(t, database.Pool, reader.actor(), query)
					requirePagesJoinTo(t, context.Background(), database.Pool, reader.actor(), query, 20, whole)
				})
			}
		})
	}
	requirePartsLookupShapes(t, database)
	requirePartsAnswerR3(t, partsSeed{database: database, items: items, cases: cases})
}

func requirePartsLookupShapes(t *testing.T, database *store.Store) {
	t.Helper()
	cases := []struct {
		id, issue, parent, ref, key string
		version                     int
		check                       bool
	}{
		{"55555555-5555-4555-8555-555555555661", "ACME-6", "ACME-61/reused-md#b1", "dispatch://ACME-61/artifact/reused-md#b-b1", "ACME-61", 0, true},
		{"55555555-5555-4555-8555-555555555662", "ACME-6", "", "", "", 0, false},
		{"55555555-5555-4555-8555-555555555663", "ACME-6", "", "", "", 0, false},
		{"55555555-5555-4555-8555-555555555671", "ACME-7", "ACME-71/reused-md#b1", "dispatch://ACME-73/artifact/reused-md#b-b1", "", 0, true},
		{"55555555-5555-4555-8555-555555555691", "ACME-9", "ACME-91/pinned-md#b1", "dispatch://ACME-91/artifact/pinned-md#b-b1@v2", "ACME-91", 2, true},
		{"55555555-5555-4555-8555-555555555610", "ACME-10", "", "", "", 0, true},
		{"55555555-5555-4555-8555-555555555611", "ACME-11", "", "", "", 0, true},
	}
	targets := make([]Target, len(cases))
	for at, read := range cases {
		targets[at] = Target{Kind: graphstore.KindRisk, ID: read.id}
	}
	for _, reader := range []referencedByReader{referencedByAlice, referencedByBob, referencedByAllAlice, referencedByAllBob} {
		t.Run(reader.name+"/one node and batched nodes", func(t *testing.T) {
			ctx := context.Background()
			batch, err := Nodes(ctx, database.Pool, reader.actor(), targets)
			if err != nil {
				t.Fatalf("read the batched risks: %v", err)
			}
			for _, surface := range []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails} {
				for _, issue := range []string{"ACME-6", "ACME-7", "ACME-9", "ACME-10", "ACME-11"} {
					query := referencedByQueryFor(issue, surface, reader)
					whole := referencedByOracle(t, database.Pool, reader.actor(), query)
					count, err := ReferencedByCount(ctx, database.Pool, reader.actor(), query)
					if err != nil {
						t.Fatalf("count %s: %v", issue, err)
					}
					for _, size := range []int{1, 20} {
						joined, pages := joinPages(t, ctx, database.Pool, reader.actor(), query, size)
						observation, err := json.Marshal(struct {
							Issue   string              `json:"issue"`
							Surface ReferencedBySurface `json:"surface"`
							Size    int                 `json:"size"`
							Whole   []Edge              `json:"whole"`
							Joined  []Edge              `json:"joined"`
							Pages   []ReferencedByPage  `json:"pages"`
							Count   int                 `json:"count"`
						}{issue, surface, size, whole.edges, joined, pages, count})
						if err != nil {
							t.Fatalf("encode the list shapes: %v", err)
						}
						t.Logf("risk list shapes: %s", observation)
					}
				}
			}
			for _, read := range cases {
				t.Run(read.id, func(t *testing.T) {
					node, found, err := Node(ctx, database.Pool, reader.actor(), graphstore.KindRisk, read.id, true)
					if err != nil || !found {
						t.Fatalf("read the single risk: found %t, error %v", found, err)
					}
					other, batched := batch[Target{Kind: graphstore.KindRisk, ID: read.id}]
					if !batched {
						t.Fatalf("the batch omits risk %s", read.id)
					}
					shapes, err := json.Marshal([]model.GraphNode{node, other})
					if err != nil {
						t.Fatalf("encode the single and batched risks: %v", err)
					}
					t.Logf("single and batched risk: %s", shapes)
					if reader.name != referencedByBob.name || !read.check {
						return
					}
					if !reflect.DeepEqual(node, other) {
						t.Errorf("single risk %#v differs from batched risk %#v", node, other)
					}
					var parent *model.NodeParent
					if read.parent != "" {
						parent = &model.NodeParent{Kind: BlockNodeKind, ID: read.parent, Ref: read.ref}
					}
					if (node.Parent == nil) != (parent == nil) || parent != nil &&
						(node.Parent.Kind != parent.Kind || node.Parent.ID != parent.ID || node.Parent.Ref != parent.Ref) {
						t.Errorf("risk parent is %#v, want %#v", node.Parent, parent)
					}
					if (node.ParentVersion == nil) != (read.version == 0) || node.ParentVersion != nil && *node.ParentVersion != read.version {
						t.Errorf("risk parent version is %v, want %d (zero means none)", node.ParentVersion, read.version)
					}
					if (node.IssueKey == nil) != (read.key == "") || node.IssueKey != nil && *node.IssueKey != read.key {
						t.Errorf("risk issue key is %v, want %q (empty means none)", node.IssueKey, read.key)
					}
				})
			}
		})
	}
}

func TestReferencedByPagesReadAnExcerptsBlockWithNoRowByItsDocument(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	for _, key := range []string{"ACME-13", "ACME-14"} {
		s.issue(key, nil, s.at(0))
	}
	var items []referencedByItem
	mentionWithExcerpt := func(document, issue, blockID, excerpt string, minute int) {
		execFixture(t, s.tx, "cite "+issue+" in a document's text, its excerpt cut from block "+blockID, `
			insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at, excerpt_block_id, excerpt_text, excerpt_version)
			values ('artifact', $1, 'issue', $2, 'mentions', $3, $4, $5, 1)`, document, issue, s.at(minute), blockID, excerpt)
	}

	footnoted, _ := s.indexedDocument("", "footnoted-md", s.at(1), "An open note.\n", "A reserved note.\n")
	s.reserveBlock(footnoted, "b2")
	s.indexedBlockLinks(footnoted, 2, s.at(2), "An open note.\n")
	mentionWithExcerpt(footnoted, "ACME-13", "b2", "A reserved note[^1].", 3)

	held, _ := s.indexedDocument("", "held-md", s.at(10), "A note on dispatch://ACME-14.\n", "An open note.\n", "A third note.\n")
	s.indexedBlockLinks(held, 2, s.at(11), "A note on dispatch://ACME-14.\n", "An open note.\n")
	items = append(items, s.reserveBlock(held, "b1"))
	mentionWithExcerpt(held, "ACME-14", "b3", "A third note.", 12)
	s.commit()
	for _, reader := range []referencedByReader{referencedByAlice, referencedByBob} {
		t.Run(reader.name+"/stored excerpt and footnote selection", func(t *testing.T) {
			ctx := context.Background()
			for _, surface := range []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails} {
				for _, issue := range []string{"ACME-13", "ACME-14"} {
					t.Run(string(surface)+"/"+issue, func(t *testing.T) {
						document := footnoted
						if issue == "ACME-14" {
							document = held
						}
						query := referencedByQueryFor(issue, surface, reader)
						whole := referencedByOracle(t, database.Pool, reader.actor(), query)
						if err := SetDocumentMentionExcerpts(ctx, database.Pool, reader.actor(),
							Query{Origins: referencedByOrigins, Direction: "in", Kind: "issue", ID: issue}, whole.edges); err != nil {
							t.Fatalf("read ordinary stored excerpts: %v", err)
						}
						joined, pages := joinPages(t, ctx, database.Pool, reader.actor(), query, 20)
						if err := SetPageMentionExcerpts(ctx, database.Pool, reader.actor(), query, joined); err != nil {
							t.Fatalf("read paged stored excerpts: %v", err)
						}
						wholeFootnotes := oracleFootnoteDocuments(t, database.Pool, reader.actor(), issue, 16)
						pageFootnotes, err := ReferencedByFootnoteDocuments(ctx, database.Pool, reader.actor(), query, 16)
						if err != nil {
							t.Fatalf("read paged footnote documents: %v", err)
						}
						observation, err := json.Marshal(struct {
							Issue          string              `json:"issue"`
							Surface        ReferencedBySurface `json:"surface"`
							Document       string              `json:"document"`
							Whole          []Edge              `json:"whole"`
							Joined         []Edge              `json:"joined"`
							WholeFootnotes []string            `json:"whole_footnotes"`
							PageFootnotes  []string            `json:"page_footnotes"`
						}{issue, surface, document, whole.edges, joined, wholeFootnotes, pageFootnotes})
						if err != nil {
							t.Fatalf("encode the excerpt observation: %v", err)
						}
						t.Logf("stored excerpt shapes: %s", observation)
						if issue == "ACME-13" {
							for _, shape := range []struct {
								name  string
								edges []Edge
							}{{"whole", whole.edges}, {"page", joined}} {
								found := false
								for _, edge := range shape.edges {
									if edge.Node.Kind != "artifact" || edge.Node.ID != footnoted || edge.Kind != "mentions" {
										continue
									}
									found = true
									if reader.name == referencedByAlice.name {
										want := &model.GraphExcerpt{BlockID: "b2", Text: "A reserved note[^1]."}
										if !reflect.DeepEqual(edge.Excerpt, want) {
											t.Errorf("%s excerpt is %#v, want %#v", shape.name, edge.Excerpt, want)
										}
									} else if excerpt := edge.Excerpt; excerpt != nil &&
										(excerpt.BlockID == "b2" || excerpt.Text == "A reserved note[^1].") {
										t.Errorf("%s discloses the stored reserved cut: %#v", shape.name, excerpt)
									}
								}
								if !found {
									t.Errorf("%s omits the readable document mention", shape.name)
								}
							}
							for _, selection := range []struct {
								name      string
								documents []string
							}{{"whole", wholeFootnotes}, {"page", pageFootnotes}} {
								want := []string{}
								if reader.name == referencedByAlice.name {
									want = []string{footnoted}
								}
								if !reflect.DeepEqual(selection.documents, want) {
									t.Errorf("%s footnote documents are %v, want %v", selection.name, selection.documents, want)
								}
							}
						}
						if issue == "ACME-14" {
							if len(wholeFootnotes) != 0 || len(pageFootnotes) != 0 {
								t.Errorf("unfootnoted b3 selects documents: whole %v, page %v", wholeFootnotes, pageFootnotes)
							}
							if reader.name == referencedByAlice.name {
								for _, shape := range []struct {
									name  string
									edges []Edge
								}{{"whole", whole.edges}, {"page", joined}} {
									if len(shape.edges) != 1 {
										t.Errorf("%s holds %s, want the current linking block alone", shape.name, edgeNames(shape.edges))
										continue
									}
									edge := shape.edges[0]
									if edge.Kind != "mentions" || edge.Node.Kind != BlockNodeKind ||
										edge.Node.ID != "ACME/held-md#b1" || edge.Node.BlockID != "b1" ||
										edge.Node.Parent == nil || edge.Node.Parent.Kind != "artifact" || edge.Node.Parent.ID != held {
										t.Errorf("%s holds %#v, want held-md's readable current b1", shape.name, edge.GraphEdge)
									}
								}
							}
						}
						if !reflect.DeepEqual(wholeFootnotes, pageFootnotes) {
							t.Errorf("%s footnote documents differ: whole %v, page %v", issue, wholeFootnotes, pageFootnotes)
						}
						count, err := ReferencedByCount(ctx, database.Pool, reader.actor(), query)
						if err != nil {
							t.Fatalf("count the excerpt case's page rows: %v", err)
						}
						if count != len(joined) {
							t.Errorf("the count is %d; the pages hold %d rows", count, len(joined))
						}
						if issue == "ACME-14" && reader.name == referencedByBob.name {
							if len(whole.edges) != 0 {
								t.Errorf("the ordinary read holds %s, want no row behind the current linking block", edgeNames(whole.edges))
							}
							if len(joined) != 1 {
								t.Errorf("the pages hold %s, want the readable document mention alone", edgeNames(joined))
							} else {
								edge := joined[0]
								if edge.Kind != "mentions" || edge.Direction != "in" || edge.Node.Kind != "artifact" ||
									edge.Node.ID != held || edge.Node.Ref != "dispatch://ACME/artifact/held-md" {
									t.Errorf("the page's row is %#v, want the readable held-md mention", edge.GraphEdge)
								}
								want := &model.GraphExcerpt{BlockID: "b3", Text: "A third note."}
								if !reflect.DeepEqual(edge.Excerpt, want) {
									t.Errorf("the page's excerpt is %#v, want %#v", edge.Excerpt, want)
								}
							}
							if len(pages) != 1 {
								t.Errorf("the one-row list takes %d pages, want one", len(pages))
							} else {
								page := pages[0]
								if page.More {
									t.Errorf("the complete one-row page says more rows follow: %#v", page)
								}
								want := []ReferencedBySource{{Key: "dispatch://ACME/artifact/held-md", Nodes: 1}}
								if !reflect.DeepEqual(page.Sources, want) {
									t.Errorf("the page's sources are %#v, want %#v", page.Sources, want)
								}
							}
						} else {
							requireJoinedPages(t, joined, pages, 20, whole)
						}
					})
				}
			}
		})
	}

	requirePartsAnswerR3(t, partsSeed{database: database, items: items, cases: []partsCase{
		{"a footnoted excerpt cut from a removed block reserved for alice", "ACME-13"},
		{"a mention held behind a reserved block, its excerpt cut from a removed block", "ACME-14"},
	}})
}
