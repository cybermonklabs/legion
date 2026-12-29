package store

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func propagationFixtureClasses() RowSecurityList {
	return RowSecurityList{
		"propagation_home":  {Class: RowSecurityOwned, KeyOrder: []string{"id"}, LockOrder: 100},
		"propagation_other": {Class: RowSecurityProject, KeyOrder: []string{"id"}, LockOrder: 200},
		"propagation_child": {Class: RowSecurityOwned, Parents: from{rowOf("propagation_home", "p.id = t.home_id")}},
		"propagation_twice": {Class: RowSecurityLink, EachTarget: true,
			Parents: from{rowOf("propagation_home", "p.id = t.home_id")},
			Targets: from{rowOf("propagation_home", "p.id = t.other_id")}},
		"propagation_link": {Class: RowSecurityLink, EachTarget: true, KeyOrder: []string{"id"}, LockOrder: 300,
			Parents: from{rowOf("propagation_home", "p.id = t.home_id")},
			Targets: from{rowOf("propagation_other", "p.id = t.other_id")}},
		"propagation_leaf": {Class: RowSecurityLink, EachTarget: true,
			Parents: from{rowOf("propagation_link", "p.id = t.home_id")},
			Targets: from{secondProjectOf(rowOf("propagation_link", "p.id = t.home_id"))}},
		"propagation_home_leaf": {Class: RowSecurityOwned, Parents: from{rowOf("propagation_link", "p.id = t.home_id")}},
		"propagation_target": {Class: RowSecurityLink, Unkeyed: true, TargetOnly: true, EachTarget: true, KeyOrder: []string{"id"}, LockOrder: 400,
			Targets: from{rowOf("propagation_home", "p.id = t.home_id")}},
		"propagation_target_leaf": {Class: RowSecurityLink, Unkeyed: true, TargetOnly: true, EachTarget: true,
			Targets: from{secondProjectOf(rowOf("propagation_target", "p.id = t.home_id"))}},
		"propagation_reverse": {Class: RowSecurityOwned, Owner: deploymentOwned, KeyOrder: []string{"id"}, LockOrder: 50,
			Changes: from{rowOf("propagation_home", "p.id = t.home_id"), rowOf("propagation_above", "p.id = t.home_id")}},
		"propagation_above": {Class: RowSecurityOwned, KeyOrder: []string{"id"}, LockOrder: 40,
			Parents: from{copiedRowOf(rowOf("propagation_reverse", "p.home_id = t.id"))}},
	}
}

func openPropagationFixture(t *testing.T) (*Store, RowSecurityList) {
	t.Helper()
	database, classes := openTestStore(t), propagationFixtureClasses()
	changeRow(t, database, `alter table key_fills add column if not exists started_at timestamptz;
		create table propagation_home (id int primary key, project_key text, owner text, parties text[]);
		create table propagation_other (id int primary key, project_key text);
		create table propagation_writes (relation text not null);
		create function propagation_count() returns trigger language plpgsql as $$
		begin
		  insert into propagation_writes values (tg_table_name);
		  return null;
		end $$`)
	names := slices.Sorted(maps.Keys(classes))
	for _, name := range names {
		changeRow(t, database, "create table if not exists "+name+" (id int primary key, home_id int, other_id int, body text)")
	}
	statements, err := rowSecuritySQL(classes, names)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		changeRow(t, database, statements.Columns[name])
	}
	changeRow(t, database, statements.Stamps)
	for _, name := range names {
		changeRow(t, database, "create trigger propagation_count after update on "+name+" for each row execute function propagation_count()")
	}
	return database, classes
}

func markPropagationFill(t *testing.T, database *Store, table, state string) {
	t.Helper()
	if state == "absent" {
		return
	}
	changeRow(t, database, `insert into key_fills (table_name, started_at, done_at)
		values ($1, case when $2 <> 'not started' then now() end, case when $2 = 'done' then now() end)`, table, state)
}

func propagationWrites(t *testing.T, database *Store, table string) int {
	t.Helper()
	var writes int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from propagation_writes where relation = $1`, table).Scan(&writes); err != nil {
		t.Fatal(err)
	}
	return writes
}

func fillPropagationTable(t *testing.T, database *Store, classes RowSecurityList, name string) {
	t.Helper()
	statement, err := classes.fillStatement(name)
	if err != nil {
		t.Fatal(err)
	}
	var changed int
	if err := database.Pool.QueryRow(t.Context(), statement, "(0,0)", "(4294967295,0)").Scan(&changed); err != nil {
		t.Fatal(err)
	}
}

func requirePropagationKeys(t *testing.T, database *Store, name, expected string) {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), "select to_jsonb(t) from "+name+" t order by id")
	if err != nil {
		t.Fatal(err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(held) == 0 {
		t.Fatalf("%s holds no row", name)
	}
	for _, row := range held {
		requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select $1::jsonb`, row), expected)
	}
}

func TestASourcesFirstKeysPassOverAChildTableWhoseFillHasNotStarted(t *testing.T) {
	t.Parallel()
	const (
		noKeys  = `{"project_key":null, "owner":null, "parties":null}`
		project = `{"project_key":"ALPHA", "owner":null, "parties":null}`
		person  = `{"project_key":null, "owner":"person:carol", "parties":["person:carol"]}`
	)
	for _, first := range []struct{ name, update, keys string }{
		{"a project", `update propagation_home set project_key = 'ALPHA'`, project},
		{"an owner", `update propagation_home set owner = 'person:carol', parties = '{person:carol}'`, person},
	} {
		for _, state := range []string{"absent", "not started", "started", "done"} {
			t.Run(first.name+"/"+state, func(t *testing.T) {
				t.Parallel()
				database, classes := openPropagationFixture(t)
				changeRow(t, database, `insert into propagation_child (id, home_id) values (1, 1);
					insert into propagation_home (id) values (1);
					insert into propagation_child (id, home_id) values (2, 1)`)
				markPropagationFill(t, database, "propagation_child", state)
				requirePropagationKeys(t, database, "propagation_child", noKeys)
				changeRow(t, database, first.update)
				want, keys := 0, noKeys
				if state == "started" || state == "done" {
					want, keys = 2, first.keys
				}
				if writes := propagationWrites(t, database, "propagation_child"); writes != want {
					t.Errorf("the source's first keys wrote %d child rows, want %d", writes, want)
				}
				requirePropagationKeys(t, database, "propagation_child", keys)
				fillPropagationTable(t, database, classes, "propagation_child")
				requirePropagationKeys(t, database, "propagation_child", first.keys)
			})
		}
	}
}

func TestASourcesFirstKeysDoNotLookForTheChildrenThatTheyPassOver(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, _ := openPropagationFixture(t)
	changeRow(t, database, `insert into propagation_home (id) values (1)`)
	holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if _, err := holder.Exec(ctx, `lock table propagation_child in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	writer, writerPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	written := startRowSecurityStatement(t, ctx, writer, `update propagation_home set project_key = 'ALPHA'`)
	err, early := awaitBlockedBy(t, database, holderPID, writerPID, written)
	if !early {
		t.Error("the source's first keys look for rows of a child table whose fill has not started")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if !early {
		err = testwait.Receive(t, "the source's first keys after the child table is free", written)
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestATargetOnlySourcesFirstTargetPassesOverAChildTableWhoseFillHasNotStarted(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"absent", "started"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			database, classes := openPropagationFixture(t)
			changeRow(t, database, `insert into propagation_home (id) values (1);
				insert into propagation_target (id, home_id) values (1, 1);
				insert into propagation_target_leaf (id, home_id) values (1, 1)`)
			markPropagationFill(t, database, "propagation_target", "started")
			markPropagationFill(t, database, "propagation_target_leaf", state)
			requirePropagationKeys(t, database, "propagation_target_leaf", `{"target_project_keys":null}`)
			changeRow(t, database, `update propagation_home set project_key = 'ALPHA'`)
			requirePropagationKeys(t, database, "propagation_target", `{"target_project_keys":["ALPHA"]}`)
			want, keys := 0, `{"target_project_keys":null}`
			if state == "started" {
				want, keys = 1, `{"target_project_keys":["ALPHA"]}`
			}
			if writes := propagationWrites(t, database, "propagation_target_leaf"); writes != want {
				t.Errorf("the source's first target wrote %d child rows, want %d", writes, want)
			}
			requirePropagationKeys(t, database, "propagation_target_leaf", keys)
			fillPropagationTable(t, database, classes, "propagation_target_leaf")
			requirePropagationKeys(t, database, "propagation_target_leaf", `{"target_project_keys":["ALPHA"]}`)
			changeRow(t, database, `delete from key_fills; update propagation_home set project_key = 'BETA'`)
			requirePropagationKeys(t, database, "propagation_target_leaf", `{"target_project_keys":["BETA"]}`)
		})
	}
}

func TestALaterKeyReachesAChildTableWhoseFillHasNotStarted(t *testing.T) {
	t.Parallel()
	database, _ := openPropagationFixture(t)
	changeRow(t, database, `insert into propagation_home (id, project_key) values (1, 'ALPHA'), (2, 'ALPHA');
		insert into propagation_child (id, home_id) values (1, 1);
		alter table propagation_child disable trigger user;
		insert into propagation_child (id, home_id) values (2, 1);
		alter table propagation_child enable trigger user`)
	changeRow(t, database, `update propagation_home set project_key = 'BETA' where id = 1`)
	requirePropagationKeys(t, database, "propagation_child", `{"project_key":"BETA"}`)
	changeRow(t, database, `update propagation_home set project_key = null, owner = 'person:carol', parties = '{person:carol}' where id = 1`)
	requirePropagationKeys(t, database, "propagation_child", `{"project_key":null, "owner":"person:carol"}`)
}

func TestASourcesFirstSecondProjectsPassOverAChildTableWhoseFillHasNotStarted(t *testing.T) {
	t.Parallel()
	const waiting, reached = `{"project_key":"ALPHA", "target_project_keys":null}`, `{"project_key":"ALPHA", "target_project_keys":["GAMMA"]}`
	for _, state := range []string{"absent", "not started", "started", "done"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			database, classes := openPropagationFixture(t)
			changeRow(t, database, `insert into propagation_home (id, project_key) values (1, 'ALPHA');
				insert into propagation_other (id) values (1);
				insert into propagation_link (id, home_id, other_id) values (1, 1, 1);
				insert into propagation_leaf (id, home_id) values (1, 1)`)
			markPropagationFill(t, database, "propagation_link", "started")
			markPropagationFill(t, database, "propagation_leaf", state)
			requirePropagationKeys(t, database, "propagation_leaf", waiting)
			changeRow(t, database, `update propagation_other set project_key = 'GAMMA'`)
			requirePropagationKeys(t, database, "propagation_link", reached)
			want, keys := 0, waiting
			if state == "started" || state == "done" {
				want, keys = 1, reached
			}
			if writes := propagationWrites(t, database, "propagation_leaf"); writes != want {
				t.Errorf("the source's first second projects wrote %d child rows, want %d", writes, want)
			}
			requirePropagationKeys(t, database, "propagation_leaf", keys)
			fillPropagationTable(t, database, classes, "propagation_leaf")
			requirePropagationKeys(t, database, "propagation_leaf", reached)
			changeRow(t, database, `delete from key_fills; update propagation_other set project_key = 'BETA'`)
			requirePropagationKeys(t, database, "propagation_leaf", `{"project_key":"ALPHA", "target_project_keys":["BETA"]}`)
		})
	}
}

// TestASourceThatMovesAsItGetsItsFirstSecondProjectsReachesTheRowsThatReadOnlyItsHome: such a row has its keys already, so
// no fill would look at it again.
func TestASourceThatMovesAsItGetsItsFirstSecondProjectsReachesTheRowsThatReadOnlyItsHome(t *testing.T) {
	t.Parallel()
	const nobody = `{"project_key":null, "owner":null, "parties":null}`
	for _, move := range []struct {
		name                        string
		home                        int
		update                      string
		ofTheFormerID, ofTheOtherID string
	}{
		{"to another project", 1, `update propagation_link set home_id = 2, other_id = 2`, `{"project_key":"BETA", "owner":null, "parties":null}`, nobody},
		{"to another owner", 3, `update propagation_link set home_id = 4, other_id = 2`, `{"project_key":null, "owner":"person:dave", "parties":["person:dave"]}`, nobody},
		{"to more persons of one owner", 3, `update propagation_link set home_id = 5, other_id = 2`, `{"project_key":null, "owner":"person:carol", "parties":["person:carol","person:dave"]}`, nobody},
		{"to another id", 1, `update propagation_link set id = 2, other_id = 2`, nobody, `{"project_key":"ALPHA", "owner":null, "parties":null}`},
	} {
		t.Run(move.name, func(t *testing.T) {
			t.Parallel()
			database, _ := openPropagationFixture(t)
			changeRow(t, database, `insert into propagation_home (id, project_key, owner, parties) values (1, 'ALPHA', null, null), (2, 'BETA', null, null),
				(3, null, 'person:carol', '{person:carol}'), (4, null, 'person:dave', '{person:dave}'), (5, null, 'person:carol', '{person:carol,person:dave}');
				insert into propagation_other (id, project_key) values (1, null), (2, 'GAMMA')`)
			changeRow(t, database, `insert into propagation_link (id, home_id, other_id) values (1, $1, 1)`, move.home)
			changeRow(t, database, `insert into propagation_home_leaf (id, home_id) values (1, 1), (2, 2)`)
			requirePropagationKeys(t, database, "propagation_link", `{"target_project_keys":null}`)
			changeRow(t, database, move.update)
			requirePropagationKeys(t, database, "propagation_link", `{"target_project_keys":["GAMMA"]}`)
			requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from propagation_home_leaf t where id = 1`), move.ofTheFormerID)
			requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from propagation_home_leaf t where id = 2`), move.ofTheOtherID)
		})
	}
}

func TestASourcesFirstKeysReachTheRowsThatItsChangesNameOnceTheirFillHasBegun(t *testing.T) {
	t.Parallel()
	for state, reached := range map[string]int{"absent": 0, "started": 1} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			database, _ := openPropagationFixture(t)
			changeRow(t, database, `insert into propagation_home (id) values (1);
				insert into propagation_above (id) values (1);
				alter table propagation_reverse disable trigger user;
				insert into propagation_reverse (id, home_id) values (1, 1);
				alter table propagation_reverse enable trigger user`)
			markPropagationFill(t, database, "propagation_above", state)
			changeRow(t, database, `update propagation_reverse set body = 'written'`)
			requirePropagationKeys(t, database, "propagation_reverse", `{"owner":"deployment"}`)
			for table, want := range map[string]int{"propagation_above": reached, "propagation_home": 0} {
				if writes := propagationWrites(t, database, table); writes != want {
					t.Errorf("the first keys of a row wrote %d rows of %s, which its Changes name, want %d", writes, table, want)
				}
			}
		})
	}
}

func TestAChildAndItsSourcesFirstKeysInOneTransactionAgree(t *testing.T) {
	t.Parallel()
	const child, source = `insert into propagation_child (id, home_id) values (1, 1)`, `update propagation_home set project_key = 'ALPHA'`
	for _, order := range []struct {
		name       string
		statements []string
	}{
		{"the child first", []string{child, source}},
		{"the source first", []string{source, child}},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			database, classes := openPropagationFixture(t)
			changeRow(t, database, `insert into propagation_home (id) values (1)`)
			changeRow(t, database, strings.Join(order.statements, "; "))
			fillPropagationTable(t, database, classes, "propagation_child")
			requirePropagationKeys(t, database, "propagation_child", `{"project_key":"ALPHA"}`)
		})
	}
}

func TestASourcesFirstKeysWaitForAnOpenInsertOnceTheChildsFillHasBegun(t *testing.T) {
	t.Parallel()
	for _, begun := range []bool{false, true} {
		t.Run(map[bool]string{false: "before the fill", true: "once it has begun"}[begun], func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database, classes := openPropagationFixture(t)
			changeRow(t, database, `insert into propagation_home (id) values (1)`)
			if begun {
				markPropagationFill(t, database, "propagation_child", "started")
			}
			child, childPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := child.Exec(ctx, `insert into propagation_child (id, home_id) values (1, 1)`); err != nil {
				t.Fatal(err)
			}
			source, sourcePID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			written := startRowSecurityStatement(t, ctx, source, `update propagation_home set project_key = 'ALPHA'`)
			err, early := awaitBlockedBy(t, database, childPID, sourcePID, written)
			if early == begun {
				t.Errorf("the source's first keys answered beside the open insert: %t (%v), want %t", early, err, !begun)
			}
			if err := child.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if !early {
				err = testwait.Receive(t, "the source's first keys after the insert commits", written)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := source.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if !begun {
				requirePropagationKeys(t, database, "propagation_child", `{"project_key":null}`)
				fillPropagationTable(t, database, classes, "propagation_child")
			}
			requirePropagationKeys(t, database, "propagation_child", `{"project_key":"ALPHA"}`)
		})
	}
}

func TestAChildThatNamesOneSourceTwiceIsWrittenOnce(t *testing.T) {
	t.Parallel()
	database, _ := openPropagationFixture(t)
	changeRow(t, database, `insert into propagation_home (id, project_key) values (1, 'ALPHA');
		insert into propagation_twice (id, home_id, other_id) values (1, 1, 1);
		update propagation_home set project_key = 'BETA'`)
	requirePropagationKeys(t, database, "propagation_twice", `{"project_key":"BETA", "target_project_keys":["BETA"]}`)
	if writes := propagationWrites(t, database, "propagation_twice"); writes != 1 {
		t.Errorf("one change of a source wrote its child %d times, want 1", writes)
	}
}

func TestASessionsFirstRowReachesOlderAndLaterTiesBeforeTheirFillStarts(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	changeRow(t, database, `alter table key_fills add column if not exists started_at timestamptz`)
	installPropagation(t, database, contentSQLRegistry())
	plant(t, database, "projects", map[string]any{"key": "ALPHA"})
	changeRow(t, database, `insert into session_owners (session_id, login) values ('late', 'carol')`)
	use := SessionUse{Session: "late", Person: "carol", Project: "ALPHA", Projects: []string{"ALPHA"}, Broker: true}
	if _, err := RecordSessionUse(ctx, database.Pool, use); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `insert into session_owners (session_id, login) values ('late', 'dave')`)
	for _, login := range []string{"carol", "dave"} {
		requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from session_owners t where session_id = 'late' and login = $1`, login),
			`{"project_key":"ALPHA", "owner":null, "parties":null}`)
	}
}
