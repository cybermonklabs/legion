package refs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// countsOfNoRoute are the kinds whose counts lose an index under row security and that no route asks for.
var countsOfNoRoute = []string{"artifact", "comment", "component", "message"}

// TestGraphReferenceVisibilityCoversEveryViewArm sends the counts that no route asks for under a recorder of its own, so
// the index check at the end of the process, which judges what the server sends, does not judge them. They are the
// counts of countsOfNoRoute, and an ask's with the edges that the ask lists and the Inbox leave out
// (AskBacklinkExclusions). A route that starts to ask for one of them has to take it out of here.
func TestGraphReferenceVisibilityCoversEveryViewArm(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	arms := refstest.SeedGraphArms(t, database)
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee, visibility) values ('ARMHIDDEN', 'Hidden arm endpoints', 'alice', 'private')`); err != nil {
		t.Fatal(err)
	}
	var definition string
	if err := database.Pool.QueryRow(ctx, `select pg_get_viewdef('graph_edges'::regclass, true)`).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	fixtureArms := map[refstest.GraphViewArm]int{}
	for _, arm := range arms {
		shape := refstest.GraphViewArm{Table: arm.Table, FromKind: arm.FromKind, Kind: arm.Kind, ToKind: arm.ToKind}
		switch arm.Table {
		case "refs":
			shape.FromKind, shape.Kind, shape.ToKind = "", "", ""
		case "graph_tuples":
			shape.Kind, shape.ToKind = "", ""
			if arm.FromKind != "lens_block" {
				shape.FromKind = ""
			}
		case "block_refs", "ask_block_refs", "comment_block_refs", "message_block_refs":
			shape.Kind, shape.ToKind = "", ""
		}
		fixtureArms[shape]++
	}
	liveArms := map[refstest.GraphViewArm]int{}
	for _, arm := range refstest.ParseGraphViewArms(t, definition) {
		liveArms[arm]++
	}
	if !maps.Equal(fixtureArms, liveArms) {
		t.Fatalf("graph arm multisets differ: fixture=%v live=%v", fixtureArms, liveArms)
	}

	request := storetest.Request(t, database)
	server := model.Actor{Kind: "user", ID: "alice", Viewer: model.ServerViewer}
	every, core := []string{"CORE", "ARMHIDDEN"}, []string{"CORE"}
	readers := []struct {
		name   string
		viewer store.Viewer
		want   bool
	}{
		{"authorized-full", store.Viewer{Sees: every, Person: "alice", Open: true}, true},
		{"authorized-limited", store.Viewer{Sees: every, Person: "alice"}, true},
		{"outside-full", store.Viewer{Sees: core, Person: "alice", Open: true}, false},
		{"outside-limited", store.Viewer{Sees: core, Person: "alice"}, false},
	}
	for index, arm := range arms {
		t.Run(fmt.Sprintf("arm-%02d/%s/%s", index+1, arm.Table, arm.Kind), func(t *testing.T) {
			var sourceRLS bool
			if err := database.Pool.QueryRow(ctx, `select relrowsecurity from pg_class where oid = ('public.' || $1)::regclass`, arm.Table).Scan(&sourceRLS); err != nil {
				t.Fatal(err)
			}
			t.Logf("source table %s raw RLS present=%t", arm.Table, sourceRLS)
			source, found, err := Node(ctx, database.Pool, server, arm.FromKind, arm.FromID, false)
			if err != nil || !found {
				t.Fatalf("source endpoint of %+v is not resolvable: found=%t %v", arm, found, err)
			}
			target, found, err := Node(ctx, database.Pool, server, arm.ToKind, arm.ToID, true)
			if err != nil || !found {
				t.Fatalf("target endpoint of %+v is not resolvable: found=%t %v", arm, found, err)
			}
			for _, end := range []string{"source", "target"} {
				t.Run(end, func(t *testing.T) {
					if end == "source" {
						hideArmEndpoint(t, database, arm.FromKind, arm.FromID)
					} else {
						hideArmEndpoint(t, database, arm.ToKind, arm.ToID)
					}
					authorizedOfKind := 0
					for readerIndex, reader := range readers {
						t.Run(reader.name, func(t *testing.T) {
							if readerIndex > 0 {
								t.Parallel()
							}
							observed := false
							read := store.WithRequestViewerObserverForTest(store.WithViewer(t.Context(), reader.viewer),
								func(_ context.Context, state store.RequestViewerStateForTest) {
									observed = true
									if state.Role != store.RequestRole || state.Viewer.Open != reader.viewer.Open ||
										state.Viewer.Person != reader.viewer.Person || !slices.Equal(state.Viewer.Sees, reader.viewer.Sees) {
										t.Errorf("ran as role %q viewer=%+v, want %q viewer=%+v: %s", state.Role, state.Viewer, store.RequestRole, reader.viewer, state.SQL)
									}
								})
							tx, err := request.Pool.Begin(read)
							if err != nil {
								t.Fatal(err)
							}
							defer tx.Rollback(read)
							var raw bool
							if err := tx.QueryRow(read, `select exists (select 1 from graph_edges
								where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = $4 and to_id = $5)`,
								arm.FromKind, arm.FromID, arm.Kind, arm.ToKind, arm.ToID).Scan(&raw); err != nil {
								t.Fatal(err)
							}
							if raw != reader.want {
								t.Errorf("raw graph_edges row present=%t, want %t", raw, reader.want)
							}
							for _, direction := range []string{"in", "out"} {
								query, other := Query{Direction: direction, Kind: arm.ToKind, ID: arm.ToID, Kinds: []string{arm.Kind}}, source
								if direction == "out" {
									query.Kind, query.ID, other = arm.FromKind, arm.FromID, target
								}
								edges, err := Edges(read, tx, actorOf(reader.viewer), query)
								if err != nil {
									t.Fatal(err)
								}
								listed := slices.ContainsFunc(edges, func(edge Edge) bool {
									return edge.Kind == arm.Kind && edge.Node.Kind == other.Kind && edge.Node.ID == other.ID
								})
								if listed != reader.want {
									t.Errorf("%s edge listed=%t, want %t: %+v", direction, listed, reader.want, edges)
								}
							}
							count := func(excluded []string) int {
								counted := read
								if slices.Contains(countsOfNoRoute, arm.ToKind) || arm.ToKind == "ask" && !slices.Equal(excluded, AskBacklinkExclusions) {
									counted, _ = storetest.WithOwnRequestStatements(read)
								}
								counts, err := BacklinkCounts(counted, tx, actorOf(reader.viewer), arm.ToKind, []string{arm.ToID}, excluded)
								if err != nil {
									t.Fatal(err)
								}
								return counts[arm.ToID]
							}
							requireAsTheView := func(counted int, excluded []string) {
								t.Helper()
								args := []any{arm.ToKind, []string{arm.ToID}, ResolvableKinds()}
								if len(excluded) > 0 {
									args = append(args, excluded)
								}
								var expectedID string
								var expectedCount int
								err := tx.QueryRow(read, refstest.ViewBacklinkCountSQL("graph_edges", arm.ToKind, len(excluded) > 0), args...).Scan(&expectedID, &expectedCount)
								if err != nil && err != pgx.ErrNoRows {
									t.Fatal(err)
								}
								if end == "target" && !reader.want {
									expectedCount = 0
								}
								if counted != expectedCount {
									t.Errorf("backlink count without %v=%d, want the live view's exact %d", excluded, counted, expectedCount)
								}
							}
							total := count(nil)
							requireAsTheView(total, nil)
							if arm.ToKind == "ask" {
								requireAsTheView(count(AskBacklinkExclusions), AskBacklinkExclusions)
							}
							ofKind := total - count([]string{arm.Kind})
							if reader.name == "authorized-full" {
								authorizedOfKind = ofKind
							}
							switch {
							case reader.want:
								if ofKind <= 0 {
									t.Errorf("authorized %s count=%d, want the seeded arm", arm.Kind, ofKind)
								}
							case end == "target":
								if total != 0 {
									t.Errorf("hidden target count=%d, want 0", total)
								}
							default:
								if ofKind >= authorizedOfKind {
									t.Errorf("hidden source %s count=%d, want fewer than the authorized %d", arm.Kind, ofKind, authorizedOfKind)
								}
							}
							var role string
							if err := tx.QueryRow(read, `select current_user::text`).Scan(&role); err != nil || role != store.RequestRole {
								t.Errorf("role after graph reads=%q, want %q: %v", role, store.RequestRole, err)
							}
							if !observed {
								t.Error("observed no request SQL")
							}
						})
					}
				})
			}
		})
	}
}

// actorOf is viewer as the actor of a read. AnyPrivate is set, or a full member's read binds no access clause
// (access.SeesEveryRow) and the test proves the row policies alone.
func actorOf(viewer store.Viewer) model.Actor {
	return model.Actor{Kind: "user", ID: viewer.Person, Viewer: &model.Viewer{
		Person: viewer.Person, Open: viewer.Open, Restricted: !viewer.Open, AnyPrivate: true, Sees: viewer.Sees,
	}}
}

func hideArmEndpoint(t *testing.T, database *store.Store, kind, id string) {
	t.Helper()
	stored := StoredKindOf(kind)
	asReplica := func(step func(context.Context, pgx.Tx) error) {
		ctx := context.Background()
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
				return err
			}
			return step(ctx, tx)
		}); err != nil {
			t.Fatalf("change the protection of %s/%s: %v", kind, id, err)
		}
	}
	var node string
	var project, owner *string
	var parties []string
	asReplica(func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select id, subject_project, owner, subject_parties from graph_nodes
			where kind = $1 and id = coalesce((select ref_key from artifacts where $1 = 'artifact' and artifacts.id::text = $2), $2)`,
			stored, id).Scan(&node, &project, &owner, &parties); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update graph_nodes set subject_project = 'ARMHIDDEN', owner = null, subject_parties = null
			where kind = $1 and id = $2`, stored, node)
		return err
	})
	t.Cleanup(func() {
		asReplica(func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update graph_nodes set subject_project = $3, owner = $4, subject_parties = $5
				where kind = $1 and id = $2`, stored, node, project, owner, parties)
			return err
		})
	})
}
