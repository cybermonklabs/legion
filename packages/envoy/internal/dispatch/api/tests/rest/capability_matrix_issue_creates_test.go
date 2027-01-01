//go:build testhooks

package rest_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const (
	matrixIssueCreatesPrivate = "MXICP"
	matrixIssueCreatesParent  = matrixIssueCreatesPrivate + "-1"
)

var _ = registerCapabilityMatrixFamily(capabilityMatrixFamily{
	name:    "issue-creates",
	private: matrixIssueCreatesPrivate,
	fill:    fillCapabilityMatrixIssueCreates,
	cases:   capabilityMatrixIssueCreatesCases,
	tests:   []func(*testing.T){TestCapabilityMatrixIssueCreates1, TestCapabilityMatrixIssueCreates2},
})

var matrixRestrictedCreate = new(apitest.WantDenied("RESTRICTED_MEMBER"))

func TestCapabilityMatrixIssueCreates1(t *testing.T) {
	fillCapabilityMatrixAlone(t, "issue-creates")
	t.Parallel()
	runCapabilityMatrix(t, "issue-creates")
}

func TestCapabilityMatrixIssueCreates2(t *testing.T) {
	fillCapabilityMatrixAlone(t, "issue-creates")
	t.Parallel()
	runCapabilityMatrix(t, "issue-creates")
}

func fillCapabilityMatrixIssueCreates(t *testing.T, fill capabilityMatrixFill) error {
	apitest.RequireTaken(t, "create project "+matrixIssueCreatesPrivate, fill.AsPerson(t, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": matrixIssueCreatesPrivate, "name": matrixIssueCreatesPrivate}), http.StatusCreated)
	if created := apitest.CreatedIssue(t, "file "+matrixIssueCreatesParent, fill.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": matrixIssueCreatesPrivate, "title": "An issue of a private project a create names", "force": true,
	})); created.Key != matrixIssueCreatesParent {
		return fmt.Errorf("filed %s, want %s", created.Key, matrixIssueCreatesParent)
	}
	apitest.AccessWrite(t, fill.database, "make "+matrixIssueCreatesPrivate+" private", func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
		if _, _, err := access.SetOwner(fill.ctx, tx, fill.deps.Events, matrixIssueCreatesPrivate, apitest.BrokerTestPerson, by); err != nil {
			return err
		}
		if _, _, err := access.SetVisibility(fill.ctx, tx, fill.deps.Events, matrixIssueCreatesPrivate, model.ProjectPrivate, by); err != nil {
			return err
		}
		return nil
	})
	return nil
}

var capabilityMatrixIssueCreatesCases = []capabilityMatrixCase{
	{tool: "dispatch_issue", state: "scoped-parent-in-a-private-project",
		policy:     map[string]any{"project": apitest.BrokerTestProject, "title": "A child of the private project's issue", "parent": matrixIssueCreatesParent, "force": true},
		want:       matrixIssuesWant(apitest.WantDenied("PARENT_INPUT"), matrixPrivateReaders(apitest.WantAllowed())),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "scoped-blocker-in-a-private-project",
		policy:     map[string]any{"project": apitest.BrokerTestProject, "title": "A create that waits on the private project's issue", "blocked_by": []any{matrixIssueCreatesParent}, "force": true},
		want:       matrixIssuesWant(apitest.WantDenied("BLOCKED_BY_INPUT"), matrixPrivateReaders(apitest.WantAllowed())),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "scoped-missing-parent",
		policy:     map[string]any{"project": apitest.BrokerTestProject, "title": "A create with a body reference", "parent": matrixIssueCreatesPrivate + "-999", "force": true},
		want:       matrixIssuesWant(apitest.WantDenied("PARENT_INPUT"), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "scoped-missing-blocker",
		policy:     map[string]any{"project": apitest.BrokerTestProject, "title": "A create with a body reference", "blocked_by": []any{matrixIssueCreatesPrivate + "-999"}, "force": true},
		want:       matrixIssuesWant(apitest.WantDenied("BLOCKED_BY_INPUT"), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "scoped-readable-parent",
		policy:     map[string]any{"project": apitest.BrokerTestProject, "title": "A create with a body reference", "parent": apitest.CapabilityTitled, "force": true},
		want:       matrixIssuesWant(apitest.WantAllowed(), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "scoped-readable-blocker",
		policy:     map[string]any{"project": apitest.BrokerTestProject, "title": "A create with a body reference", "blocked_by": []any{apitest.CapabilityTitled}, "force": true},
		want:       matrixIssuesWant(apitest.WantAllowed(), nil),
		restricted: matrixRestrictedCreate},
}
