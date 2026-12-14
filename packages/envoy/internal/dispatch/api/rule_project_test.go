package api

//ci:reads packages/envoy/**/*.go !**/*_test.go `packages/envoy/internal/dispatch/sourcetest/source.go#ScanModuleSources` parses the module's non-test Go sources for the row-project inventories

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	pg "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sourcetest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The baseline is an explicit migration set so a final role migration cannot hide feature DDL.
func openRuleProjectBase(t *testing.T) *store.Store {
	t.Helper()
	return storetest.OpenRuleProjectBase(t)
}

// policyFunctionKind is one kind of section 2's map of the functions a policy calls.
type policyFunctionKind string

const (
	kindSettings      policyFunctionKind = "settings and roles"
	kindViewerSet     policyFunctionKind = "this change's functions of the new policies, each read as (select ...) once for each scan"
	kindProjectRule   policyFunctionKind = "the project rule"
	kindParentProject policyFunctionKind = "a parent's project, which puts a table in the class"
	kindLookup        policyFunctionKind = "a lookup, which no policy calls"
	kindOtherRule     policyFunctionKind = "another rule, through which alone no table joins the class"
)

// lookupPrefix names the lookups of P2, dispatch_rule_project_of_<kind>.
const lookupPrefix = sourcetest.LookupPrefix

// policyFunctionKinds is section 2's map: every function a policy of the base or of the head calls,
// in exactly one kind. Two names the section's list leaves out are here with the kind of the
// function they stand beside: dispatch_viewer_project_keys, which P3 makes with the attributes of
// dispatch_viewer_projects and which priority_members' viewer_project reads (P17), and the two halves
// of dispatch_ref_visible that refs' gate calls (section 4, departure 8).
var policyFunctionKinds = map[string]policyFunctionKind{
	"dispatch_request_role":      kindSettings,
	"dispatch_viewer_open":       kindSettings,
	"dispatch_viewer_private":    kindSettings,
	"dispatch_viewer_sees":       kindSettings,
	"dispatch_viewer_person":     kindSettings,
	"dispatch_viewer_credential": kindSettings,

	"dispatch_viewer_projects":     kindViewerSet,
	"dispatch_viewer_has_a_party":  kindViewerSet,
	"dispatch_viewer_project_keys": kindViewerSet,

	"dispatch_sees_project": kindProjectRule,

	"dispatch_issue_visible":             kindParentProject,
	"dispatch_artifact_visible":          kindParentProject,
	"dispatch_artifact_row_visible":      kindParentProject,
	"dispatch_issue_or_document_visible": kindParentProject,
	"dispatch_ask_visible":               kindParentProject,
	"dispatch_comment_visible":           kindParentProject,
	"dispatch_message_id_visible":        kindParentProject,
	"dispatch_message_row_visible":       kindParentProject,
	"dispatch_check_result_visible":      kindParentProject,
	"dispatch_event_visible":             kindParentProject,
	"dispatch_event_row_visible":         kindParentProject,
	"dispatch_going_request_id_visible":  kindParentProject,
	"dispatch_embedding_visible":         kindParentProject,
	"dispatch_embedding_window_visible":  kindParentProject,
	"dispatch_node_visible":              kindParentProject,
	"dispatch_tuple_end_visible":         kindParentProject,
	"dispatch_ref_visible":               kindParentProject,
	"dispatch_ref_from_visible":          kindParentProject,
	"dispatch_ref_to_visible":            kindParentProject,
	"dispatch_workflow_node_visible":     kindParentProject,
	"dispatch_workflow_tuple_visible":    kindParentProject,
	"dispatch_priority_tuple_visible":    kindParentProject,
	"dispatch_issue_or_repo_visible":     kindParentProject,
	"dispatch_pull_request_visible":      kindParentProject,
	"dispatch_going_request_visible":     kindParentProject,
	"dispatch_result_missing_visible":    kindParentProject,

	"dispatch_repo_visible":                 kindOtherRule,
	"dispatch_session_visible":              kindOtherRule,
	"dispatch_broadcast_visible":            kindOtherRule,
	"dispatch_search_record_visible":        kindOtherRule,
	"dispatch_search_record_id_visible":     kindOtherRule,
	"dispatch_search_record_made_by_viewer": kindOtherRule,
	"dispatch_message_visible":              kindOtherRule,
	"dispatch_message_party_visible":        kindOtherRule,
	"dispatch_node_source_visible":          kindParentProject,
	"dispatch_party_visible":                kindOtherRule,
	"dispatch_session_content_visible":      kindOtherRule,
	"dispatch_event_session_visible":        kindOtherRule,
	"dispatch_uuid_of":                      kindOtherRule,
}

// policyFunctionKindOf is name's kind in section 2's map, and whether the map holds it.
func policyFunctionKindOf(name string) (policyFunctionKind, bool) {
	if strings.HasPrefix(name, lookupPrefix) {
		return kindLookup, true
	}
	kind, ok := policyFunctionKinds[name]
	return kind, ok
}

// leftOutOfTheClass are the tables of the base whose policy the class's rule would read and that hold
// no copy, each with its reason: a table whose policy admits a row by either of two sources (spec
// v59's R1), and the tables of the session rule (section 16).
var leftOutOfTheClass = map[string]struct {
	twoSources bool
	reason     string
}{
	"pull_request_link_reads": {true, "its policy admits a row by its repository or by the issue of its pull request's head, either of two sources, so a copy of the issue's project would show it to a viewer whom the repository admits: it holds no copy and keeps #6138's viewer (spec v59's R1; section 4, \"A table whose rule has two sources\")"},
	"session_token_projects":  {false, "the session rule, dispatch_session_visible, which section 2 maps as another rule, so it joins no class, as session_projects does (section 16)"},
	"session_projects":        {false, "the session rule, dispatch_session_visible, which section 2 maps as another rule (section 16)"},
}

// ownProjectColumnTables retain their base-owned project column. A node's separate copies hold
// only the additional message and result inputs that its current base rule reads elsewhere.
var ownProjectColumnTables = map[string]string{
	"graph_nodes":    "project_key remains the base-owned project for native node kinds; rule_project and check_rule_project hold only the externally read message/result conditions",
	"embeddings":     "its rule reads embeddings.project_key, a column of the base, as dispatch_embedding_visible reads it (spec v12's R1; departure 6: this change writes no label)",
	"going_requests": "the current base applies the project rule directly to its own nonempty project string and reads no parent; its children lock and copy that column",
}

// catalogPolicy is one policy of schema public: its table, name, command, whether it is permissive
// and to public, its USING and WITH CHECK as pg_get_expr prints them, and the functions it calls
// (pg_depend, classid pg_policy, refclassid pg_proc).
type catalogPolicy struct {
	table, name, command string
	permissive, toPublic bool
	using, check         string
	functions            []string
}

// catalogTrigger is one trigger of schema public that no constraint made: its table, name, function,
// type bits (pg_trigger.tgtype), whether it is enabled, its column list (tgattr), its definition, and
// its function's body (the SQL-standard body where it has one, else prosrc), language and security.
type catalogTrigger struct {
	table, name, function string
	kind                  int16
	enabled               bool
	columns               []string
	definition, source    string
	definer               bool
	language              string
}

func (t catalogTrigger) row() bool      { return t.kind&1 != 0 }
func (t catalogTrigger) before() bool   { return t.kind&2 != 0 }
func (t catalogTrigger) after() bool    { return t.kind&(2|64) == 0 }
func (t catalogTrigger) insert() bool   { return t.kind&4 != 0 }
func (t catalogTrigger) delete() bool   { return t.kind&8 != 0 }
func (t catalogTrigger) update() bool   { return t.kind&16 != 0 }
func (t catalogTrigger) truncate() bool { return t.kind&32 != 0 }
func (t catalogTrigger) key() string    { return t.table + "." + t.name }

// PostgreSQL allows both the name and the input ordinal to reference an argument.
type catalogFunction struct {
	name, identity, language, source string
	definer, sqlBody, returnsTrigger bool
	textArrayParameters              []string
}

// catalogColumn is one column of a table of schema public: its type, whether it is not null or has
// a default, and whether a foreign key holds it.
type catalogColumn struct {
	kind                        string
	notNull, defaulted, foreign bool
}

// catalogIndex is one index: whether it is unique, whether it is neither partial nor on an
// expression, and its key columns.
type catalogIndex struct {
	name          string
	unique, plain bool
	columns       []string
}

// tableColumn is a column of a table, as pg_depend names it.
type tableColumn struct{ table, column string }

func (c tableColumn) String() string { return c.table + "." + c.column }

// ruleProjectCatalog is what the inventories read of one database's catalog.
type ruleProjectCatalog struct {
	database  *store.Store
	policies  []catalogPolicy
	triggers  []catalogTrigger
	functions []catalogFunction
	columns   map[string]map[string]catalogColumn
	indexes   map[string][]catalogIndex
}

// readRuleProjectCatalog reads database's catalog for the inventories.
func readRuleProjectCatalog(t *testing.T, database *store.Store) *ruleProjectCatalog {
	t.Helper()
	ctx := context.Background()
	catalog := &ruleProjectCatalog{database: database, columns: map[string]map[string]catalogColumn{}, indexes: map[string][]catalogIndex{}}
	rows, err := database.Pool.Query(ctx, `
		select c.relname::text, p.polname::text, p.polcmd::text, p.polpermissive, p.polroles = '{0}'::oid[],
			coalesce(pg_get_expr(p.polqual, p.polrelid), ''), coalesce(pg_get_expr(p.polwithcheck, p.polrelid), ''),
			array(select distinct f.proname::text from pg_depend d join pg_proc f on f.oid = d.refobjid
				where d.classid = 'pg_policy'::regclass and d.objid = p.oid and d.refclassid = 'pg_proc'::regclass order by 1)
		from pg_policy p join pg_class c on c.oid = p.polrelid
		where c.relnamespace = 'public'::regnamespace
		order by 1, 2`)
	if err != nil {
		t.Fatalf("read the policies: %v", err)
	}
	catalog.policies, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (catalogPolicy, error) {
		var policy catalogPolicy
		err := row.Scan(&policy.table, &policy.name, &policy.command, &policy.permissive, &policy.toPublic, &policy.using, &policy.check, &policy.functions)
		return policy, err
	})
	if err != nil {
		t.Fatalf("read the policies: %v", err)
	}
	rows, err = database.Pool.Query(ctx, `
		select c.relname::text, t.tgname::text, p.proname::text, t.tgtype, t.tgenabled <> 'D',
			array(select a.attname::text from unnest(t.tgattr::int2[]) with ordinality n(attnum, place)
				join pg_attribute a on a.attrelid = t.tgrelid and a.attnum = n.attnum order by n.place),
			pg_get_triggerdef(t.oid), coalesce(pg_get_function_sqlbody(p.oid), p.prosrc), p.prosecdef, l.lanname::text
		from pg_trigger t
		join pg_class c on c.oid = t.tgrelid
		join pg_proc p on p.oid = t.tgfoid
		join pg_language l on l.oid = p.prolang
		where not t.tgisinternal and c.relnamespace = 'public'::regnamespace
		order by 1, 2`)
	if err != nil {
		t.Fatalf("read the triggers: %v", err)
	}
	catalog.triggers, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (catalogTrigger, error) {
		var trigger catalogTrigger
		err := row.Scan(&trigger.table, &trigger.name, &trigger.function, &trigger.kind, &trigger.enabled, &trigger.columns,
			&trigger.definition, &trigger.source, &trigger.definer, &trigger.language)
		return trigger, err
	})
	if err != nil {
		t.Fatalf("read the triggers: %v", err)
	}
	rows, err = database.Pool.Query(ctx, `
		select p.proname::text, pg_get_function_identity_arguments(p.oid), l.lanname::text,
			coalesce(pg_get_function_sqlbody(p.oid), p.prosrc), p.prosecdef, p.prosqlbody is not null,
			p.prorettype = 'trigger'::regtype,
			array(select reference
				from (
					select a.type, a.name, row_number() over (order by a.place) as input_place
					from unnest(coalesce(p.proallargtypes, p.proargtypes::oid[]),
						coalesce(p.proargnames, '{}'), coalesce(p.proargmodes, '{}'::"char"[]))
						with ordinality a(type, name, mode, place)
					where coalesce(a.mode, 'i') in ('i', 'b', 'v')
				) a cross join lateral unnest(array[a.name, '$' || a.input_place::text]) reference
				where a.type = 'text[]'::regtype and coalesce(reference, '') <> '')
		from pg_proc p join pg_language l on l.oid = p.prolang
		where p.pronamespace = 'public'::regnamespace
			and not exists (select from pg_depend d where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')
		order by 1, 2`)
	if err != nil {
		t.Fatalf("read the functions: %v", err)
	}
	catalog.functions, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (catalogFunction, error) {
		var function catalogFunction
		err := row.Scan(&function.name, &function.identity, &function.language, &function.source, &function.definer,
			&function.sqlBody, &function.returnsTrigger, &function.textArrayParameters)
		return function, err
	})
	if err != nil {
		t.Fatalf("read the functions: %v", err)
	}
	rows, err = database.Pool.Query(ctx, `
		select c.relname::text, a.attname::text, format_type(a.atttypid, a.atttypmod), a.attnotnull, a.atthasdef,
			exists (select from pg_constraint k where k.conrelid = c.oid and k.contype = 'f' and a.attnum = any(k.conkey))
		from pg_class c join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p')`)
	if err != nil {
		t.Fatalf("read the columns: %v", err)
	}
	for rows.Next() {
		var table, name string
		var column catalogColumn
		if err := rows.Scan(&table, &name, &column.kind, &column.notNull, &column.defaulted, &column.foreign); err != nil {
			rows.Close()
			t.Fatalf("read a column: %v", err)
		}
		if catalog.columns[table] == nil {
			catalog.columns[table] = map[string]catalogColumn{}
		}
		catalog.columns[table][name] = column
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the columns: %v", err)
	}
	rows, err = database.Pool.Query(ctx, `
		select c.relname::text, i.relname::text, x.indisunique, x.indpred is null and x.indexprs is null,
			array(select a.attname::text from unnest(x.indkey::int2[]) k(attnum) join pg_attribute a on a.attrelid = x.indrelid and a.attnum = k.attnum)
		from pg_index x join pg_class i on i.oid = x.indexrelid join pg_class c on c.oid = x.indrelid
		where c.relnamespace = 'public'::regnamespace`)
	if err != nil {
		t.Fatalf("read the indexes: %v", err)
	}
	for rows.Next() {
		var table string
		var index catalogIndex
		if err := rows.Scan(&table, &index.name, &index.unique, &index.plain, &index.columns); err != nil {
			rows.Close()
			t.Fatalf("read an index: %v", err)
		}
		catalog.indexes[table] = append(catalog.indexes[table], index)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the indexes: %v", err)
	}
	return catalog
}

// policiesOf is each policy of table.
func (c *ruleProjectCatalog) policiesOf(table string) []catalogPolicy {
	var policies []catalogPolicy
	for _, policy := range c.policies {
		if policy.table == table {
			policies = append(policies, policy)
		}
	}
	return policies
}

// function is the first function named name, and whether there is one.
func (c *ruleProjectCatalog) function(name string) (catalogFunction, bool) {
	for _, function := range c.functions {
		if function.name == name {
			return function, true
		}
	}
	return catalogFunction{}, false
}

// lookups is each lookup of P2 the catalog holds, by name.
func (c *ruleProjectCatalog) lookups() map[string]catalogFunction {
	lookups := map[string]catalogFunction{}
	for _, function := range c.functions {
		if strings.HasPrefix(function.name, lookupPrefix) {
			lookups[function.name] = function
		}
	}
	return lookups
}

// ruleProjectInventory is the two catalogs the inventories compare and the class of R1 read from
// the base's.
type ruleProjectInventory struct {
	base, head *ruleProjectCatalog
	// class is each table of the base whose policy calls a function of the kind "a parent's
	// project", sorted, the tables of leftOutOfTheClass among them where they are such tables.
	class []string
	// parents is, for each table of the class, the functions of that kind its policies call.
	parents map[string][]string
	// twoSources is each table of the base whose policy admits a row by either of two sources.
	twoSources map[string]bool
	// newTriggers is each trigger the head holds and the base does not, by table and name.
	newTriggers []catalogTrigger
	// baseFunctions is the name of each function of the base.
	baseFunctions map[string]bool
}

// openRuleProjectInventory opens the base and the head and reads both catalogs.
func openRuleProjectInventory(t *testing.T) *ruleProjectInventory {
	t.Helper()
	inventory := &ruleProjectInventory{
		base:          readRuleProjectCatalog(t, openRuleProjectBase(t)),
		head:          readRuleProjectCatalog(t, storetest.Open(t)),
		parents:       map[string][]string{},
		twoSources:    map[string]bool{},
		baseFunctions: map[string]bool{},
	}
	for _, policy := range inventory.base.policies {
		for _, function := range policy.functions {
			if kind, _ := policyFunctionKindOf(function); kind == kindParentProject && !slices.Contains(inventory.parents[policy.table], function) {
				inventory.parents[policy.table] = append(inventory.parents[policy.table], function)
			}
		}
		if sourcesOf(policy.using) >= 2 {
			inventory.twoSources[policy.table] = true
		}
	}
	inventory.class = slices.Sorted(maps.Keys(inventory.parents))
	held := map[string]bool{}
	for _, trigger := range inventory.base.triggers {
		held[trigger.key()] = true
	}
	for _, trigger := range inventory.head.triggers {
		if !held[trigger.key()] {
			inventory.newTriggers = append(inventory.newTriggers, trigger)
		}
	}
	for _, function := range inventory.base.functions {
		inventory.baseFunctions[function.name] = true
	}
	return inventory
}

// calledFunction matches a function call in a policy's or a body's text, and captures its name.
var calledFunction = regexp.MustCompile(`(?i)\b(?:public\.)?([a-z_][a-z0-9_]*)\s*\(`)

// sourcesOf counts the disjuncts at the top of a policy expression that each call a rule of a row's
// source, a function of the kind "a parent's project" or "another rule": two or more is a policy
// that admits a row by either of two sources (spec v59's R1). The fast arms call settings alone, and
// a CASE that picks one source by the row's columns is one disjunct.
func sourcesOf(expression string) int {
	sources := 0
	for _, disjunct := range topLevelDisjuncts(expression) {
		for _, match := range calledFunction.FindAllStringSubmatch(disjunct, -1) {
			if kind, _ := policyFunctionKindOf(match[1]); kind == kindParentProject || kind == kindOtherRule {
				sources++
				break
			}
		}
	}
	return sources
}

// topLevelDisjuncts splits an expression as pg_get_expr prints it, which puts parentheses around
// every boolean operation, at each OR outside any parenthesis and any quoted text, after taking off
// the parentheses that hold the whole of it.
func topLevelDisjuncts(expression string) []string {
	expression = strings.TrimSpace(expression)
	for strings.HasPrefix(expression, "(") && closingParenthesis(expression, 0) == len(expression)-1 {
		expression = strings.TrimSpace(expression[1 : len(expression)-1])
	}
	var parts []string
	depth, start := 0, 0
	for index := 0; index < len(expression); index++ {
		switch expression[index] {
		case '\'', '"':
			index = closingQuote(expression, index)
		case '(':
			depth++
		case ')':
			depth--
		case ' ':
			if depth == 0 && strings.HasPrefix(expression[index:], " OR ") {
				parts = append(parts, expression[start:index])
				start = index + len(" OR ")
				index += len(" OR ") - 1
			}
		}
	}
	return append(parts, expression[start:])
}

// closingParenthesis is the index of the parenthesis that closes the one at open, outside quoted
// text, or -1.
func closingParenthesis(expression string, open int) int {
	depth := 0
	for index := open; index < len(expression); index++ {
		switch expression[index] {
		case '\'', '"':
			index = closingQuote(expression, index)
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return index
			}
		}
	}
	return -1
}

// copyColumnsFunction is the function section 7 reads the added columns of a table from.
const copyColumnsFunction = "dispatch_rule_project_columns"

// copyColumns is dispatch_rule_project_columns(table) at the head, and false where the head holds
// no such function.
func (i *ruleProjectInventory) copyColumns(t *testing.T, table string) ([]string, bool) {
	t.Helper()
	if _, ok := i.head.function(copyColumnsFunction); !ok {
		return nil, false
	}
	var columns []string
	if err := i.head.database.Pool.QueryRow(context.Background(), `select coalesce(public.dispatch_rule_project_columns($1), '{}')`, table).Scan(&columns); err != nil {
		t.Fatalf("read %s(%q): %v", copyColumnsFunction, table, err)
	}
	return columns, true
}

// requireCopyColumnsFunction fails t where the head holds no dispatch_rule_project_columns.
func (i *ruleProjectInventory) requireCopyColumnsFunction(t *testing.T) bool {
	t.Helper()
	if _, ok := i.head.function(copyColumnsFunction); !ok {
		t.Errorf("the head holds no function %s(table_name text) returns text[], the one place section 7 reads each table's added columns from, so no table of the class lists a copy", copyColumnsFunction)
		return false
	}
	return true
}

// childTriggerLookups is, where trigger is a P4 trigger, the lookups its function calls: an enabled
// BEFORE INSERT OR UPDATE row trigger whose function, plpgsql and a security definer, calls a lookup
// in a statement PostgreSQL's lexer reads (a lookup a comment or a string constant names is no call).
// Any other trigger, a source's AFTER cascade among them, answers none.
func childTriggerLookups(trigger catalogTrigger) []string {
	if !trigger.enabled || !trigger.row() || !trigger.before() || !trigger.insert() || !trigger.update() ||
		!trigger.definer || trigger.language != "plpgsql" {
		return nil
	}
	statements, err := sqlStatementsOf(trigger.source)
	if err != nil {
		return nil
	}
	var lookups []string
	for _, statement := range statements {
		for _, name := range statement.calledWithPrefix(lookupPrefix) {
			if !slices.Contains(lookups, name) {
				lookups = append(lookups, name)
			}
		}
	}
	return lookups
}

// childTriggers is each P4 trigger of table at the head over copies (childTriggerLookups) whose
// column list is empty or holds every copy (P4).
func (i *ruleProjectInventory) childTriggers(table string, copies []string) []string {
	var names []string
	for _, trigger := range i.newTriggers {
		if trigger.table != table || len(childTriggerLookups(trigger)) == 0 {
			continue
		}
		if len(trigger.columns) > 0 && slices.ContainsFunc(copies, func(column string) bool { return !slices.Contains(trigger.columns, column) }) {
			continue
		}
		names = append(names, trigger.name)
	}
	return names
}

// Static source guards are registered by rule_project_source_test.go outside the race build,
// as the existing AST guards are. Catalog inventories remain available in both builds.
var ruleProjectSourceInventories = map[string]func(*testing.T, *ruleProjectInventory){}

// TestEachRowHoldsTheProjectItsRuleReads (c-row-project): each row of a table of R1's class holds,
// in the columns this change adds, the project its rule reads. This file holds its inventories of
// the catalog and of the module's SQL (plan section 11, T1), written before any migration of the
// change, which fail until T2 to T5 build what they read; its drives and the fill's rows are T6's.
func TestEachRowHoldsTheProjectItsRuleReads(t *testing.T) {
	t.Parallel()
	inventory := openRuleProjectInventory(t)
	testRuleProjectGoWriters(t)
	t.Run("conditional_source_facts", testCopiedSourceFacts)
	t.Run("conditional_source_ownership_lifetime", testCopiedSourceLifetime)
	t.Run("every_table_holds_a_row_with_and_without_a_project", func(t *testing.T) {
		corpus := newRuleProjectCorpus(t)
		database := corpus.database(t)
		for _, result := range ruleProjectProducerResults(t, database) {
			var copies []string
			if err := database.Pool.QueryRow(t.Context(), `select dispatch_rule_project_columns($1)`, result.Table).Scan(&copies); err != nil {
				t.Fatal(err)
			}
			t.Logf("%s: producer=%s copies=%v projects=%v project_free=%d reason=%s", result.Table, result.Producer, copies, result.Rows, result.ProjectFreeRows, result.ProjectFreeReason)
		}
	})
	t.Run("every_table_of_the_class_holds_its_copy", func(t *testing.T) {
		t.Parallel()
		everyTableOfTheClassHoldsItsCopy(t, inventory)
	})
	t.Run("every_policy_function_is_mapped", func(t *testing.T) {
		t.Parallel()
		everyPolicyFunctionIsMapped(t, inventory)
	})
	t.Run("every_column_a_lookup_reads_has_its_trigger", func(t *testing.T) {
		t.Parallel()
		everyColumnALookupReadsHasItsTrigger(t, inventory)
	})
	t.Run("every_lookup_is_called_only_by_its_writers", func(t *testing.T) {
		t.Parallel()
		everyLookupIsCalledOnlyByItsWriters(t, inventory)
	})
	t.Run("every_changeable_key_has_a_unique_index", func(t *testing.T) {
		t.Parallel()
		everyChangeableKeyHasAUniqueIndex(t, inventory)
	})
	t.Run("the_added_columns_are_the_listed_columns", func(t *testing.T) {
		t.Parallel()
		theAddedColumnsAreTheListedColumns(t, inventory)
	})
	t.Run("every_marker_read_has_its_writer", func(t *testing.T) {
		t.Parallel()
		everyMarkerReadHasItsWriter(t, inventory)
	})
	t.Run("nothing_of_ours_waits_while_writing_is_off", func(t *testing.T) {
		t.Parallel()
		nothingOfOursWaitsWhileWritingIsOff(t, inventory)
	})
	t.Run("an_off_writer_blocks_no_arrival", func(t *testing.T) {
		t.Parallel()
		anOffWriterBlocksNoArrival(t)
	})
	t.Run("every_copy_reader_has_its_base_branch", func(t *testing.T) {
		t.Parallel()
		everyCopyReaderHasItsBaseBranch(t, inventory)
	})
	t.Run("only_the_arrivals_turn_the_copies_off", func(t *testing.T) {
		t.Parallel()
		onlyTheArrivalsTurnTheCopiesOff(t, inventory)
	})
	for _, name := range slices.Sorted(maps.Keys(ruleProjectSourceInventories)) {
		t.Run(name, func(t *testing.T) { ruleProjectSourceInventories[name](t, inventory) })
	}
}

// everyTableOfTheClassHoldsItsCopy (section 1, section 12's first row): each table of the class, read
// from the base's catalog, holds at the head the copies dispatch_rule_project_columns lists for it,
// each a nullable text column with no default and no foreign key (P1), and its P4 trigger, or is a
// table whose rule reads a column of the base as its own project (ownProjectColumnTables), which
// holds neither; and each holds #6138's viewer beside its two new policies, the restrictive
// viewer_project_gate and the permissive viewer_project, each for all commands and to public (P7).
// The tables leftOutOfTheClass names hold no copy, and a table whose policy admits a row by either of
// two sources fails until that list names it.
func everyTableOfTheClassHoldsItsCopy(t *testing.T, inventory *ruleProjectInventory) {
	if len(inventory.class) == 0 {
		t.Fatal("no policy of the base calls a function of the kind \"a parent's project\", so the class of R1 read from the catalog is empty and this test compares nothing")
	}
	for _, table := range slices.Sorted(maps.Keys(leftOutOfTheClass)) {
		left := leftOutOfTheClass[table]
		if len(inventory.base.policiesOf(table)) == 0 {
			t.Errorf("%s, which this test leaves out of the class (%s), holds no policy at the base", table, left.reason)
			continue
		}
		_, byFunction := inventory.parents[table]
		switch {
		case left.twoSources && !inventory.twoSources[table]:
			t.Errorf("%s is left out of the class as a table whose policy admits a row by either of two sources (%s), and its policy at the base admits it by one", table, left.reason)
		case !left.twoSources && byFunction:
			t.Errorf("%s is left out of the class by the session rule (%s), and its policy at the base calls %s", table, left.reason, strings.Join(inventory.parents[table], ", "))
		}
		added := slices.DeleteFunc(slices.Collect(maps.Keys(inventory.head.columns[table])), func(column string) bool {
			_, atTheBase := inventory.base.columns[table][column]
			return atTheBase
		})
		if len(added) > 0 {
			t.Errorf("%s, left out of the class (%s), holds the columns %v at the head that it does not hold at the base: it holds no copy", table, left.reason, slices.Sorted(slices.Values(added)))
		}
		for _, policy := range inventory.head.policiesOf(table) {
			if policy.name != "viewer" {
				t.Errorf("%s, left out of the class (%s), holds the policy %s at the head: it keeps #6138's viewer alone", table, left.reason, policy.name)
			}
		}
	}
	for _, table := range inventory.class {
		if _, named := leftOutOfTheClass[table]; inventory.twoSources[table] && !named {
			t.Errorf("%s's policy at the base admits a row by either of two sources, and this test does not leave it out of the class: a copy of one source's project would show it to a viewer whom the other source admits (spec v59's R1); give it a rule of one source, or name it in leftOutOfTheClass with spec v59's reason", table)
		}
	}
	for table, reason := range ownProjectColumnTables {
		if !slices.Contains(inventory.class, table) {
			t.Errorf("%s, which this test holds to its own project column (%s), is not in the class the base's catalog gives", table, reason)
		}
	}

	inventory.requireCopyColumnsFunction(t)
	var noCopy, badColumn, noChildTrigger, ownWithCopy, ownWithTrigger, noPolicies []string
	compared, held := 0, 0
	for _, table := range inventory.class {
		if _, left := leftOutOfTheClass[table]; left {
			continue
		}
		compared++
		copies, _ := inventory.copyColumns(t, table)
		_, own := ownProjectColumnTables[table]
		children := inventory.childTriggers(table, copies)
		if table == "graph_nodes" {
			if !slices.Equal(copies, []string{"rule_project", "check_rule_project", "source_rule_project"}) {
				t.Errorf("graph_nodes copies %v, want only the external primary/check/source conditions", copies)
			}
			own = false
		}
		switch {
		case own && len(copies) > 0:
			ownWithCopy = append(ownWithCopy, fmt.Sprintf("%s (%s)", table, strings.Join(copies, ", ")))
		case own && len(children) > 0:
			ownWithTrigger = append(ownWithTrigger, fmt.Sprintf("%s (%s)", table, strings.Join(children, ", ")))
		case !own && len(copies) == 0:
			noCopy = append(noCopy, fmt.Sprintf("%s (%s)", table, strings.Join(inventory.parents[table], ", ")))
		case !own && len(children) == 0:
			noChildTrigger = append(noChildTrigger, fmt.Sprintf("%s (%s)", table, strings.Join(copies, ", ")))
		}
		for _, name := range copies {
			column, ok := inventory.head.columns[table][name]
			switch {
			case !ok:
				badColumn = append(badColumn, fmt.Sprintf("%s.%s, which the head does not hold", table, name))
			case column.kind != "text" || column.notNull || column.defaulted || column.foreign:
				badColumn = append(badColumn, fmt.Sprintf("%s.%s (%s, not null %t, a default %t, a foreign key %t)", table, name, column.kind, column.notNull, column.defaulted, column.foreign))
			}
		}
		var gate, project, viewer bool
		for _, policy := range inventory.head.policiesOf(table) {
			forAll := policy.command == "*" && policy.toPublic
			switch policy.name {
			case "viewer_project_gate":
				gate = forAll && !policy.permissive
			case "viewer_project":
				project = forAll && policy.permissive
			case "viewer":
				viewer = forAll && policy.permissive
			}
		}
		if !gate || !project || !viewer {
			noPolicies = append(noPolicies, fmt.Sprintf("%s (viewer %t, restrictive viewer_project_gate %t, permissive viewer_project %t)", table, viewer, gate, project))
		}
		if (own || len(copies) > 0) && (own || len(children) > 0) && gate && project && viewer {
			held++
		}
	}
	for _, problem := range []struct {
		tables []string
		says   string
	}{
		{noCopy, "tables of the class (each with the functions of the kind \"a parent's project\" its policy calls at the base) hold no copy: " + copyColumnsFunction + " lists no column of this change for them (section 1)"},
		{badColumn, "copies are no nullable text column with no default and no foreign key (P1)"},
		{noChildTrigger, "tables of the class (each with its copies) have no P4 trigger: an enabled BEFORE INSERT OR UPDATE row trigger, security definer and plpgsql, whose function calls a lookup (" + lookupPrefix + "<kind>) and whose column list is empty or holds each copy"},
		{ownWithCopy, "tables whose rule reads a column of the base as the row's own project (spec v12's R1) list a copy"},
		{ownWithTrigger, "tables whose rule reads a column of the base as the row's own project (spec v12's R1) hold a P4 trigger"},
		{noPolicies, "tables of the class do not hold #6138's viewer beside the restrictive viewer_project_gate and the permissive viewer_project, each for all commands and to public (P7)"},
	} {
		if len(problem.tables) > 0 {
			t.Errorf("%d %s: %s", len(problem.tables), problem.says, strings.Join(problem.tables, "; "))
		}
	}
	t.Logf("%d tables of the class read from the base's catalog, %d of them holding their copy, their P4 trigger and their policies at the head", compared, held)
}

// everyPolicyFunctionIsMapped (section 2): every function a policy of the base or of the head calls
// is in exactly one kind of policyFunctionKinds; no policy calls a lookup; and each function the map
// names is called by a policy of the base or of the head, so the map holds no name the catalogs do
// not, and this change's functions of the new policies fail it until a policy calls them.
func everyPolicyFunctionIsMapped(t *testing.T, inventory *ruleProjectInventory) {
	called := map[string][]string{}
	for _, catalog := range []struct {
		name     string
		policies []catalogPolicy
	}{{"the base", inventory.base.policies}, {"the head", inventory.head.policies}} {
		for _, policy := range catalog.policies {
			for _, function := range policy.functions {
				site := fmt.Sprintf("%s.%s at %s", policy.table, policy.name, catalog.name)
				if !slices.Contains(called[function], site) {
					called[function] = append(called[function], site)
				}
			}
		}
	}
	if len(called) == 0 {
		t.Fatal("no policy of the base or of the head calls a function, so the map is held to nothing")
	}
	for _, function := range slices.Sorted(maps.Keys(called)) {
		kind, ok := policyFunctionKindOf(function)
		switch {
		case !ok:
			t.Errorf("%s, which %s call, is in no kind of section 2's map: give it its kind, or the class of R1 can gain a table unseen", function, strings.Join(called[function], ", "))
		case kind == kindLookup:
			t.Errorf("%s calls %s, a lookup: a lookup locks the rows it reads and refuses a read-only transaction, so no policy calls one (section 2)", strings.Join(called[function], ", "), function)
		}
	}
	for _, function := range slices.Sorted(maps.Keys(policyFunctionKinds)) {
		if len(called[function]) == 0 {
			t.Errorf("section 2's map names %s (%s), which no policy of the base or of the head calls", function, policyFunctionKinds[function])
		}
	}
}

// lookupDependencies reads, from pg_depend of each lookup at the head, the columns its SQL-standard
// body reads (refobjsubid) and the lookups it calls.
func lookupDependencies(t *testing.T, database *store.Store) (map[string][]tableColumn, map[string][]string) {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `
		select distinct f.proname::text, c.relname::text, a.attname::text
		from pg_depend d
		join pg_proc f on f.oid = d.objid
		join pg_class c on c.oid = d.refobjid
		join pg_attribute a on a.attrelid = d.refobjid and a.attnum = d.refobjsubid
		where d.classid = 'pg_proc'::regclass and d.refclassid = 'pg_class'::regclass and d.refobjsubid > 0
			and f.pronamespace = 'public'::regnamespace and starts_with(f.proname::text, $1)
			and c.relnamespace = 'public'::regnamespace
		order by 1, 2, 3`, lookupPrefix)
	if err != nil {
		t.Fatalf("read the columns the lookups read: %v", err)
	}
	reads := map[string][]tableColumn{}
	for rows.Next() {
		var lookup string
		var read tableColumn
		if err := rows.Scan(&lookup, &read.table, &read.column); err != nil {
			rows.Close()
			t.Fatalf("read a column a lookup reads: %v", err)
		}
		reads[lookup] = append(reads[lookup], read)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the columns the lookups read: %v", err)
	}
	rows, err = database.Pool.Query(ctx, `
		select distinct f.proname::text, g.proname::text
		from pg_depend d join pg_proc f on f.oid = d.objid join pg_proc g on g.oid = d.refobjid
		where d.classid = 'pg_proc'::regclass and d.refclassid = 'pg_proc'::regclass
			and starts_with(f.proname::text, $1) and starts_with(g.proname::text, $1) and f.oid <> g.oid
		order by 1, 2`, lookupPrefix)
	if err != nil {
		t.Fatalf("read the lookups each lookup calls: %v", err)
	}
	calls := map[string][]string{}
	for rows.Next() {
		var caller, callee string
		if err := rows.Scan(&caller, &callee); err != nil {
			rows.Close()
			t.Fatalf("read a lookup a lookup calls: %v", err)
		}
		calls[caller] = append(calls[caller], callee)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the lookups each lookup calls: %v", err)
	}
	return reads, calls
}

// requireLookups fails t, and answers false, where the head holds no lookup of P2.
func requireLookups(t *testing.T, lookups map[string]catalogFunction) bool {
	t.Helper()
	if len(lookups) == 0 {
		t.Errorf("the head holds no lookup %s<kind> (P2: issue, artifact, document, document_by_ref_key, block_node, issue_or_document, ask, comment, message, check_result, event_row, event, going_request, node, ref_end, workflow_node, pull_request, embedding_window), so no copy is read from its source", lookupPrefix)
		return false
	}
	return true
}

// projectMentionsWord reports whether text names word as a whole word, in any case.
func projectMentionsWord(text, word string) bool {
	text, word = strings.ToLower(text), strings.ToLower(word)
	wordByte := func(b byte) bool { return b == '_' || '0' <= b && b <= '9' || 'a' <= b && b <= 'z' }
	for start := 0; start < len(text); {
		found := strings.Index(text[start:], word)
		if found < 0 {
			return false
		}
		found += start
		end := found + len(word)
		if (found == 0 || !wordByte(text[found-1])) && (end == len(text) || !wordByte(text[end])) {
			return true
		}
		start = found + 1
	}
	return false
}

// sqlToken is one token PostgreSQL's own lexer reads (libpg_query's scanner, the reader the census
// and sourcetest take): its text, lowercased, a quoted identifier's quotes taken off; whether it is
// a string constant, whose text a word test never reads; and the depth of parentheses it stands at,
// an opening and its closing parenthesis at the depth outside them.
type sqlToken struct {
	text        string
	str, quoted bool
	depth       int
}

// sqlTokens is one statement as sqlStatementsOf splits it.
type sqlTokens []sqlToken

// sqlStatementsOf splits sql into its statements at each semicolon PostgreSQL's lexer reads, comments
// left out. A word a comment or a string constant holds is no word of a statement, and a statement
// ends at its own semicolon, so a test of one statement never reads its neighbour.
func sqlStatementsOf(sql string) ([]sqlTokens, error) {
	scanned, err := pgquery.Scan(sql)
	if err != nil {
		return nil, err
	}
	var statements []sqlTokens
	var current sqlTokens
	depth := 0
	for _, token := range scanned.GetTokens() {
		text := sql[token.GetStart():token.GetEnd()]
		switch token.GetToken() {
		case pg.Token_SQL_COMMENT, pg.Token_C_COMMENT:
			continue
		case pg.Token_ASCII_59:
			if len(current) > 0 {
				statements = append(statements, current)
			}
			current = nil
			continue
		case pg.Token_SCONST, pg.Token_USCONST, pg.Token_BCONST, pg.Token_XCONST:
			current = append(current, sqlToken{text: strings.ToLower(text), str: true, depth: depth})
			continue
		}
		if text == ")" {
			depth--
		}
		word := strings.ToLower(text)
		if strings.HasPrefix(text, `"`) {
			word = strings.ReplaceAll(strings.Trim(text, `"`), `""`, `"`)
		}
		current = append(current, sqlToken{text: word, quoted: strings.HasPrefix(text, `"`), depth: depth})
		if text == "(" {
			depth++
		}
	}
	if len(current) > 0 {
		statements = append(statements, current)
	}
	return statements, nil
}

// word is the text of the statement's token at index where it is a word, not a string constant.
func (s sqlTokens) word(index int) string {
	if index < 0 || index >= len(s) || s[index].str {
		return ""
	}
	return s[index].text
}

// names reports whether the statement names word, outside its string constants.
func (s sqlTokens) names(word string) bool {
	return slices.ContainsFunc(s, func(token sqlToken) bool { return !token.str && token.text == word })
}

// namesAny reports whether the statement names any of words, outside its string constants.
func (s sqlTokens) namesAny(words map[string]bool) bool {
	return slices.ContainsFunc(s, func(token sqlToken) bool { return !token.str && words[token.text] })
}

// calls reports whether the statement calls the function name: the word, then an opening
// parenthesis.
func (s sqlTokens) calls(name string) bool {
	for index := range s {
		if s.word(index) == name && s.word(index+1) == "(" {
			return true
		}
	}
	return false
}

// calledWithPrefix is each function the statement calls whose name begins with prefix.
func (s sqlTokens) calledWithPrefix(prefix string) []string {
	var names []string
	for index := range s {
		if name := s.word(index); strings.HasPrefix(name, prefix) && s.word(index+1) == "(" {
			names = append(names, name)
		}
	}
	return names
}

// relationAt reads the relation a statement names from index, [only] [schema.]name, and answers its
// name and the index after it.
func (s sqlTokens) relationAt(index int) (string, int) {
	if s.word(index) == "only" {
		index++
	}
	if s.word(index) == "(" {
		index++
	}
	name := s.word(index)
	index++
	for s.word(index) == "." {
		name = s.word(index + 1)
		index += 2
	}
	if s.word(index) == ")" {
		index++
	}
	return name, index
}

// String is the statement's tokens joined by spaces, as a failure prints it.
func (s sqlTokens) String() string {
	words := make([]string, len(s))
	for index, token := range s {
		words[index] = token.text
	}
	return strings.Join(words, " ")
}

// lookupTriggerProblems is what everyColumnALookupReadsHasItsTrigger finds wrong in a catalog: each
// lookup whose body is a string; and for each column a lookup reads (reads, following calls to the
// end, so an inner lookup's columns count for the outer) on a table other than graph_nodes (P12) and
// other than the lookup's own children, the tables whose P4 trigger calls it (childTriggerLookups:
// a source's own INSERT cascade that calls the lookup to set its dependents makes it no child), each
// trigger triggers lacks of an AFTER UPDATE row trigger whose column list holds the column, an AFTER
// INSERT, an AFTER DELETE and an AFTER TRUNCATE statement trigger.
func lookupTriggerProblems(lookups map[string]catalogFunction, reads map[string][]tableColumn, calls map[string][]string, triggers []catalogTrigger) []string {
	var problems []string
	for _, name := range slices.Sorted(maps.Keys(lookups)) {
		if !lookups[name].sqlBody {
			problems = append(problems, fmt.Sprintf("%s's body is a string (language %s), so pg_depend records no column it reads: write it as a SQL-standard body (begin atomic ... end, P2)", name, lookups[name].language))
		}
	}
	children := map[string][]string{}
	for _, trigger := range triggers {
		for _, name := range childTriggerLookups(trigger) {
			if !slices.Contains(children[name], trigger.table) {
				children[name] = append(children[name], trigger.table)
			}
		}
	}
	needed := map[tableColumn][]string{}
	for _, root := range slices.Sorted(maps.Keys(lookups)) {
		reached := map[string]bool{root: true}
		queue := []string{root}
		for len(queue) > 0 {
			next := queue[0]
			queue = queue[1:]
			for _, callee := range calls[next] {
				if !reached[callee] {
					reached[callee] = true
					queue = append(queue, callee)
				}
			}
		}
		for lookup := range reached {
			for _, read := range reads[lookup] {
				if read.table == "graph_nodes" || slices.Contains(children[root], read.table) {
					continue
				}
				if !slices.Contains(needed[read], root) {
					needed[read] = append(needed[read], root)
				}
			}
		}
	}
	if len(needed) == 0 {
		problems = append(problems, fmt.Sprintf("the lookups (%s) read no column of another table, by pg_depend: a lookup reads its source's project from the source's row", strings.Join(slices.Sorted(maps.Keys(lookups)), ", ")))
	}
	tables := map[string]bool{}
	for _, read := range slices.SortedFunc(maps.Keys(needed), func(a, b tableColumn) int { return strings.Compare(a.String(), b.String()) }) {
		tables[read.table] = true
		if !slices.ContainsFunc(triggers, func(trigger catalogTrigger) bool {
			return trigger.table == read.table && trigger.enabled && trigger.row() && trigger.after() && trigger.update() && slices.Contains(trigger.columns, read.column)
		}) {
			problems = append(problems, fmt.Sprintf("%s, which %s read, has no AFTER UPDATE row trigger of this change whose column list holds it (P5)", read, strings.Join(needed[read], ", ")))
		}
	}
	for _, table := range slices.Sorted(maps.Keys(tables)) {
		for _, event := range []struct {
			name  string
			fires func(catalogTrigger) bool
		}{
			{"AFTER INSERT", func(trigger catalogTrigger) bool { return trigger.after() && trigger.insert() }},
			{"AFTER DELETE", func(trigger catalogTrigger) bool { return trigger.after() && trigger.delete() }},
			{"AFTER TRUNCATE statement", func(trigger catalogTrigger) bool { return trigger.after() && trigger.truncate() && !trigger.row() }},
		} {
			if !slices.ContainsFunc(triggers, func(trigger catalogTrigger) bool {
				return trigger.table == table && trigger.enabled && event.fires(trigger)
			}) {
				problems = append(problems, fmt.Sprintf("%s, a source a lookup reads, has no %s trigger of this change (P5; a truncate fires no delete trigger)", table, event.name))
			}
		}
	}
	return problems
}

// Trigger type bits of pg_trigger.tgtype the catalog fixtures below are written with.
const (
	tgRow      int16 = 1
	tgBefore   int16 = 2
	tgInsert   int16 = 4
	tgDelete   int16 = 8
	tgUpdate   int16 = 16
	tgTruncate int16 = 32
)

// sourceWithoutItsUpdateTrigger is a catalog fixture of the false negative a source's own INSERT
// cascade made: widgets is the source dispatch_rule_project_of_widget reads, widget_parts its child,
// whose P4 trigger calls the lookup; widgets keeps the INSERT cascade that calls the same lookup to
// set its parts, and its DELETE and TRUNCATE triggers, and has lost the AFTER UPDATE trigger that
// follows the columns the lookup reads.
func sourceWithoutItsUpdateTrigger() (map[string]catalogFunction, map[string][]tableColumn, []catalogTrigger) {
	const lookup = lookupPrefix + "widget"
	cascade := "begin update public.widget_parts p set rule_project = public." + lookup + "(p.widget_id) from inserted n where p.widget_id = n.id; return null; end"
	return map[string]catalogFunction{lookup: {name: lookup, language: "sql", sqlBody: true}},
		map[string][]tableColumn{lookup: {{"widgets", "id"}, {"widgets", "project_key"}}},
		[]catalogTrigger{
			{table: "widget_parts", name: "widget_parts_rule_project", function: "widget_parts_rule_project", kind: tgRow | tgBefore | tgInsert | tgUpdate,
				enabled: true, definer: true, language: "plpgsql", source: "begin new.rule_project := public." + lookup + "(new.widget_id); return new; end"},
			{table: "widgets", name: "widgets_rule_project_inserted", function: "widgets_rule_project_inserted", kind: tgInsert,
				enabled: true, definer: true, language: "plpgsql", source: cascade},
			{table: "widgets", name: "widgets_rule_project_deleted", function: "widgets_rule_project_deleted", kind: tgDelete,
				enabled: true, definer: true, language: "plpgsql", source: strings.Replace(cascade, "inserted", "deleted", 1)},
			{table: "widgets", name: "widgets_rule_project_truncated", function: "widgets_rule_project_truncated", kind: tgTruncate,
				enabled: true, definer: true, language: "plpgsql", source: "begin update public.widget_parts set rule_project = null; return null; end"},
		}
}

// everyColumnALookupReadsHasItsTrigger (section 5, "The sources at the base", and section 12): for
// each column a lookup's SQL-standard body reads on a table, read from pg_depend and following each
// lookup a lookup calls to the end, so an inner lookup's columns count for the outer, and for each
// such table other than the lookup's own children (the tables whose P4 trigger calls it) and
// graph_nodes, which no trigger of this change may watch (P12), the head holds an AFTER UPDATE row
// trigger whose column list holds the column, an AFTER INSERT and an AFTER DELETE trigger, and an
// AFTER TRUNCATE trigger, each of this change (lookupTriggerProblems). A lookup whose body is a
// string fails it, since pg_depend records no column of such a body; and the test first holds that
// pg_depend records the columns of each statement of a two-statement body. Its negative control is a
// catalog fixture whose source keeps an INSERT cascade that calls the lookup and has lost its UPDATE
// trigger (sourceWithoutItsUpdateTrigger), which must name the column it no longer follows.
func everyColumnALookupReadsHasItsTrigger(t *testing.T, inventory *ruleProjectInventory) {
	t.Run("a_source_whose_insert_cascade_calls_the_lookup_is_no_child", func(t *testing.T) {
		lookups, reads, triggers := sourceWithoutItsUpdateTrigger()
		problems := lookupTriggerProblems(lookups, reads, nil, triggers)
		if !slices.ContainsFunc(problems, func(problem string) bool {
			return strings.HasPrefix(problem, "widgets.project_key, ") && strings.Contains(problem, "no AFTER UPDATE row trigger")
		}) {
			t.Fatalf("a source that keeps its INSERT cascade and has lost its UPDATE trigger is not named for widgets.project_key: %q", problems)
		}
	})
	requireTheDependsOfEachStatement(t, inventory.head.database)
	lookups := inventory.head.lookups()
	if !requireLookups(t, lookups) {
		return
	}
	reads, calls := lookupDependencies(t, inventory.head.database)
	for _, problem := range lookupTriggerProblems(lookups, reads, calls, inventory.newTriggers) {
		t.Error(problem)
	}
}

// requireTheDependsOfEachStatement holds the premise the column inventory rests on (the architect's
// condition after round 69): pg_depend records the columns of every statement of a SQL-standard body,
// here a function whose two statements read different columns, made and dropped in a transaction the
// test rolls back.
func requireTheDependsOfEachStatement(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the probe of pg_depend: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
		create table public.rule_project_depend_probe (k integer, read_first text, read_second text, unread text);
		create function public.rule_project_depend_probe(integer) returns text language sql volatile
		begin atomic
			select read_first from public.rule_project_depend_probe where k = $1 for key share skip locked;
			select read_second from public.rule_project_depend_probe where k = $1;
		end`); err != nil {
		t.Fatalf("make the probe of pg_depend: %v", err)
	}
	var columns []string
	if err := tx.QueryRow(ctx, `
		select array(select a.attname::text from pg_depend d
			join pg_attribute a on a.attrelid = d.refobjid and a.attnum = d.refobjsubid
			where d.classid = 'pg_proc'::regclass and d.objid = 'public.rule_project_depend_probe(integer)'::regprocedure
				and d.refclassid = 'pg_class'::regclass and d.refobjsubid > 0
			order by 1)`).Scan(&columns); err != nil {
		t.Fatalf("read the probe's pg_depend: %v", err)
	}
	if want := []string{"k", "read_first", "read_second"}; !slices.Equal(columns, want) {
		t.Fatalf("pg_depend records the columns %v of a body whose two statements read %v, so it does not record each statement's columns and the column inventory cannot rest on it", columns, want)
	}
}

// The fill has its own bounded-writer inventory; graphstore admissions are statement-specific.
const ruleProjectFillFile = "internal/dispatch/store/rule_project_fill.go"

// lookupName matches the name of a lookup of P2.
var lookupName = regexp.MustCompile(`\b` + lookupPrefix + `[a-z0-9_]+`)

// ruleProjectSite names a statement as a failure prints it: its file, and the function or the
// package-level value it is declared in.
func ruleProjectSite(path string, located sourcetest.LocatedStatement) string {
	path = strings.TrimPrefix(filepath.ToSlash(path), sourcetest.ModuleRoot+"/")
	switch {
	case located.Function != "":
		return path + " " + located.Function
	case located.Value != "":
		return path + " " + located.Value
	}
	return path
}

// lookupReaders is each statement of sources outside the fill's own file that names a lookup, as
// ruleProjectSite names it.
func lookupReaders(sources []sourcetest.Source, constants map[string]string) []string {
	var readers []string
	for _, source := range sources {
		if strings.HasSuffix(filepath.ToSlash(source.Path), "/"+ruleProjectFillFile) {
			continue
		}
		for _, located := range sourcetest.SQLStatementsByFunction(source.File, constants) {
			if lookupName.MatchString(located.Statement) {
				readers = append(readers, ruleProjectSite(source.Path, located)+": "+lookupName.FindString(located.Statement))
			}
		}
	}
	return readers
}

// parseRuleProjectFixture parses a Go fixture of testdata/rule_project as a module source.
func parseRuleProjectFixture(t *testing.T, name string) sourcetest.Source {
	t.Helper()
	path := filepath.Join("testdata", "rule_project", name)
	positions := token.NewFileSet()
	file, err := parser.ParseFile(positions, path, nil, 0)
	if err != nil {
		t.Fatalf("parse the fixture %s: %v", path, err)
	}
	return sourcetest.Source{Path: path, File: file, Positions: positions}
}

// constantUsers is, for each named package-level value, each function of its package whose body
// names it.
func constantUsers(t *testing.T, names map[string]bool, sources []sourcetest.Source) map[string][]string {
	t.Helper()
	users := map[string][]string{}
	for _, source := range sources {
		path := strings.TrimPrefix(filepath.ToSlash(source.Path), sourcetest.ModuleRoot+"/")
		dir := filepath.ToSlash(filepath.Dir(path))
		for _, decl := range source.File.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			named := map[string]bool{}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && names[dir+" "+id.Name] && !named[id.Name] {
					named[id.Name] = true
					users[dir+" "+id.Name] = append(users[dir+" "+id.Name], path+" "+fn.Name.Name)
				}
				return true
			})
		}
	}
	return users
}

// Arm review rows state the possible node kinds and role, not merely which file is allowed.
type projectArmReview struct {
	nodes, role    string
	project, owner bool
}

var projectArmReviews = map[string]projectArmReview{
	"outbox.recordBatch":                        {"person, session, role and page", "system pool", false, true},
	"outbox.recordFallbackCopies":               {"person/session delivery facts", "system pool", false, true},
	"asks.queueFollow":                          {"session only", "Follow as owner; PlannedFollow.Queue as request", false, false},
	"asks.queueActorFollowerNode":               {"session only", "Follow as owner", false, true},
	"docs.settlementReconciliation.claimCopies": {"none (claims only)", "caller's role", false, false},
	"docs.issueRestore.writeFacts":              {"person nodes without project or parties; restored tuples and claims", "system-only decisions restore", false, true},
	"graphcensus.writeRoleBatch":                {"role/page without project", "system pool", false, true},
	"graphcensus.writeSessionBatch":             {"session without project", "system pool", false, true},
	"graphstore.QueueAuthored":                  {"person/session without project", "selected by actor", false, false},
	"graphstore.QueueSessionRecorded":           {"session without project", "owner", false, true},
}

func armCallProblems(source sourcetest.Source, seen map[string]bool) []string {
	return armCallProblemsWith(source, seen, projectArmReviews)
}

func armCallProblemsWith(source sourcetest.Source, seen map[string]bool, reviews map[string]projectArmReview) []string {
	var p []string
	var parents []ast.Node
	ast.Inspect(source.File, func(node ast.Node) bool {
		if node == nil {
			parents = parents[:len(parents)-1]
			return false
		}
		var reference ast.Expr
		switch value := node.(type) {
		case *ast.SelectorExpr:
			if value.Sel.Name == "WriteArms" || value.Sel.Name == "WriteArmsUncaused" {
				reference = value
			}
		case *ast.Ident:
			if value.Name == "WriteArms" || value.Name == "WriteArmsUncaused" {
				switch parent := parents[len(parents)-1].(type) {
				case *ast.SelectorExpr:
				case *ast.FuncDecl:
					if parent.Name != value {
						reference = value
					}
				default:
					reference = value
				}
			}
		}
		if reference != nil {
			call, direct := parents[len(parents)-1].(*ast.CallExpr)
			if !direct || call.Fun != reference {
				p = append(p, source.Path+": unresolved arm function reference")
			}
		}
		parents = append(parents, node)
		return true
	})
	for _, decl := range source.File.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		for _, call := range sourcetest.CallsNames(fn.Body) {
			if call != "WriteArms" && call != "WriteArmsUncaused" {
				continue
			}
			key := source.File.Name.Name + "." + sourcetest.FunctionName(fn)
			if seen != nil {
				seen[key] = true
			}
			review, listed := reviews[key]
			if !listed {
				p = append(p, source.Path+" "+key+": unreviewed "+call+" caller: state the node kinds and the statement's role")
			} else if review.project && !review.owner {
				p = append(p, key+": project-bearing "+review.nodes+" arms run as "+review.role+", not as owner")
			}
		}
	}
	return p
}

// everyLookupIsCalledOnlyByItsWriters (section 2, the lookups' bullet): a lookup locks the rows it
// reads and refuses a read-only transaction, so only its writers call one. In the head's catalog
// every object that depends on a lookup (pg_depend) and every function whose body names one is a
// lookup, whose own callers are held the same way, or a trigger function of this change, a function
// returning trigger that the base does not hold; a policy, a view, a constraint or any other function
// fails it. Go entry points are the fill and the finite owner-run graphstore copy repairs;
// their full parsed statements, source provenance and sending roles are checked separately.
func everyLookupIsCalledOnlyByItsWriters(t *testing.T, inventory *ruleProjectInventory) {
	sources := sourcetest.ModuleSources(t)
	constants, err := sourcetest.StringConstants(sources)
	if err != nil {
		t.Fatalf("read the module's string constants: %v", err)
	}
	checkLookupRepairConsumers(t, sources, constants)

	lookups := inventory.head.lookups()
	if !requireLookups(t, lookups) {
		return
	}
	entry := func(name string) bool {
		function, ok := inventory.head.function(name)
		return ok && (strings.HasPrefix(name, lookupPrefix) || (function.returnsTrigger && !inventory.baseFunctions[name]))
	}
	rows, err := inventory.head.database.Pool.Query(context.Background(), `
		select distinct g.proname::text, d.classid = 'pg_proc'::regclass, coalesce(f.proname::text, ''), pg_describe_object(d.classid, d.objid, d.objsubid)
		from pg_depend d
		join pg_proc g on g.oid = d.refobjid
		left join pg_proc f on d.classid = 'pg_proc'::regclass and f.oid = d.objid
		where d.refclassid = 'pg_proc'::regclass and d.deptype = 'n'
			and g.pronamespace = 'public'::regnamespace and starts_with(g.proname::text, $1)
		order by 1, 4`, lookupPrefix)
	if err != nil {
		t.Fatalf("read what depends on each lookup: %v", err)
	}
	for rows.Next() {
		var lookup, caller, object string
		var function bool
		if err := rows.Scan(&lookup, &function, &caller, &object); err != nil {
			rows.Close()
			t.Fatalf("read what depends on a lookup: %v", err)
		}
		if !function || !entry(caller) {
			t.Errorf("%s calls %s: no policy, view, owner function or other read calls a lookup, only another lookup or a trigger function of this change (section 2)", object, lookup)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read what depends on each lookup: %v", err)
	}
	for _, function := range inventory.head.functions {
		if function.sqlBody {
			continue
		}
		for _, called := range slices.Compact(slices.Sorted(slices.Values(lookupName.FindAllString(strings.ToLower(function.source), -1)))) {
			if !entry(function.name) {
				t.Errorf("function %s(%s) names %s in its body: no function but a lookup or a trigger function of this change calls a lookup (section 2)", function.name, function.identity, called)
			}
		}
	}
}

const lookupRepairDirectory = "internal/dispatch/graphstore"

var lookupRepairBuilderTables = map[string]string{
	"tupleProjectRepair":     "graph_tuples",
	"blockNodeProjectRepair": "graph_nodes",
}

var lookupRepairConsumerFiles = map[string]string{
	"queueTupleProjectRepair":   "project_repair.go",
	"queueScopedGraphNodesLock": "project_repair.go",
	"FillScopes":                "scope.go",
	"writeArms":                 "arms.go",
}

func lookupRepairPath(path string) string {
	return strings.TrimPrefix(filepath.ToSlash(path), sourcetest.ModuleRoot+"/")
}

func lookupRepairCall(call *ast.CallExpr, qualifier, name string) bool {
	selected, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || selected.Sel.Name != name {
		return false
	}
	id, ok := selected.X.(*ast.Ident)
	return ok && id.Name == qualifier && id.Obj == nil
}

func lookupRepairIdent(expression ast.Expr, name string) bool {
	id, ok := expression.(*ast.Ident)
	return ok && id.Name == name
}

func lookupRepairParameter(fields *ast.FieldList, reference ast.Expr) bool {
	use, ok := reference.(*ast.Ident)
	if !ok {
		return false
	}
	if fields == nil {
		return false
	}
	for _, field := range fields.List {
		star, ok := field.Type.(*ast.StarExpr)
		if !ok {
			continue
		}
		selected, ok := star.X.(*ast.SelectorExpr)
		if !ok || selected.Sel.Name != "WriteBatch" || !lookupRepairIdent(selected.X, "store") {
			continue
		}
		for _, id := range field.Names {
			if id.Name == use.Name && id.Obj != nil && id.Obj == use.Obj {
				return true
			}
		}
	}
	return false
}

func lookupRepairBuilderShape(fn *ast.FuncDecl, rows string) bool {
	if fn.Body == nil || len(fn.Body.List) != 1 || fn.Type.Params == nil || len(fn.Type.Params.List) != 1 {
		return false
	}
	param := fn.Type.Params.List[0]
	if len(param.Names) != 1 || !lookupRepairIdent(param.Type, "string") {
		return false
	}
	returned, ok := fn.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(returned.Results) != 1 {
		return false
	}
	var parts []ast.Expr
	var split func(ast.Expr)
	split = func(expression ast.Expr) {
		if add, ok := expression.(*ast.BinaryExpr); ok && add.Op == token.ADD {
			split(add.X)
			split(add.Y)
		} else {
			parts = append(parts, expression)
		}
	}
	split(returned.Results[0])
	if len(parts) != 4 || !lookupRepairIdent(parts[1], param.Names[0].Name) || !lookupRepairIdent(parts[3], rows) {
		return false
	}
	left, leftOK := sourcetest.LiteralText(parts[0], "", nil)
	right, rightOK := sourcetest.LiteralText(parts[2], "", nil)
	return leftOK && rightOK && left == "with scoped as materialized (" && right == ")"
}

func lookupRepairStringParameter(fields *ast.FieldList, reference ast.Expr, want string) bool {
	use, ok := reference.(*ast.Ident)
	if !ok || fields == nil || use.Name != want {
		return false
	}
	for _, field := range fields.List {
		if !lookupRepairIdent(field.Type, "string") {
			continue
		}
		for _, id := range field.Names {
			if id.Name == want && id.Obj != nil && id.Obj == use.Obj {
				return true
			}
		}
	}
	return false
}

func lookupRepairLockBuilderShape(fn *ast.FuncDecl) ([]string, bool) {
	if fn.Body == nil || len(fn.Body.List) != 1 || fn.Type.Params == nil {
		return nil, false
	}
	var params []string
	for _, field := range fn.Type.Params.List {
		if !lookupRepairIdent(field.Type, "string") {
			return nil, false
		}
		for _, id := range field.Names {
			params = append(params, id.Name)
		}
	}
	if !slices.Equal(params, []string{"owners", "candidates"}) {
		return nil, false
	}
	returned, ok := fn.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(returned.Results) != 1 {
		return nil, false
	}
	var parts []ast.Expr
	var split func(ast.Expr)
	split = func(expression ast.Expr) {
		if add, ok := expression.(*ast.BinaryExpr); ok && add.Op == token.ADD {
			split(add.X)
			split(add.Y)
		} else {
			parts = append(parts, expression)
		}
	}
	split(returned.Results[0])
	if len(parts) != 5 || !lookupRepairIdent(parts[1], "owners") || !lookupRepairIdent(parts[3], "candidates") {
		return nil, false
	}
	var literals []string
	for _, index := range []int{0, 2, 4} {
		lit, ok := parts[index].(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return nil, false
		}
		text, err := strconv.Unquote(lit.Value)
		if err != nil {
			return nil, false
		}
		literals = append(literals, text)
	}
	return literals, true
}
func lookupRepairScopeTest(call *ast.CallExpr) bool {
	if !lookupRepairCall(call, "slices", "ContainsFunc") || len(call.Args) != 2 || !lookupRepairIdent(call.Args[0], "nodes") {
		return false
	}
	predicate, ok := call.Args[1].(*ast.FuncLit)
	if !ok || len(predicate.Body.List) != 1 || predicate.Type.Params == nil ||
		len(predicate.Type.Params.List) != 1 || len(predicate.Type.Params.List[0].Names) != 1 {
		return false
	}
	param := predicate.Type.Params.List[0].Names[0].Name
	returned, ok := predicate.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(returned.Results) != 1 {
		return false
	}
	or, ok := returned.Results[0].(*ast.BinaryExpr)
	if !ok || or.Op != token.LOR {
		return false
	}
	project, pOK := or.X.(*ast.BinaryExpr)
	parties, qOK := or.Y.(*ast.BinaryExpr)
	if !pOK || !qOK || project.Op != token.NEQ || parties.Op != token.GTR {
		return false
	}
	field, fOK := project.X.(*ast.SelectorExpr)
	empty, eOK := sourcetest.LiteralText(project.Y, "", nil)
	length, lOK := parties.X.(*ast.CallExpr)
	zero, zOK := parties.Y.(*ast.BasicLit)
	if !fOK || field.Sel.Name != "Project" || !lookupRepairIdent(field.X, param) || !eOK || empty != "" ||
		!lOK || !lookupRepairIdent(length.Fun, "len") || len(length.Args) != 1 || !zOK || zero.Kind != token.INT || zero.Value != "0" {
		return false
	}
	list, ok := length.Args[0].(*ast.SelectorExpr)
	return ok && list.Sel.Name == "Parties" && lookupRepairIdent(list.X, param)
}

func lookupRepairFiniteMarked(expression ast.Expr) bool {
	switch value := expression.(type) {
	case *ast.BasicLit:
		return value.Kind == token.STRING
	case *ast.BinaryExpr:
		return value.Op == token.ADD && lookupRepairFiniteMarked(value.X) && lookupRepairFiniteMarked(value.Y)
	case *ast.CallExpr:
		if !lookupRepairCall(value, "strconv", "Itoa") || len(value.Args) != 1 {
			return false
		}
		if lookupRepairIdent(value.Args[0], "markSpan") {
			return true
		}
		bits, ok := value.Args[0].(*ast.BinaryExpr)
		return ok && bits.Op == token.OR && lookupRepairIdent(bits.X, "markProject") && lookupRepairIdent(bits.Y, "markParties")
	}
	return false
}

func lookupRepairForcedQueue(fn *ast.FuncDecl, call *ast.CallExpr, parents []ast.Node) bool {
	if len(parents) == 0 {
		return false
	}
	queued, ok := parents[len(parents)-1].(*ast.CallExpr)
	if !ok || len(queued.Args) < 2 || queued.Args[1] != call {
		return false
	}
	method, ok := queued.Fun.(*ast.SelectorExpr)
	if !ok || method.Sel.Name != "Queue" && method.Sel.Name != "QueueBuilt" {
		return false
	}
	for index := len(parents) - 1; index >= 0; index-- {
		closure, ok := parents[index].(*ast.FuncLit)
		if !ok {
			continue
		}
		if index == 0 || closure.Type.Params == nil || len(closure.Type.Params.List) != 1 ||
			len(closure.Type.Params.List[0].Names) != 1 {
			return false
		}
		switched, ok := parents[index-1].(*ast.CallExpr)
		if !ok || !lookupRepairCall(switched, "store", "QueueSwitchedToOwner") ||
			len(switched.Args) != 2 || switched.Args[1] != closure ||
			!lookupRepairParameter(closure.Type.Params, method.X) {
			return false
		}
		for _, parent := range parents[:index] {
			switch parent.(type) {
			case *ast.GoStmt, *ast.DeferStmt:
				return false
			}
		}
		for index := index - 1; index >= 0; index-- {
			if enclosing, ok := parents[index].(*ast.FuncLit); ok {
				return lookupRepairParameter(enclosing.Type.Params, switched.Args[0])
			}
		}
		return lookupRepairParameter(fn.Type.Params, switched.Args[0])
	}
	return false
}

func lookupRepairFiniteArm(expression ast.Expr, builder *ast.CallExpr) bool {
	if expression == builder {
		return true
	}
	switch value := expression.(type) {
	case *ast.BasicLit:
		return value.Kind == token.STRING
	case *ast.BinaryExpr:
		return value.Op == token.ADD && lookupRepairFiniteArm(value.X, builder) && lookupRepairFiniteArm(value.Y, builder)
	}
	return false
}

func lookupRepairArmAppend(parents []ast.Node, builder *ast.CallExpr) bool {
	for index := len(parents) - 1; index >= 0; index-- {
		if call, ok := parents[index].(*ast.CallExpr); ok && lookupRepairIdent(call.Fun, "append") {
			return len(call.Args) == 2 && lookupRepairIdent(call.Args[0], "arms") && lookupRepairFiniteArm(call.Args[1], builder)
		}
	}
	return false
}

func lookupRepairSourceProblems(t *testing.T, sources []sourcetest.Source, complete bool) []string {
	t.Helper()
	allowed := map[string][]string{
		"tupleProjectRepairRows":     {"project_repair.go tupleProjectRepair"},
		"blockNodeProjectRepairRows": {"project_repair.go blockNodeProjectRepair"},
		"tupleProjectRepair":         {"project_repair.go queueTupleProjectRepair", "scope.go FillScopes", "arms.go writeArms"},
		"blockNodeProjectRepair":     {"project_repair.go queueTupleProjectRepair", "scope.go FillScopes", "arms.go writeArms"},
		"markedProjectNodes":         {"project_repair.go queueTupleProjectRepair"},
		"scopedGraphNodesLock":       {"project_repair.go queueScopedGraphNodesLock"},
		"queueScopedGraphNodesLock":  {"scope.go FillScopes"},
		"writeArms":                  {"arms.go WriteArms", "arms.go WriteArmsUncaused"},
	}
	names := map[string]bool{}
	for name := range allowed {
		names[lookupRepairDirectory+" "+name] = true
	}
	var problems []string
	for key, sites := range constantUsers(t, names, sources) {
		name := strings.TrimPrefix(key, lookupRepairDirectory+" ")
		for _, site := range sites {
			if !slices.Contains(allowed[name], strings.TrimPrefix(site, lookupRepairDirectory+"/")) {
				problems = append(problems, site+": unreviewed reference to "+name)
			}
		}
	}
	seen := map[string]int{}
	for _, source := range sources {
		if filepath.ToSlash(filepath.Dir(lookupRepairPath(source.Path))) != lookupRepairDirectory {
			continue
		}
		for _, declared := range source.File.Decls {
			fn, ok := declared.(*ast.FuncDecl)
			if !ok {
				ast.Inspect(declared, func(node ast.Node) bool {
					spec, ok := node.(*ast.ValueSpec)
					if !ok {
						return true
					}
					for _, name := range spec.Names {
						if name.Name == "tupleProjectRepairRows" || name.Name == "blockNodeProjectRepairRows" {
							if len(spec.Names) != 1 || len(spec.Values) != 1 {
								problems = append(problems, source.Path+": unresolved lookup rows")
							} else if literal, ok := spec.Values[0].(*ast.BasicLit); !ok || literal.Kind != token.STRING {
								problems = append(problems, source.Path+": non-literal lookup rows")
							}
						}
						if name.Name == "markedProjectNodes" && (len(spec.Values) != 1 || !lookupRepairFiniteMarked(spec.Values[0])) {
							problems = append(problems, source.Path+": unresolved markedProjectNodes")
						}
					}
					for _, value := range spec.Values {
						ast.Inspect(value, func(node ast.Node) bool {
							if id, ok := node.(*ast.Ident); ok && names[lookupRepairDirectory+" "+id.Name] {
								problems = append(problems, source.Path+": package-level alias of "+id.Name)
							}
							return true
						})
					}
					return false
				})
				continue
			}
			site := filepath.Base(source.Path) + " " + fn.Name.Name
			if _, builder := lookupRepairBuilderTables[fn.Name.Name]; builder {
				if !lookupRepairBuilderShape(fn, fn.Name.Name+"Rows") {
					problems = append(problems, site+": unresolved repair builder")
				}
			}
			if fn.Name.Name == "scopedGraphNodesLock" {
				if _, ok := lookupRepairLockBuilderShape(fn); !ok {
					problems = append(problems, site+": unresolved lock builder")
				}
			}
			scopeTests := 0
			var parents []ast.Node
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if node == nil {
					parents = parents[:len(parents)-1]
					return false
				}
				if fn.Name.Name == "writeArms" {
					if assigned, ok := node.(*ast.AssignStmt); ok {
						for _, left := range assigned.Lhs {
							if lookupRepairIdent(left, "hasScope") {
								scopeTests++
								valid := assigned.Tok == token.DEFINE && len(assigned.Lhs) == 1 && len(assigned.Rhs) == 1
								if valid {
									call, ok := assigned.Rhs[0].(*ast.CallExpr)
									valid = ok && lookupRepairScopeTest(call)
								}
								if !valid {
									problems = append(problems, site+": unresolved hasScope predicate")
								}
							}
						}
					}
					if literal, ok := node.(*ast.BasicLit); ok && literal.Kind == token.STRING {
						text, _ := strconv.Unquote(literal.Value)
						if strings.Contains(text, "graph_block_node_projects_repaired") || strings.Contains(text, "graph_tuple_projects_repaired") {
							admitted := false
							for _, parent := range parents {
								if call, ok := parent.(*ast.CallExpr); ok && lookupRepairIdent(call.Fun, "append") {
									ast.Inspect(call, func(child ast.Node) bool {
										if built, ok := child.(*ast.CallExpr); ok {
											if id, ok := built.Fun.(*ast.Ident); ok && lookupRepairBuilderTables[id.Name] != "" {
												admitted = lookupRepairArmAppend(append(parents, call), built)
											}
										}
										return true
									})
								}
							}
							if !admitted {
								problems = append(problems, site+": repair arm output escapes its finite append")
							}
						}
					}
				}
				if id, ok := node.(*ast.Ident); ok && names[lookupRepairDirectory+" "+id.Name] {
					seen[id.Name+" "+site]++
					if _, builder := lookupRepairBuilderTables[id.Name]; builder || id.Name == "writeArms" ||
						id.Name == "scopedGraphNodesLock" || id.Name == "queueScopedGraphNodesLock" {
						call, direct := parents[len(parents)-1].(*ast.CallExpr)
						if !direct || call.Fun != id {
							problems = append(problems, site+": unresolved repair function reference")
						}
					}
				}
				if call, ok := node.(*ast.CallExpr); ok {
					if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "scopedGraphNodesLock" {
						if len(call.Args) != 2 {
							problems = append(problems, site+": unresolved lock scope")
						} else if !lookupRepairStringParameter(fn.Type.Params, call.Args[0], "owners") ||
							!lookupRepairStringParameter(fn.Type.Params, call.Args[1], "candidates") {
							problems = append(problems, site+": unresolved lock owners/candidates inputs")
						}
						if !lookupRepairForcedQueue(fn, call, parents) {
							problems = append(problems, site+": lock queued outside QueueSwitchedToOwner on its batch")
						}
					}
					if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "queueScopedGraphNodesLock" {
						if len(call.Args) != 4 {
							problems = append(problems, site+": unresolved lock helper arguments")
						} else {
							for _, argIndex := range []int{1, 2} {
								lit, ok := call.Args[argIndex].(*ast.BasicLit)
								if !ok || lit.Kind != token.STRING {
									problems = append(problems, site+": unresolved lock scope expression")
								}
							}
						}
					}
					if id, ok := call.Fun.(*ast.Ident); ok && lookupRepairBuilderTables[id.Name] != "" {
						switch {
						case len(call.Args) != 1:
							problems = append(problems, site+": unresolved repair scope")
						case fn.Name.Name == "writeArms":
							scoped := false
							for index, parent := range parents {
								if branch, ok := parent.(*ast.IfStmt); ok && lookupRepairIdent(branch.Cond, "hasScope") &&
									index+1 < len(parents) && parents[index+1] == branch.Body {
									scoped = true
								}
								if _, closure := parent.(*ast.FuncLit); closure {
									scoped = false
								}
								switch parent.(type) {
								case *ast.GoStmt, *ast.DeferStmt, *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt, *ast.SelectStmt:
									problems = append(problems, site+": unresolved repair-arm control flow")
								}
							}
							if !scoped {
								problems = append(problems, site+": repair arm outside hasScope")
							}
							if !lookupRepairArmAppend(parents, call) {
								problems = append(problems, site+": unresolved repair-arm SQL expression")
							}
						default:
							if !lookupRepairForcedQueue(fn, call, parents) {
								problems = append(problems, site+": repair queued outside QueueSwitchedToOwner on its batch")
							}
						}
						if len(call.Args) == 1 {
							literal, ok := call.Args[0].(*ast.BasicLit)
							if !(ok && literal.Kind == token.STRING) && !lookupRepairIdent(call.Args[0], "markedProjectNodes") {
								problems = append(problems, site+": unresolved repair scope expression")
							}
						}
					}
				}
				parents = append(parents, node)
				return true
			})
			if fn.Name.Name == "writeArms" && scopeTests != 1 {
				problems = append(problems, site+": unresolved hasScope definition")
			}
		}
	}
	if complete {
		for name, sites := range allowed {
			for _, site := range sites {
				want := 1
				if name == "markedProjectNodes" {
					want = 2
				}
				if seen[name+" "+site] != want {
					problems = append(problems, site+": unresolved or additional "+name+" reference")
				}
			}
		}
	}
	return problems
}

// These independent SQL contracts pin the lookup inputs, copied outputs, changed-value filters
// and lock order. Comparing parsed trees admits formatting changes, not an extra expression
// smuggled into an otherwise reviewed UPDATE or its surrounding statement.
const lookupTupleRepairContract = `
	, ends as materialized (
		select seq, bool_or(is_from) as is_from, bool_or(is_to) as is_to
		from (
			select t.seq, true as is_from, false as is_to
			from scoped n cross join lateral (
				select seq from graph_tuples t where t.from_kind = n.kind and t.from_id = n.id offset 0
			) t
			union all
			select t.seq, false, true
			from scoped n cross join lateral (
				select seq from graph_tuples t
				where t.to_kind = n.kind and t.to_id = n.id and t.to_kind <> 'value' offset 0
			) t
			union all
			select t.seq, true, false
			from scoped n cross join lateral (
				select seq from graph_tuples t
				where t.from_kind in ('ask_block', 'comment_block', 'message_block')
				  and (split_part(split_part(t.from_id, '#', 1), '/', 1) || '/' ||
				       split_part(split_part(t.from_id, '#', 1), '/', 2)) = n.kind || '/' || n.id
				  and split_part(split_part(t.from_id, '#', 1), '/', 1) = n.kind
				  and split_part(split_part(t.from_id, '#', 1), '/', 2) = n.id offset 0
			) t
			union all
			select t.seq, false, true
			from scoped n cross join lateral (
				select seq from graph_tuples t
				where t.to_kind in ('ask_block', 'comment_block', 'message_block')
				  and (split_part(split_part(t.to_id, '#', 1), '/', 1) || '/' ||
				       split_part(split_part(t.to_id, '#', 1), '/', 2)) = n.kind || '/' || n.id
				  and split_part(split_part(t.to_id, '#', 1), '/', 1) = n.kind
				  and split_part(split_part(t.to_id, '#', 1), '/', 2) = n.id offset 0
			) t
		) matched group by seq
	), locked as materialized (
		select t.seq, t.from_kind, t.from_id, t.to_kind, t.to_id, e.is_from, e.is_to
		from ends e join graph_tuples t on t.seq = e.seq
		order by t.seq for no key update of t
	), repaired as materialized (
		select t.seq, t.is_from, t.is_to,
		       case when t.is_from then dispatch_rule_project_of_node(t.from_kind, t.from_id) end as from_project,
		       case when t.is_to then dispatch_rule_project_of_node(t.to_kind, t.to_id) end as to_project,
		       case when t.is_from then dispatch_rule_project_of_node_check(t.from_kind, t.from_id) end as from_check_project,
		       case when t.is_to then dispatch_rule_project_of_node_check(t.to_kind, t.to_id) end as to_check_project,
		       case when t.is_from then dispatch_rule_project_of_node_source(t.from_kind, t.from_id) end as from_source_project,
		       case when t.is_to then dispatch_rule_project_of_node_source(t.to_kind, t.to_id) end as to_source_project
		from locked t
	)
	update graph_tuples t
	set from_rule_project = case when r.is_from then r.from_project else t.from_rule_project end,
	    to_rule_project = case when r.is_to then r.to_project else t.to_rule_project end,
	    from_check_rule_project = case when r.is_from then r.from_check_project else t.from_check_rule_project end,
	    to_check_rule_project = case when r.is_to then r.to_check_project else t.to_check_rule_project end,
	    from_source_rule_project = case when r.is_from then r.from_source_project else t.from_source_rule_project end,
	    to_source_rule_project = case when r.is_to then r.to_source_project else t.to_source_rule_project end
	from repaired r where t.seq = r.seq
	  and ((r.is_from and (t.from_rule_project, t.from_check_rule_project, t.from_source_rule_project)
	          is distinct from (r.from_project, r.from_check_project, r.from_source_project))
	    or (r.is_to and (t.to_rule_project, t.to_check_rule_project, t.to_source_rule_project)
	          is distinct from (r.to_project, r.to_check_project, r.to_source_project)))`

const lookupBlockRepairContract = `
	, block_ends as materialized (
		select child.kind, child.id from scoped owner cross join lateral (
			select kind, id from graph_nodes child
			where child.kind in ('ask_block', 'comment_block', 'message_block')
			  and (split_part(split_part(child.id, '#', 1), '/', 1) || '/' ||
			       split_part(split_part(child.id, '#', 1), '/', 2)) = owner.kind || '/' || owner.id
			  and split_part(split_part(child.id, '#', 1), '/', 1) = owner.kind
			  and split_part(split_part(child.id, '#', 1), '/', 2) = owner.id
			offset 0
		) child
	), locked as materialized (
		select child.kind, child.id from block_ends named
		join graph_nodes child on child.kind = named.kind and child.id = named.id
		order by child.kind collate "C", child.id collate "C" for no key update of child
	), repaired as materialized (
		select kind, id, dispatch_rule_project_of_node(kind, id) as project,
		       dispatch_rule_project_of_node_source(kind, id) as source_project
		from locked
	)
	update graph_nodes child
	set rule_project = repaired.project, source_rule_project = repaired.source_project
	from repaired where child.kind = repaired.kind and child.id = repaired.id
	  and (child.rule_project, child.source_rule_project)
	      is distinct from (repaired.project, repaired.source_project)`

var lookupRepairScopeContracts = map[string]string{
	"queueTupleProjectRepair": `
		select g.kind, g.id from unnest($1::text[], $2::text[], $5::text[], $6::text[]) as named(kind, id, project_key, parties)
		cross join lateral (
			select kind, id, project_key, parties, source_event from graph_nodes g
			where g.kind = named.kind and g.id = named.id offset 0
		) g
		where (named.project_key is not null or named.parties is not null)
		  and (g.project_key is not null or g.parties is not null) and dispatch_rule_project_writing()
		  and ($4::boolean or (g.source_event < 0 and (-g.source_event) / 16 = $3::bigint
		       and ((-g.source_event) % 16)::integer & 12 <> 0))`,
	"FillScopes": `
		select g.kind, g.id from graph_nodes g
		join unnest($1::text[], $2::text[], $3::text[], $4::text[]) as named(kind, id, project_key, parties)
		  on named.kind = g.kind and named.id = g.id
		where ((named.project_key is not null and g.project_key = named.project_key)
		    or (named.parties is not null and g.project_key is null and array_to_string(g.parties, ' ') = named.parties))
		  and dispatch_rule_project_writing()`,
	"writeArms": `
		select kind, id from graph_nodes_written
		where (project_key is not null or parties is not null) and dispatch_rule_project_writing()`,
}

type lookupRepairSQLNode interface {
	ProtoReflect() protoreflect.Message
}

func lookupRepairTreesEqual(left, right protoreflect.Message) bool {
	if !left.IsValid() || !right.IsValid() {
		return left.IsValid() == right.IsValid()
	}
	if left.Descriptor().FullName() != right.Descriptor().FullName() {
		return false
	}
	fields := left.Descriptor().Fields()
	for index := range fields.Len() {
		field := fields.Get(index)
		switch field.Name() {
		case "location", "stmt_location", "stmt_len":
			continue
		}
		if field.IsMap() {
			return false
		}
		if field.IsList() {
			a, b := left.Get(field).List(), right.Get(field).List()
			if a.Len() != b.Len() {
				return false
			}
			for index := range a.Len() {
				if !lookupRepairValuesEqual(field, a.Get(index), b.Get(index)) {
					return false
				}
			}
		} else if left.Has(field) != right.Has(field) || !lookupRepairValuesEqual(field, left.Get(field), right.Get(field)) {
			return false
		}
	}
	return true
}

func lookupRepairValuesEqual(field protoreflect.FieldDescriptor, left, right protoreflect.Value) bool {
	switch field.Kind() {
	case protoreflect.MessageKind, protoreflect.GroupKind:
		return lookupRepairTreesEqual(left.Message(), right.Message())
	case protoreflect.BytesKind:
		return slices.Equal(left.Bytes(), right.Bytes())
	default:
		return left.Interface() == right.Interface()
	}
}

func lookupRepairSQLCalls(message lookupRepairSQLNode) []*pg.FuncCall {
	var calls []*pg.FuncCall
	sourcetest.WalkSQL(message.ProtoReflect(), func(node protoreflect.Message) {
		if call, ok := node.Interface().(*pg.FuncCall); ok {
			parts := call.GetFuncname()
			if len(parts) > 0 && strings.HasPrefix(parts[len(parts)-1].GetString_().GetSval(), lookupPrefix) {
				calls = append(calls, call)
			}
		}
	})
	return calls
}

func lookupRepairSQLProblems(family, sql string) ([]string, []string) {
	tree, err := sourcetest.ParseSQL(sql)
	if err != nil {
		return nil, []string{"unresolved assembled SQL: " + err.Error()}
	}
	allowedCalls := map[*pg.FuncCall]bool{}
	allowedReads := map[*pg.RangeVar]bool{}
	armNames := map[*pg.UpdateStmt]string{}
	sourcetest.WalkSQL(tree.ProtoReflect(), func(node protoreflect.Message) {
		if cte, ok := node.Interface().(*pg.CommonTableExpr); ok && cte.GetCtequery().GetUpdateStmt() != nil {
			armNames[cte.GetCtequery().GetUpdateStmt()] = cte.GetCtename()
		}
	})
	var tables, problems []string
	sourcetest.WalkSQL(tree.ProtoReflect(), func(node protoreflect.Message) {
		update, ok := node.Interface().(*pg.UpdateStmt)
		if !ok || len(lookupRepairSQLCalls(update)) == 0 {
			return
		}
		table := update.GetRelation().GetRelname()
		scope := lookupRepairScopeContracts[family]
		body := lookupTupleRepairContract
		switch table {
		case "graph_nodes":
			body = lookupBlockRepairContract
			if family == "writeArms" {
				body += " returning 1"
			}
		case "graph_tuples":
			if family == "writeArms" {
				scope += " and (select count(*) from graph_block_node_projects_repaired) >= 0"
			}
		default:
			problems = append(problems, "lookup reaches a non-copy mutation of "+table)
			return
		}
		if family == "writeArms" {
			want := "graph_tuple_projects_repaired"
			if table == "graph_nodes" {
				want = "graph_block_node_projects_repaired"
			}
			if armNames[update] != want {
				problems = append(problems, "unreviewed repair arm output "+armNames[update])
				return
			}
		}
		expected, err := sourcetest.ParseSQL("with scoped as materialized (" + scope + ")" + body)
		if err != nil {
			problems = append(problems, "invalid repair contract: "+err.Error())
			return
		}
		if scope == "" || !lookupRepairTreesEqual(update.ProtoReflect(), expected.GetStmts()[0].GetStmt().GetUpdateStmt().ProtoReflect()) {
			problems = append(problems, table+": lookup repair differs from the scoped, gated, ordered, identical-copy UPDATE contract")
			return
		}
		tables = append(tables, table)
		for _, call := range lookupRepairSQLCalls(update) {
			allowedCalls[call] = true
		}
		sourcetest.WalkSQL(update.ProtoReflect(), func(node protoreflect.Message) {
			if relation, ok := node.Interface().(*pg.RangeVar); ok {
				allowedReads[relation] = true
			}
		})
	})
	for _, call := range lookupRepairSQLCalls(tree) {
		if !allowedCalls[call] {
			problems = append(problems, "lookup outside a proved copy repair")
		}
	}
	sourcetest.WalkSQL(tree.ProtoReflect(), func(node protoreflect.Message) {
		if relation, ok := node.Interface().(*pg.RangeVar); ok && !allowedReads[relation] {
			switch relation.GetRelname() {
			case "repaired", "graph_block_node_projects_repaired", "graph_tuple_projects_repaired":
				problems = append(problems, "lookup repair output escapes through "+relation.GetRelname())
			}
		}
	})
	return tables, problems
}

type lookupRepairRun struct {
	name, family string
	statements   []string
}

func lookupRepairRuns(t *testing.T) []lookupRepairRun {
	t.Helper()
	who := model.Actor{Kind: "user", ID: "alice"}
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var runs []lookupRepairRun
	for _, scope := range []string{"project", "parties"} {
		node := graphstore.IssueNode("COPY-1", "COPY", who, at)
		if scope == "parties" {
			node.Project, node.Parties = "", []string{graphstore.PartyPerson("alice")}
		}
		batch := func(name, family string, send func(pgx.Tx) error) {
			run := lookupRepairRun{name: name + "/" + scope, family: family}
			for _, statement := range explaintest.BatchedBy(t, send) {
				run.statements = append(run.statements, statement.SQL)
			}
			runs = append(runs, run)
		}
		for _, kept := range []bool{false, true} {
			node.KeepsCause = kept
			batch(fmt.Sprintf("queueTupleProjectRepair/kept=%t", kept), "queueTupleProjectRepair", func(tx pgx.Tx) error {
				return graphstore.Write(t.Context(), tx, []graphstore.Node{node}, nil)
			})
		}
		batch("FillScopes", "FillScopes", func(tx pgx.Tx) error {
			_, err := graphstore.FillScopes(t.Context(), tx, []graphstore.Scope{{
				Kind: node.Kind, ID: node.ID, Project: node.Project, Parties: node.Parties,
			}})
			return err
		})
		for _, uncaused := range []bool{false, true} {
			for mask := range 8 {
				var tuples []graphstore.Tuple
				var claims []graphstore.Claim
				if mask&1 != 0 {
					tuples = append(tuples, graphstore.Tuple{
						FromKind: "page", FromID: "copy", Kind: "part_of", ToKind: "role", ToID: "copy-role",
						At: at, Who: who, Asserted: true,
					})
				}
				if mask&2 != 0 {
					tuples = append(tuples, graphstore.Tuple{
						FromKind: node.Kind, FromID: node.ID, Kind: "project", ToKind: "value", ToID: "COPY",
						At: at, Who: who, Asserted: true,
					})
				}
				if mask&4 != 0 {
					claims = []graphstore.Claim{{
						FromKind: "page", FromID: "copy", Kind: "part_of", ToKind: "role", ToID: "copy-role",
						At: at, Who: who,
					}}
				}
				var arms string
				var err error
				if uncaused {
					arms, _, _, err = graphstore.WriteArmsUncaused(1, []graphstore.Node{node}, tuples, claims)
				} else {
					arms, _, err = graphstore.WriteArms(1, []graphstore.Node{node}, tuples, claims)
				}
				if err != nil {
					t.Fatal(err)
				}
				runs = append(runs, lookupRepairRun{
					name: fmt.Sprintf("writeArms/uncaused=%t/arms=%d/%s", uncaused, mask, scope), family: "writeArms",
					statements: []string{"with " + arms + " select 1"},
				})
			}
		}
	}
	return runs
}

func lookupRepairRoleProblems(statements []string) []string {
	forced := false
	var problems []string
	ownerSwitch, err := sourcetest.ParseSQL(`
		select set_config('role', 'none', true)
		where set_config('dispatch.copy_repair_role', current_setting('role'), true) is not null`)
	if err != nil {
		return []string{"invalid forced-owner contract: " + err.Error()}
	}
	for _, sql := range statements {
		tree, err := sourcetest.ParseSQL(sql)
		if err != nil {
			problems = append(problems, "unresolved queued statement: "+err.Error())
			continue
		}
		if len(lookupRepairSQLCalls(tree)) != 0 && !forced {
			problems = append(problems, "lookup queued outside a forced owner section")
		}
		changesRole := false
		sourcetest.WalkSQL(tree.ProtoReflect(), func(message protoreflect.Message) {
			if setting, ok := message.Interface().(*pg.VariableSetStmt); ok && setting.GetName() == "role" {
				changesRole = true
			}
			call, ok := message.Interface().(*pg.FuncCall)
			if !ok || len(call.GetFuncname()) == 0 ||
				call.GetFuncname()[len(call.GetFuncname())-1].GetString_().GetSval() != "set_config" ||
				len(call.GetArgs()) != 3 {
				return
			}
			key := call.GetArgs()[0].GetAConst().GetSval().GetSval()
			if key == "" {
				changesRole = true
				problems = append(problems, "unresolved execution-role setting")
			}
			changesRole = changesRole || key == "role"
			if key == "dispatch.copy_repair_role" && !lookupRepairTreesEqual(tree.ProtoReflect(), ownerSwitch.ProtoReflect()) {
				problems = append(problems, "unproved forced-owner switch")
			}
		})
		if changesRole {
			forced = lookupRepairTreesEqual(tree.ProtoReflect(), ownerSwitch.ProtoReflect())
		}
	}
	if forced {
		problems = append(problems, "forced owner section has no role restoration")
	}
	return problems
}

type provedLookupRepairRead struct {
	site, expression string
}

func checkLookupRepairConsumers(t *testing.T, sources []sourcetest.Source, constants map[string]string) map[provedLookupRepairRead]bool {
	t.Helper()
	t.Run("a_read_side_query_that_names_a_lookup_is_flagged", func(t *testing.T) {
		fixture := parseRuleProjectFixture(t, "lookup_reader.go.txt")
		if readers := lookupReaders([]sourcetest.Source{fixture}, constants); len(readers) != 1 || !strings.Contains(readers[0], "projectOfIssue") {
			t.Fatalf("the reading of the Go SQL finds %v in %s, want its one read-side query of a lookup, in projectOfIssue", readers, fixture.Path)
		}
	})
	report := func(problems []string) {
		t.Helper()
		for _, problem := range problems {
			t.Error(problem)
		}
	}
	report(lookupRepairSourceProblems(t, sources, true))
	definitions := map[string]bool{
		lookupRepairDirectory + "/project_repair.go tupleProjectRepairRows":     true,
		lookupRepairDirectory + "/project_repair.go blockNodeProjectRepairRows": true,
		lookupRepairDirectory + "/project_repair.go tupleProjectRepair":         true,
		lookupRepairDirectory + "/project_repair.go blockNodeProjectRepair":     true,
	}
	seenDefinitions := map[string]bool{}
	seenArms := map[string]bool{}
	for _, source := range sources {
		report(armCallProblems(source, seenArms))
		for _, located := range sourcetest.SQLStatementsByFunction(source.File, constants) {
			site := ruleProjectSite(source.Path, located)
			if lookupName.MatchString(located.Statement) &&
				lookupRepairPath(source.Path) != ruleProjectFillFile {
				if !definitions[site] {
					t.Errorf("%s: lookup outside the fill or a proved repair definition", site)
				}
				seenDefinitions[site] = true
			}
			if strings.Contains(located.Statement, "graph_block_node_projects_repaired") ||
				strings.Contains(located.Statement, "graph_tuple_projects_repaired") {
				if site != lookupRepairDirectory+"/arms.go writeArms" {
					t.Errorf("%s: unreviewed consumer of a repair arm output", site)
				}
			}
		}
	}
	for site := range definitions {
		if !seenDefinitions[site] {
			t.Errorf("%s: reviewed lookup definition is absent", site)
		}
	}
	for caller := range projectArmReviews {
		if !seenArms[caller] {
			t.Errorf("%s: reviewed arm caller is absent", caller)
		}
	}
	runs := lookupRepairRuns(t)
	for _, run := range runs {
		t.Run(run.name, func(t *testing.T) {
			var tables []string
			for _, sql := range run.statements {
				found, problems := lookupRepairSQLProblems(run.family, sql)
				tables = append(tables, found...)
				for _, problem := range problems {
					t.Error(problem)
				}
			}
			slices.Sort(tables)
			if !slices.Equal(tables, []string{"graph_nodes", "graph_tuples"}) {
				t.Errorf("%s: assembled repair sinks %v, want item-block graph_nodes and graph_tuples", run.name, tables)
			}
			if run.family != "writeArms" {
				for _, problem := range lookupRepairRoleProblems(run.statements) {
					t.Error(problem)
				}
			}
			if !t.Failed() {
				role := "QueueSwitchedToOwner on b (forced)"
				if run.family == "writeArms" {
					role = "hasScope-gated arms; sending roles checked against projectArmReviews"
				}
				t.Logf("%s: scoped copy-only graph_nodes and graph_tuples sinks; %s", run.name, role)
			}
		})
	}
	for _, uncaused := range []bool{false, true} {
		node := graphstore.IssueNode("COPY-1", "", model.Actor{Kind: "user", ID: "alice"}, time.Time{})
		var arms string
		var err error
		if uncaused {
			arms, _, _, err = graphstore.WriteArmsUncaused(1, []graphstore.Node{node}, nil, nil)
		} else {
			arms, _, err = graphstore.WriteArms(1, []graphstore.Node{node}, nil, nil)
		}
		if err != nil {
			t.Fatal(err)
		}
		tree, err := sourcetest.ParseSQL("with " + arms + " select 1")
		if err != nil || len(lookupRepairSQLCalls(tree)) != 0 {
			t.Fatalf("uncaused=%t: an unscoped arm has lookup SQL or cannot be parsed: %v", uncaused, err)
		}
	}
	lookupRepairControls(t, runs)
	if t.Failed() {
		return nil
	}
	proved := map[provedLookupRepairRead]bool{}
	for _, source := range sources {
		for _, located := range rawStatements(source.File, constants) {
			site := ruleProjectSite(source.Path, located)
			if definitions[site] {
				proved[provedLookupRepairRead{site: site, expression: located.Statement}] = true
			}
		}
	}
	return proved
}

// provedOwnerIndexReads returns the finite set of proved (site, literal) associations for
// graphstore/project_repair.go's owner-only repair constants and lock renderer after the full
// canonical consumer, sink, arm-role and forced-owner proof succeeds.
func provedOwnerIndexReads(t *testing.T, sources []sourcetest.Source, constants map[string]string) map[provedLookupRepairRead]bool {
	t.Helper()
	proved := checkLookupRepairConsumers(t, sources, constants)
	if t.Failed() || len(proved) == 0 {
		return nil
	}
	out := map[provedLookupRepairRead]bool{}
	for _, name := range []string{"tupleProjectRepairRows", "blockNodeProjectRepairRows"} {
		sourceSite := lookupRepairDirectory + "/project_repair.go " + name
		indexSite := "graphstore/project_repair.go const " + name
		for entry := range proved {
			if entry.site == sourceSite {
				out[provedLookupRepairRead{site: indexSite, expression: entry.expression}] = true
			}
		}
	}
	for _, source := range sources {
		if lookupRepairPath(source.Path) != lookupRepairDirectory+"/project_repair.go" {
			continue
		}
		for _, decl := range source.File.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != "scopedGraphNodesLock" {
				continue
			}
			literals, ok := lookupRepairLockBuilderShape(fn)
			if !ok {
				t.Errorf("%s: unresolved scopedGraphNodesLock shape", source.Path)
				return nil
			}
			for _, literal := range literals {
				out[provedLookupRepairRead{site: "graphstore/project_repair.go scopedGraphNodesLock", expression: literal}] = true
			}
		}
	}
	return out
}

func lookupRepairControls(t *testing.T, runs []lookupRepairRun) {
	t.Helper()
	fixture := parseRuleProjectFixture(t, "lookup_reader.go.txt")
	for _, control := range []struct{ name, consumer, reason string }{
		{"queueTupleProjectRepairOutsideTheSwitch", "queueTupleProjectRepair", "outside QueueSwitchedToOwner"},
		{"fillScopesRepairUnderQueueAsOwner", "FillScopes", "outside QueueSwitchedToOwner"},
		{"writeArmsRepairOutsideTheScope", "writeArms", "outside hasScope"},
	} {
		t.Run(control.name, func(t *testing.T) {
			var declarations []ast.Decl
			for _, decl := range fixture.File.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == control.name {
					copied := *fn
					copied.Name = ast.NewIdent(control.consumer)
					declarations = append(declarations, &copied)
				}
			}
			file := *fixture.File
			file.Decls = declarations
			source := sourcetest.Source{Path: lookupRepairDirectory + "/" + lookupRepairConsumerFiles[control.consumer], File: &file}
			problems := lookupRepairSourceProblems(t, []sourcetest.Source{source}, false)
			if !slices.ContainsFunc(problems, func(problem string) bool { return strings.Contains(problem, control.reason) }) {
				t.Fatalf("control %s: got %v, want %s", control.name, problems, control.reason)
			}
		})
	}
	t.Run("unreviewed_lookup_constant_consumer", func(t *testing.T) {
		source := fixture
		source.Path = lookupRepairDirectory + "/project_repair.go"
		problems := lookupRepairSourceProblems(t, []sourcetest.Source{source}, false)
		for _, rows := range []string{"tupleProjectRepairRows", "blockNodeProjectRepairRows"} {
			if !slices.ContainsFunc(problems, func(problem string) bool {
				return strings.Contains(problem, "unreviewedRepair") && strings.Contains(problem, rows)
			}) {
				t.Fatalf("unreviewed %s was not refused: %v", rows, problems)
			}
		}
	})
	var block, tuple, arms string
	for _, run := range runs {
		for _, sql := range run.statements {
			normalized := strings.TrimSpace(sourcetest.SQLWhitespace.ReplaceAllString(sql, " "))
			if run.family == "queueTupleProjectRepair" {
				if strings.Contains(normalized, "update graph_nodes child") {
					block = normalized
				}
				if strings.Contains(normalized, "update graph_tuples t") {
					tuple = normalized
				}
			} else if run.family == "writeArms" && arms == "" {
				arms = normalized
			}
		}
	}
	if block == "" || tuple == "" || arms == "" {
		t.Fatal("missing actual SQL for the repair controls")
	}
	selectPrefix, _, foundSelect := strings.Cut(block, " update graph_nodes child set")
	if !foundSelect {
		t.Fatal("missing copy UPDATE for the SELECT-output control")
	}
	for _, control := range []struct{ name, family, sql, before, after string }{
		{"lookup_to_base_column", "queueTupleProjectRepair", block, "set rule_project = repaired.project,", "set project_key = repaired.project, rule_project = repaired.project,"},
		{"lookup_to_select_output", "queueTupleProjectRepair", block, block, selectPrefix + " select repaired.project from repaired"},
		{"lookup_to_returning", "queueTupleProjectRepair", block, block, block + " returning repaired.project"},
		{"missing_writing_gate", "queueTupleProjectRepair", tuple, "and dispatch_rule_project_writing()", ""},
		{"missing_lock_order", "queueTupleProjectRepair", tuple, "order by t.seq for no key update of t", "for no key update of t"},
		{"missing_row_lock", "queueTupleProjectRepair", tuple, "for no key update of t", ""},
		{"block_default_collation", "queueTupleProjectRepair", block, `order by child.kind collate "C", child.id collate "C"`, "order by child.kind, child.id"},
		{"block_linguistic_collation", "queueTupleProjectRepair", block, `child.id collate "C"`, `child.id collate "default"`},
		{"block_expression_key", "queueTupleProjectRepair", block, `child.id collate "C"`, `(child.id || '') collate "C"`},
		{"missing_identical_copy_filter", "queueTupleProjectRepair", block, "and (child.rule_project, child.source_rule_project) is distinct from (repaired.project, repaired.source_project)", ""},
		{"lookup_outside_repaired_cte", "queueTupleProjectRepair", tuple, "then r.from_project else", "then dispatch_rule_project_of_node(t.from_kind, t.from_id) else"},
		{"arm_returning_lookup", "writeArms", arms, "returning 1)", "returning repaired.project)"},
		{"arm_output_count", "writeArms", arms, " select 1", " select count(*) from graph_block_node_projects_repaired"},
		{"arm_broader_scan", "writeArms", arms, "from graph_nodes_written where (project_key", "from graph_nodes where (project_key"},
	} {
		t.Run(control.name, func(t *testing.T) {
			if strings.Count(control.sql, control.before) == 0 {
				t.Fatalf("control %s does not modify the actual statement", control.name)
			}
			changed := strings.Replace(control.sql, control.before, control.after, 1)
			if _, err := sourcetest.ParseSQL(changed); err != nil {
				t.Fatalf("control %s is not valid SQL: %v", control.name, err)
			}
			if _, problems := lookupRepairSQLProblems(control.family, changed); len(problems) == 0 {
				t.Fatalf("control %s was admitted", control.name)
			}
		})
	}
	t.Run("same_repair_without_forced_owner_execution", func(t *testing.T) {
		var statements []string
		for _, sql := range runs[0].statements {
			if !strings.Contains(sql, "dispatch.copy_repair_role") {
				statements = append(statements, sql)
			}
		}
		sourcetest.RequireControl(t, "same repair without forced owner execution", lookupRepairRoleProblems(statements))
	})
}

// keysOnTheirOwnLock are the three keys section 5 rule 3 relies on PostgreSQL's own lock for: a
// rename of each takes FOR UPDATE, which conflicts with a citation's FOR KEY SHARE, only through a
// unique index that is neither partial nor on an expression.
var keysOnTheirOwnLock = []struct {
	table   string
	columns []string
}{
	{"artifacts", []string{"ref_key"}},
	{"pull_request_heads", []string{"repo", "number"}},
	{"issues", []string{"key"}},
}

// keysOnTheLockTrigger are the key columns section 5 rule 3 names that no unique index holds, so a
// change of one is ordered against a citation by rule 1's locking trigger.
var keysOnTheLockTrigger = []tableColumn{{"document_blocks", "node_id"}}

// everyChangeableKeyHasAUniqueIndex (section 5 rule 3): the lookups key on each key
// keysOnTheirOwnLock and keysOnTheLockTrigger name (pg_depend), each of the first holds a unique
// index on exactly its columns that is neither partial nor on an expression (pg_index), and each
// other column a lookup reads, graph_nodes' aside (P12), holds such an index on itself alone or rule
// 1's locking trigger: an enabled BEFORE UPDATE row trigger of this change whose column list holds
// the column and whose function locks the row FOR UPDATE (pg_trigger). A column with neither fails.
func everyChangeableKeyHasAUniqueIndex(t *testing.T, inventory *ruleProjectInventory) {
	lookups := inventory.head.lookups()
	if !requireLookups(t, lookups) {
		return
	}
	reads, _ := lookupDependencies(t, inventory.head.database)
	read := map[tableColumn][]string{}
	for lookup, columns := range reads {
		for _, column := range columns {
			read[column] = append(read[column], lookup)
		}
	}
	uniqueOn := func(table string, columns []string) bool {
		return slices.ContainsFunc(inventory.head.indexes[table], func(index catalogIndex) bool {
			return index.unique && index.plain && len(index.columns) == len(columns) &&
				!slices.ContainsFunc(columns, func(column string) bool { return !slices.Contains(index.columns, column) })
		})
	}
	forUpdate := regexp.MustCompile(`(?i)\bfor\s+update\b`)
	lockTrigger := func(key tableColumn) bool {
		return slices.ContainsFunc(inventory.newTriggers, func(trigger catalogTrigger) bool {
			return trigger.table == key.table && trigger.enabled && trigger.row() && trigger.before() && trigger.update() &&
				slices.Contains(trigger.columns, key.column) && forUpdate.MatchString(trigger.source)
		})
	}
	covered := map[tableColumn]bool{}
	for _, key := range keysOnTheirOwnLock {
		for _, column := range key.columns {
			covered[tableColumn{key.table, column}] = true
			if len(read[tableColumn{key.table, column}]) == 0 {
				t.Errorf("no lookup keys on %s.%s, a key section 5 rule 3 names: a citation by it holds no project", key.table, column)
			}
		}
		if !uniqueOn(key.table, key.columns) {
			t.Errorf("%s (%s) has no unique index on exactly those columns that is neither partial nor on an expression, so a rename takes no FOR UPDATE that a citation's FOR KEY SHARE conflicts with (section 5 rule 3)", key.table, strings.Join(key.columns, ", "))
		}
	}
	for _, key := range keysOnTheLockTrigger {
		if len(read[key]) == 0 {
			t.Errorf("no lookup keys on %s, a key section 5 rule 3 names", key)
		}
	}
	for _, column := range slices.SortedFunc(maps.Keys(read), func(a, b tableColumn) int { return strings.Compare(a.String(), b.String()) }) {
		if covered[column] || column.table == "graph_nodes" {
			continue
		}
		if !uniqueOn(column.table, []string{column.column}) && !lockTrigger(column) {
			t.Errorf("%s, which %s read, has neither a unique index on it alone that is neither partial nor on an expression nor rule 1's locking trigger, a BEFORE UPDATE row trigger of this change whose column list holds it and whose function locks the row FOR UPDATE (section 5 rules 1 and 3)", column, strings.Join(read[column], ", "))
		}
	}
}

// theAddedColumnsAreTheListedColumns (section 7): for each table the base and the head both hold,
// the columns the head holds and the base does not (pg_attribute of the two databases) are exactly
// what dispatch_rule_project_columns lists for it.
func theAddedColumnsAreTheListedColumns(t *testing.T, inventory *ruleProjectInventory) {
	if !inventory.requireCopyColumnsFunction(t) {
		return
	}
	compared := 0
	for _, table := range slices.Sorted(maps.Keys(inventory.base.columns)) {
		head, ok := inventory.head.columns[table]
		if !ok {
			continue
		}
		var added []string
		for _, column := range slices.Sorted(maps.Keys(head)) {
			if _, atTheBase := inventory.base.columns[table][column]; !atTheBase {
				added = append(added, column)
			}
		}
		listed, _ := inventory.copyColumns(t, table)
		listed = slices.Sorted(slices.Values(listed))
		if !slices.Equal(added, listed) {
			t.Errorf("%s: the head holds the columns %v that the base does not, and %s lists %v", table, added, copyColumnsFunction, listed)
		}
		compared++
	}
	t.Logf("%d tables compared", compared)
}

// markerTable is the owner-only table of section 7 where a trigger function of this change records
// each copy-only update it makes of a row a marker check reads.
const markerTable = "rule_project_own_updates"

// insertsInto reports whether the statement inserts into table.
func (s sqlTokens) insertsInto(table string) bool {
	for index := range s {
		if s.word(index) == "insert" && s.word(index+1) == "into" {
			if name, _ := s.relationAt(index + 2); name == table {
				return true
			}
		}
	}
	return false
}

// readsFrom reports whether the statement reads table in a FROM or a JOIN, a DELETE's own FROM
// aside.
func (s sqlTokens) readsFrom(table string) bool {
	for index := range s {
		if word := s.word(index); (word == "from" && s.word(index-1) != "delete") || word == "join" {
			if name, _ := s.relationAt(index + 1); name == table {
				return true
			}
		}
	}
	return false
}

// namesOrQuotes reports whether the statement names word, as a word or in a string constant, as a
// marker names its table ('comments').
func (s sqlTokens) namesOrQuotes(word string) bool {
	return slices.ContainsFunc(s, func(token sqlToken) bool {
		if token.str {
			return projectMentionsWord(token.text, word)
		}
		return token.text == word
	})
}

// markerProblems is what everyMarkerReadHasItsWriter finds wrong in functions and triggers, read by
// PostgreSQL's lexer (sqlStatementsOf): the tables a marker check reads are the tables of the
// triggers whose function reads markerTable, or calls a function that does; workflow_nodes and
// workflow_tuples must be among them, and graph_tuples must not; and every trigger function this
// change adds (one returning trigger that baseFunctions does not hold) that updates one of those
// tables records a marker naming that table in a statement before its first update of it, never in
// the update's own statement (a data-modifying WITH), whose parts share one snapshot.
func markerProblems(functions []catalogFunction, triggers []catalogTrigger, baseFunctions map[string]bool) []string {
	var problems []string
	statementsOf := func(owner, source string) []sqlTokens {
		statements, err := sqlStatementsOf(source)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s's body cannot be read by PostgreSQL's lexer: %v", owner, err))
		}
		return statements
	}
	readsMarkers := func(statement sqlTokens) bool { return statement.readsFrom(markerTable) }
	readers := map[string]bool{}
	for _, function := range functions {
		statements := statementsOf(function.name, function.source)
		if slices.ContainsFunc(statements, readsMarkers) {
			readers[function.name] = true
		}
		for _, statement := range statements {
			if readsMarkers(statement) && statement.namesOrQuotes("graph_tuples") {
				problems = append(problems, fmt.Sprintf("%s(%s) reads a marker of graph_tuples, which no check reads (section 7)", function.name, function.identity))
			}
		}
	}
	checked := map[string][]string{}
	readerNames := slices.Sorted(maps.Keys(readers))
	for _, trigger := range triggers {
		if slices.ContainsFunc(statementsOf(trigger.key(), trigger.source), func(statement sqlTokens) bool {
			return readsMarkers(statement) || slices.ContainsFunc(readerNames, statement.calls)
		}) {
			checked[trigger.table] = append(checked[trigger.table], trigger.name)
		}
	}
	for _, table := range []string{"workflow_nodes", "workflow_tuples"} {
		if len(checked[table]) == 0 {
			problems = append(problems, fmt.Sprintf("no trigger of %s reads a marker of %s, where section 5 rule 6's refusal above READ COMMITTED lets a copy-only update of ours run by its marker (section 7)", table, markerTable))
		}
	}
	if names := checked["graph_tuples"]; len(names) > 0 {
		problems = append(problems, fmt.Sprintf("graph_tuples' triggers %s read a marker of %s: no check reads a marker of graph_tuples, whose repair stays one statement and records none (section 7)", strings.Join(names, ", "), markerTable))
	}
	for _, function := range functions {
		if !function.returnsTrigger || baseFunctions[function.name] {
			continue
		}
		statements := statementsOf(function.name, function.source)
		for _, table := range slices.Sorted(maps.Keys(checked)) {
			first := slices.IndexFunc(statements, func(statement sqlTokens) bool {
				_, updates := statement.updates()[table]
				return updates
			})
			if first < 0 {
				continue
			}
			recorded := slices.IndexFunc(statements, func(statement sqlTokens) bool {
				return statement.insertsInto(markerTable) && statement.namesOrQuotes(table)
			})
			if recorded < 0 || recorded >= first {
				problems = append(problems, fmt.Sprintf("%s(%s) updates %s, whose triggers %s read a marker, and records no marker naming %s in a statement before that update (section 7)",
					function.name, function.identity, table, strings.Join(checked[table], ", "), table))
			}
		}
	}
	return problems
}

// markerInTheUpdatesOwnStatement is a catalog fixture of the false negative an equal index let pass:
// both workflow tables' refusals read a marker, and a cascade of this change records its marker of
// workflow_nodes in the same statement as its update of workflow_nodes, a data-modifying WITH.
func markerInTheUpdatesOwnStatement() ([]catalogFunction, []catalogTrigger) {
	refusal := "begin if exists (select from public." + markerTable + " o where o.xact = pg_current_xact_id() and o.table_name = tg_table_name) then return new; end if; return new; end"
	cascade := "begin with marked as (insert into public." + markerTable + " (xact, table_name, row_key) values (pg_current_xact_id(), 'workflow_nodes', new.from_id) returning 1) " +
		"update public.workflow_nodes n set rule_project = null where n.id = new.from_id and exists (select from marked); return new; end"
	functions := []catalogFunction{
		{name: "workflow_rule_project_refuse", identity: "", language: "plpgsql", source: refusal, returnsTrigger: true},
		{name: "workflow_tuples_rule_project_part_of", identity: "", language: "plpgsql", source: cascade, returnsTrigger: true},
	}
	triggers := []catalogTrigger{
		{table: "workflow_nodes", name: "workflow_nodes_rule_project_refuse", function: functions[0].name, source: refusal},
		{table: "workflow_tuples", name: "workflow_tuples_rule_project_refuse", function: functions[0].name, source: refusal},
		{table: "workflow_tuples", name: "workflow_tuples_rule_project_part_of", function: functions[1].name, source: cascade},
	}
	return functions, triggers
}

// everyMarkerReadHasItsWriter (section 7): the head holds rule_project_own_updates (xact xid8,
// table_name text, row_key text), and markerProblems finds nothing in the head's functions and
// triggers. Its negative control is a cascade that records its marker in its update's own statement
// (markerInTheUpdatesOwnStatement), which must be named.
func everyMarkerReadHasItsWriter(t *testing.T, inventory *ruleProjectInventory) {
	t.Run("a_marker_in_the_updates_own_statement_is_named", func(t *testing.T) {
		functions, triggers := markerInTheUpdatesOwnStatement()
		problems := markerProblems(functions, triggers, map[string]bool{})
		if !slices.ContainsFunc(problems, func(problem string) bool {
			return strings.HasPrefix(problem, "workflow_tuples_rule_project_part_of() updates workflow_nodes,")
		}) {
			t.Fatalf("a marker of workflow_nodes recorded in the update's own statement is not named: %q", problems)
		}
	})
	columns, ok := inventory.head.columns[markerTable]
	switch {
	case !ok:
		t.Errorf("the head holds no table %s (xact xid8, table_name text, row_key text), where each copy-only update of ours records its marker (section 7)", markerTable)
	case columns["xact"].kind != "xid8" || columns["table_name"].kind != "text" || columns["row_key"].kind != "text":
		t.Errorf("%s holds %v, want xact xid8, table_name text and row_key text (section 7)", markerTable, columns)
	}
	for _, problem := range markerProblems(inventory.head.functions, inventory.head.triggers, inventory.baseFunctions) {
		t.Error(problem)
	}
}

// priorityTriggers are section 15's triggers on issues, priority_tuples and priority_members, each of
// the first kind of nothing_of_ours_waits_while_writing_is_off's row: with writing off they take no
// lock, read and write no member row, and append the keys they owe or keep the copy R6 names.
var priorityTriggers = []string{
	"issues.issues_priority_members_project",
	"issues.issues_priority_members_key",
	"issues.issues_priority_members_deleted",
	"issues.issues_priority_members_truncated",
	"issues.issues_priority_members_inserted",
	"priority_tuples.priority_tuples_priority_members_changed",
	"priority_tuples.priority_tuples_priority_members_deleted",
	"priority_tuples.priority_tuples_priority_members_truncated",
	"priority_members.priority_members_copy",
	"priority_members.priority_members_copy_priority",
	"priority_members.priority_members_copy_issue",
	"priority_members.priority_members_owed_insert",
	"priority_members.priority_members_owed_priority",
	"priority_members.priority_members_owed_issue",
}

// switchTrigger is one of the three triggers of section 6's "Arrivals", each the second kind of
// nothing_of_ours_waits_while_writing_is_off's row, told by its table, its event and its WHEN, which
// section 6 writes, since the plan gives none of them a name.
type switchTrigger struct {
	says  string
	table string
	fires func(catalogTrigger) bool
	when  *regexp.Regexp
}

var switchTriggers = []switchTrigger{
	{
		says:  "arrival trigger of an earlier build's publish, a BEFORE INSERT row trigger on dashboard_builds WHEN (new.rule_project_writer = 0)",
		table: "dashboard_builds",
		fires: func(trigger catalogTrigger) bool { return trigger.before() && trigger.insert() && trigger.row() },
		when:  regexp.MustCompile(`(?i)\bwhen\b.*\bnew\.rule_project_writer\s*=\s*0\b`),
	},
	{
		says:  "arrival trigger of an earlier build's registration, a BEFORE INSERT row trigger on server_processes WHEN (new.rule_project_writer = 0)",
		table: "server_processes",
		fires: func(trigger catalogTrigger) bool { return trigger.before() && trigger.insert() && trigger.row() },
		when:  regexp.MustCompile(`(?i)\bwhen\b.*\bnew\.rule_project_writer\s*=\s*0\b`),
	},
	{
		says:  "trigger at this build's last graceful deregistration, an AFTER DELETE row trigger on server_processes WHEN (old.rule_project_writer = 1)",
		table: "server_processes",
		fires: func(trigger catalogTrigger) bool { return trigger.after() && trigger.delete() && trigger.row() },
		when:  regexp.MustCompile(`(?i)\bwhen\b.*\bold\.rule_project_writer\s*=\s*1\b`),
	},
}

// heldSwitchTriggers is, for each of switchTriggers, the enabled trigger of the head it is, or nil.
func (i *ruleProjectInventory) heldSwitchTriggers() []*catalogTrigger {
	held := make([]*catalogTrigger, len(switchTriggers))
	for index, wanted := range switchTriggers {
		for _, trigger := range i.newTriggers {
			if trigger.table == wanted.table && trigger.enabled && wanted.fires(trigger) && wanted.when.MatchString(trigger.definition) {
				held[index] = &trigger
				break
			}
		}
	}
	return held
}

// writingOffDrive drives one trigger of the third kind (copy maintenance) or of the first (the
// priority triggers) of nothing_of_ours_waits_while_writing_is_off's row on database, a store whose
// copies are off as migrated: with writing false it holds, from a second connection, a row the
// trigger's function locks, fires the trigger under lock_timeout = '1s' and fails t unless the write
// commits with no wait and changes no row of ours (or, for a priority trigger, appends only the keys
// it owes); with writing true, which the test sets as the owner before it calls the drive, it fails
// t unless the row's control holds (a 55P03 behind the held row, the copy of an unlocked dependent
// set, or the counted calls of a lookup above 0). Each is written with its trigger (T2, T10), which
// knows the rows its function locks.
type writingOffDrive func(t *testing.T, database *store.Store, writing bool)

// writingOffDrives holds a drive for each trigger of the first and third kinds the head holds, keyed
// <table>.<trigger>.
var writingOffDrives = map[string]writingOffDrive{}

// markState reads the switch's state at the head: the mark's generation and writing, and reading.
func markState(t *testing.T, database *store.Store) (generation int64, writing, reading bool, err error) {
	t.Helper()
	err = database.Pool.QueryRow(context.Background(), `
		select m.generation, m.writing, r.reading from public.rule_project_earlier_mark m, public.rule_project_reading r`).Scan(&generation, &writing, &reading)
	return generation, writing, reading, err
}

// heldAdvisoryLocks counts the exclusive advisory locks tx's own backend holds.
func heldAdvisoryLocks(ctx context.Context, tx pgx.Tx) (int, error) {
	var held int
	err := tx.QueryRow(ctx, `
		select count(*) from pg_locks where locktype = 'advisory' and mode = 'ExclusiveLock' and granted and pid = pg_backend_pid()`).Scan(&held)
	return held, err
}

// nothingOfOursWaitsWhileWritingIsOff (P13; section 12's row "R1: no trigger of this issue takes a
// lock while writing is off"): each trigger the head holds and the base does not is of one of three
// kinds, and a trigger of none of them fails it. The priority triggers (priorityTriggers) and the
// switch triggers (switchTriggers) must each be held; every other new trigger is a trigger of copy
// maintenance, whose function reads writing (rule_project_earlier_mark, or
// dispatch_rule_project_writing()) before it acts (P13 step 1). Each switch trigger is driven here
// on a database whose copies are off as migrated: fired with writing off it takes the gate (an
// exclusive advisory lock its writer holds) and moves generation once, and writing and reading stay
// off. Each trigger of the other two kinds is driven by its writingOffDrive with writing off and
// then, its negative control, with writing on; one with no drive fails the test.
func nothingOfOursWaitsWhileWritingIsOff(t *testing.T, inventory *ruleProjectInventory) {
	held := inventory.heldSwitchTriggers()
	switchKeys := map[string]bool{}
	for index, trigger := range held {
		if trigger == nil {
			t.Errorf("the head holds no %s (section 6, \"Arrivals\")", switchTriggers[index].says)
			continue
		}
		switchKeys[trigger.key()] = true
	}
	priority := map[string]bool{}
	for _, key := range priorityTriggers {
		priority[key] = true
		if !slices.ContainsFunc(inventory.newTriggers, func(trigger catalogTrigger) bool { return trigger.key() == key }) {
			t.Errorf("the head holds no priority trigger %s (section 15; section 12's row on writing off)", key)
		}
	}
	readsWriting := regexp.MustCompile(`(?i)\brule_project_earlier_mark\b|\bdispatch_rule_project_writing\s*\(`)
	var driven []catalogTrigger
	for _, trigger := range inventory.newTriggers {
		switch {
		case switchKeys[trigger.key()]:
		case priority[trigger.key()]:
			driven = append(driven, trigger)
		case !readsWriting.MatchString(trigger.source):
			t.Errorf("%s, a trigger the head holds and the base does not, is neither a priority trigger nor a switch trigger, and its function %s does not read writing (rule_project_earlier_mark or dispatch_rule_project_writing()) before it acts, so it is of none of the three kinds (P13)", trigger.key(), trigger.function)
		default:
			driven = append(driven, trigger)
		}
	}

	t.Run("each_switch_trigger_turns_the_copies_off_again", func(t *testing.T) {
		database := storetest.OpenCopiesOff(t)
		ctx := context.Background()
		drives := []struct {
			says   string
			before string
			write  string
		}{
			{"an earlier build's publish", "", `insert into public.dashboard_builds (build, entry, owner_lock_protocol) values ('rule-project-earlier-build', 'index.html', ` + strconv.Itoa(store.OwnerLockProtocol) + `)`},
			{"an earlier build's registration", "", `insert into public.server_processes (instance, signing_keys, heartbeat_at, owner_lock_protocol) values ('6a1c1a7e-0000-4000-8000-000000007591', '{fingerprint}', now(), ` + strconv.Itoa(store.OwnerLockProtocol) + `)`},
			{"the last graceful deregistration of this build",
				`insert into public.server_processes (instance, signing_keys, heartbeat_at, owner_lock_protocol, rule_project_writer) values ('6a1c1a7e-0000-4000-8000-000000007592', '{fingerprint}', now(), ` + strconv.Itoa(store.OwnerLockProtocol) + `, 1)`,
				`delete from public.server_processes where instance = '6a1c1a7e-0000-4000-8000-000000007592'`},
		}
		for _, drive := range drives {
			if drive.before != "" {
				if _, err := database.Pool.Exec(ctx, drive.before); err != nil {
					t.Errorf("%s: register this build's process first: %v", drive.says, err)
					continue
				}
			}
			before, writing, reading, err := markState(t, database)
			if err != nil {
				t.Errorf("%s: read the switch's state (rule_project_earlier_mark, rule_project_reading; P13): %v", drive.says, err)
				continue
			}
			if writing || reading {
				t.Errorf("%s: writing %t and reading %t before the write, on a database whose copies are off as migrated", drive.says, writing, reading)
				continue
			}
			err = pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, drive.write); err != nil {
					return err
				}
				locks, err := heldAdvisoryLocks(ctx, tx)
				if err != nil {
					return err
				}
				if locks == 0 {
					return errors.New("its writer holds no exclusive advisory lock after it: the trigger took no gate")
				}
				return nil
			})
			if err != nil {
				t.Errorf("%s with writing off: %v", drive.says, err)
				continue
			}
			after, writing, reading, err := markState(t, database)
			if err != nil {
				t.Errorf("%s: read the switch's state after it: %v", drive.says, err)
				continue
			}
			if after != before+1 || writing || reading {
				t.Errorf("%s with writing off: generation %d to %d, writing %t, reading %t; want generation moved once and both off", drive.says, before, after, writing, reading)
			}
		}
	})

	for _, trigger := range driven {
		drive, ok := writingOffDrives[trigger.key()]
		if !ok {
			t.Errorf("%s has no drive in writingOffDrives: each trigger of this change is driven with writing off, a second connection holding a row its function locks, and with writing on as its negative control (section 12's row on writing off)", trigger.key())
			continue
		}
		t.Run(trigger.key(), func(t *testing.T) {
			drive(t, storetest.OpenCopiesOff(t), false)
			database := storetest.OpenCopiesOff(t)
			if _, err := database.Pool.Exec(context.Background(), `update public.rule_project_earlier_mark set writing = true`); err != nil {
				t.Fatalf("turn writing on for the negative control: %v", err)
			}
			drive(t, database, true)
		})
	}
}

// sectionOneCopies are the names of the copies section 1 gives the tables of the class, which the
// negative controls of every_copy_reader_has_its_base_branch read before the head lists any.
var sectionOneCopies = map[string]bool{"rule_project": true, "target_rule_project": true, "from_rule_project": true, "to_rule_project": true, "check_rule_project": true, "from_check_rule_project": true, "to_check_rule_project": true, "source_rule_project": true, "from_source_rule_project": true, "to_source_rule_project": true}

// sqlStatement matches text that reads as SQL rather than a word of Go, such as a struct tag or a
// log key that names a column.
var sqlStatement = regexp.MustCompile(`(?i)\b(?:select|update|insert|delete|where|returning)\b`)

// graphstoreRepair matches graphstore's repair of its tuples' copies (section 5 rule 4).
var graphstoreRepair = regexp.MustCompile(`(?i)\bupdate\s+(?:public\.)?graph_tuples\b`)

// copyColumnNames is each copy dispatch_rule_project_columns lists for a table of the class.
func (i *ruleProjectInventory) copyColumnNames(t *testing.T) map[string]bool {
	t.Helper()
	names := map[string]bool{}
	for _, table := range i.class {
		copies, _ := i.copyColumns(t, table)
		for _, name := range copies {
			names[name] = true
		}
	}
	return names
}

// rawStatements is each SQL string of file, a literal or a chain of literals and constants as
// sourcetest.LiteralText renders it, with the function or the package-level value that holds it.
// Unlike sourcetest.SQLStatementsByFunction it keeps the string's own line breaks, so a line comment
// ends where the Go string's line does and the next line stays SQL.
func rawStatements(file *ast.File, constants map[string]string) []sourcetest.LocatedStatement {
	var statements []sourcetest.LocatedStatement
	locate := func(node ast.Node, function, value string) {
		ast.Inspect(node, func(visited ast.Node) bool {
			expression, ok := visited.(ast.Expr)
			if !ok {
				return true
			}
			text, ok := sourcetest.LiteralText(expression, file.Name.Name, constants)
			if !ok {
				return true
			}
			statements = append(statements, sourcetest.LocatedStatement{Function: function, Value: value, Statement: text})
			return false
		})
	}
	for _, declared := range file.Decls {
		switch declared := declared.(type) {
		case *ast.FuncDecl:
			locate(declared, declared.Name.Name, "")
		case *ast.GenDecl:
			for _, spec := range declared.Specs {
				names := ""
				if values, ok := spec.(*ast.ValueSpec); ok {
					for index, name := range values.Names {
						if index > 0 {
							names += ", "
						}
						names += name.Name
					}
				}
				locate(spec, "", names)
			}
		}
	}
	return statements
}

// The catalog supplies only names and ordinals of text[] inputs, not other arguments.
func (s sqlTokens) readsWithoutBaseBranch(copies map[string]bool, parameters []string) bool {
	return s.readsAny(copies) && !s.calls("dispatch_viewer_projects") && !s.calls("dispatch_rule_project_reading") &&
		!slices.ContainsFunc(parameters, func(parameter string) bool {
			for index := range s {
				previous := s.word(index - 1)
				if s.word(index) == parameter && (!strings.HasPrefix(parameter, "$") || !s[index].quoted) &&
					previous != "." && previous != "as" && previous != "from" && previous != "join" && previous != "with" &&
					s.word(index+1) != "." && s.word(index+1) != "(" {
					return true
				}
			}
			return false
		})
}

// readsAny reports whether the statement reads any of words: names one outside its string
// constants, other than as the output name of a null cast (`null::<type> as <word>`), which reads
// no copy. The asof shadows answer each column this change adds that way (section 8).
func (s sqlTokens) readsAny(words map[string]bool) bool {
	for index, token := range s {
		if token.str || !words[token.text] {
			continue
		}
		if s.word(index-1) == "as" && s.word(index-3) == "::" && s.word(index-4) == "null" {
			continue
		}
		return true
	}
	return false
}

// Copy-repair definitions are admitted only after every finite consumer, sink and execution
// role has passed the shared proof. The admission includes the exact source expression, so
// another read in the same file or caller still needs its base branch.
func copyReadersWithoutBaseBranch(sources []sourcetest.Source, constants map[string]string, copies map[string]bool, proved map[provedLookupRepairRead]bool) []string {
	var readers []string
	names := slices.Sorted(maps.Keys(copies))
	for _, source := range sources {
		path := filepath.ToSlash(source.Path)
		if strings.HasSuffix(path, "/"+ruleProjectFillFile) {
			continue
		}
		for _, located := range rawStatements(source.File, constants) {
			if proved[provedLookupRepairRead{site: ruleProjectSite(source.Path, located), expression: located.Statement}] {
				continue
			}
			if !sqlStatement.MatchString(located.Statement) || !slices.ContainsFunc(names, func(name string) bool { return projectMentionsWord(located.Statement, name) }) {
				continue
			}
			statements, err := sqlStatementsOf(located.Statement)
			if err != nil {
				readers = append(readers, fmt.Sprintf("%s (PostgreSQL's lexer cannot read it: %v)", ruleProjectSite(source.Path, located), err))
				continue
			}
			for _, statement := range statements {
				if statement.readsWithoutBaseBranch(copies, nil) {
					readers = append(readers, ruleProjectSite(source.Path, located)+": "+statement.String())
				}
			}
		}
	}
	return readers
}

// takeOutTheReadingTest is statement with each test of dispatch_rule_project_reading() made true.
var takeOutTheReadingTest = regexp.MustCompile(`(?i)\(\s*select\s+(?:public\.)?dispatch_rule_project_reading\(\)\s*\)|(?:public\.)?dispatch_rule_project_reading\(\)`)

// everyCopyReaderHasItsBaseBranch (P13): every reader of a copy takes the base's branch wherever the
// viewer's set is null or reading is off. Each SQL string of the module, read by the AST, and each
// function body of the head's pg_proc that names a copy, outside P4, P5 and every other trigger
// function, the lookups, dispatch_rule_project_columns, the fill's own file and graphstore's
// independently proved copy-repair expressions, also calls dispatch_viewer_projects(), names
// a parameter of type text[] that carries it, or calls dispatch_rule_project_reading() in the
// same statement, read by PostgreSQL's lexer (readsWithoutBaseBranch).
// Its negative controls include guards that only seem to stand by
// a read (in a block comment, in a line comment, in another statement of the same string, in a string
// constant), each of which must be named while a guarded read is not; and projectOfComment's
// statement with its test of reading taken out (section 9), which must name projectOfComment.
func everyCopyReaderHasItsBaseBranch(t *testing.T, inventory *ruleProjectInventory) {
	sources := sourcetest.ModuleSources(t)
	constants, err := sourcetest.StringConstants(sources)
	if err != nil {
		t.Fatalf("read the module's string constants: %v", err)
	}
	var proved map[provedLookupRepairRead]bool
	t.Run("graphstore_copy_repairs_are_owner_copy_writes", func(t *testing.T) {
		proved = checkLookupRepairConsumers(t, sources, constants)
	})
	t.Run("copy_repairs_without_their_proof_are_named", func(t *testing.T) {
		var repairSources []sourcetest.Source
		for _, source := range sources {
			if lookupRepairPath(source.Path) == lookupRepairDirectory+"/project_repair.go" {
				repairSources = append(repairSources, source)
			}
		}
		readers := copyReadersWithoutBaseBranch(repairSources, constants, sectionOneCopies, nil)
		for _, definition := range []string{"tupleProjectRepairRows", "blockNodeProjectRepairRows", "tupleProjectRepair", "blockNodeProjectRepair"} {
			if !slices.ContainsFunc(readers, func(reader string) bool {
				return strings.Contains(reader, " "+definition+":")
			}) {
				t.Fatalf("unproved repair %s was not named: %v", definition, readers)
			}
		}
	})
	t.Run("same_path_read_and_update_are_not_copy_repairs", func(t *testing.T) {
		if len(proved) == 0 {
			t.Fatal("the same-path control has no proved repair expressions to distinguish")
		}
		path := sourcetest.ModuleRoot + "/" + lookupRepairDirectory + "/project_repair.go"
		positions := token.NewFileSet()
		file, err := parser.ParseFile(positions, path, `package graphstore
func tupleProjectRepair() {
	_ = `+"`"+`update graph_tuples
		set from_rule_project = (select rule_project from comments)
		returning from_rule_project`+"`"+`
}
func blockNodeProjectRepair() {
	_ = `+"`"+`select rule_project, source_rule_project from graph_nodes`+"`"+`
}
`, 0)
		if err != nil {
			t.Fatalf("parse same-path copy-reader controls: %v", err)
		}
		readers := copyReadersWithoutBaseBranch([]sourcetest.Source{{Path: path, File: file, Positions: positions}}, constants, sectionOneCopies, proved)
		for _, function := range []string{"tupleProjectRepair", "blockNodeProjectRepair"} {
			if !slices.ContainsFunc(readers, func(reader string) bool {
				return strings.Contains(reader, " "+function+":")
			}) {
				t.Fatalf("same-path %s was admitted by another expression's proof: %v", function, readers)
			}
		}
	})
	t.Run("a_guard_outside_the_reads_statement_is_named", func(t *testing.T) {
		fixture := parseRuleProjectFixture(t, "copy_reader_controls.go.txt")
		named := map[string]bool{}
		for _, reader := range copyReadersWithoutBaseBranch([]sourcetest.Source{fixture}, constants, sectionOneCopies, nil) {
			for _, function := range []string{"guardInABlockComment", "guardInALineComment", "guardInASecondStatement", "guardInAStringConstant", "guardedRead", "shadowAlias", "aliasBesideARead"} {
				if strings.Contains(reader, " "+function+":") {
					named[function] = true
				}
			}
		}
		if want := []string{"aliasBesideARead", "guardInABlockComment", "guardInALineComment", "guardInASecondStatement", "guardInAStringConstant"}; !slices.Equal(slices.Sorted(maps.Keys(named)), want) {
			t.Fatalf("the reading of the Go SQL names %v in %s, want %v and neither guardedRead nor shadowAlias", slices.Sorted(maps.Keys(named)), fixture.Path, want)
		}
	})
	t.Run("only_the_typed_set_argument_guards_a_read", func(t *testing.T) {
		for _, function := range []struct {
			name, parameter, ordinal, other string
		}{
			{"dispatch_block_address_visible", "viewer_projects", "$2", "$1"},
			{"dispatch_bm25_item_matches_for_projects", "p_viewer_projects", "$6", "$5"},
		} {
			catalog, found := inventory.head.function(function.name)
			if !found {
				t.Fatalf("no function %s for the typed-argument control", function.name)
			}
			for _, control := range []struct {
				name, sql string
				want      bool
			}{
				{"named input", "select rule_project from comments where " + function.parameter + " is not null", false},
				{"positional input", "select rule_project from comments where " + function.ordinal + " is not null", false},
				{"non-array input", "select rule_project from comments where " + function.other + " is not null", true},
				{"another ordinal", "select rule_project from comments where " + function.ordinal + "0 is not null", true},
				{"qualified column", "select c.rule_project from comments c where c." + function.parameter + " is not null", true},
				{"output alias", "select rule_project as " + function.parameter + " from comments", true},
				{"relation name", "select rule_project from " + function.parameter, true},
				{"quoted ordinal", "select rule_project, \"" + function.ordinal + "\" from comments", true},
				{"comment", "select rule_project from comments /* " + function.ordinal + " */", true},
				{"string", "select rule_project, '" + function.ordinal + "' from comments", true},
				{"second statement", "select rule_project from comments; select " + function.ordinal, true},
				{"no set", "select rule_project from comments", true},
			} {
				t.Run(function.name+"/"+control.name, func(t *testing.T) {
					statements, err := sqlStatementsOf(control.sql)
					if err != nil {
						t.Fatal(err)
					}
					got := slices.ContainsFunc(statements, func(statement sqlTokens) bool {
						return statement.readsWithoutBaseBranch(sectionOneCopies, catalog.textArrayParameters)
					})
					if got != control.want {
						t.Errorf("unguarded read = %t, want %t: %s (text[] references %v)", got, control.want, control.sql, catalog.textArrayParameters)
					}
				})
			}
		}
	})
	if !inventory.requireCopyColumnsFunction(t) {
		t.Errorf("projectOfComment's negative control has no copy to read: the head lists none")
		return
	}
	copies := inventory.copyColumnNames(t)
	if len(copies) == 0 {
		t.Errorf("%s lists no copy for any table of the class, so no reader of a copy can be held", copyColumnsFunction)
		return
	}

	t.Run("projectOfComment_without_its_reading_test_is_named", func(t *testing.T) {
		var statement string
		for _, source := range sources {
			if !strings.HasSuffix(filepath.ToSlash(source.Path), "/internal/dispatch/api/project_scope.go") {
				continue
			}
			for _, located := range rawStatements(source.File, constants) {
				statements, err := sqlStatementsOf(located.Statement)
				if located.Function == "projectOfComment" && err == nil && slices.ContainsFunc(statements, func(read sqlTokens) bool {
					return read.namesAny(copies) && read.calls("dispatch_rule_project_reading")
				}) {
					statement = located.Statement
				}
			}
		}
		if statement == "" {
			t.Fatal("projectOfComment (api/project_scope.go) reads no copy behind dispatch_rule_project_reading() (section 9, T5), so the negative control has no test of reading to take out")
		}
		taken := takeOutTheReadingTest.ReplaceAllString(statement, "true")
		file, err := parser.ParseFile(token.NewFileSet(), "project_scope_without_its_reading_test.go",
			"package api\nfunc projectOfComment() { _ = "+strconv.Quote(taken)+" }\n", 0)
		if err != nil {
			t.Fatalf("parse projectOfComment's statement with its test of reading taken out: %v", err)
		}
		readers := copyReadersWithoutBaseBranch([]sourcetest.Source{{Path: "project_scope_without_its_reading_test.go", File: file}}, constants, copies, nil)
		if len(readers) != 1 || !strings.Contains(readers[0], "projectOfComment") {
			t.Fatalf("with its test of reading taken out, projectOfComment's statement is named as %v, want projectOfComment named", readers)
		}
	})

	for _, reader := range copyReadersWithoutBaseBranch(sources, constants, copies, proved) {
		t.Errorf("%s reads a copy, and its statement calls neither dispatch_viewer_projects() nor dispatch_rule_project_reading(): while reading is off it would read a copy the fill has not set (P13)", reader)
	}
	lookups := inventory.head.lookups()
	for _, function := range inventory.head.functions {
		if function.returnsTrigger || function.name == copyColumnsFunction {
			continue
		}
		if _, lookup := lookups[function.name]; lookup {
			continue
		}
		statements, err := sqlStatementsOf(function.source)
		if err != nil {
			t.Errorf("function %s(%s)'s body cannot be read by PostgreSQL's lexer: %v", function.name, function.identity, err)
			continue
		}
		for _, statement := range statements {
			if statement.readsWithoutBaseBranch(copies, function.textArrayParameters) {
				t.Errorf("function %s(%s) reads a copy in a statement that calls neither dispatch_viewer_projects() nor dispatch_rule_project_reading() and names no parameter of type text[] that carries the set (P13): %s",
					function.name, function.identity, statement)
			}
		}
	}
}

// switchTables are the two tables of P13's switch: the mark, whose writing and generation an arrival
// sets, and the reading row.
var switchTables = map[string]bool{"rule_project_earlier_mark": true, "rule_project_reading": true}

// setClause is one SET of a statement: the table it updates (an upsert's update arm updates its
// insert's table) and the index of its SET token.
type setClause struct {
	table string
	set   int
}

// setClauses is each SET of the statement, an UPDATE's and an upsert's update arm's; a row lock's
// FOR UPDATE or FOR NO KEY UPDATE sets nothing.
func (s sqlTokens) setClauses() []setClause {
	var clauses []setClause
	insert := ""
	for index := range s {
		switch s.word(index) {
		case "insert":
			if s.word(index+1) == "into" {
				insert, _ = s.relationAt(index + 2)
			}
		case "update":
			switch s.word(index - 1) {
			case "for", "key":
				continue
			case "do":
				if s.word(index+1) == "set" {
					clauses = append(clauses, setClause{table: insert, set: index + 1})
				}
				continue
			}
			table, next := s.relationAt(index + 1)
			if s.word(next) == "as" {
				next += 2
			} else if s.word(next) != "set" {
				next++
			}
			if table != "" && s.word(next) == "set" {
				clauses = append(clauses, setClause{table: table, set: next})
			}
		}
	}
	return clauses
}

// updates is each table the statement updates (setClauses), with the index of its first SET.
func (s sqlTokens) updates() map[string]int {
	tables := map[string]int{}
	for _, clause := range s.setClauses() {
		if _, seen := tables[clause.table]; !seen {
			tables[clause.table] = clause.set
		}
	}
	return tables
}

// enclosed is the statement part with each pair of parentheses that holds the whole of it taken off.
func (s sqlTokens) enclosed() sqlTokens {
	for len(s) >= 2 && s.word(0) == "(" && s.word(len(s)-1) == ")" &&
		!slices.ContainsFunc(s[1:len(s)-1], func(token sqlToken) bool { return token.depth <= s[0].depth }) {
		s = s[1 : len(s)-1]
	}
	return s
}

// isTrue reports whether a value is the boolean constant true, in parentheses or cast to boolean.
func (s sqlTokens) isTrue() bool {
	s = s.enclosed()
	switch len(s) {
	case 1:
		return s.word(0) == "true"
	case 3:
		return s.word(0) == "true" && s.word(1) == "::" && (s.word(2) == "boolean" || s.word(2) == "bool")
	}
	return false
}

// assigned is a SET value split into the values of its targets, in order: the value itself for one
// target, and for several the elements of a parenthesized row (ROW optional) at depth base; nil
// where the value is no such row (a sub-select's row, for one), so no target's value is known.
func (s sqlTokens) assigned(targets, base int) []sqlTokens {
	if targets == 1 {
		return []sqlTokens{s}
	}
	if s.word(0) == "row" {
		s = s[1:]
	}
	if len(s) < 2 || s.word(0) != "(" || s.word(len(s)-1) != ")" || s[0].depth != base ||
		slices.ContainsFunc(s[1:len(s)-1], func(token sqlToken) bool { return token.depth <= base }) {
		return nil
	}
	var elements []sqlTokens
	start := 1
	for index := 1; index < len(s)-1; index++ {
		if s.word(index) == "," && s[index].depth == base+1 {
			elements = append(elements, s[start:index])
			start = index + 1
		}
	}
	elements = append(elements, s[start:len(s)-1])
	if len(elements) != targets {
		return nil
	}
	if elements[0].word(0) == "select" {
		return nil
	}
	return elements
}

// assignmentsTurnOff reads the SET list that starts at index, at parenthesis depth base, target by
// target, and reports whether one targets generation, in any spelling of its value, or writing or
// reading with a value that is anything but the constant true.
func (s sqlTokens) assignmentsTurnOff(index, base int) bool {
	for index < len(s) {
		var targets []string
		if s.word(index) == "(" {
			for index++; index < len(s) && !(s.word(index) == ")" && s[index].depth == base); index++ {
				if word := s.word(index); word != "," {
					targets = append(targets, word)
				}
			}
			index++
		} else {
			targets = append(targets, s.word(index))
			index++
		}
		for index < len(s) && s.word(index) != "=" {
			if s[index].depth < base {
				return false
			}
			index++
		}
		index++
		start := index
		for index < len(s) && s[index].depth >= base {
			if word := s.word(index); s[index].depth == base && (word == "," || word == "where" || word == "from" || word == "returning") {
				break
			}
			index++
		}
		values := s[start:index].assigned(len(targets), base)
		for place, target := range targets {
			switch target {
			case "generation":
				return true
			case "writing", "reading":
				if values == nil || !values[place].isTrue() {
					return true
				}
			}
		}
		if index >= len(s) || s.word(index) != "," || s[index].depth != base {
			return false
		}
		index++
	}
	return false
}

// turnsTheCopiesOff reports whether the statement turns R1's copies off (section 6): a SET of a
// switch table (switchTables) that targets generation, or writing or reading with any value but true
// (assignmentsTurnOff), read by PostgreSQL's lexer target by target, so a spelling such as
// `reading = (false)`, `(writing, generation) = (false, generation + 1)` or `generation = 1 +
// generation` is read as what it does.
func (s sqlTokens) turnsTheCopiesOff() bool {
	return slices.ContainsFunc(s.setClauses(), func(clause setClause) bool {
		return switchTables[clause.table] && s.assignmentsTurnOff(clause.set+1, s[clause.set].depth)
	})
}

// copiesTurnedOff is each statement of sources that turns the copies off, and each string that
// names a switch table and that PostgreSQL's lexer cannot read. store/storetest is left out: it is
// test support that only tests import, and its WithCopiesOff turns the copies off for a fixture's
// write as the browser suite's reset does (plan section 12), which no server statement does.
func copiesTurnedOff(sources []sourcetest.Source, constants map[string]string) []string {
	var sites []string
	for _, source := range sources {
		if strings.Contains(filepath.ToSlash(source.Path), "/internal/dispatch/store/storetest/") {
			continue
		}
		for _, located := range rawStatements(source.File, constants) {
			if !projectMentionsWord(located.Statement, "rule_project_earlier_mark") && !projectMentionsWord(located.Statement, "rule_project_reading") {
				continue
			}
			statements, err := sqlStatementsOf(located.Statement)
			if err != nil {
				sites = append(sites, fmt.Sprintf("%s (PostgreSQL's lexer cannot read it: %v)", ruleProjectSite(source.Path, located), err))
				continue
			}
			if slices.ContainsFunc(statements, sqlTokens.turnsTheCopiesOff) {
				sites = append(sites, ruleProjectSite(source.Path, located))
			}
		}
	}
	return sites
}

// onlyTheArrivalsTurnTheCopiesOff (section 6, "Arrivals"): no server statement turns the copies off
// but the two arrival triggers and the trigger at the last graceful deregistration. Each SQL string
// of the module outside its tests, read by the AST (the browser suite's reset is outside the module),
// and each statement of each function body of the head's pg_proc but those three triggers'
// functions, turns nothing off (turnsTheCopiesOff); and each of the three is held, its function
// turning the copies off. Its negative control is a fixture file of the module that turns them off in
// each spelling of a SET, which must be named function by function, beside one that turns them on as
// the fill does, which must not.
func onlyTheArrivalsTurnTheCopiesOff(t *testing.T, inventory *ruleProjectInventory) {
	sources := sourcetest.ModuleSources(t)
	constants, err := sourcetest.StringConstants(sources)
	if err != nil {
		t.Fatalf("read the module's string constants: %v", err)
	}
	t.Run("a_statement_that_turns_the_copies_off_is_named", func(t *testing.T) {
		fixture := parseRuleProjectFixture(t, "turns_the_copies_off.go.txt")
		var named []string
		for _, site := range copiesTurnedOff([]sourcetest.Source{fixture}, constants) {
			named = append(named, strings.TrimPrefix(site, fixture.Path+" "))
		}
		slices.Sort(named)
		want := []string{"raiseGenerationFromTheLeft", "turnOffInAnUpsert", "turnOffThroughQuotedNames", "turnOffWithARowOfTargets", "turnReadingOffInParentheses", "turnTheCopiesOff"}
		if !slices.Equal(named, want) {
			t.Fatalf("the reading of the Go SQL names %v in %s, want %v, and not turnTheCopiesOnAsTheFillDoes", named, fixture.Path, want)
		}
	})
	for _, site := range copiesTurnedOff(sources, constants) {
		t.Errorf("%s turns R1's copies off (it sets writing or reading to anything but true, or sets generation), which no statement of the module but the two arrival triggers and the trigger at the last graceful deregistration does (section 6)", site)
	}
	allowed := map[string]bool{}
	for index, trigger := range inventory.heldSwitchTriggers() {
		if trigger == nil {
			t.Errorf("the head holds no %s (section 6, \"Arrivals\"), the one kind of statement that may turn the copies off", switchTriggers[index].says)
			continue
		}
		allowed[trigger.function] = true
		function, _ := inventory.head.function(trigger.function)
		statements, err := sqlStatementsOf(function.source)
		if err != nil || !slices.ContainsFunc(statements, sqlTokens.turnsTheCopiesOff) {
			t.Errorf("%s's function %s turns nothing off: it sets neither writing nor reading false and moves no generation (section 6; lexer: %v)", trigger.key(), trigger.function, err)
		}
	}
	for _, function := range inventory.head.functions {
		if allowed[function.name] {
			continue
		}
		statements, err := sqlStatementsOf(function.source)
		if err != nil {
			t.Errorf("function %s(%s)'s body cannot be read by PostgreSQL's lexer: %v", function.name, function.identity, err)
			continue
		}
		for _, statement := range statements {
			if statement.turnsTheCopiesOff() {
				t.Errorf("function %s(%s) turns R1's copies off, which only the two arrival triggers and the trigger at the last graceful deregistration do (section 6): %s",
					function.name, function.identity, statement)
			}
		}
	}
}

// ownerFunctionsOfACopiedRow is section 9's list of the F3 functions: the owner functions whose
// per-row test a migration of this change writes in the copy form.
var ownerFunctionsOfACopiedRow = []string{
	"dispatch_ask_matches", "dispatch_comment_matches", "dispatch_decision_actor_relations",
	"dispatch_document_matches", "dispatch_document_version_event", "dispatch_issue_links_at_url",
	"dispatch_issue_message_matches", "dispatch_issues_naming_blocker", "dispatch_issues_naming_parent",
	"dispatch_open_approval_asks", "dispatch_person_answer_events", "dispatch_person_ask_replies",
	"dispatch_person_direct_roots", "dispatch_person_words_to", "dispatch_person_words_to_at_cut",
	"dispatch_post_created_event", "dispatch_pull_request_head_of", "dispatch_pull_request_heads_at_commit",
	"dispatch_pull_request_heads_in_repo", "dispatch_pull_request_heads_merged_from",
	"dispatch_session_failed_deliveries", "dispatch_session_failed_deliveries_at_cut", "dispatch_session_last_event",
}

// ownerFunctionsOutsideTheClass are owner functions of the same form whose tables are outside the
// class or that are internal policy helpers rather than standalone owner readers (section 12's R3 row).
var ownerFunctionsOutsideTheClass = map[string]string{
	"dispatch_issue_matches":        "it reads issues, a table of class P, outside R1's class",
	"dispatch_text_version_matches": "it reads search_text_versions, a table of class P, outside R1's class",
}

// basePolicySubhelpers are security-definer base visibility helpers called inside other policy
// functions (so pg_depend of pg_policy does not list them directly), not standalone F3 owner reads.
var basePolicySubhelpers = map[string]string{
	"dispatch_message_source_visible": "called inside dispatch_message_row_visible, dispatch_node_visible and dispatch_event_row_visible as a policy helper",
}

// TestAPrivateProjectAddsNoCallForEachRow (c-one-comparison): with one project private, no read of
// a table of R1's class calls a visibility function for each row that holds its project. Its other
// subtests are T6's; this one is T1's.
func TestAPrivateProjectAddsNoCallForEachRow(t *testing.T) {
	t.Parallel()
	testRuleProjectPolicyCalls(t)
	t.Run("every_owner_function_of_a_copied_row_is_listed", func(t *testing.T) {
		t.Parallel()
		everyOwnerFunctionOfACopiedRowIsListed(t, openRuleProjectInventory(t))
	})
}

// everyOwnerFunctionOfACopiedRowIsListed (section 12's R3 row): every security definer function of
// the base that no policy calls (pg_depend of the policies), whose body reads a table of the class
// and calls a function of the kind "a parent's project" or dispatch_sees_project, is in section 9's
// list, and each function of that list is such a function; dispatch_issue_matches and
// dispatch_text_version_matches, which read tables outside the class, are not. And each function of
// the list is the head's in the copy form section 9 writes, its per-row test reading
// dispatch_viewer_projects().
func everyOwnerFunctionOfACopiedRowIsListed(t *testing.T, inventory *ruleProjectInventory) {
	calledByAPolicy := map[string]bool{}
	for _, policy := range inventory.base.policies {
		for _, function := range policy.functions {
			calledByAPolicy[function] = true
		}
	}
	var rules []string
	for name, kind := range policyFunctionKinds {
		if kind == kindParentProject || kind == kindProjectRule {
			rules = append(rules, regexp.QuoteMeta(name))
		}
	}
	slices.Sort(rules)
	callsARule := regexp.MustCompile(`(?i)\b(?:public\.)?(?:` + strings.Join(rules, "|") + `)\s*\(`)
	var tables []string
	for _, table := range inventory.class {
		if _, left := leftOutOfTheClass[table]; !left {
			tables = append(tables, regexp.QuoteMeta(table))
		}
	}
	readsAClassTable := regexp.MustCompile(`(?i)\b(?:from|join)\s+(?:public\.)?(?:` + strings.Join(tables, "|") + `)\b`)
	selected := map[string]bool{}
	for _, function := range inventory.base.functions {
		if _, subhelper := basePolicySubhelpers[function.name]; subhelper {
			continue
		}
		if function.definer && !calledByAPolicy[function.name] && readsAClassTable.MatchString(function.source) && callsARule.MatchString(function.source) {
			selected[function.name] = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(selected)) {
		if !slices.Contains(ownerFunctionsOfACopiedRow, name) {
			t.Errorf("%s, a security definer function of the base that no policy calls, reads a table of the class and calls a rule of a row's parent, and section 9's list does not hold it, so no migration writes its per-row test in the copy form", name)
		}
	}
	for _, name := range ownerFunctionsOfACopiedRow {
		if !selected[name] {
			t.Errorf("section 9's list holds %s, which at the base is no security definer function that no policy calls, reads a table of the class and calls a rule of a row's parent", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(ownerFunctionsOutsideTheClass)) {
		if _, ok := inventory.base.function(name); !ok {
			t.Errorf("the base holds no %s, which the list leaves out because %s", name, ownerFunctionsOutsideTheClass[name])
		} else if selected[name] {
			t.Errorf("%s is read as an owner function of a copied row, where %s", name, ownerFunctionsOutsideTheClass[name])
		}
	}
	for _, name := range ownerFunctionsOfACopiedRow {
		function, ok := inventory.head.function(name)
		if !ok || !projectMentionsWord(function.source, "dispatch_viewer_projects") {
			t.Errorf("%s at the head does not read dispatch_viewer_projects() in its per-row test, the copy form section 9's migration (5) writes for each function of the list", name)
		}
	}
}
