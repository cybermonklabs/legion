//go:build testhooks

package going_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func TestAnAnswersLinkReadsTheAsksItNames(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	type asked struct {
		ID       string `json:"id"`
		IssueKey string `json:"issue_key"`
		Question string `json:"question"`
	}
	asks := map[string]asked{}
	for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject} {
		issue := rig.Issue(t, project, "The tents of "+project, nil)
		response := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which tents does " + project + " take?"})
		apitest.RequireTaken(t, "ask on "+issue, response, http.StatusCreated)
		asks[project] = apitest.DecodeBody[asked](t, response)
	}
	rig.MakePrivate(t)
	for reader := range map[string][]string{
		apitest.BrokerTestPerson: {apitest.BrokerTestProject, apitest.PrivateTestProject},
		apitest.UnlistedPerson:   {apitest.BrokerTestProject},
	} {
		actor := model.Actor{Kind: "user", ID: reader, Credential: core.PersonCredentialForTest, Proven: true}
		viewer, err := api.ServerViewerOfForTest(rig.Served, t.Context(), actor)
		if err != nil {
			t.Fatalf("read what %s may see: %v", reader, err)
		}
		items := going.NewGoingAnswerItemsForTest(core.GoingAnswerItemsFieldsForTest{Ctx: core.WithHeldViewerForTest(t.Context(), viewer), Q: rig.Database.Pool,
			Reader: refs.VisibilityArg(actor), Sees: access.VisibilityArgument(viewer)})
		public := asks[apitest.BrokerTestProject]
		if written, found := items.ItemText("ask", public.IssueKey, public.ID); going.GoingAnswerItemsErrForTest(items) != nil || !found || written != public.Question {
			t.Errorf("a link of %s to the ask on %s reads %q, %t, %v, want its question", reader, public.IssueKey, written, found, going.GoingAnswerItemsErrForTest(items))
		}
		if written, found := items.ItemText("ask", public.IssueKey, apitest.MissingResult); going.GoingAnswerItemsErrForTest(items) != nil || found {
			t.Errorf("a link of %s to an ask that does not exist reads %q, %t, %v, want none", reader, written, found, going.GoingAnswerItemsErrForTest(items))
		}
	}
}
