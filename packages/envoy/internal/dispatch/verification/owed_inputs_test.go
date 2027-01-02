package verification

import (
	"strconv"
	"testing"
)

// The input tests write one input of a decision that the triggers of 20270102060001 to
// 20270102060015 do not watch, and read the issues that the write marks owed: the input marks the
// issue whose decision reads it, and a write that moves nothing a decision reads marks nothing.
// OWE-3's Verification document holds the checks; OWE-2 records results on them.
const (
	owedActor       = `'{"kind":"system","id":"test"}'`
	owedReviewer    = `'{"kind":"user","id":"alice"}'`
	owedChecksDoc   = `'00000000-0000-4000-8000-000000000301'`
	owedNotesDoc    = `'00000000-0000-4000-8000-000000000302'`
	owedSlugDoc     = `'00000000-0000-4000-8000-000000000303'`
	owedCIResult    = `'00000000-0000-4000-8000-000000000311'`
	owedCaseID      = `md5('{repo}')::uuid`
	owedCaseLaterID = `md5('{repo}/later')::uuid`
)

// owedDocument writes the document id of issue at slug, playing role, or no role where role is
// empty.
func owedDocument(id, issue, slug, role string) string {
	played := "null"
	if role != "" {
		played = "'" + role + "'"
	}
	return `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, role)
		values (` + id + `, '` + issue + `', 'OWE', '` + slug + `', '` + slug + `', 'doc', ` + owedActor + `, ` + played + `)
		on conflict do nothing`
}

func owedVersion(document string, number int) string {
	return `insert into artifact_versions (artifact_id, number, markdown, authors)
		values (` + document + `, ` + strconv.Itoa(number) + `, 'The checks.', '[]') on conflict do nothing`
}

var owedChecks = owedDocument(owedChecksDoc, "OWE-3", "verification-md", "verification")

// owedResult writes the result id that recorder recorded on check k1 of OWE-3's Verification
// document, a CI result where ci.
func owedResult(id, recorder string, ci bool) string {
	return `insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
			check_sha256, role, commit_sha, verdict, actor, ci_absent)
		values (` + id + `, '` + recorder + `', 'OWE-3', ` + owedChecksDoc + `, 'k1', 1, 'sha', 'reviewer', '{a}', 'pass', ` +
		owedActor + `, ` + strconv.FormatBool(ci) + `) on conflict do nothing`
}

func owedBlock(kind string) string {
	return `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		values (` + owedChecksDoc + `, '{branch}', 'OWE-3/verification-md#{branch}', '` + kind + `', 'sha1', 'A check.', 1, now())
		on conflict do nothing`
}

func owedNodeOf(kind, issue string) string {
	return `insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('` + kind + `', '{repo}/` + kind + `', '` + kind + `', 'public', 'active',
			'{"issue": "` + issue + `"}', now(), ` + owedActor + `, 0)`
}

const (
	owedCheckSets = `insert into check_state_sets (issue_key, repo, head_sha, event_seq) values ('OWE-1', '{repo}', '{a}', 1)`
	owedSlot      = `insert into workflow_task_slots (issue_key, task_key, task_id) values ('OWE-1', '{branch}', 't-{branch}')
		on conflict do nothing`
	owedAttempt = `insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id,
			plan_version, task)
		values ('OWE-1', md5('{repo}')::uuid, '{branch}', 't-{branch}', gen_random_uuid(), 'OWE', 'plan', 1, '{"id": "t"}')
		on conflict do nothing`
	owedRound = `insert into workflow_task_failure_rounds (issue_key, id, inputs, members, failed, reports)
		values ('OWE-1', md5('{repo}')::uuid, '{}', '{}', '{}', '{}') on conflict do nothing`
	owedReport = `insert into workflow_run_reports (id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks)
		values (md5('{repo}')::uuid, 'OWE-1', md5('{repo}')::uuid, 1, 'done', 'pass', '{a}', '{}') on conflict do nothing`
	owedInclusion = `insert into workflow_merge_inclusions (repo, reported_sha, head_sha, merge_sha, included, accepted_report)
		values ('{repo}', '{a}', '{b}', '{c}', true, md5('{repo}')::uuid) on conflict do nothing`
	owedBlocker = `insert into issue_links (issue_key, kind, target_key) values ('OWE-2', 'blocked_by', 'OWE-3') on conflict do nothing`
	owedHolder  = `insert into issue_role_session_holders (issue_key, role, session, claim, works_step, recorded_at)
		values ('OWE-2', 'reviewer', '{branch}', '', false, now())`
)

// TestACheckResultMarksTheIssueWhoseCheckItRecords: a result that OWE-2 records on OWE-3's check
// marks OWE-3 where it comes, goes, or the CI supersession moves it.
func TestACheckResultMarksTheIssueWhoseCheckItRecords(t *testing.T) {
	r := newOwedRig(t)
	r.run(t, []owedCase{
		{name: "a result recorded by another issue", given: []string{owedChecks},
			write: owedResult(owedCaseID, "OWE-2", false), want: []string{"OWE-3"}},
		{name: "a CI supersession", given: []string{owedChecks, owedResult(owedCaseID, "OWE-2", true)},
			write: `update check_results set ci_superseded = 2, ci_superseding_run_id = 5 where id = ` + owedCaseID,
			want:  []string{"OWE-3"}},
		{name: "a result deleted", given: []string{owedChecks, owedResult(owedCaseID, "OWE-2", false)},
			write: `delete from check_results where id = ` + owedCaseID, want: []string{"OWE-3"}},
		{name: "a write that moves no column", given: []string{owedChecks, owedResult(owedCaseID, "OWE-2", false)},
			write: `update check_results set verdict = verdict where id = ` + owedCaseID},
	})
}

// TestARetractionMarksTheIssueWhoseCheckTheResultRecords: a retraction marks the issue whose check
// the retracted result records where it comes or goes; a new reason marks nothing.
func TestARetractionMarksTheIssueWhoseCheckTheResultRecords(t *testing.T) {
	r := newOwedRig(t)
	retraction := `insert into check_result_retractions (result_id, reason, actor) values (` + owedCaseID + `, 'wrong commit', ` +
		owedActor + `) on conflict do nothing`
	given := []string{owedChecks, owedResult(owedCaseID, "OWE-2", false)}
	r.run(t, []owedCase{
		{name: "a retraction", given: given, write: retraction, want: []string{"OWE-3"}},
		{name: "a new reason", given: append(given, retraction),
			write: `update check_result_retractions set reason = 'another reason' where result_id = ` + owedCaseID},
		{name: "a retraction taken back", given: append(given, retraction),
			write: `delete from check_result_retractions where result_id = ` + owedCaseID, want: []string{"OWE-3"}},
	})
}

// TestASupersessionMarksTheIssueWhoseCheckTheLaterResultRecords: a supersession marks the issue
// whose check the later result records where it comes or goes; a new reason marks nothing.
func TestASupersessionMarksTheIssueWhoseCheckTheLaterResultRecords(t *testing.T) {
	r := newOwedRig(t)
	supersession := `insert into check_result_supersessions (earlier_result_id, later_result_id, reason, recorded_by,
			earlier_context, later_context)
		values (` + owedCaseID + `, ` + owedCaseLaterID + `, 'a repaired environment', ` + owedActor + `,
			'{"environment": "original"}', '{"environment": "repaired"}') on conflict do nothing`
	given := []string{owedChecks, owedResult(owedCaseID, "OWE-2", false), owedResult(owedCaseLaterID, "OWE-2", false)}
	r.run(t, []owedCase{
		{name: "a supersession", given: given, write: supersession, want: []string{"OWE-3"}},
		{name: "a new reason", given: append(given, supersession),
			write: `update check_result_supersessions set reason = 'another reason' where later_result_id = ` + owedCaseLaterID},
		{name: "a supersession taken back", given: append(given, supersession),
			write: `delete from check_result_supersessions where later_result_id = ` + owedCaseLaterID, want: []string{"OWE-3"}},
	})
}

// TestAVerificationDocumentMarksItsIssue: a document that plays an issue's Verification role, by
// the role or by its slug alone, marks the issue where it comes, goes, or leaves the role; a
// document of another role and a new name mark nothing.
func TestAVerificationDocumentMarksItsIssue(t *testing.T) {
	r := newOwedRig(t)
	r.run(t, []owedCase{
		{name: "a Verification document", write: owedDocument(owedCaseID, "OWE-4", "verification-md", "verification"),
			want: []string{"OWE-4"}},
		{name: "a document at the Verification slug with no role",
			write: owedDocument(owedCaseID, "OWE-2", "verification-md", ""), want: []string{"OWE-2"}},
		{name: "a document that plays no role", write: owedDocument(owedCaseID, "OWE-1", "notes-md", "")},
		{name: "a new name", given: []string{owedChecks},
			write: `update artifacts set name = 'The checks' where id = ` + owedChecksDoc},
		{name: "the role taken away", given: []string{owedChecks},
			write: `update artifacts set role = null where id = ` + owedChecksDoc, want: []string{"OWE-3"}},
		{name: "a Verification document deleted",
			given: []string{owedDocument(owedCaseID, "OWE-1", "verification-md", "verification")},
			write: `delete from artifacts where id = ` + owedCaseID, want: []string{"OWE-1"}},
	})
}

// TestARetirementMarksTheIssueOfADocumentAtTheVerificationSlug: a retired document at the slug
// verification-md plays no role, so its retirement marks the issue where it comes or goes; another
// document's retirement and a new retirement time mark nothing.
func TestARetirementMarksTheIssueOfADocumentAtTheVerificationSlug(t *testing.T) {
	r := newOwedRig(t)
	slug := owedDocument(owedSlugDoc, "OWE-2", "verification-md", "")
	retired := `insert into artifact_retirements (artifact_id) values (` + owedSlugDoc + `) on conflict do nothing`
	r.run(t, []owedCase{
		{name: "a retirement", given: []string{slug}, write: retired, want: []string{"OWE-2"}},
		{name: "a new retirement time", given: []string{slug, retired},
			write: `update artifact_retirements set last_retired_at = now() where artifact_id = ` + owedSlugDoc},
		{name: "a retirement taken back", given: []string{slug, retired},
			write: `delete from artifact_retirements where artifact_id = ` + owedSlugDoc, want: []string{"OWE-2"}},
		{name: "another document's retirement", given: []string{owedDocument(owedNotesDoc, "OWE-3", "notes-md", "")},
			write: `insert into artifact_retirements (artifact_id) values (` + owedNotesDoc + `)`},
	})
}

// TestAVersionOfTheVerificationDocumentMarksItsIssue: a version of the Verification document marks
// its issue where it comes or goes; a version of another document marks nothing.
func TestAVersionOfTheVerificationDocumentMarksItsIssue(t *testing.T) {
	r := newOwedRig(t)
	given := []string{owedChecks, owedVersion(owedChecksDoc, 1)}
	r.run(t, []owedCase{
		{name: "a new version", given: given, write: owedVersion(owedChecksDoc, 2), want: []string{"OWE-3"}},
		{name: "a version deleted", given: append(given, owedVersion(owedChecksDoc, 3)),
			write: `delete from artifact_versions where artifact_id = ` + owedChecksDoc + ` and number = 3`, want: []string{"OWE-3"}},
		{name: "a version of another document", given: []string{owedDocument(owedNotesDoc, "OWE-3", "notes-md", "")},
			write: owedVersion(owedNotesDoc, 1)},
	})
}

// TestACheckBlockOfTheVerificationDocumentMarksItsIssue: a check block of the Verification
// document marks its issue where it comes, goes, or its text moves; a paragraph and an excerpt
// mark nothing.
func TestACheckBlockOfTheVerificationDocumentMarksItsIssue(t *testing.T) {
	r := newOwedRig(t)
	given := []string{owedChecks, owedVersion(owedChecksDoc, 1)}
	r.run(t, []owedCase{
		{name: "a check block", given: given, write: owedBlock("check"), want: []string{"OWE-3"}},
		{name: "a new text", given: append(given, owedBlock("check")),
			write: `update document_blocks set text_sha256 = 'sha2' where block_id = '{branch}'`, want: []string{"OWE-3"}},
		{name: "a check block deleted", given: append(given, owedBlock("check")),
			write: `delete from document_blocks where block_id = '{branch}'`, want: []string{"OWE-3"}},
		{name: "a paragraph", given: given, write: owedBlock("paragraph")},
		{name: "a new excerpt", given: append(given, owedBlock("check")),
			write: `update document_blocks set excerpt = 'Another excerpt.' where block_id = '{branch}'`},
	})
}

// TestAReviewOfTheVerificationDocumentMarksItsIssue: a review of the Verification document marks
// its issue where it comes, goes, or its verdict moves; a review of another document and a new
// reason mark nothing.
func TestAReviewOfTheVerificationDocumentMarksItsIssue(t *testing.T) {
	r := newOwedRig(t)
	given := []string{owedChecks, owedVersion(owedChecksDoc, 1)}
	review := `insert into artifact_reviews (id, artifact_id, version, state, actor)
		values (` + owedCaseID + `, ` + owedChecksDoc + `, 1, 'approved', ` + owedReviewer + `) on conflict do nothing`
	r.run(t, []owedCase{
		{name: "an approval", given: given, write: review, want: []string{"OWE-3"}},
		{name: "a changed verdict", given: append(given, review),
			write: `update artifact_reviews set state = 'changes_requested' where id = ` + owedCaseID, want: []string{"OWE-3"}},
		{name: "a review deleted", given: append(given, review),
			write: `delete from artifact_reviews where id = ` + owedCaseID, want: []string{"OWE-3"}},
		{name: "a new reason", given: append(given, review),
			write: `update artifact_reviews set reason = 'Looks right.' where id = ` + owedCaseID},
		{name: "a review of another document",
			given: []string{owedDocument(owedNotesDoc, "OWE-3", "notes-md", ""), owedVersion(owedNotesDoc, 1)},
			write: `insert into artifact_reviews (artifact_id, version, state, actor) values (` + owedNotesDoc + `, 1, 'approved', ` +
				owedReviewer + `)`},
	})
}

// TestAnIssueTreeChangeMarksTheIssuesBelow: an issue's repository, parent or project marks the
// issue and each issue below it that takes its repository from it; a title marks nothing.
func TestAnIssueTreeChangeMarksTheIssuesBelow(t *testing.T) {
	r := newOwedRig(t)
	r.run(t, []owedCase{
		{name: "the parent's repository", given: []string{`update issues set parent_key = 'OWE-1' where key = 'OWE-2'`},
			write: `update issues set repo = 'acme/tree' where key = 'OWE-1'`, want: []string{"OWE-1", "OWE-2"}},
		{name: "the parent's repository over a child with its own",
			given: []string{`update issues set parent_key = 'OWE-1' where key = 'OWE-2'`, `update issues set repo = 'acme/own' where key = 'OWE-2'`},
			write: `update issues set repo = 'acme/elsewhere' where key = 'OWE-1'`, want: []string{"OWE-1"}},
		{name: "a new parent", write: `update issues set parent_key = 'OWE-3' where key = 'OWE-4'`, want: []string{"OWE-4"}},
		{name: "a title", write: `update issues set title = 'A new title' where key = 'OWE-1'`},
	})
}

// TestAProjectChangeMarksTheIssuesWithOpenPullRequests: a project's visibility, gated steps or
// default repository marks each of its issues that owns an open pull request; a name marks
// nothing.
func TestAProjectChangeMarksTheIssuesWithOpenPullRequests(t *testing.T) {
	r := newOwedRig(t)
	given := []string{owedOpenPull}
	r.run(t, []owedCase{
		{name: "the visibility", given: given, write: `update projects set visibility = 'private' where key = 'OWE'`,
			want: []string{"OWE-1"}},
		{name: "the gated steps", given: given, write: `update projects set gated_steps = array['spec'] where key = 'OWE'`,
			want: []string{"OWE-1"}},
		{name: "the default repository", given: given,
			write: `update projects set default_repo = 'acme/default' where key = 'OWE'`, want: []string{"OWE-1"}},
		{name: "a name", given: given, write: `update projects set name = 'Owed' where key = 'OWE'`},
	})
}

// TestACheckStateSerialMarksAnIssueWithCheckSets: an issue's check-state serials mark it where they
// come, go or move, while it holds a set of check states; a serial of an issue with no set and a
// write that moves nothing mark nothing.
func TestACheckStateSerialMarksAnIssueWithCheckSets(t *testing.T) {
	r := newOwedRig(t)
	serial := `insert into check_state_serials (issue_key, serial) values ('OWE-1', 1) on conflict do nothing`
	given := []string{owedCheckSets}
	r.run(t, []owedCase{
		{name: "a serial", given: given, write: serial, want: []string{"OWE-1"}},
		{name: "the Verification stamp", given: append(given, serial),
			write: `update check_state_serials set verification_serial = 7 where issue_key = 'OWE-1'`, want: []string{"OWE-1"}},
		{name: "an owed basis", given: append(given, serial),
			write: `update check_state_serials set basis_owed = pg_current_xact_id() where issue_key = 'OWE-1'`, want: []string{"OWE-1"}},
		{name: "a write that moves nothing", given: append(given, serial),
			write: `update check_state_serials set serial = serial where issue_key = 'OWE-1'`},
		{name: "a serial of an issue with no set", write: `insert into check_state_serials (issue_key, serial) values ('OWE-2', 1)`},
		{name: "a serial deleted", given: append(given, serial),
			write: `delete from check_state_serials where issue_key = 'OWE-1'`, want: []string{"OWE-1"}},
	})
}

// TestACheckScopeMarkMarksAnIssueWithCheckSets: a check-scope mark marks its issue where it comes
// or goes, while the issue holds a set of check states; a mark of an issue with no set marks
// nothing.
func TestACheckScopeMarkMarksAnIssueWithCheckSets(t *testing.T) {
	r := newOwedRig(t)
	given := []string{owedCheckSets}
	r.run(t, []owedCase{
		{name: "a scope mark", given: given, write: `select check_scope_owe_issue('OWE-1')`, want: []string{"OWE-1"}},
		{name: "the marks taken", given: append(given, `select check_scope_owe_issue('OWE-1')`),
			write: `delete from check_state_pull_scope_owed where issue_key = 'OWE-1'`, want: []string{"OWE-1"}},
		{name: "a scope mark of an issue with no set", write: `select check_scope_owe_issue('OWE-2')`},
	})
}

// TestATaskAttemptMarksItsIssue: a task's attempt marks its issue where it comes, goes, or its task
// or failure round moves; a write that moves nothing marks nothing.
func TestATaskAttemptMarksItsIssue(t *testing.T) {
	r := newOwedRig(t)
	given := []string{owedSlot, owedAttempt}
	r.run(t, []owedCase{
		{name: "an attempt", given: []string{owedSlot}, write: owedAttempt, want: []string{"OWE-1"}},
		{name: "its task", given: given,
			write: `update workflow_task_attempts set task = task || '{"model": "m2"}' where id = ` + owedCaseID, want: []string{"OWE-1"}},
		{name: "its failure round", given: given,
			write: `update workflow_task_attempts set failure_round = gen_random_uuid() where id = ` + owedCaseID, want: []string{"OWE-1"}},
		{name: "a write that moves nothing", given: given, write: `update workflow_task_attempts set task = task where id = ` + owedCaseID},
		{name: "an attempt deleted", given: given, write: `delete from workflow_task_attempts where id = ` + owedCaseID,
			want: []string{"OWE-1"}},
	})
}

// TestAFailureRoundMarksItsIssue: a task's failure round marks its issue where it comes, goes, or
// finishes; a write that moves nothing marks nothing.
func TestAFailureRoundMarksItsIssue(t *testing.T) {
	r := newOwedRig(t)
	r.run(t, []owedCase{
		{name: "a round", write: owedRound, want: []string{"OWE-1"}},
		{name: "a finished round", given: []string{owedRound},
			write: `update workflow_task_failure_rounds set finished_at = now() where id = ` + owedCaseID, want: []string{"OWE-1"}},
		{name: "a write that moves nothing", given: []string{owedRound},
			write: `update workflow_task_failure_rounds set failed = failed where id = ` + owedCaseID},
		{name: "a round deleted", given: []string{owedRound},
			write: `delete from workflow_task_failure_rounds where id = ` + owedCaseID, want: []string{"OWE-1"}},
	})
}

// TestAMergeInclusionMarksTheIssueOfTheReportItJudges: a merge inclusion marks the issue of its
// accepted report where it comes, goes, or turns; an inclusion that names no report and a write
// that moves nothing mark nothing.
func TestAMergeInclusionMarksTheIssueOfTheReportItJudges(t *testing.T) {
	r := newOwedRig(t)
	given := []string{owedLaunch, owedReport}
	r.run(t, []owedCase{
		{name: "an inclusion", given: given, write: owedInclusion, want: []string{"OWE-1"}},
		{name: "an inclusion that turns", given: append(given, owedInclusion),
			write: `update workflow_merge_inclusions set included = false where repo = '{repo}'`, want: []string{"OWE-1"}},
		{name: "a write that moves nothing", given: append(given, owedInclusion),
			write: `update workflow_merge_inclusions set included = included where repo = '{repo}'`},
		{name: "an inclusion that names no report",
			write: `insert into workflow_merge_inclusions (repo, reported_sha, head_sha, merge_sha, included) values ('{repo}', '{a}', '{b}', '{c}', true)`},
		{name: "an inclusion deleted", given: append(given, owedInclusion),
			write: `delete from workflow_merge_inclusions where repo = '{repo}'`, want: []string{"OWE-1"}},
	})
}

// TestAReportColumnADecisionReadsMarksItsIssue: a task run's report marks its issue where its task
// decision, check serial or protected test evidence moves; the review check generation that the
// check states settler advances marks nothing.
func TestAReportColumnADecisionReadsMarksItsIssue(t *testing.T) {
	r := newOwedRig(t)
	given := []string{owedLaunch, owedReport}
	r.run(t, []owedCase{
		{name: "the task decision", given: given,
			write: `update workflow_run_reports set task_decision = 'waiting' where id = ` + owedCaseID, want: []string{"OWE-1"}},
		{name: "the check serial", given: given,
			write: `update workflow_run_reports set check_serial = 3 where id = ` + owedCaseID, want: []string{"OWE-1"}},
		{name: "the protected test evidence", given: given,
			write: `update workflow_run_reports set protected_test_evidence = '{"passes": 1}' where id = ` + owedCaseID,
			want:  []string{"OWE-1"}},
		{name: "the review check generation", given: given,
			write: `update workflow_run_reports set review_check_generation = 5 where id = ` + owedCaseID},
	})
}

// TestALaunchColumnADecisionReadsMarksItsIssue: a task run's launch marks its issue where its
// retirement, session or end moves; the team lifecycle event that no decision reads marks nothing.
func TestALaunchColumnADecisionReadsMarksItsIssue(t *testing.T) {
	r := newOwedRig(t)
	given := []string{owedLaunch}
	where := ` where issue_key = 'OWE-1' and run_id = md5('{repo}')::uuid`
	r.run(t, []owedCase{
		{name: "its retirement", given: given, write: `update workflow_run_launches set retired = true` + where, want: []string{"OWE-1"}},
		{name: "its session", given: given, write: `update workflow_run_launches set session = 'session-2'` + where,
			want: []string{"OWE-1"}},
		{name: "its end", given: given, write: `update workflow_run_launches set ended_at = now()` + where, want: []string{"OWE-1"}},
		{name: "the team lifecycle event", given: given, write: `update workflow_run_launches set team_lifecycle_event_id = 7` + where},
	})
}

// TestASlotColumnADecisionReadsMarksItsIssue: a task's slot marks its issue where its close,
// release, readiness revision or archive moves; a write that moves nothing marks nothing.
func TestASlotColumnADecisionReadsMarksItsIssue(t *testing.T) {
	r := newOwedRig(t)
	given := []string{owedSlot}
	where := ` where issue_key = 'OWE-1' and task_key = '{branch}'`
	r.run(t, []owedCase{
		{name: "its close", given: given, write: `update workflow_task_slots set closed_at = now()` + where, want: []string{"OWE-1"}},
		{name: "its release", given: given, write: `update workflow_task_slots set release_id = gen_random_uuid()` + where,
			want: []string{"OWE-1"}},
		{name: "its readiness revision", given: given,
			write: `update workflow_task_slots set readiness_revision = readiness_revision + 1` + where, want: []string{"OWE-1"}},
		{name: "its archive", given: given, write: `update workflow_task_slots set archive = '{"kept": true}'` + where,
			want: []string{"OWE-1"}},
		{name: "a write that moves nothing", given: given, write: `update workflow_task_slots set closed_at = closed_at` + where},
	})
}

// TestABlockerLinkMarksTheBlockedIssue: a blocked_by link marks the issue that it blocks where it
// comes, goes, or names another blocker; a new creation time marks nothing.
func TestABlockerLinkMarksTheBlockedIssue(t *testing.T) {
	r := newOwedRig(t)
	where := ` where issue_key = 'OWE-2' and target_key = 'OWE-3'`
	r.run(t, []owedCase{
		{name: "a blocker", write: owedBlocker, want: []string{"OWE-2"}},
		{name: "a new creation time", given: []string{owedBlocker},
			write: `update issue_links set created_at = created_at + interval '1 minute'` + where},
		{name: "another blocker", given: []string{owedBlocker}, write: `update issue_links set target_key = 'OWE-4'` + where,
			want: []string{"OWE-2"}},
		{name: "a blocker removed", given: []string{owedBlocker}, write: `delete from issue_links` + where, want: []string{"OWE-2"}},
	})
}

// TestARoleHolderChangeMarksTheIssueWhoseCIResultItRecorded: a change of OWE-2's role holders marks
// OWE-3, whose check holds a CI result that OWE-2 recorded; a holder of an issue that recorded no
// CI result and a write that moves nothing mark nothing.
func TestARoleHolderChangeMarksTheIssueWhoseCIResultItRecorded(t *testing.T) {
	r := newOwedRig(t)
	given := []string{owedChecks, owedResult(owedCIResult, "OWE-2", true)}
	where := ` where issue_key = 'OWE-2' and session = '{branch}'`
	r.run(t, []owedCase{
		{name: "a holder", given: given, write: owedHolder, want: []string{"OWE-3"}},
		{name: "a holder that works the step", given: append(given, owedHolder),
			write: `update issue_role_session_holders set works_step = true` + where, want: []string{"OWE-3"}},
		{name: "a holder removed", given: append(given, owedHolder),
			write: `delete from issue_role_session_holders` + where, want: []string{"OWE-3"}},
		{name: "a write that moves nothing", given: append(given, owedHolder),
			write: `update issue_role_session_holders set claim = claim` + where},
		{name: "a holder of an issue that recorded no CI result", given: given,
			write: `insert into issue_role_session_holders (issue_key, role, session, claim, works_step, recorded_at)
				values ('OWE-4', 'reviewer', '{branch}', '', false, now())`},
	})
}

// TestARecordingIssuesNodeMarksTheIssueWhoseCIResultItRecorded: a step or plan node of OWE-2 marks
// OWE-2 and OWE-3, whose check holds a CI result that OWE-2 recorded; a step of an issue that
// recorded no CI result and an attestation of OWE-2 mark their own issue alone.
func TestARecordingIssuesNodeMarksTheIssueWhoseCIResultItRecorded(t *testing.T) {
	r := newOwedRig(t)
	given := []string{owedChecks, owedResult(owedCIResult, "OWE-2", true)}
	r.run(t, []owedCase{
		{name: "a step of the recording issue", given: given, write: owedNodeOf("step", "OWE-2"), want: []string{"OWE-2", "OWE-3"}},
		{name: "a plan of the recording issue", given: given, write: owedNodeOf("plan", "OWE-2"), want: []string{"OWE-2", "OWE-3"}},
		{name: "a step of an issue that recorded no CI result", given: given, write: owedNodeOf("step", "OWE-4"),
			want: []string{"OWE-4"}},
		{name: "an attestation of the recording issue", given: given, write: owedNodeOf("attestation", "OWE-2"),
			want: []string{"OWE-2"}},
	})
}

// TestAPlanOrStepNodeMarksItsOwnIssueWhenItsIssueIsWritten: workflowstore.putNode inserts a node
// with no attributes and names its issue in the update that follows; that update marks the issue
// (20270102060003).
func TestAPlanOrStepNodeMarksItsOwnIssueWhenItsIssueIsWritten(t *testing.T) {
	r := newOwedRig(t)
	bare := func(kind string) string {
		return `insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ('` + kind + `', '{repo}/` + kind + `', '` + kind + `', 'public', 'active', '{}', now(), ` + owedActor + `, 0)`
	}
	named := func(kind string) string {
		return `update workflow_nodes set attributes = attributes || '{"issue": "OWE-1", "version": 1}'
			where kind = '` + kind + `' and id = '{repo}/` + kind + `'`
	}
	r.run(t, []owedCase{
		{name: "a plan", given: []string{bare("plan")}, write: named("plan"), want: []string{"OWE-1"}},
		{name: "a step", given: []string{bare("step")}, write: named("step"), want: []string{"OWE-1"}},
	})
}

// TestAHandoffReadThroughAReportMarksTheReportsIssue: a decision reads a handoff's body and version
// through the report that names it, so a change of either marks the report's issue; a new creation
// time and a handoff that no report names mark nothing.
func TestAHandoffReadThroughAReportMarksTheReportsIssue(t *testing.T) {
	r := newOwedRig(t)
	handoff := `insert into handoffs (id, issue_key, phase, version, body, author)
		select md5('{repo}/handoff')::uuid, 'OWE-1', 'test', coalesce(max(version), 0) + 1, 'The first body.', ` + owedActor + `
		from handoffs where issue_key = 'OWE-1' and phase = 'test'`
	report := `insert into workflow_run_reports (id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, handoff_id)
		values (md5('{repo}')::uuid, 'OWE-1', md5('{repo}')::uuid, 1, 'done', 'pass', '{a}', '{}', md5('{repo}/handoff')::uuid)`
	given := []string{owedLaunch, handoff, report}
	where := ` where id = md5('{repo}/handoff')::uuid`
	r.run(t, []owedCase{
		{name: "its body", given: given, write: `update handoffs set body = 'Another body.'` + where, want: []string{"OWE-1"}},
		{name: "its version", given: given, write: `update handoffs set version = version + 100` + where, want: []string{"OWE-1"}},
		{name: "its creation time", given: given, write: `update handoffs set created_at = created_at + interval '1 minute'` + where},
		{name: "a handoff that no report names", given: []string{handoff}, write: `update handoffs set body = 'Another body.'` + where},
	})
}
