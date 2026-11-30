package asof

import "slices"

// projectDefaultsRecordedFrom is when Dispatch began to record a project's default assignee in
// events: 2026-11-15T07:01:28Z, the time of production's first
// settings.project_default_assignee.updated (event 563,436). Migration 20261111210103 filled the
// column with no event before then, so a default no event at or before the cut names is the
// present one only for a cut from this time on (decision 2).
const projectDefaultsRecordedFrom = `'2026-11-15T07:01:28Z'::timestamptz`

// projectDefaultRepoMigration is migration 20261119000230, which added projects.default_repo and
// filled it from the default row of each project's repository mapping. projectDefaultRepoBegan is
// the time schema_migrations records for it, as a SQL expression: from then on every write of the
// column appends a project.updated that carries the project (api/project_default_repository.go),
// whose payload names default_repo, or leaves it out where the default is cleared (omitempty);
// before then a project's default repository was its mapping's default row.
const (
	projectDefaultRepoMigration = "20261119000230"
	projectDefaultRepoBegan     = `(select m.applied_at from public.schema_migrations m where m.version = ` + projectDefaultRepoMigration + `)`
)

// projectTypes are the events of a project's create and update, which carry the project, and
// defaultAssigneeTypes the event of its default assignee's change: the events of a project's own
// settings that projectsShadow reads. The predicate of the partial index events_project_setting
// names exactly projectSettingTypes, in this order, so that the planner can prove that the index
// serves each read of them, which names one of the two lists (the owner lookups
// dispatch_project_settings_at and dispatch_project_default_assignee_at, migration
// 20261129182417): a change here needs a new index and new lookups.
var (
	projectTypes         = []string{"project.created", "project.updated"}
	defaultAssigneeTypes = []string{"settings.project_default_assignee.updated"}
	projectSettingTypes  = slices.Concat(projectTypes, defaultAssigneeTypes)
)

// ProjectSettingTypes are the event types projectsShadow reads a project's settings from, in the
// order of the predicate of events_project_setting.
func ProjectSettingTypes() []string { return slices.Clone(projectSettingTypes) }

// projectsShadow is decision 2's projects: each project created at or before the cut.
//   - default_assignee: the newest settings.project_default_assignee.updated at the cut; else the
//     present value, when no such event of the project is later than the cut and the cut is at or
//     after projectDefaultsRecordedFrom; else null, which no row holds (the column is not null):
//     the default is unknown, and the field it decides is absent (reason D).
//   - gated_steps: the newest project.created or project.updated at the cut (each carries the
//     project, api/project_gated_steps.go), '{}' in a payload written before the column existed;
//     else the present value when no such event is later than the cut; else '{}'.
//   - default_repo: the newest project.created or project.updated at the cut written at or after
//     projectDefaultRepoBegan, its default_repo (null where the payload leaves it out); else, for a
//     cut at or after that time, the present value when no such event is later than the cut; else
//     the default row of the project's repository mapping (repoProjectsShadow) at the cut, or at
//     that time for a later cut, which is the value the migration filled the column with.
//   - next_number: the present value less the project's issue.created events after the cut,
//     since each create numbers its issue in the transaction that appends it (api/issue_create.go).
//   - last_seq: the newest seq of the project's own events at the cut, as the append sets it.
//   - key, name and created_at: no write changes them.
//   - proven_sessions: the newest project.created or project.updated at the cut (each write of
//     the setting appends project.updated with the row, api/project_proven_sessions.go), false in
//     a payload written before the column existed, when no project had it on; else the present
//     value when no such event is later than the cut; else false.
//   - owner, visibility, closing_since, slack_channels and slack_channels_changed_at: the row's,
//     as they stand now. They govern project access, which tokens can list a project, and where
//     its credentials may post. No event records their values (project.access_changed names the
//     change). Who may see what is read as it stands now at a cut, as graph_nodes' visibility is
//     (CutReadTables), so an answer at a cut gives nothing its reader may not see today.
//     No read at a cut reads them yet.
//
// Each column read from events is a scalar subquery of the select list, so a statement that
// joins a project for its key alone reads none of its events.
//
// It reads the project's row under the viewer's row security, and its events through owner-run
// functions given the project's key alone (plan D6, form F2): dispatch_project_issues_created_after,
// dispatch_project_last_seq_at, dispatch_project_default_assignee_at and
// dispatch_project_settings_at, which answers one row of the project's newest settings at the
// cut, the newest made at or after projectDefaultRepoBegan, and whether any is later than the cut.
func projectsShadow(cut string) string {
	settings := `public.dispatch_project_settings_at(p.key, ` + projectDefaultRepoBegan + `, ` + cut + `) x`
	return `select p.key as key,
		p.name as name,
		p.next_number - (
			select c.created from public.dispatch_project_issues_created_after(p.key, ` + cut + `) c
		)::integer as next_number,
		p.created_at as created_at,
		coalesce((select l.seq from public.dispatch_project_last_seq_at(p.key, ` + cut + `) l), 0) as last_seq,
		(select coalesce(x.assignee,
				case when ` + cut + ` >= ` + projectDefaultsRecordedFrom + ` and not x.later then p.default_assignee end)
			from public.dispatch_project_default_assignee_at(p.key, ` + cut + `) x) as default_assignee,
		(select coalesce(
				case when x.newest is not null then ` + textArray(`x.newest->'gated_steps'`) + ` end,
				case when not x.later then p.gated_steps else '{}'::text[] end)
			from ` + settings + `) as gated_steps,
		p.owner as owner,
		p.visibility as visibility,
		p.slack_channels as slack_channels,
		p.slack_channels_changed_at as slack_channels_changed_at,
		(select case
				when x.newest_since is not null then x.newest_since->>'default_repo'
				when ` + cut + ` >= ` + projectDefaultRepoBegan + ` and not x.later then p.default_repo
				else (select r.repo from (` + repoProjectsShadow(`least(`+cut+`, `+projectDefaultRepoBegan+`)`) + `) r
					where r.project = p.key and r.is_default limit 1)
			end
			from ` + settings + `) as default_repo,
		(select coalesce(
				case when x.newest is not null then coalesce((x.newest->>'proven_sessions')::boolean, false) end,
				case when not x.later then p.proven_sessions else false end)
			from ` + settings + `) as proven_sessions,
		p.closing_since as closing_since
	from public.projects p
	where p.created_at <= ` + cut
}

// repoProjectsShadow is decision 2's repo_projects: the mapping of each repository as its newest
// settings.repo_project.updated at the cut gives it ({"mapping": model.RepoProject, "deleted"}),
// none where that event is a delete. Every write of a mapping appends one, a move one for each
// project and a default's switch one for each mapping it demotes (api/repo_projects.go); a
// move's two share a transaction, and the id orders them as written. A mapping no event has ever
// named (a row written before the event existed) is the row as it stands when it was made at or
// before the cut.
//
// A mapping deleted since the cut has no row to read under the viewer's row security, so the
// mappings the events give are read by dispatch_repo_project_mappings_at, an owner-run function
// that applies repo_projects' own policy to each mapping it answers (plan D6, form F3): a mapping
// the viewer may not read at the present, by its project, is no row of the shadow. The rows no
// event names are read under the viewer's row security, each asking dispatch_repo_project_mapped,
// given the row's repository alone (F2), whether any event names it.
func repoProjectsShadow(cut string) string {
	return `select m.repo, m.project, m.created_by, m.created_at, m.is_default, m.renamed_to
	from public.dispatch_repo_project_mappings_at(` + cut + `) m
	union all
	select r.repo, r.project, r.created_by, r.created_at, r.is_default, r.renamed_to
	from public.repo_projects r
	where r.created_at <= ` + cut + ` and not (select x.mapped from public.dispatch_repo_project_mapped(r.repo) x)`
}

// priorityTuplesShadow is each tuple written at or before the cut. The log is append-only, and
// at is the writer's clock (api/priorities.go, writeIssueAdvances), later than its transaction's
// start: a tuple whose write began before the cut and stated a later time is not seen (decision
// 2, the error is that transaction's length).
func priorityTuplesShadow(cut string) string {
	return "select * from public.priority_tuples where at <= " + cut
}
