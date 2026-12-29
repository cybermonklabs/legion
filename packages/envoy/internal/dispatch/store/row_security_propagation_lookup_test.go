package store

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/explaintest"
)

var graphRowSecurityTables = []string{
	"ask_block_refs", "block_refs", "comment_block_refs", "graph_nodes", "graph_tuples", "message_block_refs",
	"priority_nodes", "priority_tuples", "refs", "workflow_nodes", "workflow_tuples",
}

func graphPropagationClasses() RowSecurityList {
	classes := contentFinalRegistry()
	for _, name := range graphRowSecurityTables {
		table := classes[name]
		table.Unkeyed, table.Activated = false, true
		classes[name] = table
	}
	return classes
}

func installPropagation(t *testing.T, database *Store, classes RowSecurityList, tables ...string) {
	t.Helper()
	statements, err := rowSecuritySQL(classes, tables)
	if err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `alter table key_fills add column if not exists started_at timestamptz;
do $$
declare held record;
begin
  for held in
    select g.tgname, g.tgrelid::regclass as relation, p.oid::regprocedure as function
    from pg_trigger g join pg_class c on c.oid = g.tgrelid join pg_proc p on p.oid = g.tgfoid
    where not g.tgisinternal and c.relnamespace = 'public'::regnamespace and p.proname like '%\_row\_security\_propagate'
  loop
    execute format('drop trigger %I on %s', held.tgname, held.relation);
    execute format('drop function %s', held.function);
  end loop;
end $$`)
	for _, name := range tables {
		changeRow(t, database, statements.Columns[name])
	}
	changeRow(t, database, statements.Stamps)
}

func plantTuples(t *testing.T, database *Store) {
	t.Helper()
	for _, table := range []string{"graph_tuples", "priority_tuples", "workflow_tuples"} {
		changeRow(t, database, fmt.Sprintf(`alter table %[1]s disable trigger user;
			insert into %[1]s (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
				select 'comment', gen_random_uuid()::text, 'mentions', kind, prefix || gen_random_uuid() || suffix, now(), '{"kind":"user","id":"carol"}', 0
				from generate_series(1, 500), (values ('issue', 'ACME-', ''), ('artifact', 'ACME-1/', ''), ('ask', '', ''), ('comment', '', ''),
					('message', '', ''), ('value', '', ''), ('block', 'ACME-1/', '#b'), ('ask_block', 'ask/', '#b'),
					('comment_block', 'comment/', '#b'), ('message_block', 'message/', '#b')) targets(kind, prefix, suffix);
			alter table %[1]s enable trigger user;
			analyze %[1]s`, table))
	}
}

type propagationLookup struct {
	source, child, alias, row, sql string
	upper                          string
	insert, update                 bool
}

var (
	propagationLookupText  = regexp.MustCompile(`(?s)\b(?:update|perform)\b[^;]*\(select \((?:new|old)\)\.\*\)[^;]*;`)
	propagationLookupChild = regexp.MustCompile(`\bpublic\.([a-z_]+) ([a-z_]+)\b`)
	propagationRow         = regexp.MustCompile(`\((new|old)\)\.\*`)
	propagationUpper       = regexp.MustCompile(`\) t, public\.([a-z_]+) p where [^;]* for no key update of p;`)
	changedRowColumn       = regexp.MustCompile(`\(\$1\)\."?([a-z_]+)"?`)
	childRowColumn         = regexp.MustCompile(`\bt(?:_[0-9]+)?\."?([a-z_]+)"?`)
)

func (lookup propagationLookup) String() string {
	return fmt.Sprintf("%s to %s: %s", lookup.source, lookup.child, lookup.sql)
}

func propagationLookupsIn(source, body string) ([]propagationLookup, error) {
	var lookups []propagationLookup
	inserted, rest, branched := strings.Cut(body, "\nelse\n")
	branches := []string{inserted, rest}
	if !branched {
		branches = []string{"", body}
		if strings.Contains(body, "\nif tg_op = 'INSERT' then\n") {
			branches = []string{body, ""}
		}
	}
	for index, branch := range branches {
		for _, found := range propagationLookupText.FindAllString(branch, -1) {
			child := propagationLookupChild.FindStringSubmatch(found)
			if child == nil {
				return nil, fmt.Errorf("the propagation of %s holds a lookup of no table: %s", source, found)
			}
			lookup := propagationLookup{source: source, child: child[1], alias: child[2],
				row: propagationRow.FindStringSubmatch(found)[1],
				// The function's list of the tables whose fill has begun is null for a row that already had its keys.
				sql:    strings.ReplaceAll(strings.TrimSuffix(found, ";"), "any(started)", "any(null::text[])"),
				insert: index == 0, update: strings.HasPrefix(found, "update")}
			if upper := propagationUpper.FindStringSubmatch(found); upper != nil {
				lookup.upper = upper[1]
			}
			lookups = append(lookups, lookup)
		}
	}
	if rows := len(propagationRow.FindAllString(body, -1)); rows != len(lookups) {
		return nil, fmt.Errorf("the propagation of %s reads the changed row %d times, in %d lookups that this test reads", source, rows, len(lookups))
	}
	return lookups, nil
}

func repeatedPropagationUpdates(lookups []propagationLookup) []string {
	type place struct {
		source, child, row string
		insert             bool
	}
	counts := map[place]int{}
	var repeated []string
	for _, lookup := range lookups {
		if !lookup.update {
			continue
		}
		at := place{lookup.source, lookup.child, lookup.row, lookup.insert}
		if counts[at]++; counts[at] == 2 {
			repeated = append(repeated, fmt.Sprintf("%s updates %s more than once from its %s row", lookup.source, lookup.child, lookup.row))
		}
	}
	return repeated
}

func installedPropagationLookups(t *testing.T, database *Store) []propagationLookup {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select replace(proname::text, '_row_security_propagate', ''), prosrc from pg_proc
		where pronamespace = 'public'::regnamespace and proname like '%\_row\_security\_propagate' order by proname`)
	if err != nil {
		t.Fatal(err)
	}
	var lookups []propagationLookup
	var source, body string
	if _, err := pgx.ForEachRow(rows, []any{&source, &body}, func() error {
		found, err := propagationLookupsIn(source, body)
		lookups = append(lookups, found...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(lookups) == 0 {
		t.Fatal("the database holds no propagation lookup")
	}
	return lookups
}

type propagationPlanner struct {
	session *pgx.Conn
	keys    *explaintest.IndexKeys
	// wide has the index conditions that wideLookups allows the look-up at hand, and met each entry that a plan needed.
	wide map[string]wideLookup
	met  map[wideLookup]bool
}

type wideLookup struct{ source, child, kind string }

// wideLookups are the look-ups that read every row of a kind, each with the reason why no index has to find its rows.
var wideLookups = map[wideLookup]string{
	{"projects", "graph_nodes", "role"}: "a project comes a few times a month and production holds some ten thousand role nodes; a cheap test for its key " +
		"comes before the patterns, so 20,000 of them take 0.2 s, and three indexes would read 42 GB of graph_nodes while they are built",
}

func newPropagationPlanner(t *testing.T, database *Store) propagationPlanner {
	t.Helper()
	connection, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(connection.Release)
	return propagationPlanner{session: connection.Conn(), keys: explaintest.NewIndexKeys(database.Pool), met: map[wideLookup]bool{}}
}

func (p propagationPlanner) problems(t *testing.T, lookup propagationLookup) []string {
	t.Helper()
	statement := propagationRow.ReplaceAllString(lookup.sql, "($$1).*")
	if !lookup.update {
		statement = "select" + strings.TrimPrefix(statement, "perform")
	}
	plan := explaintest.GenericPlan(t, t.Context(), p.session, "propagation_lookup", statement,
		[]string{"public." + lookup.source}, []string{"null"}, "set local enable_seqscan = off")
	p.wide = map[string]wideLookup{}
	for reading := range wideLookups {
		if reading.source == lookup.source && reading.child == lookup.child {
			p.wide["(kind = '"+reading.kind+"'::text)"] = reading
		}
	}
	problems := p.unsearched(t, plan, lookup.alias, changedRowColumn)
	if lookup.upper != "" {
		problems = append(problems, p.unsearched(t, plan, "p", childRowColumn)...)
	}
	return problems
}

func (p propagationPlanner) passesNothing(t *testing.T, lookup propagationLookup, change RowSecurityParent) bool {
	t.Helper()
	_, named, found := strings.Cut(propagationRow.ReplaceAllString(lookup.sql, "($$1).*"), " from ")
	if !found || lookup.alias != "t" {
		return false
	}
	plan := explaintest.GenericPlan(t, t.Context(), p.session, "propagation_upper",
		"select from (select t.* from public."+lookup.child+" t, "+named+") t, public."+change.Table+" p where "+change.On,
		[]string{"public." + lookup.source}, []string{"null"}, "set local constraint_exclusion = on")
	return !slices.ContainsFunc(explaintest.Nodes(t, plan), func(node explaintest.Node) bool { return node.Relation != "" })
}

// unsearched describes the reads of alias in plan that no index searches by a column that by finds. A kind finds too
// many rows to count as a search, and so does each column of broad.
func (p propagationPlanner) unsearched(t *testing.T, plan json.RawMessage, alias string, by *regexp.Regexp, broad ...string) []string {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	children := explaintest.Children(nodes)
	searched := func(at int) bool {
		node := nodes[at]
		if reading, allowed := p.wide[node.IndexCond]; allowed {
			p.met[reading] = true
			return true
		}
		return node.IndexCond != "" && explaintest.CondNamesFirstKey(node.IndexCond, p.keys.FirstKey(t, node.Index)) &&
			slices.ContainsFunc(by.FindAllStringSubmatch(node.IndexCond, -1), func(column []string) bool {
				return column[1] != "kind" && !slices.Contains(broad, column[1])
			})
	}
	var bitmap func(at int) bool
	bitmap = func(at int) bool {
		switch nodes[at].Type {
		case "BitmapOr":
			return !slices.ContainsFunc(children[at], func(child int) bool { return !bitmap(child) })
		case "BitmapAnd":
			return slices.ContainsFunc(children[at], bitmap)
		default:
			return searched(at)
		}
	}
	var problems []string
	read := false
	for at, node := range nodes {
		if node.Type == "ModifyTable" || node.Relation == "" || node.Alias != alias && !strings.HasPrefix(node.Alias, alias+"_") {
			continue
		}
		read = true
		found := false
		switch node.Type {
		case "Index Scan", "Index Only Scan":
			found = searched(at)
		case "Bitmap Heap Scan":
			below := slices.IndexFunc(children[at], func(child int) bool { return strings.HasPrefix(nodes[child].Type, "Bitmap") })
			found = below >= 0 && bitmap(children[at][below])
		}
		if !found {
			var conditions []string
			for _, scan := range explaintest.IndexScans(t, plan) {
				conditions = append(conditions, scan.String()+": "+scan.Cond)
			}
			problems = append(problems, node.String()+"\n"+explaintest.Outline(t, plan)+"\nindex conditions:\n"+strings.Join(conditions, "\n")+"\nfilter: "+node.Filter)
		}
	}
	if !read {
		problems = append(problems, "the plan reads no row of the child:\n"+explaintest.Outline(t, plan))
	}
	return problems
}

// TestEveryPropagationLookupSearchesAnIndexWithTheChangedRow plants rows in the graph's tables: with few rows, an index
// on the kind alone costs the planner no more than the index on the owner.
func TestEveryPropagationLookupSearchesAnIndexWithTheChangedRow(t *testing.T) {
	t.Parallel()
	for _, registry := range []struct {
		name    string
		classes RowSecurityList
		tables  []string
	}{
		{name: "content", classes: contentFinalRegistry()},
		{name: "graph", classes: graphPropagationClasses(), tables: graphRowSecurityTables},
	} {
		t.Run(registry.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			installPropagation(t, database, registry.classes, registry.tables...)
			if registry.name == "graph" {
				plantTuples(t, database)
				changeRow(t, database, `alter table graph_nodes disable trigger user;
					insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
						select kind, prefix || n || suffix, kind, 'project', 'live', now(), '{"kind":"user","id":"carol"}', 0
						from (values ('role', 'legion-p', '-lead'), ('issue', 'NODE-', ''), ('artifact', 'NODE-1/', ''),
							('document', 'NODE-2/', ''), ('ask', 'ask-', ''), ('comment', 'comment-', ''), ('message', 'message-', ''), ('result', 'result-', ''),
							('component', 'NODE/', ''), ('handoff', 'handoff-', ''), ('lens_kind', 'lens-', ''), ('block', 'NODE-1/', '#b'),
							('ask_block', 'ask/', '#b'), ('comment_block', 'comment/', '#b'), ('message_block', 'message/', '#b')) named(kind, prefix, suffix),
							generate_series(1, case kind when 'role' then 10000 else 500 end) n;
					alter table graph_nodes enable trigger user;
					analyze graph_nodes`)
			}
			changeRow(t, database, `insert into embeddings (kind, id, text_snapshot, content_hash)
				select kind, prefix || gen_random_uuid() || '#b', 'x', 'x' from generate_series(1, 500),
					(values ('document_block', ''), ('comment_block', 'comment/'), ('ask_part', 'ask/'), ('message_block', 'message/')) windows(kind, prefix);
				analyze embeddings`)
			planner := newPropagationPlanner(t, database)
			lookups := installedPropagationLookups(t, database)
			if registry.name == "graph" {
				lookups = slices.DeleteFunc(lookups, func(lookup propagationLookup) bool {
					return !slices.Contains(registry.tables, lookup.source) && !slices.Contains(registry.tables, lookup.child)
				})
			}
			for _, lookup := range lookups {
				if reason := registry.classes[lookup.source].FixedKeys; reason != "" && lookup.alias == "t" && !lookup.insert {
					t.Errorf("%s passes a change of its keys on, although its keys are fixed: %s", lookup.source, reason)
				}
				for _, problem := range planner.problems(t, lookup) {
					t.Errorf("%s\ndoes not search an index with the changed row: %s", lookup, problem)
				}
			}
			for reading := range wideLookups {
				if slices.Contains(registry.tables, reading.child) && !planner.met[reading] {
					t.Errorf("no plan reads every %s of %s for a changed row of %s any more: take it out of wideLookups", reading.kind, reading.child, reading.source)
				}
			}
			t.Logf("planned %d lookups", len(lookups))
		})
	}
}

// TestAProjectTestsTheNameOfARoleBeforeItsPatterns: without the cheap test in front, 20,000 roles cost a new project 11.9 s, and
// wideLookups would hide it. A role that the patterns give to a project has to pass the test, or the project would miss it.
func TestAProjectTestsTheNameOfARoleBeforeItsPatterns(t *testing.T) {
	t.Parallel()
	const cheap, ofRole = `strpos(upper(t.id collate "C"), p.key) > 0`, "t.kind = 'role'"
	database := openTestStore(t)
	planned := 0
	for _, lookup := range installedPropagationLookups(t, database) {
		if lookup.source != "projects" || lookup.child != "graph_nodes" {
			continue
		}
		planned++
		if conditions, tested := strings.Count(lookup.sql, ofRole), strings.Count(lookup.sql, cheap+" and "+ofRole); conditions == 0 || tested != conditions {
			t.Errorf("%d of the %d conditions on a role test its name first: %s", tested, conditions, lookup)
		}
	}
	if planned == 0 {
		t.Error("no change of a project looks for its roles")
	}
	keys := RoleProjectKeysSQL("t.id")
	var given, missed []string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(t.id || ' ' || p.key order by t.id collate "C", p.key), '{}'),
			coalesce(array_agg(t.id order by t.id collate "C") filter (where not (`+cheap+`)), '{}')
		from unnest(array['ACME.lead', 'legion-acme-lead', '_.legion-acme-lead', 'legion-ops-acme-12-worker', 'legion-Acme-lead', 'nobody']) t(id),
			lateral (select distinct key from unnest(array[`+strings.Join(keys[:], ", ")+`]) k(key) where key is not null) p`).Scan(&given, &missed); err != nil {
		t.Fatal(err)
	}
	if want := []string{"ACME.lead ACME", "_.legion-acme-lead ACME", "legion-acme-lead ACME", "legion-ops-acme-12-worker ACME", "legion-ops-acme-12-worker OPS"}; !slices.Equal(given, want) {
		t.Errorf("the patterns give %q, want %q", given, want)
	}
	if len(missed) != 0 {
		t.Errorf("the cheap test rules out %q, which the patterns give to a project", missed)
	}
}

func TestAPropagationUpdatesEachChildTableOnce(t *testing.T) {
	t.Parallel()
	for _, registry := range []struct {
		name    string
		classes RowSecurityList
		tables  []string
	}{
		{name: "content-stage0", classes: contentSQLRegistry()},
		{name: "content", classes: contentFinalRegistry()},
		{name: "graph", classes: graphPropagationClasses(), tables: graphRowSecurityTables},
	} {
		t.Run(registry.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			installPropagation(t, database, registry.classes, registry.tables...)
			for _, repeated := range repeatedPropagationUpdates(installedPropagationLookups(t, database)) {
				t.Error(repeated)
			}
		})
	}
}

func TestARepeatedPropagationUpdateIsFound(t *testing.T) {
	t.Parallel()
	const byID = `update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.to_id;`
	const byName = `update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where p.ref_key = t.to_id;`
	for _, row := range []struct {
		name, body string
		repeated   int
	}{
		{"the same statement twice", "begin\n" + byID + "\n" + byID + "\nend", 1},
		{"two conditions", "begin\n" + byID + "\n" + byName + "\nend", 1},
		{"one for each branch", "begin\nif tg_op = 'INSERT' then\n" + byID + "\nelse\n" + byID + "\nend if;\nend", 0},
		{"the former row beside the new one", "begin\n" + byID + "\n" + strings.Replace(byID, "(new)", "(old)", 1) + "\nend", 0},
	} {
		lookups, err := propagationLookupsIn("artifacts", row.body)
		if err != nil {
			t.Fatal(err)
		}
		if repeated := repeatedPropagationUpdates(lookups); len(repeated) != row.repeated {
			t.Errorf("%s: %v, want %d repeats", row.name, repeated, row.repeated)
		}
	}
}

func TestAPropagationMergesOnlyTheUpdatesThatNameTheSameRows(t *testing.T) {
	t.Parallel()
	merged := []string{"insert new p", "update new p", "update old p"}
	apart := []string{"insert new p", "update new t", "update old t", "update new p", "update old p"}
	for _, row := range []struct {
		name, changes string
		updates       []string
		repeated      int
	}{
		{"the same columns", "p.step_id = t.id and p.step_login = t.login", merged, 0},
		{"the same columns in another order", "t.login = p.step_login and p.step_id = t.id", merged, 0},
		{"the same text about the other rows", "p.id = t.step_id and p.login = t.step_login", apart, 2},
		{"one of the columns", "p.step_id = t.id", apart, 2},
		{"a further condition", "p.step_id = t.id and p.step_login = t.login and p.sent is not null", apart, 2},
		{"either column", "p.step_id = t.id or p.step_login = t.login", apart, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			body, err := RowSecurityList{
				"steps":   {Class: RowSecurityOwned, Owner: deploymentOwned, LockOrder: 100, Changes: from{rowOf("answers", row.changes)}},
				"answers": {Class: RowSecurityLink, EachTarget: true, KeyOrder: []string{"id"}, Targets: from{rowOf("steps", "p.id = t.step_id and p.login = t.step_login")}},
			}.propagateSQL("steps", []string{"answers", "steps"})
			if err != nil {
				t.Fatal(err)
			}
			lookups, err := propagationLookupsIn("steps", body)
			if err != nil {
				t.Fatal(err)
			}
			var updates []string
			for _, lookup := range lookups {
				updates = append(updates, map[bool]string{true: "insert ", false: "update "}[lookup.insert]+lookup.row+" "+lookup.alias)
			}
			if !slices.Equal(updates, row.updates) {
				t.Errorf("the propagation updates the answers in %q, want %q", updates, row.updates)
			}
			if repeated := repeatedPropagationUpdates(lookups); len(repeated) != row.repeated {
				t.Errorf("the check finds %q, want %d repeats", repeated, row.repeated)
			}
			if waits := strings.Contains(body, "'answers' = any(started)"); waits != (row.repeated != 0) {
				t.Errorf("an update waits for the fill of the answers: %t, want %t", waits, row.repeated != 0)
			}
		})
	}
}

func TestAPropagationTakesAnUpperRowOnlyWhereOneOfItsEdgesCanReachIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		edges []string
		taken bool
	}{
		{"no kind", []string{"p.id = t.to_id"}, true},
		{"the kind that passes a change on", []string{"t.to_kind = 'issue' and p.id = t.to_id"}, true},
		{"another kind", []string{"t.to_kind = 'session' and p.id = t.to_id"}, false},
		{"kinds with that one", []string{"t.to_kind in ('ask', 'issue') and p.id = t.to_id"}, true},
		{"kinds without that one", []string{"t.to_kind in ('ask', 'comment') and p.id = t.to_id"}, false},
		{"two edges of other kinds", []string{"t.to_kind = 'ask' and p.id = t.to_id", "t.to_kind in ('block', 'ask_block') and p.name = t.to_id"}, false},
		{"two edges, one of any kind", []string{"t.to_kind = 'ask' and p.id = t.to_id", "p.name = t.to_id"}, true},
		{"another kind of the changed row", []string{"p.to_kind = 'session' and p.id = t.to_id"}, true},
		{"another kind on one side of an or", []string{"t.to_kind = 'session' and p.id = t.to_id or p.name = t.to_id"}, true},
		{"another kind in brackets with an or", []string{"(t.to_kind = 'session' or p.open) and p.id = t.to_id"}, true},
		{"another kind in a case", []string{"p.id = case when p.open and t.to_kind = 'session' and p.live then t.to_id else t.from_id end"}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var targets from
			for _, edge := range row.edges {
				targets = append(targets, rowOf("roots", edge))
			}
			body, err := RowSecurityList{
				"roots": {Class: RowSecurityOwned, Owner: deploymentOwned, KeyOrder: []string{"id"}, LockOrder: 100},
				"nodes": {Class: RowSecurityOwned, Owner: deploymentOwned, KeyOrder: []string{"id"}, LockOrder: 200},
				"links": {Class: RowSecurityLink, EachTarget: true, KeyOrder: []string{"id"}, LockOrder: 300, Targets: targets,
					Changes: from{rowOf("nodes", "p.id = t.from_id and t.kind = 'part_of' and t.to_kind = 'issue'")}},
			}.propagateSQL("roots", []string{"links", "nodes", "roots"})
			if err != nil {
				t.Fatal(err)
			}
			lookups, err := propagationLookupsIn("roots", body)
			if err != nil {
				t.Fatal(err)
			}
			if taken := slices.ContainsFunc(lookups, func(lookup propagationLookup) bool { return lookup.upper == "nodes" }); taken != row.taken {
				t.Errorf("the propagation takes the nodes before the links: %t, want %t", taken, row.taken)
			}
			if !slices.ContainsFunc(lookups, func(lookup propagationLookup) bool { return lookup.update && lookup.child == "links" }) {
				t.Error("the propagation does not update the links")
			}
		})
	}
}

func TestTheLookupCheckRefusesAnUpdateThatLosesTheHintOfOneEdge(t *testing.T) {
	t.Parallel()
	database, classes := openTestStore(t), graphPropagationClasses()
	plantTuples(t, database)
	planner := newPropagationPlanner(t, database)
	for _, update := range []struct {
		source, child string
		hinted        int
	}{
		{"asks", "graph_tuples", 1},
		{"comments", "graph_tuples", 1},
		{"messages", "graph_tuples", 1},
		{"priority_nodes", "priority_tuples", 2},
		{"workflow_nodes", "workflow_tuples", 2},
	} {
		t.Run(update.source, func(t *testing.T) {
			problems := func(on string) []string {
				return planner.problems(t, propagationLookup{source: update.source, child: update.child, alias: "t", update: true,
					sql: "update public." + update.child + " t set to_id = t.to_id from (select (new).*) p where " + on})
			}
			edges := classes.passesTo(update.source, update.child)
			if found := problems(lookupCondition(edges)); len(found) != 0 {
				t.Errorf("the check refuses the update with every hint:\n%s", strings.Join(found, "\n"))
			}
			hinted := 0
			for lost, edge := range edges {
				conditions := make([]string, len(edges))
				for index, held := range edges {
					conditions[index] = lookupCondition(from{held})
				}
				if conditions[lost] == edge.On {
					continue
				}
				hinted++
				conditions[lost] = edge.On
				if on := "(" + strings.Join(conditions, ") or (") + ")"; len(problems(on)) == 0 {
					t.Errorf("the check accepts the update without the hint of one edge: %s", on)
				}
			}
			if hinted != update.hinted {
				t.Errorf("%d edges have a hint to lose, want %d", hinted, update.hinted)
			}
		})
	}
}

func TestTheLookupCheckRefusesAPlanThatDoesNotSearchForTheChangedRow(t *testing.T) {
	t.Parallel()
	const (
		sameKind    = `p.kind = case t.to_kind when 'lens_block' then 'block' else t.to_kind end and p.id = t.to_id`
		searchKind  = `t.to_kind <> 'value' and t.to_kind = any(case p.kind when 'block' then array['block', 'lens_block'] else array[p.kind] end)`
		blocks      = `t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block')`
		documentRow = blocks + ` and p.ref_key = split_part(t.to_id, '#', 1)`
		commentRow  = blocks + ` and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2)`
		ownedBlocks = documentRow + ` and split_part(t.to_id, '#', 1) collate "C" = p.ref_key`
	)
	database := openTestStore(t)
	changeRow(t, database, `drop index public.user_ask_snooze_ask`)
	plantTuples(t, database)
	planner := newPropagationPlanner(t, database)
	for _, row := range []struct {
		name, source, child, on string
		missing, searched       bool
	}{
		{name: "a kind that only the tuple's side computes", source: "graph_nodes", child: "graph_tuples", on: sameKind},
		{name: "the changed row's kind alone", source: "graph_nodes", child: "graph_tuples", on: searchKind},
		{name: "a later column of an index", source: "asks", child: "user_ask_snooze", on: "p.id = t.ask_id"},
		{name: "the changed row's kind and id", source: "graph_nodes", child: "graph_tuples", on: sameKind + " and " + searchKind, searched: true},
		{name: "the document of a block address in the database's order", source: "artifacts", child: "graph_tuples", on: documentRow},
		{name: "the document of a block address", source: "artifacts", child: "graph_tuples", on: ownedBlocks, searched: true},
		{name: "the comment of a block address without a range", source: "comments", child: "graph_tuples", on: commentRow},
		{name: "the comment of a block address", source: "comments", child: "graph_tuples", searched: true,
			on: commentRow + ` and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0'`},
		{name: "the first column of an index", source: "asks", child: "ask_followers", on: "p.id = t.ask_id", searched: true},
		{name: "a fixed kind alone", source: "artifacts", child: "graph_tuples", on: documentRow, missing: true},
		{name: "the document of a block address without the index of the owners", source: "artifacts", child: "graph_tuples", on: ownedBlocks, missing: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.missing {
				changeRow(t, database, `drop index if exists public.graph_tuples_block_owner`)
			}
			column := "to_id"
			if row.child != "graph_tuples" {
				column = "ask_id"
			}
			lookup := propagationLookup{source: row.source, child: row.child, alias: "t", update: true,
				sql: "update public." + row.child + " t set " + column + " = t." + column + " from (select (new).*) p where " + row.on}
			problems := planner.problems(t, lookup)
			if searched := len(problems) == 0; searched != row.searched {
				t.Errorf("the check accepts the plan: %t, want %t\n%s", searched, row.searched, strings.Join(problems, "\n"))
			}
		})
	}
}
