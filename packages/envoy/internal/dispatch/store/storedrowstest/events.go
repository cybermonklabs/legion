package storedrowstest

import (
	"fmt"
	"slices"
)

type eventPlace struct {
	Place
	name, insert string
}

// CopiedEventTypes are the types of the events that copy one row about a repository.
var CopiedEventTypes = []string{
	"deploy.recorded", "deploy.written", "issue.deployed", "issue.pull_request_attribution_changed", "issue.pull_request_closed",
	"merge_bot.group_recorded", "merge_window.stack_lending_changed",
}

const (
	// CheckStates and Steps are the events of OPEN that name a pull request of HUSH beside what they are about.
	CheckStates = "check.state_changed on " + OpenIssue
	Steps       = "step.recorded on " + Open

	numberOfEventCommit = "ltrim(payload ->> 'commit', '0')::integer"
	numberOfEventPull   = "(payload ->> 'number')::integer"

	writtenDeploy = `(select jsonb_build_object('id', d.id, 'repo', d.repo, 'program', d.program, 'commit', d.commit_sha, 'deployed_at', d.deployed_at, 'source', d.source,
		'run_attempt', null, 'url', d.url, 'recorded_at', d.recorded_at, 'recorded_by', d.recorded_by) from deploys d where d.repo = s.repo and d.commit_sha = s.commit)`
)

var events = []eventPlace{
	eventOf("deploy.written", Open, 1000, deployKinds, numberOfEventCommit, writtenDeploy),
	eventOf("deploy.written", Hidden, 1000, deployKinds, numberOfEventCommit, writtenDeploy),
	eventOf("deploy.recorded", OpenIssue, 1000, deployKinds, numberOfEventCommit, `jsonb_build_object('repo', s.repo, 'program', s.program, 'commit', s.commit,
		'deployed_at', s.at, 'source', 'route')`),
	eventOf("issue.deployed", OpenIssue, 2000, pullRequestKinds, numberOfEventPull, `jsonb_build_object('repo', s.repo, 'number', s.n, 'run_id', s.n, 'completed_at', s.at)`),
	eventOf("issue.pull_request_attribution_changed", OpenIssue, 3000, pullRequestKinds, numberOfEventPull, `jsonb_build_object('repo', s.repo, 'number', s.n, 'url', s.url,
		'from', '`+OpenIssue+`', 'to', nullif(s.issue, ''), 'source', 'none', 'reason', 'the words of ' || s.n)`),
	eventOf("issue.pull_request_closed", OpenIssue, 4000, pullRequestKinds, numberOfEventPull, `jsonb_build_object('repo', s.repo, 'number', s.n, 'url', s.url, 'rule', 'idle',
		'status', 'todo', 'since', s.at, 'comment_id', s.n, 'comment_url', s.url || '#issuecomment-' || s.n)`),
	eventOf("merge_bot.group_recorded", Open, 2000, batchKinds, "right(payload ->> 'group', 12)::integer", `jsonb_build_object('repo', s.repo, 'group', s.batch, 'judgement', s.n,
		'pass_at', s.at, 'mode', 'print', 'waits', '[]'::jsonb,
		'members', (select coalesce(jsonb_agg(jsonb_build_object('number', member, 'lower', 0)), '[]') from unnest(s.listed) member))`).
		forEveryProject(),
	eventOf("merge_window.stack_lending_changed", Open, 3000, []Kind{ClaimsHidden, ClaimsOpen, ListsBothHoldsHidden, NoPullRequest}, "(payload ->> 'pass')::integer",
		`jsonb_build_object('repo', s.repo, 'pass', s.n, 'pass_at', s.at, 'lending', case when s.lender = 0 then '[]' else
			jsonb_build_array(jsonb_build_object('lower', s.listed[1], 'lender', s.lender, 'stack', s.n, 'trunk', 'main')) end)`).
		limitedTo(func(s *Subject) bool { return s.Lender != 0 || s.Kind == NoPullRequest }),
	eventOf("check.state_changed", OpenIssue, 5000, []Kind{NamesHiddenBeside}, "right(payload ->> 'head', 39)::integer", `jsonb_build_object('issue', '`+OpenIssue+`',
		'repo', s.repo, 'head', s.built, 'pull_requests', to_jsonb(s.listed), 'checks', '["unit"]'::jsonb, 'check', 'unit', 'state', 'no', 'reason', 'fail',
		'roles', '[]'::jsonb, 'ci_case', 'failure', 'serial', 1)`),
	eventOf("step.recorded", Open, 5000, []Kind{NamesHiddenBeside}, "substr(payload ->> 'id', 6)::integer", `jsonb_build_object('id', 'step-' || s.n, 'issue', '`+OpenIssue+`',
		'task', 'task', 'step', 1, 'kind', 'step', 'role', 'implementer', 'type', '', 'agent', '', 'session', '', 'model', '', 'set_model', '', 'generation', 1, 'result', '',
		'repo', s.repo, 'pull_request', s.listed[2], 'changed', '["repo"]'::jsonb)`),
}

func (e eventPlace) limitedTo(only func(*Subject) bool) eventPlace {
	e.only = only
	return e
}

func (e eventPlace) forEveryProject() eventPlace {
	e.everyProject = true
	return e
}

func ownerColumn(owner string) string {
	if owner == Open || owner == Hidden {
		return "project_key"
	}
	return "issue_key"
}

func eventOf(kind, owner string, after int, kinds []Kind, number, payload string) eventPlace {
	project := owner
	if owner == OpenIssue {
		project = Open
	}
	return eventPlace{Place{
		kinds: kinds, number: number, project: project,
		from: fmt.Sprintf("public.events where type = '%s' and %s = '%s'", kind, ownerColumn(owner), owner),
	}, kind + " on " + owner, insertEvent(kind, owner, after, payload)}
}

func insertEvent(kind, owner string, after int, payload string) string {
	return subjectsSQL + fmt.Sprintf(`insert into events (%s, seq, type, actor, payload, notify, created_at)
		select '%s', %d + s.n - %d, '%s', '{"kind":"system","id":"test"}', %s, false, s.at from s order by s.n`,
		ownerColumn(owner), owner, after, FirstNumber, kind, payload)
}

// EventPlaces are the names of the places that hold events.
func EventPlaces() []string {
	names := make([]string, len(events))
	for index, event := range events {
		names[index] = event.name
	}
	slices.Sort(names)
	return names
}
