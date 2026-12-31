package refs

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func TestADerivedIndexMatchesTheWholeIndexOverTheCorpus(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob("../pmdoc/testdata/corpus/*.md")
	if err != nil || len(paths) == 0 {
		t.Fatalf("corpus: %d shapes, %v", len(paths), err)
	}
	database := parentDatabase(t)
	for at, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			tree, err := pmdoc.Parse(string(body))
			if err != nil {
				t.Fatal(err)
			}
			pmdoc.EnsureBlockIDs(tree)
			first := renderTypedTree(t, tree)
			d := newParentDocument(t, database, fmt.Sprintf("C%d", at), "corpus-md")
			writer := model.Actor{Kind: "user", ID: "alice"}
			record := d.writeVersion(t, 1, first.markdown, writer)
			indexWhole(t, database, d, 1, first, record)
			paragraph, err := pmdoc.Parse("A corpus change cites dispatch://CORE-2.")
			if err != nil {
				t.Fatal(err)
			}
			pmdoc.EnsureBlockIDs(paragraph)
			tree.Children = append(paragraph.Children, tree.Children...)
			next := renderTypedTree(t, tree)
			record = d.writeVersion(t, 2, next.markdown, writer)
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(t.Context()) }()
			got := storedCorpusIndex(t, tx, d, next, record, true)
			want := storedCorpusIndex(t, tx, d, next, record, false)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("stored index differs:\nderived %v\nwhole %v", got, want)
			}
		})
	}
	t.Logf("corpus_shapes=%d", len(paths))
}

func storedCorpusIndex(t *testing.T, tx pgx.Tx, d parentDocument, version typedVersion, record versionRecord, derive bool) map[string][]string {
	t.Helper()
	branch, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = branch.Rollback(t.Context()) }()
	var index BlockIndex
	if derive {
		index, err = DeriveBlockIndex(t.Context(), branch, d.artifact, version.markdown, version.blocks, BlockIndex{})
	} else {
		index, err = ReadBlockIndex(t.Context(), branch, d.artifact)
	}
	if err != nil {
		t.Fatal(err)
	}
	stored, err := ReadIndexedVersion(t.Context(), branch, d.artifact, 2)
	if err != nil {
		t.Fatal(err)
	}
	version.located = NewReader(t.Context(), branch, record.writer, "artifact", d.artifact, testOrigins).Mentions(version.markdown)
	facts, err := DecisionFacts(t.Context(), branch, d.artifact, stored, version.blocks, version.tree, version.pointers, writerSources(branch, d.artifact, record.writer))
	if err != nil {
		t.Fatal(err)
	}
	var now time.Time
	if err := branch.QueryRow(t.Context(), `select now()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanBlocks(t.Context(), branch, versions.HeadForm, index, BlockIndexMarkingRule, now, VersionBlocks{
		ArtifactID: d.artifact, Record: stored, Number: 2, At: record.at,
		Markdown: version.markdown, Blocks: version.blocks, Located: version.located,
		Pointers: version.pointers, Typed: facts, Origins: testOrigins,
	})
	if err != nil || !plan.Won() {
		t.Fatalf("plan corpus version: won %t, %v", plan.Won(), err)
	}
	if err := plan.KeepRespelled(t.Context(), branch); err != nil {
		t.Fatal(err)
	}
	if err := store.RunWrite(t.Context(), branch, func(batch *store.WriteBatch) error {
		plan.Queue(batch)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := graphstore.Caused(t.Context(), branch, plan.Stated(), record.event); err != nil {
		t.Fatal(err)
	}
	queries := map[string]string{
		"blocks": `select to_jsonb(b)::text from document_blocks b where artifact_id = $1 order by block_id`,
		"texts":  `select to_jsonb(b)::text from document_block_history b where artifact_id = $1 order by block_id, version`,
		"links":  `select to_jsonb(b)::text from block_refs b where artifact_id = $1 order by block_id, kind, to_kind, to_id`,
		"nodes":  `select to_jsonb(n)::text from graph_nodes n where n.kind = 'block' and starts_with(n.id, $2 || '#') order by n.id`,
		"tuples": `select (to_jsonb(t) - 'seq')::text from graph_tuples t where t.from_kind = 'block' and starts_with(t.from_id, $2 || '#') order by t.seq`,
		"stand":  `select to_jsonb(b)::text from document_block_versions b where artifact_id = $1`,
	}
	found := make(map[string][]string, len(queries))
	for name, query := range queries {
		args := []any{d.artifact}
		if name == "nodes" || name == "tuples" {
			query = `with document as (select $1::uuid) ` + query
			args = append(args, d.refKey)
		}
		rows, err := branch.Query(t.Context(), query, args...)
		if err != nil {
			t.Fatalf("read stored %s: %v", name, err)
		}
		found[name], err = pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("collect stored %s: %v", name, err)
		}
	}
	for name, value := range map[string]any{"mentions": version.located, "pointers": version.pointers, "stated": plan.Stated()} {
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		found[name] = []string{string(encoded)}
	}
	return found
}
