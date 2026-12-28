package api

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"github.com/jackc/pgx/v5"
	pganalyze "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var retiredSessionStorage = []string{
	"session_projects",
	"session_reached_projects",
	"route_roster_session_projects",
	"session_projects_filled",
}

// sessionStorageCompatibility is a function that only servers of earlier builds need, and the trigger that runs it. One
// that no trigger runs is asked by such a server itself.
type sessionStorageCompatibility struct {
	function     string
	trigger      string
	tables       []string
	oldBuildUses map[string]string
}

var sessionStorageCompatibilityFor10022 = []sessionStorageCompatibility{
	{
		function: "public.session_clause_visible(session_id text, viewer jsonb, filled boolean)",
		tables:   []string{"public.route_roster_session_projects", "public.session_projects"},
		oldBuildUses: map[string]string{
			"public.route_roster_session_projects": "access/access.go:294-304 SessionClause asks the function whether the listener lists a session without a pair for projects that the viewer sees",
			"public.session_projects":              "access/access.go:294-304 SessionClause asks the function whether the session wrote in a project that the viewer does not see",
		},
	},
	{
		function: "public.session_content_visible(session_id text, viewer jsonb)",
		tables:   []string{"public.route_roster_session_projects", "public.session_projects", "public.session_projects_filled", "public.session_reached_projects"},
		oldBuildUses: map[string]string{
			"public.route_roster_session_projects": "access/access.go:419-427 SessionContentClause asks the function what a listed session's credential reads now",
			"public.session_projects":              "access/access.go:419-427 SessionContentClause asks the function whether the session wrote in a project that the viewer does not see",
			"public.session_projects_filled":       "access/access.go:419-427 SessionContentClause shows an open viewer no transcript until the pairs are filled",
			"public.session_reached_projects":      "access/access.go:419-427 SessionContentClause asks the function whether the session's credential was held to a project that the viewer does not see",
		},
	},
	{
		function: "public.projects_session_projects_swept()",
		trigger:  "public.projects.projects_session_projects_swept",
		tables:   []string{"public.session_projects"},
		oldBuildUses: map[string]string{
			"public.session_projects": "access/access.go:309-356 RosterSessionsSQL and api/agents.go:253-258 ownedPodSessionsStatement still read stored pairs; sweeping a deleted project's pairs prevents stale evidence from excluding the session",
		},
	},
	{
		function: "public.sync_route_roster_session_projects()",
		trigger:  "public.route_roster.route_roster_session_projects_sync",
		tables:   []string{"public.route_roster_session_projects", "public.session_reached_projects"},
		oldBuildUses: map[string]string{
			"public.route_roster_session_projects": "access/access.go:309-356 RosterSessionsSQL and api/agents.go:253-258 ownedPodSessionsStatement directly read the latest projection, outside either replaced visibility function",
			"public.session_reached_projects":      "api/agents.go:253-258 ownedPodSessionsStatement rejects any reached pair after a private-project listener list narrows, even with no written pair and a trusted own-pod binding",
		},
	},
	{
		function: "public.record_project_made_private()",
		trigger:  "public.projects.projects_made_private_reached",
		tables:   []string{"public.route_roster_session_projects", "public.session_reached_projects"},
		oldBuildUses: map[string]string{
			"public.route_roster_session_projects": "the trigger reads listed sessions at a public-to-private switch to preserve reached evidence before a later listener list narrows",
			"public.session_reached_projects":      "api/agents.go:253-258 ownedPodSessionsStatement directly rejects reached evidence; a project listed while public has no reached pair until this visibility-change trigger writes it",
		},
	},
	{
		function: "public.record_project_grant_removed()",
		trigger:  "public.project_access.project_access_grant_removed_reached",
		tables:   []string{"public.session_reached_projects"},
		oldBuildUses: map[string]string{
			"public.session_reached_projects": "api/agents.go:253-258 ownedPodSessionsStatement rejects any reached pair; with no written pair and no listed project, only this pair hides an own-pod session from the person whose grant was removed",
		},
	},
	{
		function: "public.record_project_owner_changed()",
		trigger:  "public.projects.projects_owner_changed_reached",
		tables:   []string{"public.session_reached_projects"},
		oldBuildUses: map[string]string{
			"public.session_reached_projects": "api/agents.go:253-258 ownedPodSessionsStatement rejects any reached pair; with no written pair and no listed project, only this pair hides an own-pod session from the previous owner",
		},
	},
}

type sessionStorageObject struct {
	key, name, schema, short, kind, body string
}

type sessionStorageGraph struct {
	objects map[string]sessionStorageObject
	edges   map[string]map[string]bool
}

func TestNoContentCallerUsesTheRetiredSessionTables(t *testing.T) {
	database := storetest.Open(t)
	ctx := t.Context()
	graph := readSessionStorageGraph(t, ctx, database.Pool)
	for _, offence := range graph.offences() {
		t.Error(offence)
	}
	for _, compatibility := range sessionStorageCompatibilityFor10022 {
		var dependencies []string
		for _, path := range graph.pathsFromName(compatibility.function) {
			dependencies = append(dependencies, path[len(path)-1].name)
		}
		slices.Sort(dependencies)
		dependencies = slices.Compact(dependencies)
		if !slices.Equal(dependencies, compatibility.tables) {
			t.Errorf("old-build compatibility dependency inventory for %s = %v, want exactly %v; update the INFRA-10022 retirement handoff", compatibility.function, dependencies, compatibility.tables)
		}
		for _, table := range compatibility.tables {
			use := compatibility.oldBuildUses[table]
			if use == "" {
				t.Errorf("compatibility edge %s -> %s has no surviving old-build reader", compatibility.function, table)
			}
			t.Logf("INFRA-10022 retirement blocker at old build 46b93cafb9874270872089edb23a14f6fd93dcf1: trigger %q -> function %s -> %s; %s", compatibility.trigger, compatibility.function, table, use)
		}
		var triggers []string
		for key, object := range graph.objects {
			if object.kind != "trigger" {
				continue
			}
			for next := range graph.edges[key] {
				if graph.objects[next].name == compatibility.function {
					triggers = append(triggers, object.name)
				}
			}
		}
		if got := strings.Join(triggers, " "); got != compatibility.trigger {
			t.Errorf("old-build compatibility trigger inventory for %s = %q, want only %q", compatibility.function, got, compatibility.trigger)
		}
	}

	sensitive := graph.sensitiveNames()
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{"internal/dispatch", "cmd/dispatch"} {
		files := 0
		err := filepath.WalkDir(filepath.Join(root, directory), func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() {
				if entry.Name() == "migrations" || entry.Name() == "testdata" || entry.Name() == "storetest" {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(path, "_test.go") || strings.HasSuffix(path, ".test.sql") || (!strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, ".sql")) {
				return nil
			}
			content, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			files++
			name, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			if strings.HasSuffix(path, ".go") {
				findings, err := sessionStorageGoOffences(name, content, sensitive)
				if err != nil {
					return err
				}
				for _, finding := range findings {
					t.Error(finding)
				}
			} else {
				for _, finding := range sessionStorageTextOffences(name, string(content), sensitive) {
					t.Error(finding)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("read current application SQL under %s: %v", directory, err)
		}
		if files == 0 {
			t.Errorf("application SQL census read no files under %s; declare both source trees as test data", directory)
		}
		t.Logf("application SQL census read %d files under %s", files, directory)
	}

	t.Run("migrated session functions authorize current metadata", func(t *testing.T) {
		if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('CUTOVER', 'Cutover proof', 'cutover-person');
			insert into agent_sessions (id, project_key, placed_by_broker, person, target_project_keys)
			values ('storage-cutover-session', 'CUTOVER', true, 'cutover-person', array['CUTOVER'])`); err != nil {
			t.Fatal(err)
		}
		storetest.CompleteSessionHistory(t, database)
		request := storetest.Request(t, database)
		for _, row := range []struct {
			name, person string
			projects     []string
			want         bool
		}{
			{"authorized", "cutover-person", []string{"CUTOVER"}, true},
			{"wrong project", "cutover-person", []string{"OTHER"}, false},
		} {
			t.Run(row.name, func(t *testing.T) {
				viewer := model.Viewer{Person: row.person, Restricted: true, AnyPrivate: true, Sees: row.projects}
				readCtx := store.WithViewer(ctx, store.Viewer{Person: row.person, Sees: row.projects})
				var role string
				var identity, content bool
				if err := request.Pool.QueryRow(readCtx, `select current_user::text, `+access.SessionClause("$1", "$2")+`, `+access.SessionContentClause("$1", "$2"), "storage-cutover-session", access.VisibilityArgument(viewer)).Scan(&role, &identity, &content); err != nil {
					t.Fatal(err)
				}
				if role != store.RequestRole || identity != row.want || content != row.want {
					t.Errorf("migrated metadata authorization: role=%s identity=%t content=%t, want %s and %t for both clauses", role, identity, content, store.RequestRole, row.want)
				}
			})
		}
	})

	t.Run("real direct and indirect catalog controls", func(t *testing.T) {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `create schema session_storage_cutover_control;
			create table session_storage_cutover_control.trigger_source (id integer)`); err != nil {
			t.Fatal(err)
		}
		for index, table := range retiredSessionStorage {
			name := fmt.Sprintf("reads_retired_%d", index)
			statement := `create function session_storage_cutover_control.` + name + `() returns boolean language sql stable begin atomic
				select exists (select from public.` + pgx.Identifier{table}.Sanitize() + `); end;
				create function session_storage_cutover_control.calls_` + name + `() returns boolean language sql stable begin atomic
				select session_storage_cutover_control.` + name + `(); end;`
			if _, err := tx.Exec(ctx, statement); err != nil {
				t.Fatal(err)
			}
			var result bool
			if err := tx.QueryRow(ctx, `select session_storage_cutover_control.calls_`+name+`()`).Scan(&result); err != nil {
				t.Fatalf("execute installed retired-storage control: %v", err)
			}
		}
		if _, err := tx.Exec(ctx, `create function session_storage_cutover_control.trigger_reads_retired() returns trigger language plpgsql as $$
			begin perform count(*) from public.session_projects; return new; end $$;
			create trigger reads_retired after insert on session_storage_cutover_control.trigger_source
			for each row execute function session_storage_cutover_control.trigger_reads_retired();
			insert into session_storage_cutover_control.trigger_source values (1);
			create function session_storage_cutover_control.dynamic_reads_retired() returns boolean language plpgsql as $$
			declare matched boolean; begin execute 'select exists (select from public.session_reached_projects)' into matched; return matched; end $$;
			select session_storage_cutover_control.dynamic_reads_retired();
			create or replace function public.projects_session_projects_swept() returns trigger language plpgsql as $$
			begin
				perform count(*) from public.session_projects_filled;
				delete from public.session_projects where project_key = old.key;
				return old;
			end $$`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `create or replace function public.dispatch_session_visible(session_id text, viewer jsonb) returns boolean
			language sql stable begin atomic select exists (select from public.session_projects); end;
			create or replace function public.dispatch_session_content_visible(session_id text, viewer jsonb) returns boolean
			language sql stable begin atomic select public.dispatch_session_visible($1, $2); end`); err != nil {
			t.Fatal(err)
		}
		broken := readSessionStorageGraph(t, ctx, tx)
		findings := strings.Join(broken.offences(), "\n")
		for index, table := range retiredSessionStorage {
			direct := fmt.Sprintf("session_storage_cutover_control.reads_retired_%d()", index)
			indirect := fmt.Sprintf("session_storage_cutover_control.calls_reads_retired_%d()", index)
			for _, dependency := range []string{
				direct + " -> public." + table,
				indirect + " -> " + direct + " -> public." + table,
			} {
				if !strings.Contains(findings, "retired session storage dependency: "+dependency) {
					t.Errorf("retired-storage detector missed installed dependency %s:\n%s", dependency, findings)
				}
			}
		}
		if !strings.Contains(findings, "session_storage_cutover_control.trigger_source.reads_retired -> session_storage_cutover_control.trigger_reads_retired() -> public.session_projects") {
			t.Errorf("retired-storage detector missed the executed PL/pgSQL trigger dependency:\n%s", findings)
		}
		if !strings.Contains(findings, "session_storage_cutover_control.dynamic_reads_retired() -> public.session_reached_projects") {
			t.Errorf("retired-storage detector missed the executed dynamic SQL dependency:\n%s", findings)
		}
		if !strings.Contains(findings, "public.projects_session_projects_swept() -> public.session_projects_filled") {
			t.Errorf("an enumerated compatibility function hid a newly added retired-storage dependency:\n%s", findings)
		}
		if !strings.Contains(findings, "public.dispatch_session_content_visible(session_id text, viewer jsonb) -> public.dispatch_session_visible(session_id text, viewer jsonb) -> public.session_projects") {
			t.Errorf("retired-storage detector missed the reintroduced indirect session-clause dependency:\n%s", findings)
		}
		for _, name := range []string{"dispatch_session_visible", "dispatch_session_content_visible"} {
			if findings := sessionStorageTextOffences("control.sql", "select public."+name+"($1, $2)", broken.sensitiveNames()); len(findings) == 0 {
				t.Errorf("application dependency detector missed the changed catalog dependency of %s", name)
			}
		}
	})

	t.Run("application dependency controls", func(t *testing.T) {
		for _, table := range retiredSessionStorage {
			source := "package control\nvar query = `select count(*) from public.` + `\"" + table + "\"`\n"
			findings, err := sessionStorageGoOffences("control.go", []byte(source), sensitive)
			if err != nil {
				t.Fatal(err)
			}
			if len(findings) == 0 || !strings.Contains(strings.Join(findings, "\n"), table) {
				t.Errorf("application dependency detector missed a composed quoted read of %s: %v", table, findings)
			}
		}
		for _, source := range []string{
			"package store\nvar RowSecurityClasses = map[string]any{\"session_projects\": `select from session_projects`}\n",
			"package store\nvar rowSecurityOriginalForeignKeys = []any{rowSecurityOriginalFK(\"route_roster_session_projects\", `select from session_projects`)}\n",
			"package store\nvar contentRelations = []string{`select from session_projects`}\n",
		} {
			findings, err := sessionStorageGoOffences("inventory_control.go", []byte(source), sensitive)
			if err != nil {
				t.Fatal(err)
			}
			if len(findings) == 0 {
				t.Error("a catalog-inventory declaration hid an application SQL dependency")
			}
		}
		for _, compatibility := range sessionStorageCompatibilityFor10022 {
			if findings := sessionStorageTextOffences("control.sql", "select "+compatibility.function, sensitive); len(findings) == 0 {
				t.Errorf("application dependency detector allowed a direct call to old-build compatibility function %s", compatibility.function)
			}
		}
		for _, statement := range []string{
			`select public.dispatch_session_visible($1, $2::jsonb)`,
			`select public.dispatch_session_content_visible($1, $2::jsonb)`,
			`select 'session_projects' as historical_table_name /* from session_projects */`,
		} {
			if findings := sessionStorageTextOffences("current.sql", statement, sensitive); len(findings) != 0 {
				t.Errorf("retired-storage detector rejected current functions or catalog inventory: %v", findings)
			}
		}
	})
}

func readSessionStorageGraph(t *testing.T, ctx context.Context, q store.Queryer) sessionStorageGraph {
	t.Helper()
	graph := sessionStorageGraph{objects: map[string]sessionStorageObject{}, edges: map[string]map[string]bool{}}
	rows, err := q.Query(ctx, `select 'pg_proc:' || p.oid::text, n.nspname || '.' || p.proname || '(' || pg_get_function_identity_arguments(p.oid) || ')',
		n.nspname, p.proname, 'function', case when p.prosqlbody is null then p.prosrc else pg_get_function_sqlbody(p.oid) end
		from pg_proc p join pg_namespace n on n.oid = p.pronamespace join pg_language l on l.oid = p.prolang
		where n.nspname !~ '^pg_' and n.nspname <> 'information_schema' and l.lanname in ('sql', 'plpgsql') and p.prokind in ('f', 'p')
		union all
		select 'pg_class:' || c.oid::text, n.nspname || '.' || c.relname, n.nspname, c.relname, 'relation',
			case when c.relkind in ('v', 'm') then pg_get_viewdef(c.oid) else '' end
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname !~ '^pg_' and n.nspname <> 'information_schema' and c.relkind in ('r', 'p', 'v', 'm')
		union all
		select 'pg_trigger:' || tr.oid::text, n.nspname || '.' || c.relname || '.' || tr.tgname,
			n.nspname, tr.tgname, 'trigger', ''
		from pg_trigger tr join pg_class c on c.oid = tr.tgrelid join pg_namespace n on n.oid = c.relnamespace
		where n.nspname !~ '^pg_' and n.nspname <> 'information_schema' and not tr.tgisinternal`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var object sessionStorageObject
		if err := rows.Scan(&object.key, &object.name, &object.schema, &object.short, &object.kind, &object.body); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		graph.objects[object.key] = object
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	rows, err = q.Query(ctx, `select case d.classid when 'pg_proc'::regclass then 'pg_proc:' else 'pg_trigger:' end || d.objid::text,
			case d.refclassid when 'pg_proc'::regclass then 'pg_proc:' else 'pg_class:' end || d.refobjid::text
		from pg_depend d where (d.classid = 'pg_proc'::regclass and d.refclassid in ('pg_proc'::regclass, 'pg_class'::regclass))
			or (d.classid = 'pg_trigger'::regclass and d.refclassid = 'pg_proc'::regclass)
		union
		select 'pg_class:' || r.ev_class::text,
			case d.refclassid when 'pg_proc'::regclass then 'pg_proc:' else 'pg_class:' end || d.refobjid::text
		from pg_rewrite r join pg_depend d on d.classid = 'pg_rewrite'::regclass and d.objid = r.oid
		where d.refclassid in ('pg_proc'::regclass, 'pg_class'::regclass)`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var from, to string
		if err := rows.Scan(&from, &to); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		graph.addEdge(from, to)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	byName := map[string][]sessionStorageObject{}
	for _, object := range graph.objects {
		if object.kind != "trigger" {
			byName[object.short] = append(byName[object.short], object)
		}
	}
	for _, object := range graph.objects {
		if object.body == "" {
			continue
		}
		tokens, err := sessionStorageTokens(object.body)
		if err != nil {
			t.Fatalf("scan migrated %s %s: %v", object.kind, object.name, err)
		}
		for index, name := range tokens {
			for _, target := range byName[name] {
				if target.kind == "function" && (index+1 == len(tokens) || tokens[index+1] != "(") {
					continue
				}
				if index >= 2 && tokens[index-1] == "." && tokens[index-2] != target.schema {
					continue
				}
				if target.kind == "relation" && !slices.Contains(retiredSessionStorage, target.short) &&
					!sessionStorageRelationToken(tokens, index) {
					continue
				}
				graph.addEdge(object.key, target.key)
			}
		}
	}
	for _, table := range retiredSessionStorage {
		found := false
		for _, object := range graph.objects {
			found = found || object.kind == "relation" && object.name == "public."+table
		}
		if !found {
			t.Errorf("retired storage inventory lacks public.%s in the migrated schema", table)
		}
	}
	return graph
}

func (g sessionStorageGraph) addEdge(from, to string) {
	if from == to || g.objects[from].key == "" || g.objects[to].key == "" {
		return
	}
	if g.edges[from] == nil {
		g.edges[from] = map[string]bool{}
	}
	g.edges[from][to] = true
}

func (g sessionStorageGraph) paths(from string, seen map[string]bool) [][]sessionStorageObject {
	if seen[from] {
		return nil
	}
	object := g.objects[from]
	if object.kind == "relation" && object.schema == "public" && slices.Contains(retiredSessionStorage, object.short) {
		return [][]sessionStorageObject{{object}}
	}
	seen[from] = true
	defer delete(seen, from)
	var paths [][]sessionStorageObject
	for _, next := range slices.Sorted(maps.Keys(g.edges[from])) {
		for _, path := range g.paths(next, seen) {
			paths = append(paths, append([]sessionStorageObject{object}, path...))
		}
	}
	return paths
}

func (g sessionStorageGraph) pathsFromName(name string) [][]sessionStorageObject {
	for key, object := range g.objects {
		if object.name == name {
			return g.paths(key, map[string]bool{})
		}
	}
	return nil
}

func (g sessionStorageGraph) offences() []string {
	var offences []string
	for _, key := range slices.Sorted(maps.Keys(g.objects)) {
		object := g.objects[key]
		for _, path := range g.paths(key, map[string]bool{}) {
			if len(path) == 1 {
				continue
			}
			allowed := false
			for _, compatibility := range sessionStorageCompatibilityFor10022 {
				last := path[len(path)-1].name
				allowed = allowed || slices.Contains(compatibility.tables, last) &&
					(len(path) == 2 && object.name == compatibility.function ||
						len(path) == 3 && object.name == compatibility.trigger && path[1].name == compatibility.function)
			}
			if !allowed {
				names := make([]string, len(path))
				for index, item := range path {
					names[index] = item.name
				}
				offences = append(offences, "retired session storage dependency: "+strings.Join(names, " -> "))
			}
		}
	}
	slices.Sort(offences)
	return slices.Compact(offences)
}

func (g sessionStorageGraph) sensitiveNames() map[string]string {
	result := map[string]string{}
	for key, object := range g.objects {
		if object.kind != "trigger" && len(g.paths(key, map[string]bool{})) > 0 {
			result[object.short] = object.name
		}
	}
	return result
}

func sessionStorageGoOffences(path string, content []byte, sensitive map[string]string) ([]string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, content, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	inventory := map[*ast.BasicLit]bool{}
	values := map[string]ast.Expr{}
	for _, declaration := range file.Decls {
		general, ok := declaration.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, specification := range general.Specs {
			value, ok := specification.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for index, name := range value.Names {
				if index < len(value.Values) {
					values[name.Name] = value.Values[index]
				}
			}
			if file.Name.Name != "store" || len(value.Names) != 1 || len(value.Values) != 1 {
				continue
			}
			literal, ok := value.Values[0].(*ast.CompositeLit)
			if !ok {
				continue
			}
			switch value.Names[0].Name {
			case "RowSecurityClasses":
				for _, element := range literal.Elts {
					if entry, ok := element.(*ast.KeyValueExpr); ok {
						if key, ok := entry.Key.(*ast.BasicLit); ok {
							inventory[key] = true
						}
					}
				}
			case "rowSecurityOriginalForeignKeys":
				for _, element := range literal.Elts {
					call, ok := element.(*ast.CallExpr)
					if !ok || len(call.Args) == 0 {
						continue
					}
					if function, ok := call.Fun.(*ast.Ident); ok && function.Name == "rowSecurityOriginalFK" {
						if table, ok := call.Args[0].(*ast.BasicLit); ok {
							inventory[table] = true
						}
					}
				}
			case "contentRelations":
				for _, element := range literal.Elts {
					if table, ok := element.(*ast.BasicLit); ok && table.Kind == token.STRING {
						if name, err := strconv.Unquote(table.Value); err == nil && slices.Contains(retiredSessionStorage, name) {
							inventory[table] = true
						}
					}
				}
			}
		}
	}
	var offences []string
	ast.Inspect(file, func(node ast.Node) bool {
		expression, ok := node.(ast.Expr)
		if !ok {
			return true
		}
		if literal, ok := expression.(*ast.BasicLit); ok && inventory[literal] {
			return false
		}
		switch expression.(type) {
		case *ast.BasicLit, *ast.BinaryExpr:
		default:
			return true
		}
		text, found := sessionStorageGoText(expression, values, map[string]bool{})
		if !found {
			return true
		}
		at := fset.Position(expression.Pos())
		offences = append(offences, sessionStorageTextOffences(fmt.Sprintf("%s:%d", path, at.Line), text, sensitive)...)
		return false
	})
	return offences, nil
}

func sessionStorageGoText(expression ast.Expr, values map[string]ast.Expr, seen map[string]bool) (string, bool) {
	switch value := expression.(type) {
	case *ast.BasicLit:
		if value.Kind == token.STRING {
			text, err := strconv.Unquote(value.Value)
			return text, err == nil
		}
	case *ast.BinaryExpr:
		if value.Op == token.ADD {
			left, leftOK := sessionStorageGoText(value.X, values, seen)
			right, rightOK := sessionStorageGoText(value.Y, values, seen)
			if !leftOK {
				left = " "
			}
			if !rightOK {
				right = " "
			}
			return left + right, leftOK || rightOK
		}
	case *ast.ParenExpr:
		return sessionStorageGoText(value.X, values, seen)
	case *ast.Ident:
		if target := values[value.Name]; target != nil && !seen[value.Name] {
			seen[value.Name] = true
			text, ok := sessionStorageGoText(target, values, seen)
			delete(seen, value.Name)
			return text, ok
		}
	}
	return "", false
}

func sessionStorageTextOffences(at, text string, sensitive map[string]string) []string {
	relevant := false
	for name := range sensitive {
		if strings.Contains(text, name) || strings.Contains(strings.ToLower(text), name) {
			relevant = true
			break
		}
	}
	if !relevant {
		return nil
	}
	tokens, err := sessionStorageTokens(text)
	if err != nil {
		return []string{fmt.Sprintf("%s: cannot scan SQL naming retired session storage: %v", at, err)}
	}
	var offences []string
	for index, name := range tokens {
		if dependency, found := sensitive[name]; found {
			function := strings.Contains(dependency, "(")
			if function && (index+1 == len(tokens) || tokens[index+1] != "(") {
				continue
			}
			offences = append(offences, fmt.Sprintf("%s: application SQL depends on retired session storage through %s", at, dependency))
		}
	}
	slices.Sort(offences)
	return slices.Compact(offences)
}

func sessionStorageTokens(text string) ([]string, error) {
	scan, err := pgquery.Scan(text)
	if err != nil {
		return nil, err
	}
	var tokens, nestedTokens []string
	for _, item := range scan.GetTokens() {
		kind := item.GetToken()
		if kind == pganalyze.Token_C_COMMENT || kind == pganalyze.Token_SQL_COMMENT || kind == pganalyze.Token_USCONST {
			continue
		}
		start, end := int(item.GetStart()), int(item.GetEnd())
		if start < 0 || end < start || end > len(text) {
			return nil, fmt.Errorf("PostgreSQL scanner returned invalid token range %d:%d", start, end)
		}
		name := text[start:end]
		if kind == pganalyze.Token_SCONST {
			nestedTokens = append(nestedTokens, sessionStorageLiteralTokens(name)...)
			continue
		}
		if strings.HasPrefix(name, `"`) && strings.HasSuffix(name, `"`) {
			name = strings.ReplaceAll(name[1:len(name)-1], `""`, `"`)
		} else {
			name = strings.ToLower(name)
		}
		tokens = append(tokens, name)
	}
	return append(tokens, nestedTokens...), nil
}

func sessionStorageLiteralTokens(literal string) []string {
	var nested string
	switch {
	case len(literal) >= 2 && literal[0] == '\'' && literal[len(literal)-1] == '\'':
		nested = strings.ReplaceAll(literal[1:len(literal)-1], "''", "'")
	case strings.HasPrefix(literal, "$"):
		if closing := strings.IndexByte(literal[1:], '$'); closing >= 0 {
			tag := literal[:closing+2]
			if len(literal) >= len(tag)*2 && strings.HasSuffix(literal, tag) {
				nested = literal[len(tag) : len(literal)-len(tag)]
			}
		}
	}
	words := strings.Fields(strings.ToLower(nested))
	if len(words) == 0 {
		return nil
	}
	switch words[0] {
	case "select", "insert", "update", "delete", "with", "truncate", "table", "lock", "alter", "drop", "create", "begin", "declare":
		if tokens, err := sessionStorageTokens(nested); err == nil {
			return tokens
		}
		return strings.FieldsFunc(strings.ToLower(nested), func(r rune) bool {
			return r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r)
		})
	}
	return nil
}

func sessionStorageRelationToken(tokens []string, index int) bool {
	if index >= 2 && tokens[index-1] == "." {
		index -= 2
	}
	if index == 0 {
		return false
	}
	switch tokens[index-1] {
	case "from", "join", "into", "update", "table", "truncate", "only", ",":
		return true
	}
	return false
}
