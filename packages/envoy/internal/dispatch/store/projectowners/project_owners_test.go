package projectowners

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const ownerFallback = "operator@example.com"

func TestEveryProjectHasAnOwner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `insert into people (email) values ($1)`, ownerFallback); err != nil {
		t.Fatalf("seed the fallback's person: %v", err)
	}
	insertOwnerlessProjects(t, database, "STRAY")
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('LATER', 'Created with no owner named', 'dave@example.com')
	`); err != nil {
		t.Fatalf("create a project: %v", err)
	}

	if err := EnsureProjectOwners(ctx, database.Pool, ownerFallback, giveByUpdate); err != nil {
		t.Fatalf("EnsureProjectOwners(%q): %v", ownerFallback, err)
	}

	for _, want := range []struct{ project, owner, why string }{
		{"STRAY", ownerFallback, "the boot's fallback: its default assignee never signed in"},
		{"LATER", "dave@example.com", "the insert trigger: a project created with no owner takes its default assignee"},
	} {
		if got := projectOwner(t, database, want.project); got != want.owner {
			t.Errorf("project %s owner = %q, want %q (%s)", want.project, got, want.owner, want.why)
		}
	}
	if stranded := projectsWithNoOwner(t, database); len(stranded) != 0 {
		t.Fatalf("projects with no owner after the boot: %s", strings.Join(stranded, ", "))
	}
}

// insertOwnerlessProjects inserts a project with no owner for each key, as a release from before
// projects had owners stored it.
func insertOwnerlessProjects(t *testing.T, database *store.Store, keys ...string) {
	t.Helper()
	ctx := context.Background()
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `alter table projects disable trigger projects_owner_from_default`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into projects (key, name, default_assignee) select key, key, 'gone@example.com' from unnest($1::text[]) key`, keys); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `alter table projects enable trigger projects_owner_from_default`)
		return err
	})
	if err != nil {
		t.Fatalf("insert the projects %v with no owner: %v", keys, err)
	}
	if stranded := projectsWithNoOwner(t, database); len(stranded) != len(keys) {
		t.Fatalf("projects with no owner = %v, want %v", stranded, keys)
	}
}

func TestTheBootNamesEveryProjectItCannotGiveAnOwner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, setting := range []struct{ name, fallback string }{
		{"no setting", ""},
		{"a setting that names nobody who signed in", "nobody@example.com"},
		{"a setting that names a restricted member", "outsider@other.example"},
	} {
		t.Run(setting.name, func(t *testing.T) {
			database := storetest.Open(t)
			insertOwnerlessProjects(t, database, "LOST", "STRAY")
			if _, err := database.Pool.Exec(ctx, `insert into people (email, member_kind) values ('outsider@other.example', 'restricted')`); err != nil {
				t.Fatalf("seed a restricted member: %v", err)
			}

			err := EnsureProjectOwners(ctx, database.Pool, setting.fallback, giveByUpdate)
			if err == nil {
				t.Fatalf("EnsureProjectOwners(%q) = nil, want a refusal naming LOST and STRAY", setting.fallback)
			}
			for _, named := range []string{"LOST", "STRAY", "DISPATCH_PROJECT_OWNER_FALLBACK", "envoy-dispatch project-owner"} {
				if !strings.Contains(err.Error(), named) {
					t.Errorf("EnsureProjectOwners(%q) = %q, want it to name %s", setting.fallback, err, named)
				}
			}
			for _, email := range []string{"gone@example.com", "nobody@example.com", "outsider@other.example", "@"} {
				if strings.Contains(err.Error(), email) {
					t.Errorf("EnsureProjectOwners(%q) = %q, which names %q: the boot logs it", setting.fallback, err, email)
				}
			}
			if stranded := projectsWithNoOwner(t, database); len(stranded) != 2 {
				t.Errorf("projects with no owner = %v, want LOST and STRAY left as they were", stranded)
			}
		})
	}
}

func TestAWriteThatClearsTheOwnerIsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('KEPT', 'Kept', 'carol@example.com')`); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	_, err := database.Pool.Exec(ctx, `update projects set owner = null where key = 'KEPT'`)
	if !store.ReadSQLState(err).Is(pgerrcode.CheckViolation) {
		t.Fatalf("clearing the owner: %v, want check_violation (%s)", err, pgerrcode.CheckViolation)
	}
	if got := projectOwner(t, database, "KEPT"); got != "carol@example.com" {
		t.Fatalf("owner after the refused write = %q, want carol@example.com", got)
	}
	if _, err := database.Pool.Exec(ctx, `update projects set owner = 'dave@example.com' where key = 'KEPT'`); err != nil {
		t.Fatalf("giving the project to another person: %v", err)
	}
}

func TestAnOwnerIsANonEmptyLowercaseLogin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('KEPT', 'Kept', 'carol@example.com')`); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	for _, owner := range []string{"", "Dave@example.com"} {
		if _, err := database.Pool.Exec(ctx, `update projects set owner = $1 where key = 'KEPT'`, owner); !store.ReadSQLState(err).Is(pgerrcode.CheckViolation) {
			t.Errorf("owner %q: %v, want check_violation (%s)", owner, err, pgerrcode.CheckViolation)
		}
		if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee, owner) values ('NEW', 'New', 'carol@example.com', $1)`, owner); !store.ReadSQLState(err).Is(pgerrcode.CheckViolation) {
			t.Errorf("an insert naming owner %q: %v, want check_violation (%s)", owner, err, pgerrcode.CheckViolation)
		}
	}
	if got := projectOwner(t, database, "KEPT"); got != "carol@example.com" {
		t.Fatalf("owner after the refused writes = %q, want carol@example.com", got)
	}
}

func TestAnInsertWithNoOwnerTakesTheDefaultAssignee(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('DEFAULT', 'Default', 'carol@example.com');
		insert into projects (key, name, default_assignee, owner) values ('NAMED', 'Named', 'carol@example.com', 'dave@example.com');
	`); err != nil {
		t.Fatalf("seed projects: %v", err)
	}
	if got := projectOwner(t, database, "DEFAULT"); got != "carol@example.com" {
		t.Errorf("owner of a project inserted with none = %q, want its default assignee carol@example.com", got)
	}
	if got := projectOwner(t, database, "NAMED"); got != "dave@example.com" {
		t.Errorf("owner of a project inserted with one = %q, want dave@example.com as named", got)
	}
}

func TestTheBootsFillWaitsForABusyProjectWithNoConnection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `insert into people (email, member_kind) values ($1, 'full') on conflict (email) do update set member_kind = 'full'`, ownerFallback); err != nil {
		t.Fatalf("seed the fallback: %v", err)
	}
	insertOwnerlessProjects(t, database, "STRAY")
	busy := store.ProjectOwner("STRAY")
	storetest.RequireWaitWithoutConnection(t, database, busy, "the fill of a project's owner", func(ctx context.Context) error {
		return EnsureProjectOwners(ctx, database.Pool, ownerFallback, func(ctx context.Context, tx pgx.Tx, key, owner string) (func(), error) {
			if err := store.LockOwner(ctx, tx, busy); err != nil {
				return nil, err
			}
			return giveByUpdate(ctx, tx, key, owner)
		})
	})
	if got := projectOwner(t, database, "STRAY"); got != ownerFallback {
		t.Errorf("project STRAY owner = %q, want %q", got, ownerFallback)
	}
}

func giveByUpdate(ctx context.Context, tx pgx.Tx, key, owner string) (func(), error) {
	_, err := tx.Exec(ctx, `update projects set owner = $2 where key = $1 and owner is null`, key, owner)
	return nil, err
}

func projectOwner(t *testing.T, database *store.Store, key string) string {
	t.Helper()
	var owner *string
	if err := database.Pool.QueryRow(context.Background(), `select owner from projects where key = $1`, key).Scan(&owner); err != nil {
		t.Fatalf("read project %s owner: %v", key, err)
	}
	if owner == nil {
		return ""
	}
	return *owner
}

func projectsWithNoOwner(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select key from projects where owner is null order by key`)
	if err != nil {
		t.Fatalf("read projects with no owner: %v", err)
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatalf("scan project key: %v", err)
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read projects with no owner: %v", err)
	}
	return keys
}
