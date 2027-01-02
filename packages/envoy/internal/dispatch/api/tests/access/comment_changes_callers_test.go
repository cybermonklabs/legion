//go:build testhooks

package access_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

// TestEachCallerChangesItsOwnCommentsAndNoOther sends an edit and a delete as each kind of caller: to a comment of its own, and
// to somebody else's in an open project, in a private project and in none. A comment that the caller does not see has the
// answer of an id of no comment, whatever the request says.
func TestEachCallerChangesItsOwnCommentsAndNoOther(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	apitest.SeedSnapshotReader(t, rig.Database)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.AccessRestricted, "restricted", apitest.BrokerTestProject)
	nobody := testserver.NewBrokerCaller(t)
	rig.Broker.Says("a-token-of-nobody", apitest.PersonlessAccountToken(nobody.Jkt))
	issues := map[string]string{
		"open":    rig.Issue(t, apitest.BrokerTestProject, "Paint the quay", nil),
		"private": rig.Issue(t, apitest.PrivateTestProject, "Paint the cellar", nil),
	}
	rig.MakePrivate(t)
	testserver.AwaitBackgroundWrites(t, rig.Served)
	held := func(id string) string {
		var stored string
		if err := rig.Database.Pool.QueryRow(context.Background(), `
			select concat_ws(' ', body, edited_at, deleted_at) from comments where id = $1::uuid
		`, id).Scan(&stored); err != nil {
			t.Fatalf("read comment %s: %v", id, err)
		}
		return stored
	}

	type sender func(method, path string, body any) *httptest.ResponseRecorder
	person := func(login string) sender {
		return func(method, path string, body any) *httptest.ResponseRecorder {
			return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, method, path, body, "", ""), login))
		}
	}
	session := func(token string) sender {
		return func(method, path string, body any) *httptest.ResponseRecorder {
			return rig.Send(t, token, method, path, body)
		}
	}
	author := func(method, path string, body any) *httptest.ResponseRecorder {
		return rig.AsPerson(t, method, path, body)
	}
	comment := func(send sender, project string) *httptest.ResponseRecorder {
		return send(http.MethodPost, "/api/v2/issues/"+issues[project]+"/comments", map[string]any{"body": "Which colour?"})
	}
	changes := []struct {
		what, method string
		body         map[string]any
	}{
		{"an edit", http.MethodPatch, map[string]any{"body": "Blue.", "words_revision": nil}},
		{"an edit without a revision", http.MethodPatch, map[string]any{"body": "Blue."}},
		{"an edit without a text", http.MethodPatch, map[string]any{}},
		{"a delete", http.MethodDelete, map[string]any{}},
	}
	for _, caller := range []struct {
		name   string
		send   sender
		sees   []string
		writes bool
	}{
		{"a person who does not see the private project", person(apitest.SnapshotReader), []string{"open"}, true},
		{"a restricted member of the open project", person(apitest.AccessRestricted), []string{"open"}, true},
		{"a session with a token of the open project", session(apitest.ScopedToken), []string{"open"}, true},
		{"a session with a token of the private project", session(apitest.NamingToken), []string{"open", "private"}, true},
		{"a session of a service account, which names no person",
			func(method, path string, body any) *httptest.ResponseRecorder {
				return rig.Serve(nobody.Presenting(t, method, path, "a-token-of-nobody", body))
			}, []string{"open"}, false},
		{"nobody, without a credential",
			func(method, path string, body any) *httptest.ResponseRecorder {
				return rig.Serve(apitest.BrokerRequest(t, method, path, body, "", ""))
			}, nil, false},
	} {
		t.Run(caller.name, func(t *testing.T) {
			for _, project := range []string{"open", "private"} {
				id := testserver.CreatedID(t, comment(author, project))
				before := held(id)
				for _, change := range changes {
					answer := caller.send(change.method, "/api/v2/comments/"+id, change.body)
					code, _ := testserver.RefusalOf(t, answer)
					if slices.Contains(caller.sees, project) {
						if whole := change.method == http.MethodDelete || change.what == "an edit"; whole && (answer.Code != http.StatusForbidden || code != "NOT_AUTHOR") {
							t.Errorf("%s of somebody else's comment of the %s project: %d %s, want 403 NOT_AUTHOR", change.what, project, answer.Code, answer.Body)
						}
						continue
					}
					missing := uuid.NewString()
					absent := caller.send(change.method, "/api/v2/comments/"+missing, change.body)
					if said := strings.ReplaceAll(absent.Body.String(), missing, id); answer.Code != absent.Code || answer.Body.String() != said || answer.Code < 400 {
						t.Errorf("%s of a comment of the %s project, which the caller does not see: %d %s, want what an id of no comment gets, %d %s",
							change.what, project, answer.Code, answer.Body, absent.Code, said)
					}
				}
				if after := held(id); after != before {
					t.Errorf("the refused changes moved the comment of the %s project from %q to %q", project, before, after)
				}
			}
			if !caller.writes {
				return
			}
			own := testserver.CreatedID(t, comment(caller.send, "open"))
			for _, change := range []int{0, 3} {
				if answer := caller.send(changes[change].method, "/api/v2/comments/"+own, changes[change].body); answer.Code != http.StatusOK {
					t.Errorf("%s of the caller's own comment: %d %s, want 200", changes[change].what, answer.Code, answer.Body)
				}
			}
		})
	}

	id := testserver.CreatedID(t, comment(session(apitest.ScopedToken), "open"))
	before, other := held(id), map[string]any{"kind": "session", "id": uuid.NewString()}
	for _, change := range []struct {
		method string
		body   map[string]any
	}{{http.MethodPatch, map[string]any{"body": "Blue.", "words_revision": nil, "actor": other}}, {http.MethodDelete, map[string]any{"actor": other}}} {
		answer := rig.Send(t, apitest.ScopedToken, change.method, "/api/v2/comments/"+id, change.body)
		if code, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusForbidden || code != "ACTOR_SESSION_MISMATCH" {
			t.Errorf("a %s by a session that names another: %d %s, want 403 ACTOR_SESSION_MISMATCH", change.method, answer.Code, answer.Body)
		}
	}
	if after := held(id); after != before {
		t.Errorf("the refused changes moved the comment from %q to %q", before, after)
	}
}

// TestAnAuthorWhoLostTheSightOfAProjectGetsNoCommentFromAKey: the repeat of a change answers the comment as it is now, so it holds
// its author to what they may read now, and one who may not read the project gets what an id of no comment gets.
func TestAnAuthorWhoLostTheSightOfAProjectGetsNoCommentFromAKey(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	apitest.SeedSnapshotReader(t, rig.Database)
	issue := rig.Issue(t, apitest.PrivateTestProject, "Paint the cellar", nil)
	send := func(login, method, path, key string, body any) *httptest.ResponseRecorder {
		request := apitest.WithPerson(apitest.BrokerRequest(t, method, path, body, "", ""), login)
		if key != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		return rig.Serve(request)
	}
	type change struct {
		login, method, id, key string
		body                   any
	}
	var changes []change
	for _, login := range []string{apitest.SnapshotReader, apitest.BrokerTestPerson} {
		for method, body := range map[string]any{http.MethodPatch: map[string]any{"body": "Blue.", "words_revision": nil}, http.MethodDelete: map[string]any{}} {
			id := testserver.CreatedID(t, send(login, http.MethodPost, "/api/v2/issues/"+issue+"/comments", "", map[string]any{"body": "Which colour?"}))
			made := change{login, method, id, uuid.NewString(), body}
			apitest.WantStatus(t, login+"'s "+method, send(login, method, "/api/v2/comments/"+id, made.key, body), http.StatusOK)
			changes = append(changes, made)
		}
	}
	rig.MakePrivate(t)
	for _, made := range changes {
		again := send(made.login, made.method, "/api/v2/comments/"+made.id, made.key, made.body)
		if made.login == apitest.BrokerTestPerson {
			if again.Code != http.StatusOK || again.Header().Get(contracts.IdempotencyReplayedHeader) == "" {
				t.Errorf("the repeated %s of a person who still sees the project: %d %s, want 200 as a repeat", made.method, again.Code, again.Body)
			}
			continue
		}
		missing := uuid.NewString()
		absent := send(made.login, made.method, "/api/v2/comments/"+missing, uuid.NewString(), made.body)
		if said := strings.ReplaceAll(absent.Body.String(), missing, made.id); again.Code != http.StatusNotFound || again.Code != absent.Code || again.Body.String() != said {
			t.Errorf("the repeated %s of a person who no longer sees the project: %d %s, want what an id of no comment gets, %d %s",
				made.method, again.Code, again.Body, absent.Code, said)
		}
	}
}
