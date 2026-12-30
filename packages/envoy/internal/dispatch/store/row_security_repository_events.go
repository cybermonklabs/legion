package store

import (
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

const (
	repositoryEventColumns = "20261229080125_repository_event_columns"
)

var repositoryRowRegistry RowSecurityList

func eventOfType(types ...string) string {
	if len(types) == 1 {
		return "t.type = '" + types[0] + "'"
	}
	return "t.type in ('" + strings.Join(types, "', '") + "')"
}

const eventRepository = "t.payload ->> 'repo'"

const eventNamedRow = "(case t.type when 'deploy.written' then t.payload ->> 'id' when 'deploy.recorded' then t.payload ->> 'commit' else t.payload ->> 'number' end)"

var (
	deployWritten  = eventOfType("deploy.written")
	deployRecorded = eventOfType("deploy.recorded")
	groupRecorded  = eventOfType("merge_bot.group_recorded")
	lendingChanged = eventOfType("merge_window.stack_lending_changed")

	pullRequestEventTypes = []string{"issue.deployed", "issue.pull_request_attribution_changed", "issue.pull_request_closed"}
	repositoryCopyKinds   = append([]string{"deploy.written", "deploy.recorded"}, pullRequestEventTypes...)

	laterEventTypes = []string{"pull_request.finalized", "workflow.task.github_readiness.changed"}

	lendingPullRequests = numbersAt("t.payload", "$.lending[*].lower", "$.lending[*].lender")
)

func configureRepositoryEvents(classes RowSecurityList) {
	deploys := classes["deploys"]
	deploys.KeyOrder, deploys.LockOrder = []string{"id"}, 2550
	classes["deploys"] = deploys

	written := secondProjectOf(lateRowOf("deploys", deployWritten+" and "+numberNamed("id", "t.payload ->> 'id'")))
	written.Awaited, written.Lookup = deployWritten, eventNamedRow+" = p.id::text"

	recorded := secondProjectOf(lateRowOf("deploys", deployRecorded+" and lower(p.repo) = lower("+eventRepository+
		") and p.program = t.payload ->> 'program' and p.commit_sha = t.payload ->> 'commit'"))
	recorded.Awaited, recorded.Lookup = deployRecorded, eventNamedRow+" = p.commit_sha"

	pullRequest := secondProjectOf(lateRowOf("pull_request_items", eventOfType(pullRequestEventTypes...)+
		" and "+numberNamed("number", "t.payload ->> 'number'")+" and p.repo = "+ItemRepositorySQL(eventRepository)))
	pullRequest.Lookup = eventNamedRow + " = p.number::text"

	lent := listedTargetOf(lendingPullRequests, arrayLists(lendingPullRequests))
	lent.On = lendingChanged + " and " + strings.ReplaceAll(lent.On, "t.repo", eventRepository)

	events := classes["events"]
	events.EveryProjectReader = false
	events.Targets = append(slices.Clone(events.Targets), written, recorded, pullRequest, lent)
	events.SourceRule, events.Repository = true, eventRepository
	events.SourceRuleFor = eventOfType(append([]string{"merge_window.stack_lending_changed"}, repositoryCopyKinds...)...)
	judged := strings.Replace(events.EveryProjectWhen, QuoteLiterals(judgedEventTypes), QuoteLiterals(slices.Concat(judgedEventTypes, laterEventTypes)), 1)
	events.EveryProjectWhen = "(" + judged + ") or " + groupRecorded + " or " + events.SourceRuleFor + " and " + eventRepository + " is null"
	events.PullRequests = "case when " + eventOfType(pullRequestEventTypes...) + " then jsonb_build_array(t.payload -> 'number') when " +
		lendingChanged + " then " + lendingPullRequests + " else '[]'::jsonb end"
	events.EveryProjectStops = "the expiry of a role's copy and a person's question about a word take their targets from their event alone, and the note of an undelivered event has " +
		"one other source, a document, which is filled before a project can turn private"
	classes["events"] = events
}

type repositoryEventIndex struct{ migration, name, on, where string }

func repositoryEventIndexes() []repositoryEventIndex {
	indexes := []repositoryEventIndex{
		{"20261229080126", "events_repository_copy", "(" + eventNamedRow + ")", eventOfType(repositoryCopyKinds...)},
		{"20261229080127", "events_stack_lending", "using gin ((" + lendingPullRequests + ") jsonb_path_ops) with (fastupdate = off)", lendingChanged},
	}
	for index := range indexes {
		indexes[index].on, indexes[index].where = ofRow(indexes[index].on, bareColumn), ofRow(indexes[index].where, bareColumn)
	}
	return indexes
}

const repositoryEventColumnsHeader = `-- An event that copies a row about a GitHub repository stores the source rule of that row, and every other event holds
-- null in both columns. They have no default: the statement rewrites no event, and an earlier build writes without them.
set local lock_timeout = '3s';
`

// RowSecurityRepositoryEventMigrations renders, in installation order, the columns and the indexes of the events that copy a
// row about a repository. The joined stage installs their stamps. Each Down restores what its Up replaced.
func RowSecurityRepositoryEventMigrations() []RowSecurityMigration {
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
		Up: repositoryEventColumnsHeader + "alter table public.events " + strings.Join(added, ", ") + ";\n" +
			readerColumnGrantsSQL("    grant select ("+strings.Join(readable, ", ")+") on public.events to dispatch_reader;\n"),
		Down: "set local lock_timeout = '3s';\n" + "alter table public.events " + strings.Join(dropped, ", ") + ";\n",
	}}
	for _, index := range repositoryEventIndexes() {
		migrations = append(migrations, RowSecurityMigration{
			Name: index.migration + "_" + index.name,
			Up: "-- pgmigrate:non-transactional\n-- The log holds millions of events, and few of them copy a row about a GitHub repository.\n" +
				"create index concurrently if not exists " + index.name + "\n    on public.events " + index.on + "\n    where " + index.where + ";\n",
			Down: "drop index concurrently if exists public." + index.name + ";\n",
		})
	}
	return migrations
}
