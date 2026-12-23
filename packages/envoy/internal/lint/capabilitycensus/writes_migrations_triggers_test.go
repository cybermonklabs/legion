package capabilitycensus

import (
	"cmp"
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

var admittedWrites = []ResolutionWrite{
	{Site: SiteKey{Function: "api.server.personalTokenActor", Form: "Exec", Ordinal: 1}, Table: "agent_read_tokens", Columns: []string{"last_used_at"}},
	{Site: SiteKey{Function: "api.server.personalTokenActor", Form: "Exec", Ordinal: 1}, Table: "agent_tokens", Columns: []string{"last_used_at"}},
	{Site: SiteKey{Function: "dpopreplay.DPoPProofs.CheckAndSetDPoPProofUsed", Form: "QueryRow", Ordinal: 1}, Table: "dpop_proofs", Columns: []string{"expires_at", "htu", "jti"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.Confirm", Form: "Exec", Ordinal: 1}, Table: "people", Columns: []string{"confirmed_at", "refresh_token"}},
	{Site: SiteKey{Function: "peoplestore.PgSessionStore.RevokeSessions", Form: "Exec", Ordinal: 1}, Table: "user_sessions", Columns: []string{"generation", "login"}},
	{Site: SiteKey{Function: "peoplestore.PgPeopleStore.EndSubject", Form: "Begin", Ordinal: 1}},
}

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
	wantWriteRunFaults(t, migration, admittedWrites, named, []string{
		"the trigger agent_tokens.tokens_inserted can fire on the write of api.server.personalTokenActor (Exec 1), and runs audited",
		"Census.Triggers pins trigger agent_tokens.tokens_kept as 0123456789abcdef",
		"the trigger dpop_proofs.proofs_statement can fire on the write of dpopreplay.DPoPProofs.CheckAndSetDPoPProofUsed (QueryRow 1), and runs audited",
		"the trigger people.people_confirmed_audit can fire on the write of peoplestore.PgPeopleStore.Confirm (Exec 1), and runs audited",
		"the trigger people.people_renamed_column can fire on the write of peoplestore.PgPeopleStore.Confirm (Exec 1), and runs audited",
		"the trigger user_sessions.sessions_updated can fire on the write of peoplestore.PgSessionStore.RevokeSessions (Exec 1), and runs audited",
		"Census.Triggers names trigger people.people_gone, and the migrations leave no such",
	})
}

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
create table steps_old () inherits (steps);
create foreign table tokens_remote partition of agent_tokens for values in ('r') server remote;
create foreign table sessions_remote (login text) server remote;
alter foreign table sessions_remote inherit user_sessions;`
	named := map[string]Trigger{
		"rule agent_tokens.tokens_quiet":       {Code: "160a7ecd8b370dfa", Reason: "a delete of a token's row, which no entry makes, does nothing"},
		"child sessions_gone of user_sessions": {Code: "0123456789abcdef", Reason: "a name of a child the migrations do not leave"},
	}
	wantWriteRunFaults(t, migration, admittedWrites, named, []string{
		"the table people_2026, a partition or an inheritance child of people, takes each write of people its rows match",
		"the table people_2026_a, a partition or an inheritance child of people_2026, takes each write of people_2026 its rows match",
		"the table sessions_archive, a partition or an inheritance child of user_sessions, takes each write of user_sessions its rows match",
		"the table sessions_remote, a partition or an inheritance child of user_sessions, takes each write of user_sessions its rows match",
		"the table tokens_remote, a partition or an inheritance child of agent_tokens, takes each write of agent_tokens its rows match",
		"the rule dpop_proofs.proofs_old runs where a write of dpop_proofs runs",
		"the rule people.people_audit runs where a write of people runs",
		"Census.Triggers names child sessions_gone of user_sessions, and the migrations leave no such",
	})
}

func TestASchemaQualifiedResolutionEntryFindsWhatRunsOnItsTable(t *testing.T) {
	t.Parallel()
	migration := auditedFunction + `
create trigger tokens_inserted after insert on agent_tokens for each row execute function audited();
create trigger tokens_used after update of last_used_at on agent_tokens for each row execute function audited();
create rule tokens_quiet as on delete to agent_tokens do instead nothing;
create table tokens_2026 partition of agent_tokens for values in ('a');`
	qualified := []ResolutionWrite{
		{Site: SiteKey{Function: "api.server.personalTokenActor", Form: "Exec", Ordinal: 1}, Table: "public.agent_tokens", Columns: []string{"last_used_at"}},
	}
	wantWriteRunFaults(t, migration, qualified, nil, []string{
		"the table tokens_2026, a partition or an inheritance child of agent_tokens, takes each write of agent_tokens its rows match",
		"the rule agent_tokens.tokens_quiet runs where a write of agent_tokens runs",
		"the trigger agent_tokens.tokens_inserted can fire on the write of api.server.personalTokenActor (Exec 1), and runs audited",
		"the trigger agent_tokens.tokens_used can fire on the write of api.server.personalTokenActor (Exec 1), and runs audited",
	})
}

func TestATriggersPinHoldsItsEnabledMode(t *testing.T) {
	t.Parallel()
	created := auditedFunction + "\ncreate trigger tokens_inserted after insert on agent_tokens for each row execute function audited();\n"
	pin := func(alters string) string {
		t.Helper()
		faults := writeRunFaultsOf(t, created+alters, admittedWrites, nil)
		if len(faults) != 1 {
			t.Fatalf("after %q the migrations give the faults %q, want one of the trigger", alters, faults)
		}
		return pins(faults)["trigger agent_tokens.tokens_inserted"]
	}
	enabled := pin("")
	modes := map[string]string{
		"disabled": pin("alter table agent_tokens disable trigger tokens_inserted;"),
		"replica":  pin("alter table agent_tokens enable replica trigger tokens_inserted;"),
		"always":   pin("alter table only public.agent_tokens enable always trigger tokens_inserted;"),
	}
	for mode, code := range modes {
		for other, otherCode := range modes {
			if mode != other && code == otherCode {
				t.Errorf("the trigger pins %s and %s alike, as %s", mode, other, code)
			}
		}
		if code == enabled {
			t.Errorf("the trigger pins %s as it pins the mode a create gives, %s", mode, code)
		}
	}
	if again := pin("alter table agent_tokens disable trigger tokens_inserted;\nalter table agent_tokens enable trigger tokens_inserted;"); again != enabled {
		t.Errorf("the trigger disabled and enabled again pins %s, want %s, as created", again, enabled)
	}
	for _, which := range []string{"all", "user"} {
		if code := pin("alter table agent_tokens disable trigger " + which + ";"); code != modes["disabled"] {
			t.Errorf("a disable of %s the triggers pins the trigger as %s, want %s, as a disable of it by its name", which, code, modes["disabled"])
		}
	}
}

func TestARulesPinHoldsItsEnabledMode(t *testing.T) {
	t.Parallel()
	const created = "create or replace rule tokens_quiet as on delete to agent_tokens do instead nothing;\n"
	pin := func(migration string) string {
		t.Helper()
		faults := writeRunFaultsOf(t, migration, admittedWrites, nil)
		if len(faults) != 1 {
			t.Fatalf("%q gives the faults %q, want one of the rule", migration, faults)
		}
		return pins(faults)["rule agent_tokens.tokens_quiet"]
	}
	enabled := pin(created)
	modes := map[string]string{
		"disabled": pin(created + "alter table agent_tokens disable rule tokens_quiet;"),
		"replica":  pin(created + "alter table agent_tokens enable replica rule tokens_quiet;"),
		"always":   pin(created + "alter table only public.agent_tokens enable always rule tokens_quiet;"),
	}
	for mode, code := range modes {
		for other, otherCode := range modes {
			if mode != other && code == otherCode {
				t.Errorf("the rule pins %s and %s alike, as %s", mode, other, code)
			}
		}
		if code == enabled {
			t.Errorf("the rule pins %s as it pins the mode a create gives, %s", mode, code)
		}
	}
	if again := pin(created + "alter table agent_tokens disable rule tokens_quiet;\nalter table agent_tokens enable rule tokens_quiet;"); again != enabled {
		t.Errorf("the rule disabled and enabled again pins %s, want %s, as created", again, enabled)
	}
	replaced := pin("create rule tokens_quiet as on delete to agent_tokens do also nothing;\nalter table agent_tokens disable rule tokens_quiet;\n" + created)
	if replaced != modes["disabled"] {
		t.Errorf("the rule disabled and then replaced pins %s, want %s, as disabled", replaced, modes["disabled"])
	}
}

func TestATriggerOnAChildOfAWrittenTableReportsByItsOwnName(t *testing.T) {
	t.Parallel()
	children := auditedFunction + `
create table people_2026 partition of people for values in ('a');
create table people_2026_a partition of people_2026 for values in ('b');`
	triggers := `
create trigger people_2026_confirmed after update of confirmed_at on people_2026 for each row execute function audited();
create trigger people_2026_signed after update of signed_in_at on people_2026 for each row execute function audited();
create trigger people_2026_a_deleted after delete on people_2026_a for each row execute function audited();`
	wantWriteRunFaults(t, children+triggers, admittedWrites, nil, []string{
		"the table people_2026, a partition or an inheritance child of people, takes each write of people its rows match",
		"the table people_2026_a, a partition or an inheritance child of people_2026, takes each write of people_2026 its rows match",
		"the trigger people_2026.people_2026_confirmed can fire on the write of peoplestore.PgPeopleStore.Confirm (Exec 1), and runs audited",
		"the trigger people_2026_a.people_2026_a_deleted can fire on the write of peoplestore.PgPeopleStore.Confirm (Exec 1), and runs audited",
	})
	alone, with := pins(writeRunFaultsOf(t, children, admittedWrites, nil)), pins(writeRunFaultsOf(t, children+triggers, admittedWrites, nil))
	for _, child := range []string{"child people_2026 of people", "child people_2026_a of people_2026"} {
		if alone[child] == "" || alone[child] != with[child] {
			t.Errorf("%s pins %q with no trigger on it and %q with triggers on it, want one code", child, alone[child], with[child])
		}
	}
}

func TestAnEnableOrDisableReachesThePartitionsAsPostgresSetsThem(t *testing.T) {
	t.Parallel()
	const tables = auditedFunction + `
create table tokens_2026 partition of agent_tokens for values in ('a');
create table tokens_2026_a partition of tokens_2026 for values in ('b');
create trigger tokens_inserted after insert on agent_tokens for each row execute function audited();
create trigger tokens_statement after insert on agent_tokens execute function audited();
create table sessions_archive () inherits (user_sessions);
create trigger sessions_inserted after insert on user_sessions for each row execute function audited();
`
	pin := func(key, alters string) string {
		t.Helper()
		return pins(writeRunFaultsOf(t, tables+alters, admittedWrites, nil))[key]
	}
	const (
		row       = "trigger agent_tokens.tokens_inserted"
		statement = "trigger agent_tokens.tokens_statement"
		inherited = "trigger user_sessions.sessions_inserted"
		late      = "create table tokens_late (like agent_tokens);\nalter table agent_tokens attach partition tokens_late for values in ('c');\n"
	)
	enabled := pin(row, "")
	recursive := pin(row, "alter table agent_tokens disable trigger tokens_inserted;")
	only := pin(row, "alter table only agent_tokens disable trigger tokens_inserted;")
	partition := pin(row, "alter table tokens_2026 disable trigger tokens_inserted;")
	for name, code := range map[string]string{"only": only, "a partition's": partition} {
		if code == enabled || code == recursive {
			t.Errorf("the row trigger disabled by %s alter pins %s, as created (%s) or disabled on every partition (%s)", name, code, enabled, recursive)
		}
	}
	if only == partition {
		t.Errorf("the row trigger disabled on its own table alone and on a partition alone pins one code, %s", only)
	}
	for _, which := range []string{"all", "user"} {
		if code := pin(row, "alter table agent_tokens disable trigger "+which+";"); code != recursive {
			t.Errorf("a disable of %s the triggers pins the row trigger as %s, want %s, as a disable of it by its name", which, code, recursive)
		}
		if code := pin(row, "alter table only agent_tokens disable trigger "+which+";"); code != only {
			t.Errorf("a disable of %s the triggers of only the table pins the row trigger as %s, want %s, as one of it by its name", which, code, only)
		}
	}
	if code := pin(row, "alter table only tokens_2026 disable trigger tokens_inserted;"); code == partition {
		t.Errorf("a disable of the copy on only tokens_2026 pins %s, as one that reaches tokens_2026_a too", code)
	}
	copied := pin(row, "alter table agent_tokens disable trigger tokens_inserted;\n"+late)
	if copied == recursive || copied != pin(row, "alter table agent_tokens disable trigger tokens_inserted;\n"+late+"alter table tokens_late disable trigger tokens_inserted;") {
		t.Errorf("a partition attached to a table whose row trigger is disabled pins %s, want a code apart from %s, as its copy disabled", copied, recursive)
	}
	if pin(statement, "alter table agent_tokens disable trigger tokens_statement;") != pin(statement, "alter table only agent_tokens disable trigger tokens_statement;") {
		t.Error("a statement trigger's pin moves with only, as if Postgres copied it onto the partitions")
	}
	if pin(inherited, "alter table user_sessions disable trigger sessions_inserted;") != pin(inherited, "alter table only user_sessions disable trigger sessions_inserted;") {
		t.Error("a row trigger's pin moves with only on a table with an inheritance child, as if Postgres copied it onto the child")
	}
}

func TestAnEntryOfAnotherSchemaFindsWhatRunsOnItsTableAlone(t *testing.T) {
	t.Parallel()
	migration := auditedFunction + `
create trigger other_inserted after insert on other.agent_tokens for each row execute function audited();
create trigger public_inserted after insert on public.agent_tokens for each row execute function audited();`
	other := []ResolutionWrite{
		{Site: SiteKey{Function: "api.server.personalTokenActor", Form: "Exec", Ordinal: 1}, Table: "other.agent_tokens", Columns: []string{"last_used_at"}},
	}
	wantWriteRunFaults(t, migration, other, nil, []string{
		"the trigger other.agent_tokens.other_inserted can fire on the write of api.server.personalTokenActor (Exec 1), and runs audited",
	})
}

const auditedFunction = "create function audited() returns trigger language plpgsql as $$ begin insert into audit values (new.id); return new; end $$;"

func pins(faults []string) map[string]string {
	codes := map[string]string{}
	for _, fault := range faults {
		_, named, ok := strings.Cut(fault, "name it in Census.Triggers as ")
		key, err := strconv.QuotedPrefix(named)
		_, code, pinned := strings.Cut(named, "pinning ")
		if !ok || err != nil || !pinned {
			continue
		}
		name, _ := strconv.Unquote(key)
		codes[name] = code
	}
	return codes
}

func wantWriteRunFaults(t *testing.T, migration string, writes []ResolutionWrite, named map[string]Trigger, wants []string) {
	t.Helper()
	faults := writeRunFaultsOf(t, migration, writes, named)
	if len(faults) != len(wants) {
		t.Fatalf("the migrations give the faults %q, want those starting %q", faults, wants)
	}
	for index, want := range wants {
		if !strings.HasPrefix(faults[index], want) {
			t.Errorf("the migrations' fault %d is %q, want one starting %q", index, faults[index], want)
		}
	}
}

func writeRunFaultsOf(t *testing.T, migration string, writes []ResolutionWrite, named map[string]Trigger) []string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "0001_writes.up.sql"), []byte(migration), 0o600); err != nil {
		t.Fatal(err)
	}
	read := readMigrations(t, dir)
	if len(read.faults) > 0 {
		t.Fatalf("the migrations give the faults %q, want none", read.faults)
	}
	return writeRunFaults(read, writes, named)
}

type migrationTrigger struct {
	table, name, function, statement, enabled string
	events                                    int32
	columns, functions                        []string
	clones                                    map[string]string
	row                                       bool
}

var triggerModes = map[pg_query.AlterTableType]string{
	pg_query.AlterTableType_AT_EnableTrig: "", pg_query.AlterTableType_AT_EnableTrigAll: "", pg_query.AlterTableType_AT_EnableTrigUser: "",
	pg_query.AlterTableType_AT_EnableReplicaTrig: "replica", pg_query.AlterTableType_AT_EnableAlwaysTrig: "always",
	pg_query.AlterTableType_AT_DisableTrig: "disabled", pg_query.AlterTableType_AT_DisableTrigAll: "disabled",
	pg_query.AlterTableType_AT_DisableTrigUser: "disabled",
}

var ruleModes = map[pg_query.AlterTableType]string{
	pg_query.AlterTableType_AT_EnableRule: "", pg_query.AlterTableType_AT_EnableReplicaRule: "replica",
	pg_query.AlterTableType_AT_EnableAlwaysRule: "always", pg_query.AlterTableType_AT_DisableRule: "disabled",
}

const (
	triggerInsert = 1 << 2
	triggerDelete = 1 << 3
	triggerUpdate = 1 << 4
)

func (trigger migrationTrigger) key() string {
	return trigger.table + "." + trigger.name
}

func (trigger migrationTrigger) fires(columns []string) bool {
	switch {
	case !trigger.row || trigger.events&(triggerInsert|triggerDelete) != 0:
		return true
	case trigger.events&triggerUpdate != 0:
		return len(trigger.columns) == 0 || slices.ContainsFunc(trigger.columns, func(column string) bool { return slices.Contains(columns, column) })
	}
	return false
}

func (trigger migrationTrigger) addLines(lines map[string]bool) {
	lines["trigger "+trigger.key()+" "+trigger.statement] = true
	if trigger.enabled != "" {
		lines["trigger "+trigger.key()+" enabled "+trigger.enabled] = true
	}
	for _, partition := range slices.Sorted(maps.Keys(trigger.clones)) {
		lines["trigger "+trigger.key()+" on "+partition+" enabled "+trigger.clones[partition]] = true
	}
	for _, definition := range trigger.functions {
		lines["function "+trigger.function+" "+definition] = true
	}
}

func (trigger migrationTrigger) modeOn(table string) string {
	if table == trigger.table {
		return trigger.enabled
	}
	return trigger.clones[table]
}

func (trigger migrationTrigger) withClone(partition, mode string) migrationTrigger {
	clones := maps.Clone(trigger.clones)
	switch {
	case mode == "":
		delete(clones, partition)
	case clones == nil:
		clones = map[string]string{partition: mode}
	default:
		clones[partition] = mode
	}
	trigger.clones = clones
	return trigger
}

type migrationRule struct {
	table, name, statement, enabled string
}

func (rule migrationRule) key() string {
	return rule.table + "." + rule.name
}

type migrationChild struct {
	table      string
	parents    []string
	statements []string
	partition  bool
}

func writeRunFaults(read migrationsRead, writes []ResolutionWrite, named map[string]Trigger) []string {
	admitted := map[string][]ResolutionWrite{}
	for _, write := range writes {
		if table := resolutionTable(write); table != "" {
			admitted[table] = append(admitted[table], write)
		}
	}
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
	unnamed, codes := map[string]string{}, map[string]string{}
	for _, trigger := range read.triggers {
		tables := slices.Sorted(slices.Values(roots[trigger.table]))
		if admitted[trigger.table] != nil {
			tables = append([]string{trigger.table}, tables...)
		}
		if len(tables) == 0 {
			continue
		}
		key := "trigger " + trigger.key()
		var firing []string
		for _, table := range tables {
			for _, write := range admitted[table] {
				if trigger.fires(write.Columns) {
					firing = append(firing, write.Site.Function+" ("+write.Site.Form+" "+strconv.Itoa(write.Site.Ordinal)+")")
				}
			}
		}
		if len(firing) > 0 {
			unnamed[key] = "the trigger " + trigger.key() + " can fire on the write of " + strings.Join(firing, ", ") + ", and runs " + trigger.function +
				", whose code the census does not read"
		}
		lines := map[string]bool{}
		trigger.addLines(lines)
		addWrites(lines, tables...)
		codes[key] = linesHash(lines)
	}
	for _, rule := range read.rules {
		if admitted[rule.table] == nil {
			continue
		}
		key := "rule " + rule.key()
		unnamed[key] = "the rule " + rule.key() + " runs where a write of " + rule.table + " runs, and the census does not read what it does"
		lines := map[string]bool{"rule " + rule.key() + " " + rule.statement: true}
		if rule.enabled != "" {
			lines["rule "+rule.key()+" enabled "+rule.enabled] = true
		}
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
				" its rows match, and the census does not read what the table's definition runs there"
			lines := map[string]bool{}
			for _, statement := range child.statements {
				lines["table "+child.table+" "+statement] = true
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

func (state migrationState) writeRuns(statement string) string {
	tree, err := pgquery.Parse(statement)
	if err != nil || len(tree.GetStmts()) != 1 {
		return "holds a statement that Postgres's parser does not read as one statement, so the census cannot tell what it changes"
	}
	parsed := tree.GetStmts()[0].GetStmt()
	switch node := parsed.GetNode().(type) {
	case *pg_query.Node_CreateTrigStmt:
		created := node.CreateTrigStmt
		function := nodeNames(created.GetFuncname())
		trigger := migrationTrigger{table: relationName(created.GetRelation()), name: created.GetTrigname(), function: function[len(function)-1],
			statement: statement, events: created.GetEvents(), columns: nodeNames(created.GetColumns()), row: created.GetRow()}
		state.triggers[trigger.key()] = trigger
	case *pg_query.Node_RuleStmt:
		rule := migrationRule{table: relationName(node.RuleStmt.GetRelation()), name: node.RuleStmt.GetRulename(), statement: statement}
		rule.enabled = state.rules[rule.key()].enabled
		state.rules[rule.key()] = rule
	case *pg_query.Node_CreateStmt, *pg_query.Node_CreateForeignTableStmt:
		created := cmp.Or(parsed.GetCreateStmt(), parsed.GetCreateForeignTableStmt().GetBaseStmt())
		for _, parent := range created.GetInhRelations() {
			state.inherit(relationName(created.GetRelation()), relationName(parent.GetRangeVar()), statement, created.GetPartbound() != nil)
		}
	case *pg_query.Node_AlterTableStmt:
		switch altered := node.AlterTableStmt; altered.GetObjtype() {
		case pg_query.ObjectType_OBJECT_TABLE, pg_query.ObjectType_OBJECT_FOREIGN_TABLE:
			state.alterTable(altered.GetRelation(), altered.GetCmds(), statement)
		}
	case *pg_query.Node_DropStmt:
		for _, object := range node.DropStmt.GetObjects() {
			names := nodeNames(object.GetList().GetItems())
			switch removes := node.DropStmt.GetRemoveType(); {
			case removes == pg_query.ObjectType_OBJECT_TRIGGER && len(names) >= 2:
				delete(state.triggers, qualifiedName(names[:len(names)-1])+"."+names[len(names)-1])
			case removes == pg_query.ObjectType_OBJECT_RULE && len(names) >= 2:
				delete(state.rules, qualifiedName(names[:len(names)-1])+"."+names[len(names)-1])
			case (removes == pg_query.ObjectType_OBJECT_TABLE || removes == pg_query.ObjectType_OBJECT_FOREIGN_TABLE) && len(names) >= 1:
				state.dropTable(qualifiedName(names))
			case removes == pg_query.ObjectType_OBJECT_FUNCTION || removes == pg_query.ObjectType_OBJECT_PROCEDURE || removes == pg_query.ObjectType_OBJECT_ROUTINE:
				state.dropRoutine(object.GetObjectWithArgs())
			}
		}
	case *pg_query.Node_RenameStmt:
		renamed := node.RenameStmt
		table, from := relationName(renamed.GetRelation()), renamed.GetSubname()
		switch renamed.GetRenameType() {
		case pg_query.ObjectType_OBJECT_TRIGGER:
			if trigger, ok := state.triggers[table+"."+from]; ok {
				delete(state.triggers, trigger.key())
				trigger.name = renamed.GetNewname()
				state.triggers[trigger.key()] = trigger
			}
		case pg_query.ObjectType_OBJECT_RULE:
			if rule, ok := state.rules[table+"."+from]; ok {
				delete(state.rules, rule.key())
				rule.name = renamed.GetNewname()
				state.rules[rule.key()] = rule
			}
		case pg_query.ObjectType_OBJECT_COLUMN:
			for key, trigger := range state.triggers {
				if at := slices.Index(trigger.columns, from); trigger.table == table && at >= 0 {
					trigger.columns = slices.Clone(trigger.columns)
					trigger.columns[at] = renamed.GetNewname()
					state.triggers[key] = trigger
				}
			}
		case pg_query.ObjectType_OBJECT_TABLE, pg_query.ObjectType_OBJECT_FOREIGN_TABLE:
			state.renameTable(table, tableName(renamed.GetRelation().GetSchemaname(), renamed.GetNewname()))
		case pg_query.ObjectType_OBJECT_FUNCTION, pg_query.ObjectType_OBJECT_PROCEDURE, pg_query.ObjectType_OBJECT_ROUTINE:
			state.renameRoutine(renamed.GetObject().GetObjectWithArgs(), renamed.GetNewname())
		}
	case *pg_query.Node_DoStmt:
		language, source := bodyOf(node.DoStmt.GetArgs(), "plpgsql")
		texts, why := bodyTexts(statement, language, source)
		if why != "" {
			return why
		}
		return state.bodyRuns(texts)
	case *pg_query.Node_CreateFunctionStmt:
		created := node.CreateFunctionStmt
		texts, why := standardTexts(created.GetSqlBody())
		if created.GetSqlBody() == nil {
			language, source := bodyOf(created.GetOptions(), "")
			texts, why = bodyTexts(statement, language, source)
		}
		if why != "" {
			return why
		}
		var attachments []childLink
		state.attachments = &attachments
		if fault := state.bodyRuns(texts); fault != "" {
			return fault
		}
		state.keepRoutine(routineKey(lastName(created.GetFuncname()), parameterTypes(created.GetParameters())), attachments)
	}
	return ""
}

func (state migrationState) alterTable(relation *pg_query.RangeVar, commands []*pg_query.Node, statement string) {
	table := relationName(relation)
	for _, command := range commands {
		altered := command.GetAlterTableCmd()
		switch subtype := altered.GetSubtype(); subtype {
		case pg_query.AlterTableType_AT_AttachPartition:
			state.inherit(relationName(altered.GetDef().GetPartitionCmd().GetName()), table, statement, true)
		case pg_query.AlterTableType_AT_DetachPartition, pg_query.AlterTableType_AT_DetachPartitionFinalize:
			partition := relationName(altered.GetDef().GetPartitionCmd().GetName())
			state.clone(partition, table, true)
			state.disinherit(partition, table)
		case pg_query.AlterTableType_AT_AddInherit:
			state.inherit(table, relationName(altered.GetDef().GetRangeVar()), statement, false)
		case pg_query.AlterTableType_AT_DropInherit:
			state.disinherit(table, relationName(altered.GetDef().GetRangeVar()))
		default:
			if mode, ok := triggerModes[subtype]; ok {
				state.enableTriggers(table, altered.GetName(), mode, relation.GetInh())
			}
			if mode, ok := ruleModes[subtype]; ok {
				if rule, held := state.rules[table+"."+altered.GetName()]; held {
					rule.enabled = mode
					state.rules[rule.key()] = rule
				}
			}
		}
	}
}

func (state migrationState) enableTriggers(table, name, mode string, recurse bool) {
	owners := append([]string{table}, state.ancestors(table)...)
	targets := []string{table}
	if recurse {
		targets = append(targets, state.partitions(table)...)
	}
	for key, trigger := range state.triggers {
		if !slices.Contains(owners, trigger.table) || name != "" && trigger.name != name || trigger.table != table && !trigger.row {
			continue
		}
		if trigger.table == table {
			trigger.enabled = mode
		}
		for _, target := range targets {
			if target != trigger.table && trigger.row {
				trigger = trigger.withClone(target, mode)
			}
		}
		state.triggers[key] = trigger
	}
}

func (state migrationState) clone(partition, parent string, off bool) {
	owners := append([]string{parent}, state.ancestors(parent)...)
	targets := append([]string{partition}, state.partitions(partition)...)
	for key, trigger := range state.triggers {
		if !trigger.row || !slices.Contains(owners, trigger.table) {
			continue
		}
		mode := trigger.modeOn(parent)
		if off {
			mode = ""
		}
		for _, target := range targets {
			trigger = trigger.withClone(target, mode)
		}
		state.triggers[key] = trigger
	}
}

func (state migrationState) partitions(table string) []string {
	found := []string{table}
	visited := map[string]bool{table: true}
	children := slices.Sorted(maps.Keys(state.children))
	for at := 0; at < len(found); at++ {
		for _, child := range children {
			if inherited := state.children[child]; inherited.partition && slices.Contains(inherited.parents, found[at]) && !visited[child] {
				visited[child] = true
				found = append(found, child)
			}
		}
	}
	return found[1:]
}

func (state migrationState) ancestors(table string) []string {
	var found []string
	for inherited, ok := state.children[table]; ok && inherited.partition && len(inherited.parents) == 1; inherited, ok = state.children[inherited.parents[0]] {
		if slices.Contains(found, inherited.parents[0]) {
			break
		}
		found = append(found, inherited.parents[0])
	}
	return found
}

func (state migrationState) inherit(child, parent, statement string, partition bool) {
	if state.attachments != nil {
		link := childLink{child: child, parent: parent, partition: partition}
		if !slices.Contains(*state.attachments, link) {
			*state.attachments = append(*state.attachments, link)
		}
	}
	inherited := state.children[child]
	inherited.table, inherited.partition = child, partition
	if !slices.Contains(inherited.parents, parent) {
		inherited.parents = append(inherited.parents, parent)
	}
	inherited.statements = append(inherited.statements, statement)
	state.children[child] = inherited
	if partition {
		state.clone(child, parent, false)
	}
}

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

func (state migrationState) renameTable(from, to string) {
	for _, key := range slices.Sorted(maps.Keys(state.triggers)) {
		trigger := state.triggers[key]
		if mode, ok := trigger.clones[from]; ok {
			trigger = trigger.withClone(from, "").withClone(to, mode)
		}
		delete(state.triggers, key)
		if trigger.table == from {
			trigger.table = to
		}
		state.triggers[trigger.key()] = trigger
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

func (state migrationState) dropTable(table string) {
	dropped := append([]string{table}, state.partitions(table)...)
	for key, trigger := range state.triggers {
		for _, each := range dropped {
			trigger = trigger.withClone(each, "")
		}
		state.triggers[key] = trigger
	}
	maps.DeleteFunc(state.triggers, func(_ string, trigger migrationTrigger) bool { return trigger.table == table })
	maps.DeleteFunc(state.rules, func(_ string, rule migrationRule) bool { return rule.table == table })
	delete(state.children, table)
	for child := range state.children {
		state.disinherit(child, table)
	}
}

func qualifiedName(names []string) string {
	if len(names) >= 2 {
		return tableName(names[len(names)-2], names[len(names)-1])
	}
	return names[len(names)-1]
}

func nodeNames(nodes []*pg_query.Node) []string {
	names := make([]string, 0, len(nodes))
	for _, node := range nodes {
		names = append(names, node.GetString_().GetSval())
	}
	return names
}
