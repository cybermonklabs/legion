//go:build testhooks

package store

import (
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/text"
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

// RowSecurityMetadata holds the canonical contraction metadata for one relation.
type RowSecurityMetadata struct {
	Columns      []RowSecurityColumn
	Complete     string
	ExpectedKeys string
	Placement    RowSecurityPlacement
	Source       bool
	CopyColumns  []string
	Policies     []RowSecurityPolicy
}

// RowSecurityMetadataFor returns the canonical stored-key, completeness, expected-key, provenance and policy metadata for
// table.
func RowSecurityMetadataFor(classes RowSecurityList, table string) (RowSecurityMetadata, error) {
	metadata, err := requestMetadataFor(classes, table)
	if err != nil {
		return RowSecurityMetadata{}, err
	}
	policy, ruled, err := classes.readLoginPolicy(table)
	if err != nil {
		return RowSecurityMetadata{}, err
	}
	if ruled {
		metadata.Policies = append(metadata.Policies, policy)
	}
	return metadata, nil
}

func requestMetadataFor(classes RowSecurityList, table string) (RowSecurityMetadata, error) {
	entry, found := classes[table]
	if !found {
		return RowSecurityMetadata{}, fmt.Errorf("row security: unknown table %q", table)
	}
	if table == "issues" {
		return issueRowSecurityMetadata(classes)
	}
	if entry.TargetOnly && !entry.sourceRuled() {
		return RowSecurityMetadata{}, fmt.Errorf("row security: %s keeps only its target, and its source is not settled", table)
	}
	if !entry.sourceRuled() && slices.ContainsFunc(entry.Parents, func(parent RowSecurityParent) bool { return parent.Table == "repo_projects" }) {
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
			metadata.Complete = "(" + metadata.Complete + ") and (t." + entry.KeyColumn() + " = '" + NobodyTarget + "' or " + documentRevisionSourceComplete(table) + ")"
		}
		if table == "going_request_sources" || table == "going_request_posts" || table == "going_events" {
			metadata.Complete = "(" + metadata.Complete + ") and (copied_project_keys is not null and array_position(copied_project_keys, null) is null or " +
				entry.holdsMarker("target_project_keys", []string{NobodyTarget}) + ")"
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
	if table.TargetOnly {
		placement.RowProject, placement.WriterOrigin = "null::text", "'owner'"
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
	metadata := RowSecurityMetadata{
		Columns:  RowSecurityColumns(classes, table),
		Policies: searchRecordPolicies(table),
		Complete: `filter_project_keys is not null and array_position(filter_project_keys, null) is null` +
			` and not ('' = any(filter_project_keys)) and filter_projects_truncated is not null and names_project is not null` +
			` and maker_key is not null and maker_key <> '' and (maker_project_key is null or maker_project_key <> '')`,
		Placement: RowSecurityPlacement{
			RowProject:         "null::text",
			WriterDecides:      "false",
			WriterProject:      "null::text",
			WriterProjectKnown: "true",
			WriterOrigin:       "'owner'",
			RecipientProject:   "null::text",
		},
	}
	if table == "search_opened_hits" {
		metadata.ExpectedKeys = `select r.filter_project_keys as key_filter_project_keys,` +
			` r.filter_projects_truncated as key_filter_projects_truncated, r.names_project as key_names_project,` +
			` r.maker_key as key_maker_key, r.maker_project_key as key_maker_project_key` +
			` from public.search_records r where r.id = t.search_id`
		metadata.Placement.WriterOrigin = "case when exists (select from public.search_records r where r.id = t.search_id) then 'parent' else 'unknown' end"
		return metadata
	}
	kept := `coalesce(t.filters->'projects', '[]'::jsonb)`
	keyProjects := `case when t.shape = 'issue-key' then array` + text.WrittenKeyProjectsSQL("t.words") + ` else '{}' end`
	metadata.ExpectedKeys = `select` +
		` array(select distinct key from (` +
		` select jsonb_array_elements_text(` + kept + `) as key` +
		` union all select t.filters->>'number_project' where t.filters ? 'number_project'` +
		` union all select p.key from public.projects p where p.key = any(` + keyProjects + `)` +
		` ) named where key is not null order by key) as key_filter_project_keys,` +
		` coalesce((t.filters->>'project_count')::integer, 0) > jsonb_array_length(` + kept + `)` +
		` + (select count(*) from unnest(` + keyProjects + `) as of_key (key) where not ` + kept + ` ? of_key.key) as key_filter_projects_truncated,` +
		` jsonb_array_length(` + kept + `) > 0 as key_names_project,` +
		` case when t.caller_kind = 'session' then 'session:' || t.caller_id` +
		` when t.caller_kind in ('user', 'token') or (t.caller_kind = 'broker-token' and t.caller_id not like 'service:%' and t.caller_id not like 'ci-results:%')` +
		` then 'person:' || public.user_threads_login(t.caller_id) else 'deployment' end as key_maker_key,` +
		` case when t.caller_kind = 'session' then case` +
		` when t.filter_project_keys is not null and t.filter_projects_truncated is not null and t.maker_key is not null then t.maker_project_key` +
		` when exists (select from public.agent_sessions s where s.id = t.caller_id)` +
		` then (select s.project_key from public.agent_sessions s where s.id = t.caller_id)` +
		` else '` + EveryProjectTarget + `' end end as key_maker_project_key`
	return metadata
}

// KeysOwedSQL is the condition on a row t of the table under which the key fill, comparing every row, would write other
// keys into it. It reads and locks nothing. A table without keys of this list, and one whose keys its own columns state
// (CustomKeyColumns), gives an error.
//
// A row that keeps a key on purpose is not owed, so a count of 0 says nothing of these:
//   - A row that its writer places keeps the placement that it stored: what an agent wrote before its session had a
//     project stays the agent's own, though the session has one now.
//   - Copied text keeps the projects of the text at the time of the copy, and of the agent that wrote it.
//   - A row whose source is missing keeps its mark, and so does a row of the command bar that nobody can place.
func (l RowSecurityList) KeysOwedSQL(name string) (string, error) {
	table, found := l[name]
	if !found || !table.installed() || len(table.CustomKeyColumns) != 0 {
		return "", fmt.Errorf("row security: %s has no keys that the list gives", name)
	}
	keys, stale, err := l.staleKeys(name)
	if err != nil {
		return "", err
	}
	return "exists (select from (" + keys + ") k where " + stale + ")", nil
}
