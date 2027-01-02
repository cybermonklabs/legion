//go:build testhooks

package access_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

const deliveryTarget = "session:s1"

// TestEachCallerSendsADeliveryAgainAsAtTheOlderAddresses sends one more attempt as each kind of caller, at the older address of a
// post and, on a post like it, at the address of its delivery. The two take the same callers, answer the same attempt and write
// the same rows and events. A caller who may not read the post gets what an id of no delivery gets.
func TestEachCallerSendsADeliveryAgainAsAtTheOlderAddresses(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: apptest.RegisterModules, EnvoyURL: listener.Server.URL, EnvoyTimeout: apitest.PastAnyRun,
	})
	apitest.SeedSnapshotReader(t, rig.Database)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.AccessRestricted, "restricted", apitest.BrokerTestProject)
	nobody := testserver.NewBrokerCaller(t)
	rig.Broker.Says("a-token-of-nobody", apitest.PersonlessAccountToken(nobody.Jkt))
	open := rig.Issue(t, apitest.BrokerTestProject, "Paint the quay", nil)
	private := rig.Issue(t, apitest.PrivateTestProject, "Paint the cellar", nil)
	rig.MakePrivate(t)
	testserver.AwaitBackgroundWrites(t, rig.Served)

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
	callers := []struct {
		name string
		send sender
		sent []string
	}{
		{"the author, a person of the private project", person(apitest.BrokerTestPerson),
			[]string{"an open comment", "a private comment", "an open message", "a private message", "a direct text"}},
		{"a person who does not see the private project", person(apitest.SnapshotReader), []string{"an open comment", "an open message"}},
		{"a restricted member of the open project", person(apitest.AccessRestricted), []string{"an open comment", "an open message"}},
		{"a session with a token of the open project", session(apitest.ScopedToken), []string{"an open comment", "an open message"}},
		{"a session with a token of the private project", session(apitest.NamingToken), []string{"a private comment", "a private message"}},
		{"a session of a service account, which names no person",
			func(method, path string, body any) *httptest.ResponseRecorder {
				return rig.Serve(nobody.Presenting(t, method, path, "a-token-of-nobody", body))
			}, []string{"an open comment", "an open message"}},
		{"a caller who did not sign in",
			func(method, path string, body any) *httptest.ResponseRecorder {
				return rig.Serve(apitest.BrokerRequest(t, method, path, body, "", ""))
			}, nil},
	}
	comment := map[string]any{"body": "Is it dry?", "mentions": []map[string]any{{"target": deliveryTarget, "delivery": "btw"}}}
	message := map[string]any{"body": "Is it dry?", "target": deliveryTarget, "delivery": "btw"}
	kinds := []struct {
		name, created, older string
		body                 map[string]any
	}{
		{"an open comment", "/api/v2/issues/" + open + "/comments", "comments", comment},
		{"a private comment", "/api/v2/issues/" + private + "/comments", "comments", comment},
		{"an open message", "/api/v2/issues/" + open + "/messages", "messages", message},
		{"a private message", "/api/v2/issues/" + private + "/messages", "messages", message},
		{"a direct text", "/api/v2/agents/s1/messages", "messages", map[string]any{"body": "Is it dry?", "delivery": "btw"}},
	}
	type pair struct{ atOlder, atDelivery string }
	posts := map[string]map[string]pair{}
	var all []string
	for _, caller := range callers {
		posts[caller.name] = map[string]pair{}
		for _, kind := range kinds {
			made := pair{
				testserver.CreatedID(t, rig.AsPerson(t, http.MethodPost, kind.created, kind.body)),
				testserver.CreatedID(t, rig.AsPerson(t, http.MethodPost, kind.created, kind.body)),
			}
			posts[caller.name][kind.name] = made
			all = append(all, made.atOlder, made.atDelivery)
		}
	}
	testserver.AwaitIntentsSettled(t, rig.Database, all...)

	again := map[string]any{"delivery": "steer"}
	for _, caller := range callers {
		t.Run(caller.name, func(t *testing.T) {
			took := []string{}
			for _, kind := range kinds {
				made := posts[caller.name][kind.name]
				address := func(post, target string) string {
					return "/api/v2/deliveries/" + displaymodel.DeliveryID(post, target) + "/attempts"
				}
				before := deliveryWritten(t, rig, made.atDelivery)
				older := caller.send(http.MethodPost, "/api/v2/"+kind.older+"/"+made.atOlder+"/deliveries", again)
				answer := caller.send(http.MethodPost, address(made.atDelivery, deliveryTarget), again)
				testserver.AwaitIntentsSettled(t, rig.Database, made.atOlder, made.atDelivery)
				was, is := deliveryWritten(t, rig, made.atOlder), deliveryWritten(t, rig, made.atDelivery)
				if was != is {
					t.Errorf("%s: the older address left\n%s\nand the delivery's address\n%s", kind.name, was, is)
				}
				if answer.Code != older.Code || deliveryRefusalCode(older) != apitest.RefusalCode(answer.Body.Bytes()) {
					t.Errorf("%s: %d %s, and the older address answers %d %s", kind.name, answer.Code, answer.Body, older.Code, older.Body)
				}
				if answer.Code == http.StatusCreated {
					took = append(took, kind.name)
					if attempt, want := newestAttempt(t, answer, made.atDelivery), olderAttempt(t, older); !reflect.DeepEqual(attempt, want) {
						t.Errorf("%s: the new attempt reads %v, and the older address answers %v", kind.name, attempt, want)
					}
					continue
				}
				if is != before {
					t.Errorf("%s: the refused attempt turned\n%s\ninto\n%s", kind.name, before, is)
				}
				if answer.Code == http.StatusForbidden {
					continue
				}
				missing := uuid.NewString()
				absent := caller.send(http.MethodPost, address(missing, deliveryTarget), again)
				if said := strings.ReplaceAll(absent.Body.String(), missing, made.atDelivery); absent.Code != answer.Code || said != answer.Body.String() {
					t.Errorf("%s, which the caller does not see: %d %s, want what an id of no post gets, %d %s", kind.name, answer.Code, answer.Body, absent.Code, said)
				}
			}
			if !reflect.DeepEqual(took, append([]string{}, caller.sent...)) {
				t.Errorf("the address took %q, want %q", took, caller.sent)
			}
		})
	}
}

func deliveryRefusalCode(response *httptest.ResponseRecorder) string {
	switch code := apitest.RefusalCode(response.Body.Bytes()); code {
	case apicode.CommentNotFound.Name(), apicode.MessageNotFound.Name():
		return apicode.DeliveryNotFound.Name()
	default:
		return code
	}
}

func olderAttempt(t *testing.T, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	attempt := apitest.DecodeBody[map[string]any](t, response)
	attempt["agent"] = attempt["session_id"]
	for _, name := range []string{"session_id", "comment_id", "message_id", "target"} {
		delete(attempt, name)
	}
	return comparedAttempt(attempt)
}

func newestAttempt(t *testing.T, response *httptest.ResponseRecorder, post string) map[string]any {
	t.Helper()
	delivery := apitest.DecodeBody[struct {
		ID         string           `json:"id"`
		Target     string           `json:"target"`
		Attempts   []map[string]any `json:"attempts"`
		Recipients any              `json:"write_recipients"`
	}](t, response)
	if delivery.ID != post+":"+deliveryTarget || delivery.Target != deliveryTarget || len(delivery.Attempts) == 0 {
		t.Fatalf("the delivery reads %s, want %s:%s with its attempts", response.Body, post, deliveryTarget)
	}
	attempt := delivery.Attempts[len(delivery.Attempts)-1]
	attempt["write_recipients"] = delivery.Recipients
	return comparedAttempt(attempt)
}

func comparedAttempt(attempt map[string]any) map[string]any {
	maps.DeleteFunc(attempt, func(_ string, value any) bool { return value == nil })
	for name := range attempt {
		if strings.HasSuffix(name, "_at") || name == "envelope_id" {
			attempt[name] = "set"
		}
	}
	if recipients, ok := attempt["write_recipients"].(map[string]any); ok {
		events, _ := recipients["event_ids"].([]any)
		recipients["event_ids"] = len(events)
	}
	return attempt
}

func deliveryWritten(t *testing.T, rig *testserver.PrivateProjectRig, post string) string {
	t.Helper()
	var written string
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		with stored as (
			select 1 as part, attempt::bigint as place, to_jsonb(row) - array['comment_id', 'envelope_id'] as row
			from comment_deliveries row where comment_id = $1::uuid
			union all
			select 1, attempt, to_jsonb(row) - array['message_id', 'envelope_id']
			from message_deliveries row where message_id = $1::uuid
			union all
			select 2, attempt, to_jsonb(row) - array['id', 'post_id', 'event_id', 'event_seq', 'dedupe_id', 'receipt_event_id', 'attempt_count']
			from delivery_intents row where post_id = $1::uuid
			union all
			select 3, id, to_jsonb(row) - array['id', 'seq', 'owed_seq', 'payload', 'attempt_count', 'published_destinations']
			from events row where coalesce(payload->>'comment_id', payload->>'message_id', payload->>'id') = $1::text
		)
		select jsonb_pretty(jsonb_agg(
			(select jsonb_object_agg(key, value) from jsonb_each(row) where key not like '%\_at' and value <> 'null') order by part, place))
		from stored
	`, post).Scan(&written); err != nil {
		t.Fatalf("read what is stored of %s: %v", post, err)
	}
	return written
}
