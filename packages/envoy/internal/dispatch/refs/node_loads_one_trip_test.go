package refs

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type oneByOne struct{ store.Queryer }

type txInOneTrip struct {
	pgx.Tx
	pool *store.Pool
}

func (t txInOneTrip) SendBatchInOneTrip(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	return t.pool.SendTxBatchInOneTrip(ctx, t.Tx, batch)
}

func oneRecordedConnection(t *testing.T, database *store.Store, parameters map[string]string) (*store.Pool, *storetest.SentStatements) {
	t.Helper()
	sent := &storetest.SentStatements{}
	pool := storetest.SentStore(t, database, sent, storetest.SentStoreWithMaxConns(1), func(config *pgxpool.Config) {
		config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
		maps.Copy(config.ConnConfig.RuntimeParams, parameters)
	}).Pool
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("open the recorded connection: %v", err)
	}
	conn.Release()
	return pool, sent
}

func requireOneRoundTrip(t *testing.T, sent *storetest.SentStatements, from int, warm bool, loads int, what string) []storetest.SentStatement {
	t.Helper()
	var ran []storetest.SentStatement
	executing, preparing, loaded := 0, 0, 0
	for _, trip := range sent.RoundTripsSince(from) {
		if len(trip.Statements) == 0 {
			preparing++
			continue
		}
		executing++
		ran = append(ran, trip.Statements...)
		for _, statement := range trip.Statements {
			if statement.SQL != planForItsValues && statement.SQL != planAsTheSession {
				loaded++
			}
		}
	}
	if executing != 1 || loaded != loads {
		t.Errorf("%s: %d node loads ran in %d round trips, want %d in one", what, loaded, executing, loads)
	}
	if warm && preparing != 0 {
		t.Errorf("%s: a connection that holds the texts prepared them again in %d round trips", what, preparing)
	}
	if blind := sent.Blind(); len(blind) != 0 {
		t.Fatalf("%s: the recorder could not read the wire: %v", what, blind)
	}
	return ran
}

func resolvedOneByOne(t *testing.T, ctx context.Context, q store.Queryer, who model.Actor, byRefKey bool, rows []edgeRow) map[[2]string]resolvedNode {
	t.Helper()
	nodes := map[[2]string]resolvedNode{}
	for _, row := range rows {
		one, err := resolveNodes(ctx, oneByOne{q}, who, byRefKey, allScopes, []edgeRow{row})
		if err != nil {
			t.Fatalf("resolve %s %s alone: %v", row.otherKind, row.otherID, err)
		}
		maps.Copy(nodes, one)
	}
	return nodes
}

func requireSameNodes(t *testing.T, what string, got, want map[[2]string]resolvedNode, rows []edgeRow) {
	t.Helper()
	for _, row := range rows {
		key := [2]string{row.otherKind, row.otherID}
		one, found := got[key]
		alone, held := want[key]
		if found != held || !reflect.DeepEqual(one, alone) {
			t.Errorf("%s: %s %s resolves to %+v (%t), and alone to %+v (%t)", what, key[0], key[1], one, found, alone, held)
		}
	}
}

var oneTripReaders = []statementReader{
	{"the server", model.ServerReader},
	{"alice, who sees both projects", accessInsider},
	{"bob, who sees one project", accessOutsider},
	{"erin, a restricted member who sees both projects", restrictedInsider},
	{"frank, a restricted member who sees one project", restrictedOutsider},
}

func TestEveryNodeKindLoadsInOneRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := WithResultNodes(t.Context())
	database := storetest.Open(t)
	seedNodeAccess(t, ctx, database.Pool)
	pool, sent := oneRecordedConnection(t, database, nil)
	for _, byRefKey := range []bool{true, false} {
		kinds := map[string]bool{}
		var rows []edgeRow
		for _, kindCase := range nodeAccessCases() {
			if kindCase.kind == graphstore.KindArtifact && kindCase.byRefKey != byRefKey {
				continue
			}
			kinds[kindCase.kind] = true
			rows = append(rows, edgeRowsAt(kindCase.kind, slices.Concat(kindCase.hidden, kindCase.readable))...)
		}
		if held := slices.Sorted(maps.Keys(kinds)); !slices.Equal(held, nodeKinds) {
			t.Fatalf("the rows hold the kinds %v, and the registry resolves %v", held, nodeKinds)
		}
		for _, reader := range oneTripReaders {
			what := fmt.Sprintf("%s, documents by ref_key %t", reader.name, byRefKey)
			want := resolvedOneByOne(t, ctx, database.Pool, reader.who, byRefKey, rows)
			for _, warm := range []bool{false, true} {
				before := sent.RoundTripCount()
				got, err := resolveNodes(ctx, pool, reader.who, byRefKey, allScopes, rows)
				if err != nil {
					t.Fatalf("%s: %v", what, err)
				}
				requireOneRoundTrip(t, sent, before, warm, len(kinds), what)
				requireSameNodes(t, what, got, want, rows)
			}
		}
	}
}

func seedPlacesOfALens(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	const alice = `'{"kind":"user","id":"alice"}'`
	seedInOneTransaction(t, ctx, pool, "places of a lens", []struct{ what, statement string }{
		{"create the documents", `insert into artifacts (issue_key, project_key, slug, name, kind, created_by) values
			('PUB-2', 'PUB', 'retired', 'retired', 'doc', ` + alice + `),
			('PRIV-2', 'PRIV', 'retired', 'retired', 'doc', ` + alice + `),
			('PUB-2', 'PUB', 'retired-deleted', 'retired-deleted', 'doc', ` + alice + `),
			('PUB-2', 'PUB', 'retired-held', 'retired-held', 'doc', ` + alice + `),
			('PUB-2', 'PUB', 'deleted', 'deleted', 'doc', ` + alice + `)`},
		{"version one of them", `insert into artifact_versions (artifact_id, number, authors)
			select id, 1, '[{"kind":"user","id":"alice"}]' from artifacts where ref_key = 'PUB-2/retired-held'`},
		{"index a block of the deleted one", `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select id, 'b1', ref_key || '#b1', 'paragraph', 'sha', 'Block of ' || slug, 1, now() from artifacts where ref_key = 'PUB-2/deleted'`},
		{"retire documents", `insert into artifact_retirements (artifact_id) select id from artifacts where slug like 'retired%'`},
		{"delete documents", `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
			select id, now(), ` + alice + `, 1 from artifacts where slug in ('deleted', 'retired-deleted')`},
		{"record the text of a removed block of a comment", `insert into comment_block_texts (comment_id, block_id, revision, text) values
			('` + accessPublicComment + `', 'b2', 1, 'A block an edit removed'), ('` + accessPublicComment + `', 'b2', 2, null)`},
	})
}

func TestARetiredDocumentsAddressResolvesToItsIssueInTheOneRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	seedNodeAccess(t, ctx, database.Pool)
	seedPlacesOfALens(t, ctx, database.Pool)
	pool, sent := oneRecordedConnection(t, database, nil)
	rows := edgeRowsAt(graphstore.KindArtifact, []string{"PUB-2/retired", "PRIV-2/retired", "PUB-2/retired-deleted", "PUB-2/deleted", "PUB-1/open"})
	for _, reader := range oneTripReaders {
		for _, warm := range []bool{false, true} {
			before := sent.RoundTripCount()
			nodes, err := resolveNodes(ctx, pool, reader.who, true, allScopes, rows)
			if err != nil {
				t.Fatalf("%s: %v", reader.name, err)
			}
			requireOneRoundTrip(t, sent, before, warm, 1, reader.name)
			issues := resolvedOneByOne(t, ctx, database.Pool, reader.who, true, edgeRowsAt(graphstore.KindIssue, []string{"PUB-2", "PRIV-2"}))
			for _, issue := range []string{"PUB-2", "PRIV-2"} {
				node, found := nodes[[2]string{graphstore.KindArtifact, issue + "/retired"}]
				want, seen := issues[[2]string{graphstore.KindIssue, issue}]
				if seen {
					if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where ref_key = $1`, issue+"/retired").Scan(&want.retiredDocument); err != nil {
						t.Fatalf("read the id of %s's retired document: %v", issue, err)
					}
				}
				if found != seen || !reflect.DeepEqual(node, want) {
					t.Errorf("%s: the retired document of %s resolves to %+v (%t), want its issue with the document's id, %+v (%t)", reader.name, issue, node, found, want, seen)
				}
			}
			for _, address := range []string{"PUB-2/retired-deleted", "PUB-2/deleted"} {
				if node := nodes[[2]string{graphstore.KindArtifact, address}]; node.Kind != graphstore.KindArtifact || node.DeletedAt == nil {
					t.Errorf("%s: the deleted document %s resolves to %+v, want the document and its deleted mark", reader.name, address, node)
				}
			}
		}
	}
}

type lensPlace struct{ kind, id, loads string }

func requirePlaceableKinds(t *testing.T, ctx context.Context, pool *store.Pool) []string {
	t.Helper()
	var rows []edgeRow
	for _, kindCase := range nodeAccessCases() {
		rows = append(rows, edgeRowsAt(kindCase.kind, slices.Concat(kindCase.hidden, kindCase.readable))...)
	}
	placeable := map[string]bool{}
	for _, kind := range standingKinds {
		placeable[kind] = true
	}
	for key, node := range resolvedOneByOne(t, WithResultNodes(ctx), pool, model.ServerReader, true, rows) {
		if node.IssueKey != nil {
			placeable[key[0]] = true
		}
	}
	unplaceable := slices.DeleteFunc(slices.Clone(nodeKinds), func(kind string) bool { return placeable[kind] })
	want := []string{"component", graphstore.KindInteraction, graphstore.KindLensKind, graphstore.KindPage, graphstore.KindPerson, graphstore.KindRole, graphstore.KindSession}
	if !slices.Equal(unplaceable, want) {
		t.Fatalf("no node of the kinds %v is under an issue, want %v: a lens is written only on a node under its issue, so its loader names no parent of these", unplaceable, want)
	}
	return slices.Sorted(maps.Keys(placeable))
}

func lensPlaces(placeable []string) []lensPlace {
	var places []lensPlace
	for _, kindCase := range nodeAccessCases() {
		if kindCase.kind == graphstore.KindArtifact && !kindCase.byRefKey || !slices.Contains(placeable, kindCase.kind) {
			continue
		}
		for _, id := range slices.Concat(kindCase.hidden, kindCase.readable) {
			if kindCase.kind != graphstore.KindLensBlock {
				places = append(places, lensPlace{kindCase.kind, id, kindCase.kind})
			}
			if kindCase.kind == graphstore.KindLensBlock || slices.ContainsFunc(itemKinds, func(item ItemKind) bool { return item.BlockKind() == kindCase.kind }) {
				places = append(places, lensPlace{BlockNodeKind, id, kindCase.kind})
			}
		}
	}
	const nobodys = "acce5500-0000-4000-8000-0000000009ff"
	for _, others := range []struct {
		kind string
		ids  []string
	}{
		{graphstore.KindArtifact, []string{"PUB-2/retired", "PRIV-2/retired", "PUB-2/retired-deleted", "PUB-2/retired-held", "PUB-2/deleted", "PUB-1/none"}},
		{BlockNodeKind, []string{"PUB-2/deleted#b1", "PUB-1/open#none"}},
		{"comment_block", []string{"comment/" + accessPublicComment + "#b2", "comment/" + accessPublicDocComment + "#b2"}},
		{graphstore.KindIssue, []string{"PUB-404"}},
		{"comment", []string{nobodys, strings.ToUpper(accessPublicComment), "no-uuid"}},
		{"ask", []string{nobodys, strings.ToUpper(accessPublicAsk)}},
		{"message", []string{nobodys}},
		{ResultNodeKind, []string{nobodys, strings.ToUpper(accessPublicResult)}},
		{"supertag", []string{"lens"}},
		{"future_kind", []string{"one"}},
	} {
		for _, id := range others.ids {
			places = append(places, lensPlace{others.kind, id, others.kind})
		}
	}
	return places
}

func TestALensNamesItsParentAsTheParentsLoaderAnswersItInItsOneRoundTrip(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedNodeAccess(t, t.Context(), database.Pool)
	seedPlacesOfALens(t, t.Context(), database.Pool)
	places := map[string]lensPlace{}
	var lenses []edgeRow
	covered := map[string]bool{}
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	placeable := requirePlaceableKinds(t, t.Context(), database.Pool)
	for index, place := range lensPlaces(placeable) {
		lens := fmt.Sprintf("acce5500-0000-4000-8000-%012x", 0x1000+index)
		places[lens], covered[place.loads] = place, true
		lenses = append(lenses, edgeRow{otherKind: graphstore.KindLens, otherID: lens})
		execFixture(t, tx, "store a lens", `insert into graph_nodes (kind, id, supertag, project_key, visibility, state, made_at, made_by, source_event)
			values ('lens', $1, 'lens', 'PUB', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0)`, lens)
		execFixture(t, tx, "place the lens", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('lens', $1, 'part_of', $2, $3, now(), '{"kind":"user","id":"alice"}', 0, true)`, lens, place.kind, place.id)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, kind := range placeable {
		if !covered[kind] {
			t.Errorf("no lens stands on a %s", kind)
		}
	}
	pool, sent := oneRecordedConnection(t, database, nil)
	parentOf := func(ctx context.Context, who model.Actor, place lensPlace) (parent *model.NodeParent, pinned bool) {
		t.Helper()
		pin, err := PinnedParent(ctx, database.Pool, place.kind, place.id)
		if err != nil {
			t.Fatal(err)
		}
		if pin != nil {
			return pin, true
		}
		if slices.Contains(standingKinds, place.loads) {
			return &model.NodeParent{Kind: place.loads, ID: place.id, Ref: StoreRef(place.loads, place.id)}, false
		}
		loaded, err := resolveNodes(ctx, oneByOne{database.Pool}, who, true, noScopes, []edgeRow{{otherKind: place.loads, otherID: place.id}})
		if err != nil {
			t.Fatal(err)
		}
		node, found := loaded[[2]string{place.loads, place.id}]
		if !found {
			return nil, false
		}
		return &model.NodeParent{Kind: node.Kind, ID: node.ID, Ref: node.Ref}, false
	}
	requireParents := func(t *testing.T) {
		t.Helper()
		for _, results := range []bool{true, false} {
			ctx := t.Context()
			if results {
				ctx = WithResultNodes(ctx)
			}
			for _, reader := range oneTripReaders {
				what := fmt.Sprintf("%s, results %t", reader.name, results)
				for _, warm := range []bool{false, true} {
					before := sent.RoundTripCount()
					nodes, err := resolveNodes(ctx, pool, reader.who, true, allScopes, lenses)
					if err != nil {
						t.Fatalf("%s: %v", what, err)
					}
					requireOneRoundTrip(t, sent, before, warm, 1, what)
					named, unnamed := 0, 0
					for lens, place := range places {
						node, found := nodes[[2]string{graphstore.KindLens, lens}]
						if !found {
							t.Fatalf("%s: the lens on the %s %s resolves to nothing", what, place.kind, place.id)
						}
						want, pinned := parentOf(ctx, reader.who, place)
						if !reflect.DeepEqual(node.Parent, want) || (node.ParentVersion != nil) != pinned {
							t.Errorf("%s: the lens on the %s %s names %+v (version %v), want %+v (pinned %t)",
								what, place.kind, place.id, node.Parent, node.ParentVersion, want, pinned)
						}
						if want == nil {
							unnamed++
						} else {
							named++
						}
					}
					if named == 0 || unnamed == 0 {
						t.Errorf("%s: %d lenses name a parent and %d name none, so the comparison misses one", what, named, unnamed)
					}
				}
			}
		}
	}
	t.Run("the places as they stand", requireParents)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		select distinct kind, id, kind, 'author', 'live', now(), '{"kind":"user","id":"alice"}'::jsonb, 0
		from unnest($1::text[], $2::text[]) reserved (kind, id)
		on conflict (kind, id) do update set visibility = 'author', made_by = excluded.made_by
	`, []string{"issue", "artifact", "comment", "comment_block", "ask", "message_block", "result", "block"},
		[]string{"PUB-2", "PUB-1/open", accessPublicComment, "comment/" + accessPublicComment + "#b1", accessPublicAsk,
			"message/" + accessPublicMessage + "#b1", accessPublicResult, "PUB-1/open#b1"}); err != nil {
		t.Fatalf("reserve places for alice: %v", err)
	}
	t.Run("places reserved for alice", requireParents)
}

func TestAListOfBlocksPastTheKeptPlanJoinsTheOneRoundTripUnderAPlanOfItsOwn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	seedNodeAccess(t, ctx, database.Pool)
	if _, err := database.Pool.Exec(ctx, `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		select $1::uuid, 'n' || n, 'PUB-1/open#n' || n, 'paragraph', 'sha', 'Block ' || n, 1, now() from generate_series(1, $2::int) n`,
		accessPublicDocument, blockNodesKeptPlan+1); err != nil {
		t.Fatalf("index the blocks: %v", err)
	}
	rows := []edgeRow{
		{otherKind: graphstore.KindIssue, otherID: "PUB-1"},
		{otherKind: "comment", otherID: accessPublicComment},
		{otherKind: ItemComment.BlockKind(), otherID: "comment/" + accessPublicComment + "#b1"},
	}
	for n := range blockNodesKeptPlan + 1 {
		rows = append(rows, edgeRow{otherKind: BlockNodeKind, otherID: fmt.Sprintf("PUB-1/open#n%d", n+1)})
	}
	const sessions = "force_generic_plan"
	pool, sent := oneRecordedConnection(t, database, map[string]string{"plan_cache_mode": sessions})
	for _, reader := range oneTripReaders {
		want := resolvedOneByOne(t, ctx, database.Pool, reader.who, false, rows)
		for _, warm := range []bool{false, true} {
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			before := sent.RoundTripCount()
			got, err := resolveNodes(ctx, txInOneTrip{tx, pool}, reader.who, false, allScopes, rows)
			if err != nil {
				t.Fatalf("%s: %v", reader.name, err)
			}
			ran := requireOneRoundTrip(t, sent, before, warm, 4, reader.name)
			requireSameNodes(t, reader.name, got, want, rows)
			for _, load := range []struct{ name, holds string }{
				{"block", blockNodesDescribedPredicate},
				{"comment block", "from comment_blocks b\n\t\tjoin comments t"},
			} {
				at := slices.IndexFunc(ran, func(statement storetest.SentStatement) bool { return strings.Contains(statement.SQL, load.holds) })
				if at < 1 || !strings.Contains(ran[at-1].SQL, "force_custom_plan") {
					t.Errorf("%s: the %s loader's statement %d does not run under a plan of its own", reader.name, load.name, at)
				}
				if at+1 >= len(ran) || ran[at+1].SQL != planAsTheSession {
					t.Errorf("%s: the session's plan mode does not come back after the %s loader's statement %d", reader.name, load.name, at)
				}
			}
			var after string
			if err := tx.QueryRow(ctx, `select current_setting('plan_cache_mode')`).Scan(&after); err != nil || after != sessions {
				t.Errorf("%s: the statements after the loads plan under %q (%v), want the session's %s", reader.name, after, err, sessions)
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
}
