package store

import (
	"slices"
	"strings"
)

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
	events.Targets = append(slices.Clone(events.Targets), written, recorded, pullRequest, lent)
	events.SourceRule, events.Repository = true, eventRepository
	events.SourceRuleFor = eventOfType(append([]string{"merge_window.stack_lending_changed"}, repositoryCopyKinds...)...)
	judged := strings.Replace(events.EveryProjectWhen, QuoteLiterals(judgedEventTypes), QuoteLiterals(slices.Concat(judgedEventTypes, laterEventTypes)), 1)
	events.EveryProjectWhen = "(" + judged + ") or " + groupRecorded + " or " + events.SourceRuleFor + " and " + eventRepository + " is null"
	events.PullRequests = "case when " + eventOfType(pullRequestEventTypes...) + " then jsonb_build_array(t.payload -> 'number') when " +
		lendingChanged + " then " + lendingPullRequests + " else '[]'::jsonb end"
	events.EveryProjectStops = "the expiry of a role's copy takes its targets from its event alone, and a person's question about a word takes them from the event or the definition that it names, never from both"
	classes["events"] = events
}
