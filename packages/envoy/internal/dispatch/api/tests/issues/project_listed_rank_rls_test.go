//go:build testhooks

package issues_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestAPrivateProjectsDeliveryRankNeedsItsPersonAndItsList(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.ListedPerson, "full", apitest.PrivateTestProject)
	lower := rig.Issue(t, apitest.PrivateTestProject, "The lower listed candidate", nil)
	higher := rig.Issue(t, apitest.PrivateTestProject, "The higher listed candidate", nil)
	if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": apitest.OtherTestProject, "name": "Unlisted Private"}); created.Code != http.StatusCreated {
		t.Fatalf("create second private project: %d %s", created.Code, created.Body)
	}
	hidden := rig.Issue(t, apitest.OtherTestProject, "An unlisted lender", map[string]any{"blocked_by": []string{lower}})
	for key, rank := range map[string]string{lower: "z", higher: "m", hidden: "a"} {
		apitest.SetBoardRank(t, rig.Database, key, rank)
	}
	rig.MakePrivate(t)
	apitest.AccessWrite(t, rig.Database, "make the unlisted lender's project private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, rig.Deps.Events, apitest.OtherTestProject, model.ProjectPrivate, model.Actor{Kind: "user", ID: apitest.BrokerTestPerson})
		return err
	})
	token := rig.NamingTokenOf(apitest.ListedPerson)
	deps := rig.Deps
	deps.Store, deps.System = storetest.RequestAsOwner(t, rig.Database), rig.Database
	if deps.MergeBot != nil {
		deps.MergeBot = mergebotstore.New(deps.Store.Pool)
	}
	mux := http.NewServeMux()
	ownerServer := api.RegisterForTest(mux, t.Context(), deps)
	testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, ownerServer) })
	path := "/api/v2/projects/" + apitest.PrivateTestProject + "/delivery-rank"
	body := api.DeliveryRankRequestForTest{Returned: []string{}, Starting: []string{lower, higher}, Holding: []string{lower}, Waiting: []string{higher}}
	want := apitest.ServeAnswer(t, mux, rig.Caller.Presenting(t, http.MethodPost, path, token, body))
	got := rig.Send(t, token, http.MethodPost, path, body)
	testserver.RequireDeliveryRank(t, want, apitest.PrivateTestProject, []deliveryrank.BandEntries{{Band: deliveryrank.All, Returned: []string{}, Starting: []string{higher, lower}}})
	answer := testserver.RequireDeliveryRank(t, got, apitest.PrivateTestProject, []deliveryrank.BandEntries{{Band: deliveryrank.All, Returned: []string{}, Starting: []string{higher, lower}}})
	if !reflect.DeepEqual(apitest.DeliveryRankBodyWithoutTime(t, got), apitest.DeliveryRankBodyWithoutTime(t, want)) {
		t.Fatalf("the listed person's rank differs between the request role and the owner:\nrequest %s\nowner %s", got.Body, want.Body)
	}
	if _, read := answer.ReadSet.Issues[hidden]; read || answer.HiddenInputs {
		t.Fatalf("rank read a lender of a project that its person does not see: %+v", answer)
	}
	for _, key := range []string{hidden, "PRIV-999999"} {
		invalid := api.DeliveryRankRequestForTest{Returned: []string{}, Starting: []string{key}}
		owner := apitest.ServeAnswer(t, mux, rig.Caller.Presenting(t, http.MethodPost, path, token, invalid))
		request := rig.Send(t, token, http.MethodPost, path, invalid)
		for _, answer := range []*httptest.ResponseRecorder{owner, request} {
			if answer.Code != http.StatusOK {
				t.Fatalf("candidate %s refused with %d %s, want 200 RANK_INPUT_MISSING", key, answer.Code, answer.Body)
			}
			unread := apitest.DecodeStrict[api.DeliveryRankUnreadForTest](t, answer)
			if unread.Project != apitest.PrivateTestProject || unread.Unread.Code != deliveryrank.RankInputMissing || unread.Unread.Reason == "" || unread.ReadAt.IsZero() {
				t.Fatalf("candidate %s lost its complete missing-input answer: %s", key, answer.Body)
			}
		}
		if !reflect.DeepEqual(apitest.DeliveryRankBodyWithoutTime(t, request), apitest.DeliveryRankBodyWithoutTime(t, owner)) {
			t.Fatalf("candidate %s changed its hidden/missing refusal: request %s, owner %s", key, request.Body, owner.Body)
		}
	}

	unlisted := rig.NamingTokenOf(apitest.UnlistedPerson)
	for _, version := range []string{"v1", "v2"} {
		rank := func(project string) *httptest.ResponseRecorder {
			return rig.Send(t, unlisted, http.MethodPost, "/api/"+version+"/projects/"+project+"/delivery-rank", body)
		}
		refused, missing := rank(apitest.PrivateTestProject), rank(apitest.MissingProject)
		if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusForbidden || code != apicode.ProjectScope.Name() {
			t.Errorf("%s: the unlisted person's token ranks the private project's issues by their right keys: %d %s, want 403 %s", version, refused.Code, refused.Body, apicode.ProjectScope.Name())
		}
		if differences := apitest.AnswerDifferences(refused, missing, strings.NewReplacer(apitest.MissingProject, apitest.PrivateTestProject)); len(differences) != 0 {
			t.Errorf("%s: a private project's delivery rank by the unlisted person's token %s", version, strings.Join(differences, "; "))
		}
	}
}
