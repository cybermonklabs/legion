//go:build testhooks

package rest_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func TestTheJudgeReadsPublicDispatchWithAccessAccountsListed(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	public := f.rig.Issue(t, apitest.BrokerTestProject, "Public judge fixture", map[string]any{"spec": "# Public fixture\n\nThe model may read this.", "assignee": apitest.BrokerTestPerson})
	private := f.rig.Issue(t, apitest.PrivateTestProject, "Private judge fixture", map[string]any{"spec": "# Hidden fixture\n\nThe model must never see this.", "assignee": apitest.BrokerTestPerson})
	publicAsk := f.answeredAsk(t, public, "Public question?")
	privateAsk := f.answeredAsk(t, private, "Private question?")
	f.rig.MakePrivate(t)

	for _, path := range judgeFixturePaths(private, privateAsk) {
		apitest.RequireTaken(t, "owner reads "+path, f.rig.AsPerson(t, http.MethodGet, path, nil), http.StatusOK)
		f.expectStatus(t, f.judge, http.MethodGet, path, http.StatusNotFound)
	}

	judge := f.Class(judgeFixtureService)
	asJudge := func(path string, reads any) apitest.BrokerExchange {
		return apitest.BrokerExchangeOf(t, "judge", path, f.rig.Serve(judge.Request(t, http.MethodGet, path, nil)), reads)
	}
	account := f.issuer.MintMethod(t, apitest.ServiceTokenAudience)
	asAccount := func(path string, reads any) apitest.BrokerExchange {
		return apitest.BrokerExchangeOf(t, "project-access", path, apitest.AgentRequest(t, f.rig.Handler, http.MethodGet, path, nil, account), reads)
	}
	type issueRead struct {
		Key      string `json:"key"`
		Title    string `json:"title"`
		Status   string `json:"status"`
		Assignee string `json:"assignee"`
	}
	type textRead struct {
		Markdown *string `json:"markdown"`
	}
	type option struct {
		Label string `json:"label"`
	}
	type askRead struct {
		Ask struct {
			ID       string   `json:"id"`
			IssueKey *string  `json:"issue_key"`
			State    string   `json:"state"`
			Question string   `json:"question"`
			Options  []option `json:"options"`
			Answer   *struct {
				User     string   `json:"user"`
				Selected []string `json:"selected"`
				Text     *string  `json:"text"`
			} `json:"answer"`
		} `json:"ask"`
	}
	type personRead struct {
		MemberKind string `json:"member_kind"`
		Held       *bool  `json:"held"`
	}
	type projectRead struct {
		Visibility string `json:"visibility"`
		Visible    *bool  `json:"visible"`
	}
	const issues, asks, projects = "/api/v1/issues/", "/api/v1/asks/", "/api/v1/projects/"
	apitest.HoldBrokerExchanges(t, "packages/envoy/internal/cipher/judge/testdata/dispatch-answers.json",
		asJudge(issues+public, &issueRead{}),
		asJudge(issues+public+"/artifacts/spec/text", &textRead{}),
		asJudge(asks+publicAsk, &askRead{}),
		// Of a 404 the judge reads the status alone.
		asJudge(issues+private, &struct{}{}),
		asJudge(asks+privateAsk, &struct{}{}),
		asAccount("/api/v1/access/person?person="+apitest.BrokerTestPerson, &personRead{}),
		asAccount(projects+apitest.PrivateTestProject+"/membership", &projectRead{}),
		asAccount(projects+apitest.BrokerTestProject+"/membership", &projectRead{}),
	)
}
