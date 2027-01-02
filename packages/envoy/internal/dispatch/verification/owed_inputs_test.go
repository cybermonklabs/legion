package verification

import (
	"slices"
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

// owedBareNode writes a node of kind with no attributes, as workflowstore.putNode does before the
// update that names its issue.
func owedBareNode(kind string) string {
	return `insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('` + kind + `', '{repo}/` + kind + `', '` + kind + `', 'public', 'active', '{}', now(), ` + owedActor + `, 0)`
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
		{name: "the role taken away from a document at another slug",
			given: []string{owedDocument(owedCaseID, "OWE-2", "checks-md", "verification")},
			write: `update artifacts set role = null where id = ` + owedCaseID, want: []string{"OWE-2"}},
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
		{name: "a retirement moved to another document",
			given: []string{slug, retired, owedDocument(owedCaseID, "OWE-4", "other-md", "")},
			write: `update artifact_retirements set artifact_id = ` + owedCaseID + ` where artifact_id = ` + owedSlugDoc,
			want:  []string{"OWE-2"}},
		{name: "another document's retirement", given: []string{owedDocument(owedNotesDoc, "OWE-3", "notes-md", "")},
			write: `insert into artifact_retirements (artifact_id) values (` + owedNotesDoc + `)`},
	})
}

// TestAVersionOfTheVerificationDocumentMarksItsIssue: a version of the Verification document marks
// its issue where it comes, goes, renumbers or its stored text is rewritten; a demotion
// (versions.DemoteStatement), which moves the text to its stored form, a new summary and a version
// of another document mark nothing.
func TestAVersionOfTheVerificationDocumentMarksItsIssue(t *testing.T) {
	r := newOwedRig(t)
	given := []string{owedChecks, owedVersion(owedChecksDoc, 1)}
	r.run(t, []owedCase{
		{name: "a new version", given: given, write: owedVersion(owedChecksDoc, 2), want: []string{"OWE-3"}},
		{name: "a version deleted", given: append(given, owedVersion(owedChecksDoc, 3)),
			write: `delete from artifact_versions where artifact_id = ` + owedChecksDoc + ` and number = 3`, want: []string{"OWE-3"}},
		{name: "a version renumbered", given: append(given, owedVersion(owedChecksDoc, 4)),
			write: `update artifact_versions set number = 5 where artifact_id = ` + owedChecksDoc + ` and number = 4`, want: []string{"OWE-3"}},
		{name: "a stored text rewritten", given: append(given, owedVersion(owedChecksDoc, 6)),
			write: `update artifact_versions set markdown = 'Other checks.' where artifact_id = ` + owedChecksDoc + ` and number = 6`,
			want:  []string{"OWE-3"}},
		{name: "a version moved to its stored form", given: append(given, owedVersion(owedChecksDoc, 7), owedVersion(owedChecksDoc, 8)),
			write: `with demoted as (
					update artifact_versions set markdown = null
					where artifact_id = ` + owedChecksDoc + ` and number = 7 and markdown is not null returning id
				)
				insert into artifact_version_forms as f (version_id, text_form, delta_base, delta, text_sha256, text_length)
				select id, 2, 8, '[[0, 11]]'::jsonb, sha256('The checks.'::bytea), 11 from demoted
				on conflict (version_id) do update
				   set text_form = excluded.text_form, delta_base = excluded.delta_base, delta = excluded.delta,
				       text_sha256 = excluded.text_sha256, text_length = excluded.text_length`},
		{name: "a new summary", given: given,
			write: `update artifact_versions set summary = 'A summary.' where artifact_id = ` + owedChecksDoc + ` and number = 1`},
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
		{name: "a check block moved to another id", given: append(given, owedBlock("check")),
			write: `update document_blocks set block_id = '{branch}-moved' where block_id = '{branch}'`, want: []string{"OWE-3"}},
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
		{name: "a review's id replaced", given: append(given, review),
			write: `update artifact_reviews set id = md5('{repo}/replaced')::uuid where id = ` + owedCaseID, want: []string{"OWE-3"}},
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
		{name: "a step of the recording issue named after its bare insert",
			given: append(given, owedBareNode("step")),
			write: `update workflow_nodes set attributes = attributes || '{"issue": "OWE-2"}' where kind = 'step' and id = '{repo}/step'`,
			want:  []string{"OWE-2", "OWE-3"}},
		{name: "a step of the recording issue deleted", given: append(slices.Clone(given), owedNodeOf("step", "OWE-2")),
			write: `delete from workflow_nodes where kind = 'step' and id = '{repo}/step'`, want: []string{"OWE-2", "OWE-3"}},
		{name: "a newer time of the recording issue's plan", given: append(given, owedNodeOf("plan", "OWE-2")),
			write: `update workflow_nodes set made_at = made_at + interval '1 minute' where kind = 'plan' and id = '{repo}/plan'`,
			want:  []string{"OWE-2", "OWE-3"}},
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
	named := func(kind string) string {
		return `update workflow_nodes set attributes = attributes || '{"issue": "OWE-1", "version": 1}'
			where kind = '` + kind + `' and id = '{repo}/` + kind + `'`
	}
	r.run(t, []owedCase{
		{name: "a plan", given: []string{owedBareNode("plan")}, write: named("plan"), want: []string{"OWE-1"}},
		{name: "a step", given: []string{owedBareNode("step")}, write: named("step"), want: []string{"OWE-1"}},
	})
}

// TestAHandoffReadThroughAReportMarksTheReportsIssue: a decision reads a handoff's body and version
// through the report that names it, so a change of either marks the report's issue (OWE-1), not the
// handoff's own issue (OWE-2); a new creation time and a handoff that no report names mark nothing.
func TestAHandoffReadThroughAReportMarksTheReportsIssue(t *testing.T) {
	r := newOwedRig(t)
	handoff := `insert into handoffs (id, issue_key, phase, version, body, author)
		select md5('{repo}/handoff')::uuid, 'OWE-2', 'test', coalesce(max(version), 0) + 1, 'The first body.', ` + owedActor + `
		from handoffs where issue_key = 'OWE-2' and phase = 'test'`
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

// owedUnownedPull is pull request 10 of the case's repository, open and naming no issue.
const owedUnownedPull = `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state)
	values ('{repo}', 10, '{a}', 'feature/ten', 'main', 'open')`

// owedLink writes a link of issue to url, which {repo} and {branch} fill.
func owedLink(issue, url string) string {
	return `insert into issue_external_links (issue_key, url, kind) values ('` + issue + `', '` + url + `', 'url')
		on conflict do nothing`
}

// owedLinkSpelledAgain writes a link of issue to pull request 10 under another case of its owner:
// issue_external_links holds each exact URL once, and the owner reads every case of it.
func owedLinkSpelledAgain(issue string) string {
	return `insert into issue_external_links (issue_key, url, kind)
		values ('` + issue + `', replace('https://github.com/{repo}/pull/10', '/acme/', '/Acme/'), 'url')`
}

// TestAnIssueRepositoryChangeMarksTheNewOwnerOfALinkedPullRequest: OWE-1 and OWE-2 link pull
// request 10, which names no issue, from no repository, so OWE-1, the least key, owns it
// (verification_pr_issue). OWE-1 taking the pull request's repository ends its link's hold, and
// OWE-2 becomes the owner: both are marked.
func TestAnIssueRepositoryChangeMarksTheNewOwnerOfALinkedPullRequest(t *testing.T) {
	r := newOwedRig(t)
	given := []string{owedUnownedPull, owedLink("OWE-1", "https://github.com/{repo}/pull/10"), owedLinkSpelledAgain("OWE-2")}
	r.run(t, []owedCase{
		{name: "the owner takes the pull request's repository", given: given,
			write: `update issues set repo = '{repo}' where key = 'OWE-1'`, want: []string{"OWE-1", "OWE-2"}},
	})
}

// TestAProjectRepositoryChangeMarksTheNewOwnerOfALinkedPullRequest: OWE-1 of the project OWE and
// OWF-1 of another project link pull request 10, which names no issue, so OWE-1 owns it. The
// project OWE taking the pull request's repository as its default ends OWE-1's hold, and OWF-1
// becomes the owner: both are marked.
func TestAProjectRepositoryChangeMarksTheNewOwnerOfALinkedPullRequest(t *testing.T) {
	r := newOwedRig(t)
	given := []string{
		`insert into projects (key, name, default_assignee) values ('OWF', 'Owf', 'alice') on conflict do nothing`,
		`insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('OWF-1', 'OWF', 1, 'OWF-1', 'todo', ` + owedActor + `, 'OWF-1') on conflict do nothing`,
		owedUnownedPull, owedLink("OWE-1", "https://github.com/{repo}/pull/10"), owedLinkSpelledAgain("OWF-1"),
	}
	r.run(t, []owedCase{
		{name: "the owner's project takes the pull request's repository", given: given,
			write: `update projects set default_repo = '{repo}' where key = 'OWE'`, want: []string{"OWE-1", "OWF-1"}},
	})
}

// owedLiveEdit writes the next browser update of document, one that changes its text where changed.
func owedLiveEdit(document string, changed bool) string {
	return `insert into doc_updates (artifact_id, version, update, content_changed)
		select ` + document + `, coalesce(max(version), 0) + 1, '\x00'::bytea, ` + strconv.FormatBool(changed) + `
		from doc_updates where artifact_id = ` + document
}

// TestALiveEditOfTheVerificationDocumentMarksItsIssue: the writer reads the live text of a
// Verification document that holds no approved version (core.LiveCheckBlocks), so a browser edit
// of it marks its issue; an update that changes no text and an edit of another document mark
// nothing.
func TestALiveEditOfTheVerificationDocumentMarksItsIssue(t *testing.T) {
	r := newOwedRig(t)
	r.run(t, []owedCase{
		{name: "an edit", given: []string{owedChecks}, write: owedLiveEdit(owedChecksDoc, true), want: []string{"OWE-3"}},
		{name: "an update that changes no text", given: []string{owedChecks}, write: owedLiveEdit(owedChecksDoc, false)},
		{name: "an edit of another document", given: []string{owedDocument(owedNotesDoc, "OWE-3", "notes-md", "")},
			write: owedLiveEdit(owedNotesDoc, true)},
	})
}

// TestAKeptCheckTextOrIndexedVersionMarksTheVerificationIssue: the writer reads a check's text at
// an earlier version (document_block_history) and recovers the text of a version that holds no
// index (document_indexed_versions), and the indexer writes both apart from the check's own row,
// so each marks the issue of the Verification document; a write that keeps the text and the rows
// of another document mark nothing.
func TestAKeptCheckTextOrIndexedVersionMarksTheVerificationIssue(t *testing.T) {
	r := newOwedRig(t)
	keptText := func(document string) string {
		return `insert into document_block_text_store (artifact_id, block_id, version, kept_text)
			values (` + document + `, '{branch}', 1, 'Check the part.')`
	}
	rewrite := func(text string) string {
		return `update document_block_texts set text = ` + text + ` where artifact_id = ` + owedChecksDoc + ` and block_id = '{branch}'`
	}
	given := []string{owedChecks, owedVersion(owedChecksDoc, 1)}
	other := []string{owedDocument(owedNotesDoc, "OWE-3", "notes-md", ""), owedVersion(owedNotesDoc, 1)}
	r.run(t, []owedCase{
		{name: "a kept text", given: given, write: keptText(owedChecksDoc), want: []string{"OWE-3"}},
		{name: "a kept text rewritten", given: append(given, keptText(owedChecksDoc)),
			write: rewrite(`'Check the whole.'`), want: []string{"OWE-3"}},
		{name: "a write that keeps the text", given: append(given, keptText(owedChecksDoc)), write: rewrite(`text`)},
		{name: "a kept text of another document", given: other, write: keptText(owedNotesDoc)},
		{name: "an indexed version", given: given,
			write: `insert into document_indexed_versions (artifact_id, version) values (` + owedChecksDoc + `, 1)`,
			want:  []string{"OWE-3"}},
		{name: "an indexed version of another document", given: other,
			write: `insert into document_indexed_versions (artifact_id, version) values (` + owedNotesDoc + `, 1)`},
	})
}

// owedEvidence advances the CI evidence generation of repo at head, as cievents.MarkOwed does.
func owedEvidence(repo, head string) string {
	return `insert into ci_head_evidence (repo, head_sha, generation) values ('` + repo + `', '` + head + `', 1)
		on conflict (repo, head_sha) do update set generation = ci_head_evidence.generation + 1`
}

// TestACIEvidenceChangeMarksTheIssuesThatHoldItsHead: the writer reads the CI record at each head
// of an issue's pull requests, current, closed or former (core.readCIRecordAt, bridgeCIHeads), and
// CI intake advances ci_head_evidence at each head whose evidence changed, so that write marks the
// issue of each pull request that holds the head. The row of the repository's id marks the pull
// requests of each name that the CI reader finds under that id, as after a rename; a head that no
// pull request holds, and the same commit in another repository, mark nothing.
func TestACIEvidenceChangeMarksTheIssuesThatHoldItsHead(t *testing.T) {
	r := newOwedRig(t)
	former := `insert into pull_request_former_heads (repo, number, head_sha, event_at) values ('{repo}', 10, '{b}', now())`
	closed := `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key)
		values ('{repo}', 11, '{c}', 'feature/eleven', 'main', 'closed', 'OWE-2')`
	r.run(t, []owedCase{
		{name: "evidence at an open pull request's head", given: []string{owedOpenPull},
			write: owedEvidence("{repo}", "{a}"), want: []string{"OWE-1"}},
		{name: "evidence advanced", given: []string{owedOpenPull, owedEvidence("{repo}", "{a}")},
			write: owedEvidence("{repo}", "{a}"), want: []string{"OWE-1"}},
		{name: "evidence under the repository's id alone", given: []string{owedOpenPull},
			write: owedEvidence("id:42", "{a}")},
		{name: "evidence at a former head", given: []string{owedOpenPull, former},
			write: owedEvidence("{repo}", "{b}"), want: []string{"OWE-1"}},
		{name: "evidence at a closed pull request's head", given: []string{closed},
			write: owedEvidence("{repo}", "{c}"), want: []string{"OWE-2"}},
		{name: "evidence at a head that no pull request holds", write: owedEvidence("{repo}", "{c}")},
		{name: "evidence at the same commit of another repository", given: []string{owedOpenPull},
			write: owedEvidence("{repo}-other", "{a}")},
		{name: "evidence under the repository's id from a name before a rename",
			given: []string{owedOpenPull, `insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name, app_id, app_slug, check_suite_id,
				status, conclusion, html_url, first_stored_at, first_delivery_at, last_delivery_at, last_message_at, stream_seq,
				stream_epoch, delivery)
				values (9001, 42, '{repo}', '{b}', 'build', 1, 'github-actions', 1, 'completed', 'success',
				'https://github.com/{repo}/runs/1', now(), now(), now(), now(), 1, 1, 'delivery')`},
			write: owedEvidence("id:42", "{a}"), want: []string{"OWE-1"}},
	})
}

// TestACIChecksMapChangeMarksTheIssuesOfItsRepository: the writer reads the CI checks map that the
// repository's head row names (cichecks.ReadHeads), so a map that comes, changes or retires marks
// each issue with an open pull request of the repository; a new read of the same map and a map of
// a repository with no open pull request mark nothing.
func TestACIChecksMapChangeMarksTheIssuesOfItsRepository(t *testing.T) {
	r := newOwedRig(t)
	mapOf := func(blob string) string {
		return `insert into ci_check_maps (repo, commit_sha, blob_sha, apps) values ('{repo}', '{a}', '` + blob + `', '{}')
			on conflict do nothing`
	}
	head := `insert into ci_check_map_heads (repo, map_id, commit_sha, read_seq)
		select repo, id, commit_sha, 1 from ci_check_maps where repo = '{repo}' and blob_sha = 'one'`
	given := []string{owedOpenPull, mapOf("one"), head}
	r.run(t, []owedCase{
		{name: "a map imported", given: []string{owedOpenPull, mapOf("one")}, write: head, want: []string{"OWE-1"}},
		{name: "a new map", given: append(given, mapOf("two")),
			write: `update ci_check_map_heads set map_id = (select id from ci_check_maps where repo = '{repo}' and blob_sha = 'two'),
				commit_sha = '{b}' where repo = '{repo}'`,
			want: []string{"OWE-1"}},
		{name: "the map retired", given: given,
			write: `update ci_check_map_heads set map_id = null, commit_sha = null where repo = '{repo}'`, want: []string{"OWE-1"}},
		{name: "a new read of the same map", given: given,
			write: `update ci_check_map_heads set read_seq = read_seq + 1 where repo = '{repo}'`},
		{name: "a map of a repository with no open pull request", given: []string{mapOf("one")}, write: head},
	})
}

// TestAHeadRowColumnTheTaskReaderReadsMarksTheIssue: the task workflow reads a pull request's merge
// commit, attribution, GitHub ids, base commit and lifetime (workflowstore.taskPullEvidenceQuery,
// core's CI fallback), so a change of one marks the pull request's issue, the issue whose task
// binds it and each issue whose link names it; a read time alone marks nothing.
func TestAHeadRowColumnTheTaskReaderReadsMarksTheIssue(t *testing.T) {
	r := newOwedRig(t)
	where := ` where repo = '{repo}' and number = 10`
	bound := `insert into workflow_task_pull_requests (repo, number, issue_key, task_key) values ('{repo}', 10, 'OWE-2', 'default/work')`
	r.run(t, []owedCase{
		{name: "the merge commit", given: []string{owedOpenPull},
			write: `update pull_request_heads set merge_commit_sha = '{c}', merged_at = now()` + where, want: []string{"OWE-1"}},
		{name: "the attribution left incomplete", given: []string{owedOpenPull},
			write: `update pull_request_heads set attribution_complete = false` + where, want: []string{"OWE-1"}},
		{name: "the GitHub ids", given: []string{owedOpenPull},
			write: `update pull_request_heads set pull_repository_id = 7, pull_request_id = 70` + where, want: []string{"OWE-1"}},
		{name: "the base commit", given: []string{owedOpenPull},
			write: `update pull_request_heads set base_sha = '{c}', base_sha_head = '{a}', base_sha_ref = 'main'` + where,
			want:  []string{"OWE-1"}},
		{name: "the opening time", given: []string{owedOpenPull},
			write: `update pull_request_heads set opened_at = now()` + where, want: []string{"OWE-1"}},
		{name: "a read time alone", given: []string{owedOpenPull},
			write: `update pull_request_heads set github_read_at = now()` + where},
		{name: "the closing time", given: []string{owedOpenPull},
			write: `update pull_request_heads set closed_at = now()` + where, want: []string{"OWE-1"}},
		{name: "the merge commit of a pull request that shares its head with another",
			given: []string{owedOpenPull, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key)
				values ('{repo}', 11, '{a}', 'feature/eleven', 'main', 'open', 'OWE-2')`},
			write: `update pull_request_heads set merge_commit_sha = '{c}'` + where, want: []string{"OWE-1", "OWE-2"}},
		{name: "the merge commit of a pull request another issue's task binds", given: []string{owedOpenPull, bound},
			write: `update pull_request_heads set merge_commit_sha = '{c}'` + where, want: []string{"OWE-1", "OWE-2"}},
		{name: "the merge commit of a pull request an issue's link names",
			given: []string{owedOpenPull, owedLink("OWE-3", "https://github.com/{repo}/issues/10")},
			write: `update pull_request_heads set merge_commit_sha = '{c}'` + where, want: []string{"OWE-1", "OWE-3"}},
	})
}

// TestAHeadRowChangeMarksTheIssuesThatBindOrLinkThePullRequest: the task workflow reads the head,
// state, base, head branch and read repository of a pull request its task binds or its opening link
// names, whatever issue the row names, so a change of one, or the row coming or going, marks those
// issues; a pull request that no issue binds or links marks nobody of them. An opening link counts
// the pull request only where the row's facts are newer than the issue
// (workflowstore.ReadOpeningGitHubReference), so facts read past the issue's creation mark it.
func TestAHeadRowChangeMarksTheIssuesThatBindOrLinkThePullRequest(t *testing.T) {
	r := newOwedRig(t)
	where := ` where repo = '{repo}' and number = 10`
	bound := []string{owedUnownedPull,
		`insert into workflow_task_pull_requests (repo, number, issue_key, task_key) values ('{repo}', 10, 'OWE-2', 'default/work')`}
	linked := []string{owedUnownedPull, owedLink("OWE-3", "https://github.com/{repo}/issues/10")}
	created := `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select 'OWE-3', coalesce(max(seq), 0) + 1, 'issue.created', ` + owedActor + `, '{}', false, now() - interval '1 hour'
		from events where issue_key = 'OWE-3'`
	factsAt := func(age string) string {
		return `update pull_request_heads set facts_at = now() - interval '` + age + `'` + where
	}
	r.run(t, []owedCase{
		{name: "a new head of a bound pull request", given: bound,
			write: `update pull_request_heads set head_sha = '{b}'` + where, want: []string{"OWE-2"}},
		{name: "a bound pull request merged", given: bound,
			write: `update pull_request_heads set state = 'merged'` + where, want: []string{"OWE-2"}},
		{name: "a new head branch of a bound pull request", given: bound,
			write: `update pull_request_heads set head_ref = 'feature/other'` + where, want: []string{"OWE-2"}},
		{name: "a bound pull request read through another repository", given: bound,
			write: `update pull_request_heads set read_via = '{repo}-parent'` + where, want: []string{"OWE-2"}},
		{name: "a new base of a pull request an issue's link names", given: linked,
			write: `update pull_request_heads set base_ref = 'develop'` + where, want: []string{"OWE-3"}},
		{name: "another pull request of the repository comes", given: linked,
			write: `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state)
				values ('{repo}', 11, '{b}', 'feature/eleven', 'main', 'open')`},
		{name: "a new head of a pull request nobody binds or links", given: []string{owedUnownedPull},
			write: `update pull_request_heads set head_sha = '{b}'` + where},
		{name: "a bound pull request's row comes",
			given: []string{`insert into workflow_task_pull_requests (repo, number, issue_key, task_key) values ('{repo}', 10, 'OWE-2', 'default/work')`},
			write: owedUnownedPull, want: []string{"OWE-2"}},
		{name: "a bound pull request's row goes", given: bound,
			write: `delete from pull_request_heads` + where, want: []string{"OWE-2"}},
		{name: "a bound pull request renumbered", given: bound,
			write: `update pull_request_heads set number = 11` + where, want: []string{"OWE-2"}},
		{name: "a new issue of a bound pull request", given: bound,
			write: `update pull_request_heads set issue_key = 'OWE-4'` + where, want: []string{"OWE-2", "OWE-4"}},
		{name: "the repository proof of a bound pull request's head",
			given: []string{owedBasePull, `insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
				values ('{repo}', 10, 'OWE-3', 'default/work')`},
			write: `update pull_request_heads set verified_head_repository = repo, verified_repository_head_sha = head_sha,
				verified_repository_event_at = event_at` + where,
			want: []string{"OWE-1", "OWE-3"}},
		{name: "facts read past the creation of an issue whose opening link names the pull request",
			given: append(slices.Clone(linked), created, factsAt("2 hours")), write: factsAt("0 minutes"), want: []string{"OWE-3"}},
		{name: "facts read again before the creation of that issue",
			given: append(slices.Clone(linked), created, factsAt("3 hours")), write: factsAt("2 hours")},
		{name: "facts read past the creation of an issue whose link names the pull request as a pull request",
			given: []string{owedUnownedPull, owedLink("OWE-3", "https://github.com/{repo}/pull/10"), created, factsAt("2 hours")},
			write: factsAt("0 minutes")},
	})
}

// TestTheChosenDefaultBranchMarksTheIssuesOfItsRepository: a task reads the repository's default
// branch from the cache where its read is at least as new as the merge window's, and from the window
// otherwise (store.RepositoryDefaultBranch), so a read that changes which branch that rule chooses
// marks each issue with an open pull request of the repository; a read that keeps the choice marks
// nothing.
func TestTheChosenDefaultBranchMarksTheIssuesOfItsRepository(t *testing.T) {
	r := newOwedRig(t)
	window := `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('{repo}', 'main', '{c}', '{}', now() - interval '1 hour')`
	cached := func(branch, age string) string {
		return `insert into repository_default_branches (repo, default_branch, read_at)
			values ('{repo}', '` + branch + `', now() - interval '` + age + `')`
	}
	r.run(t, []owedCase{
		{name: "a cached branch newer than the window's read", given: []string{owedOpenPull, window},
			write: cached("trunk", "0 minutes"), want: []string{"OWE-1"}},
		{name: "a cached branch older than the window's read", given: []string{owedOpenPull, window},
			write: cached("trunk", "2 hours")},
		{name: "a window read that passes the cached branch", given: []string{owedOpenPull, window, cached("trunk", "30 minutes")},
			write: `update merge_window_repositories set read_at = now() where repo = '{repo}'`, want: []string{"OWE-1"}},
		{name: "a window read that keeps the choice", given: []string{owedOpenPull, window, cached("trunk", "2 hours")},
			write: `update merge_window_repositories set read_at = now() where repo = '{repo}'`},
		{name: "the same branch read again", given: []string{owedOpenPull, window, cached("main", "30 minutes")},
			write: `update repository_default_branches set read_at = now() where repo = '{repo}'`},
		{name: "a cached branch with no window row", given: []string{owedOpenPull},
			write: cached("trunk", "0 minutes"), want: []string{"OWE-1"}},
		{name: "a cached branch forgotten", given: []string{owedOpenPull, window, cached("trunk", "30 minutes")},
			write: `delete from repository_default_branches where repo = '{repo}'`, want: []string{"OWE-1"}},
	})
}

// TestAFormerHeadMarksTheIssueOfItsPullRequest: the CI fallback reads a pull request's former heads
// and their times (core.CheckStateSubjects), so a former head that comes, goes or moves its time
// marks the pull request's issue; a new leaving time marks nothing.
func TestAFormerHeadMarksTheIssueOfItsPullRequest(t *testing.T) {
	r := newOwedRig(t)
	former := `insert into pull_request_former_heads (repo, number, head_sha, event_at) values ('{repo}', 10, '{b}', now())`
	where := ` where repo = '{repo}' and number = 10`
	r.run(t, []owedCase{
		{name: "a former head", given: []string{owedOpenPull}, write: former, want: []string{"OWE-1"}},
		{name: "a former head pruned", given: []string{owedOpenPull, former},
			write: `delete from pull_request_former_heads` + where, want: []string{"OWE-1"}},
		{name: "a new time of a former head", given: []string{owedOpenPull, former},
			write: `update pull_request_former_heads set event_at = event_at + interval '1 minute'` + where, want: []string{"OWE-1"}},
		{name: "a new leaving time", given: []string{owedOpenPull, former},
			write: `update pull_request_former_heads set left_at = left_at + interval '1 minute'` + where},
	})
}

// TestAVerifiedOpeningReferenceMarksItsIssue: a task reads the verified GitHub reference that opened
// the issue from its issue.updated events (workflowstore.ReadOpeningGitHubReference), so such an
// event marks the issue; an update that holds no such reference marks nothing.
func TestAVerifiedOpeningReferenceMarksItsIssue(t *testing.T) {
	r := newOwedRig(t)
	event := func(payload string) string {
		return `insert into events (issue_key, seq, type, actor, payload, notify)
			select 'OWE-4', coalesce(max(seq), 0) + 1, 'issue.updated', ` + owedActor + `, '` + payload + `', false
			from events where issue_key = 'OWE-4'`
	}
	r.run(t, []owedCase{
		{name: "a verified opening reference",
			write: event(`{"opening_github_reference": {"repository": "acme/x", "number": 7, "kind": "pull_request", "repository_id": 1, "pull_id": 2}}`),
			want:  []string{"OWE-4"}},
		{name: "an update with no opening reference", write: event(`{"changed": ["title"]}`)},
		{name: "an opening reference in another event",
			write: `insert into events (issue_key, seq, type, actor, payload, notify)
				select 'OWE-4', coalesce(max(seq), 0) + 1, 'comment.created', ` + owedActor + `,
					'{"opening_github_reference": {"repository": "acme/x", "number": 7}}', false
				from events where issue_key = 'OWE-4'`},
	})
}

// TestAFinalizedOutcomeMarksTheIssuesThatWaitOnItsDelivery: a task's inputs stand only while the
// newest pull_request.finalized outcome of the merge judges it protected (workflowstore's
// protectedTaskFinalization), so an outcome marks its issue, each issue whose blocker link names
// that issue and each issue whose plan names it in a task's qualified needs or as a task's child
// issue; another event of that issue marks none of them.
func TestAFinalizedOutcomeMarksTheIssuesThatWaitOnItsDelivery(t *testing.T) {
	r := newOwedRig(t)
	// The cases share one database, so each plan names an issue that no blocker link of another
	// case names: OWE-2 waits on OWE-3, and the plans name OWE-1 and OWE-2.
	event := func(issue, kind string) string {
		return `insert into events (issue_key, seq, type, actor, payload, notify)
			select '` + issue + `', coalesce(max(seq), 0) + 1, '` + kind + `', ` + owedActor + `,
				'{"repository": "{repo}", "number": 10, "state": "merged", "protected": false}', false
			from events where issue_key = '` + issue + `'`
	}
	plan := func(task string) []string {
		return []string{
			`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
				values ('plan', '{repo}/plan', 'plan', 'public', 'active',
					'{"issue": "OWE-4", "tasks": [` + task + `]}', now(), ` + owedActor + `, 0)`,
			`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
				values ('plan', '{repo}/plan', 'part_of', 'issue', 'OWE-4', now(), ` + owedActor + `, 0)`,
		}
	}
	r.run(t, []owedCase{
		{name: "an outcome of an issue nothing waits on", write: event("OWE-3", "pull_request.finalized"), want: []string{"OWE-3"}},
		{name: "an outcome of a blocker", given: []string{owedBlocker}, write: event("OWE-3", "pull_request.finalized"),
			want: []string{"OWE-2", "OWE-3"}},
		{name: "an outcome of an issue a plan's task needs", given: plan(`{"qualified_needs": [{"issue": "OWE-1"}]}`),
			write: event("OWE-1", "pull_request.finalized"), want: []string{"OWE-1", "OWE-4"}},
		{name: "an outcome of a plan task's child issue", given: plan(`{"child_issue": "OWE-2"}`),
			write: event("OWE-2", "pull_request.finalized"), want: []string{"OWE-2", "OWE-4"}},
		{name: "another event of a blocker", given: []string{owedBlocker}, write: event("OWE-3", "issue.updated")},
	})
}
