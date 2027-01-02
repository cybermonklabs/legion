//go:build testhooks

package access_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// TestEachCallerChangesADeliveryOfACommentAsAtTheOlderAddresses takes and fails the delivery of a comment as each kind of caller,
// at the older address and, on a comment like it, at the address of its delivery. The two take the same callers and write the same
// rows and events. A caller who may not read the comment gets what an id of no comment gets.
func TestEachCallerChangesADeliveryOfACommentAsAtTheOlderAddresses(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	nobody := testserver.NewBrokerCaller(t)
	rig.Broker.Says("a-token-of-nobody", apitest.PersonlessAccountToken(nobody.Jkt))
	open := rig.Issue(t, apitest.BrokerTestProject, "Paint the quay", nil)
	private := rig.Issue(t, apitest.PrivateTestProject, "Paint the cellar", nil)
	rig.MakePrivate(t)
	target := "session:" + apitest.BrokerTestSession

	type sender func(method, path string, body any) *httptest.ResponseRecorder
	session := func(token string) sender {
		return func(method, path string, body any) *httptest.ResponseRecorder {
			return rig.Send(t, token, method, path, body)
		}
	}
	callers := []struct {
		name  string
		send  sender
		fails map[string]bool
	}{
		{"the author, signed in at a browser", func(method, path string, body any) *httptest.ResponseRecorder {
			return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, method, path, body, "", ""), apitest.BrokerTestPerson))
		}, nil},
		{"the session with a token of the open project", session(apitest.ScopedToken), map[string]bool{"an open comment": true}},
		{"the session with a token of the private project", session(apitest.NamingToken), map[string]bool{"a private comment": true}},
		{"another session, of a service account", func(method, path string, body any) *httptest.ResponseRecorder {
			return rig.Serve(nobody.Presenting(t, method, path, "a-token-of-nobody", body))
		}, nil},
		{"a caller who did not sign in", func(method, path string, body any) *httptest.ResponseRecorder {
			return rig.Serve(apitest.BrokerRequest(t, method, path, body, "", ""))
		}, nil},
	}
	changes := []struct {
		state, method, older string
		sent                 map[string]any
	}{
		{"accepted", http.MethodPut, "/deliveries/1/state", map[string]any{"state": "accepted"}},
		{"failed", http.MethodPost, "/replies", map[string]any{"attempt": 1, "error": "no tool"}},
	}
	kinds := []struct {
		name, issue string
		deleted     bool
	}{{"an open comment", open, false}, {"a private comment", private, false}, {"a deleted comment", open, true}}
	create := func(issue string, deleted bool) string {
		post := testserver.CreatedID(t, rig.AsPerson(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments",
			map[string]any{"body": "Is it dry?", "mentions": []map[string]any{{"target": target, "delivery": "btw"}}}))
		testserver.AwaitIntentsSettled(t, rig.Database, post)
		if deleted {
			apitest.WantStatus(t, "delete a comment", rig.AsPerson(t, http.MethodDelete, "/api/v2/comments/"+post, nil), http.StatusOK)
		}
		return post
	}
	for _, caller := range callers {
		t.Run(caller.name, func(t *testing.T) {
			for _, kind := range kinds {
				for _, change := range changes {
					what := change.state + " of " + kind.name
					atOlder, atDelivery := create(kind.issue, kind.deleted), create(kind.issue, kind.deleted)
					body := map[string]any{"attempt": 1}
					maps.Copy(body, change.sent)
					body["state"] = change.state
					before := deliveryWritten(t, rig, atDelivery)
					older := caller.send(change.method, "/api/v2/comments/"+atOlder+change.older, change.sent)
					answer := caller.send(http.MethodPatch, "/api/v2/deliveries/"+displaymodel.DeliveryID(atDelivery, target), body)
					was, is := deliveryWritten(t, rig, atOlder), deliveryWritten(t, rig, atDelivery)
					if was != is {
						t.Errorf("%s: the older address left\n%s\nand the delivery's address\n%s", what, was, is)
					}
					code, wantStatus, wantCode := apitest.RefusalCode(answer.Body.Bytes()), older.Code, changedRefusalCode(older)
					if wantCode == apicode.CommentDeleted.Name() {
						wantStatus = http.StatusGone
					}
					if answer.Code != wantStatus || code != wantCode {
						t.Errorf("%s: %d %s, want %d %s, as the older address answers %d %s", what, answer.Code, answer.Body, wantStatus, wantCode, older.Code, older.Body)
					}
					if took := answer.Code == http.StatusOK; took != (change.state == "failed" && caller.fails[kind.name]) {
						t.Errorf("%s: %d %s", what, answer.Code, answer.Body)
					} else if !took && is != before {
						t.Errorf("%s: the refused change turned\n%s\ninto\n%s", what, before, is)
					}
					if answer.Code != http.StatusNotFound {
						continue
					}
					missing := uuid.NewString()
					absent := caller.send(http.MethodPatch, "/api/v2/deliveries/"+displaymodel.DeliveryID(missing, target), body)
					if said := strings.ReplaceAll(absent.Body.String(), missing, atDelivery); absent.Code != answer.Code || said != answer.Body.String() {
						t.Errorf("%s, which the caller does not see: %s, want what an id of no comment gets, %s", what, answer.Body, absent.Body)
					}
				}
			}
		})
	}
}

func changedRefusalCode(response *httptest.ResponseRecorder) string {
	switch code := apitest.RefusalCode(response.Body.Bytes()); code {
	case apicode.AcceptForbidden.Name(), apicode.ReplyForbidden.Name():
		return apicode.ActorSessionMismatch.Name()
	case apicode.CommentNotFound.Name():
		return apicode.DeliveryNotFound.Name()
	case apicode.PostDeleted.Name():
		return apicode.CommentDeleted.Name()
	default:
		return code
	}
}
