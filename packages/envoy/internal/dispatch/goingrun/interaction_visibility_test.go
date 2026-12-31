package goingrun

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestGoingRunReconstructionKeepsStoredProjectPlacement(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	execTest(t, database.Pool, `insert into people (email, member_kind) values ('alice', 'full'), ('bob', 'full')`)
	execTest(t, database.Pool, `insert into projects (key, name, default_assignee, owner, visibility)
		values ('HIDDEN', 'Hidden context', 'bob', 'bob', 'private'),
		       ('PLACED', 'Placed context', 'alice', 'alice', 'public')`)
	requests := storetest.Request(t, database)
	viewer := store.WithViewer(ctx, store.Viewer{Person: "alice", Open: true, Sees: []string{"PLACED"}})
	var role string
	var hidden int
	if err := requests.Pool.QueryRow(viewer, `select current_user::text,
		(select count(*) from projects where key='HIDDEN')`).Scan(&role, &hidden); err != nil || role != store.RequestRole || hidden != 0 {
		t.Fatalf("request fixture role=%q hidden projects=%d error=%v, want dispatch_app and no hidden project", role, hidden, err)
	}
	for _, row := range []struct {
		name, context, project, owner, want string
		unfilled                            bool
	}{
		{name: "filled_projectless", context: "HIDDEN", owner: "person:alice", want: ""},
		{name: "placed_matching", context: "PLACED", project: "PLACED", want: "PLACED"},
		{name: "unfilled_legacy", context: "HIDDEN", want: "HIDDEN", unfilled: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			id := uuid.NewString()
			insert := `insert into going_runs (id, author_login, words, context, state)
				values ($1::uuid, 'alice', 'Reconstruct the interaction', jsonb_build_object('project', $2::text), 'queued')`
			if row.unfilled {
				if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, `set local session_replication_role=replica`); err != nil {
						return err
					}
					_, err := tx.Exec(ctx, insert, id, row.context)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			} else if _, err := requests.Pool.Exec(viewer, insert, id, row.context); err != nil {
				t.Fatal(err)
			}
			var project, owner string
			if err := database.Pool.QueryRow(ctx, `select coalesce(project_key, ''), coalesce(owner, '')
				from going_runs where id=$1::uuid`, id).Scan(&project, &owner); err != nil || project != row.project || owner != row.owner {
				t.Fatalf("stored placement project=%q owner=%q error=%v, want project=%q owner=%q", project, owner, err, row.project, row.owner)
			}
			if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				if err := store.ExecLockWait(ctx, tx, `select 1 from going_runs where id=$1::uuid for no key update`, id); err != nil {
					return err
				}
				return ensureGoingRunInteraction(ctx, tx, id)
			}); err != nil {
				t.Fatalf("reconstruct without a request viewer: %v", err)
			}
			node, found, err := graphstore.ReadNode[graphstore.InteractionAttributes](ctx, database.Pool, graphstore.KindInteraction, id)
			if err != nil || !found || node.Project != row.want {
				t.Fatalf("reconstructed node found=%t project=%q error=%v, want project=%q", found, node.Project, err, row.want)
			}
			var projects []string
			if err := database.Pool.QueryRow(ctx, `select coalesce(array_agg(to_id order by to_id), '{}'::text[])
				from graph_tuples where from_kind='interaction' and from_id=$1 and kind='project' and asserted`, id).Scan(&projects); err != nil {
				t.Fatal(err)
			}
			if row.want == "" && len(projects) != 0 || row.want != "" && (len(projects) != 1 || projects[0] != row.want) {
				t.Fatalf("reconstructed project facts=%v, want only %q when nonempty", projects, row.want)
			}
			if !row.unfilled {
				read, found, err := graphstore.ReadNode[graphstore.InteractionAttributes](viewer, requests.Pool, graphstore.KindInteraction, id)
				if err != nil || !found || read.Project != row.want {
					t.Fatalf("request reads reconstructed node found=%t project=%q error=%v, want project=%q", found, read.Project, err, row.want)
				}
			}
		})
	}
}
