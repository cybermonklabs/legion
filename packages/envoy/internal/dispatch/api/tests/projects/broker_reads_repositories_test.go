//go:build testhooks

package projects_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func TestTheBrokersProjectRepositoriesClientReadsThisRoute(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := projectRepositoriesServer(t, issuer, apitest.ProjectRepositoryReader)
	seedPrivateProjectIssues(t, rig.Handler, rig.Database)
	apitest.CreateTestProject(t, rig.Handler, "EMPTY")
	read := func(caller, token, project string, reads any) apitest.BrokerExchange {
		path := "/api/v2/access/projects/" + project + "/repositories"
		return apitest.BrokerExchangeOf(t, caller, path, apitest.AgentRequest(t, rig.Handler, http.MethodGet, path, nil, token), reads)
	}
	type refusal struct {
		Code string `json:"code"`
	}
	const reader, unlisted = "project-repository-reader", "unlisted-service"
	readerToken := issuer.MintAs(t, apitest.ProjectRepositoryReader)

	apitest.HoldBrokerExchanges(t, "packages/envoy/internal/cipher/projectrepos/testdata/dispatch-answers.json",
		// The broker refuses an answer with a member that it does not know, so the sample holds the
		// whole of each list.
		read(reader, readerToken, "PRIV", nil),
		read(reader, readerToken, "EMPTY", nil),
		read(reader, readerToken, "GONE", &refusal{}),
		read(unlisted, issuer.MintMethod(t, apitest.ServiceTokenAudience), "PRIV", &refusal{}),
	)
}
