package pgmigrate

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// keyTableLimit separates the small key tables from big, which keyFixtureSQL fills beyond it.
const keyTableLimit int64 = 65536

const keyFixtureSQL = `
insert into big select g, g from generate_series(2001, 10000) g;
create table key_parent (id int primary key, note int) with (autovacuum_enabled = off);
insert into key_parent values (1, 0), (2, 0);
create table key_child (id int primary key, parent_id int) with (autovacuum_enabled = off);
insert into key_child values (1, 1);
`

// keyConstraint adds the same named key with the actions each fixture needs.
func keyConstraint(actions string) string {
	return "alter table key_child add constraint key_child_parent foreign key (parent_id) references key_parent (id) " + actions + ";\n"
}

// keyTrigger writes big when event fires on table; it returns null because each test uses an
// AFTER trigger, whose return value cannot suppress the action's write.
func keyTrigger(table, event string) string {
	return "create function " + table + "_write() returns trigger language plpgsql as $$ begin " + writesBig + "; return null; end $$;\n" +
		"create trigger " + table + "_write after " + event + " on " + table + " for each row execute function " + table + "_write();\n"
}

// keyRow adds key routes and fixture calibration to routeRow. Its reaches remain code routes;
// keyReaches use the same route fragments, but print through a key rather than through code.
// through holds tables a key only checks, and notWritten holds tables no action may write.
// before is an earlier pending migration even when the keys themselves come from the catalog.
type keyRow struct {
	routeRow
	fixture, keys, before string
	keyReaches            []reached
	within                []string
	above                 []string
	through               map[string]string
	notWritten            []string
}

// The census counts each foreign-key action as a write of its referencing table, with the
// action's write kind. It follows the update triggers, the not-valid check an earlier pending
// migration adds, and the defaults set default evaluates, since Postgres runs that code on the
// action's rows. Cascades continue through further keys, including two paths that change
// different columns of one table: the second path must not lose the key on that column. Every
// key is read once from the catalog and once from an earlier pending migration. Each fixture
// keeps its key tables below the limit and big above it, so only big's hidden write is refused.
// Keys that only check rows, and keys on columns an action leaves unchanged, run no such code.
// Each runnable migration runs on a separate copy of its fixture in a transaction rolled back.
func TestCensusReadsTheTablesAForeignKeyActionWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	keyReach := func(table, action string) reached {
		return reached{table: table, route: []string{"statement 1 ", table, action}}
	}
	big := func(table string) []reached {
		return []reached{{table: "big", route: []string{"statement 1 ", table, ", which inserts into big"}}}
	}
	const update = "update key_parent set id = 3 where id = 1;"
	const del = "delete from key_parent where id = 1;"
	rows := []keyRow{
		{routeRow: routeRow{name: "on update cascade runs the written table's trigger", migrations: []string{update},
			reaches: big("whose trigger key_child_write runs key_child_write("), runs: true},
			fixture: keyTrigger("key_child", "update"), keys: keyConstraint("on update cascade"),
			keyReaches: []reached{keyReach("key_child", "on update cascade")}},
		{routeRow: routeRow{name: "on update cascade runs an earlier pending not valid check", migrations: []string{update},
			reaches: big("key_child"), runs: true}, keys: keyConstraint("on update cascade"),
			before: "create function key_check() returns boolean language plpgsql as $$ begin " + writesBig + "; return true; end $$;\n" +
				"alter table key_child add constraint key_child_check check (key_check()) not valid;",
			keyReaches: []reached{keyReach("key_child", "on update cascade")}},
		{routeRow: routeRow{name: "on update set null", migrations: []string{update}, refusesNothing: true, runs: true},
			keys: keyConstraint("on update set null"), keyReaches: []reached{keyReach("key_child", "on update set null")}},
		{routeRow: routeRow{name: "on update set default evaluates the column default", migrations: []string{update},
			reaches: big("key_child"), runs: true}, keys: keyConstraint("on update set default"),
			fixture: "create function key_default() returns int language plpgsql as $$ begin " + writesBig + "; return null; end $$;\n" +
				"alter table key_child alter column parent_id set default key_default();",
			keyReaches: []reached{keyReach("key_child", "on update set default")}},
		{routeRow: routeRow{name: "on delete cascade runs delete triggers", migrations: []string{del},
			reaches: big("whose trigger key_child_write runs key_child_write("), runs: true},
			fixture: keyTrigger("key_child", "delete"), keys: keyConstraint("on delete cascade"),
			keyReaches: []reached{keyReach("key_child", "on delete cascade")}},
		{routeRow: routeRow{name: "on delete set null runs update triggers", migrations: []string{del},
			reaches: big("whose trigger key_child_write runs key_child_write("), runs: true},
			fixture: keyTrigger("key_child", "update"), keys: keyConstraint("on delete set null"),
			keyReaches: []reached{keyReach("key_child", "on delete set null")}},
		{routeRow: routeRow{name: "a two step update cascade", migrations: []string{update}, reaches: big("key_grand"), runs: true},
			fixture: "alter table key_child add unique (parent_id);\n" +
				"create table key_grand (id int primary key, parent_id int) with (autovacuum_enabled = off);\n" +
				"insert into key_grand values (1, 1);\n" + keyTrigger("key_grand", "update"),
			keys: keyConstraint("on update cascade") +
				"alter table key_grand add constraint key_grand_parent foreign key (parent_id) references key_child (parent_id) on update cascade;",
			within: []string{"key_grand"}, keyReaches: []reached{
				keyReach("key_child", "on update cascade"), keyReach("key_grand", "on update cascade")}},
		// The direct path to key_merge sorts first and changes only a. The path through
		// key_step must read key_merge again with b changed, or it loses key_next.
		{routeRow: routeRow{name: "two paths change different columns of one table", migrations: []string{update}, reaches: big("key_next"), runs: true},
			fixture: `
create table key_merge (a int, b int unique) with (autovacuum_enabled = off);
create table key_step (id int primary key) with (autovacuum_enabled = off);
create table key_next (id int primary key) with (autovacuum_enabled = off);
insert into key_merge values (1, 1);
insert into key_step values (1);
insert into key_next values (1);
` + keyTrigger("key_next", "update"),
			keys: `
alter table key_merge add constraint key_merge_a foreign key (a) references key_parent (id) on update cascade;
alter table key_step add constraint key_step_parent foreign key (id) references key_parent (id) on update cascade;
alter table key_merge add constraint key_merge_b foreign key (b) references key_step (id) on update cascade;
alter table key_next add constraint key_next_merge foreign key (id) references key_merge (b) on update cascade;
`, within: []string{"key_merge", "key_step", "key_next"}, keyReaches: []reached{
				keyReach("key_merge", "on update cascade"), keyReach("key_step", "on update cascade"), keyReach("key_next", "on update cascade")}},
		{routeRow: routeRow{name: "control: on update no action only checks the child", migrations: []string{update},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
			fixture: "update key_child set parent_id = null;\n" + keyTrigger("key_child", "update"), keys: keyConstraint("on update no action"),
			through: map[string]string{"key_child": "key_parent"}, notWritten: []string{"key_child"}},
		{routeRow: routeRow{name: "control: a further key references a column the cascade leaves unchanged", migrations: []string{update},
			notRead: []string{"big"}, refusesNothing: true, runs: true},
			fixture: "create table key_other (id int primary key, child_id int) with (autovacuum_enabled = off);\n" +
				"insert into key_other values (1, 1);\n" + keyTrigger("key_other", "update"),
			keys: keyConstraint("on update cascade") +
				"alter table key_other add constraint key_other_child foreign key (child_id) references key_child (id) on update cascade;",
			within: []string{"key_other"}, notWritten: []string{"key_other"}},
	}
	runKeyRoutes(t, ctx, rows, true)
}

// A cascading delete writes the referencing table's rows, so a child above the limit is refused
// on its own size even when the parent is small and the delete names one key. No action and
// restrict only check the child and retain the foreign-key reading without a size refusal. An
// update that sets no referenced column runs no action, and truncate cascade keeps its existing
// reading. The child rows reference a different parent, so Postgres accepts every control too.
func TestCensusJudgesATableAForeignKeyActionWritesOnItsSize(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const filled = "insert into key_child select g, 2 from generate_series(2, 5000) g;\nupdate key_child set parent_id = 2 where id = 1;"
	const del = "delete from key_parent where id = 1;"
	rows := []keyRow{
		{routeRow: routeRow{name: "on delete cascade refuses the child", migrations: []string{del}, runs: true},
			keys: keyConstraint("on delete cascade"), keyReaches: []reached{{table: "key_child", route: []string{"statement 1 ", "key_child", "on delete cascade"}}}},
		{routeRow: routeRow{name: "control: no action only checks the child", migrations: []string{del}, refusesNothing: true, runs: true},
			keys: keyConstraint("on delete no action"), through: map[string]string{"key_child": "key_parent"}, notWritten: []string{"key_child"}},
		{routeRow: routeRow{name: "control: restrict only checks the child", migrations: []string{del}, refusesNothing: true, runs: true},
			keys: keyConstraint("on delete restrict"), through: map[string]string{"key_child": "key_parent"}, notWritten: []string{"key_child"}},
		{routeRow: routeRow{name: "control: an update sets no referenced column", migrations: []string{"update key_parent set note = 1 where id = 1;"}, refusesNothing: true, runs: true},
			keys: keyConstraint("on update cascade"), through: map[string]string{"key_child": "key_parent"}, notWritten: []string{"key_child"}},
		{routeRow: routeRow{name: "control: truncate cascade keeps its reading", migrations: []string{"truncate key_parent cascade;"}, refusesNothing: true, runs: true},
			keys: keyConstraint("on delete cascade on update cascade"), through: map[string]string{"key_child": "key_parent"}, notWritten: []string{"key_child"}},
	}
	for i := range rows {
		rows[i].fixture = filled
		rows[i].above = []string{"key_child"}
	}
	runKeyRoutes(t, ctx, rows, false)
}

// The census refuses an action whose written table runs code it cannot read, naming the
// statement, the key and the reason. A delete trigger calls lo_unlink, a volatile built-in with
// no known effect; an update trigger EXECUTEs SQL built from its row. A trigger calling only a
// stable built-in refuses nothing. The readable migrations run on a separate fixture copy in a
// transaction rolled back; lo_unlink(0) is not run because no such large object exists.
func TestCensusRefusesAForeignKeyActionItCannotFollow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	trigger := func(event, body string) string {
		return "create function key_unread() returns trigger language plpgsql as $$ begin " + body + "; return null; end $$;\n" +
			"create trigger key_child_unread after " + event + " on key_child for each row execute function key_unread();"
	}
	runKeyRoutes(t, ctx, []keyRow{
		{routeRow: routeRow{name: "a delete action runs an unknown volatile native", migrations: []string{"delete from key_parent where id = 1;"},
			refusal: codeRefusal(1), reason: "lo_unlink is a native function whose effect the census does not know", naming: "key_child_parent"},
			fixture: trigger("delete", "perform lo_unlink(0)"), keys: keyConstraint("on delete cascade")},
		{routeRow: routeRow{name: "an update action runs row dependent execute", migrations: []string{"update key_parent set id = 3 where id = 1;"},
			refusal: codeRefusal(1), reason: "its body runs dynamic SQL (EXECUTE) at line", naming: "key_child_parent", runs: true},
			fixture: trigger("update", "execute 'delete from big where note = ' || new.parent_id::text"), keys: keyConstraint("on update cascade")},
		{routeRow: routeRow{name: "control: an action runs only a stable built-in", migrations: []string{"delete from key_parent where id = 1;"},
			refusesNothing: true, notRead: []string{"big"}, runs: true},
			fixture: trigger("delete", "perform now()"), keys: keyConstraint("on delete cascade")},
	}, false)
}

// runKeyRoutes gives each row its own fixture and execution copy. Where pendingKeys is true,
// each row is also read with its keys added by an earlier pending migration instead of catalog
// constraints. Subtests share no database, and run serially so their reads never overlap.
func runKeyRoutes(t *testing.T, ctx context.Context, rows []keyRow, pendingKeys bool) {
	t.Helper()
	sources := []string{"catalog"}
	if pendingKeys {
		sources = append(sources, "earlier pending migration")
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			for _, source := range sources {
				t.Run(source, func(t *testing.T) {
					fixture := keyFixtureSQL + row.fixture
					var migrations []string
					if source == "catalog" {
						fixture += row.keys
					} else {
						migrations = append(migrations, row.keys)
					}
					if row.before != "" {
						migrations = append(migrations, row.before)
					}
					migrations = append(migrations, row.migrations...)
					conn, check := codeDatabases(t, ctx, fixture)
					checkKeyRoutes(t, ctx, conn, check, row, migrations)
				})
			}
		})
	}
}

// checkKeyRoutes is checkRoutes under keyTableLimit, which leaves the key tables small enough
// to distinguish their action's route from a refusal of the directly named parent. It checks
// only the last migration, so a definition's earlier census cannot supply the expected route.
func checkKeyRoutes(t *testing.T, ctx context.Context, conn, check *pgx.Conn, row keyRow, sqls []string) {
	t.Helper()
	within := append([]string{"key_parent"}, row.within...)
	if !slices.Contains(row.above, "key_child") {
		within = append(within, "key_child")
	}
	above := append([]string{"big"}, row.above...)
	for name, size := range relationSizes(t, ctx, conn, append(within, above...)...) {
		if wantAbove := slices.Contains(above, name); (size > keyTableLimit) != wantAbove {
			t.Fatalf("fixture: %s is %d bytes; want above limit %v (limit %d)", name, size, wantAbove, keyTableLimit)
		}
	}
	if row.runs {
		requireRuns(t, ctx, check, sqls)
	}
	report, err := censusWith(ctx, conn, sqls, CensusOptions{TableLimit: keyTableLimit})
	if err != nil {
		t.Fatalf("census: %v", err)
	}
	entry := report.Pending[len(report.Pending)-1]
	var out strings.Builder
	report.Write(&out)
	var lines []string
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.HasPrefix(line, "census: "+entry.Migration.Name+" touches ") {
			lines = append(lines, line)
		}
	}
	checkReach := func(r reached, via string) {
		if !slices.ContainsFunc(lines, func(line string) bool { return touchesThrough(line, r.table, via, r.route) }) {
			t.Errorf("the census prints no line touches %s through %s (…) naming %q:\n%s", r.table, via, r.route, out.String())
		}
		table, ok := tableNamed(entry, r.table)
		if !ok || !table.Exists {
			t.Errorf("the census reads %s as %+v (found %v); want an existing table, not Through", r.table, table, ok)
		}
		if slices.Contains(above, r.table) && !slices.ContainsFunc(entry.Refusals, func(refusal string) bool {
			return strings.HasPrefix(refusal, r.table+" is ") && strings.Contains(refusal, "a table a migration touches may be") &&
				strings.Contains(refusal, "reaches it through "+via+" (")
		}) {
			t.Errorf("the census refused %q; want %s refused for its size as a table it reaches through %s", entry.Refusals, r.table, via)
		}
	}
	for _, r := range row.reaches {
		checkReach(r, r.via())
	}
	for _, r := range row.keyReaches {
		checkReach(r, "a key")
	}
	for table, through := range row.through {
		if !slices.ContainsFunc(entry.Tables, func(got TableCensus) bool { return got.Name == table && got.Exists && got.Through == through }) {
			t.Errorf("the census reads %+v; want %s only through a foreign key with %s", entry.Tables, table, through)
		}
	}
	for _, table := range row.notWritten {
		if slices.ContainsFunc(lines, func(line string) bool { return touchesThrough(line, table, "a key", nil) }) {
			t.Errorf("the census reads %s as written by an action, which changes no referenced column:\n%s", table, out.String())
		}
	}
	for _, table := range row.notRead {
		if slices.ContainsFunc(entry.Tables, func(got TableCensus) bool { return got.Name == table }) {
			t.Errorf("the census reads %s, which no action or code it runs writes:\n%s", table, out.String())
		}
	}
	if row.refusal != "" && !slices.ContainsFunc(entry.Refusals, func(refusal string) bool {
		return strings.HasPrefix(refusal, row.refusal) && strings.Contains(refusal, row.reason) && strings.Contains(refusal, row.naming)
	}) {
		t.Errorf("the census refused %q; want a refusal starting %q, saying %q and naming %q", entry.Refusals, row.refusal, row.reason, row.naming)
	}
	if row.refusesNothing && len(entry.Refusals) != 0 {
		t.Errorf("the census refused %q; want no refusal", entry.Refusals)
	}
	if row.refusal == "" && len(row.reaches) == 0 && len(row.keyReaches) == 0 && !row.refusesNothing {
		t.Fatalf("fixture %q has no census check", row.name)
	}
}
