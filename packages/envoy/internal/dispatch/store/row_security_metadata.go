package store

import (
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// RowSecurityPlacement holds SQL expressions over row alias t describing whether a row's home key
// came from a parent or from its writer, and what project that writer named.
type RowSecurityPlacement struct {
	RowProject         string
	WriterDecides      string
	WriterProject      string
	WriterProjectKnown string
	WriterOrigin       string
	RecipientProject   string
}

// RowSecurityPolicy describes one RLS policy installed for a relation using source SQL expressions.
type RowSecurityPolicy struct {
	Name       string
	Command    string
	Permissive bool
	Roles      []string
	Using      string
	WithCheck  string
}

// RowSecurityMetadata holds the canonical contraction metadata for one relation.
type RowSecurityMetadata struct {
	Columns      []RowSecurityColumn
	Complete     string
	ExpectedKeys string
	Placement    RowSecurityPlacement
	Policies     []RowSecurityPolicy
	Source       bool
	CopyColumns  []string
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

// rowSecurityPolicies lists every policy of a table whose rows hold their keys in the ordinary columns.
func rowSecurityPolicies(classes RowSecurityList, name string) ([]RowSecurityPolicy, error) {
	predicate, err := RowSecurityPredicate(classes, name, "", requestRowViewer)
	if err != nil {
		return nil, err
	}
	requests := RowSecurityPolicy{Name: RowSecurityPolicyName, Command: "ALL", Permissive: true,
		Roles: []string{RequestRole}, Using: predicate, WithCheck: predicate}
	others := RowSecurityPolicy{Name: "dispatch_other_roles", Command: "ALL", Permissive: true,
		Roles: []string{"public"}, Using: notARequest}
	if predicate == "false" {
		others.Using = neitherRequestRole
		return []RowSecurityPolicy{requests, others}, nil
	}
	if complete, limited, evidence := goingEvidenceConditions(name); evidence {
		requests.Using = "(" + predicate + ") and (" + complete + ")"
		others.Using, others.WithCheck = notARequest+" and ("+limited+")", notARequest
	}
	policies := []RowSecurityPolicy{requests, others, openRolePolicy}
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

// RowSecurityMetadataFor returns the canonical stored-key, completeness, expected-key, provenance
// and policy-source metadata for table, covering generic, Source and specialized search relations.
func RowSecurityMetadataFor(classes RowSecurityList, table string) (RowSecurityMetadata, error) {
	entry, found := classes[table]
	if !found {
		return RowSecurityMetadata{}, fmt.Errorf("row security: unknown table %q", table)
	}
	if table == "issues" {
		return issueRowSecurityMetadata(classes)
	}
	if entry.TargetOnly {
		return RowSecurityMetadata{}, fmt.Errorf("row security: %s keeps only its target, and its source is not settled", table)
	}
	if slices.ContainsFunc(entry.Parents, func(parent RowSecurityParent) bool { return parent.Table == "repo_projects" }) {
		return RowSecurityMetadata{}, fmt.Errorf("row security: %s has unresolved repository ownership authority; legacy routing is not ownership evidence", table)
	}
	if table == "search_records" || table == "search_opened_hits" {
		return searchRecordMetadata(classes, table), nil
	}
	if len(entry.CustomKeyColumns) != 0 {
		return RowSecurityMetadata{}, fmt.Errorf("row security: %s lacks specialized metadata", table)
	}
	policies, err := rowSecurityPolicies(classes, table)
	if err != nil {
		return RowSecurityMetadata{}, err
	}
	metadata := RowSecurityMetadata{
		Columns:  RowSecurityColumns(classes, table),
		Policies: policies,
		Source:   entry.Source,
	}
	if entry.HasTargets() {
		metadata.CopyColumns = []string{"copied_project_keys", "copied_owner_required", "copied_parties"}
	}
	if !entry.Keyed() {
		metadata.Placement = RowSecurityPlacement{
			RowProject:         "null::text",
			WriterDecides:      "false",
			WriterProject:      "null::text",
			WriterProjectKnown: "true",
			WriterOrigin:       "'owner'",
			RecipientProject:   "null::text",
		}
		return metadata, nil
	}
	if _, complete, ok := RowSecurityKeyCheck(classes, table); ok {
		metadata.Complete = complete
		if slices.Contains(retainedDocumentRevisionTables, table) && entry.Owner != "" {
			metadata.Complete = "(" + metadata.Complete + ") and (" + documentRevisionSourceComplete(table) + ")"
		}
		if table == "going_request_sources" || table == "going_request_posts" || table == "going_events" {
			metadata.Complete = "(" + metadata.Complete + ") and (copied_project_keys is not null and array_position(copied_project_keys, null) is null)"
		}
	}
	expected, err := classes.keysOfRow(table, false)
	if err != nil {
		return RowSecurityMetadata{}, err
	}
	metadata.ExpectedKeys = expected
	metadata.Placement = classes.placementOfRow(table)
	return metadata, nil
}

func (l RowSecurityList) placementOfRow(name string) RowSecurityPlacement {
	table := l[name]
	placement := RowSecurityPlacement{
		RowProject:         "t." + table.KeyColumn(),
		WriterDecides:      "false",
		WriterProject:      "null::text",
		WriterProjectKnown: "true",
		WriterOrigin:       "'parent'",
		RecipientProject:   "null::text",
	}
	if table.Writer {
		placement.WriterDecides = "t.writer_decides"
		placement.WriterProject = "t.writer_project"
		placement.WriterProjectKnown = "t.writer_project_known"
		placement.WriterOrigin = "t.writer_origin"
		placement.RecipientProject = "t.recipient_project"
	}
	return placement
}

func searchRecordMetadata(classes RowSecurityList, table string) RowSecurityMetadata {
	reader := requestRowViewer
	reader.Person, reader.Session = "(select public.dispatch_viewer_person())", "(select public.dispatch_viewer_session())"
	readPolicy := searchRecordPredicate("", reader)
	complete := `filter_project_keys is not null and array_position(filter_project_keys, null) is null` +
		` and not ('' = any(filter_project_keys)) and filter_projects_truncated is not null` +
		` and maker_key is not null and maker_key <> '' and (maker_project_key is null or maker_project_key <> '')`
	if table == "search_records" {
		return RowSecurityMetadata{
			Columns:  RowSecurityColumns(classes, table),
			Complete: complete,
			ExpectedKeys: `select` +
				` array(select distinct key from (` +
				` select jsonb_array_elements_text(coalesce(t.filters->'projects', '[]'::jsonb)) as key` +
				` union all select t.filters->>'number_project' where t.filters ? 'number_project'` +
				` ) named where key is not null order by key) as key_filter_project_keys,` +
				` coalesce((t.filters->>'project_count')::integer, 0) > jsonb_array_length(coalesce(t.filters->'projects', '[]'::jsonb)) as key_filter_projects_truncated,` +
				` case when t.caller_kind = 'session' then 'session:' || t.caller_id` +
				` when t.caller_kind in ('user', 'token') or (t.caller_kind = 'broker-token' and t.caller_id not like 'service:%' and t.caller_id not like 'ci-results:%')` +
				` then 'person:' || public.user_threads_login(t.caller_id) else 'deployment' end as key_maker_key,` +
				` case when t.caller_kind = 'session' then case` +
				` when t.filter_project_keys is null or t.filter_projects_truncated is null or t.maker_key is null` +
				` then (select s.project_key from public.agent_sessions s where s.id = t.caller_id)` +
				` else t.maker_project_key end end as key_maker_project_key`,
			Placement: RowSecurityPlacement{
				RowProject:         "null::text",
				WriterDecides:      "false",
				WriterProject:      "null::text",
				WriterProjectKnown: "true",
				WriterOrigin:       "'owner'",
				RecipientProject:   "null::text",
			},
			Policies: []RowSecurityPolicy{
				{Name: "dispatch_search_records_read", Command: "SELECT", Permissive: true, Roles: []string{"dispatch_app"}, Using: readPolicy},
				{Name: "dispatch_search_records_lock", Command: "UPDATE", Permissive: true, Roles: []string{"dispatch_app"}, Using: readPolicy, WithCheck: "false"},
				{Name: "dispatch_search_records_others", Command: "ALL", Permissive: true, Roles: []string{"public"}, Using: notARequest, WithCheck: notARequest},
				openRolePolicy,
			},
		}
	}
	return RowSecurityMetadata{
		Columns:  RowSecurityColumns(classes, table),
		Complete: complete,
		ExpectedKeys: `select r.filter_project_keys as key_filter_project_keys,` +
			` r.filter_projects_truncated as key_filter_projects_truncated,` +
			` r.maker_key as key_maker_key, r.maker_project_key as key_maker_project_key` +
			` from public.search_records r where r.id = t.search_id`,
		Placement: RowSecurityPlacement{
			RowProject:         "null::text",
			WriterDecides:      "false",
			WriterProject:      "null::text",
			WriterProjectKnown: "true",
			WriterOrigin:       "case when exists (select from public.search_records r where r.id = t.search_id) then 'parent' else 'unknown' end",
			RecipientProject:   "null::text",
		},
		Policies: []RowSecurityPolicy{
			{Name: "dispatch_search_opened_hits_read", Command: "SELECT", Permissive: true, Roles: []string{"dispatch_app"}, Using: readPolicy},
			{Name: "dispatch_search_opened_hits_insert", Command: "INSERT", Permissive: true, Roles: []string{"dispatch_app"}, WithCheck: `exists (select from public.search_records r where r.id = search_id) and (maker_key = 'person:' || (select public.dispatch_viewer_person()) or maker_key = 'session:' || (select public.dispatch_viewer_session()) or maker_key = 'deployment' and (select public.dispatch_viewer_person()) is null or maker_key is null and ` + fullMemberOfEveryProject + `)`},
			{Name: "dispatch_search_opened_hits_others", Command: "ALL", Permissive: true, Roles: []string{"public"}, Using: notARequest, WithCheck: notARequest},
			openRolePolicy,
		},
	}
}

// rowSecurityExpectedKeyDifferenceSQL is whether a row, t, holds other keys than its stamp would give it now.
func rowSecurityExpectedKeyDifferenceSQL(metadata RowSecurityMetadata) string {
	stored := make([]string, len(metadata.Columns))
	expected := make([]string, len(metadata.Columns))
	for index, column := range metadata.Columns {
		stored[index] = "t." + pgx.Identifier{column.Name}.Sanitize()
		expected[index] = "k." + pgx.Identifier{"key_" + column.Name}.Sanitize()
	}
	return "row(" + strings.Join(stored, ", ") + ") is distinct from (select row(" + strings.Join(expected, ", ") + ") from (" + metadata.ExpectedKeys + ") k)"
}
