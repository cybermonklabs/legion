//go:build testhooks

package store

import (
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

var contentPolicies = tableStage{
	Step: "content_policy", First: "20261229080408", Other: "20261229080407", Wait: "3s",
	About:      "Stored-key policies restrict %s without locking another existing table.",
	AboutOther: "Stored-key policies restrict content while preserving non-request logins.",
}

// closedAfterContentPolicies are content tables whose policies stand in a later migration than the files that
// RowSecurityPolicyMigrations renders. A released file never changes, so a table that a later one closes is named here.
var closedAfterContentPolicies = []string{
	"agreements",
	"podview_metric_cache", "push_deliveries", "push_subscriptions", "request_key_steps", "request_keys",
	"route_roster_session_projects", "search_term_stats", "search_term_totals", "search_upkeep_counts",
	"search_upkeep_issues", "session_moves", "session_projects", "session_reached_projects",
	"search_term_queue", "search_upkeep_mark_texts", "search_upkeep_marks", "search_upkeep_state", "search_upkeep_window_ages",
}

// RowSecurityPolicyMigrations renders the policies of the content tables, but for those that ClosedLater leaves open and
// those of closedAfterContentPolicies.
func RowSecurityPolicyMigrations() ([]RowSecurityMigration, error) {
	classes := contentFinalRegistry()
	policies := map[string]string{}
	for _, name := range contentSQLTables() {
		if classes[name].ClosedLater != "" || slices.Contains(closedAfterContentPolicies, name) || classes[name].Class == RowSecurityOpen {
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

func searchRecordPolicies(table string) []RowSecurityPolicy {
	reader := requestRowViewer
	reader.Person, reader.Session, reader.NothingPrivate = "(select public.dispatch_viewer_person())", "(select public.dispatch_viewer_session())", searchNothingPrivate
	reader.Unfinished = ReadsUnfinished("public.dispatch_viewer_open()", "public.dispatch_viewer_projects()")
	read := searchRecordPredicate(table, "", reader)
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

// RowSecuritySearchPoliciesSQL renders the policies by which a stored search is read.
func RowSecuritySearchPoliciesSQL() string {
	tables := []string{"search_opened_hits", "search_records"}
	var sql strings.Builder
	sql.WriteString("-- A restricted reader reads its own search without a project filter, as the server's rule of a hit it opened does (searchRecordOfItsMakerSeenSQL), so the note of that hit is not refused.\nset local lock_timeout = '500ms';\n" + lockAtOnce("access exclusive", tables))
	for _, name := range tables {
		for _, policy := range searchRecordPolicies(name) {
			if policy.Command == "SELECT" || policy.Command == "UPDATE" {
				fmt.Fprintf(&sql, "alter policy %s on %s using (%s);\n", policy.Name, pgx.Identifier{"public", name}.Sanitize(), policy.Using)
			}
		}
	}
	return sql.String()
}

// ReadsUnfinished is RowSecurityViewer.Unfinished for a reader of a request: a full member, as the SQL in open says,
// while nothing is private, and otherwise one whose projects, the array in projects, are all there are.
func ReadsUnfinished(open, projects string) string {
	return "(select " + open + " and (not coalesce(public.dispatch_privacy_active(), true)" +
		" or public.dispatch_projects_cover_all(" + projects + ")))"
}
