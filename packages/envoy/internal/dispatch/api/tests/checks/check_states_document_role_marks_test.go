//go:build testhooks

package checks_test

import (
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// The settler reads an issue's checks from its Verification document: the row whose role is
// verification, or, where a rolling deploy left the row no role, the issue's verification.md that no
// retirement holds (inboxsql.DocumentRolePredicate). So a write of a document's role and a retirement
// change which checks the settler gives the issue's heads, though neither writes a version or a block.

const documentRoleNotes = "# Notes\n\n" + "A note on the change.\n"

// requireDocumentRoleSet fails unless the set of checks published at the issue's head names the
// document artifact ("" for none) and the checks want, in order.
func requireDocumentRoleSet(t *testing.T, rig *testserver.CheckStatesRig, step, artifact string, want ...string) {
	t.Helper()
	var held string
	var checks []string
	err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(check_artifact_id::text, ''), checks from check_state_sets
		where issue_key = $1 and repo = $2 and head_sha = $3`, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1).Scan(&held, &checks)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("%s: read the checks at %.7s: %v", step, apitest.EachHeadH1, err)
	}
	if held != artifact || !slices.Equal(checks, want) {
		t.Fatalf("%s: the checks at %.7s are %v of document %q, want %v of document %q", step, apitest.EachHeadH1, checks, held, want, artifact)
	}
}

// requireDocumentRoleMarks runs the write alone and fails unless it marked the check states of the
// rig's issue and no other (owed), or of no issue at all.
func requireDocumentRoleMarks(t *testing.T, rig *testserver.CheckStatesRig, what string, owed bool, sql string, args ...any) {
	t.Helper()
	testserver.AwaitSettledDocuments(t, rig.Database)
	before := lastMark(t, rig.Database)
	rig.Exec(t, sql, args...)
	testserver.AwaitSettledDocuments(t, rig.Database)
	marks := marksAfter(t, rig.Database, before)
	issues := slices.Sorted(maps.Keys(marks))
	switch {
	case owed && !slices.Equal(issues, []string{rig.Issue}):
		t.Errorf("%s marked the check states of %v, want %s's alone", what, marks, rig.Issue)
	case !owed && len(marks) != 0:
		t.Errorf("%s marked the check states of %v, want no issue's", what, marks)
	}
}

func uploadDocumentRoleNotes(t *testing.T, rig *testserver.CheckStatesRig, text string) string {
	t.Helper()
	notes := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue, "notes.md", text).Artifact.ID
	testserver.AwaitSettledDocuments(t, rig.Database)
	return notes
}

// If this test fails because it is brittle, delete it.
func TestARoleWriteMarksTheIssueWhoseVerificationDocumentItChanges(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, "")
	notes := uploadDocumentRoleNotes(t, rig, apitest.CheckStatesTwoChecks)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	testserver.SettleOwed(t, rig)
	requireDocumentRoleSet(t, rig, "while the issue has no Verification document", "")

	requireDocumentRoleMarks(t, rig, "the role verification given to notes.md", true,
		`update artifacts set role = 'verification' where id = $1`, notes)
	testserver.SettleOwed(t, rig)
	requireDocumentRoleSet(t, rig, "once notes.md is the Verification document", notes, "k1", "k2")

	requireDocumentRoleMarks(t, rig, "the role taken from notes.md", true,
		`update artifacts set role = null where id = $1`, notes)
	testserver.SettleOwed(t, rig)
	requireDocumentRoleSet(t, rig, "once notes.md is no Verification document again", "")
}

// If this test fails because it is brittle, delete it.
func TestARoleWriteThatChangesNoVerificationDocumentMarksNone(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	notes := uploadDocumentRoleNotes(t, rig, documentRoleNotes)
	requireDocumentRoleMarks(t, rig, "the role plan given to notes.md", false,
		`update artifacts set role = 'plan' where id = $1`, notes)
	requireDocumentRoleMarks(t, rig, "the role taken from notes.md", false,
		`update artifacts set role = null where id = $1`, notes)
	requireDocumentRoleMarks(t, rig, "the Verification document's role written as it is", false,
		`update artifacts set role = role where id = $1`, rig.Verification)
	requireDocumentRoleMarks(t, rig, "a write of the Verification document's row-security keys alone", false,
		`update artifacts set subject_project = subject_project, owner = owner, parties = parties where id = $1`, rig.Verification)
}

// If this test fails because it is brittle, delete it.
func TestARetirementMarksTheIssueWhoseVerificationDocumentItChanges(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	testserver.SettleOwed(t, rig)
	requireDocumentRoleSet(t, rig, "before the role is cleared", rig.Verification, "k1", "k2")
	// A rolling deploy left such a row with no role: its slug keeps it the Verification document.
	rig.Exec(t, `update artifacts set role = null where id = $1`, rig.Verification)
	testserver.SettleOwed(t, rig)
	requireDocumentRoleSet(t, rig, "with the role cleared", rig.Verification, "k1", "k2")

	requireDocumentRoleMarks(t, rig, "the retirement of verification.md", true,
		`insert into artifact_retirements (artifact_id) values ($1)`, rig.Verification)
	testserver.SettleOwed(t, rig)
	requireDocumentRoleSet(t, rig, "once verification.md is retired", "")

	requireDocumentRoleMarks(t, rig, "the retirement of verification.md taken back", true,
		`delete from artifact_retirements where artifact_id = $1`, rig.Verification)
	testserver.SettleOwed(t, rig)
	requireDocumentRoleSet(t, rig, "once the retirement is taken back", rig.Verification, "k1", "k2")
}

// If this test fails because it is brittle, delete it.
func TestARetirementThatChangesNoVerificationDocumentMarksNone(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	notes := uploadDocumentRoleNotes(t, rig, documentRoleNotes)
	requireDocumentRoleMarks(t, rig, "the retirement of notes.md", false,
		`insert into artifact_retirements (artifact_id) values ($1)`, notes)
	requireDocumentRoleMarks(t, rig, "the retirement of notes.md taken back", false,
		`delete from artifact_retirements where artifact_id = $1`, notes)
	rig.Exec(t, `insert into artifact_retirements (artifact_id) values ($1)`, rig.Verification)
	requireDocumentRoleMarks(t, rig, "a write of the Verification document's retirement's row-security keys alone", false,
		`update artifact_retirements set project_key = project_key, owner = owner, parties = parties where artifact_id = $1`, rig.Verification)
}
