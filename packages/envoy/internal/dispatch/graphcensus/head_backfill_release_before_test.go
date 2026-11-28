package graphcensus

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The seed of TestTheHeadProjectionBackfillReadsZero (c-head-projection): an issue of the release
// before, written by hand-typed SQL in the shape that release stores it (91c7171661, the baseline
// the pull request's BASELINE_SHA names), not through this head's writer. No statement sets
// dispatch.head_rows, and none writes a row of issue_head_nodes or issue_head_marks.
//
// What the release before stores, and so what each statement writes:
//   - the issue's row, with no node_kind and no node_address, which that release has no column
//     for, and its node as its create states it: the node row and its base attributes,
//     visibility, state and project, each a value tuple at the node's own time and writer;
//   - the document's row, again with no node columns, and its node as its upload states it, with
//     no part_of to the issue, which that release never states (graphstore.ArtifactPartOf is this
//     head's);
//   - each block as its block index states it: the document_blocks row, and the node, its base
//     attributes, its in_document of the document, dated the row's created_at, and its part_of of
//     the block that holds it or of the document; no text and no rank, which that release keeps in
//     the document's versions and never states as tuples;
//   - the comment as its create states it: the node, its base attributes, its anchored_to of the
//     document and its authored_by of its author's person node, written first, then its row,
//     anchored to the document and naming its node;
//   - the result as that release records it: a check_results row and no node, since result nodes
//     are this head's.
//
// Every node and tuple stands at cause 0, as a writer with no event leaves it. This head's
// backfill (Backfill) then does what an upgrade does: its passes state the document's part_of of
// its issue (backfillObjectNodes) and the result's node (backfillResults) before its head pass
// (backfillIssueHeadNodes) fills the head rows of each issue's tree.

// releaseBeforeAuthor is the writer of every row the seed writes, as the rows hold it.
const releaseBeforeAuthor = `{"kind":"user","id":"alice"}`

// releaseBeforeNode writes a node as the release before's writer leaves one it made: the row,
// project-visible and live, with no attribute and cause 0, and its base attributes, visibility,
// state and project where it has one, each a value tuple at the node's time and writer, in that
// order. A node already there is left as it stands and states nothing, as that writer's insert
// leaves a node another write made ($1 kind, $2 id, $3 supertag, $4 made_at, $5 project or null).
var releaseBeforeNode = `
	with made as (
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key, parties)
		values ($1, $2, $3, '` + graphstore.VisibilityProject + `', '` + graphstore.StateLive + `', '{}', $4, '` + releaseBeforeAuthor + `', 0, $5, null)
		on conflict (kind, id) do nothing
		returning kind, id, made_at, made_by, project_key
	)
	insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
	select made.kind, made.id, base.kind, '` + graphstore.KindValue + `', base.value, made.made_at, made.made_by, 0, null, true
	from made cross join lateral (values
		(0, '` + graphstore.AttributeVisibility + `', '` + graphstore.VisibilityProject + `'),
		(1, '` + graphstore.AttributeState + `', '` + graphstore.StateLive + `'),
		(2, '` + graphstore.AttributeProject + `', made.project_key)
	) as base (ordinal, kind, value)
	where base.value is not null
	order by base.ordinal`

// releaseBeforeFact appends one asserted tuple as the release before's writer appends a fact of a
// node, at its time and writer and cause 0 ($1 from_kind, $2 from_id, $3 kind, $4 to_kind,
// $5 to_id, $6 at).
const releaseBeforeFact = `
	insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
	values ($1, $2, $3, $4, $5, $6, '` + releaseBeforeAuthor + `', 0, null, true)`

// releaseBeforeBlock is a block of a document as the release before's block index stores it.
type releaseBeforeBlock struct {
	id, blockType, text, parent string
}

// releaseBeforeBlocks are the two blocks of the seeded document, the check under the heading.
var releaseBeforeBlocks = []releaseBeforeBlock{
	{id: "h", blockType: "heading", text: "# Heading"},
	{id: "c1", blockType: "check", text: ":::check{#c1}\nA check\n:::", parent: "h"},
}

// seedReleaseBeforeIssueBySQL writes issue key, numbered number, of project HBF (seedHeadProject),
// as the release before stores it (above), and answers every node of the issue's tree once this
// head's backfill has run, each as `<kind> <address>`: the issue, its document, the document's two
// blocks, the comment anchored to it and the result recorded against its check.
func seedReleaseBeforeIssueBySQL(t *testing.T, ctx context.Context, database *store.Store, number int, key string) []string {
	t.Helper()
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC).Add(time.Duration(number) * time.Hour)
	var document, comment, result string
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		step := func(what, sql string, args ...any) error {
			if _, err := tx.Exec(ctx, sql, args...); err != nil {
				return &seedError{what: what, err: err}
			}
			return nil
		}
		if err := step("the issue's row", `
			insert into issues (key, project_key, number, title, created_by, rank, created_at)
			values ($1, 'HBF', $2, 'An issue of the release before', '`+releaseBeforeAuthor+`', 'U', $3)`, key, number, at); err != nil {
			return err
		}
		if err := step("the issue's node", releaseBeforeNode, graphstore.KindIssue, key, graphstore.SupertagIssue, at, "HBF"); err != nil {
			return err
		}
		var documentID string
		if err := tx.QueryRow(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by, created_at)
			values ($1, 'HBF', 'spec-md', 'spec.md', 'doc', '`+releaseBeforeAuthor+`', $2)
			returning id::text, ref_key`, key, at).Scan(&documentID, &document); err != nil {
			return &seedError{what: "the document's row", err: err}
		}
		if err := step("the document's node", releaseBeforeNode, graphstore.KindArtifact, document, graphstore.SupertagDocument, at, "HBF"); err != nil {
			return err
		}
		for _, block := range releaseBeforeBlocks {
			address := document + "#" + block.id
			if err := step("the document_blocks row of "+block.id, `
				insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, created_at)
				values ($1::uuid, $2, $3, $4, encode(sha256(convert_to($5::text, 'UTF8')), 'hex'), $5, 1, $6, $6)`,
				documentID, block.id, address, block.blockType, block.text, at); err != nil {
				return err
			}
			if err := step("the node of "+block.id, releaseBeforeNode, refs.BlockNodeKind, address, refs.BlockSupertag, at, "HBF"); err != nil {
				return err
			}
			if err := step("the in_document of "+block.id, releaseBeforeFact,
				refs.BlockNodeKind, address, refs.TupleInDocument, graphstore.KindArtifact, document, at); err != nil {
				return err
			}
			parentKind, parent := graphstore.KindArtifact, document
			if block.parent != "" {
				parentKind, parent = refs.BlockNodeKind, document+"#"+block.parent
			}
			if err := step("the part_of of "+block.id, releaseBeforeFact,
				refs.BlockNodeKind, address, graphstore.TuplePartOf, parentKind, parent, at); err != nil {
				return err
			}
		}
		if err := tx.QueryRow(ctx, `select gen_random_uuid()::text`).Scan(&comment); err != nil {
			return &seedError{what: "the comment's id", err: err}
		}
		if err := step("the comment's node", releaseBeforeNode, graphstore.KindComment, comment, graphstore.KindComment, at, "HBF"); err != nil {
			return err
		}
		if err := step("the comment's anchored_to", releaseBeforeFact,
			graphstore.KindComment, comment, graphstore.TupleAnchoredTo, graphstore.KindArtifact, document, at); err != nil {
			return err
		}
		if err := step("the author's person node", releaseBeforeNode, graphstore.KindPerson, "alice", graphstore.KindPerson, at, nil); err != nil {
			return err
		}
		if err := step("the comment's authored_by", releaseBeforeFact,
			graphstore.KindComment, comment, graphstore.TupleAuthoredBy, graphstore.KindPerson, "alice", at); err != nil {
			return err
		}
		if err := step("the comment's row", `
			insert into comments (id, issue_key, author, body, anchor, created_at, node_kind, node_address)
			values ($1::uuid, $2, '`+releaseBeforeAuthor+`', 'a word', jsonb_build_object('artifact_id', $3::text, 'quote', 'Heading'), $4, $5, $1)`,
			comment, key, documentID, at, graphstore.KindComment); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `
			insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
				check_sha256, role, commit_sha, verdict, failed, actor, created_at)
			values ($1, $1, $2::uuid, 'c1', 1, encode(sha256(convert_to($3::text, 'UTF8')), 'hex'), 'implementer',
				'1111111111111111111111111111111111111111', 'pass', 0, '`+releaseBeforeAuthor+`', $4)
			returning id::text`, key, documentID, releaseBeforeBlocks[1].text, at).Scan(&result)
	}); err != nil {
		t.Fatalf("write %s as the release before stores it: %v", key, err)
	}
	tree := []string{
		graphstore.KindIssue + " " + key,
		graphstore.KindArtifact + " " + document,
		graphstore.KindComment + " " + comment,
		graphstore.KindResult + " " + result,
	}
	for _, block := range releaseBeforeBlocks {
		tree = append(tree, refs.BlockNodeKind+" "+document+"#"+block.id)
	}
	slices.Sort(tree)
	return tree
}

// seedError names the statement of the seed that failed.
type seedError struct {
	what string
	err  error
}

func (e *seedError) Error() string { return "write " + e.what + ": " + e.err.Error() }

func (e *seedError) Unwrap() error { return e.err }

// requireHeadTrees fails for each issue of trees whose rows of issue_head_nodes are not one for each
// node of its tree, as trees answers them by issue, printing `the backfill wrote the head rows of
// <key> for <nodes>, want one for each node of its tree: <nodes>`: a backfill that filled an issue
// from a tree its earlier passes did not complete - the document not hung under its issue, the
// result with no node - writes fewer rows, which the census kind issue_head_node, comparing the
// rows with the tree as the store holds it, reads as no difference.
func requireHeadTrees(t *testing.T, ctx context.Context, database *store.Store, trees map[string][]string) {
	t.Helper()
	for _, key := range slices.Sorted(maps.Keys(trees)) {
		var held []string
		if err := database.Pool.QueryRow(ctx, `
			select coalesce(array_agg(node_kind || ' ' || node_address order by node_kind || ' ' || node_address), '{}')
			from issue_head_nodes where issue_key = $1`, key).Scan(&held); err != nil {
			t.Fatalf("read the head rows of %s: %v", key, err)
		}
		slices.Sort(held)
		if !slices.Equal(held, trees[key]) {
			t.Errorf("the backfill wrote the head rows of %s for %s, want one for each node of its tree: %s",
				key, strings.Join(held, ", "), strings.Join(trees[key], ", "))
			continue
		}
		t.Logf("the head rows of %s are one for each node of its tree: %s", key, strings.Join(held, ", "))
	}
}
