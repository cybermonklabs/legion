package refs

import (
	"cmp"
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type typedVersion struct {
	markdown string
	tree     *pmdoc.Node
	blocks   []pmdoc.BlockOffset
	located  []text.Located
	pointers []Pointer
}

func renderTypedVersion(t *testing.T, markdown string) typedVersion {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse the version: %v", err)
	}
	pmdoc.EnsureBlockIDs(tree)
	return renderTypedTree(t, tree)
}

func renderTypedTree(t *testing.T, tree *pmdoc.Node) typedVersion {
	t.Helper()
	rendered, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		t.Fatalf("render the version: %v", err)
	}
	version := typedVersion{markdown: rendered, tree: tree, located: text.ExtractAt(rendered, testOrigins)}
	for _, offset := range offsets {
		version.blocks = append(version.blocks, pmdoc.BlockOffset{ID: offset.ID, Type: offset.Type, From: offset.From, To: offset.To})
	}
	for _, pointer := range pmdoc.BlockPointers(tree) {
		version.pointers = append(version.pointers, Pointer{Block: pointer.Block, BlockType: pointer.BlockType, Kind: graphstore.SchemaLink(pointer.Attribute), Target: pointer.Target, Targets: pointer.Targets})
	}
	return version
}

func versionFacts(ctx context.Context, tx pgx.Tx, artifact string, number int, version typedVersion, sources TypedSources) (TypedFacts, error) {
	record, err := ReadIndexedVersion(ctx, tx, artifact, number)
	if err != nil {
		return TypedFacts{}, err
	}
	return DecisionFacts(ctx, tx, artifact, record, version.blocks, version.tree, version.pointers, sources)
}

func indexTypedAlone(ctx context.Context, tx pgx.Tx, artifact string, number int, at time.Time, facts TypedFacts) (graphstore.Uncaused, error) {
	index, err := ReadTypedIndex(ctx, tx, artifact)
	if err != nil {
		return graphstore.Uncaused{}, err
	}
	plan, err := PlanDecisionNodes(ctx, tx, index, artifact, number, at, facts, graphstore.Uncaused{})
	if err != nil {
		return graphstore.Uncaused{}, err
	}
	if err := store.RunWrite(ctx, tx, plan.Queue); err != nil {
		return graphstore.Uncaused{}, err
	}
	return plan.Stated(), nil
}

type typedRow struct {
	block, kind, toKind, toID, node, xmin string
}

func typedRows(t *testing.T, q store.Queryer, artifactID string) []typedRow {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select block_id, kind, to_kind, to_id, coalesce(node_kind, '') || ':' || coalesce(node_address, ''), xmin::text
		from block_refs where artifact_id = $1 and kind = any($2)
		order by block_id, kind, to_kind, to_id
	`, artifactID, typedKinds)
	if err != nil {
		t.Fatalf("read the typed rows: %v", err)
	}
	defer rows.Close()
	var found []typedRow
	for rows.Next() {
		var row typedRow
		if err := rows.Scan(&row.block, &row.kind, &row.toKind, &row.toID, &row.node, &row.xmin); err != nil {
			t.Fatalf("scan a typed row: %v", err)
		}
		found = append(found, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the typed rows: %v", err)
	}
	return found
}

func mentionRows(t *testing.T, q store.Queryer, artifactID string) int {
	t.Helper()
	var count int
	if err := q.QueryRow(context.Background(), `select count(*) from block_refs where artifact_id = $1 and kind = 'mentions'`, artifactID).Scan(&count); err != nil {
		t.Fatalf("count the mention rows: %v", err)
	}
	return count
}

func answeredAsk(t *testing.T, d parentDocument, blockID string, at time.Time) string {
	t.Helper()
	const id = "7c2a1e40-0a1b-4c3d-8e9f-a0b1c2d3e4f5"
	if _, err := d.database.Pool.Exec(context.Background(), `
		insert into asks (id, issue_key, author, question, block_artifact_id, block_id, created_at, state, answer)
		values ($1::uuid, $2, '{"kind":"user","id":"alice"}', 'Which transport?', $3, $4, $5, 'answered',
		        jsonb_build_object('user', 'bob', 'selected', '[]'::jsonb, 'at', $5::timestamptz))
	`, id, d.issue, d.artifact, blockID, at); err != nil {
		t.Fatalf("insert the answered ask: %v", err)
	}
	return id
}

func writerSources(tx pgx.Tx, artifactID string, author model.Actor) TypedSources {
	ctx := context.Background()
	return TypedSources{
		Authors: func(ids []string) (map[string]model.Actor, error) {
			authors := make(map[string]model.Actor, len(ids))
			for _, id := range ids {
				authors[id] = author
			}
			return authors, nil
		},
		Shown: func(ids []string) (map[string]ShownAsk, error) {
			rows, err := tx.Query(ctx, `
				select k.block_id, k.id::text, k.node_kind is not null,
				       coalesce((select t.to_id = $3 from graph_tuples t
				                 where t.from_kind = $4 and t.from_id = k.id::text and t.kind = $5
				                 order by t.seq desc limit 1), false)
				from asks k where k.block_artifact_id = $1 and k.block_id = any($2)
			`, artifactID, ids, "answered", graphstore.KindAsk, graphstore.TupleAnswerState)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			shown := map[string]ShownAsk{}
			for rows.Next() {
				var block string
				var ask ShownAsk
				if err := rows.Scan(&block, &ask.ID, &ask.Named, &ask.Answered); err != nil {
					return nil, err
				}
				shown[block] = ask
			}
			return shown, rows.Err()
		},
	}
}

func pairKeys(pairs []blockPair) []string {
	keys := make([]string, 0, len(pairs))
	for _, pair := range pairs {
		keys = append(keys, fmt.Sprintf("%s %s -> %s %s on %s:%s", pair.blockID, pair.kind, pair.target.Kind, pair.target.ID, pair.nodeKind, pair.nodeAddress))
	}
	slices.SortFunc(keys, cmp.Compare[string])
	return keys
}

func TestTheReconcilerMovesNoRowTheTypedPassWrote(t *testing.T) {
	t.Parallel()
	database := parentDatabase(t)
	ctx := context.Background()
	document := newParentDocument(t, database, "REC", "decisions-md")
	alice := model.Actor{Kind: "user", ID: "alice"}

	first := renderTypedVersion(t, ":::requirement{#r1}\nA requirement.\n:::\n\nSee dispatch://"+document.issue+".\n")
	firstRecord := document.writeVersion(t, 1, first.markdown, alice)
	commitIndex(t, database.Pool, func(tx pgx.Tx) (graphstore.Uncaused, error) {
		facts, err := versionFacts(ctx, tx, document.artifact, 1, first, writerSources(tx, document.artifact, alice))
		if err != nil {
			return graphstore.Uncaused{}, err
		}
		_, _, write, err := IndexBlocks(ctx, tx, versions.HeadForm, document.artifact, 1, firstRecord.at, first.markdown, first.blocks, first.located, first.pointers, text.Origins{}, facts)
		return write, err
	}, firstRecord.event)
	if got := mentionRows(t, database.Pool, document.artifact); got != 1 {
		t.Fatalf("version 1 left %d mention rows, want its one", got)
	}

	ask := answeredAsk(t, document, "a1", firstRecord.at)
	spec := "dispatch://" + document.issue + "/artifact/decisions-md#b-r1"
	specRef, _ := text.ParseRef(spec, text.Origins{})
	specTarget, _ := TargetOf(specRef)
	second := renderTypedVersion(t, ":::requirement{#r1}\nA requirement.\n:::\n\n"+
		"::::decision{#d1 shaped=\""+spec+"\" from_ask=\"dispatch://"+document.issue+"/ask/"+ask+"\" uncertainty=\"low\"}\nWe chose REST.\n\n"+
		":::reading{#g0}\nThe agent reads it as REST everywhere.\n:::\n::::\n\n"+
		"::::ask{#a1 shaped=\""+spec+"\"}\nWhich transport?\n\n"+
		":::reading{#g1}\nThe agent reads the answer as REST.\n:::\n::::\n")
	secondRecord := document.writeVersion(t, 2, second.markdown, alice)

	before := document.highestTuple(t)
	commitIndex(t, database.Pool, func(tx pgx.Tx) (graphstore.Uncaused, error) {
		facts, err := versionFacts(ctx, tx, document.artifact, 2, second, writerSources(tx, document.artifact, alice))
		if err != nil {
			return graphstore.Uncaused{}, err
		}
		return indexTypedAlone(ctx, tx, document.artifact, 2, secondRecord.at, facts)
	}, secondRecord.event)
	typed := typedRows(t, database.Pool, document.artifact)
	want := []string{
		"a1 shaped -> block " + specTarget.ID + " on ask:" + ask,
		"d1 decided_by -> person alice on block:" + document.address("d1"),
		"d1 from_ask -> ask " + ask + " on block:" + document.address("d1"),
		"d1 shaped -> block " + specTarget.ID + " on block:" + document.address("d1"),
	}
	var got []string
	for _, row := range typed {
		got = append(got, row.block+" "+row.kind+" -> "+row.toKind+" "+row.toID+" on "+row.node)
	}
	slices.Sort(got)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the typed pass wrote the rows\n\t%v\nwant\n\t%v", got, want)
	}
	if left := mentionRows(t, database.Pool, document.artifact); left != 1 {
		t.Fatalf("the typed pass left %d mention rows, want version 1's one standing: it deletes no row of another kind", left)
	}
	typedStated := 0
	for _, tuple := range document.tuplesAfter(t, database.Pool, before) {
		if slices.Contains(typedKinds, tuple.Name()) {
			typedStated++
		}
		if tuple.FromID == document.address("g1") && tuple.Name() == graphstore.TuplePartOf &&
			(tuple.ToKind != graphstore.KindAsk || tuple.ToID != ask) {
			t.Errorf("the reading in the answered ask states part_of %s/%s, want the ask's node %s", tuple.ToKind, tuple.ToID, ask)
		}
	}
	if typedStated != len(want) {
		t.Fatalf("the typed pass stated %d tuples of its kinds, want one for each of its %d rows", typedStated, len(want))
	}

	before = document.highestTuple(t)
	commitIndex(t, database.Pool, func(tx pgx.Tx) (graphstore.Uncaused, error) {
		facts, err := versionFacts(ctx, tx, document.artifact, 2, second, writerSources(tx, document.artifact, alice))
		if err != nil {
			return graphstore.Uncaused{}, err
		}
		nodes, _, _ := uniqueBlocks(second.blocks)
		scope := facts.typedScope()
		var full []blockPair
		for _, pair := range facts.pairs(blockPairs(everyBlock(nodes), second.located, facts.withTies(second.pointers))) {
			if slices.Contains(scope.kinds, pair.kind.String()) && slices.Contains(scope.blocks, pair.blockID) {
				full = append(full, pair)
			}
		}
		if own, all := pairKeys(facts.typedPairs()), pairKeys(full); !reflect.DeepEqual(own, all) {
			t.Fatalf("the typed pass's pairs\n\t%v\ndiffer from the reconciler's typed pairs\n\t%v", own, all)
		}
		_, won, write, err := IndexBlocks(ctx, tx, versions.HeadForm, document.artifact, 2, secondRecord.at, second.markdown, second.blocks, second.located, second.pointers, text.Origins{}, facts)
		if err == nil && !won {
			err = fmt.Errorf("the reconciler lost the revision fence over version 2")
		}
		return write, err
	}, secondRecord.event)
	if after := typedRows(t, database.Pool, document.artifact); !reflect.DeepEqual(after, typed) {
		t.Fatalf("the reconciler moved the typed pass's rows:\n\tbefore %+v\n\tafter  %+v", typed, after)
	}
	for _, tuple := range document.tuplesAfter(t, database.Pool, before) {
		if slices.Contains(typedKinds, tuple.Name()) {
			t.Errorf("the reconciler stated %s %s -> %s/%s again (asserted %t), which the typed pass already stated", tuple.FromID, tuple.Name(), tuple.ToKind, tuple.ToID, tuple.Asserted)
		}
		if tuple.Name() == graphstore.TuplePartOf && slices.Contains([]string{document.address("d1"), document.address("g0"), document.address("g1")}, tuple.FromID) {
			t.Errorf("the reconciler stated %s part_of %s/%s again, which the typed pass already placed", tuple.FromID, tuple.ToKind, tuple.ToID)
		}
	}
	if left := mentionRows(t, database.Pool, document.artifact); left != 0 {
		t.Fatalf("the reconciler left %d mention rows, want the one version 2 dropped deleted", left)
	}
}

func TestAOneWordEditWritesOnlyTheNodesOfTheBlocksItMoved(t *testing.T) {
	t.Parallel()
	database := parentDatabase(t)
	ctx := context.Background()
	document := newParentDocument(t, database, "ONE", "decisions-md")
	alice := model.Actor{Kind: "user", ID: "alice"}
	first := renderTypedVersion(t, "::::decision{#d1}\nWe chose REST.\n\n:::reading{#g1}\nThe agent reads it as REST.\n:::\n::::\n\n"+
		"::::decision{#d2}\nWe chose Postgres.\n\n:::reading{#g2}\nThe agent reads it as Postgres.\n:::\n::::\n\n"+
		"::::decision{#d3}\nWe chose Go.\n\n:::reading{#g3}\nThe agent reads it as Go.\n:::\n::::\n")
	firstRecord := document.writeVersion(t, 1, first.markdown, alice)
	index := func(version typedVersion, number int, record versionRecord) (blocks, typed []string) {
		commitIndex(t, database.Pool, func(tx pgx.Tx) (graphstore.Uncaused, error) {
			facts, err := versionFacts(ctx, tx, document.artifact, number, version, writerSources(tx, document.artifact, alice))
			if err != nil {
				return graphstore.Uncaused{}, err
			}
			own, _ := facts.indexedFacts(record.at, nil)
			_, won, write, err := IndexBlocks(ctx, tx, versions.HeadForm, document.artifact, number, record.at, version.markdown, version.blocks, version.located, version.pointers, text.Origins{}, facts)
			if err == nil && !won {
				err = fmt.Errorf("version %d lost the revision fence", number)
			}
			if err != nil {
				return graphstore.Uncaused{}, err
			}
			for _, node := range write.Nodes {
				blocks = append(blocks, node.ID)
			}
			for _, node := range own {
				typed = append(typed, node.ID)
			}
			return write, nil
		}, record.event)
		return blocks, typed
	}
	index(first, 1, firstRecord)

	var paragraph string
	pmdoc.Walk(first.tree, func(node *pmdoc.Node) bool {
		if node.Type == "decision" && node.ID() == "d2" {
			paragraph = node.Children[0].ID()
			node.Children[0].Children[0].Text = "We chose SQLite."
		}
		return true
	})
	second := renderTypedTree(t, first.tree)
	secondRecord := document.writeVersion(t, 2, second.markdown, alice)
	blocks, typed := index(second, 2, secondRecord)
	slices.Sort(blocks)
	if want := []string{document.address("d2"), document.address(paragraph)}; !slices.Equal(blocks, sorted(want)) {
		t.Errorf("the block index of the one-word edit wrote the nodes %v, want %v: the decision whose text moved and its paragraph", blocks, sorted(want))
	}
	if len(typed) != 0 {
		t.Errorf("the typed-node pass of the one-word edit wrote the nodes %v, want none: every decision and reading already stands as the version leaves it", typed)
	}
	t.Logf("the one-word edit wrote the block nodes %v and no typed node of its own", blocks)
}

func sorted(ids []string) []string {
	slices.Sort(ids)
	return ids
}

func commitIndex(t *testing.T, pool interface {
	Begin(context.Context) (pgx.Tx, error)
}, pass func(pgx.Tx) (graphstore.Uncaused, error), event int64) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the index pass: %v", err)
	}
	defer tx.Rollback(ctx)
	write, err := pass(tx)
	if err != nil {
		t.Fatalf("run the index pass: %v", err)
	}
	if err := graphstore.Caused(ctx, tx, write, event); err != nil {
		t.Fatalf("append what the index pass stated: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the index pass: %v", err)
	}
}

func indexWhole(t *testing.T, database *store.Store, document parentDocument, number int, version typedVersion, record versionRecord) {
	t.Helper()
	ctx := context.Background()
	commitIndex(t, database.Pool, func(tx pgx.Tx) (graphstore.Uncaused, error) {
		facts, err := versionFacts(ctx, tx, document.artifact, number, version, writerSources(tx, document.artifact, record.writer))
		if err != nil {
			return graphstore.Uncaused{}, err
		}
		_, won, write, err := IndexBlocks(ctx, tx, versions.HeadForm, document.artifact, number, record.at, version.markdown, version.blocks, version.located, version.pointers, text.Origins{}, facts)
		if err == nil && !won {
			err = fmt.Errorf("version %d lost the revision fence", number)
		}
		return write, err
	}, record.event)
}

func typedRowsOf(t *testing.T, q store.Queryer, artifactID string) []string {
	t.Helper()
	var rows []string
	for _, row := range typedRows(t, q, artifactID) {
		rows = append(rows, row.block+" "+row.kind+" -> "+row.toKind+" "+row.toID+" on "+row.node)
	}
	return rows
}

func currentTies(t *testing.T, q store.Queryer, kind, id string, kinds ...string) []string {
	t.Helper()
	held, err := graphstore.CurrentOut(context.Background(), q, kind, id, kinds)
	if err != nil {
		t.Fatalf("read the ties %s/%s states: %v", kind, id, err)
	}
	var ties []string
	for _, tuple := range held {
		ties = append(ties, tuple.Name()+" -> "+tuple.ToKind+" "+tuple.ToID)
	}
	return ties
}

func TestARetypeBetweenAnAskAndADecisionMovesItsShapedTie(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		asked bool
	}{
		{"an ask block retyped into a decision, and back", true},
		{"a decision retyped into an ask block, and back", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			database := parentDatabase(t)
			ctx := context.Background()
			document := newParentDocument(t, database, "RETYPE", "notes")
			alice := model.Actor{Kind: "user", ID: "alice"}
			spec := "dispatch://" + document.issue + "/artifact/notes#b-r1"
			specRef, _ := text.ParseRef(spec, text.Origins{})
			specTarget, _ := TargetOf(specRef)
			asked := renderTypedVersion(t, ":::requirement{#r1}\nA requirement.\n:::\n\n:::ask{#a1 shaped=\""+spec+"\"}\nWhich transport?\n:::\n")
			decided := renderTypedVersion(t, ":::requirement{#r1}\nA requirement.\n:::\n\n:::decision{#a1 shaped=\""+spec+"\"}\nWe chose REST.\n:::\n")
			versions := []typedVersion{asked, decided, asked}
			if !test.asked {
				versions = []typedVersion{decided, asked, decided}
			}
			first := document.writeVersion(t, 1, versions[0].markdown, alice)
			ask := answeredAsk(t, document, "a1", first.at)
			for index, version := range versions {
				number := index + 1
				record := first
				if number > 1 {
					record = document.writeVersion(t, number, version.markdown, alice)
				}
				indexWhole(t, database, document, number, version, record)
				kind, id := graphstore.KindAsk, ask
				if version.markdown == decided.markdown {
					kind, id = BlockNodeKind, document.address("a1")
				}
				when := fmt.Sprintf("version %d", number)
				var shaped []string
				for _, row := range typedRows(t, database.Pool, document.artifact) {
					if row.kind == graphstore.TupleShaped {
						shaped = append(shaped, row.block+" -> "+row.toKind+" "+row.toID+" on "+row.node)
					}
				}
				if want := []string{"a1 -> " + specTarget.Kind + " " + specTarget.ID + " on " + kind + ":" + id}; !slices.Equal(shaped, want) {
					t.Fatalf("%s: the shaped rows are %v, want %v", when, shaped, want)
				}
				rows, err := database.Pool.Query(ctx, `
					select from_kind || ':' || from_id from graph_edges
					where kind = $1 and to_kind = $2 and to_id = $3 order by 1
				`, graphstore.TupleShaped, specTarget.Kind, specTarget.ID)
				if err != nil {
					t.Fatalf("%s: read the shaped edges graph_edges answers: %v", when, err)
				}
				edges, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatalf("%s: read the shaped edges graph_edges answers: %v", when, err)
				}
				if want := []string{kind + ":" + id}; !slices.Equal(edges, want) {
					t.Errorf("%s: graph_edges answers the shaped edges %v into %s, want %v", when, edges, specTarget.ID, want)
				}
				for _, node := range [...][2]string{{graphstore.KindAsk, ask}, {BlockNodeKind, document.address("a1")}} {
					var want []string
					if node[0] == kind && node[1] == id {
						want = []string{graphstore.TupleShaped + " -> " + specTarget.Kind + " " + specTarget.ID}
					}
					if ties := currentTies(t, database.Pool, node[0], node[1], graphstore.TupleShaped); !slices.Equal(ties, want) {
						t.Errorf("%s: %s/%s states %v, want %v, as the row naming %s:%s holds", when, node[0], node[1], ties, want, kind, id)
					}
				}
			}
		})
	}
}

func TestARetypeOfADecisionPastTheBoundToAnAskNamesItsShapedRowOnTheAsksNode(t *testing.T) {
	t.Parallel()
	database := parentDatabase(t)
	const name = "PAST"
	issue := parentProject(name) + "-1"
	document := newParentDocument(t, database, name, strings.Repeat("l", MaxBlockNodeBytes-1-len(issue+"/")))
	if len(document.refKey) > MaxBlockNodeBytes || blockIDFits(document.refKey, "a1") {
		t.Fatalf("the document's ref_key is %d bytes against the bound %d, want it inside and block a1's address past it, so this test would prove nothing",
			len(document.refKey), MaxBlockNodeBytes)
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	spec := "dispatch://" + issue + "/artifact/notes#b-r1"
	specRef, _ := text.ParseRef(spec, text.Origins{})
	specTarget, _ := TargetOf(specRef)
	decided := renderTypedVersion(t, ":::decision{#a1 shaped=\""+spec+"\"}\nWe chose REST.\n:::\n")
	asked := renderTypedVersion(t, ":::ask{#a1 shaped=\""+spec+"\"}\nWhich transport?\n:::\n")
	shapedRows := func() []string {
		var shaped []string
		for _, row := range typedRows(t, database.Pool, document.artifact) {
			if row.kind == graphstore.TupleShaped {
				shaped = append(shaped, row.block+" -> "+row.toKind+" "+row.toID+" on "+row.node)
			}
		}
		return shaped
	}
	to := specTarget.Kind + " " + specTarget.ID

	first := document.writeVersion(t, 1, decided.markdown, alice)
	ask := answeredAsk(t, document, "a1", first.at)
	indexWhole(t, database, document, 1, decided, first)
	if got, want := shapedRows(), []string{"a1 -> " + to + " on :"}; !slices.Equal(got, want) {
		t.Fatalf("the decision's version wrote the shaped rows %v, want %v: a row naming no node", got, want)
	}
	if ties := currentTies(t, database.Pool, graphstore.KindAsk, ask, graphstore.TupleShaped); len(ties) != 0 {
		t.Fatalf("the ask's node states %v while its block is a decision, want no shaped tie", ties)
	}

	second := document.writeVersion(t, 2, asked.markdown, alice)
	indexWhole(t, database, document, 2, asked, second)
	if got, want := shapedRows(), []string{"a1 -> " + to + " on " + graphstore.KindAsk + ":" + ask}; !slices.Equal(got, want) {
		t.Errorf("the retype's version left the shaped rows %v, want %v: the row named with the ask's node", got, want)
	}
	if ties, want := currentTies(t, database.Pool, graphstore.KindAsk, ask, graphstore.TupleShaped), []string{graphstore.TupleShaped + " -> " + to}; !slices.Equal(ties, want) {
		t.Errorf("the ask's node states %v after the retype, want %v, as its row now names it", ties, want)
	}
}

func TestADeferredVersionDropsTheTiesOfTheTypedBlocksItRemoved(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		keeps bool
	}{
		{name: "a version that holds no typed block"},
		{name: "a version that keeps another decision", keeps: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			database := parentDatabase(t)
			ctx := context.Background()
			document := newParentDocument(t, database, "DROP", "notes")
			alice := model.Actor{Kind: "user", ID: "alice"}
			spec := "dispatch://" + document.issue + "/artifact/notes#b-r1"
			specRef, _ := text.ParseRef(spec, text.Origins{})
			specTarget, _ := TargetOf(specRef)
			requirement := ":::requirement{#r1}\nA requirement.\n:::\n"
			tied := renderTypedVersion(t, requirement+"\n:::decision{#d1 shaped=\""+spec+"\"}\nWe chose REST.\n:::\n\n"+
				":::ask{#a1 shaped=\""+spec+"\"}\nWhich transport?\n:::\n")
			first := document.writeVersion(t, 1, tied.markdown, alice)
			ask := answeredAsk(t, document, "a1", first.at)
			indexWhole(t, database, document, 1, tied, first)
			to := specTarget.Kind + " " + specTarget.ID
			if got, want := typedRowsOf(t, database.Pool, document.artifact), []string{
				"a1 shaped -> " + to + " on ask:" + ask,
				"d1 decided_by -> person alice on block:" + document.address("d1"),
				"d1 shaped -> " + to + " on block:" + document.address("d1"),
			}; !slices.Equal(got, want) {
				t.Fatalf("version 1 wrote the typed rows %v, want %v", got, want)
			}

			markdown, want := requirement, []string(nil)
			if test.keeps {
				markdown += "\n:::decision{#d2 shaped=\"" + spec + "\"}\nWe chose gRPC.\n:::\n"
				want = []string{
					"d2 decided_by -> person alice on block:" + document.address("d2"),
					"d2 shaped -> " + to + " on block:" + document.address("d2"),
				}
			}
			removed := renderTypedVersion(t, markdown)
			second := document.writeVersion(t, 2, removed.markdown, alice)
			commitIndex(t, database.Pool, func(tx pgx.Tx) (graphstore.Uncaused, error) {
				facts, err := versionFacts(ctx, tx, document.artifact, 2, removed, writerSources(tx, document.artifact, alice))
				if err != nil {
					return graphstore.Uncaused{}, err
				}
				return indexTypedAlone(ctx, tx, document.artifact, 2, second.at, facts)
			}, second.event)
			if got := typedRowsOf(t, database.Pool, document.artifact); !slices.Equal(got, want) {
				t.Errorf("the typed pass of version 2 left the typed rows %v, want %v", got, want)
			}
			if ties := currentTies(t, database.Pool, graphstore.KindAsk, ask, graphstore.TupleShaped); len(ties) != 0 {
				t.Errorf("the ask's node states %v after the version that removed its block, want no shaped tie", ties)
			}
			if ties := currentTies(t, database.Pool, BlockNodeKind, document.address("d1"), typedKinds...); len(ties) != 0 {
				t.Errorf("the removed decision's node states %v, want no tie of the typed kinds", ties)
			}
		})
	}
}

func TestATypedIndexPlansAndCompletesAsTheWholeIndexDoes(t *testing.T) {
	t.Parallel()
	database := parentDatabase(t)
	ctx := context.Background()
	document := newParentDocument(t, database, "WHOLE", "notes")
	alice := model.Actor{Kind: "user", ID: "alice"}
	spec := "dispatch://" + document.issue + "/artifact/notes#b-r1"
	decision := func(id string) string {
		return ":::decision{#" + id + " shaped=\"" + spec + "\"}\nWe chose " + id + ".\n:::\n\n"
	}
	rest := ":::requirement{#r1}\nA requirement.\n:::\n\nSee dispatch://" + document.issue + ".\n\n"
	before := renderTypedVersion(t, rest+decision("d1")+decision("d2"))
	first := document.writeVersion(t, 1, before.markdown, alice)
	indexWhole(t, database, document, 1, before, first)
	after := renderTypedVersion(t, rest+decision("d1")+decision("d3"))
	second := document.writeVersion(t, 2, after.markdown, alice)

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the plans: %v", err)
	}
	defer tx.Rollback(ctx)
	facts, err := versionFacts(ctx, tx, document.artifact, 2, after, writerSources(tx, document.artifact, alice))
	if err != nil {
		t.Fatalf("read the facts of version 2: %v", err)
	}
	plan := func(index BlockIndex, err error) DecisionIndexing {
		t.Helper()
		if err != nil {
			t.Fatalf("read the index: %v", err)
		}
		planned, err := PlanDecisionNodes(ctx, tx, index, document.artifact, 2, second.at, facts, graphstore.Uncaused{})
		if err != nil {
			t.Fatalf("plan the typed blocks of version 2: %v", err)
		}
		return planned
	}
	stated := func(planned DecisionIndexing) []graphstore.UncausedTuple {
		tuples := slices.Clone(planned.Stated().Tuples)
		slices.SortFunc(tuples, func(a, b graphstore.UncausedTuple) int {
			return cmp.Or(cmp.Compare(a.FromID, b.FromID), cmp.Compare(a.Name(), b.Name()), cmp.Compare(a.ToID, b.ToID))
		})
		return tuples
	}
	typed := plan(ReadTypedIndex(ctx, tx, document.artifact))
	whole := plan(ReadBlockIndex(ctx, tx, document.artifact))

	if got, want := stated(typed), stated(whole); !reflect.DeepEqual(got, want) {
		t.Errorf("a plan over the typed index states\n%+v\nwant what a plan over the whole index states\n%+v", got, want)
	}
	if got, want := typed.Stated().Nodes, whole.Stated().Nodes; !reflect.DeepEqual(got, want) {
		t.Errorf("a plan over the typed index writes the nodes\n%+v\nwant those of a plan over the whole index\n%+v", got, want)
	}
	if !slices.ContainsFunc(typed.Stated().Nodes, func(node graphstore.Node) bool {
		return node.ID == document.address("d2") && node.State == graphstore.StateGone
	}) {
		t.Errorf("the plan states the nodes %+v, want the removed decision gone", typed.Stated().Nodes)
	}
	completed, err := typed.Held().Whole(ctx, tx, document.artifact)
	if err != nil {
		t.Fatalf("complete the typed index: %v", err)
	}
	if want := whole.Held(); !reflect.DeepEqual(completed, want) {
		t.Errorf("the completed index holds\n%+v\nwant what the plan over the whole index holds\n%+v", completed, want)
	}
}

func TestATypedPassMovesOnlyTheDecisionsTheStorePlacesInTheDocument(t *testing.T) {
	t.Parallel()
	database := parentDatabase(t)
	ctx := context.Background()
	document := newParentDocument(t, database, "HOLD", "notes")
	alice := model.Actor{Kind: "user", ID: "alice"}
	decisions := []struct {
		id                 string
		row, link, current bool
		unlinked           bool
	}{{id: "d1", row: true}, {id: "d2"}, {id: "d3", link: true}, {id: "d4", current: true}, {id: "d5", row: true}, {id: "g5", current: true, unlinked: true}}
	var markdown strings.Builder
	for _, decision := range decisions[:4] {
		fmt.Fprintf(&markdown, ":::decision{#%s}\nWe chose %s.\n:::\n\n", decision.id, decision.id)
	}
	markdown.WriteString("::::decision{#d5}\nWe chose d5.\n\n:::reading{#g5}\nThe agent reads it as d5.\n:::\n::::\n\n")
	placed := renderTypedVersion(t, markdown.String())
	first := document.writeVersion(t, 1, placed.markdown, alice)
	indexWhole(t, database, document, 1, placed, first)
	document.inTransaction(t, "take the facts that place the decisions", func(ctx context.Context, tx pgx.Tx) error {
		for _, decision := range decisions {
			for table, keeps := range map[string]bool{"document_blocks": decision.row, "block_refs": decision.link || decision.unlinked} {
				if keeps {
					continue
				}
				taken, err := tx.Exec(ctx, `delete from `+table+` where artifact_id = $1::uuid and block_id = $2`, document.artifact, decision.id)
				if err != nil {
					return err
				}
				if taken.RowsAffected() == 0 {
					return fmt.Errorf("%s held no row of %s", table, decision.id)
				}
			}
			if decision.current {
				continue
			}
			retraction := parentTuple(document.address(decision.id), "artifact", document.refKey, first.at, alice, false).Tuple
			if err := graphstore.Write(ctx, tx, nil, []graphstore.Tuple{retraction}); err != nil {
				return err
			}
		}
		return nil
	})

	const paragraphs = "One.\n\nTwo.\n\nThree.\n\nFour.\n\nFive.\n\nSix.\n"
	second := document.writeVersion(t, 2, paragraphs, alice)
	retyped, err := pmdoc.Parse(paragraphs)
	if err != nil {
		t.Fatalf("parse the paragraphs: %v", err)
	}
	for position, decision := range decisions {
		retyped.Children[position].SetID(decision.id)
	}
	for _, test := range []struct {
		name    string
		version typedVersion
		want    func(supertag string) string
	}{
		{name: "a version without them", version: renderTypedVersion(t, paragraphs), want: func(supertag string) string { return graphstore.StateGone + " " + supertag }},
		{name: "a version that holds them as paragraphs", version: renderTypedTree(t, retyped), want: func(string) string { return graphstore.StateLive + " " + BlockSupertag }},
	} {
		t.Run(test.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the plan: %v", err)
			}
			defer tx.Rollback(ctx)
			facts, err := versionFacts(ctx, tx, document.artifact, 2, test.version, writerSources(tx, document.artifact, alice))
			if err != nil {
				t.Fatalf("read the facts: %v", err)
			}
			index, err := ReadTypedIndex(ctx, tx, document.artifact)
			if err != nil {
				t.Fatalf("read the index: %v", err)
			}
			plan, err := PlanDecisionNodes(ctx, tx, index, document.artifact, 2, second.at, facts, graphstore.Uncaused{})
			if err != nil {
				t.Fatalf("plan the typed blocks: %v", err)
			}
			got := map[string]string{}
			for _, node := range plan.Stated().Nodes {
				if node.Type.Kind() == BlockNodeKind {
					got[node.ID] = node.State + " " + node.Type.Supertag()
				}
			}
			want := map[string]string{document.address("g5"): test.want(ReadingSupertag)}
			for _, id := range []string{"d1", "d3", "d4", "d5"} {
				want[document.address(id)] = test.want(DecisionSupertag)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("the plan writes the nodes %v, want %v: nothing places d2, the decision d5 alone places g5, and one fact places each of the others", got, want)
			}
		})
	}
}

func TestAWholeIndexPlannedOverAQueuedTypedPlanLeavesWhatTwoTransactionsLeave(t *testing.T) {
	t.Parallel()
	database := parentDatabase(t)
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	facts := func(tx pgx.Tx, document parentDocument, number int, version typedVersion) (TypedFacts, error) {
		return versionFacts(ctx, tx, document.artifact, number, version, writerSources(tx, document.artifact, alice))
	}
	left := func(name string, index func(document parentDocument, deferred, whole typedVersion, second, third versionRecord)) []string {
		t.Helper()
		document := newParentDocument(t, database, name, "notes")
		spec := "dispatch://" + document.issue + "/artifact/notes#b-r1"
		version := func(rest string, decisions ...string) typedVersion {
			var markdown strings.Builder
			markdown.WriteString(":::requirement{#r1}\nA requirement.\n:::\n\n" + rest + "\n\n")
			for _, id := range decisions {
				fmt.Fprintf(&markdown, ":::decision{#%s shaped=%q}\nWe chose %s.\n:::\n\n", id, spec, id)
			}
			return renderTypedVersion(t, markdown.String())
		}
		before, deferred, whole := version("Before.", "d1", "d2"), version("Deferred.", "d1", "d3"), version("Whole.", "d1", "d3")
		indexWhole(t, database, document, 1, before, document.writeVersion(t, 1, before.markdown, alice))
		second := document.writeVersion(t, 2, deferred.markdown, alice)
		third := document.writeVersion(t, 3, whole.markdown, alice)
		index(document, deferred, whole, second, third)

		document.requireParentsProjected(t, "version 3")
		if rows := len(document.projectedParents(t)); rows != len(whole.blocks) {
			t.Errorf("%s: the index holds %d blocks, want the %d of version 3", name, rows, len(whole.blocks))
		}
		found := typedRowsOf(t, database.Pool, document.artifact)
		for _, tuple := range document.tuplesAfter(t, database.Pool, 0) {
			for _, id := range []string{"d1", "d2", "d3"} {
				if tuple.FromKind == BlockNodeKind && tuple.FromID == document.address(id) && slices.Contains(append([]string{graphstore.TuplePartOf}, typedKinds...), tuple.Name()) {
					found = append(found, fmt.Sprintf("%s %s %s %s: %t", tuple.FromID, tuple.Name(), tuple.ToKind, tuple.ToID, tuple.Asserted))
				}
			}
		}
		for position := range found {
			found[position] = strings.ReplaceAll(found[position], document.refKey, "notes")
		}
		slices.Sort(found)
		return found
	}

	apart := left("APART", func(document parentDocument, deferred, whole typedVersion, second, third versionRecord) {
		commitIndex(t, database.Pool, func(tx pgx.Tx) (graphstore.Uncaused, error) {
			read, err := facts(tx, document, 2, deferred)
			if err != nil {
				return graphstore.Uncaused{}, err
			}
			return indexTypedAlone(ctx, tx, document.artifact, 2, second.at, read)
		}, second.event)
		indexWhole(t, database, document, 3, whole, third)
	})
	together := left("ONCE", func(document parentDocument, deferred, whole typedVersion, second, third versionRecord) {
		document.inTransaction(t, "index both versions", func(ctx context.Context, tx pgx.Tx) error {
			read, err := facts(tx, document, 2, deferred)
			if err != nil {
				return err
			}
			index, err := ReadTypedIndex(ctx, tx, document.artifact)
			if err != nil {
				return err
			}
			typed, err := PlanDecisionNodes(ctx, tx, index, document.artifact, 2, second.at, read, graphstore.Uncaused{})
			if err != nil {
				return err
			}
			if index, err = typed.Held().Whole(ctx, tx, document.artifact); err != nil {
				return err
			}
			if read, err = facts(tx, document, 3, whole); err != nil {
				return err
			}
			record, err := ReadIndexedVersion(ctx, tx, document.artifact, 3)
			if err != nil {
				return err
			}
			var now time.Time
			if err := tx.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
				return err
			}
			indexing, err := PlanBlocks(ctx, tx, versions.HeadForm, index, BlockIndexMarkingRule, now, VersionBlocks{
				ArtifactID: document.artifact, Record: record, Number: 3, At: third.at,
				Markdown: whole.markdown, Blocks: whole.blocks, Located: whole.located, Pointers: whole.pointers, Typed: read,
			})
			if err != nil {
				return err
			}
			if !indexing.Won() {
				return fmt.Errorf("version 3 lost the revision fence")
			}
			return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				if err := typed.Queue(b); err != nil {
					return err
				}
				graphstore.QueueCaused(b, typed.Stated(), second.event)
				indexing.Queue(b)
				graphstore.QueueCaused(b, indexing.Stated(), third.event)
				return nil
			})
		})
	})
	if !slices.Equal(together, apart) {
		t.Errorf("a typed plan and a whole index in one transaction leave the typed rows and statements\n%s\nwant what they leave in two\n%s",
			strings.Join(together, "\n"), strings.Join(apart, "\n"))
	}
}

func TestAReadingsWordsAreTheLinesBetweenItsFences(t *testing.T) {
	t.Parallel()
	const words = "The agent reads it as **Friday**.\n\nIt ships that day."
	for name, markdown := range map[string]string{
		"in a decision": "::::decision{#d1}\nWe ship on Friday.\n\n:::reading{#r1}\n" + words + "\n:::\n::::\n",
		"in an ask":     "::::ask{#a1}\nWhich day?\n\n- Friday\n- Monday\n\n:::reading{#r1}\n" + words + "\n:::\n::::\n",
	} {
		version := renderTypedVersion(t, markdown)
		at := slices.IndexFunc(version.blocks, func(block pmdoc.BlockOffset) bool { return block.Type == readingType })
		if at < 0 {
			t.Fatalf("%s: the version %q holds no reading block among %v", name, version.markdown, version.blocks)
		}
		stored := version.markdown[version.blocks[at].From:version.blocks[at].To]
		if got := ReadingWords(stored); got != words {
			t.Errorf("%s: the reading stored as %q reads the words %q, want %q", name, stored, got, words)
		}
	}
	for stored, want := range map[string]string{
		":::reading{#r1}\n\nThe words.\n\n:::":     "The words.",
		":::reading{#r1}\r\nThe words.\r\n:::\r\n": "The words.",
		":::reading{#r1}\nThe words.\n:::\n":       "The words.",
		":::reading{#r1}\nThe words.\n::::":        "The words.",
		":::reading{#r1}\n:::":                     "",
		":::reading{#r1}":                          "",
		":::reading{#r1}\nThe words.":              "The words.",
		"::::reading{#r1}\nThe words.\n:::":        "The words.\n:::",
		"The words alone.\n:::":                    "The words alone.\n:::",
		":::reading{#r1}\nThe words.\n :::":        "The words.",
		":::reading{#r1}\nThe words.\n   :::":      "The words.",
		":::reading{#r1}\nThe words.\n    :::":     "The words.\n    :::",
		":::reading{#r1}\nThe words.\n\t:::":       "The words.\n\t:::",
		":::reading{#r1}\nThe words.\n  \t:::":     "The words.\n  \t:::",
	} {
		if got := ReadingWords(stored); got != want {
			t.Errorf("ReadingWords(%q) = %q, want %q", stored, got, want)
		}
	}
}

func TestAQuotedReadingWithCarriageReturnsKeepsItsPrefixAndWords(t *testing.T) {
	t.Parallel()
	version := renderTypedVersion(t, "> ::::decision{#d1}\n> We ship on Friday.\n>\n> :::reading{#r1}\n> Words\n> :::\n> ::::\n")
	at := slices.IndexFunc(version.blocks, func(block pmdoc.BlockOffset) bool { return block.Type == readingType })
	if at < 0 {
		t.Fatalf("the version %q holds no reading block among %v", version.markdown, version.blocks)
	}
	stored := version.markdown[version.blocks[at].From:version.blocks[at].To]
	for name, whole := range map[string]string{
		"with line feeds":                    stored,
		"with carriage returns":              strings.ReplaceAll(stored, "\n", "\r\n") + "\r",
		"with carriage returns but the last": strings.ReplaceAll(stored, "\n", "\r\n"),
	} {
		prefix := FencePrefix(whole)
		if prefix != "> " {
			t.Errorf("%s: FencePrefix(%q) = %q, want %q", name, whole, prefix, "> ")
		}
		if got := ReadingWords(WithoutPrefix(whole, prefix)); got != "Words" {
			t.Errorf("%s: the reading stored as %q reads the words %q, want %q", name, whole, got, "Words")
		}
	}
}
