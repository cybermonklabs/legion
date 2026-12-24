package asof

import "slices"

const projectDefaultsRecordedFrom = `'2026-11-15T07:01:28Z'::timestamptz`

const (
	projectDefaultRepoMigration = "20261119000230"
	projectDefaultRepoBegan     = `(select m.applied_at from public.schema_migrations m where m.version = ` + projectDefaultRepoMigration + `)`
)

var (
	projectTypes         = []string{"project.created", "project.updated"}
	defaultAssigneeTypes = []string{"settings.project_default_assignee.updated"}
	projectSettingTypes  = slices.Concat(projectTypes, defaultAssigneeTypes)
)

var (
	projectList         = sqlList(projectTypes)
	defaultAssigneeList = sqlList(defaultAssigneeTypes)
)

func ProjectSettingTypes() []string { return slices.Clone(projectSettingTypes) }

func projectsShadow(cut string) string {
	return `select p.key as key,
		p.name as name,
		p.next_number - (
			select count(*) from public.projects_history h
			where h.kind = 'issue.created' and h.created_at > ` + cut + ` and h.numbered_project_key = p.key
		)::integer as next_number,
		p.created_at as created_at,
		coalesce((select h.event_seq from public.projects_history h where h.project_key = p.key and h.created_at <= ` + cut + `
			order by h.event_seq desc limit 1), 0) as last_seq,
		coalesce(
			(select h.assignee from public.projects_history h
				where h.project_key = p.key and h.kind in ` + defaultAssigneeList + ` and h.created_at <= ` + cut + `
				order by h.event_seq desc limit 1),
			case when ` + cut + ` >= ` + projectDefaultsRecordedFrom + ` and not exists (
				select from public.projects_history h
				where h.project_key = p.key and h.kind in ` + defaultAssigneeList + ` and h.created_at > ` + cut + `)
			then p.default_assignee end) as default_assignee,
		coalesce(
			(select h.gated_steps from public.projects_history h
				where h.project_key = p.key and h.kind in ` + projectList + ` and h.created_at <= ` + cut + `
				order by h.event_seq desc limit 1),
			case when not exists (
				select from public.projects_history h
				where h.project_key = p.key and h.kind in ` + projectList + ` and h.created_at > ` + cut + `)
			then p.gated_steps else '{}'::text[] end) as gated_steps,
		p.owner as owner,
		p.visibility as visibility,
		p.slack_channels as slack_channels,
		p.slack_channels_changed_at as slack_channels_changed_at,
		case
			when exists (
				select from public.projects_history h
				where h.project_key = p.key and h.kind in ` + projectList + ` and h.created_at <= ` + cut + `
					and h.created_at >= ` + projectDefaultRepoBegan + `)
			then (select h.default_repo from public.projects_history h
				where h.project_key = p.key and h.kind in ` + projectList + ` and h.created_at <= ` + cut + `
					and h.created_at >= ` + projectDefaultRepoBegan + `
				order by h.event_seq desc limit 1)
			when ` + cut + ` >= ` + projectDefaultRepoBegan + ` and not exists (
				select from public.projects_history h
				where h.project_key = p.key and h.kind in ` + projectList + ` and h.created_at > ` + cut + `)
			then p.default_repo
			else null::text
		end as default_repo,
		coalesce(
			(select coalesce(h.proven_sessions, false) from public.projects_history h
				where h.project_key = p.key and h.kind in ` + projectList + ` and h.created_at <= ` + cut + `
				order by h.event_seq desc limit 1),
			case when not exists (
				select from public.projects_history h
				where h.project_key = p.key and h.kind in ` + projectList + ` and h.created_at > ` + cut + `)
			then p.proven_sessions else false end) as proven_sessions
	from public.projects p
	where p.created_at <= ` + cut
}

func projectsPayloadShadow(cut string) string {
	return `select p.key as key,
		p.name as name,
		p.next_number - (
			select count(*) from public.events e
			where e.type = 'issue.created' and e.created_at > ` + cut + ` and e.payload->>'project' = p.key
		)::integer as next_number,
		p.created_at as created_at,
		coalesce((select e.seq from public.events e where e.project_key = p.key and e.created_at <= ` + cut + `
			order by e.seq desc limit 1), 0) as last_seq,
		coalesce(
			(select e.payload->>'assignee' from public.events e
				where e.project_key = p.key and e.type in ` + defaultAssigneeList + ` and e.created_at <= ` + cut + `
				order by e.seq desc limit 1),
			case when ` + cut + ` >= ` + projectDefaultsRecordedFrom + ` and not exists (
				select from public.events e
				where e.project_key = p.key and e.type in ` + defaultAssigneeList + ` and e.created_at > ` + cut + `)
			then p.default_assignee end) as default_assignee,
		coalesce(
			(select ` + textArray(`e.payload->'gated_steps'`) + ` from public.events e
				where e.project_key = p.key and e.type in ` + projectList + ` and e.created_at <= ` + cut + `
				order by e.seq desc limit 1),
			case when not exists (
				select from public.events e
				where e.project_key = p.key and e.type in ` + projectList + ` and e.created_at > ` + cut + `)
			then p.gated_steps else '{}'::text[] end) as gated_steps,
		p.owner as owner,
		p.visibility as visibility,
		p.slack_channels as slack_channels,
		p.slack_channels_changed_at as slack_channels_changed_at,
		case
			when exists (
				select from public.events e
				where e.project_key = p.key and e.type in ` + projectList + ` and e.created_at <= ` + cut + `
					and e.created_at >= ` + projectDefaultRepoBegan + `)
			then (select e.payload->>'default_repo' from public.events e
				where e.project_key = p.key and e.type in ` + projectList + ` and e.created_at <= ` + cut + `
					and e.created_at >= ` + projectDefaultRepoBegan + `
				order by e.seq desc limit 1)
			when ` + cut + ` >= ` + projectDefaultRepoBegan + ` and not exists (
				select from public.events e
				where e.project_key = p.key and e.type in ` + projectList + ` and e.created_at > ` + cut + `)
			then p.default_repo
			else null::text
		end as default_repo,
		coalesce(
			(select coalesce((e.payload->>'proven_sessions')::boolean, false) from public.events e
				where e.project_key = p.key and e.type in ` + projectList + ` and e.created_at <= ` + cut + `
				order by e.seq desc limit 1),
			case when not exists (
				select from public.events e
				where e.project_key = p.key and e.type in ` + projectList + ` and e.created_at > ` + cut + `)
			then p.proven_sessions else false end) as proven_sessions
	from public.projects p
	where p.created_at <= ` + cut
}

func priorityTuplesShadow(cut string) string {
	return "select * from public.priority_tuples where at <= " + cut
}
