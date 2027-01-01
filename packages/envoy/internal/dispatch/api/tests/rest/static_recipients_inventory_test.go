//go:build testhooks

package rest_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/recipients/recipientstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// Delivered and refused leavers must match senderTestSessions; atCommitRoleHolder must
// match the holder claimedRole returns.
const (
	atCommitMoved      = "session-moved"
	atCommitClaimant   = "session-claimant"
	atCommitCredited   = "session-credited"
	atCommitWriter     = "session-writer"
	atCommitLeaver     = "session-leaver"
	atCommitAsker      = "session-asker"
	atCommitFollower   = "session-follower"
	atCommitNamed      = "session-named"
	atCommitAuthor     = "session-author"
	atCommitPrevious   = "session-previous"
	atCommitProposer   = "session-proposer"
	atCommitParty      = "session-party"
	atCommitUnrouted   = "session-unrouted"
	atCommitRole       = "reviewer"
	atCommitRoleHolder = "role-holder"
)

func roleAddressee(name string) apitest.AtCommitAddressee {
	return apitest.AtCommitAddressee{Kind: "role", Id: name}
}

func newAtCommitWorld(t *testing.T, options testserver.TestServerOptions) *testserver.AtCommitWorld {
	t.Helper()
	options.RecipientsAtCommit = true
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, options)
	w := &testserver.AtCommitWorld{Handler: handler, Database: database, Deps: deps, Served: served}
	w.Must(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "INV", "name": "Inventory"}, "alice")
	return w
}

func TestEveryEventThatHadARecipientLookupWritesItsRecipientsAtCommit(t *testing.T) {
	t.Parallel()
	drivers := atCommitDrivers()
	for _, row := range recipientstest.Rows {
		t.Run(row.Case, func(t *testing.T) {
			t.Parallel()
			drive, ok := drivers[row.Case]
			if !ok {
				t.Fatalf("no driver writes %q (route %q, %s)", row.Case, row.Route, row.Type)
			}
			drive(t).Check(t, row)
		})
	}
	for name := range drivers {
		if !slices.ContainsFunc(recipientstest.Rows, func(row recipientstest.Row) bool { return row.Case == name }) {
			t.Errorf("the driver of %q drives no entry of recipientstest.Rows", name)
		}
	}
}

func requestedUnsubscribe(t *testing.T) (w *testserver.AtCommitWorld, key string, request int64) {
	t.Helper()
	listenerURL, listener := testserver.NewFakeListener(t, nil, nil)
	w = newAtCommitWorld(t, testserver.TestServerOptions{EnvoyURL: listenerURL})
	key, _ = w.Issue(t)
	listener.Mu.Lock()
	listener.Interests[atCommitNamed] = []string{"notifications.dispatch.issue." + key, "notifications.dispatch.issue." + key + ".>"}
	listener.Mu.Unlock()
	since := w.Since(t)
	w.Must(t, http.MethodDelete, "/api/v2/issues/"+key+"/subscribers/"+atCommitNamed, nil, "alice")
	return w, key, w.Written(t, "subscription.remove_requested", since)
}

func atCommitDrivers() map[string]func(t *testing.T) testserver.AtCommitCase {
	drivers := map[string]func(t *testing.T) testserver.AtCommitCase{
		"route session": func(t *testing.T) testserver.AtCommitCase {
			w := newAtCommitWorld(t, testserver.TestServerOptions{})
			key, _ := w.Issue(t)
			w.Route(t, key, "session:"+apitest.AtCommitRouted)
			since := w.Since(t)
			w.Comment(t, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Where does this stand?"}, "alice")
			return w.Single(t, "comment.created", since, map[apitest.AtCommitAddressee]string{apitest.SessionAddressee(apitest.AtCommitRouted): "route"})
		},
		"route role": func(t *testing.T) testserver.AtCommitCase {
			w := newAtCommitWorld(t, testserver.TestServerOptions{})
			key, _ := w.Issue(t)
			w.Route(t, key, "role:"+atCommitRole)
			since := w.Since(t)
			w.Comment(t, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Where does this stand?"}, "alice")
			return w.Single(t, "comment.created", since, map[apitest.AtCommitAddressee]string{roleAddressee(atCommitRole): "route"})
		},
		"document author artifact.human_edited": func(t *testing.T) testserver.AtCommitCase {
			w := newAtCommitWorld(t, testserver.TestServerOptions{})
			key, spec := w.Issue(t)
			w.Credit(t, key, atCommitCredited)
			since := w.Since(t)
			w.Must(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts/spec/edits", map[string]any{
				"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": "A line alice wrote."}},
				"summary": "alice's line",
			}, "alice")
			w.SendEditNotice(t, spec)
			return w.Single(t, "artifact.human_edited", since, map[apitest.AtCommitAddressee]string{apitest.SessionAddressee(atCommitCredited): "credit"})
		},
		"answer party ask.answered": func(t *testing.T) testserver.AtCommitCase {
			w := newAtCommitWorld(t, testserver.TestServerOptions{})
			key, _ := w.Issue(t)
			ask := w.Ask(t, key, atCommitAsker)
			since := w.Since(t)
			apitest.AnswerWithText(t, w.Handler, ask, "Ship it. "+apitest.MentionLink("session:"+atCommitParty)+" and "+
				apitest.MentionLink("role:"+atCommitRole)+" take it from here.", nil)
			return w.Single(t, "ask.answered", since, map[apitest.AtCommitAddressee]string{
				apitest.SessionAddressee(atCommitAsker): "follower",
				apitest.SessionAddressee(atCommitParty): "answer-party",
				roleAddressee(atCommitRole):             "answer-party",
			})
		},
		"named session subscription.removed": func(t *testing.T) testserver.AtCommitCase {
			w := newAtCommitWorld(t, testserver.TestServerOptions{})
			key, _ := w.Issue(t)
			alice := model.Actor{Kind: "user", ID: "alice"}
			event := w.BrokerAppend(t, core.OwnerEventForTest(core.IssueOwnerForTest(key), "subscription.removed", alice,
				model.SubscriptionRemovedEventPayload{SessionID: atCommitNamed, By: alice, Topics: []string{contracts.DispatchIssueTopicPrefix + key}}))
			return w.Of(event, map[apitest.AtCommitAddressee]string{apitest.SessionAddressee(atCommitNamed): "author"})
		},
		"requested session subscription.remove_requested": func(t *testing.T) testserver.AtCommitCase {
			w, _, request := requestedUnsubscribe(t)
			return w.Of(request, map[apitest.AtCommitAddressee]string{apitest.SessionAddressee(atCommitNamed): "author"})
		},
		"a program reports that it ended its subscription": func(t *testing.T) testserver.AtCommitCase {
			w, key, request := requestedUnsubscribe(t)
			w.Route(t, key, "session:"+apitest.AtCommitRouted)
			since := w.Since(t)
			w.Must(t, http.MethodPut, fmt.Sprintf("/api/v2/agents/%s/unsubscribe-requests/dispatch-%d/report", atCommitNamed, request), nil, atCommitNamed)
			return w.Single(t, "subscription.removed", since, map[apitest.AtCommitAddressee]string{})
		},
		"named session ask.follower_added": func(t *testing.T) testserver.AtCommitCase {
			w := newAtCommitWorld(t, testserver.TestServerOptions{})
			key, _ := w.Issue(t)
			ask := w.Ask(t, key, atCommitAsker)
			since := w.Since(t)
			w.Must(t, http.MethodPut, "/api/v1/asks/"+ask+"/followers/"+atCommitNamed, nil, "alice")
			return w.Single(t, "ask.follower_added", since, map[apitest.AtCommitAddressee]string{apitest.SessionAddressee(atCommitNamed): "author"})
		},
		"named session ask.follower_removed": func(t *testing.T) testserver.AtCommitCase {
			w := newAtCommitWorld(t, testserver.TestServerOptions{})
			key, _ := w.Issue(t)
			ask := w.Ask(t, key, atCommitAsker)
			w.Must(t, http.MethodPut, "/api/v1/asks/"+ask+"/followers/"+atCommitNamed, nil, "alice")
			since := w.Since(t)
			w.Must(t, http.MethodDelete, "/api/v1/asks/"+ask+"/followers/"+atCommitNamed, nil, "alice")
			return w.Single(t, "ask.follower_removed", since, map[apitest.AtCommitAddressee]string{apitest.SessionAddressee(atCommitNamed): "author"})
		},
		"named session thread.follower_added": func(t *testing.T) testserver.AtCommitCase {
			w := newAtCommitWorld(t, testserver.TestServerOptions{})
			key, _ := w.Issue(t)
			root := w.Comment(t, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Which day do we cut the release?"}, "alice")
			since := w.Since(t)
			w.Must(t, http.MethodPut, "/api/v1/comments/"+root+"/followers/"+atCommitNamed, nil, "alice")
			return w.Single(t, "thread.follower_added", since, map[apitest.AtCommitAddressee]string{apitest.SessionAddressee(atCommitNamed): "author"})
		},
		"named session thread.follower_removed": func(t *testing.T) testserver.AtCommitCase {
			w := newAtCommitWorld(t, testserver.TestServerOptions{})
			key, _ := w.Issue(t)
			root := w.Comment(t, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Which day do we cut the release?"}, "alice")
			w.Must(t, http.MethodPut, "/api/v1/comments/"+root+"/followers/"+atCommitNamed, nil, "alice")
			since := w.Since(t)
			w.Must(t, http.MethodDelete, "/api/v1/comments/"+root+"/followers/"+atCommitNamed, nil, "alice")
			return w.Single(t, "thread.follower_removed", since, map[apitest.AtCommitAddressee]string{apitest.SessionAddressee(atCommitNamed): "author"})
		},
		"previous claimant issue.claimed": func(t *testing.T) testserver.AtCommitCase {
			w := newAtCommitWorld(t, testserver.TestServerOptions{})
			key, _ := w.Issue(t)
			w.Claim(t, key, atCommitPrevious)
			since := w.Since(t)
			w.Must(t, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{"force": true}, "alice")
			return w.Single(t, "issue.claimed", since, map[apitest.AtCommitAddressee]string{apitest.SessionAddressee(atCommitPrevious): "previous-claimant"})
		},
		"previous claimant issue.released": func(t *testing.T) testserver.AtCommitCase {
			w := newAtCommitWorld(t, testserver.TestServerOptions{})
			key, _ := w.Issue(t)
			w.Claim(t, key, atCommitPrevious)
			since := w.Since(t)
			w.Must(t, http.MethodDelete, "/api/v1/issues/"+key+"/claim", nil, "alice")
			return w.Single(t, "issue.released", since, map[apitest.AtCommitAddressee]string{apitest.SessionAddressee(atCommitPrevious): "previous-claimant"})
		},
		"project controller controller.feed": func(t *testing.T) testserver.AtCommitCase {
			w := newAtCommitWorld(t, testserver.TestServerOptions{})
			event := w.BrokerAppend(t, model.Event{
				ProjectKey: new("INV"), Type: model.ControllerFeedEventType, Actor: model.ControllerFeedActor,
				Payload: model.ControllerFeedEventPayload{Project: "INV", Text: "Created INV-1: Where the copies go"},
			})
			return w.Of(event, map[apitest.AtCommitAddressee]string{roleAddressee("legion-inv-controller"): "controller"})
		},
		"assigned sessions check_in.changed": func(t *testing.T) testserver.AtCommitCase {
			w := newAtCommitWorld(t, testserver.TestServerOptions{})
			key, _ := w.Issue(t)
			event := w.BrokerAppend(t, model.Event{
				IssueKey: new(key), Type: model.CheckInChanged, Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: model.CheckInChangedPayload{
					CheckInID: uuid.NewString(), ThreadID: uuid.NewString(), State: "active", Change: model.CheckInChangeAgent,
					SessionID: atCommitNamed, PreviousSessionID: atCommitPrevious,
				},
			})
			return w.Of(event, map[apitest.AtCommitAddressee]string{
				apitest.SessionAddressee(atCommitNamed):    model.RecipientReasonCheckInChange,
				apitest.SessionAddressee(atCommitPrevious): model.RecipientReasonCheckInChange,
			})
		},

		"a reply mentions a session that left the thread":                                     atCommitLeaverMentioned(false),
		"an edit adds a mention of a session that left the thread":                            atCommitLeaverMentioned(true),
		"a comment on a claimed issue's spec mentions a session only the spec credits":        atCommitCreditMentioned(false),
		"an edit on a claimed issue's spec adds a mention of a session only the spec credits": atCommitCreditMentioned(true),
		"an edit after a failed mention of a session that left the thread":                    atCommitEditAfterMention(apitest.AtCommitRefused, "failed"),
		"an edit after a mention that reached a session that left the thread":                 atCommitEditAfterMention(apitest.AtCommitDelivered, "sent"),
		"an issue whose route does not parse": func(t *testing.T) testserver.AtCommitCase {
			w := newAtCommitWorld(t, testserver.TestServerOptions{})
			key, _ := w.Issue(t)
			if _, err := w.Database.Pool.Exec(context.Background(), `update issues set route = 'garbage' where key = $1`, key); err != nil {
				t.Fatalf("set %s's route to garbage: %v", key, err)
			}
			since := w.Since(t)
			w.Comment(t, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Where does this go?"}, "alice")
			written := w.Single(t, "comment.created", since, map[apitest.AtCommitAddressee]string{})
			written.ByDesign = "the lookup path refuses a route that does not parse, where the write records no route row"
			return written
		},
		"a route change between the commit and the publish": func(t *testing.T) testserver.AtCommitCase {
			w := newAtCommitWorld(t, testserver.TestServerOptions{})
			key, _ := w.Issue(t)
			w.Route(t, key, "session:"+apitest.AtCommitRouted)
			since := w.Since(t)
			comment := w.Comment(t, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Where does this stand?"}, "alice")
			written := w.Single(t, "comment.created", since, map[apitest.AtCommitAddressee]string{apitest.SessionAddressee(apitest.AtCommitRouted): "route"})
			w.Route(t, key, "session:"+atCommitMoved)
			written.ByDesign = "the lookup path reads the route the issue holds now, which changed after the commit"
			written.AfterRows = func(t *testing.T) {
				published := testserver.RunRelayBeside(t, w.Served)
				event := written.Writes[0].Event
				testwait.Until(t, fmt.Sprintf("the outbox to publish comment.created event %d", event), func() (bool, bool) {
					var done bool
					if err := w.Database.Pool.QueryRow(context.Background(),
						`select published_at is not null from event_delivery where id = $1`, event).Scan(&done); err != nil {
						t.Fatalf("read whether event %d is published: %v", event, err)
					}
					return done, done
				})
				copies := published.CopiesOf(t, "comment.created", comment)
				if _, ok := copies[contracts.LegacyAgentSubject(apitest.AtCommitRouted)]; !ok {
					t.Errorf("the outbox handed comment.created of %s on %v, none of them %s, the route at the commit", comment, atCommitTopics(copies), apitest.AtCommitRouted)
				}
				if _, ok := copies[contracts.LegacyAgentSubject(atCommitMoved)]; ok {
					t.Errorf("the outbox handed comment.created of %s to %s, the route set after its commit", comment, atCommitMoved)
				}
			}
			return written
		},
		"a write that appends two events": func(t *testing.T) testserver.AtCommitCase {
			w := newAtCommitWorld(t, testserver.TestServerOptions{})
			key, _ := w.Issue(t)
			w.Route(t, key, "session:"+apitest.AtCommitRouted)
			w.Ask(t, key, atCommitAsker)
			since := w.Since(t)
			w.Must(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"}, "alice")
			return testserver.AtCommitCase{World: w, Writes: []apitest.AtCommitWrite{
				{Event: w.Written(t, "issue.closed", since), Want: map[apitest.AtCommitAddressee]string{apitest.SessionAddressee(apitest.AtCommitRouted): "route"}},
				{Event: w.Written(t, "ask.resolved", since), Want: map[apitest.AtCommitAddressee]string{
					apitest.SessionAddressee(apitest.AtCommitRouted): "route",
					apitest.SessionAddressee(atCommitAsker):          "follower",
				}},
			}}
		},
		"a close and its reason in one write": func(t *testing.T) testserver.AtCommitCase {
			w := newAtCommitWorld(t, testserver.TestServerOptions{})
			key, _ := w.Issue(t)
			w.Route(t, key, "session:"+apitest.AtCommitRouted)
			w.Ask(t, key, atCommitAsker)
			since := w.Since(t)
			w.Must(t, http.MethodPut, apitest.IssueStatePath(key), map[string]any{"state": "done", "reason": "The release is out."}, "alice")
			return testserver.AtCommitCase{World: w, Writes: []apitest.AtCommitWrite{
				{Event: w.Written(t, "issue.closed", since), Want: map[apitest.AtCommitAddressee]string{apitest.SessionAddressee(apitest.AtCommitRouted): "route"}},
				{Event: w.Written(t, "ask.resolved", since), Want: map[apitest.AtCommitAddressee]string{
					apitest.SessionAddressee(apitest.AtCommitRouted): "route",
					apitest.SessionAddressee(atCommitAsker):          "follower",
				}},
				{Event: w.Written(t, "message.created", since), Want: map[apitest.AtCommitAddressee]string{apitest.SessionAddressee(apitest.AtCommitRouted): "route"}},
			}}
		},
		"a close that opens and withdraws a question of its unsettled spec": func(t *testing.T) testserver.AtCommitCase {
			w := newAtCommitWorld(t, testserver.TestServerOptions{Settle: time.Hour})
			key, _ := w.Issue(t)
			w.Route(t, key, "session:"+apitest.AtCommitRouted)
			w.Must(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts/spec/edits", map[string]any{
				"ops": []map[string]string{{"op": "insert", "after": "end",
					"markdown": ":::ask{#unsettled urgency=\"high\" multiple=\"false\"}\nShip it now?\n:::"}},
				"summary": "a question",
			}, atCommitAsker)
			since := w.Since(t)
			w.Must(t, http.MethodPut, apitest.IssueStatePath(key), map[string]any{"state": "done", "reason": "The release is out."}, "alice")
			return testserver.AtCommitCase{World: w, Writes: []apitest.AtCommitWrite{
				{Event: w.Written(t, "ask.resolved", since), Want: map[apitest.AtCommitAddressee]string{
					apitest.SessionAddressee(apitest.AtCommitRouted): "route",
					apitest.SessionAddressee(atCommitAsker):          "follower",
				}},
				{Event: w.Written(t, "ask.opened", since)},
			}}
		},
		"the route session follows the ask and is mentioned": func(t *testing.T) testserver.AtCommitCase {
			w := newAtCommitWorld(t, testserver.TestServerOptions{})
			key, _ := w.Issue(t)
			w.Route(t, key, "session:"+apitest.AtCommitRouted)
			ask := w.Ask(t, key, apitest.AtCommitRouted)
			event := w.Mention(t, "/api/v1/issues/"+key+"/comments", map[string]any{"ask_id": ask}, "session:"+apitest.AtCommitRouted, false)
			return w.Of(event, map[apitest.AtCommitAddressee]string{apitest.SessionAddressee(apitest.AtCommitRouted): "route"})
		},
		"a comment mentions a session no static route names":                      atCommitMentioned("session:"+apitest.AtCommitRouted, "session:"+atCommitUnrouted, false),
		"an edit adds a mention of a session no static route names":               atCommitMentioned("session:"+apitest.AtCommitRouted, "session:"+atCommitUnrouted, true),
		"a comment mentions the session that holds the issue's role route":        atCommitMentioned("role:"+atCommitRole, "session:"+atCommitRoleHolder, false),
		"an edit adds a mention of the session that holds the issue's role route": atCommitMentioned("role:"+atCommitRole, "session:"+atCommitRoleHolder, true),
		"a comment mentions the role the issue is routed to":                      atCommitMentioned("role:"+atCommitRole, "role:"+atCommitRole, false),
		"an edit adds a mention of the role the issue is routed to":               atCommitMentioned("role:"+atCommitRole, "role:"+atCommitRole, true),
		"a comment mentions a role the issue is not routed to":                    atCommitMentioned("session:"+apitest.AtCommitRouted, "role:"+atCommitRole, false),
		"an edit adds a mention of a role the issue is not routed to":             atCommitMentioned("session:"+apitest.AtCommitRouted, "role:"+atCommitRole, true),
		"changed node author node.changed": func(t *testing.T) testserver.AtCommitCase {
			w := newAtCommitWorld(t, testserver.TestServerOptions{})
			key, _ := w.Issue(t)
			_, proposed := atCommitProposal(t, w, key, atCommitProposer)
			since := w.Since(t)
			atCommitNodeOperation(t, w, key, map[string]any{"op": "settle", "node": proposed.Address, "revision": proposed.Revision}, "alice")
			return w.Single(t, "node.changed", since, map[apitest.AtCommitAddressee]string{apitest.SessionAddressee(atCommitProposer): "author"})
		},
		"a person changes a node of a routed and claimed issue whose spec a session wrote": func(t *testing.T) testserver.AtCommitCase {
			w := newAtCommitWorld(t, testserver.TestServerOptions{})
			key := atCommitCreditedIssue(t, w)
			w.Route(t, key, "session:"+apitest.AtCommitRouted)
			w.Claim(t, key, atCommitClaimant)
			event, _ := atCommitProposal(t, w, key, "alice")
			return w.Of(event, map[apitest.AtCommitAddressee]string{
				apitest.SessionAddressee(apitest.AtCommitRouted): "route",
				apitest.SessionAddressee(atCommitClaimant):       "claimant",
				apitest.SessionAddressee(atCommitCredited):       "credit",
			})
		},
		"an agent changes a node of a claimed issue whose spec a session wrote": func(t *testing.T) testserver.AtCommitCase {
			w := newAtCommitWorld(t, testserver.TestServerOptions{})
			key := atCommitCreditedIssue(t, w)
			w.Claim(t, key, atCommitClaimant)
			event, _ := atCommitProposal(t, w, key, atCommitProposer)
			return w.Of(event, map[apitest.AtCommitAddressee]string{})
		},
		"a person's question to the agents of a routed issue whose spec a session wrote": func(t *testing.T) testserver.AtCommitCase {
			w := newAtCommitWorld(t, testserver.TestServerOptions{})
			key := atCommitCreditedIssue(t, w)
			w.Route(t, key, "session:"+apitest.AtCommitRouted)
			return w.Of(atCommitQuestion(t, w, key, nil), map[apitest.AtCommitAddressee]string{apitest.SessionAddressee(apitest.AtCommitRouted): "route"})
		},
		"a person's question under a claimed issue that asks a person": func(t *testing.T) testserver.AtCommitCase {
			w := newAtCommitWorld(t, testserver.TestServerOptions{})
			key, _ := w.Issue(t)
			w.Claim(t, key, atCommitClaimant)
			return w.Of(atCommitQuestion(t, w, key, map[string]any{"asked_of": "alice"}), map[apitest.AtCommitAddressee]string{})
		},
		"a person's question under an issue whose spec a session wrote that asks a person": func(t *testing.T) testserver.AtCommitCase {
			w := newAtCommitWorld(t, testserver.TestServerOptions{})
			key := atCommitCreditedIssue(t, w)
			return w.Of(atCommitQuestion(t, w, key, map[string]any{"asked_of": "alice"}), map[apitest.AtCommitAddressee]string{})
		},
	}
	for _, eventType := range []string{
		"ask.opened", "ask.answered", "ask.handed_back", "ask.resolved",
		"comment.created", "comment.edited", "comment.deleted", "comment.resolved", "comment.reopened",
		"message.created", "message.answered", "message.edited", "message.deleted", "node.changed",
	} {
		drivers["claimant "+eventType] = atCommitClaimed(eventType)
	}
	for _, eventType := range []string{"comment.created", "comment.edited", "comment.deleted", "ask.opened", "node.changed"} {
		drivers["primary document credits "+eventType] = atCommitPrimaryCredits(eventType)
	}
	for _, eventType := range []string{"comment.created", "comment.edited", "comment.deleted"} {
		drivers["thread member "+eventType] = atCommitThreadMember(eventType)
		drivers["thread document credit "+eventType] = atCommitThreadDocumentCredit(eventType)
		drivers["document credit "+eventType] = atCommitDocumentCredit(eventType)
	}
	for _, eventType := range []string{"comment.resolved", "comment.reopened"} {
		drivers["root comment author "+eventType] = atCommitRootAuthor(eventType)
	}
	for _, eventType := range []string{"message.created", "message.answered", "message.edited", "message.deleted"} {
		drivers["replied message author "+eventType] = atCommitRepliedMessage(eventType)
	}
	for _, eventType := range []string{
		"ask.edited", "ask.resolved", "ask.answered", "ask.handed_back",
		"comment.created", "comment.edited", "comment.deleted", "comment.resolved", "comment.reopened",
	} {
		drivers["ask follower "+eventType] = atCommitAskFollower(eventType)
	}
	return drivers
}

func atCommitTopics(copies map[string]contracts.Envelope) []string {
	topics := make([]string, 0, len(copies))
	for topic := range copies {
		topics = append(topics, topic)
	}
	slices.Sort(topics)
	return topics
}

func atCommitClaimed(eventType string) func(t *testing.T) testserver.AtCommitCase {
	return func(t *testing.T) testserver.AtCommitCase {
		w := newAtCommitWorld(t, testserver.TestServerOptions{})
		key, spec := w.Issue(t)
		w.Claim(t, key, atCommitClaimant)
		want := map[apitest.AtCommitAddressee]string{apitest.SessionAddressee(atCommitClaimant): "claimant"}
		comments := "/api/v1/issues/" + key + "/comments"
		var event int64
		switch eventType {
		case "ask.opened":
			event = atCommitQuestion(t, w, key, nil)
		case "node.changed":
			event, _ = atCommitProposal(t, w, key, "alice")
		case "ask.answered":
			ask := w.Ask(t, key, atCommitAsker)
			since := w.Since(t)
			apitest.AnswerWithText(t, w.Handler, ask, "Ship it.", nil)
			event = w.Written(t, eventType, since)
			want[apitest.SessionAddressee(atCommitAsker)] = "follower"
		case "ask.resolved":
			ask := w.Ask(t, key, atCommitAsker)
			since := w.Since(t)
			w.Must(t, http.MethodPost, "/api/v1/asks/"+ask+"/resolve", map[string]any{"kind": "resolved", "reason": "Settled elsewhere."}, "alice")
			event = w.Written(t, eventType, since)
			want[apitest.SessionAddressee(atCommitAsker)] = "follower"
		case "ask.handed_back":
			w.RequestApproval(t, spec, "alice")
			event = w.HandBack(t, key, spec, "alice")
		case "message.created":
			since := w.Since(t)
			w.Message(t, key, map[string]any{"body": "Status, please."}, "alice")
			event = w.Written(t, eventType, since)
		case "message.answered":
			root := w.Message(t, key, map[string]any{"body": "Status, please."}, "alice")
			since := w.Since(t)
			w.Message(t, key, map[string]any{"body": "And the date.", "in_reply_to": root}, "alice")
			event = w.Written(t, eventType, since)
		case "message.edited":
			message := w.Message(t, key, map[string]any{"body": "Status, please."}, "alice")
			since := w.Since(t)
			w.Must(t, http.MethodPatch, "/api/v1/messages/"+message, map[string]any{"body": "Status and date, please."}, "alice")
			event = w.Written(t, eventType, since)
		case "message.deleted":
			message := w.Message(t, key, map[string]any{"body": "Status, please."}, "alice")
			since := w.Since(t)
			w.Must(t, http.MethodDelete, "/api/v1/messages/"+message, nil, "alice")
			event = w.Written(t, eventType, since)
		default:
			event = w.ActOnComment(t, eventType, func() string {
				return w.Comment(t, comments, map[string]any{"body": "Is this on track?"}, "alice")
			})
		}
		return w.Of(event, want)
	}
}

func atCommitPrimaryCredits(eventType string) func(t *testing.T) testserver.AtCommitCase {
	return func(t *testing.T) testserver.AtCommitCase {
		w := newAtCommitWorld(t, testserver.TestServerOptions{})
		key := atCommitCreditedIssue(t, w)
		var event int64
		switch eventType {
		case "ask.opened":
			event = atCommitQuestion(t, w, key, nil)
		case "node.changed":
			event, _ = atCommitProposal(t, w, key, "alice")
		default:
			event = w.ActOnComment(t, eventType, func() string {
				return w.Comment(t, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Is the spec right?"}, "alice")
			})
		}
		return w.Of(event, map[apitest.AtCommitAddressee]string{apitest.SessionAddressee(atCommitCredited): "credit"})
	}
}

func atCommitCreditedIssue(t *testing.T, w *testserver.AtCommitWorld) string {
	t.Helper()
	key, _ := w.Issue(t)
	w.Credit(t, key, atCommitCredited)
	return key
}

func atCommitQuestion(t *testing.T, w *testserver.AtCommitWorld, key string, extra map[string]any) int64 {
	t.Helper()
	body := map[string]any{"question": "Which writes come first?", "under": "dispatch://" + key}
	maps.Copy(body, extra)
	since := w.Since(t)
	w.Must(t, http.MethodPost, "/api/v1/issues/"+key+"/asks", body, "alice")
	return w.Written(t, "ask.opened", since)
}

type atCommitNode struct {
	Address  string `json:"address"`
	Revision string `json:"revision"`
}

func atCommitNodeOperation(t *testing.T, w *testserver.AtCommitWorld, key string, op map[string]any, actor string) atCommitNode {
	t.Helper()
	nodes := apitest.DecodeBody[struct {
		Nodes []atCommitNode `json:"nodes"`
	}](t, w.Must(t, http.MethodPost, "/api/v2/issues/"+key+"/node-operations", map[string]any{"ops": []map[string]any{op}}, actor)).Nodes
	if len(nodes) != 1 {
		t.Fatalf("the %v of %s answered %d nodes, want one", op["op"], actor, len(nodes))
	}
	return nodes[0]
}

func atCommitProposal(t *testing.T, w *testserver.AtCommitWorld, key, actor string) (event int64, node atCommitNode) {
	t.Helper()
	source := w.Message(t, key, map[string]any{"body": "Every write keeps its order."}, "alice")
	since := w.Since(t)
	node = atCommitNodeOperation(t, w, key, map[string]any{
		"op": "create", "kind": "requirement", "text": "Writes keep their order.", "under": "dispatch://" + key + "/message/" + source,
	}, actor)
	return w.Written(t, "node.changed", since), node
}

func atCommitThreadMember(eventType string) func(t *testing.T) testserver.AtCommitCase {
	return func(t *testing.T) testserver.AtCommitCase {
		w := newAtCommitWorld(t, testserver.TestServerOptions{})
		key, _ := w.Issue(t)
		comments := "/api/v1/issues/" + key + "/comments"
		root := w.Comment(t, comments, map[string]any{"body": "Here is the plan."}, atCommitWriter)
		event := w.ActOnComment(t, eventType, func() string {
			return w.Comment(t, comments, map[string]any{"body": "Looks right.", "reply_to": root}, "alice")
		})
		return w.Of(event, map[apitest.AtCommitAddressee]string{apitest.SessionAddressee(atCommitWriter): "author"})
	}
}

func atCommitThreadDocumentCredit(eventType string) func(t *testing.T) testserver.AtCommitCase {
	return func(t *testing.T) testserver.AtCommitCase {
		w := newAtCommitWorld(t, testserver.TestServerOptions{})
		comments := "/api/v1/artifacts/" + w.ProjectDocument(t, atCommitCredited) + "/comments"
		root := w.Comment(t, comments, map[string]any{"body": "On this guide."}, "alice")
		event := w.ActOnComment(t, eventType, func() string {
			return w.Comment(t, comments, map[string]any{"body": "And its second part.", "reply_to": root}, "alice")
		})
		return w.Of(event, map[apitest.AtCommitAddressee]string{apitest.SessionAddressee(atCommitCredited): "credit"})
	}
}

func atCommitDocumentCredit(eventType string) func(t *testing.T) testserver.AtCommitCase {
	return func(t *testing.T) testserver.AtCommitCase {
		w := newAtCommitWorld(t, testserver.TestServerOptions{})
		comments := "/api/v1/artifacts/" + w.ProjectDocument(t, atCommitCredited) + "/comments"
		event := w.ActOnComment(t, eventType, func() string {
			return w.Comment(t, comments, map[string]any{"body": "On this guide."}, "alice")
		})
		return w.Of(event, map[apitest.AtCommitAddressee]string{apitest.SessionAddressee(atCommitCredited): "credit"})
	}
}

func atCommitRootAuthor(eventType string) func(t *testing.T) testserver.AtCommitCase {
	return func(t *testing.T) testserver.AtCommitCase {
		w := newAtCommitWorld(t, testserver.TestServerOptions{})
		key, _ := w.Issue(t)
		event := w.ActOnComment(t, eventType, func() string {
			return w.Comment(t, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Here is the plan."}, atCommitWriter)
		})
		return w.Of(event, map[apitest.AtCommitAddressee]string{apitest.SessionAddressee(atCommitWriter): "author"})
	}
}

// No route writes a replying message.created, so this fixture uses the server's broker.
func atCommitRepliedMessage(eventType string) func(t *testing.T) testserver.AtCommitCase {
	return func(t *testing.T) testserver.AtCommitCase {
		w := newAtCommitWorld(t, testserver.TestServerOptions{})
		key, _ := w.Issue(t)
		root := w.Message(t, key, map[string]any{"body": "Status: green."}, atCommitAuthor)
		reply := map[string]any{"body": "Thanks.", "in_reply_to": root}
		var event int64
		switch eventType {
		case "message.created":
			alice := model.Actor{Kind: "user", ID: "alice"}
			message := model.Message{
				ID: uuid.NewString(), IssueKey: &key, Author: alice, Body: "Thanks.", InReplyTo: &root, CreatedAt: time.Now().UTC(),
			}
			event = w.BrokerAppend(t, conversationkit.MessageEvent(message, model.MessageCreated, alice,
				conversationkit.MessageReplyThread{ReplyBody: conversationkit.MessageReplyPreview("Status: green.")}.Payload(message, model.ReferenceChanges{})))
		case "message.answered":
			since := w.Since(t)
			w.Message(t, key, reply, "alice")
			event = w.Written(t, eventType, since)
		case "message.edited":
			id := w.Message(t, key, reply, "alice")
			since := w.Since(t)
			w.Must(t, http.MethodPatch, "/api/v1/messages/"+id, map[string]any{"body": "Thanks, noted."}, "alice")
			event = w.Written(t, eventType, since)
		case "message.deleted":
			id := w.Message(t, key, reply, "alice")
			since := w.Since(t)
			w.Must(t, http.MethodDelete, "/api/v1/messages/"+id, nil, "alice")
			event = w.Written(t, eventType, since)
		}
		return w.Of(event, map[apitest.AtCommitAddressee]string{apitest.SessionAddressee(atCommitAuthor): "author"})
	}
}

// No route reopens an ask-thread comment, so the fixture uses the server's broker
// with the resolve event's actor and payload.
func atCommitAskFollower(eventType string) func(t *testing.T) testserver.AtCommitCase {
	return func(t *testing.T) testserver.AtCommitCase {
		w := newAtCommitWorld(t, testserver.TestServerOptions{})
		key, spec := w.Issue(t)
		want := map[apitest.AtCommitAddressee]string{apitest.SessionAddressee(atCommitAsker): "follower"}
		var event int64
		switch eventType {
		case "ask.edited":
			ask := w.Ask(t, key, atCommitAsker)
			since := w.Since(t)
			w.Must(t, http.MethodPatch, "/api/v1/asks/"+ask, map[string]any{"question": "Should we ship today?"}, "alice")
			event = w.Written(t, eventType, since)
		case "ask.resolved":
			ask := w.Ask(t, key, atCommitAsker)
			since := w.Since(t)
			w.Must(t, http.MethodPost, "/api/v1/asks/"+ask+"/resolve", map[string]any{"kind": "resolved", "reason": "Settled elsewhere."}, "alice")
			event = w.Written(t, eventType, since)
		case "ask.answered":
			ask := w.Ask(t, key, atCommitAsker)
			since := w.Since(t)
			apitest.AnswerWithText(t, w.Handler, ask, "Ship it.", nil)
			event = w.Written(t, eventType, since)
		case "ask.handed_back":
			ask := w.RequestApproval(t, spec, atCommitAsker)
			w.Must(t, http.MethodPut, "/api/v1/asks/"+ask+"/followers/"+atCommitFollower, nil, "alice")
			event = w.HandBack(t, key, spec, atCommitAsker)
			want = map[apitest.AtCommitAddressee]string{apitest.SessionAddressee(atCommitFollower): "follower"}
		case "comment.reopened":
			ask := w.Ask(t, key, atCommitAsker)
			comment := w.Comment(t, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Which pool size?", "ask_id": ask}, "alice")
			since := w.Since(t)
			w.Must(t, http.MethodPost, "/api/v1/comments/"+comment+"/resolve", map[string]any{}, "alice")
			resolved := w.Written(t, "comment.resolved", since)
			var actor model.Actor
			var stored []byte
			if err := w.Database.Pool.QueryRow(context.Background(),
				`select actor, payload from events where id = $1`, resolved).Scan(&actor, &stored); err != nil {
				t.Fatalf("read comment.resolved event %d: %v", resolved, err)
			}
			payload, err := model.DecodeEventPayload(eventType, stored)
			if err != nil {
				t.Fatalf("decode comment.resolved event %d: %v", resolved, err)
			}
			event = w.BrokerAppend(t, core.OwnerEventForTest(core.IssueOwnerForTest(key), eventType, actor,
				model.DecodedEventPayload(model.Event{Type: eventType, Payload: payload})))
		default:
			ask := w.Ask(t, key, atCommitAsker)
			event = w.ActOnComment(t, eventType, func() string {
				return w.Comment(t, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Which pool size?", "ask_id": ask}, "alice")
			})
		}
		return w.Of(event, want)
	}
}

func atCommitLeaverMentioned(edit bool) func(t *testing.T) testserver.AtCommitCase {
	return func(t *testing.T) testserver.AtCommitCase {
		w := newAtCommitWorld(t, testserver.TestServerOptions{})
		key, _ := w.Issue(t)
		comments := "/api/v1/issues/" + key + "/comments"
		root := w.Comment(t, comments, map[string]any{"body": "Which day do we cut the release?"}, "alice")
		w.Comment(t, comments, map[string]any{"body": "Friday.", "reply_to": root}, atCommitWriter)
		w.Comment(t, comments, map[string]any{"body": "Thursday.", "reply_to": root}, atCommitLeaver)
		w.Leave(t, root, atCommitLeaver)
		event := w.Mention(t, comments, map[string]any{"reply_to": root}, "session:"+atCommitLeaver, edit)
		return w.Of(event, map[apitest.AtCommitAddressee]string{
			apitest.SessionAddressee(atCommitWriter): "author",
			apitest.SessionAddressee(atCommitLeaver): "author",
		})
	}
}

func atCommitCreditMentioned(edit bool) func(t *testing.T) testserver.AtCommitCase {
	return func(t *testing.T) testserver.AtCommitCase {
		w := newAtCommitWorld(t, testserver.TestServerOptions{})
		key, _ := w.Issue(t)
		w.Claim(t, key, atCommitClaimant)
		w.Credit(t, key, atCommitCredited)
		event := w.Mention(t, "/api/v1/issues/"+key+"/comments", map[string]any{
			"anchor": map[string]any{"artifact": "spec", "quote": "before"},
		}, "session:"+atCommitCredited, edit)
		return w.Of(event, map[apitest.AtCommitAddressee]string{
			apitest.SessionAddressee(atCommitClaimant): "claimant",
			apitest.SessionAddressee(atCommitCredited): "credit",
		})
	}
}

// The stand-in listener refuses every send to atCommitRefused.
func atCommitEditAfterMention(leaver, state string) func(t *testing.T) testserver.AtCommitCase {
	return func(t *testing.T) testserver.AtCommitCase {
		listener, sends := apitest.NewMentionListener(t)
		sends.Mu.Lock()
		sends.Refused[apitest.AtCommitRefused] = struct{}{}
		sends.Mu.Unlock()
		w := newAtCommitWorld(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
		key, _ := w.Issue(t)
		comments := "/api/v1/issues/" + key + "/comments"
		root := w.Comment(t, comments, map[string]any{"body": "Which day do we cut the release?"}, "alice")
		w.Comment(t, comments, map[string]any{"body": "Friday.", "reply_to": root}, atCommitWriter)
		w.Comment(t, comments, map[string]any{"body": "Thursday.", "reply_to": root}, leaver)
		w.Leave(t, root, leaver)
		reply := w.Comment(t, comments, map[string]any{
			"body": "Can you confirm?", "reply_to": root, "mentions": []map[string]any{{"target": "session:" + leaver}},
		}, "alice")
		testserver.RelaySeededIntents(t, w.Served, w.Database, reply)
		w.MentionSettled(t, reply, "session:"+leaver, state)
		since := w.Since(t)
		w.Must(t, http.MethodPatch, "/api/v1/comments/"+reply, map[string]any{"body": "Can you confirm Friday?"}, "alice")
		want := map[apitest.AtCommitAddressee]string{apitest.SessionAddressee(atCommitWriter): "author"}
		if state == "failed" {
			want[apitest.SessionAddressee(leaver)] = "author"
		}
		return w.Single(t, "comment.edited", since, want)
	}
}

func atCommitMentioned(route, mentioned string, edit bool) func(t *testing.T) testserver.AtCommitCase {
	return func(t *testing.T) testserver.AtCommitCase {
		w := newAtCommitWorld(t, testserver.TestServerOptions{})
		key, _ := w.Issue(t)
		w.Route(t, key, route)
		event := w.Mention(t, "/api/v1/issues/"+key+"/comments", map[string]any{}, mentioned, edit)
		parsed, err := model.ParseRoute(route)
		if err != nil {
			t.Fatalf("parse the route %q: %v", route, err)
		}
		return w.Of(event, map[apitest.AtCommitAddressee]string{{Kind: parsed.Kind, Id: parsed.ID}: "route"})
	}
}
