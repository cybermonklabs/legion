package api

// sight_broadcasts_test.go holds the broadcast reads to the rule of what a recipient session wrote:
// a viewer reads a broadcast by the sessions it reached (access.BroadcastClause), and a reply or an
// error report, which the session wrote, by the content rule of that session's conversation
// (access.MessageClause), so what the viewer may not read is neither counted nor shown.

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestABroadcastNamesNoReplyItsViewerMayNotRead: sightOutsider sends two broadcasts to
// tourRecipient, which acted in SEEN alone, so every open viewer lists it (access.SessionClause),
// and which is tied to sightControl, who sees HIDDEN, so only a viewer who sees HIDDEN too may read
// its conversation (access.SessionContentClause). The session replies to the first and reports an
// error on its delivery of the second. While HIDDEN is private, GET /api/v1/broadcasts and GET
// /api/v2/broadcasts list both to sightOutsider with no reply counted; GET /api/v1/broadcasts/{id}
// and GET /api/v2/broadcasts/{id} read the first with no reply and no reply id, and the second with
// its failed delivery and no error; and GET /api/v1/messages/{reply} answers sightOutsider as a
// message nobody holds. The same reads answer sightControl the reply's count, its id, the reply and
// the error. Once no project is private they answer sightOutsider all of it too, so what left it
// out was the hold.
//
// The seeds run before HIDDEN turns private, as the fixture's seeds do: the session answers under
// the deployment's shared agent token, which names no session, and while HIDDEN is private that
// token's viewer may not read the session's conversation either, so the gate would answer its
// answer as one to a message nobody holds.
func TestABroadcastNamesNoReplyItsViewerMayNotRead(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	send := func(t *testing.T, body string) broadcastResponse {
		t.Helper()
		sent := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/broadcasts", map[string]any{
			"body": body, "delivery": "btw", "session_ids": []string{tourRecipient},
		}, sightOutsider)
		if sent.Code != http.StatusCreated {
			t.Fatalf("%s's broadcast %q to %s: %d %s, want 201", sightOutsider, body, tourRecipient, sent.Code, sent.Body.String())
		}
		created := decodeBody[broadcastResponse](t, sent)
		if len(created.Recipients) != 1 {
			t.Fatalf("%s's broadcast %q reached %d sessions, want %s alone: %s", sightOutsider, body, len(created.Recipients), tourRecipient, sent.Body.String())
		}
		return created
	}
	const failure = "The recipient's own words on a file it read."
	var answered, failed broadcastResponse
	var reply string
	f := sightFixtureOn(t, sightTourRig(tour), func(f *sightFixture) {
		seedExec(t, tour.database, "place the recipient in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`,
			tourRecipient, sightSeen)
		seedExec(t, tour.database, "tie the recipient to the control viewer", `insert into session_owners (session_id, login) values ($1, $2)`,
			tourRecipient, sightControl)
		seedMember(t, tour.database, tour.served.deps, sightOutsider, "full", "")
		answered, failed = send(t, "Status?"), send(t, "Ready?")
		awaitBackgroundWrites(t, tour.served)
		reply = seededRowID(t, "the recipient's reply", http.StatusCreated,
			sessionRequest(t, tour.handler, http.MethodPost, "/api/v1/messages/"+answered.Recipients[0].Message.ID+"/reply", map[string]any{
				"actor": map[string]any{"kind": "session", "id": tourRecipient}, "attempt": 1, "body": "Green.",
			}))
		if reported := sessionRequest(t, tour.handler, http.MethodPost, "/api/v1/messages/"+failed.Recipients[0].Message.ID+"/reply", map[string]any{
			"actor": map[string]any{"kind": "session", "id": tourRecipient}, "attempt": 1, "error": failure,
		}); reported.Code != http.StatusOK {
			t.Fatalf("the recipient's error on its delivery: %d %s, want 200", reported.Code, reported.Body.String())
		}
	})

	type listed struct {
		ID         string `json:"id"`
		Recipients int    `json:"recipients"`
		Replies    int    `json:"replies"`
	}
	// readOne is the broadcast id as login reads it at version, and false, with t failed, where the
	// read does not answer it with its one recipient and that recipient's one delivery.
	readOne := func(t *testing.T, login, version, id string) (broadcastResponse, string, bool) {
		t.Helper()
		path := "/api/" + version + "/broadcasts/" + id
		answer := dispatchRequest(t, tour.handler, http.MethodGet, path, nil, login)
		if answer.Code != http.StatusOK {
			t.Errorf("GET %s as %s: %d %s, want 200", path, login, answer.Code, answer.Body.String())
			return broadcastResponse{}, "", false
		}
		read := decodeBody[broadcastResponse](t, answer)
		if len(read.Recipients) != 1 || read.Recipients[0].SessionID != tourRecipient || len(read.Recipients[0].Message.Deliveries) != 1 {
			t.Errorf("GET %s as %s: %s, want the one recipient %s with its one delivery", path, login, answer.Body.String(), tourRecipient)
			return broadcastResponse{}, "", false
		}
		return read, answer.Body.String(), true
	}
	// reads fails t for each read that, as login, shows what the recipient wrote where named is
	// false, or does not show it where named is true.
	reads := func(t *testing.T, login string, named bool) {
		t.Helper()
		replies := 0
		if named {
			replies = 1
		}
		for _, path := range []string{"/api/v1/broadcasts", "/api/v2/broadcasts"} {
			answer := dispatchRequest(t, tour.handler, http.MethodGet, path, nil, login)
			if answer.Code != http.StatusOK {
				t.Errorf("GET %s as %s: %d %s, want 200", path, login, answer.Code, answer.Body.String())
				continue
			}
			var rows []listed
			if strings.HasPrefix(path, "/api/v2/") {
				rows = decodeBody[struct {
					Items []listed `json:"items"`
				}](t, answer).Items
			} else {
				rows = decodeBody[[]listed](t, answer)
			}
			for id, count := range map[string]int{answered.ID: replies, failed.ID: 0} {
				at := slices.IndexFunc(rows, func(row listed) bool { return row.ID == id })
				if at < 0 || rows[at].Recipients != 1 || rows[at].Replies != count {
					t.Errorf("GET %s as %s: %s, want the broadcast %s with 1 recipient and %d replies", path, login, answer.Body.String(), id, count)
				}
			}
		}
		for _, version := range []string{"v1", "v2"} {
			if read, body, ok := readOne(t, login, version, answered.ID); ok {
				delivery := read.Recipients[0].Message.Deliveries[0]
				onDelivery := delivery.ReplyID != nil && *delivery.ReplyID == reply
				threaded := slices.ContainsFunc(read.Recipients[0].Replies, func(message model.Message) bool { return message.ID == reply })
				anywhere := strings.Contains(body, reply)
				if onDelivery != named || threaded != named || anywhere != named {
					t.Errorf("GET /api/%s/broadcasts/%s as %s names the reply %s on its delivery %t, under its recipient %t, anywhere %t; want %t: %s",
						version, answered.ID, login, reply, onDelivery, threaded, anywhere, named, body)
				}
			}
			if read, body, ok := readOne(t, login, version, failed.ID); ok {
				delivery := read.Recipients[0].Message.Deliveries[0]
				shown := delivery.Error != nil && *delivery.Error == failure
				if delivery.State != "failed" || shown != named || (delivery.Error != nil) != named || strings.Contains(body, failure) != named {
					t.Errorf("GET /api/%s/broadcasts/%s as %s: delivery state %q, error %v; want failed, with the recipient's error %t: %s",
						version, failed.ID, login, delivery.State, delivery.Error, named, body)
				}
			}
		}
		path := "/api/v1/messages/" + reply
		answer := dispatchRequest(t, tour.handler, http.MethodGet, path, nil, login)
		if named {
			if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), reply) {
				t.Errorf("GET %s as %s: %d %s, want the reply", path, login, answer.Code, answer.Body.String())
			}
			return
		}
		nobody := dispatchRequest(t, tour.handler, http.MethodGet, "/api/v1/messages/"+uuid.NewString(), nil, login)
		if answer.Code != http.StatusNotFound || answer.Code != nobody.Code || gateRefusalOf(answer).Code != gateRefusalOf(nobody).Code ||
			strings.Contains(answer.Body.String(), reply) {
			t.Errorf("GET %s as %s: %d %s; a message nobody holds: %d %s; want one 404", path, login, answer.Code, answer.Body.String(),
				nobody.Code, nobody.Body.String())
		}
	}
	reads(t, sightOutsider, false)
	reads(t, sightControl, true)
	f.hiddenNoLonger(t)
	reads(t, sightOutsider, true)
}
