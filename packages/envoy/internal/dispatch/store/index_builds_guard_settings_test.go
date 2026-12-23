package store

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// A SET LOCAL ROLE leaves search_path's text as Pin gave it, and "$user" then resolves to the
// role's schema where one of its name exists: an unqualified d_x after it names that schema's
// checked domain, not public's unconstrained one, so a column of it would rewrite the large things.
// The runner reads the schemas search_path resolves to before each statement after the first and
// refuses the migration at the statement after the move, at any size; a role with no schema of its
// name moves nothing, and the migration runs as that role.
func TestARoleChangeCannotMoveTheSchemasTheGuardResolves(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newGuardRig(t)
	for _, row := range []struct {
		name, statement string
		shadow          bool
	}{
		{name: "a role whose schema shadows public", shadow: true, statement: "set local role %s;\nalter table things add column z d_x"},
		{name: "a role with no schema keeps its own settings", statement: "set local role %s;\ncreate table role_probe as select current_user::text as ran_as"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			admin, err := pgx.Connect(ctx, rig.admin.String())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = admin.Close(context.Background()) })
			role := "ib_role_" + randomDatabaseSuffix(t)
			quoted := pgx.Identifier{role}.Sanitize()
			if _, err := admin.Exec(ctx, "create role "+quoted+" nologin"); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if _, err := admin.Exec(context.Background(), "drop role "+quoted); err != nil {
					t.Errorf("drop the test's role: %v", err)
				}
			})
			if _, err := admin.Exec(ctx, "grant "+quoted+" to current_user with set true, inherit true"); err != nil {
				t.Fatal(err)
			}
			sql := fmt.Sprintf(row.statement, quoted)
			direct := []string{"create domain public.d_x as integer; grant usage, create on schema public to " + quoted +
				"; alter table public.things owner to " + quoted}
			if row.shadow {
				direct = append(direct, "create schema "+quoted+" authorization "+quoted+"; create domain "+quoted+".d_x as integer check (value >= 0)")
			}
			run := guardRow{direct: direct, bound: guardBelowThings, pending: []string{sql}}
			outcome := rig.run(t, run)
			if row.shadow {
				outcome.requireRefusedAtTheStatement(t, 0,
					[]string{"exists (select from pg_attribute where attrelid = 'public.things'::regclass and attname = 'z' and not attisdropped)"},
					"search_path", "resolves", guardBeforeMerge+fixPublicNames)
				return
			}
			outcome.check(t, run)
			var ranAs string
			if err := outcome.store.Pool.QueryRow(ctx, "select ran_as from public.role_probe").Scan(&ranAs); err != nil {
				t.Fatal(err)
			}
			if ranAs != role {
				t.Errorf("the migration ran as %q, want its SET LOCAL role %q", ranAs, role)
			}
		})
	}
}

// The settings check compares search_path with the value the runner pinned, written into the
// migration's text, and reads standard_conforming_strings: a pinned path that holds a $ and a
// backslash reads back as itself whether the strings setting is on or the migration turned it off,
// so the check names the setting that moved and passes where none did. A temporary table, which
// PostgreSQL searches before the path's schemas, is named where it bears the name of a relation of
// public or pg_catalog, and passes where its name is its own.
func TestTheSettingsCheckReadsThePinnedPathWhateverTheStringsSetting(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	for _, row := range []struct {
		name, path, strings, temporary, want string
	}{
		{name: "the path as pinned with the strings setting on", strings: "on"},
		{name: "the path as pinned with the strings setting off", strings: "off", want: "standard_conforming_strings is 'off'"},
		{name: "control: the path moved", path: "pg_temp, public", strings: "on", want: "search_path is 'pg_temp, public'"},
		{name: "a temporary table that bears a name of public's", strings: "on", temporary: "ib_shadowed",
			want: "the temporary relation ib_shadowed shadows the one of schema public"},
		{name: "a temporary table that bears a name of pg_catalog's", strings: "on", temporary: "pg_class",
			want: "the temporary relation pg_class shadows the one of schema pg_catalog"},
		{name: "a temporary table of a name of its own", strings: "on", temporary: "ib_own"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tx, err := store.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
			if _, err := tx.Exec(ctx, `create schema "IbCase"`); err != nil {
				t.Fatal(err)
			}
			var pinned guardSettings
			if err := tx.QueryRow(ctx, `select set_config('search_path', '"$user", public, "IbCase", "a\b"', true)`).Scan(&pinned.path); err != nil {
				t.Fatal(err)
			}
			if err := tx.QueryRow(ctx, "select "+resolvedGuardSchemas).Scan(&pinned.schemas); err != nil {
				t.Fatal(err)
			}
			if row.temporary != "" {
				if _, err := tx.Exec(ctx, "create table public.ib_shadowed (c integer); create temporary table "+row.temporary+" (c integer) on commit drop"); err != nil {
					t.Fatal(err)
				}
			}
			if row.path != "" {
				if _, err := tx.Exec(ctx, "select set_config('search_path', $1, true)", row.path); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := tx.Exec(ctx, "select set_config('standard_conforming_strings', $1, true)", row.strings); err != nil {
				t.Fatal(err)
			}
			var moved *string
			if err := tx.QueryRow(ctx, "select "+settingsMoved(pinned), pgx.QueryExecModeExec).Scan(&moved); err != nil {
				t.Fatalf("the settings check under standard_conforming_strings %s: %v", row.strings, err)
			}
			got := "nothing moved"
			if moved != nil {
				got = *moved
			}
			if (row.want == "" && moved != nil) || (row.want != "" && !strings.HasPrefix(got, row.want)) {
				t.Errorf("the settings check reads %q, want %q", got, cmp.Or(row.want, "nothing moved"))
			}
		})
	}
}
