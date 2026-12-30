package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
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
	credentials := map[string]envoybus.SessionCredential{
		"s1": {Person: accessRestricted, Projects: []string{"FRAMES"}, Broker: true, HeldTo: "FRAMES"},
		"s2": {Person: accessOwner, Projects: []string{"FRAMES"}, Broker: true},
		"s3": {Projects: []string{"FRAMES"}, Broker: true, HeldTo: "FRAMES"},
	}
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
	listener, _ := newBroadcastListener(t, sessions, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/") && r.URL.Query().Get("view") == listenerwire.SessionAccessView {
			sessionID := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
			credential, found := credentials[sessionID]
			if !found {
				w.WriteHeader(http.StatusNotFound)
				return true
			}
			WriteJSON(w, http.StatusOK, envoybus.SessionAccessRegistration{
				SessionID: sessionID, Registration: "registration-of-" + sessionID, Credential: &credential,
			})
			return true
		}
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
	f := newAccessFixture(t, testServerOptions{envoyURL: listener.URL})
	relayBesideServing(t, f.handler)
	for _, login := range []string{subscriber, named} {
		seedMember(t, f.database, f.deps, login, "full", "")
	}
	issue := f.project(t, "FRAMES")
	for _, login := range []string{accessRestricted, subscriber, named} {
		namedPersonStatus(t, "list frame participant", f.send(t, http.MethodPut,
			"/api/v2/projects/FRAMES/access/persons/"+login, nil, accessOwner), http.StatusOK)
	}
	f.makePrivate(t, "FRAMES")
	seedExec(t, f.database, "record authenticated session ties", `insert into session_owners (session_id, login) values ('s1', $1), ('s2', $2)`, accessRestricted, accessOwner)
	for _, kind := range []string{"comment", "message"} {
		path := "/api/v1/issues/" + issue + "/" + kind + "s"
		root := f.send(t, http.MethodPost, path, map[string]string{
			"body": "For [@Reader](dispatch://person/" + named + ").",
		}, accessOwner)
		namedPersonStatus(t, "store the readable thread with a visible name", root, http.StatusCreated)
		var id string
		if kind == "comment" {
			id = decodeBody[model.Comment](t, root).ID
		} else {
			id = decodeBody[model.Message](t, root).ID
		}
		seedExec(t, f.database, "subscribe without naming the login", `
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
			namedPersonStatus(t, "send the "+kind+" reply", f.send(t, http.MethodPost, path, input, accessOwner), http.StatusCreated)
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
