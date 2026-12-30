package store

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// projectRule is one text of the policies that ask for the reader's projects or repositories, the policies that hold it,
// the columns that it names, and those of them that no table of these policies leaves null.
type projectRule struct {
	installed string
	policies  []string
	columns   []RowSecurityColumn
	required  []string
	plain     string
}

// table is the table of the rule's first policy.
func (r projectRule) table() string {
	name, _, _ := strings.Cut(r.policies[0], " ")
	return name
}

// admitsRowsFor is whether the rule can admit a row for viewer. The shared catalogue's rule is for limited members alone,
// and a rule that names no project is for full members alone.
func (r projectRule) admitsRowsFor(viewer Viewer) bool {
	switch {
	case strings.Contains(r.installed, "dispatch_shared_catalogue("):
		return !viewer.Open && viewer.Person != ""
	case !strings.Contains(r.installed, "dispatch_viewer_projects("):
		return viewer.Open
	}
	return true
}

// installedRules reads every installed rule of the request role that asks one of functions, a regular expression.
func installedRules(t *testing.T, database *Store, functions string) []projectRule {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select installed, array_agg(tablename || ' ' || policyname order by tablename, policyname)
		from (select tablename::text, policyname::text, rule as installed from pg_policies cross join lateral (values (qual), (with_check)) held(rule)
			where schemaname = 'public' and roles = array['dispatch_app']::name[] and rule ~ $1
			group by tablename, policyname, rule) held
		group by installed order by min(tablename)`, functions)
	if err != nil {
		t.Fatal(err)
	}
	rules, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (projectRule, error) {
		var rule projectRule
		return rule, row.Scan(&rule.installed, &rule.policies)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) == 0 {
		t.Fatalf("no policy asks %s", functions)
	}
	for index := range rules {
		rule := &rules[index]
		table, name, _ := strings.Cut(rule.policies[0], " ")
		named, err := database.Pool.Query(t.Context(), `select a.attname::text, format_type(a.atttypid, null) from pg_policy p
			join pg_depend d on d.classid = 'pg_policy'::regclass and d.objid = p.oid and d.refclassid = 'pg_class'::regclass and d.refobjid = p.polrelid
			join pg_attribute a on a.attrelid = p.polrelid and a.attnum = d.refobjsubid and a.attnum > 0
			where p.polrelid = ('public.' || $1::text)::regclass and p.polname::text = $2::text
			group by a.attnum, a.attname, a.atttypid order by a.attnum`, table, name)
		if err != nil {
			t.Fatal(err)
		}
		if rule.columns, err = pgx.CollectRows(named, pgx.RowToStructByPos[RowSecurityColumn]); err != nil {
			t.Fatal(err)
		}
		if err := database.Pool.QueryRow(t.Context(), `select array(select a.attname::text from unnest($1::text[]) policy
			join pg_attribute a on a.attrelid = ('public.' || split_part(policy, ' ', 1))::regclass and a.attnotnull
			group by a.attname having count(*) = cardinality($1))`, rule.policies).Scan(&rule.required); err != nil {
			t.Fatal(err)
		}
	}
	return rules
}

// linkReadsPolicy compares no column of its row with the reader's projects. It reads the head of the row's pull request, so
// the policy of the heads decides.
const linkReadsPolicy = "pull_request_link_reads " + RowSecurityPolicyName

// projectRulesOf reads every installed rule of the request role that compares a row with the reader's projects, and
// writes each beside itself with the plain comparison: one array, and no word of what is public.
func projectRulesOf(t *testing.T, database *Store) []projectRule {
	t.Helper()
	rules := slices.DeleteFunc(installedRules(t, database, "dispatch_viewer_projects"), func(rule projectRule) bool {
		return slices.Equal(rule.policies, []string{linkReadsPolicy})
	})
	for index := range rules {
		rule := &rules[index]
		table, name, _ := strings.Cut(rule.policies[0], " ")
		metadata, err := RowSecurityMetadataFor(RowSecurityClasses, table)
		if err != nil {
			t.Fatal(err)
		}
		at := slices.IndexFunc(metadata.Policies, func(policy RowSecurityPolicy) bool { return policy.Name == name })
		if at < 0 {
			t.Fatalf("the registry holds no policy %s of %s", name, table)
		}
		viewer := requestRowViewer
		if name == SharedCatalogueTargetPolicyName {
			viewer = sharedCatalogueViewer
		}
		rule.plain = plainRule(t, metadata.Policies[at].Using, metadata.Columns, viewer)
	}
	return rules
}

func ruleOf(t *testing.T, rules []projectRule, policy string) projectRule {
	t.Helper()
	at := slices.IndexFunc(rules, func(rule projectRule) bool { return slices.Contains(rule.policies, policy) })
	if at < 0 {
		t.Fatalf("no rule is the policy %s", policy)
	}
	return rules[at]
}

func plainRule(t *testing.T, rule string, columns []RowSecurityColumn, viewer RowSecurityViewer) string {
	t.Helper()
	const list = "(select public.dispatch_viewer_projects())::text[]"
	plain := strings.ReplaceAll(rule, viewer.AllPublic+" or project_key in (select unnest("+viewer.Projects+"))", "project_key = any("+list+")")
	for _, column := range columns {
		name := pgx.Identifier{column.Name}.Sanitize()
		plain = strings.ReplaceAll(plain, viewer.seesProject(name), name+" = any("+list+")")
		plain = strings.ReplaceAll(plain, viewer.seesProjects(name), name+" <@ "+list)
	}
	// A row with unfinished keys is judged alike in both forms.
	compared := strings.ReplaceAll(plain, ReadsUnfinished("public.dispatch_viewer_open()", "public.dispatch_viewer_projects()"), "")
	if plain == rule || strings.Contains(compared, "dispatch_privacy_active") || strings.Contains(compared, "unnest(") {
		t.Fatalf("the rule is not made of the known comparisons:\n%s\nis left as\n%s", rule, plain)
	}
	return plain
}

func namesAProject(column RowSecurityColumn) bool {
	return column.Type == "text" && (strings.HasSuffix(column.Name, "project_key") || slices.Contains([]string{"key", "project", "subject_project"}, column.Name))
}

const (
	// formRun is a run of project SEEN, which the rule of a post reads.
	formRun = "0a000000-0000-4000-8000-000000000001"
	// severalProjects is a refusal whose words name both projects.
	severalProjects = "org/several, the repository GitHub names run 1 by, is the default repository of the projects SEEN, OTHER: name one"
)

// protectionValues are the values of one column that a rule names, as SQL literals. SEEN and OTHER are projects, and GONE
// and the two markers are names that no project has. OTHER alone names the repository org/closed, and both projects name
// org/named. The shared catalogue holds the kind of lens "shared". A column that is not listed fails the test.
func protectionValues(t *testing.T, column RowSecurityColumn) []string {
	t.Helper()
	switch {
	case column.Type == "boolean":
		return []string{"null", "true", "false"}
	case column.Type == "text[]" && strings.HasSuffix(column.Name, "parties"):
		return []string{"null", "'{}'", "'{person:reader}'", "'{person:writer}'"}
	case column.Type == "text[]" && strings.HasSuffix(column.Name, "project_keys"):
		return []string{"null", "'{}'", "'{SEEN}'", "'{OTHER}'", "'{SEEN,OTHER}'", "'{NULL}'", "'{SEEN,NULL}'", "'{*}'", "'{SEEN,*}'", "'{!}'", "'{SEEN,!}'", "'{GONE}'", "'{SEEN,GONE}'"}
	case column.Name == "owner" || column.Name == "owner_key":
		return []string{"null", "'person:writer'"}
	case column.Name == "maker_key":
		return []string{"null", "'person:reader'", "'person:writer'", "'session:reader-session'", "'deployment'"}
	case column.Name == "target_project_key":
		return []string{"null", "''", "'SEEN'", "'OTHER'", "'*'", "'!'", "'GONE'"}
	case namesAProject(column):
		return []string{"null", "'SEEN'", "'OTHER'", "'GONE'"}
	case column.Name == "name":
		return []string{"'item'", "'step'"}
	case column.Name == "request_id":
		return []string{"'" + formRun + "'", "'0a000000-0000-4000-8000-0000000000ff'"}
	case column.Name == "to_kind":
		return []string{"'lens_kind'", "'issue'"}
	case column.Name == "to_id":
		return []string{"'shared'", "'unshared'"}
	case column.Name == "repo":
		return []string{"null", "'org/closed'", "'org/named'", "'org/open'"}
	case column.Name == "number":
		return []string{"'1'"}
	case column.Name == "type":
		return []string{"'deploy.written'", "'issue.updated'"}
	case column.Name == "payload":
		return []string{`'{"repo": "org/closed"}'`, `'{"repo": "org/named"}'`}
	case column.Name == "reason":
		return []string{"null", "'other words'", "'" + severalProjects + "'"}
	}
	t.Fatalf("no values for the protection column %s %s", column.Name, column.Type)
	return nil
}

// protectedRows is a row for each combination of the values that the columns of a rule can hold, and whether a row holds
// only projects that exist.
func protectedRows(t *testing.T, rule projectRule) (rows, known string) {
	t.Helper()
	var values, unknown []string
	for index, column := range rule.columns {
		var literals []string
		for _, literal := range protectionValues(t, column) {
			if literal != "null" || !slices.Contains(rule.required, column.Name) {
				literals = append(literals, "("+literal+"::"+column.Type+")")
			}
		}
		name := pgx.Identifier{column.Name}.Sanitize()
		values = append(values, fmt.Sprintf("(values %s) held%d(%s)", strings.Join(literals, ", "), index, name))
		switch {
		case strings.HasSuffix(column.Name, "project_keys"):
			unknown = append(unknown, "coalesce("+name+" && '{GONE,*,!}' or array_position("+name+", null) is not null, false)")
		case namesAProject(column):
			unknown = append(unknown, "coalesce("+name+" in ('GONE', '*', '!'), false)")
		}
	}
	return "select * from " + strings.Join(values, " cross join "), "not (" + strings.Join(unknown, " or ") + ")"
}

type ruleReading struct {
	Rows, Admitted                           int
	Gained, Lost, UnknownGained, UnknownLost int
	Example                                  *string
}

// readRuleBesidePlain names the rows as table, because PostgreSQL writes a column inside a subquery of an installed rule
// with the name of its table.
func readRuleBesidePlain(ctx context.Context, tx pgx.Tx, table, rows, known, rule, plain string) (reading ruleReading, err error) {
	err = tx.QueryRow(ctx, `with held as materialized (`+rows+`), judged as (
			select `+table+` as held, `+known+` as known, coalesce((`+rule+`), false) as admits, coalesce((`+plain+`), false) as plain from held as `+table+`)
		select count(*), count(*) filter (where plain),
			count(*) filter (where admits and not plain and known), count(*) filter (where plain and not admits and known),
			count(*) filter (where admits and not plain and not known), count(*) filter (where plain and not admits and not known),
			(array_agg(held::text) filter (where admits <> plain))[1]
		from judged`).Scan(&reading.Rows, &reading.Admitted, &reading.Gained, &reading.Lost, &reading.UnknownGained, &reading.UnknownLost, &reading.Example)
	return reading, err
}

type formReader struct {
	name     string
	changes  []string
	settings *Viewer
	// everythingPublic is whether the reader is a full member while no project is private.
	everythingPublic bool
}

func formReaders() []formReader {
	const (
		private  = `update projects set visibility = 'private' where key = 'OTHER'`
		prepared = `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ('OTHER', 1, 'preparing', 'alice@example.com', now())`
		noAnswer = `create or replace function public.dispatch_privacy_active() returns boolean language sql stable security definer as $$ select null::boolean $$`
	)
	full := &Viewer{Person: "reader", Sees: []string{"SEEN"}, Open: true}
	limited := &Viewer{Person: "reader", Sees: []string{"SEEN"}}
	return []formReader{
		{"a full member with everything public", nil, &Viewer{Person: "reader", Sees: []string{"SEEN", "OTHER"}, Open: true}, true},
		{"a full member whose grants are older than a project", nil, full, true},
		{"a full member while a project is being prepared", []string{prepared}, full, false},
		{"a full member outside a private project", []string{private}, full, false},
		{"a full member of the private project", []string{private}, &Viewer{Person: "reader", Sees: []string{"SEEN", "OTHER"}, Open: true}, false},
		{"a full member where nothing says what is private", []string{noAnswer}, full, false},
		{"a limited member with everything public", nil, limited, false},
		{"a limited member outside a private project", []string{private}, limited, false},
		{"a limited member with no project", nil, &Viewer{Person: "reader"}, false},
		{"a session with no person", nil, &Viewer{Session: "reader-session", Sees: []string{"SEEN"}}, false},
		{"no reader", nil, nil, false},
	}
}

func asFormReader(t *testing.T, database *Store, reader formReader, read func(tx pgx.Tx)) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	for _, statement := range append(slices.Clone(reader.changes), "set local role "+RequestRole) {
		if _, err := tx.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if reader.settings != nil {
		if err := SetViewer(t.Context(), tx, *reader.settings); err != nil {
			t.Fatal(err)
		}
	}
	read(tx)
}

func openPolicyFormStore(t *testing.T) *Store {
	t.Helper()
	database := openTestStore(t)
	changeRow(t, database, `insert into projects (key, name, default_assignee, default_repo) values
		('SEEN', 'Seen', 'alice@example.com', 'org/named'), ('OTHER', 'Other', 'alice@example.com', 'org/closed')`)
	changeRow(t, database, `insert into spec_sources (project_key, repo, branch, created_by) values ('OTHER', 'org/named', 'main', '{"kind":"user","id":"writer"}')`)
	changeRow(t, database, `insert into going_requests (id, author, project, words, ends_at) values ($1, '{"kind":"user","id":"writer"}', 'SEEN', 'words', now())`, formRun)
	changeRow(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('lens_kind', 'shared', 'lens_kind', 'project', 'live', now(), '{"kind":"system","id":"lens-catalogue"}', 0)`)
	changeRow(t, database, `set session_replication_role = replica;
		insert into pull_request_heads (repo, number, head_sha, head_ref, state, target_project_keys, target_owner_required, target_parties, source_rule_required, words_unread)
			values ('org/open', 1, 'head', 'work', 'open', '{SEEN}', false, '{}', false, false);
		reset session_replication_role`)
	return database
}

// TestEveryPolicyAdmitsTheRowsOfThePlainComparison holds every installed policy that asks for the reader's projects
// beside the same rule with one array to compare with. A policy may differ for a full member while everything is public
// alone, and only by admitting a row with an unknown project: a name that no project has, or a null in a list.
func TestEveryPolicyAdmitsTheRowsOfThePlainComparison(t *testing.T) {
	t.Parallel()
	database := openPolicyFormStore(t)
	rules := projectRulesOf(t, database)
	policies := 0
	for _, rule := range rules {
		policies += len(rule.policies)
	}
	t.Logf("%d policies hold %d different rules", policies, len(rules))
	for _, reader := range formReaders() {
		t.Run(reader.name, func(t *testing.T) {
			asFormReader(t, database, reader, func(tx pgx.Tx) {
				for _, rule := range rules {
					rows, known := protectedRows(t, rule)
					reading, err := readRuleBesidePlain(t.Context(), tx, rule.table(), rows, known, rule.installed, rule.plain)
					if err != nil {
						t.Fatalf("%v: %v", rule.policies, err)
					}
					if reading.Gained+reading.Lost+reading.UnknownLost != 0 || !reader.everythingPublic && reading.UnknownGained != 0 {
						t.Errorf("%v: beside the plain comparison %+v, such as %s", rule.policies, reading, stringOf(reading.Example))
					}
					if reader.settings == nil {
						continue
					}
					admits := rule.admitsRowsFor(*reader.settings)
					if reader.everythingPublic && admits && reading.UnknownGained == 0 {
						t.Errorf("%v admits no row with an unknown project, so the rule was not reached: %+v", rule.policies, reading)
					}
					if !admits && reading.Admitted != 0 {
						t.Errorf("%v admits %d rows for a reader whom it is not for", rule.policies, reading.Admitted)
					}
					if admits && len(reader.settings.Sees) != 0 && (reading.Admitted == 0 || reading.Admitted == reading.Rows) {
						t.Errorf("%v: the plain comparison admits %d of %d rows, so the rows tell nothing", rule.policies, reading.Admitted, reading.Rows)
					}
				}
			})
		})
	}
}

func stringOf(text *string) string {
	if text == nil {
		return "no row"
	}
	return *text
}

// TestThePlainComparisonFindsAWrongForm changes one part of the form at a time, and each change shows as rows that the
// plain comparison does not admit.
func TestThePlainComparisonFindsAWrongForm(t *testing.T) {
	t.Parallel()
	database := openPolicyFormStore(t)
	metadata, err := RowSecurityMetadataFor(RowSecurityClasses, "events")
	if err != nil {
		t.Fatal(err)
	}
	rule := metadata.Policies[0].Using
	events := ruleOf(t, projectRulesOf(t, database), "events "+RowSecurityPolicyName)
	plain := events.plain
	rows, known := protectedRows(t, events)
	readers := map[string]formReader{}
	for _, reader := range formReaders() {
		readers[reader.name] = reader
	}
	for _, control := range []struct{ name, old, new, reader string }{
		{"the arm without what is private", " and not coalesce(public.dispatch_privacy_active(), true)", "", "a full member outside a private project"},
		{"the arm without its answer for no answer", "not coalesce(public.dispatch_privacy_active(), true)", "public.dispatch_privacy_active() is not true", "a full member where nothing says what is private"},
		{"the arm without the full member", "public.dispatch_viewer_open() and not coalesce", "not coalesce", "a limited member with everything public"},
		{"the lookup without the null", ` and array_position("target_project_keys", null) is null`, "", "a full member outside a private project"},
	} {
		t.Run(control.name, func(t *testing.T) {
			wrong := strings.ReplaceAll(rule, control.old, control.new)
			if wrong == rule {
				t.Fatalf("the rule does not hold %q:\n%s", control.old, rule)
			}
			asFormReader(t, database, readers[control.reader], func(tx pgx.Tx) {
				for name, tried := range map[string]string{"the rule": rule, "the control": wrong} {
					reading, err := readRuleBesidePlain(t.Context(), tx, "events", rows, known, tried, plain)
					if err != nil {
						t.Fatalf("%s: %v", name, err)
					}
					if gained := reading.Gained + reading.UnknownGained; (gained != 0) != (tried == wrong) {
						t.Errorf("%s gains %d rows for %s, want some: %t", name, gained, control.reader, tried == wrong)
					}
				}
			})
		})
	}
}

// askedFunctions are the functions that a rule may ask. A rule that asks another one fails
// TestEveryPolicyAsksForItsReaderOnceAStatement, which would not count its calls.
var askedFunctions = []string{
	"dispatch_privacy_active", "dispatch_projects_cover_all", "dispatch_search_sees_every_project", "dispatch_shared_catalogue",
	viewerClosedRepositories, viewerHiddenNamedRepositories, "dispatch_viewer_open", "dispatch_viewer_parties",
	"dispatch_viewer_person", "dispatch_viewer_projects", "dispatch_viewer_session",
}

var askedCall = regexp.MustCompile(`\b(dispatch_\w+)\(`)

// askedByFew is whether a rule that names the function asks it for a reader. Every other function serves every reader.
var askedByFew = map[string]func(Viewer) bool{
	"dispatch_shared_catalogue":   func(reader Viewer) bool { return !reader.Open },
	viewerClosedRepositories:      func(reader Viewer) bool { return reader.Open },
	viewerHiddenNamedRepositories: func(reader Viewer) bool { return reader.Open },
}

// countAsked renders the change by which each of askedFunctions counts its calls in a sequence and then answers as
// before, and reads the body of each. The function keeps its identity, so the calls of an installed policy count too.
func countAsked(t *testing.T, database *Store) (change string, bodies map[string]string) {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select proname::text, prosrc,
			replace(pg_get_functiondef(oid), 'public.' || proname || '(', 'public.uncounted_' || proname || '('),
			format('create sequence public.asked_%1$s;
				create or replace function public.%1$s(%2$s) returns %3$s language plpgsql stable security definer as $asked$
				begin
					perform nextval(''public.asked_%1$s'');
					return public.uncounted_%1$s(%4$s);
				end $asked$', proname, pg_get_function_arguments(oid), prorettype::regtype, array_to_string(proargnames, ', '))
		from pg_proc where pronamespace = 'public'::regnamespace and proname::text = any($1) order by proname`, askedFunctions)
	if err != nil {
		t.Fatal(err)
	}
	bodies = map[string]string{}
	var statements []string
	var name, body, original, counting string
	if _, err := pgx.ForEachRow(rows, []any{&name, &body, &original, &counting}, func() error {
		bodies[name] = body
		statements = append(statements, original, counting)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != len(askedFunctions) {
		t.Fatalf("the database holds %d of the functions %v", len(bodies), askedFunctions)
	}
	return strings.Join(statements, ";\n"), bodies
}

// placesOf is how many places ask function in text and in the functions that text calls.
func placesOf(text, function string, bodies map[string]string) int {
	places := strings.Count(text, function+"(")
	for name, body := range bodies {
		if called := strings.Count(text, name+"("); called != 0 {
			places += called * placesOf(body, function, bodies)
		}
	}
	return places
}

// TestEveryPolicyAsksForItsReaderOnceAStatement counts what each rule asks while it judges thousands of rows: at most
// once for each place in its text and in the functions that it calls. The rule of a post reads the post's run, and that of
// linkReadsPolicy a head, so each asks what the rule of the other table asks too.
func TestEveryPolicyAsksForItsReaderOnceAStatement(t *testing.T) {
	t.Parallel()
	database := openPolicyFormStore(t)
	type judgedRule struct {
		projectRule
		rows  string
		least int
		// bare is the function that a control asks for each row.
		bare string
	}
	installed := installedRules(t, database, "dispatch_viewer_projects|"+viewerClosedRepositories)
	through := map[string]string{
		"going_request_posts":     ruleOf(t, installed, "going_requests "+RowSecurityPolicyName).installed,
		"pull_request_link_reads": ruleOf(t, installed, "pull_request_heads "+RowSecurityPolicyName).installed,
	}
	var rules []judgedRule
	for _, rule := range installed {
		for _, call := range askedCall.FindAllStringSubmatch(rule.installed, -1) {
			if !slices.Contains(askedFunctions, call[1]) {
				t.Errorf("%v asks %s, whose calls nothing counts", rule.policies, call[1])
			}
		}
		rows, _ := protectedRows(t, rule)
		rules = append(rules, judgedRule{projectRule: rule, rows: rows, least: 3000})
	}
	const projects = "dispatch_viewer_projects"
	rules = append(rules, judgedRule{least: 100, bare: projects, rows: "select 'SEEN'::text as project_key", projectRule: projectRule{
		installed: `"project_key" = any(public.` + projects + `())`, policies: []string{"control"},
	}})
	for _, control := range []struct{ policy, bare, row string }{
		{"block_refs " + SharedCatalogueTargetPolicyName, "dispatch_shared_catalogue", `{"to_kind": "lens_kind", "to_id": "shared", "project_key": "SEEN",
			"target_project_keys": ["SEEN"], "copied_owner_required": false, "copied_parties": []}`},
		{"deploys " + RowSecurityPolicyName, viewerClosedRepositories, `{"repo": "org/open", "target_project_keys": ["SEEN"], "target_owner_required": false,
			"target_parties": [], "source_rule_required": true, "words_unread": true}`},
		{"events " + RowSecurityPolicyName, viewerHiddenNamedRepositories, `{"type": "deploy.written", "payload": {"repo": "org/open"}, "subject_project": "SEEN",
			"target_project_keys": ["SEEN"], "target_owner_required": false, "target_parties": [], "source_rule_required": true, "words_unread": true}`},
	} {
		rule := ruleOf(t, installed, control.policy)
		bare := strings.ReplaceAll(rule.installed, "( SELECT "+control.bare+"() AS "+control.bare+")", control.bare+"()")
		if bare == rule.installed {
			t.Fatalf("%s asks %s in no subquery:\n%s", control.policy, control.bare, rule.installed)
		}
		rule.installed, rule.policies = bare, []string{control.policy + " with a bare " + control.bare}
		rules = append(rules, judgedRule{projectRule: rule, least: 100, bare: control.bare,
			rows: "select one.* from jsonb_populate_record(null::public." + rule.table() + ", '" + control.row + "') one"})
	}
	counted, bodies := countAsked(t, database)
	for _, reader := range formReaders() {
		if reader.name != "a full member with everything public" && reader.name != "a full member outside a private project" && reader.name != "a limited member outside a private project" {
			continue
		}
		reader.changes = append(slices.Clone(reader.changes), counted)
		t.Run(reader.name, func(t *testing.T) {
			for _, rule := range rules {
				asFormReader(t, database, reader, func(tx pgx.Tx) {
					places := rule.installed + through[rule.table()]
					var judged, admitted int
					if err := tx.QueryRow(t.Context(), fmt.Sprintf(`with kinds as materialized (%s), held as materialized (
							select kinds.* from kinds cross join generate_series(1, %d / (select count(*)::integer from kinds) + 1))
						select count(*), count(*) filter (where %s) from held as %s`, rule.rows, rule.least, rule.installed, rule.table())).Scan(&judged, &admitted); err != nil {
						t.Fatalf("%v: %v", rule.policies, err)
					}
					if _, err := tx.Exec(t.Context(), "reset role"); err != nil {
						t.Fatal(err)
					}
					asked := map[string]int{}
					again := false
					for _, function := range askedFunctions {
						var calls int
						if err := tx.QueryRow(t.Context(), `select case when is_called then last_value else 0 end from public.asked_`+function).Scan(&calls); err != nil {
							t.Fatal(err)
						}
						asked[function] = calls
						again = again || calls > placesOf(places, function, bodies)
						if few := askedByFew[function]; few != nil && few(*reader.settings) && calls == 0 && strings.Contains(rule.installed, function+"(") {
							t.Errorf("%v never asks %s, so its calls were not counted", rule.policies, function)
						}
					}
					few := askedByFew[rule.bare]
					asksAgain := rule.bare != "" && (few == nil || few(*reader.settings))
					if again != asksAgain || judged < rule.least || (admitted != 0) != rule.admitsRowsFor(*reader.settings) && rule.bare == "" {
						t.Errorf("%v judges %d rows, admits %d and asks %v, want again: %t", rule.policies, judged, admitted, asked, asksAgain)
					}
				})
			}
		})
	}
}

// TestEveryPolicyTakesTheProjectsFromASubquery: PostgreSQL calls a function that is the argument of unnest while it
// plans, once for each place that reads the table.
func TestEveryPolicyTakesTheProjectsFromASubquery(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const bare = `select tablename || ' ' || policyname from pg_policies where schemaname = 'public'
		and concat(qual, with_check) ~ 'unnest\((public\.)?dispatch_viewer_projects\(\)\)' order by 1`
	if got := readNames(t, database.Pool, bare); len(got) != 0 {
		t.Errorf("policies that hand unnest the bare function: %v", got)
	}
	changeRow(t, database, `create policy calls_while_planning on events using (project_key in (select unnest(public.dispatch_viewer_projects())))`)
	if got := readNames(t, database.Pool, bare); !slices.Contains(got, "events calls_while_planning") {
		t.Errorf("the catalogue read finds no policy with the bare function: %v", got)
	}
}

// TestNoPolicyReadsItsOwnRowInASubquery: the server copies the policies of a partitioned table onto its partitions, and
// PostgreSQL refuses the copy of a policy in which a subquery names a column of the table.
func TestNoPolicyReadsItsOwnRowInASubquery(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	read := func() []string {
		t.Helper()
		return readNames(t, database.Pool, `select c.relname || ' ' || p.polname from pg_policy p join pg_class c on c.oid = p.polrelid
			where c.relnamespace = 'public'::regnamespace and concat(p.polqual::text, p.polwithcheck::text) ~ ':varlevelsup [1-9]' order by 1`)
	}
	// A post asks for its run, a link read for the head of its pull request, and the insert of an opened hit for the search
	// that the hit names. No such table has a partition.
	unpartitioned := []string{"going_request_posts dispatch_row_security", linkReadsPolicy, "search_opened_hits dispatch_search_opened_hits_insert"}
	if got := read(); !slices.Equal(got, unpartitioned) {
		t.Errorf("policies that name a column of their own table in a subquery: %v, want %v", got, unpartitioned)
	}
	changeRow(t, database, `create policy reads_its_row on events using (exists (select from projects p where p.key = project_key))`)
	if got := read(); !slices.Contains(got, "events reads_its_row") {
		t.Errorf("the catalogue read finds no policy that reads its own row: %v", got)
	}
}

// TestOnlyARuleForRequestsAsksWhatIsPublic: every login can set dispatch.viewer_open for itself, so a rule or a function
// of another login that asks for it would open every row to that login.
func TestOnlyARuleForRequestsAsksWhatIsPublic(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	if got := readNames(t, database.Pool, `select tablename || ' ' || policyname from pg_policies where schemaname = 'public'
		and roles <> array['dispatch_app']::name[] and concat(qual, with_check) ~ 'dispatch_viewer_|dispatch_privacy_active' order by 1`); len(got) != 0 {
		t.Errorf("rules of other logins that ask for the reader of a request: %v", got)
	}
	const held = `select proname::text from pg_proc where pronamespace = 'public'::regnamespace
		and prosrc ~ 'dispatch_viewer_open\(\) and not coalesce\(public.dispatch_privacy_active' `
	if got := readNames(t, database.Pool, held+`order by 1`); len(got) == 0 {
		t.Error("no function holds the rule of a policy, so the next check finds nothing")
	}
	if got := readNames(t, database.Pool, held+`and has_function_privilege('dispatch_row_limited', oid, 'execute') order by 1`); len(got) != 0 {
		t.Errorf("functions with the open arm that a login without the request role may run: %v", got)
	}
	other := requestRowViewer
	other.Projects, other.AllPublic = "array(select key from public.projects where visibility = 'public')", ""
	for name := range RowSecurityClasses {
		if table := RowSecurityClasses[name]; table.Class == RowSecurityOpen || table.TargetOnly || len(table.CustomKeyColumns) != 0 && name != "search_records" && name != "search_opened_hits" {
			continue
		}
		rule, err := RowSecurityPredicate(RowSecurityClasses, name, "", other)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(rule, "dispatch_privacy_active") {
			t.Errorf("the rule of %s asks what is private though its reader names no such question: %s", name, rule)
		}
	}
}

// expectedShare is the part of a table's rows that PostgreSQL expects a read without a condition to give reader. The
// rules of the table's name stand on an empty copy of it for which PostgreSQL counts a hundred thousand rows, since it
// rounds the rows of a small table up to one.
func expectedShare(t *testing.T, database *Store, reader formReader, name string, rules []string) float64 {
	t.Helper()
	const counted = 100000
	table := pgx.Identifier{"pg_temp", name}.Sanitize()
	reader.changes = append(slices.Clone(reader.changes),
		"create temporary table "+pgx.Identifier{name}.Sanitize()+" (like public."+pgx.Identifier{name}.Sanitize()+")",
		`do $$ declare field record; begin
			for field in select attname from pg_attribute where attrelid = '`+table+`'::regclass and attnum > 0 and attnotnull loop
				execute format('alter table `+table+` alter column %I drop not null', field.attname);
			end loop; end $$`,
		"insert into "+table+" default values",
		fmt.Sprintf("update pg_class set relpages = 1, reltuples = %d where oid = '%s'::regclass", counted, table),
		"alter table "+table+" enable row level security",
		"grant select on "+table+" to "+RequestRole)
	for number, rule := range rules {
		reader.changes = append(reader.changes, fmt.Sprintf("create policy rule_%d on %s using (%s)", number, table, rule))
	}
	var plan []byte
	asFormReader(t, database, reader, func(tx pgx.Tx) {
		if err := tx.QueryRow(t.Context(), "explain (format json) select from "+table).Scan(&plan); err != nil {
			t.Fatalf("explain a read of %s: %v", name, err)
		}
	})
	var read []struct {
		Plan struct {
			Rows float64 `json:"Plan Rows"`
		}
	}
	if err := json.Unmarshal(plan, &read); err != nil || len(read) != 1 {
		t.Fatalf("read the plan of %s: %v\n%s", name, err, plan)
	}
	return read[0].Plan.Rows / counted
}

// TestPostgresExpectsAReaderToSeeRowsOfEveryTable: PostgreSQL does not know what a rule's functions answer, so it
// guesses. Where it guesses that hardly a row passes, it reads and sorts all rows of a project for its newest fifty.
func TestPostgresExpectsAReaderToSeeRowsOfEveryTable(t *testing.T) {
	t.Parallel()
	const least = 0.05
	database := openPolicyFormStore(t)
	reader := formReaders()[0]
	for _, rule := range projectRulesOf(t, database) {
		if share := expectedShare(t, database, reader, rule.table(), []string{rule.installed, notARequest}); share < least {
			t.Errorf("PostgreSQL expects %s to see %.2f%% of the rows under the rule of %v, want at least %.0f%%", reader.name, 100*share, rule.policies, 100*least)
		}
	}
	control, projects := RowSecurityClasses["messages"], requestRowViewer.Projects+"::text[]"
	contained := fmt.Sprintf("%q = any (%s) and %q <@ %s", control.KeyColumn(), projects, control.TargetColumn(), projects)
	if share := expectedShare(t, database, reader, "messages", []string{contained}); share >= least {
		t.Errorf("control: under a rule that only compares lists of projects PostgreSQL expects %.2f%% of the messages, so this test would miss it", 100*share)
	}
}
