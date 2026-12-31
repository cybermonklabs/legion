//go:build testhooks

package rest_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type directPostReader struct {
	name    string
	read    func(t *testing.T, path string) *httptest.ResponseRecorder
	socket  func(t *testing.T) http.Header
	given   bool
	outside bool
	sees    bool
}

// TestTheEventLogAndTheLiveSocketGiveADirectPostsEventsAsADirectMessages: a direct post, S's take of
// it and S's answer, which quotes it, each append events. GET /api/v1/events/log, GET /api/v2/events
// and the events view of GET /ws/live give those events, their texts whole, to exactly the callers
// that a direct message's events go to, with and without a private project. Beside them the log
// holds the four events of such a message, so each caller's reads show both.
//
// The event log gives each signed-in caller every event but a step's or a plan's record of a project
// it does not see, and refuses a restricted member alone, 403 RESTRICTED_MEMBER (sightUntilPrivate;
// testdata/access_cases.tsv, row 7). The live socket gives a conversation's events to the callers
// that see its session (liveEventVisibleSQL): once S worked in the private project, not to the person
// who cannot read that project, to another session of alice or to the credential with no session.
// Another person's session, whose token holds no person scope, is given none of them on either
// (directConversationEventVisibleSQL).
//
// Production changes that fail it: an event log or a live socket that leaves a direct post's events
// out, or that takes the text of the post that an answer quotes out of comment.answered, for a
// caller that sees the conversation's session; a live socket that gives them to a caller that does
// not; one that gives them to another person's session; and a surface that answers the restricted
// member.
func TestTheEventLogAndTheLiveSocketGiveADirectPostsEventsAsADirectMessages(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := testserver.NewDirectPostRig(t)
	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	socketURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/live?web_build=dev"
	testserver.SeedMember(t, rig.Database, (*api.ServerDepsForTest(rig.Served)), apitest.AccessRestricted, string(model.MemberRestricted), "")

	browser := func(name, login string, given bool) directPostReader {
		return directPostReader{name: name, given: given,
			read: func(t *testing.T, path string) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
			},
			socket: func(*testing.T) http.Header { return apitest.AsUser(login) },
		}
	}
	bearer := func(name, token string) directPostReader {
		return directPostReader{name: name, given: true,
			read: func(t *testing.T, path string) *httptest.ResponseRecorder {
				return rig.AsSession(t, token, http.MethodGet, path, nil)
			},
			socket: func(t *testing.T) http.Header {
				return apitest.PresentedHeaders(rig.Caller.Presenting(t, http.MethodGet, "/ws/live", token, nil))
			},
		}
	}
	const bobsToken = "named-session-of-bob"
	bobs := apitest.LiveNamedToken(rig.Caller.Jkt)
	bobs.Session, bobs.Person = "s-of-bob", "bob"
	rig.Broker.Says(bobsToken, bobs)
	sToken := rig.SessionToken(apitest.DirectSession, false)
	alice, session := browser("the person who wrote the post", "alice", true), bearer("the session of the conversation", sToken)
	alice.sees, session.sees = true, true
	bob := browser("a person who cannot read the private project", "bob", true)
	outsider := bearer("another person's session", bobsToken)
	outsider.outside = true
	readers := []directPostReader{
		alice,
		bob,
		browser("a restricted member", apitest.AccessRestricted, false),
		session,
		bearer("another session of the same person", rig.SessionToken(apitest.StrangerSession, false)),
		outsider,
		{name: "a credential with no session", given: true,
			read: func(t *testing.T, path string) *httptest.ResponseRecorder {
				return apitest.BearerRequest(t, rig.Handler, http.MethodGet, path, nil)
			},
			socket: func(*testing.T) http.Header { return apitest.WithBearer("agent-token") },
		},
	}

	for _, when := range []string{"with no private project", "with a private project"} {
		t.Run(when, func(t *testing.T) {
			private := when == "with a private project"
			if private {
				hidden := rig.PrivateProject(t, "PREV")
				apitest.RequireDirectRefusal(t, "bob's read of the private project's comment", bob.read(t, "/api/v2/comments/"+hidden), http.StatusNotFound, "COMMENT_NOT_FOUND", "")
				apitest.SeedExec(t, rig.Database, "the filled session pairs", `insert into session_projects_filled default values`)
				apitest.SeedExec(t, rig.Database, "S's act in the private project", `insert into session_projects (session_id, project_key) values ($1, 'PREV')`, apitest.DirectSession)
				if err := access.TieSession(ctx, rig.Database.Pool, apitest.DirectSession, apitest.BrokerTestPerson); err != nil {
					t.Fatalf("tie S to alice: %v", err)
				}
			}
			sockets := map[string]*testserver.SocketClient{}
			for _, reader := range readers {
				if reader.given {
					sockets[reader.name] = testserver.OpenLiveSocketAt(t, gws.DefaultDialer, socketURL, reader.socket(t)).ServedBy(rig.Database).Read()
					testserver.SubscribeEvents(t, sockets[reader.name], "events", nil)
					continue
				}
				conn, response, err := apitest.DialLive(t, gws.DefaultDialer, socketURL, reader.socket(t))
				if err == nil {
					_ = conn.Close()
				}
				if err == nil || response == nil || response.StatusCode != http.StatusForbidden {
					t.Errorf("%s opened the live socket (%v), want the upgrade refused 403", reader.name, err)
				}
			}
			since := apitest.EventHead(t, rig.Database)

			const quoted = "whose events are read"
			text, answerText := apitest.DirectText("A direct post "+quoted), apitest.DirectText("S's answer to the direct post")
			post := rig.Post(t, apitest.DirectSession, text)
			if private {
				apitest.RequireDirectRefusal(t, "bob's read of the post by id", bob.read(t, "/api/v2/comments/"+post), http.StatusNotFound, "COMMENT_NOT_FOUND", text)
			}
			apitest.RequireTaken(t, "S's take", rig.AsSession(t, sToken, http.MethodPut, "/api/v2/comments/"+post+"/deliveries/1/state",
				map[string]any{"state": "accepted", "actor": apitest.SessionActorOf(apitest.DirectSession)}), http.StatusOK)
			answered := rig.AsSession(t, sToken, http.MethodPost, "/api/v2/comments/"+post+"/direct-replies",
				map[string]any{"attempt": 1, "body": answerText, "reply_to_block": "b1", "quote": quoted})
			apitest.RequireTaken(t, "S's answer", answered, http.StatusCreated)
			message, messageText, messageAnswer, messageAnswerText := rig.BaseShapedPost(t)
			rig.AppendMessageEvents(t, message, messageText, messageAnswer, messageAnswerText)
			marker := "The last event " + when
			apitest.RenameIssue(t, rig.Handler, rig.Issue, marker)
			isMarker := func(event apitest.FeedEvent) bool { return strings.Contains(string(event.Payload), marker) }

			rows, err := rig.Database.Pool.Query(ctx, `
				select id, type from events
				where id > $1 and (payload->>'id' = any($2) or payload->>'comment_id' = any($2) or payload->>'message_id' = any($2))
				order by id`, since, []string{post, testserver.PostID(t, answered), message, messageAnswer})
			if err != nil {
				t.Fatalf("read the events of both posts: %v", err)
			}
			written, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (apitest.FeedEvent, error) {
				var event apitest.FeedEvent
				err := row.Scan(&event.ID, &event.Type)
				return event, err
			})
			if err != nil {
				t.Fatalf("read the events of both posts: %v", err)
			}
			holds := map[string][]string{
				"comment.created": {text}, "comment.delivery": nil, "comment.accepted": nil, "comment.answered": {answerText, quoted},
				"message.created": {messageText}, "message.delivery": nil, "message.accepted": nil, "message.answered": {messageAnswerText, messageText},
			}
			for kind := range holds {
				if !slices.ContainsFunc(written, func(event apitest.FeedEvent) bool { return event.Type == kind }) {
					t.Fatalf("the log holds no %s of the two posts, so the row shows nothing of it: %+v", kind, written)
				}
			}
			requireGiven := func(t *testing.T, surface string, hidden bool, given []apitest.FeedEvent) {
				t.Helper()
				for _, event := range written {
					at := slices.IndexFunc(given, func(one apitest.FeedEvent) bool { return one.ID == event.ID })
					if hidden {
						if at >= 0 {
							t.Errorf("%s gives the %s (event %d) of a session the caller does not see: %s", surface, event.Type, event.ID, given[at].Payload)
						}
						continue
					}
					if at < 0 {
						t.Errorf("%s leaves out the %s (event %d)", surface, event.Type, event.ID)
						continue
					}
					for _, want := range holds[event.Type] {
						if !strings.Contains(string(given[at].Payload), want) {
							t.Errorf("%s gives the %s without %q: %s", surface, event.Type, want, given[at].Payload)
						}
					}
				}
			}

			for _, reader := range readers {
				t.Run(reader.name, func(t *testing.T) {
					for _, log := range []string{"/api/v1/events/log", "/api/v2/events"} {
						path := fmt.Sprintf("%s?after=%d", log, since)
						if !reader.given {
							apitest.RequireDirectRefusal(t, "GET "+log, reader.read(t, path), http.StatusForbidden, "RESTRICTED_MEMBER", text)
							continue
						}
						requireGiven(t, "GET "+log, reader.outside, apitest.AwaitHorizonRead(t, rig.Database, path, func() []apitest.FeedEvent {
							response := reader.read(t, path)
							apitest.RequireTaken(t, "GET "+path, response, http.StatusOK)
							if log == "/api/v2/events" {
								return apitest.DecodeBody[core.LogPageForTest[apitest.FeedEvent]](t, response).Items
							}
							return apitest.DecodeBody[[]apitest.FeedEvent](t, response)
						}, func(page []apitest.FeedEvent) bool { return slices.ContainsFunc(page, isMarker) },
							func(page []apitest.FeedEvent) string { return fmt.Sprintf("%d events", len(page)) }))
					}
					client, open := sockets[reader.name]
					if !open {
						return
					}
					var fed []apitest.FeedEvent
					for !slices.ContainsFunc(fed, isMarker) {
						_, event := testserver.NextEvent(t, client, "events")
						fed = append(fed, event)
					}
					requireGiven(t, "the live socket", reader.outside || private && !reader.sees, fed)
				})
			}
		})
	}
}
