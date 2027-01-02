//go:build testhooks

package checks_test

import (
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const documentRoleNotes = "# Notes\n\n" + "A note on the change.\n"

func requireDocumentRoleSet(t *testing.T, rig *testserver.CheckStatesRig, step, artifact string, want ...string) {
	t.Helper()
	var held string
	var checks []string
	err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(check_artifact_id::text, ''), checks from check_state_sets
		where issue_key = $1 and repo = $2 and head_sha = $3`, rig.Issue, apitest.CiJobRepository, apitest.EachHeadH1).Scan(&held, &checks)
	if err != nil {
		t.Fatalf("%s: read the set of checks at %.7s: %v", step, apitest.EachHeadH1, err)
	}
	if held != artifact || !slices.Equal(checks, want) {
		t.Fatalf("%s: the checks at %.7s are %v of document %q, want %v of document %q", step, apitest.EachHeadH1, checks, held, want, artifact)
	}
}

func documentRoleScopeMarks(t *testing.T, rig *testserver.CheckStatesRig) (int, int) {
	t.Helper()
	var issue, every int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) filter (where issue_key = $1), count(*)
		from check_state_pull_scope_owed`, rig.Issue).Scan(&issue, &every); err != nil {
		t.Fatalf("count the check scope marks: %v", err)
	}
	return issue, every
}

func requireDocumentRoleMarks(t *testing.T, rig *testserver.CheckStatesRig, what string, owed bool, write func()) {
	t.Helper()
	testserver.AwaitSettledDocuments(t, rig.Database)
	before := lastMark(t, rig.Database)
	issueScopes, everyScope := documentRoleScopeMarks(t, rig)
	write()
	testserver.AwaitSettledDocuments(t, rig.Database)
	marks := marksAfter(t, rig.Database, before)
	issues := slices.Sorted(maps.Keys(marks))
	issueScopesAfter, everyScopeAfter := documentRoleScopeMarks(t, rig)
	switch {
	case owed && !slices.Equal(issues, []string{rig.Issue}):
		t.Errorf("%s marked the check states of %v, want %s's alone", what, marks, rig.Issue)
	case owed && (issueScopesAfter <= issueScopes || everyScopeAfter-everyScope != issueScopesAfter-issueScopes):
		t.Errorf("%s left %d check scope marks of %s and %d of every issue, from %d and %d, want a new mark of %s's alone",
			what, issueScopesAfter, rig.Issue, everyScopeAfter, issueScopes, everyScope, rig.Issue)
	case !owed && len(marks) != 0:
		t.Errorf("%s marked the check states of %v, want no issue's", what, marks)
	case !owed && everyScopeAfter != everyScope:
		t.Errorf("%s left %d check scope marks, from %d, want no new one", what, everyScopeAfter, everyScope)
	}
}

func documentRoleWrite(t *testing.T, rig *testserver.CheckStatesRig, sql string, args ...any) func() {
	return func() {
		t.Helper()
		written, err := rig.Database.Pool.Exec(t.Context(), sql, args...)
		if err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		if written.RowsAffected() != 1 {
			t.Fatalf("%s wrote %d rows, want 1", sql, written.RowsAffected())
		}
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
		documentRoleWrite(t, rig, `update artifacts set role = 'verification' where id = $1`, notes))
	testserver.SettleOwed(t, rig)
	requireDocumentRoleSet(t, rig, "once notes.md is the Verification document", notes, "k1", "k2")

	requireDocumentRoleMarks(t, rig, "the role taken from notes.md", true,
		documentRoleWrite(t, rig, `update artifacts set role = null where id = $1`, notes))
	testserver.SettleOwed(t, rig)
	requireDocumentRoleSet(t, rig, "once notes.md is no Verification document again", "")
}

// If this test fails because it is brittle, delete it.
func TestARoleWriteThatChangesNoVerificationDocumentMarksNone(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	notes := uploadDocumentRoleNotes(t, rig, documentRoleNotes)
	requireDocumentRoleMarks(t, rig, "the role plan given to notes.md", false,
		documentRoleWrite(t, rig, `update artifacts set role = 'plan' where id = $1`, notes))
	requireDocumentRoleMarks(t, rig, "the role taken from notes.md", false,
		documentRoleWrite(t, rig, `update artifacts set role = null where id = $1`, notes))
	requireDocumentRoleMarks(t, rig, "the Verification document's role written as it is", false,
		documentRoleWrite(t, rig, `update artifacts set role = role where id = $1`, rig.Verification))
	requireDocumentRoleMarks(t, rig, "a write of the Verification document's row-security keys alone", false,
		documentRoleWrite(t, rig, `update artifacts set subject_project = subject_project, owner = owner, parties = parties where id = $1`, rig.Verification))
}

// If this test fails because it is brittle, delete it.
func TestARetirementMarksTheIssueWhoseVerificationDocumentItChanges(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	testserver.SettleOwed(t, rig)
	requireDocumentRoleSet(t, rig, "before the role is cleared", rig.Verification, "k1", "k2")
	rig.Exec(t, `update artifacts set role = null where id = $1`, rig.Verification)
	testserver.SettleOwed(t, rig)
	requireDocumentRoleSet(t, rig, "with the role cleared", rig.Verification, "k1", "k2")

	requireDocumentRoleMarks(t, rig, "the retirement of verification.md", true,
		documentRoleWrite(t, rig, `insert into artifact_retirements (artifact_id) values ($1)`, rig.Verification))
	testserver.SettleOwed(t, rig)
	requireDocumentRoleSet(t, rig, "once verification.md is retired", "")

	requireDocumentRoleMarks(t, rig, "the retirement of verification.md taken back", true,
		documentRoleWrite(t, rig, `delete from artifact_retirements where artifact_id = $1`, rig.Verification))
	testserver.SettleOwed(t, rig)
	requireDocumentRoleSet(t, rig, "once the retirement is taken back", rig.Verification, "k1", "k2")
}

// If this test fails because it is brittle, delete it.
func TestARetirementThatChangesNoVerificationDocumentMarksNone(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	notes := uploadDocumentRoleNotes(t, rig, documentRoleNotes)
	requireDocumentRoleMarks(t, rig, "the retirement of notes.md", false,
		documentRoleWrite(t, rig, `insert into artifact_retirements (artifact_id) values ($1)`, notes))
	requireDocumentRoleMarks(t, rig, "the retirement of notes.md taken back", false,
		documentRoleWrite(t, rig, `delete from artifact_retirements where artifact_id = $1`, notes))
	rig.Exec(t, `insert into artifact_retirements (artifact_id) values ($1)`, rig.Verification)
	requireDocumentRoleMarks(t, rig, "a write of the Verification document's retirement's row-security keys alone", false,
		documentRoleWrite(t, rig, `update artifact_retirements set project_key = project_key, owner = owner, parties = parties where artifact_id = $1`, rig.Verification))
}

// If this test fails because it is brittle, delete it.
func TestARetirementBesideARoleWriteInFlightLeavesAMarkOfItsOwn(t *testing.T) {
	t.Parallel()
	for _, retirement := range []struct{ name, before, write string }{
		{"the retirement of verification.md", "", `insert into artifact_retirements (artifact_id) values ($1)`},
		{"the end of the retirement of verification.md", `insert into artifact_retirements (artifact_id) values ($1)`,
			`delete from artifact_retirements where artifact_id = $1`},
	} {
		t.Run(retirement.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
			rig.Exec(t, `update artifacts set role = 'plan' where id = $1`, rig.Verification)
			if retirement.before != "" {
				rig.Exec(t, retirement.before, rig.Verification)
			}
			role, err := rig.Database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the role write: %v", err)
			}
			defer role.Rollback(ctx)
			if _, err := role.Exec(ctx, `update artifacts set role = null where id = $1`, rig.Verification); err != nil {
				t.Fatalf("clear the role of verification.md: %v", err)
			}
			retire, err := rig.Database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin %s: %v", retirement.name, err)
			}
			defer retire.Rollback(ctx)
			pid := retire.Conn().PgConn().PID()
			written := make(chan error, 1)
			go func() {
				_, err := retire.Exec(ctx, retirement.write, rig.Verification)
				written <- err
			}()
			var writeErr error
			ended := testwait.Until(t, retirement.name+" to queue behind the role write in flight, or to end", func() (bool, bool) {
				select {
				case writeErr = <-written:
					return true, true
				default:
				}
				queued, err := storetest.QueuedBehind(ctx, role, pid)
				if err != nil {
					writeErr = err
					return true, true
				}
				return false, queued
			})
			if err := role.Commit(ctx); err != nil {
				t.Fatalf("commit the role write: %v", err)
			}
			if !ended {
				writeErr = <-written
			}
			if writeErr != nil {
				t.Fatalf("%s: %v", retirement.name, writeErr)
			}
			marks, _ := documentRoleScopeMarks(t, rig)
			if err := retire.Commit(ctx); err != nil {
				t.Fatalf("commit %s: %v", retirement.name, err)
			}
			if after, _ := documentRoleScopeMarks(t, rig); after <= marks {
				t.Errorf("%s, which committed after a role write in flight left verification.md no role, left %d check scope marks of %s, from %d, want a mark of its own",
					retirement.name, after, rig.Issue, marks)
			}
		})
	}
}

// The removal route removes an empty document that plays no role: where an older build left the
// issue's verification.md no role, that removal ends the issue's Verification document. The route
// that makes a document refuses the name verification.md, so the test writes that row's slug itself.
// If this test fails because it is brittle, delete it.
func TestARemovalOfAVerificationDocumentWithNoRoleMarksItsIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, "")
	document := apitest.EmptyDocument(t, rig.Handler, rig.Issue, "Scratch").ID
	testserver.AwaitSettledDocuments(t, rig.Database)
	rig.Exec(t, `update artifacts set slug = 'verification-md', role = null where id = $1`, document)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	testserver.SettleOwed(t, rig)
	requireDocumentRoleSet(t, rig, "while the empty verification.md is the Verification document", document)

	requireDocumentRoleMarks(t, rig, "the removal of the empty verification.md", true, func() {
		t.Helper()
		if answer := apitest.RemoveDocument(t, rig.Handler, document); answer.Code != http.StatusNoContent {
			t.Fatalf("remove the empty verification.md: status=%d body=%s", answer.Code, answer.Body.String())
		}
	})
	testserver.SettleOwed(t, rig)
	requireDocumentRoleSet(t, rig, "once verification.md is removed", "")
}
