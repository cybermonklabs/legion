package refs

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

const (
	blockRowsPerLink    = 2
	readsOfTheOwnNodes  = 4
	linksIntoEachTarget = 40
)

func TestTheInStatementReadsAnOwnBlockOnlyWhereALinkEndsAtIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	issue := seedManyBlocksAndFewLinks(t, database.Pool)
	recorder := &statementRecorder{Queryer: database.Pool}
	references, err := Closure(ctx, recorder, model.ServerReader, issue.key, text.Origins{})
	if err != nil {
		t.Fatalf("read the references of %s: %v", issue.key, err)
	}
	if len(references.LinkedFrom) != issue.links {
		t.Fatalf("the references of %s list %d nodes that link into it, want its %d linking nodes", issue.key, len(references.LinkedFrom), issue.links)
	}
	if len(recorder.statements) < 2 || recorder.statements[1].sql != ClosureTag+linksInQuery() {
		t.Fatalf("Closure sent %d statements, and not the in statement second", len(recorder.statements))
	}
	in := explaintest.Statement{SQL: recorder.statements[1].sql, Args: recorder.statements[1].args}
	blockTables := []string{"document_blocks"}
	for _, item := range itemKinds {
		tables, err := item.tables()
		if err != nil {
			t.Fatal(err)
		}
		blockTables = append(blockTables, tables.blocks)
	}
	for _, mode := range explaintest.PlanCacheModes {
		var blockRows, ownNodeRows float64
		var blockReads, ownNodeReads []string
		for _, node := range explaintest.Nodes(t, explaintest.ExplainBuffered(t, ctx, database.Pool, in, mode, "json")) {
			rows := (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck) * node.Loops
			read := fmt.Sprintf("  %s, %.0f loops, %.0f rows", node.String(), node.Loops, rows)
			switch {
			case slices.Contains(blockTables, node.Relation):
				blockRows += rows
				blockReads = append(blockReads, read)
			case node.CTE == "targets":
				ownNodeRows += rows
				ownNodeReads = append(ownNodeReads, read)
			}
		}
		t.Logf("under %s, the in statement reads %.0f rows of the block tables for %d links and %.0f rows of its %d own nodes that are no block",
			mode, blockRows, issue.links, ownNodeRows, issue.ownNodes)
		if blockRows > float64(blockRowsPerLink*issue.links) {
			t.Errorf("under %s, the in statement reads %.0f rows of the block tables for %d links into an issue of %d blocks, more than %d a link:\n%s",
				mode, blockRows, issue.links, issue.ownBlocks, blockRowsPerLink, strings.Join(blockReads, "\n"))
		}
		if ownNodeRows > float64(readsOfTheOwnNodes*issue.ownNodes) {
			t.Errorf("under %s, the in statement reads %.0f rows of targets, more than %d reads of the issue's %d own nodes that are no block:\n%s",
				mode, ownNodeRows, readsOfTheOwnNodes, issue.ownNodes, strings.Join(ownNodeReads, "\n"))
		}
	}
}

type manyBlocksAndFewLinks struct {
	key                        string
	links, ownNodes, ownBlocks int
}

func seedManyBlocksAndFewLinks(t *testing.T, pool *store.Pool) manyBlocksAndFewLinks {
	t.Helper()
	at := time.Date(2026, 12, 27, 18, 0, 0, 0, time.UTC)
	random := rand.New(rand.NewPCG(3570, 503))
	rows := map[string][][]any{}
	add := func(table string, values ...any) { rows[table] = append(rows[table], values) }
	issue := manyBlocksAndFewLinks{key: "CORE-1", ownNodes: 1}
	add("projects", "CORE", "CORE project", "alice")
	add("projects", "OPS", "OPS project", "alice")
	add("issues", issue.key, "CORE", 1, "The issue", edgesFixtureActor, "CORE00000001", nil)
	for number := 1; number <= 100; number++ {
		add("issues", "OPS-"+strconv.Itoa(number), "OPS", number, "Other issue "+strconv.Itoa(number), edgesFixtureActor, fmt.Sprintf("OPS%08d", number), nil)
	}
	ownBlocks := map[string][]string{}
	hold := func(kind, node string) {
		ownBlocks[kind] = append(ownBlocks[kind], node)
		issue.ownBlocks++
	}

	type linkingDocument struct{ id, refKey string }
	var linkingDocuments []linkingDocument
	for index := range 160 {
		own := index < 60
		owner, project := issue.key, "CORE"
		if !own {
			owner, project = "OPS-"+strconv.Itoa(index%100+1), "OPS"
		}
		id, slug := seededUUID(random).String(), "document-"+strconv.Itoa(index)
		refKey := owner + "/" + slug
		add("artifacts", id, owner, project, slug, "Document "+strconv.Itoa(index), "doc", edgesFixtureActor, refKey)
		add("artifact_versions", id, 1, fixtureAuthors)
		for block := 1; block <= 50; block++ {
			blockID := "b" + strconv.Itoa(block)
			node := refKey + "#" + blockID
			add("document_blocks", id, blockID, node, "paragraph", "sha", "words", 1, at)
			if own {
				hold(BlockNodeKind, node)
			}
		}
		if own {
			issue.ownNodes++
		} else {
			linkingDocuments = append(linkingDocuments, linkingDocument{id, refKey})
		}
	}

	var linkingComments []string
	for _, item := range []struct {
		kind         ItemKind
		count, parts int
	}{{ItemComment, 2000, 3}, {ItemMessage, 300, 2}, {ItemAsk, 300, 3}} {
		tables, err := item.kind.tables()
		if err != nil {
			t.Fatal(err)
		}
		for index := range item.count * 11 {
			own := index < item.count
			owner := issue.key
			if !own {
				owner = "OPS-" + strconv.Itoa(index%100+1)
			}
			id := seededUUID(random).String()
			add(tables.items, id, owner, edgesFixtureActor, "Item "+strconv.Itoa(index))
			for position := range item.parts {
				blockID, part := "b"+strconv.Itoa(position+1), "paragraph"
				if item.kind == ItemAsk {
					part = AskOptionPart
					if position == 0 {
						part = AskQuestionPart
					}
				}
				add(tables.blocks, fixtureItemBlockRow(item.kind, id, blockID, position, part, "words", at)...)
				if own {
					hold(item.kind.BlockKind(), itemBlockNodeID(item.kind, id, blockID))
				}
			}
			switch {
			case own:
				issue.ownNodes++
			case item.kind == ItemComment:
				linkingComments = append(linkingComments, id)
			}
		}
	}

	for _, kind := range []string{BlockNodeKind, ItemComment.BlockKind(), ItemMessage.BlockKind(), ItemAsk.BlockKind()} {
		targets := ownBlocks[kind]
		for range linksIntoEachTarget {
			comment := linkingComments[issue.links]
			add("comment_block_refs", comment, "b1", itemBlockNodeID(ItemComment, comment, "b1"), kind, targets[issue.links*7919%len(targets)], "mentions")
			issue.links++
		}
	}
	for index, document := range linkingDocuments[:linksIntoEachTarget] {
		targets := ownBlocks[BlockNodeKind]
		add("block_refs", document.id, "b1", document.refKey+"#b1", BlockNodeKind, targets[index*7919%len(targets)], "mentions", 1, nil)
		issue.links++
	}

	var tables []copyTable
	for _, table := range oneHopTables {
		if _, written := rows[table.name]; written {
			tables = append(tables, table)
		}
	}
	loadFixture(t, pool, tables, rows)
	return issue
}
