package refs

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// graphArmParts are the tests that share the proof of the view's arms, each with the tables whose arms it takes.
var graphArmParts = map[string][]string{
	"TestGraphReferenceVisibilityOfCommentArms": {"comments"},
	"TestGraphReferenceVisibilityOfPostArms":    {"ask_followers", "asks", "issue_links", "issues", "messages", "refs"},
	"TestGraphReferenceVisibilityOfStoreArms": {
		"artifacts", "component_depends", "components", "graph_tuples", "issue_component_members",
	},
	"TestGraphReferenceVisibilityOfBlockArms": {
		"ask_block_refs", "ask_blocks", "block_refs", "comment_block_refs", "comment_blocks", "document_blocks", "message_block_refs", "message_blocks",
	},
}

func TestGraphReferenceVisibilityOfCommentArms(t *testing.T) { requireGraphArmsHeld(t) }
func TestGraphReferenceVisibilityOfPostArms(t *testing.T)    { requireGraphArmsHeld(t) }
func TestGraphReferenceVisibilityOfStoreArms(t *testing.T)   { requireGraphArmsHeld(t) }
func TestGraphReferenceVisibilityOfBlockArms(t *testing.T)   { requireGraphArmsHeld(t) }

func TestEveryArmOfTheGraphViewStandsInOnePart(t *testing.T) {
	t.Parallel()
	database, arms := openGraphArms(t)
	var definition string
	if err := database.Pool.QueryRow(t.Context(), `select pg_get_viewdef('graph_edges'::regclass, true)`).Scan(&definition); err != nil {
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

	parts, tables := map[string][]string{}, map[string]bool{}
	for part, held := range graphArmParts {
		for _, table := range held {
			parts[table] = append(parts[table], part)
		}
	}
	for _, arm := range arms {
		tables[arm.Table] = true
	}
	for table := range tables {
		if len(parts[table]) != 1 {
			t.Errorf("the arms over %s stand in the parts %v, want one", table, parts[table])
		}
	}
	for table, held := range parts {
		if !tables[table] {
			t.Errorf("%v takes the arms over %s, and the view has none", held, table)
		}
	}
}

// openGraphArms opens a database that holds the shared arms, whose rows are written once for all the parts.
func openGraphArms(t *testing.T) (*store.Store, []refstest.GraphArmFixture) {
	t.Helper()
	database := storetest.OpenFilled(t, storetest.Filled{
		Key: "the arms of graph_edges (openGraphArms)",
		Fill: func(ctx context.Context, database *store.Store) error {
			graphArms = refstest.SeedGraphArms(t, database)
			_, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee, visibility) values ('ARMHIDDEN', 'Hidden arm endpoints', 'alice', 'private')`)
			return err
		},
	})
	return database, graphArms
}

// graphArms are the arms of the template that openGraphArms fills once.
var graphArms []refstest.GraphArmFixture

func requireGraphArmsHeld(t *testing.T) {
	t.Helper()
	t.Parallel()
	tables, found := graphArmParts[t.Name()]
	if !found {
		t.Fatalf("graphArmParts gives %s no arm", t.Name())
	}
	ctx := context.Background()
	database, arms := openGraphArms(t)
	request := storetest.Request(t, database)
	alice := model.Actor{Kind: "user", ID: "alice"}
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
		if !slices.Contains(tables, arm.Table) {
			continue
		}
		t.Run(fmt.Sprintf("arm-%02d/%s/%s", index+1, arm.Table, arm.Kind), func(t *testing.T) {
			var sourceRLS bool
			if err := database.Pool.QueryRow(ctx, `select relrowsecurity from pg_class where oid = ('public.' || $1)::regclass`, arm.Table).Scan(&sourceRLS); err != nil {
				t.Fatal(err)
			}
			t.Logf("source table %s raw RLS present=%t", arm.Table, sourceRLS)
			source, found, err := Node(ctx, database.Pool, alice, arm.FromKind, arm.FromID, false)
			if err != nil || !found {
				t.Fatalf("source endpoint of %+v is not resolvable: found=%t %v", arm, found, err)
			}
			target, found, err := Node(ctx, database.Pool, alice, arm.ToKind, arm.ToID, true)
			if err != nil || !found {
				t.Fatalf("target endpoint of %+v is not resolvable: found=%t %v", arm, found, err)
			}
			ends := []string{"source", "target"}
			if arm.OnItsOwnItem() {
				ends = []string{"both"}
			}
			for _, end := range ends {
				t.Run(end, func(t *testing.T) {
					if end != "target" {
						hideArmEndpoint(t, database, arm.FromKind, arm.FromID)
					}
					if end != "source" {
						hideArmEndpoint(t, database, arm.ToKind, arm.ToID)
					}
					for _, reader := range readers {
						t.Run(reader.name, func(t *testing.T) {
							t.Parallel()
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
								edges, err := Edges(read, tx, alice, query)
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
							// Hiding an end changes the key of its node alone, and a count reads the keys of the link, which
							// follow the key of a source that moves: TestABacklinkCountLeavesOutEachHiddenSourceOfALink.
							if reader.want || end != "source" {
								requireArmCounted(t, read, tx, alice, arm, reader.want)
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

// requireArmCounted compares the count of the arm's target with the view's own for a reader who sees both ends, and with
// nothing for one from whom the target is hidden.
func requireArmCounted(t *testing.T, ctx context.Context, tx pgx.Tx, who model.Actor, arm refstest.GraphArmFixture, seen bool) {
	t.Helper()
	count := func(excluded []string) int {
		counts, err := countedByATest(ctx, tx, who, arm.ToKind, []string{arm.ToID}, excluded)
		if err != nil {
			t.Fatal(err)
		}
		return counts[arm.ToID]
	}
	total := count(nil)
	if !seen {
		if total != 0 {
			t.Errorf("hidden target count=%d, want 0", total)
		}
		return
	}
	var id string
	var expected int
	if err := tx.QueryRow(ctx, refstest.ViewBacklinkCountSQL("graph_edges", arm.ToKind, false),
		arm.ToKind, []string{arm.ToID}, ResolvableKinds()).Scan(&id, &expected); err != nil {
		t.Fatal(err)
	}
	if total != expected {
		t.Errorf("backlink count=%d, want the live view's exact %d", total, expected)
	}
	if ofKind := total - count([]string{arm.Kind}); ofKind <= 0 {
		t.Errorf("authorized %s count=%d, want the seeded arm", arm.Kind, ofKind)
	}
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

// A person can type the address of something that does not exist. Such a mention stands for a reader from whom no project
// is hidden, and stays out of sight for anybody else, to whom a missing row and a hidden one have to look alike.
func TestAMentionOfNothingIsListedToAReaderOfEveryProjectAlone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	seed, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer seed.Rollback(ctx)
	for _, project := range []string{"CITE", "KNOWN", "HIDE"} {
		createReferenceProject(t, seed, project)
		createReferenceIssue(t, seed, project+"-1", project)
	}
	document, documentKey := createReferenceArtifact(t, seed, "KNOWN-1", "KNOWN", "spec")
	ask, comment, message := uuid.NewString(), uuid.NewString(), uuid.NewString()
	insertItemWithID(t, seed, ItemAsk, ask, "KNOWN-1")
	insertItemWithID(t, seed, ItemComment, comment, "KNOWN-1")
	insertItemWithID(t, seed, ItemMessage, message, "KNOWN-1")
	result, handoff, lens, none := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, row := range []struct {
		sql  string
		args []any
	}{
		{`update projects set visibility = 'private', owner = 'alice' where key = 'HIDE'`, nil},
		{`insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ($1::uuid, 'b1', $2 || '#b1', 'paragraph', 'sha', 'excerpt', 1, now())`, []any{document, documentKey}},
		{`insert into ask_blocks (ask_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
			values ($1::uuid, 'b1', 'ask/' || $1 || '#b1', 0, 'paragraph', 'sha', 'excerpt', 1, now())`, []any{ask}},
		{`insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
			values ($1::uuid, 'b1', 'comment/' || $1 || '#b1', 0, 'paragraph', 'sha', 'excerpt', 1, now())`, []any{comment}},
		{`insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
			values ($1::uuid, 'b1', 'message/' || $1 || '#b1', 0, 'paragraph', 'sha', 'excerpt', now(), now())`, []any{message}},
		{`insert into handoffs (id, issue_key, phase, version, body, author)
			values ($1::uuid, 'KNOWN-1', 'plan', 1, '{}', '{"kind":"user","id":"alice"}')`, []any{handoff}},
		{`insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
			values ($1::uuid, 'KNOWN-1', 'KNOWN-1', $2::uuid, 'b1', 1, 'sha', '', repeat('a', 40), 'pass', '{"kind":"user","id":"alice"}')`, []any{result, document}},
		{`set local session_replication_role = replica`, nil},
		{`insert into components (project_key, id, title, prose, snapshot_id, source_id) values ('KNOWN', 'api', 'API', 'The API.', 1, 1)`, nil},
		{`set local session_replication_role = origin`, nil},
	} {
		if _, err := seed.Exec(ctx, row.sql, row.args...); err != nil {
			t.Fatalf("%s: %v", row.sql, err)
		}
	}
	reserveForAuthor(t, seed, "lens", lens)

	type standing int
	const (
		stands standing = iota
		missing
		hidden
		reserved
	)
	targets := []struct {
		kind, id string
		standing standing
	}{
		{"issue", "KNOWN-1", stands}, {"issue", "KNOWN-9", missing}, {"issue", "HIDE-1", hidden},
		{"artifact", documentKey, stands}, {"artifact", "KNOWN-1/none", missing},
		{"ask", ask, stands}, {"ask", none, missing},
		{"comment", comment, stands}, {"comment", none, missing},
		{"message", message, stands}, {"message", none, missing},
		{"component", "KNOWN/api", stands}, {"component", "KNOWN/none", missing},
		{"result", result, stands}, {"result", none, missing},
		{"project", "KNOWN", stands}, {"project", "NONE", missing}, {"project", "HIDE", hidden},
		{"handoff", handoff, stands}, {"handoff", none, missing},
		{"block", documentKey + "#b1", stands}, {"block", "KNOWN-1/none#b1", missing},
		{"ask_block", "ask/" + ask + "#b1", stands}, {"ask_block", "ask/" + none + "#b1", missing},
		{"comment_block", "comment/" + comment + "#b1", stands}, {"comment_block", "comment/" + none + "#b1", missing},
		{"message_block", "message/" + message + "#b1", stands}, {"message_block", "message/" + none + "#b1", missing},
		{"lens", lens, reserved},
	}
	for _, target := range targets {
		insertReference(t, seed, "issue", "CITE-1", target.kind, target.id)
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	const listed = `select exists (select 1 from graph_edges
		where from_kind = 'issue' and from_id = 'CITE-1' and to_kind = $1 and to_id = $2)`
	every, outside := []string{"CITE", "HIDE", "KNOWN"}, []string{"CITE", "KNOWN"}
	request := storetest.Request(t, database)
	for _, reader := range []struct {
		name   string
		viewer store.Viewer
		sees   map[standing]bool
	}{
		{"the author, who sees every project", store.Viewer{Person: "alice", Open: true, Sees: every},
			map[standing]bool{stands: true, missing: true, hidden: true, reserved: true}},
		{"a full member who sees every project", store.Viewer{Person: "bob", Open: true, Sees: every},
			map[standing]bool{stands: true, missing: true, hidden: true}},
		{"a limited member of every project", store.Viewer{Person: "bob", Sees: every},
			map[standing]bool{stands: true, hidden: true}},
		{"a full member outside one project", store.Viewer{Person: "bob", Open: true, Sees: outside}, map[standing]bool{stands: true}},
		{"a limited member outside one project", store.Viewer{Person: "bob", Sees: outside}, map[standing]bool{stands: true}},
	} {
		t.Run(reader.name, func(t *testing.T) {
			read := store.WithViewer(ctx, reader.viewer)
			who := VisibilityArg(model.Actor{Kind: "user", ID: reader.viewer.Person})
			for _, target := range targets {
				var edge, node bool
				if err := request.Pool.QueryRow(read, listed, target.kind, target.id).Scan(&edge); err != nil {
					t.Fatalf("read the edge to %s %s: %v", target.kind, target.id, err)
				}
				predicate, args := VisibleKind(target.kind, "$1::text", "$2"), []any{target.id}
				if _, held := registered(target.kind); !held {
					predicate = visibleWhere(`'`+target.kind+`'`, "$1::text", "true")
				}
				if strings.Contains(predicate, "$2") {
					args = append(args, who)
				}
				if err := request.Pool.QueryRow(read, `select `+predicate, args...).Scan(&node); err != nil {
					t.Fatalf("read the visibility of %s %s: %v", target.kind, target.id, err)
				}
				want := reader.sees[target.standing]
				// The view reads no node's visibility: the statement that reads the view holds a node to its author.
				wantEdge := want || target.standing == reserved && reader.viewer.Open
				if edge != wantEdge || node != want {
					t.Errorf("%s %s: the view lists it=%t, want %t, and the statement's predicate answers %t, want %t", target.kind, target.id, edge, wantEdge, node, want)
				}
			}
		})
	}

	t.Run("the view before this one", func(t *testing.T) {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		unique := strings.ReplaceAll(uuid.NewString(), "-", "")
		login, limited := pgx.Identifier{"graph_read_" + unique}.Sanitize(), pgx.Identifier{"graph_limited_" + unique}.Sanitize()
		for _, role := range []string{login, limited} {
			if _, err := tx.Exec(ctx, `create role `+role+` nologin nosuperuser nobypassrls;
				grant `+role+` to current_user with set true;
				grant usage on schema public to `+role+`;
				grant select on all tables in schema public to `+role); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := tx.Exec(ctx, `grant dispatch_row_limited to `+limited); err != nil {
			t.Fatal(err)
		}
		asRole := func(role string, read func()) {
			t.Helper()
			if _, err := tx.Exec(ctx, `set local role `+role); err != nil {
				t.Fatal(err)
			}
			read()
			if _, err := tx.Exec(ctx, `set local role none`); err != nil {
				t.Fatal(err)
			}
		}
		rows := func(role string) (edges []string) {
			t.Helper()
			asRole(role, func() {
				if err := tx.QueryRow(ctx, `select array_agg(to_jsonb(g)::text order by to_jsonb(g)::text) from graph_edges g`).Scan(&edges); err != nil {
					t.Fatalf("read the view as %s, which is no request: %v", role, err)
				}
			})
			return edges
		}
		// The role none is the owner, which an older build works as while everything is public.
		roles, after := []string{"none", login, limited}, map[string][]string{}
		for _, role := range roles {
			after[role] = rows(role)
		}
		down, err := fs.ReadFile(store.Migrations(), "migrations/20261227055638_shared_catalogue_graph_edges.down.sql")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, string(down)); err != nil {
			t.Fatalf("put the view before this one back: %v", err)
		}
		for _, role := range roles {
			if before := rows(role); len(before) < len(targets) || !slices.Equal(after[role], before) {
				t.Errorf("%s, which is no request, reads %d edges, and read %d before, want the same rows", role, len(after[role]), len(before))
			}
		}
		asRole(store.RequestRole, func() {
			if err := store.SetViewer(ctx, tx, store.Viewer{Person: "bob", Open: true, Sees: every}); err != nil {
				t.Fatal(err)
			}
			for _, target := range []struct {
				kind, id string
				want     bool
			}{{"issue", "KNOWN-9", false}, {"lens", lens, true}} {
				var edge bool
				if err := tx.QueryRow(ctx, listed, target.kind, target.id).Scan(&edge); err != nil {
					t.Fatal(err)
				}
				if edge != target.want {
					t.Errorf("the view before this one lists %s %s=%t, want %t", target.kind, target.id, edge, target.want)
				}
			}
		})
	})
}
