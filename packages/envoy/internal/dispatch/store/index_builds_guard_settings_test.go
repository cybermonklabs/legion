package store

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// A SET LOCAL ROLE leaves search_path's text as Pin gave it, and "$user" then resolves to the
// role's schema where one of its name exists: an unqualified d_x after it names that schema's
// checked domain, not public's unconstrained one, so a column of it would rewrite the large things.
// The runner reads the schemas search_path resolves to before each statement after the first and
// refuses the migration at the statement after the move, at any size; a role with no schema of its
// name moves nothing, and the migration runs as that role. A listed do body that changes the role
// before the column runs no top-level statement between the two, and the guard's read at the step
// admits the column on things by public's d_x and keeps no measure of its size, so the runner reads
// the settings inside the body right before the column all the same, and refuses it there.
func TestARoleChangeCannotMoveTheSchemasTheGuardResolves(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newGuardRig(t)
	const body = "do $$ begin set local role %s; alter table things add column z d_x; end $$"
	for _, row := range []struct {
		name, statement string
		shadow, listed  bool
		want            []string
	}{
		{name: "a role whose schema shadows public", shadow: true, statement: "set local role %s;\nalter table things add column z d_x"},
		{name: "a role with no schema keeps its own settings", statement: "set local role %s;\ncreate table role_probe as select current_user::text as ran_as"},
		{name: "a listed do body's role whose schema shadows public", shadow: true, listed: true, statement: body,
			want: []string{"alter table … add column z d_x, in a do body", "inside its do body"}},
		{name: "control: a listed do body's role with no schema", listed: true, statement: body},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			role, quoted := guardRole(t, rig)
			sql := fmt.Sprintf(row.statement, quoted)
			direct := []string{"create domain public.d_x as integer; grant usage, create on schema public to " + quoted +
				"; alter table public.things owner to " + quoted}
			if row.shadow {
				direct = append(direct, "create schema "+quoted+" authorization "+quoted+"; create domain "+quoted+".d_x as integer check (value >= 0)")
			}
			run := guardRow{direct: direct, bound: guardBelowThings, pending: []string{sql}}
			if row.listed {
				run.admitted = pgmigrate.AdmittedTexts{{Version: 200, Checksum: tokenChecksum(t, sql), Reason: "a role change whose order the review reads"}}
			}
			outcome := rig.run(t, run)
			if row.shadow {
				outcome.requireRefusedAtTheStatement(t, 0,
					[]string{"exists (select from pg_attribute where attrelid = 'public.things'::regclass and attname = 'z' and not attisdropped)"},
					append(row.want, "search_path", "resolves", guardBeforeMerge+fixPublicNames)...)
				return
			}
			outcome.check(t, run)
			if row.listed {
				outcome.requireFilesKept(t)
				var column string
				if err := outcome.store.Pool.QueryRow(ctx, "select format_type(atttypid, atttypmod) from pg_attribute where attrelid = 'public.things'::regclass and attname = 'z'").Scan(&column); err != nil {
					t.Fatal(err)
				}
				if column != "d_x" {
					t.Errorf("the body added z of type %q, want public's d_x", column)
				}
				return
			}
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

// guardRole is a role of t's own, which the test's login can set its session to, dropped after the
// copies of rig that t makes, which hold its objects.
func guardRole(t *testing.T, rig guardRig) (role, quoted string) {
	t.Helper()
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, rig.admin.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	role = "ib_role_" + randomDatabaseSuffix(t)
	quoted = pgx.Identifier{role}.Sanitize()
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
	return role, quoted
}

// A listed do body's set local role moves what "$user" resolves to with no top-level statement
// between it and the statements the guard lifts after it, so the runner reads the settings inside
// the body right before each lifted statement, whatever the guard measures of it: a build on a table
// the run created keeps its measure, and a drop of a column, which the guard admits at any size and
// does not measure, a check of the settings alone. Where the role's schema holds a table of the
// name, which the statement would reach in place of public's, the runner refuses the statement
// there; a role with no schema moves nothing, and the drop applies to public's table.
func TestAListedBodysRoleChangeIsReadBeforeEachLiftedStatement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newGuardRig(t)
	// {role} in pending and stands stands for the role's name, quoted, which is also its schema's;
	// owned says public.things2 stands before the run, owned by the role.
	for _, row := range []struct {
		name            string
		pending, stands []string
		owned, shadow   bool
		applied         int
		want            string
	}{
		{name: "a build on a table the run created, the role's schema holding a large table of its name", shadow: true, applied: 1,
			pending: []string{"create table things2 (id integer, c integer)", "do $$ begin set local role {role}; create index things2_c on things2 (c); end $$"},
			stands:  []string{"to_regclass('{role}.things2_c') is not null"}, want: "create index, in a do body"},
		{name: "a drop of a column, the role's schema holding a table of its name", owned: true, shadow: true,
			pending: []string{"do $$ begin set local role {role}; alter table things2 drop column c; end $$"},
			stands:  []string{"not exists (select from pg_attribute where attrelid = '{role}.things2'::regclass and attname = 'c' and not attisdropped)"},
			want:    "alter table things2 drop column c, in a do body"},
		{name: "control: a drop of a column, the role with no schema", owned: true,
			pending: []string{"do $$ begin set local role {role}; alter table things2 drop column c; end $$"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, quoted := guardRole(t, rig)
			direct := []string{"grant usage, create on schema public to " + quoted}
			if row.owned {
				direct = append(direct, "create table public.things2 (id integer, c integer); alter table public.things2 owner to "+quoted)
			}
			if row.shadow {
				direct = append(direct, "create schema "+quoted+" authorization "+quoted, guardBig(quoted+".things2"), "alter table "+quoted+".things2 owner to "+quoted)
			}
			run := guardRow{direct: direct, bound: guardBelowThings}
			for i, text := range row.pending {
				run.pending = append(run.pending, strings.ReplaceAll(text, "{role}", quoted))
				if strings.HasPrefix(text, "do ") {
					run.admitted = pgmigrate.AdmittedTexts{{Version: 200 + i, Checksum: tokenChecksum(t, run.pending[i]), Reason: "a role change whose order the review reads"}}
				}
			}
			outcome := rig.run(t, run)
			if !row.shadow {
				outcome.check(t, run)
				var kept bool
				if err := outcome.store.Pool.QueryRow(ctx, "select exists (select from pg_attribute where attrelid = 'public.things2'::regclass and attname = 'c' and not attisdropped)").Scan(&kept); err != nil {
					t.Fatal(err)
				}
				if kept {
					t.Error("public.things2 keeps column c after the body dropped it")
				}
				return
			}
			var stands []string
			for _, stand := range row.stands {
				stands = append(stands, strings.ReplaceAll(stand, "{role}", quoted))
			}
			outcome.requireRefusedAtTheStatement(t, row.applied, stands,
				row.want, "search_path resolves", "inside its do body", guardBeforeMerge+fixPublicNames)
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

// A connection whose startup search_path names pg_temp after public resolves to the session's
// temporary schema once a landed text's own temporary table brings it into being, as 0043's and
// 0044's migrated_ask_replies does, though the path's text and every name the guard resolves stay
// as they were: the settings check leaves that schema out, so the statements after the temporary
// table run, and a temporary table of a name of its own shadows nothing.
func TestAnExplicitPgTempOnTheStartupPathPassesALandedTemporaryTable(t *testing.T) {
	t.Parallel()
	const text = "create temporary table ib_moved on commit drop as select id from things where id <= 10;\n" +
		"update things t set a = t.a + 1 from ib_moved m where t.id = m.id;\n" +
		"update things t set b = t.b + 1 from ib_moved m where t.id = m.id"
	store := openWithSearchPath(t, openEmptyTestStore(t), "public,pg_temp")
	store.admitted = pgmigrate.AdmittedTexts{{Version: 200, Checksum: tokenChecksum(t, text), Landed: true, Reason: "a temporary table of the moved rows, dropped at the commit"}}
	set := guardBase()
	set["migrations/"+pendingName(0)] = &fstest.MapFile{Data: []byte(text)}
	outcome := guardOutcome{store: store, err: store.migrate(context.Background(), set)}
	outcome.requireApplied(t, 1)
	var moved int
	if err := store.Pool.QueryRow(context.Background(), "select count(*) from public.things where a = id + 1 and b = id + 1").Scan(&moved); err != nil {
		t.Fatal(err)
	}
	if moved != 10 {
		t.Errorf("both updates moved %d rows of things, want the 10 of the temporary table", moved)
	}
}
