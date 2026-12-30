//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Each read sends a batch on a transaction or, at a cut, one that prepares nothing. On a request
// pool it answers a reader of one project as it answers them on the system pool.
func TestTheBatchedReadsAnswerOnARequestPool(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	seen := rig.Issue(t, apitest.BrokerTestProject, "An issue that its reader sees", nil)
	unseen := rig.Issue(t, apitest.PrivateTestProject, "An issue of another project", nil)
	asks := map[string]string{}
	for _, issue := range []string{seen, unseen} {
		asks[issue] = apitest.DecodeBody[model.Ask](t, apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
			"question": "Which way for " + issue + "?", "asked_of": apitest.UnlistedPerson, "actor": apitest.SessionActor(),
		})).ID
		apitest.SessionComment(t, rig.Handler, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "It is urgent.", "ask_id": asks[issue]})
	}
	root := apitest.CreateThreadComment(t, rig.Handler, seen, map[string]any{"body": "The first remark.\n\nThe second one."}, apitest.UnlistedPerson).ID
	apitest.SessionComment(t, rig.Handler, "/api/v1/issues/"+seen+"/comments", map[string]any{"body": "Agreed.", "reply_to": root})
	testserver.AwaitBackgroundWrites(t, rig.Served)
	rig.MakePrivate(t)
	past := apitest.DatabaseCut(t, rig.Database)

	who := model.Actor{Kind: "user", ID: apitest.UnlistedPerson, Credential: core.PersonCredentialForTest, Proven: true}
	viewer, err := access.Resolve(t.Context(), rig.Database.Pool, who)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(viewer.Sees, []string{apitest.BrokerTestProject}) || access.SeesEveryRow(viewer) {
		t.Fatalf("the reader sees %+v, want %s alone", viewer, apitest.BrokerTestProject)
	}
	who.Viewer = &viewer
	owner, requests := rig.Deps, rig.Deps
	owner.Store, requests.Store = rig.Database, storetest.Request(t, rig.Database)
	system, request := testserver.DirectServer(owner), testserver.DirectServer(requests)
	handled := func(handler func(*api.ServerForTest) http.HandlerFunc, path, id string) func(context.Context, *api.ServerForTest) string {
		return func(ctx context.Context, served *api.ServerForTest) string {
			asked := httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx)
			asked.SetPathValue("id", id)
			response := httptest.NewRecorder()
			handler(served)(response, core.AdmitCallerForTest(asked, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: who, Human: true})))
			if response.Code != http.StatusOK {
				t.Errorf("GET %s: %d %s", path, response.Code, response.Body)
			}
			return response.Body.String()
		}
	}
	thread := func(blocks bool) func(context.Context, *api.ServerForTest) string {
		return func(ctx context.Context, served *api.ServerForTest) string {
			read, of, err := api.ServerReadCommentThreadForTest(served, ctx, who, root, *api.NewCommentThreadOptionsForTest(api.CommentThreadOptionsFieldsForTest{V2: true, IncludeBlocks: blocks}))
			if err != nil {
				t.Errorf("read the comment: %v", err)
				return ""
			}
			answer, err := json.Marshal(map[string]any{"thread": read, "blocks": of})
			if err != nil {
				t.Fatal(err)
			}
			return string(answer)
		}
	}
	clock := regexp.MustCompile(`"as_of":"[^"]*",?`)
	for _, read := range []struct {
		name    string
		answer  func(context.Context, *api.ServerForTest) string
		holds   string
		present bool
	}{
		{"an ask", handled(func(s *api.ServerForTest) http.HandlerFunc { return api.ServerGetAskFuncForTest(s) }, "/api/v1/asks/"+asks[seen], asks[seen]), asks[seen], false},
		{"the Inbox", handled(func(s *api.ServerForTest) http.HandlerFunc { return api.ServerListInboxFuncForTest(s) }, "/api/v1/inbox?assignee=me", ""), asks[seen], false},
		{"the reader's threads", handled(func(s *api.ServerForTest) http.HandlerFunc { return api.ServerListMyRepliesFuncForTest(s) }, "/api/v1/me/replies?state=inbox", ""), root, true},
		{"a comment", thread(false), root, false},
		{"a comment with its blocks", thread(true), "The second one.", true},
	} {
		for when, cut := range map[string]bool{"now": false, "at a past time": true} {
			if cut && read.present {
				continue
			}
			t.Run(read.name+" "+when, func(t *testing.T) {
				held := core.WithReadViewerForTest(t.Context(), core.NewLazyViewerForTest(core.LazyViewerFieldsForTest{Caller: who, Viewer: viewer, Held: true}))
				ctx := store.WithViewer(held, store.Viewer{Person: viewer.Person, Sees: viewer.Sees})
				if cut {
					ctx = asof.WithCut(ctx, past)
				}
				want, got := clock.ReplaceAllString(read.answer(ctx, system), ""), clock.ReplaceAllString(read.answer(ctx, request), "")
				if got != want {
					t.Errorf("the request pool answers\n%s\nthe system pool\n%s", got, want)
				}
				if !strings.Contains(got, read.holds) || strings.Contains(got, asks[unseen]) || strings.Contains(got, unseen) {
					t.Errorf("the answer holds %s: %t, and it names the other project's issue: %t\n%s",
						read.holds, strings.Contains(got, read.holds), strings.Contains(got, unseen), got)
				}
			})
		}
	}
}
