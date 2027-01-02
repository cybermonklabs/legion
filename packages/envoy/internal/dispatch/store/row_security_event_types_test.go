package store

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// TestAnEventOfATypeThatNobodyJudgedIsForReadersOfEveryProject: its payload can name an item of another project. Each type
// that Dispatch writes is judged, and a new one is red here until judgedEventTypes names it, beside an edge of events for
// each item that its payload names. An open page judges such a type by the event's project and one second issue
// (seesEvent, in the package api), so a type whose payload names anything else needs a case there too.
func TestAnEventOfATypeThatNobodyJudgedIsForReadersOfEveryProject(t *testing.T) {
	t.Parallel()
	open := []string{"pull_request.finalized", "workflow.task.github_readiness.changed"}
	for _, kind := range contracts.DispatchEventTypes {
		if slices.Contains(judgedEventTypes, kind) == slices.Contains(open, kind) {
			t.Errorf("Dispatch writes the event type %s: name it in judgedEventTypes, or in open while no rule reads its pull request", kind)
		}
	}
	if gone := slices.DeleteFunc(slices.Clone(judgedEventTypes), func(kind string) bool { return slices.Contains(contracts.DispatchEventTypes, kind) }); len(gone) != 0 {
		t.Errorf("judgedEventTypes names %q, which Dispatch does not write", gone)
	}
	database := openTestStore(t)
	seedContentProjects(t, database)
	for kind, want := range map[string]string{
		"issue.updated":                 `{"subject_project":"SEEDA","target_project_keys":[]}`,
		"node.changed":                  `{"subject_project":"SEEDA","target_project_keys":[]}`,
		"comment.accepted":              `{"subject_project":"SEEDA","target_project_keys":[]}`,
		"comment.withdrawn":             `{"subject_project":"SEEDA","target_project_keys":[]}`,
		"comment.written":               `{"subject_project":"SEEDA","target_project_keys":[]}`,
		"issue.github_review_submitted": `{"subject_project":"SEEDA","target_project_keys":[]}`,
		"issue.unjudged":                `{"subject_project":"SEEDA","target_project_keys":["*"]}`,
	} {
		requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `with stored as (
				insert into events (issue_key, seq, type, actor, payload, notify) values ('KEYCASE-1', (select coalesce(max(seq), 0) + 1 from events where issue_key = 'KEYCASE-1'),
					$1, '{"kind":"user","id":"carol"}', '{"issue":"KEYCASE-2"}', false) returning *)
			select to_jsonb(stored) from stored`, kind), want)
	}
}

// TestTheEventOfASupersededResultBelongsToBothResults: it stands on the later result's issue and names the earlier one, which
// can be a result of another project. Neither result alone decides who reads it.
func TestTheEventOfASupersededResultBelongsToBothResults(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	const later, earlier, neighbour = "31000000-0000-4000-8000-000000000001", "31000000-0000-4000-8000-000000000002", "31000000-0000-4000-8000-000000000003"
	for id, issue := range map[string]string{later: "KEYCASE-1", earlier: "KEYCASE-2", neighbour: "KEYCASE-1"} {
		contentExec(t, database, `with document as (
				insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
				select key, project_key, 'check-' || $1::text, 'Verification', 'doc', '{"kind":"user","id":"carol"}' from issues where key = $2 returning id)
			insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
			select $1::uuid, $2, $2, id, 'c1', 1, repeat('1', 64), 'tester', repeat('a', 40), 'pass', '{"kind":"user","id":"carol"}' from document`, id, issue)
	}
	for supersedes, want := range map[string]string{
		earlier:   `{"subject_project":"SEEDA","target_project_keys":["SEEDA","SEEDB"]}`,
		neighbour: `{"subject_project":"SEEDA","target_project_keys":["SEEDA"]}`,
	} {
		requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `with stored as (
				insert into events (issue_key, seq, type, actor, payload, notify) values ('KEYCASE-1', (select coalesce(max(seq), 0) + 1 from events where issue_key = 'KEYCASE-1'),
					'result.superseded', '{"kind":"user","id":"carol"}', jsonb_build_object('result_id', $1::text, 'supersedes', $2::text), false) returning *)
			select to_jsonb(stored) from stored`, later, supersedes), want)
	}
}

// TestACheckInReminderIsForTheReadersOfItsIssuesProject: a reminder is a record that no issue owns, so the issue that its
// payload names decides who reads it, as for step.recorded. A type that ownerlessEventTypes leaves out is for every project.
func TestACheckInReminderIsForTheReadersOfItsIssuesProject(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	for issue, want := range map[string]string{
		"KEYCASE-1": `{"subject_project":"SEEDA","target_project_keys":[]}`,
		"KEYCASE-2": `{"subject_project":"SEEDB","target_project_keys":[]}`,
	} {
		requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `with stored as (
				insert into events (seq, type, actor, payload, notify) values (0, 'check_in.reminded', '{"kind":"session","id":"s-a"}',
					jsonb_build_object('issue', $1::text, 'check_in_id', '77777777-7777-4777-8777-777777777777'), false) returning *)
			select to_jsonb(stored) from stored`, issue), want)
	}
}

func TestAMilestoneRecordTakesItsIssuesProjectAndNoTargets(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	for issue, want := range map[string]string{
		"KEYCASE-1": `{"subject_project":"SEEDA","target_project_keys":[]}`,
		"KEYCASE-2": `{"subject_project":"SEEDB","target_project_keys":[]}`,
	} {
		requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `with stored as (
				insert into events (seq, type, actor, payload, notify) values (0, 'milestone.recorded', '{"kind":"session","id":"s-a","project":"GAMMA"}',
					jsonb_build_object('issue', $1::text, 'id', 'first-eval', 'removed', false), false) returning *)
			select to_jsonb(stored) from stored`, issue), want)
	}
}
