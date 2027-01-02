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
	groupRecorded  = eventOfType("merge_bot.group_recorded")
	lendingChanged = eventOfType("merge_window.stack_lending_changed")

	pullRequestEventTypes = []string{"issue.deployed", "issue.pull_request_attribution_changed", "issue.pull_request_closed"}

	emptiedEventTypes = []string{"pull_request.finalized", "workflow.task.github_readiness.changed"}

	lendingPullRequests = "jsonb_path_query_array(t.payload, '$.lending[*].lower') || jsonb_path_query_array(t.payload, '$.lending[*].lender')"
)

func configureRepositoryEvents(classes RowSecurityList) {
	pullRequest := secondProjectOf(lateRowOf("pull_request_items", eventOfType(pullRequestEventTypes...)+
		" and "+numberNamed("number", "t.payload ->> 'number'")+" and p.repo = "+ItemRepositorySQL(eventRepository)))
	pullRequest.Lookup = eventNamedRow + " = p.number::text"

	lent := secondProjectOf(lateRowOf("pull_request_items", lendingChanged+" and p.repo = "+ItemRepositorySQL(eventRepository)+
		" and p.number = any(array(select "+listedPullRequestNumber+" from jsonb_array_elements("+lendingPullRequests+") listed(number)))"))
	lent.Lookup = "(" + lendingPullRequests + ") @> jsonb_build_array(p.number)"

	events := classes["events"]
	events.Targets = append(slices.Clone(events.Targets), pullRequest, lent)
	events.SourceRule, events.Repository = true, eventRepository
	events.SourceRuleFor = eventOfType(append([]string{"merge_window.stack_lending_changed"}, pullRequestEventTypes...)...)
	judged := strings.Replace(events.EveryProjectWhen, QuoteLiterals(judgedEventTypes), QuoteLiterals(slices.Concat(judgedEventTypes, emptiedEventTypes)), 1)
	events.EveryProjectWhen = "(" + judged + ") or " + groupRecorded + " or " + events.SourceRuleFor + " and " + eventRepository + " is null"
	events.PullRequests = "case when " + eventOfType(pullRequestEventTypes...) + " then jsonb_build_array(t.payload -> 'number') when " +
		lendingChanged + " then " + lendingPullRequests + " else '[]'::jsonb end"
	events.EveryProjectStops = "the expiry of a role's copy takes its targets from its event alone, and a person's question about a word takes them from the event or the definition that it names, never from both"
	classes["events"] = events
}
