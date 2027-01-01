package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestOpenRequestPoolRefusesEffectiveOwnershipAndUnsafePrivileges(t *testing.T) {
	t.Parallel()
	const unfiltered = "holds TRUNCATE, TRIGGER or REFERENCES on a relation with row security"
	hidden := []string{"PRIV-1", "PUB-1"}
	probe := openStartupProbe(t)
	for _, row := range []struct {
		name, setup, want string
		reads             []string
	}{
		{"direct owner", `alter table public.issues owner to dispatch_app`, "owns 1 relations of schema public", hidden},
		{"inherited owner", `alter table public.issues owner to %[1]s; grant %[1]s to dispatch_app with inherit true, set false`, "inherits ownership of 1 relations of schema public", hidden},
		{"transitively inherited owner", `alter table public.issues owner to %[1]s; grant %[1]s to %[2]s with inherit true, set false; grant %[2]s to dispatch_app with inherit true, set false`, "inherits ownership of 1 relations of schema public", hidden},
		{"superuser", `alter role dispatch_app superuser`, "is a superuser", hidden},
		{"bypass", `alter role dispatch_app bypassrls`, "can bypass row security", hidden},
		{"inherited policy function owner", `grant select on public.projects to %[1]s; grant execute on function public.dispatch_privacy_active(), public.dispatch_projects_cover_all(text[]) to %[1]s; alter function public.dispatch_viewer_projects() owner to %[1]s; grant %[1]s to dispatch_app with inherit true, set false`, "owns or inherits ownership of functions in schema public", nil},
		{"role administration", `grant %[1]s to dispatch_app with admin true, inherit false, set false`, "can administer another role", nil},
		{"role creation", `alter role dispatch_app createrole`, "can create roles", nil},
		{"replication", `alter role dispatch_app replication`, "can replicate database contents", nil},
		{"truncate", `grant truncate on public.issues to dispatch_app`, unfiltered, nil},
		{"inherited truncate", `grant truncate on public.issues to %[1]s; grant %[1]s to dispatch_app with inherit true, set false`, unfiltered, nil},
		{"trigger", `grant trigger on public.issues to dispatch_app`, unfiltered, nil},
		{"references", `grant references on public.issues to dispatch_app`, unfiltered, nil},
		{"column references", `grant references (key) on public.issues to dispatch_app`, unfiltered, nil},
		{"schema creation", `grant create on schema public to dispatch_app`, "can create objects in schema public", nil},
		{"inherited schema creation", `grant create on schema public to %[1]s; grant %[1]s to dispatch_app with inherit true, set false`, "can create objects in schema public", nil},
		{"inherited server program execution", `grant pg_execute_server_program to %[1]s; grant %[1]s to dispatch_app with inherit true, set false`, "inherits server file or program privileges", nil},
		{"inherited open role", `do $$ begin if to_regrole('dispatch_open') is null then create role dispatch_open nologin; end if; end $$;
			grant dispatch_open to dispatch_app with inherit true, set false;
			create policy dispatch_open_role on public.issues to dispatch_open using (true)`, "inherits from dispatch_open, whose policy shows every row", hidden},
	} {
		t.Run(row.name, func(t *testing.T) {
			var role string
			var forced bool
			var keys []string
			probe.setup = row.setup
			probe.observe = func(ctx context.Context, conn *pgx.Conn) error {
				return conn.QueryRow(ctx, `select current_user::text, (select relforcerowsecurity from pg_catalog.pg_class where oid = 'public.issues'::regclass), (select coalesce(array_agg(key order by key), '{}') from public.issues)`).Scan(&role, &forced, &keys)
			}
			request, err := openRequestPoolAtItsShare(t.Context(), probe.system.Pool)
			if err == nil {
				request.Close()
				t.Fatalf("the server started, want a refusal that says %q", row.want)
			}
			if role != RequestRole || forced || !slices.Equal(keys, row.reads) {
				t.Fatalf("with no viewer the role %q read %v (forced %t), want %s to read %v: %v", role, keys, forced, RequestRole, row.reads, err)
			}
			if !strings.Contains(err.Error(), row.want) {
				t.Fatalf("startup refusal = %v, want %q", err, row.want)
			}
		})
	}
}

// The check runs in the transaction that grants the privileges, which never commits: a role is the whole server's, so the
// tests beside this one would get them too.
func TestOpenRequestPoolAcceptsPrivilegesThatRowSecurityHolds(t *testing.T) {
	t.Parallel()
	probe := openStartupProbe(t)
	for _, row := range []struct{ name, setup string }{
		{"the migration's role", `select 1`},
		{"login alone", `alter role dispatch_app login`},
		{"uninherited ownership", `alter table public.issues owner to %[1]s; grant %[1]s to dispatch_app with inherit false, set false`},
		{"inherited reads", `grant pg_read_all_data to %[1]s; grant %[1]s to dispatch_app with inherit true, set false`},
		{"uninherited bypass attribute", `alter role %[1]s bypassrls; grant %[1]s to dispatch_app with inherit true, set false`},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := t.Context()
			tx, err := probe.system.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			for _, statement := range append(probe.grants(row.setup), `set local role `+RequestRole) {
				if _, err := tx.Exec(ctx, statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			if err := checkRequestRole(ctx, tx, RequestRole); err != nil {
				t.Fatal(err)
			}
			if err := SetViewer(ctx, tx, Viewer{Sees: []string{"PUB"}, Person: "reader@example.com", Session: "session", HeldTo: "PUB", Open: true}); err != nil {
				t.Fatal(err)
			}
			var got string
			if err := tx.QueryRow(ctx, `select jsonb_build_array(current_user, dispatch_viewer_projects(), dispatch_viewer_person(), dispatch_viewer_session(), dispatch_viewer_project(), dispatch_viewer_open(), (select array_agg(key order by key) from public.issues))::text`).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if want := `["dispatch_app", ["PUB"], "reader@example.com", "session", "PUB", true, ["PUB-1"]]`; got != want {
				t.Fatalf("request state = %s, want %s", got, want)
			}
		})
	}
}

type startupProbe struct {
	system        *Store
	owner, middle string
	setup         string
	observe       func(context.Context, *pgx.Conn) error
}

func (p *startupProbe) grants(setup string) []string {
	return []string{
		`create role ` + p.owner + ` nologin`,
		`create role ` + p.middle + ` nologin`,
		strings.NewReplacer("%[1]s", p.owner, "%[2]s", p.middle).Replace(setup),
	}
}

func openStartupProbe(t *testing.T) *startupProbe {
	t.Helper()
	ctx := t.Context()
	suffix := randomDatabaseSuffix(t)
	probe := &startupProbe{owner: "startup_owner_" + suffix, middle: "startup_middle_" + suffix}
	probe.system = openIsolatedStoreWithPool(t, func(config *pgxpool.Config) {
		config.MaxConns = 1
		config.BeforeClose = func(conn *pgx.Conn) {
			ctx, cancel := testdb.DropContext(t)
			defer cancel()
			if conn.PgConn().TxStatus() != 'I' {
				if _, err := conn.Exec(ctx, `rollback`); err != nil {
					t.Errorf("roll back startup role privileges: %v", err)
				}
			}
		}
		previous := config.AfterConnect
		config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
			if err := previous(ctx, conn); err != nil {
				return err
			}
			if conn.Config().RuntimeParams["role"] != RequestRole {
				return nil
			}
			for _, statement := range slices.Concat([]string{`set role none`, `begin`}, probe.grants(probe.setup), []string{`set role ` + RequestRole}) {
				if _, err := conn.Exec(ctx, statement); err != nil {
					return fmt.Errorf("%s: %w", statement, err)
				}
			}
			return probe.observe(ctx, conn)
		}
	})
	execFixture(t, ctx, probe.system, "make the issues table", `create table public.projects (key text primary key, visibility text not null); insert into public.projects values ('PUB', 'public'), ('PRIV', 'private');
		create table public.project_privacy_preparations (project_key text not null, revision bigint not null, state text not null);
		create table public.issues (key text not null, project_key text not null); insert into public.issues values ('PUB-1', 'PUB'), ('PRIV-1', 'PRIV')`)
	if _, err := probe.system.MigrateVersions(ctx, nil, []int{20261225163000, 20261225163001, 20261225163005, 20261225194950}); err != nil {
		t.Fatal(err)
	}
	return probe
}
