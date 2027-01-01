//go:build testhooks

package rest_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	matrixIssueCreatesPrivate = "MXICP"
	matrixIssueCreatesParent  = matrixIssueCreatesPrivate + "-1"
)

var _ = registerWriteMatrixFamily(writeMatrixFamily{
	name:    "issue-creates",
	private: matrixIssueCreatesPrivate,
	fill:    fillWriteMatrixIssueCreates,
	cases:   writeMatrixIssueCreatesCases,
	tests:   []func(*testing.T){TestWriteMatrixIssueCreates1, TestWriteMatrixIssueCreates2},
})

var matrixRestrictedCreate = new(apitest.CallRefused("RESTRICTED_MEMBER"))

func TestWriteMatrixIssueCreates1(t *testing.T) {
	fillWriteMatrixAlone(t, "issue-creates")
	t.Parallel()
	runWriteMatrix(t, "issue-creates")
}

func TestWriteMatrixIssueCreates2(t *testing.T) {
	fillWriteMatrixAlone(t, "issue-creates")
	t.Parallel()
	runWriteMatrix(t, "issue-creates")
}

func fillWriteMatrixIssueCreates(t *testing.T, fill writeMatrixFill) error {
	apitest.RequireTaken(t, "create project "+matrixIssueCreatesPrivate, fill.AsPerson(t, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": matrixIssueCreatesPrivate, "name": matrixIssueCreatesPrivate}), http.StatusCreated)
	if created := apitest.CreatedIssue(t, "file "+matrixIssueCreatesParent, fill.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": matrixIssueCreatesPrivate, "title": "An issue of a private project a create names", "force": true,
	})); created.Key != matrixIssueCreatesParent {
		return fmt.Errorf("filed %s, want %s", created.Key, matrixIssueCreatesParent)
	}
	tx, err := fill.database.Pool.Begin(fill.ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(fill.ctx) }()
	by := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
	if _, _, err := access.SetOwner(fill.ctx, tx, fill.deps.Events, matrixIssueCreatesPrivate, apitest.BrokerTestPerson, by); err != nil {
		return err
	}
	if _, _, err := access.SetVisibility(fill.ctx, tx, fill.deps.Events, matrixIssueCreatesPrivate, model.ProjectPrivate, by); err != nil {
		return err
	}
	return tx.Commit(fill.ctx)
}

var writeMatrixIssueCreatesCases = []writeMatrixCase{
	{tool: "dispatch_issue", state: "scoped-parent-in-a-private-project",
		arguments:  map[string]any{"project": apitest.BrokerTestProject, "title": "A child of the private project's issue", "parent": matrixIssueCreatesParent, "force": true},
		want:       matrixIssuesWant(apitest.CallRefused("PARENT_INPUT"), matrixPrivateReaders(apitest.CallTaken())),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "scoped-blocker-in-a-private-project",
		arguments:  map[string]any{"project": apitest.BrokerTestProject, "title": "A create that waits on the private project's issue", "blocked_by": []any{matrixIssueCreatesParent}, "force": true},
		want:       matrixIssuesWant(apitest.CallRefused("BLOCKED_BY_INPUT"), matrixPrivateReaders(apitest.CallTaken())),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "scoped-missing-parent",
		arguments:  map[string]any{"project": apitest.BrokerTestProject, "title": "A create with a body reference", "parent": matrixIssueCreatesPrivate + "-999", "force": true},
		want:       matrixIssuesWant(apitest.CallRefused("PARENT_INPUT"), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "scoped-missing-blocker",
		arguments:  map[string]any{"project": apitest.BrokerTestProject, "title": "A create with a body reference", "blocked_by": []any{matrixIssueCreatesPrivate + "-999"}, "force": true},
		want:       matrixIssuesWant(apitest.CallRefused("BLOCKED_BY_INPUT"), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "scoped-readable-parent",
		arguments:  map[string]any{"project": apitest.BrokerTestProject, "title": "A create with a body reference", "parent": apitest.WriteIssueTitled, "force": true},
		want:       matrixIssuesWant(apitest.CallTaken(), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "scoped-readable-blocker",
		arguments:  map[string]any{"project": apitest.BrokerTestProject, "title": "A create with a body reference", "blocked_by": []any{apitest.WriteIssueTitled}, "force": true},
		want:       matrixIssuesWant(apitest.CallTaken(), nil),
		restricted: matrixRestrictedCreate},
}
