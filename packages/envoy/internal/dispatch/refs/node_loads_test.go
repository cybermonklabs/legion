package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// sentStoreWithoutPing keeps pgx from pinging a pooled connection that sat idle over a second
// before it hands the connection out: the ping is an exchange of its own, and these tests count
// exchanges.
var sentStoreWithoutPing storetest.SentStoreOption = func(config *pgxpool.Config) {
	config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
}

func TestEveryNodeKindLoadsInTheOneBatch(t *testing.T) {
	t.Parallel()
	database, edges := nodeLoadFixture(t)
	ctx := WithResultNodes(t.Context())
	recorder := &storetest.SentStatements{}
	pool := storetest.SentStore(t, database, recorder, storetest.SentStoreWithMaxConns(1), sentStoreWithoutPing).Pool
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	conn.Release()
	before := len(recorder.RoundTrips())

	// Reverse the input and repeat it: the sends are sorted by kind, and each key is bound once.
	slices.Reverse(edges)
	input := slices.Concat(edges, edges, []edgeRow{
		{otherKind: "supertag", otherID: "not-loaded"},
		{otherKind: "attribute", otherID: "not-loaded"},
		{otherKind: "future_kind", otherID: "not-loaded"},
	})
	nodes, err := resolveNodes(ctx, pool, privateAuthor, false, input)
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != len(edges) {
		t.Fatalf("resolved %d nodes, want %d", len(nodes), len(edges))
	}
	slices.Reverse(edges)
	// The reader is alice, whom the run is reserved for; her credential names her, so it is left
	// out of the count of the arguments that bind a key, which the person alice is too.
	credential, _ := VisibilityArg(privateAuthor).(json.RawMessage)
	trips := recorder.RoundTrips()[before:]
	requireNodeLoadExchanges(t, trips, edges)
	for i, edge := range edges {
		if _, found := nodes[[2]string{edge.otherKind, edge.otherID}]; !found {
			t.Errorf("no resolved node for %s %s", edge.otherKind, edge.otherID)
		}
		sent := trips[0].Statements[i]
		capture := &statementRecorder{Queryer: database.Pool}
		if _, err := resolveNodes(ctx, capture, privateAuthor, false, []edgeRow{edge}); err != nil {
			t.Fatal(err)
		}
		if len(capture.statements) == 0 || sent.SQL != capture.statements[0].sql || sent.Rows != 1 {
			t.Errorf("statement %d was not the single %s loader returning one row: %#v", i, edge.otherKind, sent)
		}
		keyBinds := 0
		for at := range 4 {
			value, _ := sent.Text(at)
			if value == string(credential) {
				continue
			}
			keyBinds += strings.Count(value, edge.otherID)
		}
		if keyBinds != 1 {
			t.Errorf("%s %s appears %d times in its statement's arguments, want once", edge.otherKind, edge.otherID, keyBinds)
		}
	}
	if blind := recorder.Blind(); len(blind) != 0 {
		t.Errorf("recorder missed wire data: %v", blind)
	}
	t.Run("retired far ends and parents", func(t *testing.T) {
		requireRetiredNodeLoadsInOneTrip(t, database, pool, recorder)
	})
}

// requireNodeLoadExchanges holds the node loaders to one exchange, including loads of the
// parents and retired documents' issues that only the database can name from the given ids.
func requireNodeLoadExchanges(t *testing.T, trips []storetest.RoundTrip, edges []edgeRow) {
	t.Helper()
	if len(trips) != 1 || len(trips[0].Statements) != len(edges) {
		statements := 0
		for _, trip := range trips {
			statements += len(trip.Statements)
		}
		t.Fatalf("node loads sent %d exchanges and %d statements, want one exchange of %d statements",
			len(trips), statements, len(edges))
	}
}

func requireRetiredNodeLoadsInOneTrip(t *testing.T, database *store.Store, pool *store.Pool, recorder *storetest.SentStatements) {
	t.Helper()
	refKey, lens := seedRetiredDocumentParent(t, database)
	edges := []edgeRow{{otherKind: "artifact", otherID: refKey}, {otherKind: graphstore.KindLens, otherID: lens}}
	for _, who := range []model.Actor{privateAuthor, privateReader, {}} {
		want, err := resolveNodes(t.Context(), struct{ store.Queryer }{database.Pool}, who, true, edges)
		if err != nil {
			t.Fatal(err)
		}
		before := recorder.RoundTripCount()
		got, err := resolveNodes(t.Context(), pool, who, true, edges)
		if err != nil {
			t.Fatal(err)
		}
		requireNodeLoadExchanges(t, recorder.RoundTripsSince(before), edges)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("reader %#v: one-trip nodes %#v, sequential nodes %#v", who, got, want)
		}
		if document := got[[2]string{"artifact", refKey}]; document.Kind != "issue" || document.ID != "OPS-1" {
			t.Errorf("retired document resolved as %#v, want OPS-1", document)
		}
		if node := got[[2]string{graphstore.KindLens, lens}]; node.Parent == nil || node.Parent.Kind != "issue" || node.Parent.ID != "OPS-1" {
			t.Errorf("lens parent = %#v, want OPS-1", node.Parent)
		}
	}
}

// A lens names the node it stands on as that node's own loader answers it to the same reader -
// its kind, its id and its address, and no parent where that loader answers no node - for a node
// of every kind the registry loads that is no standing kind, a block of an item named as a block
// too, and a retired document, whose address answers its issue. A lens is placed through the
// store's writer on each kind api's farEndOf names; on every other kind, where no route places
// one, its part_of is seeded straight into the store, as a row an older build or a backfill
// stored would hold it. The parents are read once as their kinds hold them and once reserved for
// their author, and the lenses on all of them each time in one statement of one exchange.
func TestALensNamesItsParentAsItsParentsLoaderAnswersIt(t *testing.T) {
	t.Parallel()
	database, edges := nodeLoadFixture(t)
	ctx := WithResultNodes(t.Context())
	type placement struct{ kind, toKind, toID string }
	refKey, retiredLens := seedRetiredDocumentParent(t, database)
	lenses := map[string]placement{retiredLens: {graphstore.KindArtifact, graphstore.KindArtifact, refKey}}
	itemBlockKinds := []string{ItemAsk.BlockKind(), ItemComment.BlockKind(), ItemMessage.BlockKind()}
	routed := append([]string{graphstore.KindIssue, graphstore.KindArtifact, BlockNodeKind, string(ItemAsk), string(ItemComment),
		string(ItemMessage), ResultNodeKind}, itemBlockKinds...)
	writer, at := model.Actor{Kind: "user", ID: "alice"}, time.Now().UTC()
	var nodes []graphstore.Node
	var tuples, seeded []graphstore.Tuple
	place := func(on placement) {
		lens := fmt.Sprintf("00000000-0000-4000-8000-%012x", 0x400+len(lenses))
		lenses[lens] = on
		nodes = append(nodes, graphstore.Node{
			Kind: graphstore.KindLens, ID: lens, Supertag: graphstore.KindLens, Visibility: graphstore.VisibilityProject,
			State: graphstore.StateLive, Project: "CORE", MadeAt: at, MadeBy: writer, SourceEvent: graphstore.NoEvent,
		})
		tuple := graphstore.Tuple{
			FromKind: graphstore.KindLens, FromID: lens, Kind: graphstore.TuplePartOf, ToKind: on.toKind, ToID: on.toID,
			At: at, Who: writer, SourceEvent: graphstore.NoEvent, Asserted: true,
		}
		if slices.Contains(routed, on.kind) {
			tuples = append(tuples, tuple)
		} else {
			seeded = append(seeded, tuple)
		}
	}
	for _, edge := range edges {
		on := placement{edge.otherKind, edge.otherKind, edge.otherID}
		switch {
		case slices.Contains(standingKinds, edge.otherKind):
			continue
		case edge.otherKind == graphstore.KindArtifact:
			if err := database.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1::uuid`, edge.otherID).Scan(&on.toID); err != nil {
				t.Fatalf("read the document's address: %v", err)
			}
		case slices.Contains(itemBlockKinds, edge.otherKind):
			place(placement{edge.otherKind, BlockNodeKind, edge.otherID})
		}
		place(on)
	}
	if len(seeded) == 0 {
		t.Fatal("no lens stands on a kind no route places one on")
	}
	parents := make(map[[2]string]bool)
	for _, on := range lenses {
		parents[[2]string{StoredKindOf(on.kind), on.toID}] = true
	}
	// The census writes some of these nodes as the system. Each parent is made its author's, so a
	// node its kind reserves for its author - an interaction - reaches her in the first read.
	madeTheAuthors := func(tx pgx.Tx) {
		for parent := range parents {
			execFixture(t, tx, "make the parent the author's", `update graph_nodes set made_by = '{"kind":"user","id":"alice"}'
				where kind = $1 and id = $2`, parent[0], parent[1])
		}
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if err := graphstore.Write(ctx, tx, nodes, tuples); err != nil {
			return err
		}
		for _, tuple := range seeded {
			execFixture(t, tx, "seed the part_of of a lens no route places", `
				insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
				values ($1, $2, $3, $4, $5, now(), '{"kind":"user","id":"alice"}'::jsonb, 0, true)`,
				tuple.FromKind, tuple.FromID, tuple.Kind, tuple.ToKind, tuple.ToID)
		}
		madeTheAuthors(tx)
		return nil
	}); err != nil {
		t.Fatalf("write the lenses: %v", err)
	}

	recorder := &storetest.SentStatements{}
	pool := storetest.SentStore(t, database, recorder, storetest.SentStoreWithMaxConns(1), sentStoreWithoutPing).Pool
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	conn.Release()
	var read []edgeRow
	for lens := range lenses {
		read = append(read, edgeRow{otherKind: graphstore.KindLens, otherID: lens})
	}
	requireParents := func(t *testing.T, reserved bool) {
		for _, who := range []model.Actor{privateAuthor, privateReader, {}} {
			before := recorder.RoundTripCount()
			got, err := resolveNodes(ctx, pool, who, false, read)
			if err != nil {
				t.Fatal(err)
			}
			if trips := recorder.RoundTripsSince(before); len(trips) != 1 || len(trips[0].Statements) != 1 {
				t.Errorf("reader %v: the lenses were read in %d exchanges, want one exchange of one statement: %#v", who, len(trips), trips)
			}
			for lens, on := range lenses {
				loaded, err := resolveNodes(ctx, database.Pool, who, true, []edgeRow{{otherKind: on.kind, otherID: on.toID}})
				if err != nil {
					t.Fatal(err)
				}
				var want *model.NodeParent
				parent, found := loaded[[2]string{on.kind, on.toID}]
				if found {
					want = &model.NodeParent{Kind: parent.Kind, ID: parent.ID, Ref: parent.Ref}
				}
				switch {
				case who == privateAuthor && !found:
					t.Errorf("the %s %s answers no node to its author, so its lens shows nothing of the parent it names", on.kind, on.toID)
				case who != privateAuthor && reserved && found:
					t.Errorf("the %s %s reserved for its author answers %v too, so its lens shows nothing of a hidden parent", on.kind, on.toID, who)
				}
				node, found := got[[2]string{graphstore.KindLens, lens}]
				if !found {
					t.Fatalf("reader %v: the lens on the %s %s resolved to nothing", who, on.kind, on.toID)
				}
				if !reflect.DeepEqual(node.Parent, want) {
					t.Errorf("reader %v: the lens on the %s %s, named %s, has the parent %#v, want %#v, as its loader answers it",
						who, on.kind, on.toID, on.toKind, node.Parent, want)
				}
			}
		}
	}
	t.Run("parents as their kinds hold them", func(t *testing.T) { requireParents(t, false) })
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		for parent := range parents {
			reserveForAuthor(t, tx, parent[0], parent[1])
		}
		madeTheAuthors(tx)
		return nil
	}); err != nil {
		t.Fatalf("reserve the parents for their author: %v", err)
	}
	t.Run("parents reserved for their author", func(t *testing.T) { requireParents(t, true) })
}

// nodeLoadFixture supplies one real row per loader, and checks the inventory against the registry
// so adding a kind cannot silently leave it out of the wire tests. The store's own kinds come from
// the census seed (SeedStoreThroughItsWriters), and the result from a check result recorded here;
// a read resolves a result only once it opts in (WithResultNodes).
func nodeLoadFixture(t *testing.T) (*store.Store, []edgeRow) {
	t.Helper()
	database := newBacklinkFixture(t).database
	SeedStoreThroughItsWriters(t, t.Context(), database)
	ids := map[string]string{
		"artifact":      `select id::text from artifacts order by ref_key limit 1`,
		"ask":           `select id::text from asks where issue_key = 'CORE-1' order by id limit 1`,
		"ask_block":     `select node_id from ask_blocks where position = 0 order by node_id limit 1`,
		"block":         `select node_id from document_blocks order by node_id limit 1`,
		"comment":       `select id::text from comments where issue_key = 'CORE-1' order by id limit 1`,
		"comment_block": `select node_id from comment_blocks where position = 0 order by node_id limit 1`,
		"component":     `select 'CORE/core'::text`,
		"issue":         `select 'CORE-1'::text`,
		"message":       `select id::text from messages where issue_key = 'CORE-1' order by id limit 1`,
		"message_block": `select node_id from message_blocks where position = 0 order by node_id limit 1`,
		"page":          `select id from graph_nodes where kind = 'page' and state = 'live' order by id limit 1`,
		"person":        `select id from graph_nodes where kind = 'person' and state = 'live' order by id limit 1`,
		"role":          `select id from graph_nodes where kind = 'role' and state = 'live' order by id limit 1`,
		"session":       `select id from graph_nodes where kind = 'session' and state = 'live' order by id limit 1`,
		"constraint":    `select id from graph_nodes where kind = 'constraint' and state = 'live' order by id limit 1`,
		"interaction":   `select id from graph_nodes where kind = 'interaction' and state = 'live' order by id limit 1`,
		"lens":          `select id from graph_nodes where kind = 'lens' and state = 'live' order by id limit 1`,
		"lens_block":    `select id from graph_nodes where kind = 'block' and id like 'lens/%' and state = 'live' order by id limit 1`,
		"lens_kind":     `select id from graph_nodes where kind = 'lens_kind' and state = 'live' order by id limit 1`,
		"risk":          `select id from graph_nodes where kind = 'risk' and state = 'live' order by id limit 1`,
		ResultNodeKind: `insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
			check_sha256, role, commit_sha, verdict, actor)
			select 'CORE-1', 'CORE-1', a.id, 'k1', 1, 'sha', 'tester', repeat('a', 40), 'pass', '{"kind":"user","id":"alice"}'
			from artifacts a order by a.ref_key limit 1
			returning id::text`,
	}
	kinds := slices.Sorted(maps.Keys(ids))
	if !slices.Equal(kinds, nodeKinds) {
		t.Fatalf("fixture kinds %v, want registry loaders %v", kinds, nodeKinds)
	}
	var edges []edgeRow
	for _, kind := range kinds {
		var id string
		if err := database.Pool.QueryRow(t.Context(), ids[kind]).Scan(&id); err != nil {
			t.Fatalf("seed id for %s: %v", kind, err)
		}
		edges = append(edges, edgeRow{otherKind: kind, otherID: id})
	}
	return database, edges
}

func TestTheBlockNodeLoadProbesItsIndexUnderAGenericPlan(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	_, refKey := seedNodeLoadBlocks(t, database)
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	ids := []string{refKey + "#b1", refKey + "#b4000", refKey + "#b8001"}
	capture := &statementRecorder{Queryer: conn}
	if _, err := resolveNodes(ctx, capture, model.Actor{}, false, []edgeRow{
		{otherKind: "block", otherID: ids[0]}, {otherKind: "block", otherID: ids[1]}, {otherKind: "block", otherID: ids[2]},
	}); err != nil {
		t.Fatal(err)
	}
	array := textArrayLiteral(ids)
	plan := explaintest.AnalyzedGenericPlan(t, ctx, conn, "block_node_load", capture.statements[0].sql,
		[]string{"text[]", "jsonb"}, []string{array, "null"})
	var probes float64
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Type == "Seq Scan" && node.Loops > 0 {
			t.Errorf("the generic plan scanned %s whole\n%s", node.Relation, explaintest.Outline(t, plan))
		}
		if node.Relation == "document_blocks" && node.Loops > 0 {
			if node.Type != "Index Scan" || node.Index != "document_blocks_node_id" || !strings.Contains(node.IndexCond, "node_id = ") {
				t.Errorf("block rows were not read by node_id: %s\n%s", node, explaintest.Outline(t, plan))
			} else {
				probes += node.Loops
			}
		}
	}
	if probes != float64(len(ids)) {
		t.Errorf("%g index probes for %d ids\n%s", probes, len(ids), explaintest.Outline(t, plan))
	}
}

func TestTheBlockFirstVersionProbeReadsOnlyItsIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	artifact, _ := seedNodeLoadBlocks(t, database)
	if _, err := database.Pool.Exec(ctx, `vacuum analyze document_block_texts`); err != nil {
		t.Fatal(err)
	}
	probe := `select first.* from (select $1::uuid as artifact, $2::text as block) b ` + blockFirstVersion("first", "b.artifact", "b.block")
	plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, probe, nil, artifact, "b1")
	found := false
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation == "document_block_texts" && node.Loops > 0 {
			found = true
			if node.Type != "Index Only Scan" || node.Index != "document_block_texts_first_version" || node.HeapFetches != 0 {
				t.Errorf("first-version probe read %s with %g heap fetches\n%s", node, node.HeapFetches, explaintest.Outline(t, plan))
			}
		}
	}
	if !found {
		t.Fatalf("first-version probe did not run\n%s", explaintest.Outline(t, plan))
	}
}

func seedNodeLoadBlocks(t *testing.T, database *store.Store) (artifact, refKey string) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	createReferenceProject(t, tx, "NODELOAD")
	artifact, refKey = createReferenceArtifact(t, tx, "", "NODELOAD", "many-md")
	execFixture(t, tx, "seed 8,001 blocks", `insert into document_blocks
		(artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		select $1::uuid, 'b' || n, $2 || '#b' || n, 'paragraph', 'sum', 'excerpt', 2, now()
		from generate_series(1, 8001) n`, artifact, refKey)
	execFixture(t, tx, "seed visibility rows for the blocks", `insert into graph_nodes
		(kind, id, supertag, visibility, state, made_at, made_by, source_event)
		select 'block', node_id, 'block', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0
		from document_blocks`)
	execFixture(t, tx, "seed first-version text and a removal", `insert into document_block_texts
		(artifact_id, block_id, version, text)
		select artifact_id, block_id, v, case when v = 2 then repeat(excerpt, 500) end
		from document_blocks cross join generate_series(1, 2) v`)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze document_blocks, graph_nodes`); err != nil {
		t.Fatal(err)
	}
	return artifact, refKey
}
