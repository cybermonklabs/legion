//go:build testhooks

package access_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSessionDeliveryFramesStripThreadLoginsPerRecipient(t *testing.T) {
	t.Parallel()
	const subscriber = "frame-subscriber@example.com"
	const named = "frame-named@example.com"
	const sessions = `[
		{"session_id":"s1","title":"limited","capabilities":["btw","aside","steer"],"last_seen":300},
		{"session_id":"s2","title":"full","capabilities":["btw","aside","steer"],"last_seen":200},
		{"session_id":"s3","title":"unbound","capabilities":["btw","aside","steer"],"last_seen":100}
	]`
	type deliveredFrame struct {
		Target  string `json:"target_session"`
		Payload struct {
			Event struct {
				Type    string `json:"type"`
				Payload struct {
					ThreadLogins []string `json:"thread_logins"`
				} `json:"payload"`
			} `json:"event"`
		} `json:"payload"`
	}
	var mu sync.Mutex
	var deliveries []deliveredFrame
	listener, _ := apitest.NewBroadcastListener(t, sessions, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
			return false
		}
		var frame deliveredFrame
		var request struct {
			Target  string `json:"target_session"`
			Payload string `json:"payload"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode session delivery request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return true
		}
		frame.Target = request.Target
		if err := json.Unmarshal([]byte(request.Payload), &frame.Payload); err != nil {
			t.Errorf("decode the event frame: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return true
		}
		mu.Lock()
		deliveries = append(deliveries, frame)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"event_id":"envelope-` + frame.Target + `","recipient":"` + frame.Target + `"}`))
		return true
	})
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	testserver.RelayBesideServing(t, f.Handler)
	for _, login := range []string{subscriber, named} {
		testserver.SeedMember(t, f.Database, f.Deps, login, "full", "")
	}
	issue := f.Project(t, "FRAMES")
	for _, login := range []string{apitest.AccessRestricted, subscriber, named} {
		apitest.NamedPersonStatus(t, "list frame participant", f.Send(t, http.MethodPut,
			"/api/v2/projects/FRAMES/access/persons/"+login, nil, apitest.AccessOwner), http.StatusOK)
	}
	f.MakePrivate(t, "FRAMES")
	apitest.SeedExec(t, f.Database, "record authenticated session ties", `insert into session_owners (session_id, login) values ('s1', $1), ('s2', $2)`, apitest.AccessRestricted, apitest.AccessOwner)
	for _, kind := range []string{"comment", "message"} {
		path := "/api/v1/issues/" + issue + "/" + kind + "s"
		root := f.Send(t, http.MethodPost, path, map[string]string{
			"body": "For [@Reader](dispatch://person/" + named + ").",
		}, apitest.AccessOwner)
		apitest.NamedPersonStatus(t, "store the readable thread with a visible name", root, http.StatusCreated)
		var id string
		if kind == "comment" {
			id = apitest.DecodeBody[model.Comment](t, root).ID
		} else {
			id = apitest.DecodeBody[model.Message](t, root).ID
		}
		apitest.SeedExec(t, f.Database, "subscribe without naming the login", `
			insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through, replied_at, last_reply_id)
			values ($1, $2, $3, 'FRAMES', $4, now() - interval '1 day', now(), $2)
		`, subscriber, id, kind, issue)
		for _, session := range []string{"s1", "s2", "s3"} {
			var input map[string]any
			if kind == "comment" {
				input = map[string]any{"body": "Read the notes.", "reply_to": id,
					"mentions": []map[string]string{{"target": "session:" + session, "delivery": "btw"}}}
			} else {
				input = map[string]any{"body": "Read the notes.", "in_reply_to": id, "target": "session:" + session, "delivery": "steer"}
			}
			apitest.NamedPersonStatus(t, "send the "+kind+" reply", f.Send(t, http.MethodPost, path, input, apitest.AccessOwner), http.StatusCreated)
		}
	}
	testwait.Until(t, "the six targeted session frames to arrive", func() (int, bool) {
		mu.Lock()
		defer mu.Unlock()
		return len(deliveries), len(deliveries) >= 6
	})
	mu.Lock()
	defer mu.Unlock()
	for _, kind := range []string{"comment", "message"} {
		for _, session := range []string{"s1", "s2", "s3"} {
			at := slices.IndexFunc(deliveries, func(frame deliveredFrame) bool {
				return frame.Target == session && strings.HasPrefix(frame.Payload.Event.Type, kind+".")
			})
			if at < 0 {
				t.Errorf("missing %s frame for %s: %+v", kind, session, deliveries)
				continue
			}
			logins := deliveries[at].Payload.Event.Payload.ThreadLogins
			if kind == "message" {
				if len(logins) != 0 {
					t.Errorf("message frame for %s unexpectedly carries logins %q", session, logins)
				}
				continue
			}
			if slices.Contains(logins, subscriber) != (session == "s2") || slices.Contains(logins, named) != (session != "s3") || session == "s3" && len(logins) != 0 {
				t.Errorf("%s frame for %s carries %q; want known names only, full audience for s2 and none for s3", kind, session, logins)
			}
		}
	}
}
