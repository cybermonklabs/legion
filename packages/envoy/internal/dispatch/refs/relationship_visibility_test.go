package refs

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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
		`set local session_replication_role = origin`,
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
