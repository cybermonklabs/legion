package api

//ci:reads packages/contracts/fixtures/dispatch-event-actors.json actorPayloadSites reads the event actor sites for TestEveryEventPayloadActorSiteFollowsItsReadersSight and TestEverySessionActorAnswerIsCovered's payload census
//ci:reads packages/contracts/schemas/dispatch-frame.schema.json requireActorFrameCoverage reads the frame schema for TestEverySessionActorAnswerIsCovered's frame census

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type actorPayloadSite struct {
	Event string `json:"event"`
	Path  string `json:"path"`
	Kind  string `json:"kind"`
	Probe string `json:"probe"`
}

func actorPayloadSites(t *testing.T) map[string][]struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
} {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "dispatch-event-actors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var sites map[string][]struct {
		Path string `json:"path"`
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(data, &sites); err != nil {
		t.Fatal(err)
	}
	return sites
}

func requireActorEventCoverage(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "session-actor-payloads.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rows []actorPayloadSite
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	for event, sites := range actorPayloadSites(t) {
		for _, site := range sites {
			want[event+" "+site.Path+" "+site.Kind] = true
		}
	}
	seen := map[string]bool{}
	for _, row := range rows {
		key := row.Event + " " + row.Path + " " + row.Kind
		if !want[key] {
			t.Errorf("stale event payload row: %s", key)
		}
		if seen[key] {
			t.Errorf("duplicate event payload row: %s", key)
		}
		seen[key] = true
		if row.Probe != "TestEveryEventPayloadActorSiteFollowsItsReadersSight" {
			t.Errorf("%s names unknown probe %q", key, row.Probe)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(want)) {
		if !seen[key] {
			t.Errorf("missing event payload row: %s", key)
		}
	}
	t.Logf("%d event types, %d payload sites", len(actorPayloadSites(t)), len(want))
}

func requireActorFrameCoverage(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "contracts", "schemas", "dispatch-frame.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var schema any
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	var walk func(any, string)
	walk = func(node any, path string) {
		switch value := node.(type) {
		case map[string]any:
			for key, child := range value {
				if key == "session_title" {
					want[path+"."+key] = true
				}
				walk(child, path+"."+key)
			}
		case []any:
			for index, child := range value {
				walk(child, path+"["+strconv.Itoa(index)+"]")
			}
		}
	}
	walk(schema, "$")
	data, err = os.ReadFile(filepath.Join("testdata", "session-actor-frames.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rows map[string]struct {
		Probe  string `json:"probe"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatal(err)
	}
	for path, row := range rows {
		if !want[path] {
			t.Errorf("stale frame row: %s", path)
		}
		if (row.Probe == "") == (row.Reason == "") {
			t.Errorf("%s must name exactly one frame probe or sourced reason", path)
		}
		if row.Probe != "" && row.Probe != "TestAFrameQuotesADeletedPostAsItsReadersSightAllows" {
			t.Errorf("%s names unknown frame probe %q", path, row.Probe)
		}
		if row.Reason != "" && !strings.Contains(row.Reason, ".go:") {
			t.Errorf("%s names no source for its frame reason", path)
		}
	}
	for path := range want {
		if _, exists := rows[path]; !exists {
			t.Errorf("missing frame row: %s", path)
		}
	}
}

// Each fixture puts a full actor or act at every payload site of one event type.
// The feed pipeline must reduce each site, including optional ones absent from the
// ordinary comment/feed row. The fixture and the pipeline receive independent copies.
func TestEveryEventPayloadActorSiteFollowsItsReadersSight(t *testing.T) {
	t.Parallel()
	w := newActorSightWorld(t)
	w.hush(t)
	actor := map[string]any{"kind": "session", "id": sightHidden, "origin": map[string]any{"session_title": sightHiddenTitle, "host": "covered-host", "cwd": "/covered"}, "owner": rlsOwner, "proven": true}
	act := map[string]any{"session": sightHidden, "session_proven": true, "scopes": []any{"person"}}
	actor["act"] = act
	contracts := actorPayloadSites(t)
	for _, eventType := range slices.Sorted(maps.Keys(contracts)) {
		t.Run(eventType, func(t *testing.T) {
			payload := map[string]any{}
			for _, site := range contracts[eventType] {
				var value any = actor
				switch site.Kind {
				case "act":
					value = act
				case "role_holder":
					value = map[string]any{"role": "tester", "session": sightHidden}
				}
				putActorPayloadSite(payload, strings.Split(site.Path, "."), value)
			}
			before, _ := json.Marshal(payload)
			for _, login := range []string{rlsMember, rlsOwner} {
				ctx := store.WithViewer(t.Context(), personViewer(t, w.database, login))
				events, _, err := w.served.maskDeliveryEvents(ctx, w.deps.Store.Pool, []model.Event{{Type: eventType, IssueKey: &w.issue, Actor: model.Actor{Kind: "session", ID: sightHidden}, Payload: json.RawMessage(before)}})
				if err != nil {
					t.Fatal(err)
				}
				if len(events) != 1 {
					t.Fatalf("%s's %s: pipeline returned %d events, want 1", login, eventType, len(events))
				}
				var got any
				if err := json.Unmarshal(eventPayloadJSON(events[0]), &got); err != nil {
					t.Fatal(err)
				}
				for _, site := range contracts[eventType] {
					found := objectsAt(got, "$."+site.Path)
					if login == rlsMember && site.Kind == "role_holder" {
						if len(found) != 0 {
							t.Errorf("bob's %s.%s = %v, want no hidden holder", eventType, site.Path, found)
						}
						continue
					}
					if len(found) != 1 {
						t.Errorf("%s's %s.%s holds %d objects, want 1", login, eventType, site.Path, len(found))
						continue
					}
					var want any = actor
					switch site.Kind {
					case "act":
						want = act
					case "role_holder":
						want = map[string]any{"role": "tester", "session": sightHidden}
					}
					if login == rlsMember {
						want = map[string]any{"kind": "session", "id": sightHidden}
						if site.Kind == "act" {
							want = map[string]any{"session": sightHidden}
						}
					}
					if !reflect.DeepEqual(found[0], want) {
						t.Errorf("%s's %s.%s = %v, want %v", login, eventType, site.Path, found[0], want)
					}
				}
			}
			after, _ := json.Marshal(payload)
			if string(before) != string(after) {
				t.Error("the feed pipeline changed its input payload")
			}
		})
	}
}

func putActorPayloadSite(parent map[string]any, path []string, value any) {
	name := strings.TrimSuffix(path[0], "[]")
	if len(path) == 1 {
		if name != path[0] {
			parent[name] = []any{value}
		} else {
			parent[name] = value
		}
		return
	}
	var child map[string]any
	if name != path[0] {
		if items, ok := parent[name].([]any); ok {
			child = items[0].(map[string]any)
		} else {
			child = map[string]any{}
			parent[name] = []any{child}
		}
	} else {
		child, _ = parent[name].(map[string]any)
		if child == nil {
			child = map[string]any{}
			parent[name] = child
		}
	}
	putActorPayloadSite(child, path[1:], value)
}

// Real message retries carry a deleted quote and reduce its actor only for bob.
// Targeted comment frames keep their original quote but still reduce T's actor
// and author; the unreachable quote-title path has its own sourced table reason.
// One credential list decides which sessions a reader may learn of, whether a person is tied to
// it or not (plan v120's rd-session-sight-copies, deliverymask.Readers.ownSight): the listener's
// list while a stored answer of it has not expired, else the token list. The listener lists
// neither recipient with projects, so each recipient's token list, which names rlsHush and
// rlsOpen, is its list: the credential limit covers rlsHush for both, and the person each is tied
// to alone decides, alice seeing T and bob not.
func TestAFrameQuotesADeletedPostAsItsReadersSightAllows(t *testing.T) {
	t.Parallel()
	var failSends atomic.Bool
	failSends.Store(true)
	sessions := `[{"session_id":"` + sightSeen + `","title":"Bob's recipient","capabilities":["btw","steer"]},{"session_id":"` + sightMoving + `","title":"Alice's recipient","capabilities":["btw","steer"]}]`
	listener, sends := newBroadcastListener(t, sessions, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" && failSends.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return true
		}
		return false
	})
	w := newActorSightWorldWith(t, rlsServerConfig{envoyURL: listener.URL})
	for session, login := range map[string]string{sightSeen: rlsMember, sightMoving: rlsOwner} {
		if _, err := w.database.Pool.Exec(t.Context(), `insert into session_owners (session_id,login) values ($1,$2)`, session, login); err != nil {
			t.Fatal(err)
		}
		if err := access.RecordTokenProjects(t.Context(), w.database.Pool, session, []string{rlsHush, rlsOpen}, time.Now().Add(time.Hour)); err != nil {
			t.Fatalf("record %s's token list: %v", session, err)
		}
	}
	commentParent := titledSessionComment(t, w.rlsServer, w.issue, sightHidden, sightHiddenTitle, "The comment block quoted in a frame.")
	messageParent := decodeBody[model.Message](t, wantStatus(t, "T's quoted message", w.bearer(t, "agent-token", http.MethodPost, "/api/v1/issues/"+w.issue+"/messages", map[string]any{"body": "The message block quoted in a frame.", "actor": claimActorBody(sightHidden, sightHiddenTitle)}), http.StatusCreated)).ID
	comment := decodeBody[model.Comment](t, wantStatus(t, "T's mentioning reply", w.bearer(t, "agent-token", http.MethodPost, "/api/v1/issues/"+w.issue+"/comments", map[string]any{
		"body": "The reply whose mention is retried.", "reply_to": commentParent, "reply_to_block": "b1",
		"mentions": []map[string]string{{"target": "session:" + sightSeen}, {"target": "session:" + sightMoving}}, "delivery": "btw",
		"actor": claimActorBody(sightHidden, sightHiddenTitle),
	}), http.StatusCreated))
	messages := map[string]string{}
	for _, session := range []string{sightSeen, sightMoving} {
		message := createIssueMessage(t, w.handler, w.issue, map[string]any{"body": "The reply whose message is retried.", "in_reply_to": messageParent, "in_reply_to_block": "b1", "target": "session:" + session, "delivery": "btw"}, rlsOwner)
		messages[session] = message.ID
	}
	w.awaitWork(t)
	for kind, id := range map[string]string{"comments": commentParent, "messages": messageParent} {
		wantStatus(t, "T's parent deletion", w.bearer(t, "agent-token", http.MethodDelete, "/api/v1/"+kind+"/"+id, map[string]any{"actor": claimActorBody(sightHidden, sightHiddenTitle)}), http.StatusOK)
	}
	w.hush(t)
	failSends.Store(false)
	for _, session := range []string{sightSeen, sightMoving} {
		w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/comments/"+comment.ID+"/deliveries", map[string]any{"target": "session:" + session, "delivery": "btw"}, http.StatusCreated)
		w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/messages/"+messages[session]+"/deliveries", map[string]any{"delivery": "btw"}, http.StatusCreated)
	}
	w.awaitWork(t)
	sends.Lock()
	captured := slices.Clone(sends.sends)
	sends.Unlock()
	for session, login := range map[string]string{sightSeen: rlsMember, sightMoving: rlsOwner} {
		for kind, id := range map[string]string{"comment": comment.ID, "message": messages[session]} {
			count := 0
			for _, send := range captured {
				if send.target != session || len(send.frame) == 0 {
					continue
				}
				var carried string
				if err := json.Unmarshal(send.frame, &carried); err != nil {
					t.Fatal(err)
				}
				var frame struct {
					Event struct {
						Actor   json.RawMessage `json:"actor"`
						Payload json.RawMessage `json:"payload"`
					} `json:"event"`
				}
				if err := json.Unmarshal([]byte(carried), &frame); err != nil {
					t.Fatal(err)
				}
				var post struct {
					ID         string          `json:"id"`
					Author     json.RawMessage `json:"author"`
					ReplyBlock struct {
						DeletedBy json.RawMessage `json:"deleted_by"`
					} `json:"reply_block"`
				}
				if err := json.Unmarshal(frame.Event.Payload, &post); err != nil {
					t.Fatal(err)
				}
				if post.ID != id {
					continue
				}
				count++
				if kind == "comment" {
					// The quote's deletion mark is unreachable on a targeted comment
					// creation frame. Its actual header actor and author remain mandatory.
					if login == rlsMember {
						requireBareActor(t, "bob's comment frame actor", frame.Event.Actor, sightHidden)
						requireBareActor(t, "bob's comment frame author", post.Author, sightHidden)
					} else {
						requireWholeActor(t, "alice's comment frame actor", frame.Event.Actor, comment.Author)
						requireWholeActor(t, "alice's comment frame author", post.Author, comment.Author)
					}
				} else if login == rlsMember {
					requireBareActor(t, "bob's message frame quote", post.ReplyBlock.DeletedBy, sightHidden)
				} else {
					want := model.Actor{Kind: "session", ID: sightHidden, Origin: &model.ActorOrigin{SessionTitle: sightHiddenTitle}}
					requireWholeActor(t, "alice's message frame quote", post.ReplyBlock.DeletedBy, want)
				}
			}
			if count == 0 {
				t.Errorf("the listener took no %s frame for %s addressed to %s", kind, id, session)
			}
		}
	}
}
