package refs

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestGraphReferenceVisibilityUsesCanonicalSourceAndRecordedGraphRows(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seed, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer seed.Rollback(ctx)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values
			('VOPEN', 'Visible', 'alice@d.example'), ('VHID', 'Hidden', 'alice@d.example')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values
			('VOPEN-1', 'VOPEN', 1, 'Visible source, hidden copy', '{"kind":"user","id":"alice"}', 'a'),
			('VOPEN-2', 'VOPEN', 2, 'Visible source, visible copy', '{"kind":"user","id":"alice"}', 'b'),
			('VOPEN-3', 'VOPEN', 3, 'Visible source, no copy', '{"kind":"user","id":"alice"}', 'c'),
			('VHID-1', 'VHID', 1, 'Hidden source, no copy', '{"kind":"user","id":"alice"}', 'a')`,
		`insert into refs (from_kind, from_id, to_kind, to_id, kind) values
			('issue', 'VOPEN-3', 'issue', 'VOPEN-1', 'mentions'),
			('issue', 'VOPEN-3', 'issue', 'VOPEN-2', 'mentions')`,
		`delete from graph_nodes where kind = 'issue' and id in ('VOPEN-1', 'VOPEN-2', 'VOPEN-3', 'VHID-1')`,
		`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event) values
			('issue', 'VOPEN-2', 'issue', 'project', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0)`,
		`set local session_replication_role = replica`,
		`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event,
			subject_project, target_project_keys, target_owner_required, target_parties,
			copied_project_keys, copied_owner_required, copied_parties) values
			('issue', 'VOPEN-1', 'issue', 'project', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0,
			 'VHID', '{}', false, '{}', '{}', false, '{}')`,
	} {
		if _, err := seed.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	var app, public bool
	if err := database.Pool.QueryRow(ctx, `
		select has_function_privilege('dispatch_app', 'public.dispatch_graph_node_recorded(text, text)', 'execute'),
		       exists (select 1 from pg_proc p cross join lateral aclexplode(p.proacl) acl
		               where p.oid = 'public.dispatch_graph_node_recorded(text, text)'::regprocedure and acl.grantee = 0)
	`).Scan(&app, &public); err != nil {
		t.Fatal(err)
	}
	if !app || public {
		t.Errorf("dispatch_graph_node_recorded execute: dispatch_app=%t PUBLIC=%t, want true and false", app, public)
	}
	for _, limited := range []bool{false, true} {
		name := "dump"
		if limited {
			name = "read"
		}
		t.Run(name, func(t *testing.T) {
			login, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer login.Rollback(ctx)
			role := pgx.Identifier{"graph_" + name + "_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
			if _, err := login.Exec(ctx, `create role `+role+` nologin nosuperuser nobypassrls;
				grant `+role+` to current_user with set true;
				grant usage on schema public to `+role+`;
				grant select on all tables in schema public to `+role); err != nil {
				t.Fatal(err)
			}
			if limited {
				if _, err := login.Exec(ctx, `grant dispatch_row_limited to `+role); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := login.Exec(ctx, `set local role `+role); err != nil {
				t.Fatal(err)
			}
			var targets []string
			if err := login.QueryRow(ctx, `select array_agg(to_id order by to_id) from graph_edges
				where from_kind='issue' and from_id='VOPEN-3' and kind='mentions'`).Scan(&targets); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(targets, []string{"VOPEN-1", "VOPEN-2"}) {
				t.Fatalf("non-request graph targets=%v, want both existing rows", targets)
			}
			if _, err := login.Exec(ctx, `savepoint private_helper`); err != nil {
				t.Fatal(err)
			}
			if _, err := login.Exec(ctx, `select public.dispatch_graph_node_recorded('issue', 'VOPEN-1')`); !store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				t.Fatalf("private node presence helper: %v, want SQLSTATE 42501", err)
			}
			if _, err := login.Exec(ctx, `rollback to savepoint private_helper`); err != nil {
				t.Fatal(err)
			}
		})
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `select set_config('dispatch.viewer_sees', 'VOPEN', true),
		set_config('dispatch.viewer_open', 'false', true), set_config('dispatch.viewer_person', 'alice', true),
		set_config('dispatch.viewer_session', '', true), set_config('dispatch.viewer_project', '', true)`); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, key string
		want      bool
	}{
		{"recorded copy stamped hidden while its source is visible", "VOPEN-1", false},
		{"recorded copy stamped visible", "VOPEN-2", true},
		{"visible source with no recorded copy", "VOPEN-3", true},
		{"hidden source", "VHID-1", false},
		{"no source", "MISSING-1", false},
	} {
		var seen bool
		if err := tx.QueryRow(ctx, `select `+VisibleKind("issue", "$1::text", "$2"), row.key,
			VisibilityArg(model.Actor{Kind: "user", ID: "alice"})).Scan(&seen); err != nil {
			t.Fatal(err)
		}
		if seen != row.want {
			t.Errorf("%s: %s visible=%t, want %t", row.name, row.key, seen, row.want)
		}
	}
	var recorded int
	if err := tx.QueryRow(ctx, `select count(*) from graph_nodes where kind = 'issue' and id = 'VOPEN-1'`).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if recorded != 0 {
		t.Errorf("request role read %d rows of the hidden recorded copy, want 0", recorded)
	}
	var targets []string
	if err := tx.QueryRow(ctx, `select array_agg(to_id order by to_id) from graph_edges
		where from_kind='issue' and from_id='VOPEN-3' and kind='mentions'`).Scan(&targets); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(targets, []string{"VOPEN-2"}) {
		t.Errorf("request graph targets=%v, want only the readable projection", targets)
	}
}

func TestGraphIssueParentRequiresItsOwnVisibility(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, visibility) values
			('PCHILD', 'Visible child', 'alice', 'public'), ('PHIDDEN', 'Hidden parent', 'alice', 'private')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values
			('PHIDDEN-1', 'PHIDDEN', 1, 'Private parent', '{"kind":"user","id":"alice"}', 'a'),
			('PCHILD-1', 'PCHILD', 1, 'Visible child', '{"kind":"user","id":"alice"}', 'a')`,
		`update issues set parent_key = 'PHIDDEN-1' where key = 'PCHILD-1'`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	request := storetest.Request(t, database)
	who := model.Actor{Kind: "user", ID: "alice"}
	for _, open := range []bool{true, false} {
		for _, seesParent := range []bool{false, true} {
			projects := []string{"PCHILD"}
			if seesParent {
				projects = append(projects, "PHIDDEN")
			}
			read := store.WithViewer(ctx, store.Viewer{Person: "alice", Open: open, Sees: projects})
			node, found, err := Node(read, request.Pool, who, "issue", "PCHILD-1", false)
			if err != nil || !found || node.ID != "PCHILD-1" {
				t.Fatalf("read visible child: open=%t seesParent=%t node=%+v found=%t error=%v", open, seesParent, node, found, err)
			}
			if seesParent {
				if node.Parent == nil || node.Parent.ID != "PHIDDEN-1" || node.Parent.Ref != "dispatch://PHIDDEN-1" {
					t.Errorf("accessible parent lost: open=%t parent=%+v", open, node.Parent)
				}
			} else if node.Parent != nil {
				t.Errorf("inaccessible parent disclosed: open=%t parent=%+v", open, node.Parent)
			}
		}
	}
}

func TestWholeDocumentReferencesRequireVisibleCitingAskParts(t *testing.T) {
	ctx := context.Background()
	tx := askPartFixture(t)
	var document, ref string
	if err := tx.QueryRow(ctx, `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ('CORE', 'citing-part', 'citing-part.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text, ref_key
	`).Scan(&document, &ref); err != nil {
		t.Fatal(err)
	}
	blockNode := ref + "#b1"
	if _, err := tx.Exec(ctx, `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		values ($1::uuid, 'b1', $2, 'paragraph', 'sha', 'excerpt', 1, now())
	`, document, blockNode); err != nil {
		t.Fatal(err)
	}
	hiddenAsk := insertAsk(t, tx, "CORE-1", "Hidden part?", model.AskOption{Label: "Hidden option"})
	visibleAsk := insertAsk(t, tx, "CORE-1", "Visible part?", model.AskOption{Label: "Visible option"})
	indexAskPartsAt(t, tx, hiddenAsk, 1)
	indexAskPartsAt(t, tx, visibleAsk, 2)
	var hiddenPart, visiblePart string
	if err := tx.QueryRow(ctx, `select node_id from ask_blocks where ask_id = $1::uuid and position is not null order by position desc limit 1`, hiddenAsk.ID).Scan(&hiddenPart); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `select node_id from ask_blocks where ask_id = $1::uuid and position is not null order by position desc limit 1`, visibleAsk.ID).Scan(&visiblePart); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{hiddenPart, visiblePart} {
		for _, target := range [][2]string{{"artifact", ref}, {"block", blockNode}} {
			if _, err := tx.Exec(ctx, `
				insert into ask_block_refs (ask_id, block_id, from_node, kind, to_kind, to_id)
				select ask_id, block_id, node_id, 'mentions', $2, $3 from ask_blocks where node_id = $1
				on conflict do nothing
			`, part, target[0], target[1]); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event,
			subject_project, target_project_keys, target_owner_required, target_parties,
			copied_project_keys, copied_owner_required, copied_parties)
		values ('ask_block', $1, 'block', 'project', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0,
			'CORE', '{UNSEEN}', false, '{}', '{UNSEEN}', false, '{}')
		on conflict (kind, id) do update set target_project_keys = '{UNSEEN}', copied_project_keys = '{UNSEEN}'
	`, hiddenPart); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `select set_config('dispatch.viewer_sees', 'CORE', true),
		set_config('dispatch.viewer_open', 'true', true), set_config('dispatch.viewer_person', 'alice', true),
		set_config('dispatch.viewer_session', '', true), set_config('dispatch.viewer_project', '', true)`); err != nil {
		t.Fatal(err)
	}
	edges, err := readEdgeRows(ctx, tx, hiddenAsk.Author, Query{
		Direction: "in", Kind: "artifact", ID: ref, Kinds: []string{"mentions"}, WholeDocuments: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	sawVisible := map[string]bool{}
	for _, edge := range edges {
		if edge.otherKind == "ask" && edge.otherID == hiddenAsk.ID {
			t.Errorf("whole-document reference promoted ask %s from hidden part at %v", hiddenAsk.ID, edge.atBlock)
		}
		if edge.otherKind == "ask" && edge.otherID == visibleAsk.ID {
			at := "artifact"
			if edge.atBlock != nil {
				at = *edge.atBlock
			}
			sawVisible[at] = true
		}
	}
	if !sawVisible["artifact"] || !sawVisible[blockNode] {
		t.Errorf("visible citing ask part edges = %v, want both artifact and %s", sawVisible, blockNode)
	}
}

func TestAReaderOfEveryRowFindsTheReservedNodesByTheirIndex(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `set local session_replication_role = replica;
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			select 'comment', gen_random_uuid()::text, 'comment', 'project', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0
			from generate_series(1, 2000)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze graph_nodes`); err != nil {
		t.Fatal(err)
	}
	request := storetest.Request(t, database)
	read := store.WithViewer(ctx, store.Viewer{Person: "alice", Open: true})
	for _, test := range []struct {
		name, predicate string
		want            bool
	}{
		{"for a caller who sees every row", MayBeRefusedRowSeeingAll("comment", "held"), true},
		{"for every caller", MayBeRefusedRow("comment", "held"), false},
	} {
		rows, err := request.Pool.Query(read, `explain select held.id from graph_nodes held where held.kind = 'comment' and `+test.predicate)
		if err != nil {
			t.Fatalf("plan the predicate %s: %v", test.name, err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("plan the predicate %s: %v", test.name, err)
		}
		plan := strings.Join(lines, "\n")
		if strings.Contains(plan, "graph_nodes_hidden") != test.want {
			t.Errorf("the predicate %s reads graph_nodes_hidden=%t, want %t:\n%s", test.name, !test.want, test.want, plan)
		}
	}
}

// Removing a document deletes its row and keeps its node, whose own keys decide who may learn that it is gone.
func TestAGoneDocumentsNodeIsReadWithoutTheDocumentsRow(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	seed, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer seed.Rollback(ctx)
	createReferenceProject(t, seed, "HIDE")
	createReferenceIssue(t, seed, "HIDE-1", "HIDE")
	document, documentKey := createReferenceArtifact(t, seed, "HIDE-1", "HIDE", "scratch")
	for _, statement := range []string{
		`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ('artifact', '` + documentKey + `', 'artifact', 'project', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0)
			on conflict (kind, id) do nothing`,
		`delete from artifacts where id = '` + document + `'`,
		`update graph_nodes set state = 'gone' where kind = 'artifact' and id = '` + documentKey + `'`,
		`update projects set visibility = 'private', owner = 'alice' where key = 'HIDE'`,
	} {
		if _, err := seed.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	request := storetest.Request(t, database)
	for _, reader := range []struct {
		person string
		sees   []string
		want   int
	}{{"alice", []string{"HIDE"}, 1}, {"bob", nil, 0}} {
		read := store.WithViewer(ctx, store.Viewer{Person: reader.person, Open: true, Sees: reader.sees})
		var gone int
		if err := request.Pool.QueryRow(read, `select count(*) from graph_nodes held
			where held.kind = 'artifact' and held.id = $1 and `+VisibleGoneRow("held", "$2"),
			documentKey, VisibilityArg(model.Actor{Kind: "user", ID: reader.person})).Scan(&gone); err != nil {
			t.Fatal(err)
		}
		if gone != reader.want {
			t.Errorf("%s, who sees %v, reads %d gone nodes, want %d", reader.person, reader.sees, gone, reader.want)
		}
	}
}

func TestANeedFindsTheBlockOfAProjectsDocument(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	seed, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer seed.Rollback(ctx)
	createReferenceProject(t, seed, "OPEN")
	createReferenceProject(t, seed, "HIDE")
	createReferenceIssue(t, seed, "OPEN-1", "OPEN")
	for _, project := range []string{"OPEN", "HIDE"} {
		document, documentKey := createReferenceArtifact(t, seed, "", project, "handbook")
		if _, err := seed.Exec(ctx, `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ($1::uuid, 'build', $2 || '#build', 'plan_task', 'sha', 'excerpt', 1, now())`, document, documentKey); err != nil {
			t.Fatal(err)
		}
	}
	for _, statement := range []string{
		`insert into people (email, member_kind) values ('bob', 'full') on conflict (email) do update set member_kind = 'full'`,
		`update projects set visibility = 'private', owner = 'alice' where key = 'HIDE'`,
	} {
		if _, err := seed.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	request := storetest.Request(t, database)
	write := store.WithOwnerRules(store.WithViewer(ctx, store.Viewer{Person: "bob", Open: true, Sees: []string{"OPEN"}}),
		"the document writer", []store.OwnerRule{store.OwnerReadsAccess, store.OwnerWalksIssueTree})
	task := &pmdoc.Node{Type: "plan_task", Attrs: pmdoc.Attrs{Block: pmdoc.BlockValues{
		"needs": []string{"dispatch://OPEN/artifact/handbook#b-build", "dispatch://HIDE/artifact/handbook#b-build"},
	}}}
	_, found, err := BlockTargets(write, request.Pool, "", DocumentAddress{RefKey: "OPEN-1/plan-md", IssueKey: "OPEN-1"}, nil,
		pmdoc.BlockPointers(task), model.Actor{Kind: "user", ID: "bob", Credential: &model.Credential{Scopes: model.Scopes}})
	if err != nil {
		t.Fatal(err)
	}
	if target := found["OPEN/handbook#build"]; target.Document != "OPEN/handbook" || target.Issue != "" || !slices.Equal(target.Types, []string{"plan_task"}) {
		t.Errorf("the task of the open project's document = %+v, want it found, on no issue; found %v", target, found)
	}
	if target, disclosed := found["HIDE/handbook#build"]; disclosed {
		t.Errorf("the task of the hidden project's document = %+v, want it answered as one that no document holds", target)
	}
}

// The view and VisibleKind hold a session to its node's own row alone, since no table of the graph's items holds it.
func TestAHiddenAgentIsReadAsOneThatNobodyHas(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	seed, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer seed.Rollback(ctx)
	for _, project := range []string{"OPEN", "AGENT", "OTHER"} {
		createReferenceProject(t, seed, project)
	}
	createReferenceIssue(t, seed, "OPEN-1", "OPEN")
	ask := uuid.NewString()
	insertItemWithID(t, seed, ItemAsk, ask, "OPEN-1")
	const shown, hidden, unrecorded, nobody = "agent-shown", "agent-hidden", "agent-unrecorded", "agent-nobody"
	for _, row := range []struct {
		sql  string
		args []any
	}{
		{`insert into agent_sessions (id, project_key, placed_by_broker, person) values ($1, 'OPEN', true, 'alice'), ($2, 'AGENT', true, 'alice'), ($3, 'AGENT', true, 'alice')`,
			[]any{shown, hidden, unrecorded}},
		{`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			select 'session', id, 'session', 'project', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0 from unnest($1::text[]) id`,
			[]any{[]string{shown, hidden}}},
		{`insert into ask_followers (ask_id, session_id) select $1::uuid, unnest($2::text[])`, []any{ask, []string{shown, hidden, unrecorded}}},
		{`update projects set visibility = 'private', owner = 'alice' where key in ('AGENT', 'OTHER')`, nil},
	} {
		if _, err := seed.Exec(ctx, row.sql, row.args...); err != nil {
			t.Fatalf("%s: %v", row.sql, err)
		}
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	request := storetest.Request(t, database)
	listed := func(read context.Context, session string) (edge bool) {
		t.Helper()
		if err := request.Pool.QueryRow(read, `select exists (select 1 from graph_edges
			where from_kind = 'ask' and from_id = $1 and kind = 'followed_by' and to_kind = 'session' and to_id = $2)`, ask, session).Scan(&edge); err != nil {
			t.Fatalf("read the edge to %s: %v", session, err)
		}
		return edge
	}
	outsider := store.Viewer{Person: "bob", Open: true, Sees: []string{"OPEN"}}
	for _, reader := range []struct {
		name             string
		viewer           store.Viewer
		sees, everything bool
	}{
		{"a reader of every project", store.Viewer{Person: "bob", Open: true, Sees: []string{"AGENT", "OPEN", "OTHER"}}, true, true},
		{"a member of the agent's project", store.Viewer{Person: "bob", Open: true, Sees: []string{"AGENT", "OPEN"}}, true, false},
		{"an outsider", outsider, false, false},
		{"a member of another private project", store.Viewer{Person: "bob", Open: true, Sees: []string{"OPEN", "OTHER"}}, false, false},
		{"a limited member", store.Viewer{Person: "bob", Sees: []string{"OPEN"}}, false, false},
	} {
		t.Run(reader.name, func(t *testing.T) {
			read, who := store.WithViewer(ctx, reader.viewer), model.Actor{Kind: "user", ID: "bob"}
			want := []string{shown}
			if reader.sees {
				want = []string{hidden, shown}
			}
			edges, err := Edges(read, request.Pool, who, Query{Direction: "out", Kind: "ask", ID: ask, Kinds: []string{"followed_by"}})
			if err != nil {
				t.Fatal(err)
			}
			var ends []string
			for _, edge := range edges {
				ends = append(ends, edge.Node.ID)
			}
			slices.Sort(ends)
			if !slices.Equal(ends, want) {
				t.Errorf("the question's followers are read as %v, want %v: an agent without a node is an end to nobody, as main answers", ends, want)
			}
			for session, wanted := range map[string]bool{shown: true, hidden: reader.sees, unrecorded: false, nobody: false} {
				_, found, err := Node(read, request.Pool, who, "session", session, false)
				if err != nil {
					t.Fatal(err)
				}
				counts, err := BacklinkCounts(read, request.Pool, who, "session", []string{session}, nil)
				if err != nil {
					t.Fatal(err)
				}
				// Main counts the edges at an end that has no node, and reads no such node.
				counted := wanted || session == unrecorded && reader.everything
				if found != wanted || (counts[session] != 0) != counted {
					t.Errorf("%s is found=%t, want %t, with %d backlinks, want some=%t", session, found, wanted, counts[session], counted)
				}
			}
			for session, wanted := range map[string]bool{shown: true, hidden: reader.sees, unrecorded: reader.everything} {
				if edge := listed(read, session); edge != wanted {
					t.Errorf("the view lists the edge to %s=%t, want %t", session, edge, wanted)
				}
			}
		})
	}

	if _, err := database.Pool.Exec(ctx, `create policy sessions_unprotected on graph_nodes for select to dispatch_app using (kind = 'session')`); err != nil {
		t.Fatal(err)
	}
	if !listed(store.WithViewer(ctx, outsider), hidden) {
		t.Error("without the policy on sessions the view still leaves the hidden agent out, so another rule than its node's row decides")
	}
}

// A constraint, a lens, its finding and its risk take the issue that they stand on from the graph's rows alone.
func TestAStandingNodeNamesNoIssueThatItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	seed, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer seed.Rollback(ctx)
	type standing struct {
		own, issue string
		nodes      []Target
	}
	sides := []*standing{{own: "OPEN", issue: "HIDE-1"}, {own: "HIDE", issue: "OPEN-1"}}
	for _, project := range []string{"OPEN", "HIDE"} {
		createReferenceProject(t, seed, project)
		createReferenceIssue(t, seed, project+"-1", project)
	}
	for _, side := range sides {
		stands, _, _ := strings.Cut(side.issue, "-")
		document, documentKey := createReferenceArtifact(t, seed, side.issue, stands, "spec")
		constraint, lens, risk := uuid.NewString(), uuid.NewString(), uuid.NewString()
		finding := "lens/" + lens + "#f1"
		side.nodes = []Target{{"constraint", constraint}, {"lens", lens}, {"lens_block", finding}, {"risk", risk}}
		for _, node := range []struct{ kind, id, attributes, toKind, toID string }{
			{"constraint", constraint, `{"standard": "Every read answers in a second"}`, "issue", side.issue},
			{"lens", lens, `{"artifact_id": "` + document + `"}`, "artifact", documentKey},
			{"block", finding, `{}`, "lens", lens},
			{"risk", risk, `{"heading": "It is late"}`, "lens", lens},
		} {
			if _, err := seed.Exec(ctx, `insert into graph_nodes (kind, id, supertag, project_key, visibility, state, attributes, made_at, made_by, source_event)
				values ($1, $2, $1, $3, 'project', 'live', $4::jsonb, now(), '{"kind":"user","id":"alice"}', 0)`,
				node.kind, node.id, side.own, node.attributes); err != nil {
				t.Fatal(err)
			}
			if _, err := seed.Exec(ctx, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
				values ($1, $2, 'part_of', $3, $4, now(), '{"kind":"user","id":"alice"}', 0)`, node.kind, node.id, node.toKind, node.toID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := seed.Exec(ctx, `update projects set visibility = 'private', owner = 'alice' where key = 'HIDE'`); err != nil {
		t.Fatal(err)
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	request := storetest.Request(t, database)
	who := model.Actor{Kind: "user", ID: "bob"}
	check := func(t *testing.T, viewer store.Viewer, seesHidden, placementsReadable bool) {
		t.Helper()
		read := store.WithViewer(ctx, viewer)
		for _, side := range sides {
			nodes, err := Nodes(read, request.Pool, who, side.nodes)
			if err != nil {
				t.Fatal(err)
			}
			for _, target := range side.nodes {
				node, found := nodes[target]
				// A lens whose document its reader may not see reads as stale once its placement is readable, and with
				// it each node on it.
				stale := placementsReadable && target.Kind != "constraint"
				if want := seesHidden || side.own != "HIDE" && !stale; found != want {
					t.Errorf("the %s of %s on %s is found=%t, want %t", target.Kind, side.own, side.issue, found, want)
					continue
				}
				if !found {
					continue
				}
				answer, err := json.Marshal(node)
				if err != nil {
					t.Fatal(err)
				}
				named := node.IssueKey != nil && *node.IssueKey == side.issue
				if named != seesHidden || strings.Contains(string(answer), side.issue) != seesHidden {
					t.Errorf("the %s of %s names %s=%t, want %t: %s", target.Kind, side.own, side.issue, named, seesHidden, answer)
				}
				var walked *string
				if err := request.Pool.QueryRow(read, `select `+StandingIssueSQL("$1::text", "$2::text"), StoredKindOf(target.Kind), target.ID).Scan(&walked); err != nil {
					t.Fatal(err)
				}
				if got := walked != nil && *walked == side.issue; got != (seesHidden || placementsReadable) {
					t.Errorf("the walk from the %s of %s names %s=%t", target.Kind, side.own, side.issue, got)
				}
			}
		}
	}
	outside := store.Viewer{Person: "bob", Open: true, Sees: []string{"OPEN"}}
	limited := store.Viewer{Person: "bob", Sees: []string{"OPEN"}}
	t.Run("a member of both projects", func(t *testing.T) {
		check(t, store.Viewer{Person: "bob", Open: true, Sees: []string{"HIDE", "OPEN"}}, true, false)
	})
	t.Run("a full member outside", func(t *testing.T) { check(t, outside, false, false) })
	t.Run("a limited member outside", func(t *testing.T) { check(t, limited, false, false) })

	// The row that places a constraint is hidden with its issue. Once it is not, the walk names the issue, and a node
	// still does not.
	if _, err := database.Pool.Exec(ctx, `create policy placements_unprotected on graph_tuples for select to dispatch_app using (true)`); err != nil {
		t.Fatal(err)
	}
	t.Run("a full member outside, with each placement readable", func(t *testing.T) { check(t, outside, false, true) })
	if _, err := database.Pool.Exec(ctx, `drop policy placements_unprotected on graph_tuples; update projects set visibility = 'public' where key = 'HIDE'`); err != nil {
		t.Fatal(err)
	}
	t.Run("a full member while nothing is private", func(t *testing.T) { check(t, outside, true, false) })
}

func TestACopiedQuestionOfNoDocumentStaysOnTheMap(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	seed, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer seed.Rollback(ctx)
	documents := map[string]string{}
	for _, project := range []string{"OPEN", "HIDE"} {
		createReferenceProject(t, seed, project)
		createReferenceIssue(t, seed, project+"-1", project)
		documents[project], _ = createReferenceArtifact(t, seed, project+"-1", project, "spec")
	}
	var markdown strings.Builder
	for _, copied := range []struct{ block, ask string }{
		{"no-document", insertScopeAsk(t, seed, "OPEN-1", "", nil)},
		{"open-document", insertScopeAsk(t, seed, "OPEN-1", "anchor", documents["OPEN"])},
		{"hidden-question", insertScopeAsk(t, seed, "HIDE-1", "", nil)},
		{"hidden-document", insertScopeAsk(t, seed, "OPEN-1", "anchor", documents["HIDE"])},
	} {
		markdown.WriteString(`:::ask{#` + copied.block + ` copied_from="` + copied.ask + `"}` + "\nWhich?\n:::\n\n")
	}
	insertScopeVersion(t, seed, documents["OPEN"], 1, markdown.String())
	if _, err := seed.Exec(ctx, `update projects set visibility = 'private', owner = 'alice' where key = 'HIDE'`); err != nil {
		t.Fatal(err)
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	request := storetest.Request(t, database)
	seen := []string{"no-document", "open-document"}
	for _, reader := range []struct {
		name   string
		viewer store.Viewer
		want   []string
	}{
		{"a full member outside", store.Viewer{Person: "bob", Open: true, Sees: []string{"OPEN"}}, seen},
		{"a limited member outside", store.Viewer{Person: "bob", Sees: []string{"OPEN"}}, seen},
		{"a member of both projects", store.Viewer{Person: "bob", Open: true, Sees: []string{"HIDE", "OPEN"}},
			[]string{"hidden-document", "hidden-question", "no-document", "open-document"}},
	} {
		questions := readQuestionMap(t, store.WithViewer(ctx, reader.viewer), request.Pool, model.Actor{Kind: "user", ID: "bob"}, documents["OPEN"])
		if got := slices.Sorted(maps.Keys(questions)); !slices.Equal(got, reader.want) {
			t.Errorf("%s reads the copied questions %v, want %v", reader.name, got, reader.want)
		}
	}
}
