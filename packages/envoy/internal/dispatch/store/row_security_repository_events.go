package store

import (
	"io/fs"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

const (
	repositoryEventColumns  = "20261227143600_repository_event_columns"
	repositoryEventSecurity = "20261227143700_repository_event_security"
	repositoryEventPolicy   = "20261227143701_repository_event_policy"
)

// repositoryRowRegistry is the registry that the stage of the repositories' rows installs, before the events that copy
// such a row follow it.
var repositoryRowRegistry RowSecurityList

func eventOfType(types ...string) string {
	if len(types) == 1 {
		return "t.type = '" + types[0] + "'"
	}
	return "t.type in ('" + strings.Join(types, "', '") + "')"
}

const eventRepository = "t.payload ->> 'repo'"

var (
	deployWritten  = eventOfType("deploy.written")
	deployRecorded = eventOfType("deploy.recorded")
	groupRecorded  = eventOfType("merge_bot.group_recorded")
	lendingChanged = eventOfType("merge_window.stack_lending_changed")

	pullRequestEventTypes = []string{"issue.deployed", "issue.pull_request_attribution_changed", "issue.pull_request_closed"}

	lendingPullRequests = numbersAt("t.payload", "$.lending[*].lower", "$.lending[*].lender")
)

// configureRepositoryEvents gives each event that copies a row about a repository the source rule and the targets of that
// row. No row lasts of a lending, whose every pass writes them all again, so its event follows the pull requests that it
// lists.
func configureRepositoryEvents(classes RowSecurityList) {
	deploys := classes["deploys"]
	deploys.KeyOrder, deploys.LockOrder = []string{"id"}, 2550
	classes["deploys"] = deploys

	written := secondProjectOf(rowOf("deploys", deployWritten+
		" and p.id = case when t.payload ->> 'id' ~ '^[0-9]{1,18}$' then (t.payload ->> 'id')::bigint end"))
	written.Awaited, written.Lookup = deployWritten, "t.payload ->> 'id' = p.id::text"

	// The event names no id. A run that ends again moves its deploy's time, and a deploy takes its keys from its repository
	// and commit alone, so the time selects nothing here.
	recorded := secondProjectOf(rowOf("deploys", deployRecorded+" and lower(p.repo) = lower("+eventRepository+
		") and p.program = t.payload ->> 'program' and p.commit_sha = t.payload ->> 'commit'"))
	recorded.Awaited = deployRecorded

	group := secondProjectOf(rowOf("merge_bot_groups", groupRecorded+" and p.repo = "+eventRepository+
		" and p.id = "+CastableUUID("t.payload ->> 'group'")))
	group.Awaited, group.Lookup = groupRecorded, "t.payload ->> 'group' = p.id::text"

	// PostgreSQL takes a condition that the branches of an OR share out of it, and under a join it then searches no index of
	// one branch for that condition. So each type has edges of its own.
	var named from
	for _, kind := range pullRequestEventTypes {
		edge := secondProjectOf(rowOf("pull_request_heads", eventOfType(kind)+
			" and p.number = case when t.payload ->> 'number' ~ '^[0-9]{1,9}$' then (t.payload ->> 'number')::integer end"+
			" and lower(p.repo) = lower("+eventRepository+")"))
		edge.Lookup = "t.payload ->> 'number' = p.number::text"
		named = append(named, pullRequestTargetsOf(edge)...)
	}

	lent := listedTargetsOf(lendingPullRequests, arrayLists(lendingPullRequests))
	for index := range lent {
		lent[index].On = lendingChanged + " and " + strings.ReplaceAll(lent[index].On, "t.repo", eventRepository)
	}

	events := classes["events"]
	events.Targets = slices.Concat(events.Targets, from{written, recorded, group}, named, lent)
	events.SourceRule, events.Repository = true, eventRepository
	events.SourceRuleFor = eventOfType(slices.Concat([]string{"deploy.written", "deploy.recorded", "merge_bot.group_recorded",
		"merge_window.stack_lending_changed"}, pullRequestEventTypes)...)
	events.PullRequests = "case when " + eventOfType(pullRequestEventTypes...) + " then jsonb_build_array(t.payload -> 'number') when " +
		lendingChanged + " then " + lendingPullRequests + " else '[]'::jsonb end"
	events.EveryProjectStops = "only the note of an undelivered event copies an event's targets, and its one other source, a document, " +
		"is filled before a project can turn private"
	classes["events"] = events
}

type repositoryEventIndex struct{ migration, name, on, where string }

// repositoryEventIndexes let a changed row find the events that copy it, and the last one lets the key fill find the
// events that lack their source rule.
func repositoryEventIndexes() []repositoryEventIndex {
	const pullRequest = "((payload ->> 'number'), lower(payload ->> 'repo'))"
	indexes := []repositoryEventIndex{
		{"20261227143601", "events_deploy_written", "((payload ->> 'id'))", deployWritten},
		{"20261227143602", "events_deploy_recorded", "((payload ->> 'commit'))", deployRecorded},
		{"20261227143603", "events_merge_bot_group", "((payload ->> 'group'))", groupRecorded},
		{"20261227143604", "events_pull_request_deployed", pullRequest, eventOfType(pullRequestEventTypes[0])},
		{"20261227143605", "events_pull_request_attribution", pullRequest, eventOfType(pullRequestEventTypes[1])},
		{"20261227143606", "events_pull_request_closed", pullRequest, eventOfType(pullRequestEventTypes[2])},
		{"20261227143607", "events_stack_lending", "using gin ((" + lendingPullRequests + ") jsonb_path_ops) with (fastupdate = off)", lendingChanged},
		{"20261227143608", "events_without_source_rule", "(id)", repositoryEventRegistry.lacksSourceRule("events", bareColumn)},
	}
	for index := range indexes {
		indexes[index].on, indexes[index].where = ofRow(indexes[index].on, bareColumn), ofRow(indexes[index].where, bareColumn)
	}
	return indexes
}

const repositoryEventColumnsHeader = `-- An event that copies a row about a GitHub repository stores the source rule of that row, and every other event holds
-- null in both columns. They have no default: the statement rewrites no event, and an earlier build writes without them.
set local lock_timeout = '500ms';
`

const repositoryEventSecurityHeader = `-- The stamp of an event that copies a row about a GitHub repository takes that row's targets and source rule, and the
-- propagation of the row keeps them current. The key fill events_source_rule gives the stored events theirs.
set local lock_timeout = '500ms';
`

const repositoryEventPolicyHeader = `-- A request reads an event that copies a row about a GitHub repository where it sees the event's own project and may read
-- that row. The rule of every other event is what it was, and runs neither of the two repository functions.
set local lock_timeout = '500ms';
`

// RowSecurityRepositoryEventMigrations renders, above the stage of the repositories' rows and in installation order, how
// the events that copy such a row follow it. Each Down restores what its Up replaced.
func RowSecurityRepositoryEventMigrations() ([]RowSecurityMigration, error) {
	return rowSecurityRepositoryEventMigrations(migrationFiles)
}

func rowSecurityRepositoryEventMigrations(files fs.FS) ([]RowSecurityMigration, error) {
	const locked = "lock table only public.events in access exclusive mode nowait;\n"
	installed, _, err := installedObjects(files, repositoryEventColumns)
	if err != nil {
		return nil, err
	}
	names, texts, err := joinedObjects(repositoryEventRegistry)
	if err != nil {
		return nil, err
	}
	changed, restored := changedObjects(names, texts, installed)
	policy := func(classes RowSecurityList) (string, error) {
		predicate, err := RowSecurityPredicate(classes, "events", "", requestRowViewer)
		return locked + "alter policy " + RowSecurityPolicyName + " on public.events using (" + predicate + ") with check (" + predicate + ");\n", err
	}
	before, err := policy(repositoryRowRegistry)
	if err != nil {
		return nil, err
	}
	after, err := policy(repositoryEventRegistry)
	if err != nil {
		return nil, err
	}
	held := rowSecurityStoredColumns(repositoryRowRegistry, "events")
	var added, dropped, readable []string
	for _, column := range rowSecurityStoredColumns(repositoryEventRegistry, "events") {
		if slices.Contains(held, column) {
			continue
		}
		quoted := pgx.Identifier{column.Name}.Sanitize()
		added = append(added, "add column "+quoted+" "+column.Type)
		dropped = append(dropped, "drop column "+quoted)
		readable = append(readable, quoted)
	}
	migrations := []RowSecurityMigration{{
		Name: repositoryEventColumns,
		Up: repositoryEventColumnsHeader + locked + "alter table public.events " + strings.Join(added, ", ") + ";\n" +
			readerColumnGrantsSQL("    grant select ("+strings.Join(readable, ", ")+") on public.events to dispatch_reader;\n"),
		Down: "set local lock_timeout = '500ms';\n" + locked + "alter table public.events " + strings.Join(dropped, ", ") + ";\n",
	}}
	for _, index := range repositoryEventIndexes() {
		migrations = append(migrations, RowSecurityMigration{
			Name: index.migration + "_" + index.name,
			Up: "-- pgmigrate:non-transactional\n-- The log holds millions of events, and few of them copy a row about a GitHub repository.\n" +
				"create index concurrently if not exists " + index.name + "\n    on public.events " + index.on + "\n    where " + index.where + ";\n",
			Down: "drop index concurrently if exists public." + index.name + ";\n",
		})
	}
	return append(migrations, RowSecurityMigration{
		Name: repositoryEventSecurity,
		Up:   repositoryEventSecurityHeader + changed,
		Down: "set local lock_timeout = '500ms';\n" + restored,
	}, RowSecurityMigration{
		Name: repositoryEventPolicy,
		Up:   repositoryEventPolicyHeader + after,
		Down: "set local lock_timeout = '500ms';\n" + before,
	}), nil
}
