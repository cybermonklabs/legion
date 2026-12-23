package capabilitycensus

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
)

// admittedWrites are the writes of Census.Resolution the tests of writeRunFaults admit.
var admittedWrites = []ResolutionWrite{
	{Site: SiteKey{Function: "api.server.personalTokenActor", Form: "Exec", Ordinal: 1}, Table: "agent_read_tokens", Columns: []string{"last_used_at"}},
	{Site: SiteKey{Function: "api.server.personalTokenActor", Form: "Exec", Ordinal: 1}, Table: "agent_tokens", Columns: []string{"last_used_at"}},
	{Site: SiteKey{Function: "dpopreplay.DPoPProofs.CheckAndSetDPoPProofUsed", Form: "QueryRow", Ordinal: 1}, Table: "dpop_proofs", Columns: []string{"expires_at", "htu", "jti"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.Confirm", Form: "Exec", Ordinal: 1}, Table: "people", Columns: []string{"confirmed_at", "refresh_token"}},
	{Site: SiteKey{Function: "peoplestore.PgSessionStore.RevokeSessions", Form: "Exec", Ordinal: 1}, Table: "user_sessions", Columns: []string{"generation", "login"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.EndSubject", Form: "Begin", Ordinal: 1}},
}

// A trigger the migrations leave on a table an entry of Census.Resolution writes, as their latest
// create, rename and drop of it and of its table and columns leave it, reports where it can fire
// on an entry's write and Census.Triggers does not name it: a trigger for each statement, the
// default, an insert or a delete trigger, and an update trigger with no OF list or whose OF list
// names a column the entry writes. An update trigger whose OF list names no such column, a
// trigger on a table no entry writes, one dropped alone or with its table, and one named with the
// code its reason reads are none; a name whose code moved, and a name of no such trigger, report.
func TestTheMigrationsNameEachTriggerThatCanFireOnAnAdmittedWrite(t *testing.T) {
	t.Parallel()
	migration := `create function people_signin_epoch_advance() returns trigger language plpgsql as $$
begin
  new.signin_epoch := old.signin_epoch + 1;
  return new;
end $$;
create trigger people_signin_epoch_advance before update of signed_in_at, signin_epoch on people
  for each row execute function people_signin_epoch_advance();
create function audited() returns trigger language plpgsql as $$ begin insert into audit values (new.email); return new; end $$;
create trigger people_confirmed_audit after update of confirmed_at on people for each row execute function audited();
create trigger people_signed_in after update of signed_in_at on people for each row execute function audited();
create trigger people_renamed_column after update of confirmed_on on people for each row execute function audited();
alter table people rename column confirmed_on to confirmed_at;
create trigger tokens_inserted after insert on agent_tokens for each row execute function audited();
create trigger tokens_moved after update of last_used_at on agent_tokens for each row execute function audited();
alter trigger tokens_moved on agent_tokens rename to tokens_kept;
create trigger read_tokens_deleted after delete on old_read_tokens for each row execute function audited();
alter table old_read_tokens rename to agent_read_tokens;
create trigger proofs_statement after update of other on dpop_proofs execute function audited();
create trigger proofs_dropped after insert on dpop_proofs for each row execute function audited();
drop trigger if exists proofs_dropped on dpop_proofs;
create trigger sessions_before after insert on user_sessions for each row execute function audited();
drop table user_sessions;
create trigger sessions_updated before update on public.user_sessions for each row execute procedure audited();
create trigger steps_inserted after insert on steps for each row execute function audited();`
	named := map[string]Trigger{
		"trigger people.people_signin_epoch_advance": {Code: "30ebbb1a363030ae",
			Reason: "it fires on an update that writes signed_in_at or signin_epoch, which no entry writes, and only sets NEW.signin_epoch"},
		"trigger agent_read_tokens.read_tokens_deleted": {Code: "2fba94eb54e1c984", Reason: "a delete of a token's row, which no entry makes"},
		"trigger agent_tokens.tokens_kept":              {Code: "0123456789abcdef", Reason: "a pin of code the trigger no longer hashes to"},
		"trigger people.people_gone":                    {Code: "0123456789abcdef", Reason: "a name of a trigger the migrations do not leave"},
	}
	wantWriteRunFaults(t, migration, named, []string{
		"the trigger agent_tokens.tokens_inserted can fire on the write of api.server.personalTokenActor (Exec 1), and runs audited",
		"Census.Triggers pins trigger agent_tokens.tokens_kept as 0123456789abcdef",
		"the trigger dpop_proofs.proofs_statement can fire on the write of dpopreplay.DPoPProofs.CheckAndSetDPoPProofUsed (QueryRow 1), and runs audited",
		"the trigger people.people_confirmed_audit can fire on the write of peoplestore.PgPeopleStore.Confirm (Exec 1), and runs audited",
		"the trigger people.people_renamed_column can fire on the write of peoplestore.PgPeopleStore.Confirm (Exec 1), and runs audited",
		"the trigger user_sessions.sessions_updated can fire on the write of peoplestore.PgSessionStore.RevokeSessions (Exec 1), and runs audited",
		"Census.Triggers names trigger people.people_gone, and the migrations leave no such",
	})
}

// A rule the migrations leave on a table an entry of Census.Resolution writes reports, whatever it
// does, unless Census.Triggers names it, and so does each table that takes the writes of such a
// table, a partition or an inheritance child of it or of another such table, as their latest
// create, attach, inherit, detach, rename and drop leave them. A rule or a child of a table no
// entry writes, a dropped rule, a detached partition, and a rule named with the code its reason
// reads are none; a name of no such child reports.
func TestTheMigrationsNameEachRuleAndChildOfAWrittenTable(t *testing.T) {
	t.Parallel()
	migration := `create rule people_audit as on update to people do also insert into audit values (new.email);
create rule tokens_quiet as on delete to agent_tokens do instead nothing;
create rule people_gone as on insert to people do instead nothing;
drop rule people_gone on people;
create rule proofs_old as on update to old_proofs do instead nothing;
alter table old_proofs rename to dpop_proofs;
create rule steps_audit as on update to steps do also insert into audit values (new.key);
create table people_2026 partition of people for values in ('a');
create table people_2026_a partition of people_2026 for values in ('b');
create table sessions_archive (like user_sessions);
alter table sessions_archive inherit user_sessions;
create table tokens_old partition of agent_tokens for values in ('x');
alter table agent_tokens detach partition tokens_old;
create table steps_old () inherits (steps);`
	named := map[string]Trigger{
		"rule agent_tokens.tokens_quiet":       {Code: "160a7ecd8b370dfa", Reason: "a delete of a token's row, which no entry makes, does nothing"},
		"child sessions_gone of user_sessions": {Code: "0123456789abcdef", Reason: "a name of a child the migrations do not leave"},
	}
	wantWriteRunFaults(t, migration, named, []string{
		"the table people_2026, a partition or an inheritance child of people, takes each write of people its rows match",
		"the table people_2026_a, a partition or an inheritance child of people_2026, takes each write of people_2026 its rows match",
		"the table sessions_archive, a partition or an inheritance child of user_sessions, takes each write of user_sessions its rows match",
		"the rule dpop_proofs.proofs_old runs where a write of dpop_proofs runs",
		"the rule people.people_audit runs where a write of people runs",
		"Census.Triggers names child sessions_gone of user_sessions, and the migrations leave no such",
	})
}

// wantWriteRunFaults fails t unless writeRunFaults gives, for migration, the one migration of a
// directory, admittedWrites and named, the faults that start with wants, in order.
func wantWriteRunFaults(t *testing.T, migration string, named map[string]Trigger, wants []string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "0001_writes.up.sql"), []byte(migration), 0o600); err != nil {
		t.Fatal(err)
	}
	read := readMigrations(t, dir)
	if len(read.faults) > 0 {
		t.Fatalf("the migrations give the faults %q, want none", read.faults)
	}
	faults := writeRunFaults(read, admittedWrites, named)
	if len(faults) != len(wants) {
		t.Fatalf("the migrations give the faults %q, want those starting %q", faults, wants)
	}
	for index, want := range wants {
		if !strings.HasPrefix(faults[index], want) {
			t.Errorf("the migrations' fault %d is %q, want one starting %q", index, faults[index], want)
		}
	}
}

// migrationTrigger is a trigger the migrations leave, as the latest create, rename and drop of it,
// of its table and of its columns leave it: its table and its name; the events it fires on
// (CreateTrigStmt.Events); each column of its update's OF list, none where it has none; whether it
// fires for each row, where it fires for each statement otherwise; its function, by name; its
// statement; and, once readMigrations has read every migration, the text of each definition of its
// function they leave.
type migrationTrigger struct {
	table, name, function, statement string
	events                           int32
	columns, functions               []string
	row                              bool
}

// The events a trigger fires on, as CreateTrigStmt.Events holds them (Postgres's pg_trigger.h).
const (
	triggerInsert = 1 << 2
	triggerDelete = 1 << 3
	triggerUpdate = 1 << 4
)

// key is trigger's table and name, "<table>.<trigger>".
func (trigger migrationTrigger) key() string {
	return trigger.table + "." + trigger.name
}

// fires reports whether trigger can fire on a write of columns of its table: it fires for each
// statement, on an insert or a delete, or on an update with no OF list or one that names one of
// columns.
func (trigger migrationTrigger) fires(columns []string) bool {
	switch {
	case !trigger.row || trigger.events&(triggerInsert|triggerDelete) != 0:
		return true
	case trigger.events&triggerUpdate != 0:
		return len(trigger.columns) == 0 || slices.ContainsFunc(trigger.columns, func(column string) bool { return slices.Contains(columns, column) })
	}
	return false
}

// addLines adds to lines what a reason that leans on trigger reads: its statement and each
// definition of its function.
func (trigger migrationTrigger) addLines(lines map[string]bool) {
	lines["trigger "+trigger.key()+" "+trigger.statement] = true
	for _, definition := range trigger.functions {
		lines["function "+trigger.function+" "+definition] = true
	}
}

// migrationRule is a rule the migrations leave on a table, as the latest create, rename and drop
// of it and of its table leave it: its table, its name and its statement.
type migrationRule struct {
	table, name, statement string
}

// key is rule's table and name, "<table>.<rule>".
func (rule migrationRule) key() string {
	return rule.table + "." + rule.name
}

// migrationChild is a table the migrations leave as a partition or an inheritance child of
// another, as the latest create, attach, inherit, detach, rename and drop of it and of its parents
// leave it: its name, each table whose writes it takes, and each statement that made it a child.
type migrationChild struct {
	table      string
	parents    []string
	statements []string
}

// writeRunFaults is the fault of what runs where a write of a table an entry of writes
// (Census.Resolution) writes runs, which the entry's table and columns do not show, each by its
// name in named (Census.Triggers): a trigger on such a table that can fire on an entry's write
// (fires), "trigger <table>.<trigger>"; a rule on such a table, whatever it does, "rule
// <table>.<rule>"; and a table that takes the writes of such a table or of another such child, a
// partition or an inheritance child, whose own triggers fire there, "child <table> of <parent>",
// each where named does not name it; one named whose code is not what its entry pins; and an entry
// of named that names none of these.
func writeRunFaults(read migrationsRead, writes []ResolutionWrite, named map[string]Trigger) []string {
	admitted := map[string][]ResolutionWrite{}
	for _, write := range writes {
		if write.Table != "" {
			admitted[write.Table] = append(admitted[write.Table], write)
		}
	}
	// roots is, for each table that takes the writes of a table of admitted or of another such
	// table, each table of admitted whose writes it takes.
	roots := map[string][]string{}
	for changed := true; changed; {
		changed = false
		for _, child := range read.children {
			for _, parent := range child.parents {
				from := slices.Clone(roots[parent])
				if admitted[parent] != nil {
					from = append(from, parent)
				}
				for _, root := range from {
					if !slices.Contains(roots[child.table], root) {
						roots[child.table], changed = append(roots[child.table], root), true
					}
				}
			}
		}
	}
	addWrites := func(lines map[string]bool, tables ...string) {
		for _, table := range tables {
			for _, write := range admitted[table] {
				lines["writes "+write.Table+" "+strings.Join(write.Columns, ", ")] = true
			}
		}
	}
	// unnamed is the fault of each name of runs where named does not name it, "" for none.
	unnamed, codes := map[string]string{}, map[string]string{}
	for _, trigger := range read.triggers {
		if admitted[trigger.table] == nil {
			continue
		}
		key := "trigger " + trigger.key()
		var firing []string
		for _, write := range admitted[trigger.table] {
			if trigger.fires(write.Columns) {
				firing = append(firing, write.Site.Function+" ("+write.Site.Form+" "+strconv.Itoa(write.Site.Ordinal)+")")
			}
		}
		if len(firing) > 0 {
			unnamed[key] = "the trigger " + trigger.key() + " can fire on the write of " + strings.Join(firing, ", ") + ", and runs " + trigger.function +
				", whose code the census does not read"
		}
		lines := map[string]bool{}
		trigger.addLines(lines)
		addWrites(lines, trigger.table)
		codes[key] = linesHash(lines)
	}
	for _, rule := range read.rules {
		if admitted[rule.table] == nil {
			continue
		}
		key := "rule " + rule.key()
		unnamed[key] = "the rule " + rule.key() + " runs where a write of " + rule.table + " runs, and the census does not read what it does"
		lines := map[string]bool{"rule " + rule.key() + " " + rule.statement: true}
		addWrites(lines, rule.table)
		codes[key] = linesHash(lines)
	}
	for _, child := range read.children {
		for _, parent := range child.parents {
			if admitted[parent] == nil && roots[parent] == nil {
				continue
			}
			key := "child " + child.table + " of " + parent
			unnamed[key] = "the table " + child.table + ", a partition or an inheritance child of " + parent + ", takes each write of " + parent +
				" its rows match, which fires the triggers on it, and the census does not read them"
			lines := map[string]bool{}
			for _, statement := range child.statements {
				lines["table "+child.table+" "+statement] = true
			}
			for _, trigger := range read.triggers {
				if trigger.table == child.table {
					trigger.addLines(lines)
				}
			}
			addWrites(lines, roots[child.table]...)
			codes[key] = linesHash(lines)
		}
	}
	var faults []string
	for _, key := range slices.Sorted(maps.Keys(codes)) {
		switch entry, ok := named[key]; {
		case !ok && unnamed[key] != "":
			faults = append(faults, unnamed[key]+": name it in Census.Triggers as "+strconv.Quote(key)+", with what it does there and why a caller's "+
				"resolution may do that, pinning "+codes[key])
		case ok && entry.Code != codes[key]:
			faults = append(faults, "Census.Triggers pins "+key+" as "+entry.Code+", and what its reason reads, the statements that make it, what it "+
				"runs and the writes Census.Resolution admits of the tables it runs on, now hashes to "+codes[key]+": read its reason again against them, "+
				"and pin the new hash where it holds")
		}
	}
	for _, key := range slices.Sorted(maps.Keys(named)) {
		if codes[key] == "" {
			faults = append(faults, "Census.Triggers names "+key+", and the migrations leave no such trigger, rule or child of a table Census.Resolution "+
				"writes: take it off")
		}
	}
	return faults
}

// writeRuns reads, by Postgres's parser, a statement of a migration on what runs where a write of
// a table runs into state: a create, a rename or a drop of a trigger or of a rule; a create of a
// partition or of an inheritance child, an attach, an inherit, a detach and a no inherit; a rename
// of a column, whose triggers' OF lists keep to it; and a rename of a table, whose triggers, rules
// and children keep to it, or a drop of one, which drops its triggers and rules. It answers the
// fault of one the parser does not read, since the census then cannot tell what a write of the
// table runs.
func (state migrationState) writeRuns(statement string) string {
	tree, err := pgquery.Parse(statement)
	if err != nil || len(tree.GetStmts()) != 1 {
		return "holds a statement on a trigger, a rule, a partition, an inheritance child, a table's name or a column's name that Postgres's parser " +
			"does not read as one statement, so the census cannot tell what a write of the table runs"
	}
	switch node := tree.GetStmts()[0].GetStmt().GetNode().(type) {
	case *pg_query.Node_CreateTrigStmt:
		created := node.CreateTrigStmt
		function := nodeNames(created.GetFuncname())
		trigger := migrationTrigger{table: created.GetRelation().GetRelname(), name: created.GetTrigname(), function: function[len(function)-1],
			statement: statement, events: created.GetEvents(), columns: nodeNames(created.GetColumns()), row: created.GetRow()}
		state.triggers[trigger.key()] = trigger
	case *pg_query.Node_RuleStmt:
		rule := migrationRule{table: node.RuleStmt.GetRelation().GetRelname(), name: node.RuleStmt.GetRulename(), statement: statement}
		state.rules[rule.key()] = rule
	case *pg_query.Node_CreateStmt:
		for _, parent := range node.CreateStmt.GetInhRelations() {
			state.inherit(node.CreateStmt.GetRelation().GetRelname(), parent.GetRangeVar().GetRelname(), statement)
		}
	case *pg_query.Node_AlterTableStmt:
		table := node.AlterTableStmt.GetRelation().GetRelname()
		for _, command := range node.AlterTableStmt.GetCmds() {
			switch altered := command.GetAlterTableCmd(); altered.GetSubtype() {
			case pg_query.AlterTableType_AT_AttachPartition:
				state.inherit(altered.GetDef().GetPartitionCmd().GetName().GetRelname(), table, statement)
			case pg_query.AlterTableType_AT_DetachPartition, pg_query.AlterTableType_AT_DetachPartitionFinalize:
				state.disinherit(altered.GetDef().GetPartitionCmd().GetName().GetRelname(), table)
			case pg_query.AlterTableType_AT_AddInherit:
				state.inherit(table, altered.GetDef().GetRangeVar().GetRelname(), statement)
			case pg_query.AlterTableType_AT_DropInherit:
				state.disinherit(table, altered.GetDef().GetRangeVar().GetRelname())
			}
		}
	case *pg_query.Node_DropStmt:
		for _, object := range node.DropStmt.GetObjects() {
			names := nodeNames(object.GetList().GetItems())
			switch removes := node.DropStmt.GetRemoveType(); {
			case removes == pg_query.ObjectType_OBJECT_TRIGGER && len(names) >= 2:
				delete(state.triggers, names[len(names)-2]+"."+names[len(names)-1])
			case removes == pg_query.ObjectType_OBJECT_RULE && len(names) >= 2:
				delete(state.rules, names[len(names)-2]+"."+names[len(names)-1])
			case removes == pg_query.ObjectType_OBJECT_TABLE && len(names) >= 1:
				state.dropTable(names[len(names)-1])
			}
		}
	case *pg_query.Node_RenameStmt:
		renamed := node.RenameStmt
		table, from, to := renamed.GetRelation().GetRelname(), renamed.GetSubname(), renamed.GetNewname()
		switch renamed.GetRenameType() {
		case pg_query.ObjectType_OBJECT_TRIGGER:
			if trigger, ok := state.triggers[table+"."+from]; ok {
				delete(state.triggers, trigger.key())
				trigger.name = to
				state.triggers[trigger.key()] = trigger
			}
		case pg_query.ObjectType_OBJECT_RULE:
			if rule, ok := state.rules[table+"."+from]; ok {
				delete(state.rules, rule.key())
				rule.name = to
				state.rules[rule.key()] = rule
			}
		case pg_query.ObjectType_OBJECT_COLUMN:
			for key, trigger := range state.triggers {
				if at := slices.Index(trigger.columns, from); trigger.table == table && at >= 0 {
					trigger.columns = slices.Clone(trigger.columns)
					trigger.columns[at] = to
					state.triggers[key] = trigger
				}
			}
		case pg_query.ObjectType_OBJECT_TABLE:
			state.renameTable(table, to)
		}
	}
	return ""
}

// inherit makes child take the writes of parent, by statement.
func (state migrationState) inherit(child, parent, statement string) {
	inherited := state.children[child]
	inherited.table = child
	if !slices.Contains(inherited.parents, parent) {
		inherited.parents = append(inherited.parents, parent)
	}
	inherited.statements = append(inherited.statements, statement)
	state.children[child] = inherited
}

// disinherit makes child take the writes of parent no more.
func (state migrationState) disinherit(child, parent string) {
	inherited, ok := state.children[child]
	if !ok {
		return
	}
	inherited.parents = slices.DeleteFunc(slices.Clone(inherited.parents), func(each string) bool { return each == parent })
	if len(inherited.parents) == 0 {
		delete(state.children, child)
		return
	}
	state.children[child] = inherited
}

// renameTable moves the triggers, the rules and the children of table from to its new name, to.
func (state migrationState) renameTable(from, to string) {
	for _, key := range slices.Sorted(maps.Keys(state.triggers)) {
		if trigger := state.triggers[key]; trigger.table == from {
			delete(state.triggers, key)
			trigger.table = to
			state.triggers[trigger.key()] = trigger
		}
	}
	for _, key := range slices.Sorted(maps.Keys(state.rules)) {
		if rule := state.rules[key]; rule.table == from {
			delete(state.rules, key)
			rule.table = to
			state.rules[rule.key()] = rule
		}
	}
	if inherited, ok := state.children[from]; ok {
		delete(state.children, from)
		inherited.table = to
		state.children[to] = inherited
	}
	for child, inherited := range state.children {
		if at := slices.Index(inherited.parents, from); at >= 0 {
			inherited.parents = slices.Clone(inherited.parents)
			inherited.parents[at] = to
			state.children[child] = inherited
		}
	}
}

// dropTable takes off table's triggers and rules, and table as a child and as a parent.
func (state migrationState) dropTable(table string) {
	maps.DeleteFunc(state.triggers, func(_ string, trigger migrationTrigger) bool { return trigger.table == table })
	maps.DeleteFunc(state.rules, func(_ string, rule migrationRule) bool { return rule.table == table })
	delete(state.children, table)
	for child := range state.children {
		state.disinherit(child, table)
	}
}

// nodeNames is the name each of nodes, String nodes of a parse tree, holds.
func nodeNames(nodes []*pg_query.Node) []string {
	names := make([]string, 0, len(nodes))
	for _, node := range nodes {
		names = append(names, node.GetString_().GetSval())
	}
	return names
}
