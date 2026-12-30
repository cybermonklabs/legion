package store

import (
	"cmp"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

var propagationTrigger = regexp.MustCompile(`create or replace trigger zz_row_security_propagate after ([a-z ]+) on public\.`)

func propagationEvents(t *testing.T, classes RowSecurityList, name string, installed []string) string {
	t.Helper()
	propagation, err := classes.propagateSQL(name, installed)
	if err != nil {
		t.Fatal(err)
	}
	if propagation == "" {
		return ""
	}
	fired := propagationTrigger.FindStringSubmatch(propagation)
	if fired == nil {
		t.Fatalf("the propagation of %s names no trigger:\n%s", name, propagation)
	}
	return fired[1]
}

// TestEveryFixedKeyTableHasNoMutableProtectionSource: fixed keys can pass on once, at the row's own insert, to the rows
// that named it before it stood. The control takes the reason away, and an update then passes them on too.
func TestEveryFixedKeyTableHasNoMutableProtectionSource(t *testing.T) {
	t.Parallel()
	classes := graphPropagationClasses()
	active := slices.DeleteFunc(slices.Sorted(maps.Keys(classes)), func(name string) bool { return !classes[name].installed() })
	for _, name := range []string{"issues", "projects"} {
		if RowSecurityClasses[name].FixedKeys == "" {
			t.Errorf("%s states no reason why its keys are fixed", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
		table := RowSecurityClasses[name]
		if table.FixedKeys == "" {
			continue
		}
		t.Run(name, func(t *testing.T) {
			var mutable []string
			if len(table.Parents) != 0 {
				mutable = append(mutable, "Parents")
			}
			if len(table.Targets) != 0 {
				mutable = append(mutable, "Targets")
			}
			if len(table.Changes) != 0 {
				mutable = append(mutable, "Changes")
			}
			if table.Recipient != "" {
				mutable = append(mutable, "Recipient")
			}
			if table.Writer {
				mutable = append(mutable, "Writer")
			}
			if len(table.CopyChanges) != 0 {
				mutable = append(mutable, "CopyChanges")
			}
			if len(mutable) != 0 {
				t.Errorf("%s declares FixedKeys (%q) alongside mutable sources %v", name, table.FixedKeys, mutable)
			}
			if events := propagationEvents(t, classes, name, active); events != "" && events != "insert" {
				t.Errorf("%s passes its keys on after %s, want after its own insert alone", name, events)
			}
			moving := maps.Clone(classes)
			table := moving[name]
			table.FixedKeys = ""
			moving[name] = table
			if events := propagationEvents(t, moving, name, active); events != "insert or update" {
				t.Errorf("control: %s without its reason passes its keys on after %q, want after an update too", name, events)
			}
		})
	}
}

func TestFixedKeysEndsPropagationAndTheStampLockThatOrdersIt(t *testing.T) {
	t.Parallel()
	const (
		message   = "96000000-0000-4000-8000-000000000001"
		broadcast = "96000000-0000-4000-8000-000000000002"
	)
	for _, fixed := range []struct {
		name   string
		reason string
	}{
		{"with synthetic fixed reason", "synthetic fixture keys do not change"},
		{"without fixed reason", ""},
	} {
		t.Run(fixed.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database, classes := openTestStore(t), contentSQLRegistry()
			messages := classes["messages"]
			messages.FixedKeys = fixed.reason
			classes["messages"] = messages
			installPropagation(t, database, classes, "broadcasts", "embedding_window_states")
			for _, project := range []string{"ALPHA", "BETA"} {
				plant(t, database, "projects", map[string]any{"key": project})
			}
			changeRow(t, database, `insert into broadcasts (id, author, body, delivery) values ($1, '{"kind":"user","id":"carol"}', 'to all', 'btw')`, broadcast)
			changeRow(t, database, `insert into messages (id, author, target, body, broadcast_id, broadcast_position)
				values ($1, '{"kind":"session","id":"writer","project":"ALPHA"}', 'session:recipient', 'first', $2, 1)`, message, broadcast)

			holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := holder.Exec(ctx, `select from messages where id = $1 for update`, message); err != nil {
				t.Fatal(err)
			}
			writer, writerPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			written := startRowSecurityStatement(t, ctx, writer, `insert into embedding_window_states (kind, owner_key, block_state)
				values ('message_block', 'message/' || $1::text, 'state')`, message)
			err, early := awaitBlockedBy(t, database, holderPID, writerPID, written)
			wantEarly := fixed.reason != ""
			if early != wantEarly {
				t.Errorf("a row below the message is written beside a holder of the message: %t (%v), want %t", early, err, wantEarly)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if !early {
				err = testwait.Receive(t, "the row below the message after its holder ends", written)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := writer.Commit(ctx); err != nil {
				t.Fatal(err)
			}

			changeRow(t, database, `update messages set author = '{"kind":"session","id":"writer","project":"BETA"}', body = 'second' where id = $1`, message)
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from messages t where id = $1`, message), `{"project_key":"BETA"}`)
			want := `{"project_key":"BETA"}`
			if fixed.reason != "" {
				want = `{"project_key":"ALPHA"}`
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from embedding_window_states t`), want)
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from broadcasts t where id = $1`, broadcast),
				`{"target_project_keys":["ALPHA","BETA"]}`)
		})
	}
}

// TestAStampStillWaitsForARequiredIssueThatIsBeingDeleted drops the foreign keys of the table: one locks the parent that
// it names, which would hide a stamp that does not.
func TestAStampStillWaitsForARequiredIssueThatIsBeingDeleted(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	installPropagation(t, database, contentSQLRegistry(), "handoffs")
	seedRacedChildren(t, database)
	plant(t, database, "issues", map[string]any{"key": "ALPHA-3", "project_key": "ALPHA", "number": 3})
	changeRow(t, database, `do $$
declare held record;
begin
  for held in select conname from pg_constraint where conrelid = 'public.handoffs'::regclass and contype = 'f' loop
    execute format('alter table public.handoffs drop constraint %I', held.conname);
  end loop;
end $$`)
	deleter, deleterPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if _, err := deleter.Exec(ctx, `delete from issues where key = 'ALPHA-3'`); err != nil {
		t.Fatal(err)
	}
	writer, writerPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	written := startRowSecurityStatement(t, ctx, writer, `insert into handoffs (id, issue_key, phase, version, body, author)
		values ('96000000-0000-4000-8000-000000000003', 'ALPHA-3', 'plan', 1, 'late', '{"kind":"user","id":"carol"}')`)
	if err, early := awaitBlockedBy(t, database, deleterPID, writerPID, written); early {
		t.Fatalf("the handoff did not wait for the deletion of the issue it names: %v", err)
	}
	if err := deleter.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the handoff after its issue is deleted", written); !ReadSQLState(err).Is(pgerrcode.ForeignKeyViolation) {
		t.Errorf("a handoff of a deleted issue answers %v, want a foreign key violation", err)
	}
}

var laterRankExceptions = map[[2]string]string{
	{"artifacts", "artifact_versions"}: "only a project document passes keys to its versions, and its project never changes",
}

var stampedSourceLock = regexp.MustCompile(`(?s)\bfrom public\.([a-z_]+) p\b[^;]*?\bfor key share\b`)

func installedSourceLocks(t *testing.T, database *Store, classes RowSecurityList) map[string][]string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select replace(proname::text, '_row_security_stamp', ''), prosrc from pg_proc
		where pronamespace = 'public'::regnamespace and proname like '%\_row\_security\_stamp'`)
	if err != nil {
		t.Fatal(err)
	}
	locks := map[string][]string{}
	var name, body string
	if _, err := pgx.ForEachRow(rows, []any{&name, &body}, func() error {
		if !classes[name].installed() {
			return nil
		}
		ways := map[string]string{name: body}
		if short, full, found := strings.Cut(body, "\nend plain;\n"); found {
			ways = map[string]string{name: full, name + " in its short way": short}
		}
		for way, text := range ways {
			for _, found := range stampedSourceLock.FindAllStringSubmatch(text, -1) {
				locks[way] = append(locks[way], found[1])
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(locks) == 0 {
		t.Fatal("no installed stamp locks a source")
	}
	return locks
}

func openLockOrderStore(t *testing.T) (*Store, RowSecurityList) {
	t.Helper()
	database, classes := openTestStore(t), graphPropagationClasses()
	installPropagation(t, database, classes, graphRowSecurityTables...)
	for _, name := range contentSQLTables() {
		table := classes[name]
		if !table.installed() || len(table.Parents) == 0 && table.Owner == "" && !table.Writer && !table.HasTargets() {
			continue
		}
		stamp, err := classes.stampSQL(name)
		if err != nil {
			t.Fatal(err)
		}
		changeRow(t, database, stamp)
	}
	return database, classes
}

func TestEveryTableWhoseRowsAWriteLocksHasAPlaceAndItsPrimaryKey(t *testing.T) {
	t.Parallel()
	database, classes := openLockOrderStore(t)
	locked, keyed, passes := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, sources := range installedSourceLocks(t, database, classes) {
		for _, source := range sources {
			locked[source], keyed[source] = true, true
		}
	}
	lookups := installedPropagationLookups(t, database)
	for _, lookup := range lookups {
		locked[lookup.source] = true
		if lookup.alias == "t" {
			passes[lookup.source] = true
		}
	}
	for _, edge := range classes["graph_tuples"].edges() {
		locked[edge.Table], keyed[edge.Table] = true, true
	}
	for _, lookup := range lookups {
		if passes[lookup.child] {
			keyed[lookup.child] = true
		}
	}
	places := map[int]string{}
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		place := classes[name].LockOrder
		if held := places[place]; place != 0 && held != "" {
			t.Errorf("%s and %s share the place %d in the lock order", held, name, place)
		}
		places[place] = name
	}
	for _, name := range slices.Sorted(maps.Keys(locked)) {
		table := classes[name]
		if table.LockOrder == 0 {
			t.Errorf("%s has no place in the lock order", name)
		}
		if !keyed[name] && len(table.KeyOrder) == 0 {
			continue
		}
		var primary []string
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(a.attname::text order by k.place), '{}')
			from pg_index i cross join lateral unnest(i.indkey::smallint[]) with ordinality k(attnum, place)
			join pg_attribute a on a.attrelid = i.indrelid and a.attnum = k.attnum
			where i.indrelid = ('public.' || $1)::regclass and i.indisprimary and k.place <= i.indnkeyatts`, name).Scan(&primary); err != nil {
			t.Fatal(err)
		}
		before := len(table.KeyOrder) - len(primary)
		if len(primary) == 0 || before < 0 || !slices.Equal(table.KeyOrder[before:], primary) {
			t.Errorf("%s is taken in the order %v, which does not end with its primary key %v", name, table.KeyOrder, primary)
			continue
		}
		if (before > 0) != (table.KeyOrderReason != "") {
			t.Errorf("%s is taken by %v before its primary key, for the reason %q", name, table.KeyOrder[:before], table.KeyOrderReason)
		}
		for _, column := range table.KeyOrder[:before] {
			var required bool
			if err := database.Pool.QueryRow(t.Context(), `select attnotnull from pg_attribute
				where attrelid = ('public.' || $1)::regclass and attname = $2`, name, column).Scan(&required); err != nil || !required {
				t.Errorf("%s is taken by %s, which can be null (%v)", name, column, err)
			}
		}
	}
}

func TestEveryPropagationTakesTablesInTheLockOrder(t *testing.T) {
	t.Parallel()
	database, classes := openLockOrderStore(t)
	lookups := installedPropagationLookups(t, database)
	place := func(name string) int { return cmp.Or(classes[name].LockOrder, math.MaxInt) }
	installed, passes, uppers := map[[2]string]bool{}, map[string]bool{}, map[string][]string{}
	for _, lookup := range lookups {
		passes[lookup.source] = true
		if lookup.alias == "p" && place(lookup.child) < place(lookup.source) && !slices.Contains(uppers[lookup.source], lookup.child) {
			uppers[lookup.source] = append(uppers[lookup.source], lookup.child)
		}
	}
	if len(uppers) == 0 {
		t.Fatal("no row passes a change to a table that a write takes first")
	}
	type branch struct {
		source, row string
		insert      bool
	}
	planner := newPropagationPlanner(t, database)
	reaches := func(lookup propagationLookup, upper string) bool {
		return slices.ContainsFunc(classes[lookup.child].Changes, func(change RowSecurityParent) bool {
			return change.Table == upper && !planner.passesNothing(t, lookup, change)
		})
	}
	literalRestriction := regexp.MustCompile(`\bt\.\w+ (?:= '[^']*'|in \([^)]*\)) and `)
	unreachable := 0
	last, taken := map[branch]string{}, map[branch][][2]string{}
	for _, lookup := range lookups {
		if classes[lookup.source].LockOrder == 0 {
			t.Errorf("%s passes keys on and has no place in the lock order", lookup.source)
		}
		if lookup.counted {
			continue
		}
		at := branch{lookup.source, lookup.row, lookup.insert}
		before, updating := last[at]
		if lookup.upper != "" {
			if updating {
				t.Errorf("the propagation of %s takes its upper rows of %s after %s", lookup.source, lookup.upper, before)
			}
			taken[at] = append(taken[at], [2]string{lookup.child, lookup.upper})
			continue
		}
		edge := [2]string{lookup.source, lookup.child}
		installed[edge] = true
		if lookup.alias == "t" && passes[lookup.child] && laterRankExceptions[edge] == "" && place(lookup.child) < place(lookup.source) {
			t.Errorf("%s passes keys to %s, which a write takes first", lookup.source, lookup.child)
		}
		if updating && cmp.Or(cmp.Compare(place(before), place(lookup.child)), cmp.Compare(before, lookup.child)) > 0 {
			t.Errorf("the propagation of %s takes %s before %s", lookup.source, before, lookup.child)
		}
		last[at] = lookup.child
		for _, upper := range uppers[lookup.child] {
			if !lookup.update || upper == lookup.source || slices.Contains(taken[at], [2]string{lookup.child, upper}) {
				continue
			}
			if reaches(lookup, upper) {
				t.Errorf("the propagation of %s writes %s and does not take the rows of %s first, which that changes", lookup.source, lookup.child, upper)
				continue
			}
			unreachable++
			widened := lookup
			widened.sql = literalRestriction.ReplaceAllString(lookup.sql, "")
			if !reaches(widened, upper) {
				t.Errorf("the check demands no lock on %s even of an update of %s whose rows can reach it: %s", upper, lookup.child, widened.sql)
			}
		}
	}
	if unreachable == 0 {
		t.Error("every update takes its upper rows, so nothing shows that the check still demands the lock of a reachable one")
	}
	for edge, reason := range laterRankExceptions {
		if !installed[edge] {
			t.Errorf("no installed propagation goes from %s to %s, so its exception is stale: %s", edge[0], edge[1], reason)
		}
	}
}

func TestEveryStampLocksItsSourcesInTheLockOrder(t *testing.T) {
	t.Parallel()
	database, classes := openLockOrderStore(t)
	locks := installedSourceLocks(t, database, classes)
	for _, name := range slices.Sorted(maps.Keys(locks)) {
		for index, source := range locks[name] {
			if classes[source].LockOrder == 0 {
				t.Errorf("the stamp of %s locks %s, which has no place in the lock order", name, source)
			}
			if index > 0 && classes[locks[name][index-1]].LockOrder > classes[source].LockOrder {
				t.Errorf("the stamp of %s locks %s before %s", name, locks[name][index-1], source)
			}
		}
	}
}
