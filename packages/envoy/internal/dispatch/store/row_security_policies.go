package store

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// RowSecurityPolicyName is the policy that judges the rows of a request.
const RowSecurityPolicyName = "dispatch_row_security"

// RowSecurityPolicy describes one RLS policy installed for a relation using source SQL expressions.
type RowSecurityPolicy struct {
	Name       string
	Command    string
	Permissive bool
	Roles      []string
	Using      string
	WithCheck  string
}

const (
	notARequest = "not (select public.dispatch_request_role())"
	// dispatch_request_role is false for OpenRole, since the functions that ask it hide nothing from that role. So the
	// policies of a table that is closed to requests name OpenRole as well.
	neitherRequestRole = "not (select public.dispatch_request_role() or current_user = '" + OpenRole + "')"
)

// openRolePolicy stands on each table that requests use. PostgreSQL drops a condition that is always true before it
// plans, so OpenRole keeps every index that the tables' owner has, as long as no restrictive policy reaches it.
var openRolePolicy = RowSecurityPolicy{Name: "dispatch_open_role", Command: "ALL", Permissive: true,
	Roles: []string{OpenRole}, Using: "true", WithCheck: "true"}

// closedToRequestsPolicy keeps the rows of a closed table for every other login. Without it row security hides them from a
// dump too, which then ends without an error and without the rows.
var closedToRequestsPolicy = RowSecurityPolicy{Name: "dispatch_other_roles", Command: "ALL", Permissive: true,
	Roles: []string{"public"}, Using: neitherRequestRole}

// rowSecurityPolicies lists every policy of a table whose rows hold their keys in the ordinary columns.
func rowSecurityPolicies(classes RowSecurityList, name string) ([]RowSecurityPolicy, error) {
	predicate, err := RowSecurityPredicate(classes, name, "", requestRowViewer)
	if err != nil {
		return nil, err
	}
	requests := RowSecurityPolicy{Name: RowSecurityPolicyName, Command: "ALL", Permissive: true,
		Roles: []string{RequestRole}, Using: predicate, WithCheck: predicate}
	if predicate == "false" {
		return []RowSecurityPolicy{requests, closedToRequestsPolicy}, nil
	}
	others := RowSecurityPolicy{Name: "dispatch_other_roles", Command: "ALL", Permissive: true,
		Roles: []string{"public"}, Using: notARequest}
	complete, limited, evidence := goingEvidenceConditions(name)
	if evidence {
		requests.Using = "(" + predicate + ") and (" + complete + ")"
	}
	policies := []RowSecurityPolicy{requests, others, openRolePolicy}
	if evidence {
		policies = append(policies, RowSecurityPolicy{Name: "dispatch_read_logins_evidence", Command: "SELECT",
			Roles: []string{readRole, LimitedReaderRole}, Using: limited})
	}
	if name == "events" {
		policies = append(policies, RowSecurityPolicy{Name: "dispatch_own_agent_mark_read", Command: "SELECT", Permissive: true,
			Roles: []string{RequestRole}, Using: `"type" = 'user_agent_state.updated'
		and ("payload" ->> 'login') = (select public.dispatch_viewer_person())`})
	}
	return policies, nil
}

// createSQL renders the policy for one relation, whose name is already quoted.
func (p RowSecurityPolicy) createSQL(relation string) string {
	sql := "create policy " + p.Name + " on " + relation
	if !p.Permissive {
		sql += " as restrictive"
	}
	if p.Command != "ALL" {
		sql += " for " + p.Command
	}
	if !slices.Equal(p.Roles, []string{"public"}) {
		sql += " to " + strings.Join(p.Roles, ", ")
	}
	if p.Using != "" {
		sql += " using (" + p.Using + ")"
	}
	if p.WithCheck != "" {
		sql += " with check (" + p.WithCheck + ")"
	}
	return sql + ";\n"
}

const fullMemberOfEveryProject = `((select public.dispatch_viewer_open()) and (select public.dispatch_search_sees_every_project()))`

// goingEvidenceConditions are what a row of a run's evidence needs beside its keys, since it copies words of other rows:
// a request reads it once its targets are known, or as a full member of every project. While a project is private, a
// login with one of the two read roles reads it only to dump the database. A post needs its run as well, which the reader
// sees by the rule of going_requests. The rule for the read roles asks the tables of dispatch_privacy_active() itself,
// because the deployment's scripts refuse a read login that may run a function of the tables' owner. Those scripts find
// the tables that a read login reads in part by the roles that a policy names.
func goingEvidenceConditions(name string) (complete, limited string, found bool) {
	switch name {
	case "going_request_sources", "going_request_posts", "going_events":
	default:
		return "", "", false
	}
	complete = `("target_project_keys" is not null and array_position("target_project_keys", null) is null
		and "target_owner_required" is not null and "target_parties" is not null) or ` + fullMemberOfEveryProject
	limited = `(select coalesce(pg_has_role(current_user, to_regrole('dispatch_dump_reader')::oid, 'USAGE'), false)
		or not (exists (select from public.projects where visibility is distinct from 'public')
			or exists (select from (select distinct on (project_key) state from public.project_privacy_preparations
				order by project_key, revision desc) newest where newest.state is distinct from 'cancelled')))`
	switch name {
	case "going_events":
		complete = `"name" <> 'item' or (` + complete + `)`
		limited = `"name" <> 'item' or ` + limited
	case "going_request_posts":
		complete = `(` + complete + `) and exists (select from public.going_requests r where r.id = "request_id")`
	}
	return complete, limited, true
}

var contentPolicies = tableStage{
	Step: "content_policy", First: "20261229080408", Other: "20261229080407", Wait: "3s",
	About:      "Stored-key policies restrict %s without locking another existing table.",
	AboutOther: "Stored-key policies restrict content while preserving non-request logins.",
}

// RowSecurityPolicyMigrations renders the policies of the content tables, but for those that ClosedLater leaves open.
func RowSecurityPolicyMigrations() ([]RowSecurityMigration, error) {
	classes := contentFinalRegistry()
	policies := map[string]string{}
	for _, name := range contentSQLTables() {
		if classes[name].ClosedLater != "" {
			continue
		}
		policy, err := rowSecurityPolicySQL(classes, name)
		if err != nil {
			return nil, err
		}
		policies[name] = policy
	}
	return classes.tableMigrations(contentPolicies, policies)
}

func rowSecurityPolicySQL(classes RowSecurityList, name string) (string, error) {
	table := classes[name]
	if table.TargetOnly {
		return "", nil
	}
	relation := pgx.Identifier{"public", name}.Sanitize()
	if table.View {
		return fmt.Sprintf("alter view %s set (security_invoker = true);\n", relation), nil
	}
	policies, err := rowSecurityPolicies(classes, name)
	if err != nil {
		return "", err
	}
	var sql strings.Builder
	fmt.Fprintf(&sql, "alter table only %s enable row level security;\n", relation)
	for _, policy := range policies {
		sql.WriteString(policy.createSQL(relation))
	}
	if policies[0].Using == "false" {
		fmt.Fprintf(&sql, "revoke select, insert, update, delete on %s from dispatch_app;\n", relation)
	}
	if table.Retirable {
		if table.PartitionOf == "" {
			return "", fmt.Errorf("row security: retirable table %s has no parent", name)
		}
		return fmt.Sprintf("do $retention$\nbegin\n  perform 'public.%s'::regclass;\n  if to_regclass('public.%s') is not null then\n    execute $policy$%s$policy$;\n  end if;\nend $retention$;\n", table.PartitionOf, name, sql.String()), nil
	}
	return sql.String(), nil
}

// RowSecuritySourcePredicate applies a server cache's stored source rule without exposing its identity rows.
func RowSecuritySourcePredicate(classes RowSecurityList, name, alias string, viewer RowSecurityViewer) (string, error) {
	table, found := classes[name]
	if !found || !table.Source {
		return "", fmt.Errorf("row security: %q has no stored source rule", name)
	}
	copy := maps.Clone(classes)
	table.Class, table.Source = RowSecurityLink, false
	copy[name] = table
	return RowSecurityPredicate(copy, name, alias, viewer)
}

func searchRecordPolicies(table string) []RowSecurityPolicy {
	reader := requestRowViewer
	reader.Person, reader.Session = "(select public.dispatch_viewer_person())", "(select public.dispatch_viewer_session())"
	reader.Unfinished = ReadsUnfinished("public.dispatch_viewer_open()", "public.dispatch_viewer_projects()")
	read := searchRecordPredicate("", reader)
	if table == "search_records" {
		return []RowSecurityPolicy{
			{Name: "dispatch_search_records_read", Command: "SELECT", Permissive: true, Roles: []string{RequestRole}, Using: read},
			{Name: "dispatch_search_records_lock", Command: "UPDATE", Permissive: true, Roles: []string{RequestRole}, Using: read, WithCheck: "false"},
			{Name: "dispatch_search_records_others", Command: "ALL", Permissive: true, Roles: []string{"public"}, Using: notARequest, WithCheck: notARequest},
			openRolePolicy,
		}
	}
	return []RowSecurityPolicy{
		{Name: "dispatch_search_opened_hits_read", Command: "SELECT", Permissive: true, Roles: []string{RequestRole}, Using: read},
		{Name: "dispatch_search_opened_hits_insert", Command: "INSERT", Permissive: true, Roles: []string{RequestRole}, WithCheck: `exists (select from public.search_records r where r.id = search_id) and (maker_key = 'person:' || (select public.dispatch_viewer_person()) or maker_key = 'session:' || (select public.dispatch_viewer_session()) or maker_key = 'deployment' and (select public.dispatch_viewer_person()) is null or maker_key is null and ` + fullMemberOfEveryProject + `)`},
		{Name: "dispatch_search_opened_hits_others", Command: "ALL", Permissive: true, Roles: []string{"public"}, Using: notARequest, WithCheck: notARequest},
		openRolePolicy,
	}
}

// RowSecuritySearchPoliciesSQL renders the function that the policies of the stored searches ask, then those policies.
func RowSecuritySearchPoliciesSQL() string {
	tables := []string{"search_opened_hits", "search_records"}
	var sql strings.Builder
	sql.WriteString("-- A stored search is read by its maker's rule and by the projects that it was held to.\nset local lock_timeout = '500ms';\n" + lockAtOnce("access exclusive", tables) +
		`create function public.dispatch_search_sees_every_project() returns boolean
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select public.dispatch_projects_cover_all((select public.dispatch_viewer_projects()))
$$;
revoke all on function public.dispatch_search_sees_every_project() from public;
grant execute on function public.dispatch_search_sees_every_project() to dispatch_app;
`)
	for _, name := range tables {
		relation := pgx.Identifier{"public", name}.Sanitize()
		fmt.Fprintf(&sql, "alter table only %s enable row level security;\n", relation)
		for _, policy := range searchRecordPolicies(name) {
			sql.WriteString(policy.createSQL(relation))
		}
	}
	return sql.String()
}

func (v RowSecurityViewer) readsUnfinished() string { return cmp.Or(v.Unfinished, v.Open) }

// ReadsUnfinished is RowSecurityViewer.Unfinished for a reader of a request: a full member, as the SQL in open says,
// while nothing is private, and otherwise one whose projects, the array in projects, are all there are.
func ReadsUnfinished(open, projects string) string {
	return "(select " + open + " and (not coalesce(public.dispatch_privacy_active(), true)" +
		" or public.dispatch_projects_cover_all(" + projects + ")))"
}

// rowSecurityPartitionSQL protects a partition that a server makes. The policy's text takes its rights from RequestRole
// alone, and the run of migrations that would make the rights of OpenRole equal is over.
func rowSecurityPartitionSQL(classes RowSecurityList, parent, name string) (string, error) {
	table, found := classes[parent]
	if !found {
		return "", fmt.Errorf("row security: unknown partitioned table %q", parent)
	}
	partitions := maps.Clone(classes)
	table.PartitionOf = parent
	partitions[name] = table
	policy, err := rowSecurityPolicySQL(partitions, name)
	if err != nil {
		return "", err
	}
	if table.Class == RowSecurityServer {
		policy += fmt.Sprintf("revoke all on %s from %s;\n", pgx.Identifier{"public", name}.Sanitize(), OpenRole)
	}
	return fmt.Sprintf("do $partition$\nbegin\n  if (select relrowsecurity from pg_catalog.pg_class where oid = 'public.%s'::regclass) then\n    execute $policy$%s$policy$;\n  end if;\nend $partition$;\n", parent, policy), nil
}
