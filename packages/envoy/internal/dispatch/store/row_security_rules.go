package store

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// RowSecurityViewer names SQL expressions yielding projects, full membership, and person parties.
//
// AllPublic yields whether the reader is a full member while no project is private, who then reads each row that
// names a project. It asks the settings of a request, which every login may set for itself, so a rule for another
// login than the requests' leaves it empty.
//
// FewRows is set for a statement that finds its rows by their ids. It compares each with the list itself, since what
// PostgreSQL would make of the list to compare many rows would serve that one call.
//
// Anonymous excludes caller-owned search history without requiring owner-run helper privileges.
type RowSecurityViewer struct {
	Projects  string
	Open      string
	Parties   string
	Person    string
	Session   string
	AllPublic string
	FewRows   bool
	// Unfinished yields whether the reader reads a row that lacks a key which the key fill still owes it. Empty means every
	// full member, as Open says.
	Unfinished string
	Anonymous  bool
	// NothingPrivate yields whether no project is private, as the server's rules read it (dispatch_privacy_active). Empty
	// means that the reader never counts on it.
	NothingPrivate string
}

var requestRowViewer = RowSecurityViewer{
	Projects:  "(select public.dispatch_viewer_projects())",
	Open:      "(select public.dispatch_viewer_open())",
	Parties:   "(select public.dispatch_viewer_parties())",
	AllPublic: "(select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))",
}

func (v RowSecurityViewer) readsUnfinished() string { return cmp.Or(v.Unfinished, v.Open) }

func (v RowSecurityViewer) whileAllPublic(column string) string {
	if v.AllPublic == "" {
		return ""
	}
	return "(" + column + " is not null and " + v.AllPublic + ") or "
}

func (v RowSecurityViewer) seesProject(key string) string {
	if v.FewRows {
		return v.whileAllPublic(key) + key + " = any((" + v.Projects + ")::text[])"
	}
	return v.whileAllPublic(key) + key + " in (select unnest((" + v.Projects + ")::text[]))"
}

func (v RowSecurityViewer) seesProjects(keys string) string {
	if v.FewRows {
		return v.whileAllPublic(keys) + keys + " <@ (" + v.Projects + ")::text[]"
	}
	return v.whileAllPublic(keys) + "((select coalesce(jsonb_object_agg(k, 1), '{}') from unnest((" + v.Projects + ")::text[]) k) ?& " + keys +
		" and array_position(" + keys + ", null) is null)"
}

// RowSecurityPredicate renders the stored-key rule without parent lookups or per-row functions.
func RowSecurityPredicate(classes RowSecurityList, name, alias string, viewer RowSecurityViewer) (string, error) {
	table, found := classes[name]
	if !found {
		return "", fmt.Errorf("row security: unknown table %q", name)
	}
	if table.TargetOnly {
		return "", fmt.Errorf("row security: %s has no installed home protection", name)
	}
	if len(table.CustomKeyColumns) != 0 && name != "search_records" && name != "search_opened_hits" {
		return "", fmt.Errorf("row security: %s has a specialized policy", name)
	}
	if viewer.Projects == "" || viewer.Open == "" || viewer.Parties == "" {
		return "", fmt.Errorf("row security: supply projects, full membership and person parties")
	}
	if name == "search_records" || name == "search_opened_hits" {
		return searchRecordPredicate(name, alias, viewer), nil
	}
	if table.Class == RowSecurityServer {
		return "false", nil
	}
	if table.Class == RowSecurityOpen {
		return "", fmt.Errorf("row security: nobody has judged whose rows %s holds", name)
	}
	if table.Class == RowSecurityNone {
		return "true", nil
	}
	column := func(name string) string {
		if alias == "" {
			return pgx.Identifier{name}.Sanitize()
		}
		return pgx.Identifier{alias, name}.Sanitize()
	}
	key := column(table.KeyColumn())
	home := viewer.seesProject(key)
	if classes.HoldsOwner(name) {
		owner, parties := column(table.OwnerColumn()), column(table.PartiesColumn())
		home += " or (" + key + " is null and ((" + viewer.Open + ") or (" + owner + " is not null and " + parties + " && (" + viewer.Parties + ")::text[])))"
	} else {
		home += " or (" + key + " is null and (" + viewer.Open + "))"
	}
	if !table.HasTargets() {
		return "(" + home + ")", nil
	}
	return "(" + home + ") and " + rowSecurityTargetPredicate(table, column, viewer), nil
}

func rowSecurityTargetPredicate(table RowSecurityTable, column func(string) string, viewer RowSecurityViewer) string {
	target := column(table.TargetColumn())
	guard := target + " = '' or " + viewer.seesProject(target)
	if table.EachTarget {
		guard = viewer.seesProjects(target)
	}
	if table.EveryProjectReader {
		guard += " or ('" + EveryProjectTarget + "' = any(" + target + ") and (" + viewer.Open + ") and (select public.dispatch_projects_cover_all((" + viewer.Projects + ")::text[])))"
	}
	owners := "not " + column("target_owner_required") + " or (" + viewer.Open + ") or " + column("target_parties") + " && (" + viewer.Parties + ")::text[]"
	return "((" + guard + ") or (" + target + " is null and (" + viewer.Open + "))) and ((" + owners + ") or (" + column("target_owner_required") + " is null and (" + viewer.Open + ")))"
}

// searchRecordPredicate is the rule of a stored search and of the hits opened from it. A search without a project filter can
// name items of every project that its maker saw. So while a project is private it is for its maker and for a reader of
// every project. names_project says whether it had such a filter: a number that was looked up in one project is none,
// although that project stands in filter_project_keys. A person's search without a project filter is the reader's own only
// where the reader names no session, as the server's rule (searchRecordSeenWhereSQL) lists it only at the person's own
// sign-in; a limited reader's own searches stay its agents' too, as that rule has it. The policy gives more than that rule
// in these cases alone: to a personal token that names no session, which it cannot tell from the person's own sign-in; the
// search of an agent that has worked in a project the reader does not see, since the policy asks maker_project_key, the
// project of the agent when the record was stamped, and the rule every project that the agent has worked in; to a reader
// of every project, the search of an agent that was never recorded, whose maker_project_key marks every project; while
// nothing is private, a search whose list of projects was cut off, since the reader's projects then hold every public one
// (dispatch_viewer_projects adds them only for a full member, never for a limited one);
// to a restricted member, their own key search; a key search whose key names a project made after it; and to a restricted
// reader, its own search without a project filter (its person's where it names no session, its session's, or one that its
// session made for its person), which the rule of a hit it opened (searchRecordOfItsMakerSeenSQL) gives it.
func searchRecordPredicate(name, alias string, viewer RowSecurityViewer) string {
	if viewer.Anonymous {
		return "false"
	}
	column := func(name string) string {
		if alias == "" {
			return pgx.Identifier{name}.Sanitize()
		}
		return pgx.Identifier{alias, name}.Sanitize()
	}
	person, session := viewer.Person, viewer.Session
	if person == "" {
		person = "null::text"
	}
	if session == "" {
		session = "null::text"
	}
	filter, truncated, maker, makerProject := column("filter_project_keys"), column("filter_projects_truncated"), column("maker_key"), column("maker_project_key")
	everyProject := "(select public.dispatch_projects_cover_all((" + viewer.Projects + ")::text[]))"
	own := maker + " = 'person:' || (" + person + ") or " + maker + " = 'session:' || (" + session + ")"
	ownUnfiltered := "(" + maker + " = 'person:' || (" + person + ") and (" + session + ") is null) or " + maker + " = 'session:' || (" + session + ")"
	searchedFor := column("acting_session") + " = (" + session + ")"
	if name == "search_opened_hits" {
		searchedFor = "exists (select from public.search_records searched where searched.id = " + column("search_id") + " and searched.acting_session = (" + session + "))"
	}
	unfiltered := column("names_project") + " or " + ownUnfiltered + " or " + searchedFor + " or " + everyProject
	if viewer.NothingPrivate != "" {
		unfiltered += " or " + viewer.NothingPrivate
	}
	return "case when " + filter + " is null or " + truncated + " is null or " + maker + " is null then (" + viewer.readsUnfinished() + ") else " +
		"(" + viewer.seesProjects(filter) + ") and (cardinality(" + filter + ") > 0 or (" + viewer.Open + ") or " + ownUnfiltered + " or " + searchedFor + ") and (" + unfiltered + ") and (not " + truncated + " or " + everyProject + ") and " +
		"(case when (" + viewer.Open + ") then " + maker + " not like 'session:%' or " + makerProject + " is null or " + viewer.seesProject(makerProject) +
		" or " + maker + " = 'session:' || (" + session + ") or " + makerProject + " = '" + EveryProjectTarget + "' and " + everyProject + " else " +
		own + " end) end"
}

// RowSecurityPolicyName is the policy that judges the rows of a request.
const RowSecurityPolicyName = "dispatch_row_security"

const notARequest = "not (select public.dispatch_request_role())"

// openRolePolicy stands on each table that requests use. PostgreSQL drops a condition that is always true before it
// plans, so OpenRole keeps every index that the tables' owner has, as long as no restrictive policy reaches it.
var openRolePolicy = RowSecurityPolicy{Name: "dispatch_open_role", Command: "ALL", Permissive: true,
	Roles: []string{OpenRole}, Using: "true", WithCheck: "true"}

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

// RequestRule is the condition that the policies of table put on each row that a request reads, over the row's own columns by
// their bare names. found is false for a table that has no such policy, and for one whose policy closes it to requests or
// reads another table, whose own policy would not hold a statement of the tables' owner.
func RequestRule(table string) (rule string, found bool) {
	class := RowSecurityClasses[table]
	if !class.installed() || class.Class == RowSecurityServer || class.TargetOnly || len(class.CustomKeyColumns) != 0 {
		return "", false
	}
	policies, err := rowSecurityPolicies(RowSecurityClasses, table)
	if err != nil {
		panic(err)
	}
	var rules []string
	for _, policy := range policies {
		if slices.Contains(policy.Roles, RequestRole) {
			rules = append(rules, "("+policy.Using+")")
		}
	}
	rule = strings.Join(rules, " or ")
	return rule, !strings.Contains(rule, "from public.")
}
