//go:build testhooks

package rest_test

import (
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAStatusChangeDryRunAnswersTheCloseChecks(t *testing.T) {
	fillWriteMatrixAlone(t, "issues")
	t.Parallel()
	rig := newWriteMatrixRig(t, writeMatrixFamilies["issues"], "person-broker")
	for _, row := range []issuePatchRow{
		{name: "a dry run whose repository moves the basis of its checks", issue: matrixUnruledIssue(matrixUnruledBasisMoves),
			body: map[string]any{"status": "done", "dry_run": true, "repo": matrixElsewhereRepo},
			want: apitest.CallAnswers(http.StatusConflict, "ISSUE_CLOSE_BASIS_CHANGED")},
		{name: "a dry run of a merged issue whose check has no result", issue: matrixUnruledIssue(matrixUnruledChecksStatusChange),
			body: map[string]any{"status": "done", "dry_run": true},
			want: apitest.CallAnswers(http.StatusConflict, apitest.CloseCheckNotPassing)},
		{name: "a dry run that closes a merged child whose check has no result", issue: matrixUnruledIssue(matrixUnruledChecksParent),
			body: map[string]any{"status": "done", "dry_run": true, "include_children": true},
			want: apitest.CallAnswers(http.StatusConflict, apitest.CloseCheckNotPassing)},
		{name: "a dry run of a merged issue whose check passes", issue: matrixUnruledIssue(matrixUnruledPassingStatusChange),
			body: map[string]any{"status": "done", "dry_run": true},
			want: apitest.CallAnswers(http.StatusOK, "")},
		{name: "a dry run of a merged issue whose check cannot be read", issue: matrixUnruledIssue(matrixUnruledUnreadStatusChange),
			body: map[string]any{"status": "done", "dry_run": true},
			want: apitest.CallAnswers(http.StatusServiceUnavailable, apitest.CloseCheckUnreadable)},
		{name: "a dry run of an issue with a check and no merged pull request", issue: matrixUnruledIssue(matrixUnruledUnmergedStatusChange),
			body: map[string]any{"status": "done", "dry_run": true},
			want: apitest.CallAnswers(http.StatusOK, "")},
	} {
		row.Run(t, rig)
	}
}

type unsettledCloseRow struct {
	issuePatchRow
	edit  string
	ahead *int
}

func newUnsettledMatrixRig(t *testing.T) writeMatrixRig {
	t.Helper()
	family := writeMatrixFamilies["issues"]
	serving := family.options
	family.options = func(t *testing.T) testserver.TestServerOptions {
		options := serving(t)
		options.Settle, options.BrowserPeers = apitest.PastTheRun, true
		return options
	}
	return newWriteMatrixRig(t, family, "person-broker")
}

func (row unsettledCloseRow) Run(t *testing.T, rig writeMatrixRig) {
	t.Helper()
	read := func() model.Issue {
		answer := rig.Serve(rig.class.Request(t, http.MethodGet, "/api/v1/issues/"+row.issue, nil))
		apitest.RequireTaken(t, row.name+": read "+row.issue, answer, http.StatusOK)
		return apitest.DecodeBody[model.Issue](t, answer)
	}
	if row.edit != "" {
		apitest.WriteBrowserDocument(t, rig.Deps.Docs.(*docs.Service), read().PrimaryArtifactID, row.edit)
		testwait.Until(t, row.name+": the row of the settlement that "+row.issue+" owes", func() (bool, bool) {
			var owed bool
			if err := rig.Database.Pool.QueryRow(t.Context(), `
				select exists (select from doc_settlements_pending p join artifacts a on a.id = p.artifact_id where a.issue_key = $1)
			`, row.issue).Scan(&owed); err != nil {
				t.Fatalf("%s: read the settlement that %s owes: %v", row.name, row.issue, err)
			}
			return owed, owed
		})
	}
	if row.ahead != nil {
		row.body["expected_sequence"] = read().LastSeq + *row.ahead
	}
	row.issuePatchRow.Run(t, rig)
}

const unsettledEdit = "An edit no version holds yet.\n"

func TestAnUpdateThatClosesAtOrPastTheCurrentSequence(t *testing.T) {
	fillWriteMatrixAlone(t, "issues")
	t.Parallel()
	const changed, moves = "ISSUE_CHANGED", "ISSUE_CLOSE_BASIS_CHANGED"
	rig := newUnsettledMatrixRig(t)
	for _, row := range []unsettledCloseRow{
		{edit: unsettledEdit, ahead: new(0), issuePatchRow: issuePatchRow{name: "the current sequence, an edit pending", issue: matrixIssue(matrixRenamed),
			body: map[string]any{"status": "done"}, want: apitest.CallAnswers(http.StatusConflict, changed)}},
		{ahead: new(0), issuePatchRow: issuePatchRow{name: "the current sequence, no edit pending", issue: matrixIssue(matrixPriorityTwo),
			body: map[string]any{"status": "done"}, want: apitest.CallAnswers(http.StatusOK, "")}},
		{edit: unsettledEdit, ahead: new(1), issuePatchRow: issuePatchRow{name: "the sequence the settlement reaches", issue: matrixIssue(matrixFreeClaim),
			body: map[string]any{"status": "done"}, want: apitest.CallAnswers(http.StatusOK, "")}},
		{ahead: new(1), issuePatchRow: issuePatchRow{name: "a sequence past the current one, no edit pending", issue: matrixIssue(matrixMoved),
			body: map[string]any{"status": "done"}, want: apitest.CallAnswers(http.StatusConflict, changed)}},
		{edit: unsettledEdit, ahead: new(-1), issuePatchRow: issuePatchRow{name: "a stale sequence", issue: matrixIssue(matrixLabelCap),
			body: map[string]any{"status": "done"}, want: apitest.CallAnswers(http.StatusConflict, changed)}},
		{edit: unsettledEdit, ahead: new(0), issuePatchRow: issuePatchRow{name: "the current sequence, the checks' basis moved", issue: matrixUnruledIssue(matrixUnruledBasisMoves),
			body: map[string]any{"status": "done", "repo": matrixElsewhereRepo}, want: apitest.CallAnswers(http.StatusConflict, moves)}},
		{ahead: new(1), issuePatchRow: issuePatchRow{name: "a sequence past the current one, the checks' basis moved", issue: matrixUnruledIssue(matrixUnruledBasisMoves),
			body: map[string]any{"status": "done", "repo": matrixElsewhereRepo}, want: apitest.CallAnswers(http.StatusConflict, changed)}},
		{ahead: new(0), issuePatchRow: issuePatchRow{name: "the current sequence, a parent at the depth cap", issue: matrixIssue(matrixAssigned),
			body: map[string]any{"status": "done", "parent": matrixIssue(matrixDeepBottom)}, want: apitest.CallAnswers(http.StatusConflict, "PARENT_TOO_DEEP")}},
		{ahead: new(0), issuePatchRow: issuePatchRow{name: "the current sequence, its own child as its parent", issue: matrixIssue(matrixDeepRoot),
			body: map[string]any{"status": "done", "parent": matrixIssue(matrixDeepRoot + 1)}, want: apitest.CallAnswers(http.StatusConflict, "ISSUE_CYCLE")}},
		{ahead: new(0), issuePatchRow: issuePatchRow{name: "the current sequence of a closed issue", issue: matrixIssue(matrixClosed),
			body: map[string]any{"status": "done"}, want: apitest.CallAnswers(http.StatusConflict, "ISSUE_CLOSED")}},
		{ahead: new(1), issuePatchRow: issuePatchRow{name: "a sequence past the current one of a closed issue", issue: matrixIssue(matrixClosed),
			body: map[string]any{"status": "done"}, want: apitest.CallAnswers(http.StatusConflict, changed)}},
	} {
		row.Run(t, rig)
	}
}

func TestAStatusChangeToDoneAtTheCurrentSequence(t *testing.T) {
	fillWriteMatrixAlone(t, "issues")
	t.Parallel()
	const changed, conflict = "ISSUE_CHANGED", "PARENT_STATUS_CONFLICT"
	rig := newUnsettledMatrixRig(t)
	for _, row := range []unsettledCloseRow{
		{edit: unsettledEdit, ahead: new(0), issuePatchRow: issuePatchRow{name: "the current sequence, an edit pending", issue: matrixIssue(matrixAssigned),
			body: map[string]any{"status": "done", "include_children": true}, want: apitest.CallAnswers(http.StatusConflict, changed)}},
		{edit: unsettledEdit, ahead: new(0), issuePatchRow: issuePatchRow{name: "the current sequence, a child unlinked and an edit pending", issue: matrixIssue(matrixUnlinkParent),
			body: map[string]any{"status": "done", "unlink_children": true}, want: apitest.CallAnswers(http.StatusConflict, changed)}},
		{ahead: new(0), issuePatchRow: issuePatchRow{name: "the current sequence, no edit pending", issue: matrixIssue(matrixCascadeParent),
			body: map[string]any{"status": "done", "include_children": true}, want: apitest.CallAnswers(http.StatusOK, "")}},
		{edit: unsettledEdit, ahead: new(1), issuePatchRow: issuePatchRow{name: "the sequence the settlement would reach", issue: matrixIssue(matrixFreeClaim),
			body: map[string]any{"status": "done", "include_children": true}, want: apitest.CallAnswers(http.StatusConflict, changed)}},
		{edit: unsettledEdit, ahead: new(0), issuePatchRow: issuePatchRow{name: "a dry run at the current sequence", issue: matrixIssue(matrixRenamed),
			body: map[string]any{"status": "done", "dry_run": true}, want: apitest.CallAnswers(http.StatusOK, "")}},
		{edit: unsettledEdit, ahead: new(0), issuePatchRow: issuePatchRow{name: "the current sequence, an open child its caller may not read", issue: matrixIssue(matrixPrivateChildParent),
			body: map[string]any{"status": "done", "include_children": true}, want: apitest.CallAnswers(http.StatusConflict, conflict)}},
	} {
		row.Run(t, rig)
	}
}

func TestAStatusChangeThatIncludesChildrenClosesThem(t *testing.T) {
	fillWriteMatrixAlone(t, "issues")
	t.Parallel()
	rig := newWriteMatrixRig(t, writeMatrixFamilies["issues"], "person-broker")
	parent, child := matrixIssue(matrixCascadeParent), matrixIssue(matrixCascadeChild)
	if open := apitest.CountRows(t, rig.Database, `select count(*) from issues where key = $1 and parent_key = $2 and closed_at is null`, child, parent); open != 1 {
		t.Fatalf("%s has %d open children, want %s alone", parent, open, child)
	}
	issuePatchRow{name: "a close with its children and no sequence", issue: parent,
		body: map[string]any{"status": "done", "include_children": true}, want: apitest.CallAnswers(http.StatusOK, "")}.Run(t, rig)
	for _, key := range []string{parent, child} {
		read := rig.Serve(rig.class.Request(t, http.MethodGet, "/api/v1/issues/"+key, nil))
		apitest.RequireTaken(t, "read "+key, read, http.StatusOK)
		if issue := apitest.DecodeBody[model.Issue](t, read); issue.ClosedAt == nil || issue.Status != "done" {
			t.Errorf("the close left %s at %s, want done", key, issue.Status)
		}
	}
}

func TestACloseThatOwesASettlementResolvesTheAskItOpens(t *testing.T) {
	fillWriteMatrixAlone(t, "issues")
	t.Parallel()
	const firstAsk = `:::ask{#first-ask urgency="low" multiple="false"}` + "\nWhich key do we rotate first?\n:::\n"
	for _, body := range []map[string]any{{"status": "done"}, {"status": "done", "include_children": true}} {
		for _, row := range []unsettledCloseRow{
			{issuePatchRow: issuePatchRow{name: "no settlement owed"}},
			{edit: firstAsk, issuePatchRow: issuePatchRow{name: "a settlement owed that opens the first ask"}},
		} {
			row.issue, row.body, row.want = matrixIssue(matrixRenamed), maps.Clone(body), apitest.CallAnswers(http.StatusOK, "")
			rig := newUnsettledMatrixRig(t)
			row.Run(t, rig)
			var states []string
			if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(state), '{}') from asks where issue_key = $1`, row.issue).Scan(&states); err != nil {
				t.Fatalf("%s with %v: read the asks of %s: %v", row.name, body, row.issue, err)
			}
			want := []string{}
			if row.edit != "" {
				want = []string{"resolved"}
			}
			if !slices.Equal(states, want) {
				t.Errorf("%s with %v: the close left the asks of %s %v, want %v", row.name, body, row.issue, states, want)
			}
		}
	}
}

func TestACloseThatNamesAParentIsRefusedForTheParent(t *testing.T) {
	fillWriteMatrixAlone(t, "issues")
	t.Parallel()
	rig := newWriteMatrixRig(t, writeMatrixFamilies["issues"], "person-broker")
	taken := apitest.CallAnswers(http.StatusOK, "")
	for _, each := range []struct {
		name, issue     string
		parent          any
		update, preview apitest.CallWant
	}{
		{"a parent at the depth cap", matrixIssue(matrixAssigned), matrixIssue(matrixDeepBottom), apitest.CallAnswers(http.StatusConflict, "PARENT_TOO_DEEP"), apitest.CallAnswers(http.StatusConflict, "PARENT_TOO_DEEP")},
		{"its own child", matrixIssue(matrixDeepRoot), matrixIssue(matrixDeepRoot + 1), apitest.CallAnswers(http.StatusConflict, "ISSUE_CYCLE"), apitest.CallAnswers(http.StatusConflict, "PARENT_STATUS_CONFLICT")},
		{"itself", matrixIssue(matrixAssigned), matrixIssue(matrixAssigned), apitest.CallAnswers(http.StatusBadRequest, "PARENT_INPUT"), taken},
		{"a parent no issue has", matrixIssue(matrixAssigned), matrixIssue(999), apitest.CallAnswers(http.StatusBadRequest, "PARENT_INPUT"), taken},
		{"a parent its caller may not read", matrixIssue(matrixAssigned), matrixIssuesPrivate + "-1", apitest.CallAnswers(http.StatusBadRequest, "PARENT_INPUT"), taken},
		{"no parent", matrixIssue(matrixAssigned), nil, taken, taken},
	} {
		issuePatchRow{name: "a dry run of a close under " + each.name, issue: each.issue,
			body: map[string]any{"status": "done", "dry_run": true, "parent": each.parent}, want: each.preview}.Run(t, rig)
		issuePatchRow{name: "an update that closes under " + each.name, issue: each.issue,
			body: map[string]any{"status": "done", "parent": each.parent}, want: each.update}.Run(t, rig)
	}
}

type issuePatchRow struct {
	name, issue string
	body        map[string]any
	want        apitest.CallWant
}

func (row issuePatchRow) Run(t *testing.T, rig writeMatrixRig) {
	t.Helper()
	call := rig.SendCall(t, rig.class, http.MethodPatch, "/api/v2/issues/{key}", "/api/v2/issues/"+row.issue, row.body)
	apitest.RequireCall(t, row.name, call, row.want)
}
