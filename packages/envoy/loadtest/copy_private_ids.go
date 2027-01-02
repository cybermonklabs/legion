package main

import (
	"cmp"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

var copyIDNoWord = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}|[0-9]{4}-[0-9]{2}-[0-9]{2}[Tt ][0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]+)?(?:[Zz]|[+-][0-9]{2}(?::?[0-9]{2})?)?`)

var copyIDHex = regexp.MustCompile(`^[0-9a-f]{7,}$`)

var (
	copyURLEscape = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)
	copyLoginWord = regexp.MustCompile(`%[0-9A-Fa-f]{2}|[\pL\p{Nd}]+`)
)

// copyURLMarks holds the marks of a login that a URL can hold escaped.
var copyURLMarks = map[string]string{"%40": "@", "%2b": "+", "%27": "'"}

const (
	copyLoginValue   = `%[1]s`
	copyLoginList    = `array_to_string(%[1]s, ' ')`
	copyLoginActor   = `case when %[1]s ->> 'kind' = 'user' then %[1]s ->> 'id' end, %[1]s ->> 'owner'`
	copyLoginActors  = `jsonb_path_query_array(%[1]s, '$[*] ? (@.kind == "user").id'), jsonb_path_query_array(%[1]s, '$[*].owner')`
	copyLoginActorID = `case when t.actor_kind = 'user' then %[1]s end`
	copyLoginParties = `regexp_replace(array_to_string(%[1]s, ' '), '\mperson:|\msession:\S*', '', 'g')`
	copyLoginReviews = `jsonb_path_query_array(%[1]s, '$.**.login'), jsonb_path_query_array(%[1]s, '$.**.reviewer')`
	copyLoginOwners  = `regexp_replace(%[1]s, '(^|\s)[^@\s]+(?=\s|$)', ' ', 'g')`
	// A request key's owner is a person's login, or else a delegation, a CI run, a service or the agents'
	// shared token (the server's requestKeyLogin).
	copyLoginKeyOwner = `case when strpos(%[1]s, ':') = 0 and %[1]s <> 'agent-token' then %[1]s end`
)

// copyLogins names, by table, each column that holds a person's login, with the SQL of the logins
// in it; a rule's ActorCols hold actors (copyLoginActor) where it names no other form, and
// copyAnswerers holds the rest. The id rule compares these logins whole and without regard to case,
// as the server does (model.CanonicalLogin), and any other word as it is written.
var copyLogins = map[string]map[string]string{
	"access_group_members":            {"person": copyLoginValue},
	"access_groups":                   {"owner": copyLoginValue},
	"answer_agreements":               {"login": copyLoginValue},
	"architecture_sources":            {"created_by": copyLoginActor},
	"artifact_versions":               {"authors": copyLoginActors},
	"asks":                            {"asked_of": copyLoginValue, "asked_of_by": copyLoginValue},
	"broadcasts":                      {"author": copyLoginActor},
	"ci_check_maps":                   {"status_creator_login": copyLoginValue},
	"core_outage_items":               {"assignee": copyLoginValue},
	"decision_keeps":                  {"kept_by": copyLoginValue},
	"delivery_pull_requests":          {"author": copyLoginValue},
	"delivery_session_groups":         {"created_by": copyLoginActor, "updated_by": copyLoginActor},
	"delivery_settings":               {"population_authors": copyLoginList, "updated_by": copyLoginActor},
	"deploys":                         {"recorded_by": copyLoginActor},
	"doc_pending_authors":             {"actor": copyLoginActor, "actor_id": copyLoginActorID},
	"doc_settlements_pending":         {"last_actor": copyLoginActor, "last_person": copyLoginActor},
	"graph_nodes":                     {"id": `case when t.kind = 'person' then %[1]s end`, "parties": copyLoginParties},
	"graph_tuples":                    {"from_id": `case when t.from_kind = 'person' then %[1]s end`, "to_id": `case when t.to_kind = 'person' or t.kind = 'recorded_as' then %[1]s end`},
	"issues":                          {"assignee": copyLoginValue},
	"item_person_mentions":            {"login": copyLoginValue},
	"legion_settings":                 {"created_by": copyLoginActor},
	"merge_window_code_owners":        {"content": copyLoginOwners},
	"near_copy_checks":                {"actor_id": copyLoginActorID},
	"new_issue_settings":              {"updated_by": copyLoginActor},
	"people":                          {"email": copyLoginValue, "name": copyLoginValue},
	"priority_nodes":                  {"attributes": `%[1]s ->> 'owner'`, "made_by": copyLoginActor},
	"priority_tuples":                 {"to_id": `case when t.to_kind = 'person' or t.kind = 'owner' then %[1]s end`},
	"project_access":                  {"added_by": copyLoginActor, "principal": `case when t.principal_kind = 'person' then %[1]s end`},
	"project_access_changes":          {"owner": copyLoginValue, "principal": copyLoginValue},
	"project_privacy_preparations":    {"asked_by": copyLoginValue},
	"projects":                        {"default_assignee": copyLoginValue, "owner": copyLoginValue},
	"pull_request_heads":              {"pull_request_author": copyLoginValue},
	"pull_request_reviews":            {"reviewer": copyLoginValue},
	"pull_request_window_facts":       {"approval_history": copyLoginReviews},
	"related_checks":                  {"actor_id": copyLoginActorID},
	"repo_projects":                   {"created_by": copyLoginActor},
	"search_records":                  {"caller_id": `case when t.caller_kind <> 'session' then %[1]s end`},
	"session_owners":                  {"login": copyLoginValue},
	"spec_sources":                    {"created_by": copyLoginActor},
	"user_agent_pin":                  {"login": copyLoginValue},
	"user_agent_read":                 {"login": copyLoginValue},
	"user_agent_reply_read":           {"login": copyLoginValue},
	"user_agent_state":                {"login": copyLoginValue},
	"user_agent_thread_dismissed":     {"login": copyLoginValue},
	"user_ask_snooze":                 {"login": copyLoginValue},
	"user_document_reads":             {"login": copyLoginValue},
	"user_issue_state":                {"login": copyLoginValue},
	"user_threads":                    {"login": copyLoginValue},
	"workflow_run_report_acceptances": {"key_owner": copyLoginKeyOwner},
	"workflow_run_report_refusals":    {"key_owner": copyLoginKeyOwner},
	"workflow_task_pull_requests":     {"original_author": copyLoginValue},
	"write_suggestions":               {"actor_id": copyLoginActorID},
}

// copyOneReader names the tables whose row only the person it names may read, on public content too.
// So such a row proves no login public, and the id rule replaces a private login in it whatever the
// row belongs to.
var copyOneReader = map[string]bool{
	"answer_agreements":   true,
	"user_ask_snooze":     true,
	"user_document_reads": true,
	"user_issue_state":    true,
	"user_threads":        true,
}

// copySettingsLogins names the tables whose logins are settings of the server: such a row shows no
// member who wrote what, so a login that stands in no row but these is private.
var copySettingsLogins = map[string]bool{"ci_check_maps": true, "delivery_settings": true}

// copyServerLogins holds the GitHub logins that are public without a row that proves it: the App that
// the server itself writes as, and GitHub's own.
var copyServerLogins = map[string]bool{brokertokens.WriterAppSlug: true, "github-actions": true}

// copyGitHubLogins names the tables whose copyLogins columns of these forms hold GitHub logins, which can
// be one word: copyLoginValue, copyLoginList and copyLoginReviews.
var copyGitHubLogins = map[string]bool{
	"ci_check_maps":               true,
	"delivery_pull_requests":      true,
	"delivery_settings":           true,
	"pull_request_heads":          true,
	"pull_request_reviews":        true,
	"pull_request_window_facts":   true,
	"workflow_task_pull_requests": true,
}

// copyLoginProof names, by table, the SQL of the rows that prove each login they hold public: those the
// server shows to other members because of a visible issue, document, event, comment or graph node, and
// those whom a visible ask, comment or message mentions: its text names the person, and its event lists
// nobody who may not see the project. A row of any other table proves nothing, nor does a node of a
// person, session, role or page or a tuple from one, which the server writes beside every author whoever
// may read what they wrote (graphstore.AuthorFacts). The id rule rewrites a private login in those rows too.
var copyLoginProof = map[string]string{
	"artifact_versions":    "true",
	"artifacts":            "true",
	"asks":                 "true",
	"comments":             "true",
	"events":               "true",
	"graph_nodes":          "t.kind not in ('person', 'session', 'role', 'page')",
	"graph_tuples":         "t.from_kind not in ('person', 'session', 'role', 'page')",
	"issues":               "true",
	"item_person_mentions": "true",
	"messages":             "true",
	"priority_nodes":       "true",
	"priority_tuples":      "true",
	"search_records":       "true",
	"workflow_nodes":       "true",
	"workflow_tuples":      "true",
}

// copyEventLogins is the SQL of the people whom an event's payload names to everybody who may read the
// event and whom no other row need name: the assignee of an issue or of a project's unowned work, whom an
// ask is of and who said so, and everybody whose Inbox the write can move. In any other field the server
// puts only this event's actor, an earlier event's, or a person whom a row of copyLoginProof holds. The
// payload's prose can name anybody, as each public text can, and proves nothing.
const copyEventLogins = `case when starts_with(t.type, 'issue.') or t.type = 'settings.project_default_assignee.updated' then t.payload ->> 'assignee' end,
	case when starts_with(t.type, 'ask.') then concat_ws(' ', t.payload ->> 'asked_of', t.payload ->> 'asked_of_by') end,
	t.payload ->> 'thread_logins'`

// copyNamedLogins names, by table, the SQL of a login that a row names and never proves public: the author
// that somebody searched for, whom nothing else on the server need name.
var copyNamedLogins = map[string]string{
	"search_records": "t.filters ->> 'author'",
}

// copyIDTable is a table whose words the id rule reads and rewrites. Its private rows, where it has a
// rule for them, give the words that may be replaced. Any other row of a table that holds private rows
// proves its words public. A search record's rule knows private projects and no item that only its author
// sees, so search_records does not hold: a record that is not private proves its caller's login alone.
type copyIDTable struct {
	name            string
	columns         []copyRepoColumn
	holds           bool
	private, public string
}

// copyPrivateIDs holds the made-up word of each private word; the spellings of one word in several
// letter cases share it, each in its own case. logins holds the made-up login of each private one, both
// in lower case, and of its name alone where that has several words and is no public login's.
type copyPrivateIDs struct {
	seed      uint64
	keep      map[string]bool
	words     map[string]string
	logins    map[string]string
	keys      map[string]string
	taken     map[string]bool
	roles     map[string]string
	roleOrder []string
}

type copyForeignKey struct {
	table, ref string
	cols, refs []string
}

func (f copyForeignKey) name() string {
	return fmt.Sprintf("%s(%s) -> %s(%s)", f.table, strings.Join(f.cols, ", "), f.ref, strings.Join(f.refs, ", "))
}

func (f copyForeignKey) on(child, parent string) string {
	on := make([]string, len(f.cols))
	for i := range f.cols {
		on[i] = fmt.Sprintf("%s.%s = %s.%s", parent, quoteIdent(f.refs[i]), child, quoteIdent(f.cols[i]))
	}
	return strings.Join(on, " and ")
}

type copyIDSchema struct {
	projectCols, issueCols map[string][]string
	fks                    map[string][]copyForeignKey
	parted                 map[string]bool
	nodes                  map[string]string
}

func readCopyIDSchema(ctx context.Context, pool *store.Pool) (*copyIDSchema, error) {
	s := &copyIDSchema{projectCols: map[string][]string{}, issueCols: map[string][]string{}, fks: map[string][]copyForeignKey{}, parted: map[string]bool{}, nodes: nodeTuples()}
	rows, err := pool.Query(ctx, `
		select c.conrelid::regclass::text, c.confrelid::regclass::text,
			array_agg(a.attname::text order by k.ord), array_agg(af.attname::text order by k.ord)
		from pg_constraint c
		cross join lateral unnest(c.conkey, c.confkey) with ordinality as k(col, fcol, ord)
		join pg_attribute a on a.attrelid = c.conrelid and a.attnum = k.col
		join pg_attribute af on af.attrelid = c.confrelid and af.attnum = k.fcol
		where c.contype = 'f' and c.connamespace = 'public'::regnamespace and c.conparentid = 0
		group by c.oid, c.conrelid, c.confrelid
		order by 1, 2, 3`)
	if err != nil {
		return nil, fmt.Errorf("read the foreign keys: %w", err)
	}
	var f copyForeignKey
	if _, err := pgx.ForEachRow(rows, []any{&f.table, &f.ref, &f.cols, &f.refs}, func() error {
		s.fks[f.table] = append(s.fks[f.table], f)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the foreign keys: %w", err)
	}
	rows, err = pool.Query(ctx, `select c.relname::text from pg_class c where c.relnamespace = 'public'::regnamespace and c.relispartition`)
	if err != nil {
		return nil, fmt.Errorf("read the partitions: %w", err)
	}
	parts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the partitions: %w", err)
	}
	for _, p := range parts {
		s.parted[p] = true
	}
	rows, err = pool.Query(ctx, `select table_name::text, column_name::text from information_schema.columns
		where table_schema = 'public' order by 1, 2`)
	if err != nil {
		return nil, fmt.Errorf("read the owner columns: %w", err)
	}
	present := map[string]map[string]bool{}
	add := func(cols map[string][]string, table, column string) {
		if column != "" && present[table][column] && !s.parted[table] && !slices.Contains(cols[table], column) {
			cols[table] = append(cols[table], column)
		}
	}
	var table, column string
	if _, err := pgx.ForEachRow(rows, []any{&table, &column}, func() error {
		if slices.Contains(copyEmptyOf(table), column) {
			return nil
		}
		if present[table] == nil {
			present[table] = map[string]bool{}
		}
		present[table][column] = true
		if column == "issue_key" {
			add(s.issueCols, table, column)
		} else if column == "project" || column == "project_key" {
			add(s.projectCols, table, column)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the owner columns: %w", err)
	}
	for _, table := range slices.Sorted(maps.Keys(copyRules)) {
		rule := copyRules[table]
		if present[table] == nil {
			continue
		}
		if rule.Table == copyRuleReplicate || rule.Table == copyRuleGlobal {
			for _, column := range []string{rule.ProjectKeyCol, rule.IssueKeyCol} {
				if column != "" && !present[table][column] {
					return nil, fmt.Errorf("read the owner columns: missing declared owner %s.%s", table, column)
				}
			}
		}
		add(s.projectCols, table, rule.ProjectKeyCol)
		add(s.issueCols, table, rule.IssueKeyCol)
	}
	add(s.projectCols, "projects", "key")
	return s, nil
}

func (s *copyIDSchema) holdsPrivateRows(table string, seen map[string]bool) bool {
	return s.private(table, "t", 0, seen) != "false"
}

func withTable(seen map[string]bool, table string) map[string]bool {
	out := map[string]bool{table: true}
	maps.Copy(out, seen)
	return out
}

func (s *copyIDSchema) private(table, alias string, depth int, seen map[string]bool) string {
	seen = withTable(seen, table)
	var privates []string
	if rule := strings.TrimSpace(copyRules[table].PrivateScrubWhere); rule != "" {
		if alias != "t" {
			rule = fmt.Sprintf("exists (select 1 from (select %s.*) t where %s)", alias, rule)
		}
		privates = append(privates, "("+rule+")")
	}
	for _, col := range s.projectCols[table] {
		privates = append(privates, alias+"."+quoteIdent(col)+" = any($1::text[])")
	}
	for _, col := range s.issueCols[table] {
		c, i := alias+"."+quoteIdent(col), fmt.Sprintf("i%d", depth)
		privates = append(privates, fmt.Sprintf(`exists (select 1 from issues %[1]s where %[1]s.key = %[2]s and (%[1]s.project_key = any($1::text[])
			or exists (select 1 from graph_nodes gi where gi.kind = 'issue' and gi.id = %[1]s.key and gi.visibility = 'author')))`, i, c))
	}
	if tuples, ok := s.nodes[table]; ok {
		privates = append(privates, fmt.Sprintf("exists (select 1 from %s n where n.kind = %s.kind and n.id = %s.id and %s)",
			quoteIdent(table), alias, alias, privateNodeWhere(tuples, slices.Contains(s.projectCols[table], "project_key"))))
	}
	if nodes := copyRules[table].ValueTuplesOf; nodes != "" && !seen[nodes] {
		node := fmt.Sprintf("n%d", depth)
		privates = append(privates, fmt.Sprintf("exists (select 1 from %[1]s %[2]s where %[2]s.kind = %[3]s.from_kind and %[2]s.id = %[3]s.from_id and %[4]s)",
			quoteIdent(nodes), node, alias, s.private(nodes, node, depth+1, seen)))
	}
	for i, f := range s.fks[table] {
		if seen[f.ref] {
			continue
		}
		parent := fmt.Sprintf("p%d_%d", depth, i)
		owned := s.private(f.ref, parent, depth+1, seen)
		if owned == "false" {
			continue
		}
		privates = append(privates, fmt.Sprintf("exists (select 1 from %s %s where %s and %s)",
			quoteIdent(f.ref), parent, f.on(alias, parent), owned))
	}
	if len(privates) == 0 {
		return "false"
	}
	return "(" + strings.Join(privates, " or ") + ")"
}

type copyOwnershipEdge struct {
	table, ref, name, on string
	walked               bool
}

func (s *copyIDSchema) ownershipEdges() []copyOwnershipEdge {
	var edges []copyOwnershipEdge
	add := func(f copyForeignKey, walked bool) {
		edge := copyOwnershipEdge{table: f.table, ref: f.ref, name: f.name(), on: f.on("t", "p"), walked: walked}
		if !slices.ContainsFunc(edges, func(e copyOwnershipEdge) bool { return e.name == edge.name }) {
			edges = append(edges, edge)
		}
	}
	for _, table := range slices.Sorted(maps.Keys(s.fks)) {
		for _, f := range s.fks[table] {
			add(f, true)
		}
	}
	for _, nodes := range slices.Sorted(maps.Keys(s.nodes)) {
		tuples := s.nodes[nodes]
		add(copyForeignKey{table: tuples, ref: nodes, cols: []string{"from_kind", "from_id"}, refs: []string{"kind", "id"}}, true)
		edges = append(edges, copyOwnershipEdge{table: nodes, ref: "issues", name: nodes + "(kind, id) -> " + tuples + "(from_kind, from_id, kind, to_kind, to_id) -> issues(key)",
			on: fmt.Sprintf("exists (select 1 from %s tie where tie.from_kind = t.kind and tie.from_id = t.id and tie.kind = '%s' and tie.to_kind = 'issue' and tie.to_id = p.key)", quoteIdent(tuples), graphstore.TuplePartOf)})
	}
	for _, owner := range []struct {
		table string
		cols  map[string][]string
	}{{"projects", s.projectCols}, {"issues", s.issueCols}} {
		for _, table := range slices.Sorted(maps.Keys(owner.cols)) {
			for _, col := range owner.cols[table] {
				add(copyForeignKey{table: table, ref: owner.table, cols: []string{col}, refs: []string{"key"}}, false)
			}
		}
	}
	slices.SortFunc(edges, func(a, b copyOwnershipEdge) int { return strings.Compare(a.name, b.name) })
	return edges
}

func (s *copyIDSchema) ownershipCanReach(table, target string, seen map[string]bool) bool {
	if table == target {
		return true
	}
	if seen[table] {
		return false
	}
	seen = withTable(seen, table)
	if nodes := copyRules[table].ValueTuplesOf; nodes != "" && s.ownershipCanReach(nodes, target, seen) {
		return true
	}
	for _, f := range s.fks[table] {
		if s.ownershipCanReach(f.ref, target, seen) {
			return true
		}
	}
	if len(s.projectCols[table]) > 0 && s.ownershipCanReach("projects", target, seen) {
		return true
	}
	if (len(s.issueCols[table]) > 0 || s.nodes[table] != "") && s.ownershipCanReach("issues", target, seen) {
		return true
	}
	return false
}

func (s *copyIDSchema) needsOwnershipCheck(edge copyOwnershipEdge) bool {
	return !edge.walked || s.ownershipCanReach(edge.ref, edge.table, nil)
}

func (s *copyIDSchema) ownershipQuery(edge copyOwnershipEdge) string {
	return fmt.Sprintf("select count(*) from %s t where not coalesce(%s, false) and exists (select 1 from %s p where %s and %s) and ($1::text[] is null or true)",
		quoteIdent(edge.table), s.private(edge.table, "t", 0, nil), quoteIdent(edge.ref), edge.on, s.private(edge.ref, "p", 0, nil))
}

func (s *copyIDSchema) validateOwnership(ctx context.Context, pool *store.Pool, privateProjects []string) error {
	var failures []error
	for _, edge := range s.ownershipEdges() {
		if s.parted[edge.table] || s.parted[edge.ref] {
			failures = append(failures, fmt.Errorf("%s: partition-local ownership is unsupported", edge.name))
			continue
		}
		if !s.needsOwnershipCheck(edge) {
			continue
		}
		var count int64
		if err := pool.QueryRow(ctx, s.ownershipQuery(edge), privateProjects).Scan(&count); err != nil {
			if refused := store.ReadSQLState(err).PgError(); refused != nil {
				err = fmt.Errorf("SQLSTATE %s", refused.Code)
			}
			failures = append(failures, fmt.Errorf("%s: closure query failed: %w", edge.name, err))
		} else if count > 0 {
			failures = append(failures, fmt.Errorf("%s: %d candidate-public rows reference candidate-private parents", edge.name, count))
		}
	}
	if err := errors.Join(failures...); err != nil {
		return fmt.Errorf("private ownership is not closed: %w", err)
	}
	return nil
}

func copyIDTables(s *copyIDSchema, byTable map[string][]copyRepoColumn) []copyIDTable {
	var out []copyIDTable
	for _, table := range slices.Sorted(maps.Keys(byTable)) {
		if s.parted[table] {
			continue
		}
		rule := copyRules[table]
		var cols []copyRepoColumn
		for _, c := range byTable[table] {
			if copyJSONShapes[table][c.name] != nil {
				continue
			}
			if _, kept := rule.KeptCols[c.name]; !copyBranchColumn(table, c.name) && (kept || slices.Contains(copyPathColumns[table], c.name) || slices.Contains(rule.TextCols, c.name) || slices.Contains(rule.RepoCols, c.name) ||
				(c.typ == "bytea" && slices.Contains(rule.MetaTextCols, c.name))) {
				continue
			}
			cols = append(cols, c)
		}
		if len(cols) == 0 {
			continue
		}
		t := copyIDTable{name: table, columns: cols, holds: s.holdsPrivateRows(table, nil)}
		if t.holds || table == "search_records" {
			t.private = s.private(table, "t", 0, nil)
			t.public = "not coalesce(" + t.private + ", false)"
		}
		out = append(out, t)
	}
	return out
}

var copyHeldColumns = map[string][]string{"dashboard_assets": {"content"}}

func copyHeldTables(s *copyIDSchema, byTable map[string][]copyRepoColumn) []copyIDTable {
	var out []copyIDTable
	for _, table := range slices.Sorted(maps.Keys(byTable)) {
		if s.parted[table] {
			continue
		}
		var cols []copyRepoColumn
		for _, c := range byTable[table] {
			if copyJSONShapes[table][c.name] != nil || slices.Contains(copyPathColumns[table], c.name) || slices.Contains(copyHeldColumns[table], c.name) {
				cols = append(cols, c)
			}
		}
		if len(cols) > 0 {
			out = append(out, copyIDTable{name: table, columns: cols})
		}
	}
	return out
}

func (t copyIDTable) text() string {
	parts := make([]string, 0, len(t.columns)+1)
	for _, c := range t.columns {
		parts = append(parts, copyIDText(c, "t"))
	}
	if t.name == "events" {
		parts = append(parts, copyEventIDText("t"))
	}
	if answerer, ok := copyAnswerers[t.name]; ok {
		parts = append(parts, answerer.login)
	}
	return "concat_ws(' ', " + strings.Join(parts, ", ") + ")"
}

func (t copyIDTable) loginForm(c copyRepoColumn) string {
	form := copyLogins[t.name][c.name]
	if form == "" && slices.Contains(copyRules[t.name].ActorCols, c.name) {
		form = copyLoginActor
	}
	return form
}

func (t copyIDTable) logins() string {
	var parts []string
	for _, c := range t.columns {
		if form := t.loginForm(c); form != "" {
			parts = append(parts, fmt.Sprintf(form, "t."+quoteIdent(c.name)))
		}
	}
	if t.name == "events" {
		parts = append(parts, copyEventLogins)
	}
	if answerer, ok := copyAnswerers[t.name]; ok {
		parts = append(parts, answerer.login)
	}
	if len(parts) == 0 {
		return "''"
	}
	return "concat_ws(' ', " + strings.Join(parts, ", ") + ")"
}

// proof is the SQL of whether a row proves the logins it holds public (copyLoginProof).
func (t copyIDTable) proof() string {
	return cmp.Or(copyLoginProof[t.name], "false")
}

func (t copyIDTable) named() string {
	if login := copyNamedLogins[t.name]; login != "" {
		return "coalesce(" + login + ", '')"
	}
	return "''"
}

func (t copyIDTable) countWords() string {
	return fmt.Sprintf("select w.word, count(*) from %s t cross join lateral regexp_split_to_table(%s, '[^[:alnum:]]+') w(word) where w.word = any($1::text[])",
		quoteIdent(t.name), t.text())
}

func countedWords(ctx context.Context, tx pgx.Tx, query string, args ...any) (map[string]int64, error) {
	rows, err := tx.Query(ctx, query+" group by 1", args...)
	if err != nil {
		return nil, err
	}
	counts := map[string]int64{}
	var word string
	var count int64
	_, err = pgx.ForEachRow(rows, []any{&word, &count}, func() error {
		counts[word] = count
		return nil
	})
	return counts, err
}

// wordCounts is the SQL that counts the words $1 in every row of the table, and in its private rows
// for the projects $2. A row that proves no login public (copyLoginProof) proves each of its other words.
func (t copyIDTable) wordCounts() (all, private string) {
	all = t.countWords()
	if proof, logins := t.proof(), t.logins(); proof != "true" && logins != "''" {
		all += fmt.Sprintf(" and (%s or lower(w.word) <> all(regexp_split_to_array(lower(%s), '[^[:alnum:]]+')))", proof, logins)
	}
	return all, all + " and " + strings.ReplaceAll(t.private, "$1", "$2")
}

// publicWords answers which of the words a public row of the table holds: those the whole table
// holds more often than its private rows do. Asking each row whether it is public would run the
// private rule's lookups on every row, and no plan with a correlated subquery uses parallel workers.
// To plan the private rule can take longer than the count, so it is asked only of the words that the
// table holds.
func (t copyIDTable) publicWords(ctx context.Context, tx pgx.Tx, words, privateProjects []string) ([]string, error) {
	inAll, inPrivate := t.wordCounts()
	all, err := countedWords(ctx, tx, inAll, words)
	if err != nil || len(all) == 0 {
		return nil, err
	}
	private, err := countedWords(ctx, tx, inPrivate, slices.Collect(maps.Keys(all)), privateProjects)
	if err != nil {
		return nil, err
	}
	var public []string
	for word, count := range all {
		if count > private[word] {
			public = append(public, word)
		}
	}
	return public, nil
}

// copyHoldsLogin is the SQL of whether text holds one of the logins of the parameter, whose array has them in
// lower case. It holds for each text where loginAt finds one, and for a text that has one inside a longer
// word, which text leaves as it is.
func copyHoldsLogin(text, logins string) string {
	return "exists (select 1 from (select replace(replace(replace(lower(" + text + "), '%40', '@'), '%2b', '+'), '%27', '''') offset 0) h(held), unnest(" +
		logins + "::text[]) l(login) where strpos(h.held, l.login) > 0)"
}

func (t copyIDTable) rewritten() string {
	where := t.private
	if !t.holds {
		where = "exists (select 1 from regexp_split_to_table(" + t.text() + ", '[^[:alnum:]]+') w(word) where w.word = any($1::text[])) or " + copyHoldsLogin(t.text(), "$2")
	}
	return fmt.Sprintf("select t.tableoid as rel, t.ctid as tid from %s t where %s", quoteIdent(t.name), where)
}

// unproven reads the rows that prove no login public (copyLoginProof) and whose logins have one of the
// words $2 or are one of the logins $3. Where every row proves the logins it holds, it reads the rows that
// name such a login (copyNamedLogins), and it is "" for a table that names none.
func (t copyIDTable) unproven() string {
	proof, logins := copyLoginProof[t.name], t.logins()
	if proof == "true" {
		proof, logins = "", t.named()
	}
	if logins == "''" {
		return ""
	}
	where := "(exists (select 1 from regexp_split_to_table(" + logins + ", '[^[:alnum:]]+') w(word) where w.word = any($2::text[])) or " + copyHoldsLogin(logins, "$3") + ")"
	if proof != "" {
		where = "not (" + proof + ") and " + where
	}
	return fmt.Sprintf("select t.tableoid as rel, t.ctid as tid from %s t where %s", quoteIdent(t.name), where)
}

// allowScanWorkers lets each later statement of tx read a table with every parallel worker the
// server has. A statement that names a temporary table never gets such a plan.
func allowScanWorkers(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `select set_config('max_parallel_workers_per_gather', current_setting('max_parallel_workers'), true),
		set_config('parallel_setup_cost', '0', true), set_config('parallel_tuple_cost', '0', true), set_config('min_parallel_table_scan_size', '0', true)`); err != nil {
		return fmt.Errorf("allow parallel reads: %w", err)
	}
	return nil
}

func copyEventIDText(alias string) string {
	var arms []string
	for _, eventType := range slices.Sorted(maps.Keys(copyEventPaths)) {
		var values []string
		for _, name := range slices.Sorted(maps.Keys(copyEventPaths[eventType])) {
			if name == "changed" {
				continue
			}
			values = append(values, fmt.Sprintf(`jsonb_path_query_array(%s.payload, '$."%s".** ? (@.type() == "string")')::text`,
				alias, strings.ReplaceAll(name, ".", `"."`)))
		}
		arms = append(arms, "when "+sqlLiteral(eventType)+" then concat_ws(' ', "+strings.Join(values, ", ")+")")
	}
	return "case " + alias + ".type " + strings.Join(arms, " ") + " else '' end"
}

func copyIDText(c copyRepoColumn, alias string) string {
	col := alias + "." + quoteIdent(c.name)
	if c.typ == "bytea" && !c.array {
		return "encode(" + col + ", 'escape')"
	}
	return col + "::text"
}

func eachWord(s string, fn func(word string)) {
	last := 0
	for _, m := range append(copyIDNoWord.FindAllStringIndex(s, -1), []int{len(s), len(s)}) {
		for _, word := range copyWords(s[last:m[0]]) {
			fn(word)
		}
		last = m[1]
	}
}

// copyJSONEscapes undoes the escapes of <, > and & in Go's JSON, whose letters join the word behind them.
var copyJSONEscapes = strings.NewReplacer(`\u003c`, "<", `\u003e`, ">", `\u0026`, "&")

func bareWord(word string) bool {
	return utf8.RuneCountInString(word) < 2 || !strings.ContainsFunc(word, func(r rune) bool { return !unicode.IsDigit(r) })
}

func (x *copyPrivateIDs) keptWord(word string) bool {
	return x.keep[word] || bareWord(word)
}

// copyLoginMarks are the characters that a login has beside letters and digits.
const copyLoginMarks = "._%+'-@"

// eachLogin calls fn with each login of what logins() answers of a row. An App's login is named without the
// [bot] that GitHub adds to it in some places.
func eachLogin(logins string, fn func(login string)) {
	for _, login := range strings.FieldsFunc(strings.ReplaceAll(logins, "[bot]", " "), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune(copyLoginMarks, r)
	}) {
		if login = strings.Trim(login, copyLoginMarks); login != "" && !copyIDNoWord.MatchString(login) {
			fn(login)
		}
	}
}

// copyReadLogins holds, in lower case, the logins that are private and what the public ones have: each of
// them whole, its name with an @ after it and its domain with an @ before it.
type copyReadLogins struct {
	private, public map[string]bool
}

// keptGitHubLogin reports whether a login stays because the copy keeps each of its words, which it asks of
// the login of a pull request's author or reviewer alone.
func (x *copyPrivateIDs) keptGitHubLogin(table, login string) bool {
	return (table == "delivery_pull_requests" || table == "pull_request_reviews") && !strings.Contains(login, "@") &&
		!slices.ContainsFunc(copyWords(login), func(word string) bool { return !x.keptWord(word) })
}

// readLogins answers which logins are private: those that a private row or any row of a copyOneReader or
// copySettingsLogins table holds and no public row proves (copyLoginProof). A search's author
// (copyNamedLogins) proves nothing. private counts, by table, the private rows that prove the logins they
// hold. It judges each login whole and without regard to case, and only then its words: a word of a private
// login joins words in each spelling that any login has of it, or leaves them where a public login has it
// too. It groups each table once and folds the case here, so the database lowers no row.
func (x *copyPrivateIDs) readLogins(ctx context.Context, tx pgx.Tx, tables []copyIDTable, private map[string]map[string]int64, words map[string]bool) (*copyReadLogins, error) {
	held := map[string]map[string]int64{"": {}}
	for _, t := range tables {
		logins := t.logins()
		if logins == "''" {
			continue
		}
		counts, err := countedWords(ctx, tx, fmt.Sprintf("select %s, count(*) filter (where %s) from %s t", logins, t.proof(), quoteIdent(t.name)))
		if err != nil {
			return nil, fmt.Errorf("read the logins of %s: %w", t.name, err)
		}
		held[t.name] = counts
		if named := t.named(); named != "''" {
			authors, err := countedWords(ctx, tx, fmt.Sprintf("select %s, 0::bigint from %s t", named, quoteIdent(t.name)))
			if err != nil {
				return nil, fmt.Errorf("read the logins that %s names: %w", t.name, err)
			}
			maps.Copy(held[""], authors)
		}
	}
	read, publicWords, privateWords := &copyReadLogins{private: map[string]bool{}, public: map[string]bool{}}, map[string]bool{}, map[string]bool{}
	for table, rows := range held {
		for row, count := range rows {
			eachLogin(strings.ToLower(row), func(login string) {
				public := count > private[table][row] || copyServerLogins[login] || x.keptGitHubLogin(table, login)
				for _, word := range copyWords(login) {
					x.taken[word] = true
					publicWords[word] = publicWords[word] || public
				}
				if name, domain, address := strings.Cut(login, "@"); public {
					read.public[login], read.public[name+"@"], read.public["@"+domain] = true, true, address
				}
			})
		}
	}
	candidates := func(rows map[string]int64) {
		for row := range rows {
			eachLogin(strings.ToLower(row), func(login string) {
				if !read.public[login] {
					read.private[login] = true
				}
				for _, word := range copyWords(login) {
					privateWords[word] = true
				}
			})
		}
	}
	for _, rows := range private {
		candidates(rows)
	}
	for _, alone := range []map[string]bool{copyOneReader, copySettingsLogins} {
		for table := range alone {
			candidates(held[table])
		}
	}
	for _, rows := range held {
		for row := range rows {
			eachLogin(row, func(login string) {
				for _, word := range copyWords(login) {
					if lower := strings.ToLower(word); !privateWords[lower] {
						continue
					} else if publicWords[lower] {
						delete(words, word)
					} else if !x.keptWord(word) {
						words[word] = true
					}
				}
			})
		}
	}
	return read, nil
}

// nameLogins gives each private login its made-up one. It replaces each word of the name, by the word that
// replaces it everywhere if it has one, and each word of the domain but the last where no public login has that
// domain. x.taken holds each word of each login read, so no made-up login is one of them.
func (x *copyPrivateIDs) nameLogins(read *copyReadLogins) error {
	images := map[string]string{}
	for word, image := range x.words {
		images[strings.ToLower(word)] = strings.ToLower(image)
	}
	var failed error
	made := func(word string) string {
		if images[word] == "" {
			image, err := x.image(word, 0)
			if err != nil {
				failed = err
			}
			images[word] = strings.ToLower(image)
		}
		return images[word]
	}
	for _, login := range slices.Sorted(maps.Keys(read.private)) {
		name, domain, address := strings.Cut(login, "@")
		image := copyLoginWord.ReplaceAllStringFunc(name, made)
		if address {
			if len(copyWords(name)) > 1 && !read.public[name] && !read.public[name+"@"] {
				x.logins[name] = image
			}
			if last := max(strings.LastIndex(domain, "."), 0); !read.public["@"+domain] {
				domain = copyLoginWord.ReplaceAllStringFunc(domain[:last], made) + domain[last:]
			}
			image += "@" + domain
		}
		x.logins[login] = image
	}
	return failed
}

func scrubPrivateIDs(ctx context.Context, database *store.Store, privateProjects []string, repos []copyRename, seed uint64, checkpoint *copyScrubCheckpoint) (*copyPrivateIDs, error) {
	pool := database.Pool
	byTable, err := keptTextColumns(ctx, pool)
	if err != nil {
		return nil, err
	}
	schema, err := readCopyIDSchema(ctx, pool)
	if err != nil {
		return nil, err
	}
	if err := schema.validateOwnership(ctx, pool, privateProjects); err != nil {
		return nil, err
	}
	tables := copyIDTables(schema, byTable)
	x := &copyPrivateIDs{seed: seed, keep: maps.Clone(copyServerVocabulary), words: map[string]string{}, logins: map[string]string{}, keys: map[string]string{}, taken: map[string]bool{}}
	x.keep["author"] = true
	rows, err := pool.Query(ctx, `
		select n.attributes->>'role' from workflow_nodes n where jsonb_typeof(n.attributes->'role') = 'string'
		union select t.to_id from workflow_tuples t where t.kind = 'role' and t.to_kind = 'value'
		union select role from issue_role_holders
		union select role from issue_role_session_holders
		union select unnest(roles) from check_states
		union select k from issue_facts f cross join lateral jsonb_object_keys(case jsonb_typeof(f.bars) when 'object' then f.bars else '{}' end) k
		union select case when starts_with(k, 'bars.') then split_part(k, '.', 2)
		                  else substr(k, length('idle_by_role.') + 1) end
		      from issue_facts f cross join lateral jsonb_object_keys(case jsonb_typeof(f.growth) when 'object' then f.growth else '{}' end) k
		      where starts_with(k, 'bars.') or starts_with(k, 'idle_by_role.')
		union select substr(c.field, length($1) + 1) from legion_current c where starts_with(c.field, $1)
		union select substr(o.field, length($1) + 1) from legion_observations o where starts_with(o.field, $1)
		union select substr(c.field, length($2) + 1) from legion_current c where starts_with(c.field, $2)
		union select substr(o.field, length($2) + 1) from legion_observations o where starts_with(o.field, $2)
		union select k from issue_facts f cross join lateral jsonb_object_keys(case jsonb_typeof(f.idle_by_role) when 'object' then f.idle_by_role else '{}' end) k`,
		legion.ClaimFieldPrefix, legion.InTurnFieldPrefix)
	if err != nil {
		return nil, fmt.Errorf("read the role names the copy keeps: %w", err)
	}
	roles, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the role names the copy keeps: %w", err)
	}
	rows, err = pool.Query(ctx, `select claim from issue_role_session_holders where claim <> ''`)
	if err != nil {
		return nil, fmt.Errorf("read the role-holder claims the copy keeps: %w", err)
	}
	var claim string
	if _, err := pgx.ForEachRow(rows, []any{&claim}, func() error {
		if _, _, agent, ok := legionclaim.CutClaimToken(claim); ok {
			roles = append(roles, agent)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the role-holder claims the copy keeps: %w", err)
	}
	repoNames := make([]string, len(repos))
	for i, repo := range repos {
		repoNames[i] = repo.new
	}
	for _, name := range slices.Concat(repoNames, copyHandoffPhases, copyRoles, copyInteractionSources, roles) {
		for _, word := range copyWords(name) {
			x.keep[word] = true
		}
	}
	rows, err = pool.Query(ctx, `
		select pg_get_constraintdef(c.oid) from pg_constraint c
		 where c.contype = 'c' and c.connamespace = 'public'::regnamespace
		   and not exists (select from pg_inherits h join pg_class p on p.oid = h.inhrelid
		                    where h.inhrelid = c.conrelid and h.inhparent = to_regclass('public.meaning_vectors')
		                      and c.conname = p.relname || '_project_check')
		union all
		select quote_literal(e.enumlabel) from pg_enum e join pg_type ty on ty.oid = e.enumtypid where ty.typnamespace = 'public'::regnamespace`)
	if err != nil {
		return nil, fmt.Errorf("read the schema's literals: %w", err)
	}
	literal := regexp.MustCompile(`'((?:[^']|'')*)'`)
	var def string
	if _, err := pgx.ForEachRow(rows, []any{&def}, func() error {
		for _, m := range literal.FindAllStringSubmatch(def, -1) {
			for _, word := range copyWords(m[1]) {
				x.keep[word] = true
			}
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the schema's literals: %w", err)
	}
	privateKeys := map[string]bool{}
	for _, key := range privateProjects {
		privateKeys[key] = true
	}

	words, logins := map[string]bool{}, map[string]map[string]int64{"": {}}
	readWords := func(s string) {
		eachWord(s, func(word string) {
			x.taken[strings.ToLower(word)] = true
			if !x.keptWord(word) {
				words[word] = true
			}
		})
	}
	for _, t := range tables {
		if t.private == "" {
			continue
		}
		rows, err := pool.Query(ctx, fmt.Sprintf("select %s, %s, %s, count(*) filter (where %s) from %s t where %s group by 1, 2, 3", t.text(), t.logins(), t.named(), t.proof(), quoteIdent(t.name), t.private), privateProjects)
		if err != nil {
			return nil, fmt.Errorf("read the private words of %s: %w", t.name, err)
		}
		logins[t.name] = map[string]int64{}
		var value, login, named string
		var count int64
		if _, err := pgx.ForEachRow(rows, []any{&value, &login, &named, &count}, func() error {
			logins[t.name][login] += count
			logins[""][named] = 0
			readWords(value)
			if plain := copyJSONEscapes.Replace(value); plain != value {
				readWords(plain)
			}
			return nil
		}); err != nil {
			return nil, fmt.Errorf("read the private words of %s: %w", t.name, err)
		}
	}
	documents, err := privateVersionDocuments(ctx, pool, privateProjects)
	if err != nil {
		return nil, err
	}
	roleIDs := map[string]bool{}
	collect := copyVersionMaps{repos: repos, seed: seed, words: readWords, roles: func(role string) { roleIDs[role] = true }}
	if err := collect.versionWords(ctx, pool, documents); err != nil {
		return nil, err
	}
	for word := range x.keep {
		x.taken[strings.ToLower(word)] = true
	}
	publicBranches, err := readPublicBranches(ctx, pool, tables, privateProjects)
	if err != nil {
		return nil, err
	}
	jsonColumns, err := copyJSONColumns(ctx, pool)
	if err != nil {
		return nil, err
	}
	publicJSON, err := x.readJSON(ctx, pool, jsonColumns, schema, privateProjects, collect, publicBranches)
	if err != nil {
		return nil, err
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `set local legion.role_holders_by_session = 'on'`); err != nil {
		return nil, err
	}
	if err := allowScanWorkers(ctx, tx); err != nil {
		return nil, err
	}
	people, err := x.readLogins(ctx, tx, tables, logins, words)
	if err != nil {
		return nil, err
	}
	for _, t := range tables {
		if len(words) == 0 {
			break
		}
		if !t.holds || copyOneReader[t.name] {
			continue
		}
		public, err := t.publicWords(ctx, tx, slices.Sorted(maps.Keys(words)), privateProjects)
		if err != nil {
			return nil, fmt.Errorf("find the public words of %s: %w", t.name, err)
		}
		for _, word := range public {
			delete(words, word)
		}
	}
	maps.DeleteFunc(words, func(word string, _ bool) bool { return publicJSON[word] })
	private := slices.Sorted(maps.Keys(words))
	drawn := map[string][]string{}
	for _, word := range private {
		if !privateKeys[word] {
			drawn[strings.ToLower(word)] = append(drawn[strings.ToLower(word)], word)
		}
	}
	for _, word := range slices.Sorted(maps.Keys(drawn)) {
		if err := x.draw(drawn[word], 0); err != nil {
			return nil, err
		}
	}
	rows, err = tx.Query(ctx, `select key from projects where key = any($1::text[]) order by key`, privateProjects)
	if err != nil {
		return nil, fmt.Errorf("read the private projects' keys: %w", err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the private projects' keys: %w", err)
	}
	for _, key := range held {
		image, err := x.projectKeyImage(key)
		if err != nil {
			return nil, err
		}
		x.keys[key] = image
	}
	if err := x.avoidHeld(ctx, tx, slices.Concat(tables, copyHeldTables(schema, byTable))); err != nil {
		return nil, err
	}
	keyRenames := make([]copyRename, len(held))
	for i, key := range held {
		keyRenames[i] = copyRename{old: key, new: x.keys[key]}
	}
	if err := keepCopyOwners(ctx, tx, copyVersionMaps{keys: keyRenames}.names); err != nil {
		return nil, err
	}
	if err := x.nameLogins(people); err != nil {
		return nil, err
	}
	x.keepRoles(roleIDs)
	documentMaps := copyVersionMaps{ids: x, repos: repos, keys: keyRenames, seed: seed, branches: newCopyBranchMap(publicBranches)}
	reseed, err := documentMaps.rewrite(ctx, pool, tx, documents, privateProjects)
	if err != nil {
		return nil, err
	}
	restoreReadiness, err := pauseTriggers(ctx, tx, copyReadinessTriggers, nil)
	if err != nil {
		return nil, err
	}
	if err := documentMaps.writeBranches(ctx, tx); err != nil {
		return nil, err
	}

	if err := documentMaps.rewriteJSON(ctx, tx, jsonColumns, schema, privateProjects); err != nil {
		return nil, err
	}

	restore, err := pauseKeptByTriggers(ctx, tx, len(keyRenames) > 0)
	if err != nil {
		return nil, err
	}
	for range 2 {
		docs, err := renameWholeNames(ctx, tx, byTable, keyRenames, copyKeyNameForm)
		if err != nil {
			return nil, fmt.Errorf("rename the private projects' keys: %w", err)
		}
		reseed = append(reseed, docs...)
		if _, err := tx.Exec(ctx, `set constraints all immediate`); err != nil {
			return nil, err
		}
		if err := dropOldKeyRows(ctx, tx, byTable, keyRenames); err != nil {
			return nil, err
		}
	}
	slices.Sort(reseed)
	reseed = slices.Compact(reseed)
	if err := restore(); err != nil {
		return nil, err
	}
	olds := make([]string, len(keyRenames))
	for i, r := range keyRenames {
		olds[i] = r.old
		var drop string
		if err := tx.QueryRow(ctx, `select format('drop table if exists public.%I', public.meaning_vectors_partition_name($1))`, r.old).Scan(&drop); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, drop); err != nil {
			if refused := store.ReadSQLState(err).PgError(); refused != nil {
				err = fmt.Errorf("SQLSTATE %s", refused.Code)
			}
			return nil, fmt.Errorf("drop the meaning vectors partition of a private project, whose rows its new key holds: %w", err)
		}
	}
	if err := requireNoOldKeyInNames(ctx, tx, olds); err != nil {
		return nil, err
	}
	if err := x.forgetRenamedPeople(ctx, tx); err != nil {
		return nil, err
	}
	if err := x.rewriteRows(ctx, tx, tables, x.renamedKeys(privateProjects), private); err != nil {
		return nil, err
	}
	if err := x.rewriteEventReferences(ctx, tx, x.renamedKeys(privateProjects)); err != nil {
		return nil, err
	}
	if err := x.rewriteAnswerers(ctx, tx, tables, x.renamedKeys(privateProjects)); err != nil {
		return nil, err
	}
	renamed := make([]string, len(keyRenames))
	for i, r := range keyRenames {
		renamed[i] = r.new
	}
	if err := restoreReadiness(); err != nil {
		return nil, err
	}
	if err := renameOwedMarks(ctx, tx, keyRenames); err != nil {
		return nil, err
	}
	if err := checkpoint.saveTx(ctx, tx, x, privateProjects, renamed, reseed); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return x, finishRenamedPrivateIDs(ctx, database, renamed, reseed)
}

// forgetRenamedPeople takes the name of each person whose address the id rule replaces: beside the
// made-up address it would still say whose it was. A name that is the address itself stays, since the id
// rule replaces both alike. The server fills an empty one at the next sign-in.
func (x *copyPrivateIDs) forgetRenamedPeople(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `select email from people where name <> email`)
	if err != nil {
		return fmt.Errorf("read the people who have a name: %w", err)
	}
	people, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the people who have a name: %w", err)
	}
	renamed := slices.DeleteFunc(people, func(email string) bool { return x.text(email) == email })
	if _, err := tx.Exec(ctx, `update people set name = null where email = any($1::text[])`, renamed); err != nil {
		return fmt.Errorf("take the names of the people whose address is replaced: %w", err)
	}
	return nil
}

// endMeaningVectorMoves refuses a source in which a move of a project's vectors stands halfway: the rows of a detached
// partition are no rows of meaning_vectors, so the copy would lose them. The server's pass ends such a move, but it
// writes vectors and logs keys, so it runs here only for a copy that has committed its rename: that one left the move
// itself, and its private keys are made up.
func (p copyProgress) endMeaningVectorMoves(ctx context.Context, database *store.Store, opts copyOptions) error {
	var left int
	var started, renamed bool
	if err := p.pool.QueryRow(ctx, `select count(*), to_regclass('public.loadtest_copy_progress') is not null from pg_class
		where relnamespace = 'public'::regnamespace and relkind = 'r' and not relispartition and starts_with(relname, 'meaning_vectors_p_')`).Scan(&left, &started); err != nil {
		return fmt.Errorf("look for a move of meaning vectors that was left halfway: %w", err)
	}
	if left == 0 {
		return nil
	}
	if started {
		if err := p.requireOnlyCopy(ctx); err != nil {
			return err
		}
		if err := p.requireScrubIdentity(ctx, opts); err != nil {
			return err
		}
		if err := p.pool.QueryRow(ctx, `select exists (select from public.loadtest_copy_progress where copy_id = $1 and step = any($2::text[]))`,
			p.copyID, []string{copyStepScrub, copyStepScrubIDs}).Scan(&renamed); err != nil {
			return fmt.Errorf("read whether the copy has committed its rename: %w", err)
		}
	}
	if !renamed {
		return fmt.Errorf("the source's server left a move of meaning vectors halfway (tables outside meaning_vectors: %d), so the copy writes nothing: "+
			"a detached partition holds vectors that a copy would lose, and an _unchecked table holds none and shows a move whose check has not ended: "+
			"take another recovery point, or, where each project with such a table is public, run that server's Dispatch on the restored database until its pass over the meaning vector partitions has ended, and then start the copy; "+
			"a project that is not public stops the copy after that pass too", left)
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		return fmt.Errorf("end the moves of meaning vectors that were left halfway: %w", err)
	}
	return nil
}

// requireNoOldKeyInNames runs before the rename commits, since nothing knows the old keys after it.
func requireNoOldKeyInNames(ctx context.Context, tx pgx.Tx, olds []string) error {
	var held int
	if err := tx.QueryRow(ctx, `select count(*) from unnest($1::text[]) k
		where exists (select from pg_class c where c.relnamespace = 'public'::regnamespace
			and (c.relname = public.meaning_vectors_partition_name(k)
				or starts_with(c.relname, public.meaning_vectors_partition_name(k) || '_')
				or strpos(pg_get_expr(c.relpartbound, 0), quote_literal(k)) > 0))`, olds).Scan(&held); err != nil {
		return fmt.Errorf("read whether a name of meaning_vectors holds an old key: %w", err)
	}
	if held > 0 {
		return fmt.Errorf("a name or a bound of a meaning vector partition still holds the old key of a private project (such projects: %d)", held)
	}
	return nil
}

func finishRenamedPrivateIDs(ctx context.Context, database *store.Store, renamed, reseed []string) error {
	if len(renamed) > 0 {
		if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
			return fmt.Errorf("make the meaning vector partitions of the renamed keys: %w", err)
		}
		var hidden, missing, named []string
		if err := database.Pool.QueryRow(ctx, `select coalesce(array_agg(k.key order by k.key) filter (where k.hidden), '{}'),
			coalesce(array_agg(k.key order by k.key) filter (where not k.hidden and not exists (
				select from pg_inherits h join pg_class c on c.oid = h.inhrelid
				 where h.inhparent = 'public.meaning_vectors'::regclass and c.relnamespace = 'public'::regnamespace
				   and c.relname = public.meaning_vectors_partition_name(k.key))), '{}')
			from (select p.key, `+store.HiddenProjectSQL+` as hidden from public.projects p where p.key = any($1::text[])) k`,
			renamed).Scan(&hidden, &missing); err != nil {
			return fmt.Errorf("read the meaning vector partitions of the renamed keys: %w", err)
		}
		for _, key := range hidden {
			held, err := meaningVectorNamesHoldKey(ctx, database.Pool, key)
			if err != nil {
				return err
			}
			if held {
				named = append(named, key)
			}
		}
		var broken []string
		if len(missing) > 0 {
			broken = append(broken, fmt.Sprintf("no meaning vector partition was made for the renamed keys %v, which the server does not hide", missing))
		}
		if len(named) > 0 {
			broken = append(broken, fmt.Sprintf("a name or a bound of a meaning vector partition holds the renamed keys %v, which the server hides", named))
		}
		if len(broken) > 0 {
			return errors.New(strings.Join(broken, "; "))
		}
	}
	return reseedDocuments(ctx, database, reseed)
}

// meaningVectorNamesHoldKey reports whether the partition of a project still stands, attached or detached, or an index of
// it, a partition bound with the project's key or a declared index build of it: every login can read those names in
// pg_catalog, and the read login the declarations. It searches no other name, since a key can be a word that other tables
// have in theirs.
func meaningVectorNamesHoldKey(ctx context.Context, pool *store.Pool, key string) (bool, error) {
	var held bool
	if err := pool.QueryRow(ctx, `select exists (select from pg_class c where c.relnamespace = 'public'::regnamespace
			and (c.relname = named.partition or starts_with(c.relname, named.partition || '_')))
		or exists (select from pg_inherits h join pg_class c on c.oid = h.inhrelid
			where h.inhparent = 'public.meaning_vectors'::regclass and strpos(pg_get_expr(c.relpartbound, 0), quote_literal($1::text)) > 0)
		or exists (select from public.index_build_declarations d where d.schema = 'public' and d.table_name = named.partition)
		from (select public.meaning_vectors_partition_name($1) as partition) named`, key).Scan(&held); err != nil {
		return false, fmt.Errorf("read whether a name of meaning_vectors holds the key %s: %w", key, err)
	}
	return held, nil
}

func (x *copyPrivateIDs) imageCandidate(word string, attempt uint64) string {
	upper := !strings.ContainsFunc(word, func(r rune) bool { return !unicode.IsUpper(r) && !unicode.IsDigit(r) }) && unicode.IsUpper([]rune(word)[0])
	hex := copyIDHex.MatchString(word)
	sum := sha256.Sum256(fmt.Appendf(nil, "%d:%d:%s", x.seed, attempt, word))
	rng := rand.New(rand.NewPCG(binary.LittleEndian.Uint64(sum[:8]), binary.LittleEndian.Uint64(sum[8:16])))
	var b strings.Builder
	for i, r := range word {
		switch {
		case i == 0 && upper:
			b.WriteRune(r)
		case hex:
			b.WriteByte("0123456789abcdef"[rng.IntN(16)])
		case unicode.IsDigit(r):
			b.WriteByte(byte('0' + rng.IntN(10)))
		case unicode.IsUpper(r):
			b.WriteByte(byte('A' + rng.IntN(26)))
		default:
			b.WriteByte(byte('a' + rng.IntN(26)))
		}
	}
	return b.String()
}

func (x *copyPrivateIDs) draw(spellings []string, letters int) error {
	word := spellings[0]
	if last := spellings[len(spellings)-1]; copyIDHex.MatchString(last) {
		word = last
	}
	image, err := x.image(word, letters, spellings...)
	if err != nil {
		return err
	}
	for _, spelling := range spellings {
		x.words[spelling] = inCaseOf(image, spelling)
	}
	return nil
}

func inCaseOf(image, spelling string) string {
	out, like := []rune(image), []rune(spelling)
	for i, r := range out {
		if unicode.IsUpper(like[min(i, len(like)-1)]) {
			out[i] = unicode.ToUpper(r)
		} else {
			out[i] = unicode.ToLower(r)
		}
	}
	return string(out)
}

func (x *copyPrivateIDs) image(word string, letters int, spellings ...string) (string, error) {
	last, _ := utf8.DecodeLastRuneInString(word)
	hex := copyIDHex.MatchString(strings.ToLower(word))
	for extra := min(max(letters-utf8.RuneCountInString(word), 0), 8); extra < 9; extra++ {
		candidate := word + strings.Repeat(string(last), extra)
		if !hex && copyIDHex.MatchString(strings.ToLower(candidate)) {
			candidate = word + strings.Repeat("x", extra)
		}
		for attempt := uint64(0); attempt < 128; attempt++ {
			image := x.imageCandidate(candidate, attempt)
			if !hex && copyIDHex.MatchString(strings.ToLower(image)) {
				continue
			}
			written := map[string]bool{}
			for _, spelling := range spellings {
				written[inCaseOf(image, spelling)] = true
			}
			if len(written) == len(spellings) && !x.taken[strings.ToLower(image)] {
				x.taken[strings.ToLower(image)] = true
				return image, nil
			}
		}
	}
	return "", fmt.Errorf("no unused private identifier was found within the allocation limit")
}

func (x *copyPrivateIDs) projectKeyImage(key string) (string, error) {
	x.taken[strings.ToLower(key)] = true
	for attempt := uint64(0); attempt < 128; attempt++ {
		image := x.imageCandidate(key, attempt)
		if !x.taken[strings.ToLower(image)] {
			x.taken[strings.ToLower(image)] = true
			return image, nil
		}
	}
	for length := max(2, len(key)); length <= 10; length++ {
		for attempt := uint64(0); attempt < 128; attempt++ {
			sum := sha256.Sum256(fmt.Appendf(nil, "%d:%d:%d:%s", x.seed, length, attempt, key))
			var image [10]byte
			image[0] = 'A' + sum[0]%26
			for i := 1; i < length; i++ {
				image[i] = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"[sum[i]%36]
			}
			candidate := string(image[:length])
			if !x.taken[strings.ToLower(candidate)] {
				x.taken[strings.ToLower(candidate)] = true
				return candidate, nil
			}
		}
	}
	return "", fmt.Errorf("no unused legal private project key was found within the allocation limit")
}

// copyRedrawnLetters is the fewest letters of a made-up word that takes the place of one a row holds.
// Rows can hold every word of two letters, and each round of draws reads every table.
const copyRedrawnLetters = 6

func (x *copyPrivateIDs) avoidHeld(ctx context.Context, tx pgx.Tx, tables []copyIDTable) error {
	for round := range 8 {
		images, spellings := map[string]string{}, map[string][]string{}
		for word, image := range x.words {
			images[image] = word
			spellings[strings.ToLower(word)] = append(spellings[strings.ToLower(word)], word)
		}
		for word, image := range x.keys {
			images[image] = word
		}
		if len(images) == 0 {
			return nil
		}
		sorted := slices.Sorted(maps.Keys(images))
		held := map[string]bool{}
		sources := []string{"select key, count(*) from projects where key = any($1::text[])"}
		for _, t := range tables {
			sources = append(sources, t.countWords())
		}
		for _, source := range sources {
			found, err := countedWords(ctx, tx, source, sorted)
			if err != nil {
				return err
			}
			for image := range found {
				held[image] = true
			}
		}
		if len(held) == 0 {
			return nil
		}
		for _, image := range slices.Sorted(maps.Keys(held)) {
			word := images[image]
			if _, ok := x.keys[word]; ok {
				replacement, err := x.projectKeyImage(word)
				if err != nil {
					return err
				}
				x.keys[word] = replacement
			} else if err := x.draw(slices.Sorted(slices.Values(spellings[strings.ToLower(word)])), copyRedrawnLetters+round); err != nil {
				return err
			}
		}
	}
	return fmt.Errorf("the id rule found no made-up word that no row holds for some words after 8 rounds")
}

func (x *copyPrivateIDs) renamedKeys(keys []string) []string {
	out := make([]string, len(keys))
	for i, key := range keys {
		out[i] = x.key(key)
	}
	return out
}

func (x *copyPrivateIDs) key(key string) string {
	if renamed, ok := x.keys[key]; ok {
		return renamed
	}
	return key
}

// loginAt reads the login that begins at part[i], as far as its domain ends, and answers where it stopped
// reading and what the copy writes in place of a private one. A login of one word can only be told from the
// word after an @, as GitHub mentions a person.
func (x *copyPrivateIDs) loginAt(part string, i int) (int, string) {
	end, last, marks := i, i, copyLoginMarks
	for end < len(part) {
		r, size := utf8.DecodeRuneInString(part[end:])
		if r == '%' {
			if escape := copyURLEscape.FindString(part[end:min(end+3, len(part))]); escape != "" {
				r, _ = utf8.DecodeRuneInString(copyURLMarks[strings.ToLower(escape)])
				size = len(escape)
			}
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			last = end + size
		} else if end == i {
			return end + size, ""
		} else if !strings.ContainsRune(marks, r) {
			break
		} else if r == '@' {
			marks = ".-"
		}
		end += size
	}
	login := strings.ToLower(part[i:last])
	if strings.Contains(login, "%") {
		login = copyURLEscape.ReplaceAllStringFunc(login, func(escape string) string { return copyURLMarks[escape] })
	}
	image := x.logins[login]
	if image == "" || !strings.Contains(login, "@") && len(copyWords(login)) < 2 && (i == 0 || part[i-1] != '@') {
		return end, ""
	}
	words := copyWords(image)
	return last, copyLoginWord.ReplaceAllStringFunc(part[i:last], func(word string) string {
		if word[0] == '%' {
			return word
		}
		made := words[0]
		words = words[1:]
		if made == strings.ToLower(word) {
			return word
		}
		return inCaseOf(made, word)
	})
}

func (x *copyPrivateIDs) text(s string) string {
	if len(x.words) == 0 && len(x.logins) == 0 && len(x.roles) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	replace := func(part string) {
		start, read := -1, 0
		flush := func(end int) {
			if start < 0 {
				return
			}
			word := part[start:end]
			if image, ok := x.words[word]; ok {
				word = image
			}
			b.WriteString(word)
			start = -1
		}
		for i := 0; i < len(part); {
			if i >= read && len(x.logins) > 0 {
				end, login := x.loginAt(part, i)
				read = end
				if login != "" && (strings.ContainsAny(login, "@%") || x.roleAt(part, i) == "") {
					flush(i)
					b.WriteString(login)
					i = end
					continue
				}
			}
			r, size := utf8.DecodeRuneInString(part[i:])
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				if start < 0 {
					if role := x.roleAt(part, i); role != "" {
						b.WriteString(x.roles[role])
						i += len(role)
						continue
					}
					start = i
				}
				i += size
				continue
			}
			flush(i)
			b.WriteString(part[i : i+size])
			i += size
		}
		flush(len(part))
	}
	for _, m := range append(copyIDNoWord.FindAllStringIndex(s, -1), []int{len(s), len(s)}) {
		replace(s[last:m[0]])
		b.WriteString(s[m[0]:m[1]])
		last = m[1]
	}
	return b.String()
}

// gitHubLogin rewrites a value that is a GitHub login and nothing else.
func (x *copyPrivateIDs) gitHubLogin(login string) string {
	return strings.TrimPrefix(x.text("@"+login), "@")
}

func (x *copyPrivateIDs) roleAt(part string, i int) string {
	for _, role := range x.roleOrder {
		end := i + len(role)
		if !strings.HasPrefix(part[i:], role) {
			continue
		}
		if i > 0 && (part[i-1] == '-' || part[i-1] == '_') && !strings.HasSuffix(part[:i], "#b-") {
			continue
		}
		if end < len(part) {
			if r, _ := utf8.DecodeRuneInString(part[end:]); unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' {
				continue
			}
		}
		return role
	}
	return ""
}

func (x *copyPrivateIDs) json(raw string) (string, bool, error) {
	return x.jsonText(raw, x.text, x.text)
}

// jsonText rewrites each member name of a JSON value by key and each text by text. The member that one of
// logins names holds a GitHub login.
func (x *copyPrivateIDs) jsonText(raw string, key, text func(string) string, logins ...string) (string, bool, error) {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return "", false, err
	}
	changed := false
	rename := func(s string, by func(string) string) string {
		out := by(s)
		changed = changed || out != s
		return out
	}
	var walk func(v any) any
	walk = func(v any) any {
		switch v := v.(type) {
		case string:
			return rename(v, text)
		case []any:
			for i := range v {
				v[i] = walk(v[i])
			}
			return v
		case map[string]any:
			_, actor := v["kind"].(string)
			out := make(map[string]any, len(v))
			for k, e := range v {
				if origin, ok := e.(map[string]any); ok && actor && k == "origin" {
					out[k] = x.origin(origin, &changed)
					continue
				}
				if login, ok := e.(string); ok && slices.Contains(logins, k) {
					out[k] = rename(login, x.gitHubLogin)
					continue
				}
				out[rename(k, key)] = walk(e)
			}
			return out
		}
		return v
	}
	value = walk(value)
	if !changed {
		return raw, false, nil
	}
	out, err := json.Marshal(value)
	return string(out), true, err
}

func (x *copyPrivateIDs) origin(origin map[string]any, changed *bool) map[string]any {
	out := make(map[string]any, len(origin))
	for name, value := range origin {
		if text, ok := value.(string); ok {
			value = replacePrivateString(text, hashScrubSeed(x.seed, "actor", "origin."+name, 0))
			*changed = *changed || value != text
		}
		out[name] = value
	}
	return out
}

var copyOriginTexts = map[string]map[string]string{
	"session_titles":     {"title": "loadtest_copy.xs"},
	"message_deliveries": {"error": "loadtest_copy.xtitle"},
	"comment_deliveries": {"error": "loadtest_copy.xtitle", "resolve_error": "loadtest_copy.xtitle"},
}

const copyDeliveryEventTypes = `('message.delivery', 'comment.delivery')`

type copyGroupName struct {
	ID     string
	Length int
	Lower  string
}

func writeCopyGroupWords(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `select id::text, char_length(name), lower(name) from delivery_session_groups order by id`)
	if err != nil {
		return fmt.Errorf("read the delivery session groups: %w", err)
	}
	groups, err := pgx.CollectRows(rows, pgx.RowToStructByPos[copyGroupName])
	if err != nil {
		return fmt.Errorf("read the delivery session groups: %w", err)
	}
	ids := make([]string, len(groups))
	for i, g := range groups {
		ids[i] = g.ID
	}
	if _, err := tx.Exec(ctx, `create temporary table loadtest_group_words (id uuid primary key, word text not null) on commit drop`); err != nil {
		return fmt.Errorf("make the delivery session groups' words: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into loadtest_group_words select * from unnest($1::uuid[], $2::text[])`, ids, copyGroupWords(groups)); err != nil {
		return fmt.Errorf("write the delivery session groups' words: %w", err)
	}
	return nil
}

func copyGroupWords(groups []copyGroupName) []string {
	used := make(map[string]bool, 2*len(groups))
	hexAt := map[int]int{}
	for _, g := range groups {
		used[g.Lower] = true
		if strings.Trim(g.Lower, "0123456789abcdef") == "" {
			hexAt[len(g.Lower)]++
		}
	}
	words := make([]string, len(groups))
	for i, g := range groups {
		words[i] = copyGroupWord(g.ID, g.Length, used, hexAt)
		used[words[i]] = true
		hexAt[len(words[i])]++
	}
	return words
}

func copyGroupWord(id string, length int, used map[string]bool, hexAt map[int]int) string {
	for n := max(length, 1); ; n++ {
		if n < 16 && hexAt[n] >= 1<<(4*n) {
			continue
		}
		sum := md5.Sum([]byte(id))
		chain := hex.EncodeToString(sum[:])
		for len(chain) < n+31 {
			sum = md5.Sum(sum[:])
			chain += hex.EncodeToString(sum[:])
		}
		for at := 0; at+n <= len(chain); at++ {
			if word := chain[at : at+n]; !used[word] {
				return word
			}
		}
		for i := 0; ; i++ {
			if word := fmt.Sprintf("%0*x", n, i); !used[word] {
				return word
			}
		}
	}
}

func copyOriginColumn(table, column string) bool {
	rule := copyRules[table]
	_, kept := rule.KeptCols[column]
	return !kept && !copyBranchColumn(table, column) && !slices.Contains(rule.RepoCols, column)
}

const copyActorWordsPath = `$.** ? (exists (@.origin) || exists (@.token_name))`

func copyOriginRewrite(expr, udt string) (rewrite, held string) {
	value, cast := expr, ""
	if udt == "json" {
		value, cast = expr+"::jsonb", "::json"
	}
	held = value + " @? '" + copyActorWordsPath + "'"
	return fmt.Sprintf("case when %s then loadtest_copy.origins(%s)%s else %s end", held, value, cast, expr), held
}

func copyValueOriginRewrite(expr string) (rewrite, held string) {
	held = fmt.Sprintf(`case when left(%[1]s, 1) in ('{', '[') and (strpos(%[1]s, '"origin"') > 0 or strpos(%[1]s, '"token_name"') > 0) and pg_input_is_valid(%[1]s, 'jsonb') then %[1]s::jsonb @? '%[2]s' else false end`, expr, copyActorWordsPath)
	return fmt.Sprintf("case when %s then loadtest_copy.origins(%s::jsonb)::text else %s end", held, expr, expr), held
}

// copyAnswerers is, by table, where a row names the person who gave an answer. The server reads an
// ask.answered event as an answer only where that person is also its actor.
var copyAnswerers = map[string]struct{ column, path, login string }{
	"asks":   {"answer", "{user}", "t.answer #>> '{user}'"},
	"events": {"payload", "{answer,user}", "case when starts_with(t.type, 'ask.') then t.payload #>> '{answer,user}' end"},
}

func (x *copyPrivateIDs) rewriteAnswerers(ctx context.Context, tx pgx.Tx, tables []copyIDTable, privateProjects []string) error {
	for _, t := range tables {
		answerer, ok := copyAnswerers[t.name]
		if !ok {
			continue
		}
		where := answerer.login + " is not null and " + t.private
		rows, err := tx.Query(ctx, fmt.Sprintf("select distinct %s from %s t where %s", answerer.login, quoteIdent(t.name), where), privateProjects)
		if err != nil {
			return fmt.Errorf("read who answered in %s: %w", t.name, err)
		}
		logins, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("read who answered in %s: %w", t.name, err)
		}
		images := make([]string, len(logins))
		for i, login := range logins {
			images[i] = x.text(login)
		}
		if slices.Equal(images, logins) {
			continue
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`update %[1]s t set %[2]s = jsonb_set(t.%[2]s, '%[3]s', to_jsonb(m.image))
			from unnest($2::text[], $3::text[]) m (login, image) where %[4]s = m.login and m.image <> m.login and %[5]s`,
			quoteIdent(t.name), answerer.column, answerer.path, answerer.login, where), privateProjects, logins, images); err != nil {
			return fmt.Errorf("rename who answered in %s: %w", t.name, err)
		}
	}
	return nil
}

func (x *copyPrivateIDs) rewriteEventPath(raw json.RawMessage, path string) (json.RawMessage, bool, error) {
	if path == "" {
		out, differs, err := x.json(string(raw))
		return json.RawMessage(out), differs, err
	}
	switch raw[0] {
	case '[':
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil, false, err
		}
		changed := false
		for i, item := range items {
			out, differs, err := x.rewriteEventPath(item, path)
			if err != nil {
				return nil, false, err
			}
			items[i], changed = out, changed || differs
		}
		if !changed {
			return raw, false, nil
		}
		out, err := json.Marshal(items)
		return out, true, err
	case '{':
		var object map[string]json.RawMessage
		if err := json.Unmarshal(raw, &object); err != nil {
			return nil, false, err
		}
		name, rest, _ := strings.Cut(path, ".")
		if object[name] == nil {
			return raw, false, nil
		}
		out, differs, err := x.rewriteEventPath(object[name], rest)
		if err != nil || !differs {
			return raw, false, err
		}
		object[name] = out
		out, err = json.Marshal(object)
		return out, true, err
	default:
		return raw, false, nil
	}
}

func (x *copyPrivateIDs) rewriteEventReferences(ctx context.Context, tx pgx.Tx, privateProjects []string) error {
	where, err := scrubWhereClause(copyRules["events"])
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `declare loadtest_event_references no scroll cursor for
		select t.id, t.type, t.payload from events t where (`+where+`) and t.type = any($2::text[])`,
		privateProjects, slices.Sorted(maps.Keys(copyEventPaths))); err != nil {
		return err
	}
	for {
		rows, err := tx.Query(ctx, fmt.Sprintf("fetch forward %d from loadtest_event_references", copyScrubBatchRows), pgx.QueryExecModeSimpleProtocol)
		if err != nil {
			return err
		}
		type change struct {
			id      int64
			payload []byte
		}
		var changes []change
		count := 0
		var id int64
		var eventType string
		var raw []byte
		if _, err := pgx.ForEachRow(rows, []any{&id, &eventType, &raw}, func() error {
			count++
			var payload map[string]json.RawMessage
			if err := json.Unmarshal(raw, &payload); err != nil {
				return err
			}
			changed := false
			for name := range copyEventPaths[eventType] {
				top, rest, _ := strings.Cut(name, ".")
				if name == "changed" || payload[top] == nil {
					continue
				}
				out, differs, err := x.rewriteEventPath(payload[top], rest)
				if err != nil {
					return err
				}
				payload[top], changed = out, changed || differs
			}
			if changed {
				out, err := json.Marshal(payload)
				if err != nil {
					return err
				}
				changes = append(changes, change{id, out})
			}
			return nil
		}); err != nil {
			return err
		}
		for _, c := range changes {
			if _, err := tx.Exec(ctx, `update events set payload = $2::jsonb where id = $1`, c.id, c.payload); err != nil {
				return err
			}
		}
		if count < copyScrubBatchRows {
			break
		}
	}
	_, err = tx.Exec(ctx, "close loadtest_event_references")
	return err
}

// copyValueDocument tells a value tuple's JSON from its plain text. The server casts or decodes the
// JSON, and the id rule would take its null, and the n of an escaped line break, for a private word's.
func copyValueDocument(c copyRepoColumn, s string) bool {
	return c.name == "to_id" && copyRules[c.table].ValueTuplesOf != "" &&
		(strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[")) && json.Valid([]byte(s))
}

func (x *copyPrivateIDs) value(c copyRepoColumn, v any) (any, bool, error) {
	key, text := x.text, x.text
	switch c.table + "." + c.name {
	case "ci_check_maps.workflows":
		text = func(path string) string { return path }
	case "merge_window_code_owners.content":
		text = x.ownersText
	case "merge_window_passes.missing_facts":
		key = x.labelText
	case "merge_window_verdicts.title":
		text = x.labelText
	}
	one := func(s string) (string, bool, error) {
		if c.table == "issue_role_session_holders" && c.name == "claim" {
			if project, issue, role, ok := legionclaim.CutClaimToken(s); ok {
				out := legionclaim.RoleToken(legionclaim.ProjectToken(x.key(strings.ToUpper(project))), x.issueKey(issue), role)
				return out, out != s, nil
			}
		}
		form := ""
		if copyGitHubLogins[c.table] {
			form = copyLogins[c.table][c.name]
		}
		if form == copyLoginReviews {
			return x.jsonText(s, key, text, "login", "reviewer")
		}
		if c.typ == "json" || c.typ == "jsonb" || copyValueDocument(c, s) {
			return x.jsonText(s, key, text)
		}
		out := text(s)
		if form == copyLoginValue || form == copyLoginList {
			out = x.gitHubLogin(s)
		}
		return out, out != s, nil
	}
	switch v := v.(type) {
	case nil:
		return nil, false, nil
	case string:
		return one(v)
	case []byte:
		if !utf8.Valid(v) {
			return v, false, nil
		}
		out := x.text(string(v))
		return []byte(out), out != string(v), nil
	case []any:
		out := make([]*string, len(v))
		changed := false
		for i, e := range v {
			if e == nil {
				continue
			}
			s, ok := e.(string)
			if !ok {
				return nil, false, fmt.Errorf("the id rule reads no array element of type %T", e)
			}
			o, differs, err := one(s)
			if err != nil {
				return nil, false, err
			}
			out[i], changed = &o, changed || differs
		}
		return out, changed, nil
	}
	return nil, false, fmt.Errorf("the id rule reads no value of type %T", v)
}

func (x *copyPrivateIDs) rewriteRows(ctx context.Context, tx pgx.Tx, tables []copyIDTable, privateProjects, words []string) error {
	logins := slices.Sorted(maps.Keys(x.logins))
	origins := len(x.words) == 0 && len(logins) == 0 && len(x.keys) == 0 && len(x.roles) == 0
	var updates []string
	for n, t := range tables {
		columns := slices.DeleteFunc(slices.Clone(t.columns), func(c copyRepoColumn) bool {
			return copyBranchColumn(t.name, c.name) || origins && c.typ != "json" && c.typ != "jsonb"
		})
		if len(columns) == 0 || !t.holds && len(words) == 0 && len(logins) == 0 {
			continue
		}
		found, query, args := fmt.Sprintf("loadtest_id_found_%d", n), t.rewritten(), []any{words, logins}
		if t.holds {
			args = []any{privateProjects}
		}
		if unproven := t.unproven(); t.holds && unproven != "" && len(words)+len(logins) > 0 {
			query += " union " + unproven
			args = append(args, words, logins)
		}
		if tag, err := tx.Exec(ctx, fmt.Sprintf("create temp table %s on commit drop as %s", found, query), args...); err != nil {
			return fmt.Errorf("find the rows of %s the id rule rewrites: %w", t.name, err)
		} else if tag.RowsAffected() == 0 {
			continue
		}
		temp := fmt.Sprintf("loadtest_id_rows_%d", n)
		defs := []string{"rel oid", "tid text"}
		names := []string{"rel", "tid"}
		selects := []string{"t.tableoid", "t.ctid::text"}
		var sets, inputsChanged []string
		for i, c := range columns {
			col := fmt.Sprintf("c%d", i)
			typ, read := "text", "t."+quoteIdent(c.name)+"::text"
			switch {
			case c.array:
				typ, read = "text[]", "t."+quoteIdent(c.name)+"::text[]"
			case c.typ == "bytea":
				typ, read = "bytea", "t."+quoteIdent(c.name)
			}
			defs = append(defs, col+" "+typ)
			names = append(names, col)
			selects = append(selects, read)
			target := quoteIdent(c.typ)
			if c.array {
				target += "[]"
			}
			sets = append(sets, fmt.Sprintf("%s = x.%s::%s", quoteIdent(c.name), col, target))
			if t.name == "pull_request_heads" && c.name == "head_sha" {
				inputsChanged = append(inputsChanged, fmt.Sprintf("t.%s is distinct from x.%s::%s", quoteIdent(c.name), col, target))
			}
		}
		if len(inputsChanged) > 0 {
			sets = append(sets, "read_inputs_digest = case when t.read_inputs_digest is not null and ("+strings.Join(inputsChanged, " or ")+") then '' else t.read_inputs_digest end")
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf("declare loadtest_id_cursor no scroll cursor for select %s from pg_temp.%s f join %s t on t.tableoid = f.rel and t.ctid = f.tid",
			strings.Join(selects, ", "), found, quoteIdent(t.name))); err != nil {
			return fmt.Errorf("read the rows of %s the id rule rewrites: %w", t.name, err)
		}
		changed := false
		for {
			rows, err := tx.Query(ctx, fmt.Sprintf("fetch forward %d from loadtest_id_cursor", copyScrubBatchRows), pgx.QueryExecModeSimpleProtocol)
			if err != nil {
				return fmt.Errorf("read the rows of %s the id rule rewrites: %w", t.name, err)
			}
			var page [][]any
			count := 0
			for rows.Next() {
				count++
				vals, err := rows.Values()
				if err != nil {
					rows.Close()
					return err
				}
				row := []any{vals[0], vals[1]}
				differs := false
				for i, c := range columns {
					v, rewritten, err := x.value(c, vals[i+2])
					if err != nil {
						rows.Close()
						return fmt.Errorf("%s.%s: %w", t.name, c.name, err)
					}
					differs = differs || rewritten
					row = append(row, v)
				}
				if differs {
					page = append(page, row)
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			if len(page) > 0 {
				if !changed {
					if _, err := tx.Exec(ctx, fmt.Sprintf("create temp table %s (%s) on commit drop", temp, strings.Join(defs, ", "))); err != nil {
						return err
					}
				}
				changed = true
				if _, err := tx.CopyFrom(ctx, pgx.Identifier{temp}, names, pgx.CopyFromRows(page)); err != nil {
					return fmt.Errorf("write the rows of %s the id rule rewrites: %w", t.name, err)
				}
			}
			if count < copyScrubBatchRows {
				break
			}
		}
		if _, err := tx.Exec(ctx, "close loadtest_id_cursor"); err != nil {
			return err
		}
		if changed {
			updates = append(updates, fmt.Sprintf("u%d as (update %s t set %s from pg_temp.%s x where t.tableoid = x.rel and t.ctid = x.tid::tid returning 1)",
				len(updates), quoteIdent(t.name), strings.Join(sets, ", "), temp))
		}
	}
	if len(updates) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, "with "+strings.Join(updates, ",\n")+"\nselect 1"); err != nil {
		return fmt.Errorf("write the rewritten rows' words: %w", err)
	}
	return nil
}

func (x *copyPrivateIDs) renameRecord(rec *copyRecord) {
	for i := range rec.ProjectSpans {
		rec.ProjectSpans[i].Project = x.key(rec.ProjectSpans[i].Project)
	}
	for i, s := range rec.Census.IssuesByProjectStatus {
		rec.Census.IssuesByProjectStatus[i].Project, rec.Census.IssuesByProjectStatus[i].Status = x.key(s.Project), x.text(s.Status)
	}
	for i, e := range rec.Census.EventsByTypeHour {
		rec.Census.EventsByTypeHour[i].Type = x.text(e.Type)
	}
	if byType := rec.Census.EventTypes.Clone.ByType; byType != nil {
		renamed := make(map[string]int64, len(byType))
		for typ, n := range byType {
			renamed[x.text(typ)] += n
		}
		rec.Census.EventTypes.Clone.ByType = renamed
	}
	for i, w := range rec.WriteTargets.Targets {
		rec.WriteTargets.Targets[i].Project, rec.WriteTargets.Targets[i].EventType = x.key(w.Project), x.text(w.EventType)
	}
	for _, ranked := range [][]copyLargeIssue{rec.Largest.Clone, rec.Largest.Copy} {
		for i := range ranked {
			ranked[i].Key, ranked[i].Source = x.issueKey(ranked[i].Key), x.issueKey(ranked[i].Source)
			for j := range ranked[i].Replicas {
				ranked[i].Replicas[j].Key = x.issueKey(ranked[i].Replicas[j].Key)
			}
		}
	}
	rec.PrivateProjects = x.renamedKeys(rec.PrivateProjects)
}

func (x *copyPrivateIDs) issueKey(key string) string {
	project, number, ok := strings.Cut(key, "-")
	if !ok {
		return key
	}
	return x.key(project) + "-" + number
}

// copyPausedTriggers names, by table, the triggers that the rename of private keys pauses beside
// those that keep a table (KeptBy): the rename writes the rows of each table they write itself. The
// scope marks tell a reader who kept a comment list that a row beside a comment changed, and nobody
// reads the copy while it is written. A parent under its new key is the parent an issue had, so the
// issue owes its check states no settle for it.
var copyPausedTriggers = map[string][]string{
	"artifacts":   {"artifacts_scope_marks"},
	"asks":        {"asks_scope_marks"},
	"comments":    {"comments_scope_marks"},
	"graph_nodes": {"graph_nodes_scope_marks_insert", "graph_nodes_scope_marks_update"},
	"issues":      {"check_states_owe_reparented_approval"},
	"messages":    {"messages_scope_marks"},
	"embeddings":  {"meaning_vectors_insert", "meaning_vectors_update", "meaning_vectors_relabel", "meaning_vectors_clear"},
}

var copyReadinessTriggers = []string{"pull_request_heads_base_observation", "owe_workflow_task_readiness_write", "owe_workflow_task_readiness_trunk"}

func pauseKeptByTriggers(ctx context.Context, tx pgx.Tx, pause bool) (func() error, error) {
	if !pause {
		return func() error { return nil }, nil
	}
	var names, tables []string
	for table, rule := range copyRules {
		if rule.KeptBy == "" {
			continue
		}
		tables = append(tables, table)
		for name := range strings.SplitSeq(rule.KeptBy, ",") {
			names = append(names, strings.TrimSpace(name))
		}
	}
	for _, paused := range copyPausedTriggers {
		names = append(names, paused...)
	}
	return pauseTriggers(ctx, tx, names, tables)
}

func pauseTriggers(ctx context.Context, tx pgx.Tx, names, tables []string) (func() error, error) {
	if len(names) == 0 && len(tables) == 0 {
		return func() error { return nil }, nil
	}
	rows, err := tx.Query(ctx, `select c.relname::text, t.tgname::text, t.tgenabled::text from pg_trigger t join pg_class c on c.oid = t.tgrelid
		where c.relnamespace = 'public'::regnamespace and not t.tgisinternal and t.tgenabled <> 'D'
		  and (t.tgname = any($1::text[]) or c.relname = any($2::text[]))
		order by 1, 2`, names, tables)
	if err != nil {
		return nil, fmt.Errorf("read the triggers that keep rows: %w", err)
	}
	var paused []pausedTrigger
	var tr pausedTrigger
	if _, err := pgx.ForEachRow(rows, []any{&tr.table, &tr.name, &tr.enabled}, func() error {
		paused = append(paused, tr)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the triggers that keep rows: %w", err)
	}
	for _, p := range paused {
		if err := p.alter(ctx, tx, "disable"); err != nil {
			return nil, err
		}
	}
	return func() error {
		for _, p := range paused {
			if err := p.alter(ctx, tx, p.mode()); err != nil {
				return err
			}
		}
		return nil
	}, nil
}

type pausedTrigger struct{ table, name, enabled string }

func (p pausedTrigger) mode() string {
	switch p.enabled {
	case "A":
		return "enable always"
	case "R":
		return "enable replica"
	}
	return "enable"
}

func (p pausedTrigger) alter(ctx context.Context, tx pgx.Tx, mode string) error {
	_, err := tx.Exec(ctx, fmt.Sprintf("alter table %s %s trigger %s", quoteIdent(p.table), mode, quoteIdent(p.name)))
	return err
}

func dropOldKeyRows(ctx context.Context, tx pgx.Tx, byTable map[string][]copyRepoColumn, renames []copyRename) error {
	if len(renames) == 0 {
		return nil
	}
	olds := make([]string, len(renames))
	for i, r := range renames {
		olds[i] = regexp.QuoteMeta(r.old)
	}
	key := "^(" + strings.Join(olds, "|") + ")(-[0-9]+)?$"
	for _, table := range slices.Sorted(maps.Keys(byTable)) {
		rule := copyRules[table]
		if rule.Table != copyRuleReplicate && rule.Table != copyRuleGlobal {
			continue
		}
		var cols []string
		for _, col := range append(slices.Clone(rule.KeyCols), rule.ProjectKeyCol, rule.IssueKeyCol) {
			if col != "" && slices.ContainsFunc(byTable[table], func(c copyRepoColumn) bool { return c.name == col }) && !slices.Contains(cols, col) {
				cols = append(cols, col)
			}
		}
		var where []string
		for _, col := range cols {
			where = append(where, fmt.Sprintf("%s::text ~ $1", quoteIdent(col)))
		}
		if len(where) == 0 {
			continue
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf("delete from %s where %s", quoteIdent(table), strings.Join(where, " or ")), key); err != nil {
			return fmt.Errorf("drop the rows of %s that name a renamed key: %w", table, err)
		}
	}
	return nil
}
