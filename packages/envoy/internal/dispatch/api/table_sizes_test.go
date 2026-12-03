package api

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/blocktexttest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// sizingProject is the project the documents of the sizing fixture belong to.
const sizingProject = "SIZE"

// R1's sizes of document_blocks a block, block_refs a link and document_search a document, on a
// fixture of production's shape: the rule tests beside it (block_rules_test.go,
// document_search_rule_test.go) hold one document each, which would charge a whole table's pages
// and index pages to it. 300 project documents, written through the API with the markdown of the
// block-text fixture (blocktexttest.SizingDocument), 180 in 7 versions and 120 in 8, each version
// with dispatch:// links to blocks of other fixture documents, chosen in a fixed order, at
// production's rate of links a block. The fixture's indexed versions a document, blocks a document
// and links a block must each be within 5 % of production's on 2026-12-01T23:38:50Z
// (blocktexttest.Production*), and each table's bytes a row and an item are recorded through
// storetest.TableSizes. The restore storetest.Restore makes of the database holds the same counts.
func TestTheBlockLinkAndSearchTablesAreSizedOnProductionsShape(t *testing.T) {
	t.Parallel()
	handler, database := blockIndexHandler(t)
	createReferenceAPIProject(t, handler, sizingProject)
	sizes := storetest.TableSizes(t, storetest.FixtureBlocksLinksSearch)
	const documents = 300

	type sizingDocument struct {
		id, slug string
		// blocks are the ids of the blocks of its first version, in document order.
		blocks []string
	}
	written := make([]sizingDocument, documents)
	// link is the link of a slot of document: a block of the document slot+1 places before it,
	// round the fixture, from that document's first version; none while that document is unwritten.
	link := func(document int) func(slot int) string {
		return func(slot int) string {
			target := written[((document-1-slot)%documents+documents)%documents]
			if target.id == "" {
				return ""
			}
			return "dispatch://" + sizingProject + "/artifact/" + target.slug + "#b-" + target.blocks[(13*slot+document)%len(target.blocks)]
		}
	}
	started := time.Now()
	for version := 1; version <= 8; version++ {
		for document := range documents {
			if version > blocktexttest.SizingVersions(document, documents) {
				continue
			}
			name := fmt.Sprintf("Sizing %03d", document)
			markdown := blocktexttest.SizingDocument(document, version, link(document))
			if version == 1 {
				artifact := createProjectDocument(t, handler, sizingProject, name, markdown)
				written[document] = sizingDocument{id: artifact.ID, slug: artifact.Slug, blocks: blocksInOrder(t, handler, artifact.ID)}
				continue
			}
			response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/"+sizingProject+"/artifacts", map[string]any{
				"name": name, "content": markdown, "precondition": uploadBase(t, handler, written[document].id),
			}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("write version %d of document %d: status=%d body=%s", version, document, response.Code, response.Body.String())
			}
		}
	}
	var databaseBytes int64
	if err := database.Pool.QueryRow(context.Background(), `select pg_database_size(current_database())`).Scan(&databaseBytes); err != nil {
		t.Fatalf("read the fixture database's size: %v", err)
	}
	t.Logf("the sizing fixture's %d documents took %s to write, into a database of %d bytes", documents, time.Since(started).Round(time.Millisecond), databaseBytes)

	shape := readSizingShape(t, database)
	if shape.documents != documents || shape.searchRows != documents {
		t.Fatalf("the fixture holds %d documents and %d document_search rows, want %d of each", shape.documents, shape.searchRows, documents)
	}
	for _, measure := range []struct {
		what      string
		got, want float64
	}{
		{"indexed versions a document", float64(shape.versions) / documents, blocktexttest.ProductionVersionsPerDocument},
		{"blocks a document", float64(shape.blocks) / documents, blocktexttest.ProductionBlocksPerDocument},
		{"links a block", float64(shape.links) / float64(shape.blocks), blocktexttest.ProductionLinksPerBlock},
	} {
		t.Logf("the fixture holds %.3f %s, production %.3f", measure.got, measure.what, measure.want)
		if math.Abs(measure.got-measure.want) > 0.05*measure.want {
			t.Errorf("the fixture holds %.3f %s, want within 5 %% of production's %.3f", measure.got, measure.what, measure.want)
		}
	}
	for _, size := range []struct {
		table, item string
		items       int64
	}{
		{"document_blocks", storetest.ItemRow, shape.blocks},
		{"document_blocks", storetest.ItemBlock, shape.blocks},
		{"block_refs", storetest.ItemRow, shape.links},
		{"block_refs", storetest.ItemLink, shape.links},
		{"document_search", storetest.ItemRow, shape.searchRows},
		{"document_search", storetest.ItemDocument, shape.documents},
	} {
		sizes.Measure(database, size.table, size.item, size.items)
	}

	restored := storetest.Restore(t, database)
	if again := readSizingShape(t, restored); again != shape {
		t.Fatalf("the restore holds %+v, want the source's %+v", again, shape)
	}
	logTableSizes(t, restored, storetest.FixtureBlocksLinksSearch+"-restored", []tableSizeItem{
		{"document_blocks", storetest.ItemBlock}, {"block_refs", storetest.ItemLink}, {"document_search", storetest.ItemDocument},
	})
}

// sizingShape is what the sizing fixture is held to production by, and the items its sizes are
// divided by.
type sizingShape struct {
	documents, versions, blocks, links, searchRows int64
}

// readSizingShape counts the documents, the indexed versions, the document_blocks rows, the
// block_refs rows and the document_search rows database holds.
func readSizingShape(t *testing.T, database *store.Store) sizingShape {
	t.Helper()
	var shape sizingShape
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from artifacts where kind = 'doc'), (select count(*) from document_indexed_versions),
		       (select count(*) from document_blocks), (select count(*) from block_refs), (select count(*) from document_search)
	`).Scan(&shape.documents, &shape.versions, &shape.blocks, &shape.links, &shape.searchRows); err != nil {
		t.Fatalf("read the sizing fixture's shape: %v", err)
	}
	return shape
}

// blocksInOrder is the id of each block GET …/blocks lists for the document, in document order.
func blocksInOrder(t *testing.T, handler http.Handler, artifactID string) []string {
	t.Helper()
	var ids []string
	for _, block := range decodeBody[[]model.ArtifactBlock](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/blocks", nil, "alice")) {
		ids = append(ids, block.ID)
	}
	if len(ids) == 0 {
		t.Fatalf("GET …/blocks lists no block of %s", artifactID)
	}
	return ids
}
