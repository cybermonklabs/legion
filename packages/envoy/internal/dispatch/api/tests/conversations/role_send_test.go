//go:build testhooks

package conversations_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/listenerwire"
)

type toldRoleSender struct {
	during func(rolesend.Request)

	mu    sync.Mutex
	next  []rolesend.Answer
	asked []rolesend.Request
}

func (s *toldRoleSender) Send(_ context.Context, request rolesend.Request) rolesend.Answer {
	if s.during != nil {
		s.during(request)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, request)
	if len(s.next) == 0 {
		return rolesend.Answer{Outcome: rolesend.Refused, Reason: "the_test_told_no_answer"}
	}
	answer := s.next[0]
	s.next = s.next[1:]
	if answer.EventID == "" && (answer.Outcome == rolesend.Delivered || answer.Outcome == rolesend.Stored) {
		answer.EventID = request.Envelope.EventID
	}
	return answer
}

func (s *toldRoleSender) tell(answers ...rolesend.Answer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next, s.asked = answers, nil
}

func (s *toldRoleSender) Requests() []rolesend.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asked)
}

type holderReads struct {
	url string

	mu     sync.Mutex
	answer http.HandlerFunc
}

func newHolderReads(t *testing.T) *holderReads {
	t.Helper()
	reads := &holderReads{answer: nobodyHolds}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("%s %s reached the listener, want no message to a role sent through it", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		reads.mu.Lock()
		answer := reads.answer
		reads.mu.Unlock()
		answer(w, r)
	}))
	testcleanup.Add(t, server.Close)
	reads.url = server.URL
	return reads
}

func (r *holderReads) Set(answer http.HandlerFunc) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answer = answer
}

func nobodyHolds(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"error":"no holder for role ` + apitest.ServedRole + `","reason":"unclaimed"}`))
}

func readFails(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusInternalServerError)
	_, _ = w.Write([]byte(`{"error":"the role store does not answer"}`))
}

func readGetsNoAnswer(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }

type roleSendRig struct {
	handler  http.Handler
	database *store.Store
	server   *api.ServerForTest
	issue    string
	reads    *holderReads
	sender   *toldRoleSender
}

func newRoleSendRig(t *testing.T, options ...func(*testserver.TestServerOptions)) *roleSendRig {
	t.Helper()
	rig := &roleSendRig{reads: newHolderReads(t), sender: &toldRoleSender{}}
	input := testserver.TestServerOptions{EnvoyURL: rig.reads.url, EnvoyTimeout: apitest.PastAnyRun, RoleSender: rig.sender}
	for _, option := range options {
		option(&input)
	}
	var deps core.Deps
	rig.handler, rig.database, deps = testserver.NewTestServer(t, input)
	rig.server = testserver.DirectServer(deps)
	rig.issue = apitest.CreateInteractionIssue(t, rig.handler, "TEST", "A message for a role", "before").Key
	return rig
}

func (rig *roleSendRig) Seed(t *testing.T, kind string) listenerwire.DispatchPost {
	t.Helper()
	return testserver.SeedKeptAttempt(t, rig.server, rig.database, rig.issue, kind, "role:"+apitest.ServedRole).Post
}

func (rig *roleSendRig) Create(t *testing.T, kind string) listenerwire.DispatchPost {
	t.Helper()
	testserver.RelayBesideServing(t, rig.handler)
	path, body := "/comments", map[string]any{
		"body": "For the role.", "mentions": []map[string]any{{"target": "role:" + apitest.ServedRole}},
	}
	if kind == listenerwire.DispatchPostMessage {
		path, body = "/messages", map[string]any{"body": "For the role.", "target": "role:" + apitest.ServedRole, "delivery": "steer"}
	}
	response := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+path, body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("write the %s: status=%d body=%s", kind, response.Code, response.Body.String())
	}
	created := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, response)
	testserver.AwaitIntentsSettled(t, rig.database, created.ID)
	return listenerwire.DispatchPost{Kind: kind, ID: created.ID}
}

func (rig *roleSendRig) retry(t *testing.T, post listenerwire.DispatchPost) {
	t.Helper()
	path, body := "/api/v1/comments/", map[string]any{"target": "role:" + apitest.ServedRole, "delivery": "steer"}
	if post.Kind == listenerwire.DispatchPostMessage {
		path, body = "/api/v1/messages/", map[string]any{"delivery": "steer"}
	}
	response := apitest.DispatchRequest(t, rig.handler, http.MethodPost, path+post.ID+"/deliveries", body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("retry the %s: status=%d body=%s", post.Kind, response.Code, response.Body.String())
	}
	testserver.AwaitIntentsSettled(t, rig.database, post.ID)
}

func requireKeys(t *testing.T, requests []rolesend.Request, post listenerwire.DispatchPost, keys ...string) {
	t.Helper()
	if len(requests) != len(keys) {
		t.Fatalf("the relay made %d sends, want %d: %+v", len(requests), len(keys), requests)
	}
	for index, request := range requests {
		envelope, key := request.Envelope, keys[index]
		if envelope.DedupeKey != key || request.PublicationID != key {
			t.Errorf("try %d went under the key %q and the id %q, want %q for both", index+1, envelope.DedupeKey, request.PublicationID, key)
		}
		if envelope.Source != "dispatch" || envelope.Role != "" || envelope.MentionDedupeKeys != nil ||
			envelope.SourceEventID != "dispatch-post:"+post.Kind+":"+post.ID || envelope.Topic != "notifications.role."+apitest.ServedRole ||
			request.Role != apitest.ServedRole || request.ConnectedOnly || !slices.Equal(request.Projects, []string{"TEST"}) {
			t.Errorf("try %d was %+v, want the post %+v to the role %s alone", index+1, request, post, apitest.ServedRole)
		}
		if kind := bus.ClassifyKeptCopy(envelope); kind != bus.KeptCopyDispatchDelivery {
			t.Errorf("a copy of try %d that is kept is of kind %d, want %d: its end is told to Dispatch by that kind", index+1, kind, bus.KeptCopyDispatchDelivery)
		}
	}
	if first := requests[0].Envelope.EventID; first == "" || first == requests[1].Envelope.EventID {
		t.Errorf("both tries carried the event id %q, want one of its own for each", first)
	}
}

func TestASendWithACheckOfItsOwnDoesNotTakeTheRoleService(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("owed"))
	joiner := f.ReportJoin(t, f.Take(t, "join", f.Team), apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	owed, reviewer := f.Take(t, "owed", f.Team), f.Worker(t, "session-reviewer")
	binding := f.ConfirmAt(t, owed, reviewer, apitest.TaskWorkflowHead)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, testserver.FailedBuild())
	f.ConfirmAt(t, f.Workflow(t).CIFailures[0].Fix, joiner, apitest.TaskWorkflowHead)
	f.ReportReview(t, owed, binding, reviewer, "fail")
	var finding string
	if err := f.Database.Pool.QueryRow(t.Context(), `select dedupe_id from delivery_intents where starts_with(dedupe_id, $1)`,
		core.TaskFixFindingIntentPrefixForTest).Scan(&finding); err != nil {
		t.Fatalf("read the finding that the failed review owes the active fix: %v", err)
	}

	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		joiner.Token: {Title: "joiner", Capabilities: []string{"steer"}},
	}, map[string]string{apitest.ServedRole: joiner.Token})
	listened, roles := apitest.NewListenerLog(t, listener.Url), &toldRoleSender{}
	deps := (*api.ServerDepsForTest(f.Served))
	deps.Envoy = envoy.New(listened.Url, envoy.WithTimeout(apitest.PastAnyRun), envoy.WithAccountTokenFile(apitest.TestEnvoyAccountTokenFile(t, listened.Url)))
	deps.RoleSender = roles
	relay := testserver.DirectServer(deps)
	for _, row := range []struct {
		name, target, addressee, state string
		sends                          int
	}{
		{"a finding addressed to a role", "role:" + apitest.ServedRole, apitest.ServedRole, model.IntentRefused, 0},
		{"the check passes", "role:" + apitest.ServedRole, joiner.Token, model.IntentSent, 1},
		{"the role lookup finds no holder", "role:unheld", joiner.Token, model.IntentFailed, 0},
		{"a finding addressed to a session", "session:" + joiner.Token, joiner.Token, model.IntentSent, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := len(listened.SendsOf("For the role."))
			post := testserver.SeedKeptAttempt(t, relay, f.Database, f.Issue.Key, listenerwire.DispatchPostMessage, row.target).Post
			if _, err := f.Database.Pool.Exec(t.Context(), `update delivery_intents set dedupe_id = $2, addressee = $3 where post_id = $1`,
				post.ID, finding, row.addressee); err != nil {
				t.Fatalf("make the message for %s the finding: %v", row.target, err)
			}
			testserver.RequireRelayed(t, relay, post.ID)
			if intent := testserver.IntentOfPost(t, f.Database, post.ID); intent.State != row.state {
				t.Errorf("the finding for %s ended %s (%s), want %s", row.target, intent.State, core.DerefForTest(intent.LastError), row.state)
			}
			if asked, sends := roles.Requests(), len(listened.SendsOf("For the role."))-before; len(asked) != 0 || sends != row.sends {
				t.Errorf("the role service was asked %+v and the listener took %d sends, want no ask and %d sends",
					asked, sends, row.sends)
			}
		})
	}
}

func TestEachTryOfAPostGoesUnderTheKeyOfItsIntent(t *testing.T) {
	t.Parallel()
	const first, second = "s-role-first", "s-role-second"
	unavailable := rolesend.Answer{Outcome: rolesend.Unavailable}
	delivered := rolesend.Answer{Outcome: rolesend.Delivered, Holder: first}
	kinds := []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage}
	t.Run("tries of the relay", func(t *testing.T) {
		t.Parallel()
		rig := newRoleSendRig(t)
		for _, kind := range kinds {
			for _, row := range []struct {
				name                  string
				firstRead, secondRead http.HandlerFunc
				crash                 bool
			}{
				{"held", apitest.Holds(first, "steer"), apitest.Holds(first, "steer"), false},
				{"not held", nobodyHolds, nobodyHolds, false},
				{"held only at the second try", nobodyHolds, apitest.Holds(first, "steer"), false},
				{"held by another session at the second try", apitest.Holds(first, "steer"), apitest.Holds(second, "steer"), false},
				{"after a crash between the send and its record", apitest.Holds(first, "steer"), apitest.Holds(first, "steer"), true},
			} {
				t.Run(kind+", "+row.name, func(t *testing.T) {
					post := rig.Seed(t, kind)
					rig.reads.Set(row.firstRead)
					if row.crash {
						rig.sender.tell(delivered, delivered)
						ctx, die := context.WithCancel(t.Context())
						_, err := api.ServerRelayIntentForTest(rig.server, ctx, testserver.IntentOfPost(t, rig.database, post.ID), nil, model.Fence{OnAnswered: die})
						if err == nil {
							t.Fatal("the relay recorded an answer after its process was gone")
						}
					} else {
						rig.sender.tell(unavailable, delivered)
						testserver.RequireRelayed(t, rig.server, post.ID)
					}
					if state := apitest.AttemptOfPost(t, rig.database, post, 1).State; state != model.DeliveryStatePending {
						t.Fatalf("after its first try the attempt is %s, want it pending", state)
					}
					rig.reads.Set(row.secondRead)
					testserver.RequireRelayed(t, rig.server, post.ID)
					requireKeys(t, rig.sender.Requests(), post, "publish.kept-"+post.ID, "publish.kept-"+post.ID)
					if state := apitest.AttemptOfPost(t, rig.database, post, 1).State; state != model.DeliveryStateSent {
						t.Errorf("after its second try the attempt is %s, want it sent", state)
					}
				})
			}
		}
	})
	t.Run("a Retry", func(t *testing.T) {
		t.Parallel()
		rig := newRoleSendRig(t)
		for _, kind := range kinds {
			t.Run(kind, func(t *testing.T) {
				rig.sender.tell(rolesend.Answer{Outcome: rolesend.Refused, Reason: "unclaimed"}, delivered)
				post := rig.Create(t, kind)
				rig.retry(t, post)
				intents := testserver.IntentsOf(t, rig.database, post.ID)
				if len(intents) != 2 {
					t.Fatalf("the post holds %+v, want both attempts' intents", intents)
				}
				firstKey, retryKey := intents[0].DedupeID, intents[0].DedupeID
				if kind == listenerwire.DispatchPostComment {
					firstKey = post.ID + ":role:" + apitest.ServedRole + ":steer"
					retryKey = firstKey + ":2"
				}
				if intents[0].DedupeID != firstKey || intents[1].DedupeID != retryKey {
					t.Errorf("the intents keep %q and %q, want %q and %q", intents[0].DedupeID, intents[1].DedupeID, firstKey, retryKey)
				}
				requireKeys(t, rig.sender.Requests(), post, "publish."+firstKey, "publish."+retryKey)
			})
		}
	})
}

func TestAnAttemptOfALaterReleaseIsNotSentToTheRoleService(t *testing.T) {
	t.Parallel()
	rig := newRoleSendRig(t)
	for name, age := range map[string]string{"due": "0 hours", "past its limit": "73 hours"} {
		t.Run(name, func(t *testing.T) {
			post := rig.Seed(t, listenerwire.DispatchPostMessage)
			rig.reads.Set(apitest.Holds("s-role-holder", "steer"))
			rig.sender.tell()
			if _, err := rig.database.Pool.Exec(t.Context(), `update delivery_intents set created_at = now() - $2::interval where post_id = $1`, post.ID, age); err != nil {
				t.Fatalf("age the message's intent: %v", err)
			}
			apitest.LaterReleaseTakesTheAttempt(t, rig.database, post.ID)
			own, err := testserver.ReadDeliveryIntents(t.Context(), rig.database.Pool, `post_id = $1::uuid and post_kind = 'message'`, post.ID)
			if err != nil || len(own) != 1 {
				t.Fatalf("the message's own intents are %+v (%v), want one", own, err)
			}
			if outcome, err := api.ServerRelayIntentForTest(rig.server, t.Context(), own[0], nil, model.Fence{}); err != nil || !outcome.LeftToLaterRelease {
				t.Errorf("the relay answered %+v (%v), want the attempt left to the later release", outcome, err)
			}
			if requests := rig.sender.Requests(); len(requests) != 0 {
				t.Errorf("the role service was asked %+v, want nothing", requests)
			}
			if state := apitest.AttemptOfPost(t, rig.database, post, 1).State; state != model.DeliveryStatePending {
				t.Errorf("the attempt is %s, want it pending", state)
			}
			if comments := apitest.UndeliveredComments(t, rig.database); len(comments) != 0 {
				t.Errorf("the relay left the undelivered comments %q, want none", comments)
			}
		})
	}
	for _, tried := range []bool{false, true} {
		name := "taken immediately before the first send"
		if tried {
			name = "taken immediately before a later send"
		}
		t.Run(name, func(t *testing.T) {
			stamp := storetest.NewStatementGate()
			rig := newRoleSendRig(t, func(input *testserver.TestServerOptions) { input.Tracer = stamp })
			post := rig.Seed(t, listenerwire.DispatchPostMessage)
			if tried {
				if _, err := rig.database.Pool.Exec(t.Context(),
					`update delivery_intents set first_tried_at = created_at where post_id = $1`, post.ID); err != nil {
					t.Fatalf("record the earlier try: %v", err)
				}
			}
			intent := testserver.IntentOfPost(t, rig.database, post.ID)
			var taken bool
			stamp.Arm(apitest.StampsAFirstTry, func(context.Context, *pgx.Conn) {
				taken = true
				apitest.LaterReleaseTakesTheAttempt(t, rig.database, post.ID)
			})
			if outcome, err := api.ServerRelayIntentForTest(rig.server, t.Context(), intent, nil, model.Fence{}); err != nil || outcome != (model.IntentOutcome{LeftToLaterRelease: true, Unsent: true}) {
				t.Errorf("the relay answered %+v (%v), want the attempt left to the later release", outcome, err)
			}
			if !taken {
				t.Error("the relay did not recheck ownership before the send")
			}
			if requests := rig.sender.Requests(); len(requests) != 0 {
				t.Errorf("the role service took %d requests, want none", len(requests))
			}
			for _, held := range testserver.IntentsOf(t, rig.database, post.ID) {
				if held.PostKind == model.IntentPostMessage && tried {
					if held.FirstTriedAt == nil || !held.FirstTriedAt.Equal(*intent.FirstTriedAt) {
						t.Errorf("the taken intent's first try is %v, want the earlier %v", held.FirstTriedAt, intent.FirstTriedAt)
					}
				} else if held.FirstTriedAt != nil {
					t.Errorf("the %s intent has first try %v, want none", held.PostKind, held.FirstTriedAt)
				}
			}
		})
	}
}

const (
	unconfirmedSend = "Envoy did not confirm that it took the message for the role; the message may already have been delivered."
	unreadSend      = "Envoy stored the message for the role, and no session confirmed in time that it read it; the message may already have been delivered."
	holderLacksMode = "session s-role-holder (Holder) does not advertise steer"
)

func TestTheRelayRecordsWhatTheRoleServiceAnswered(t *testing.T) {
	t.Parallel()
	const holder, other = "s-role-holder", "s-role-other"
	refused := func(reason string) rolesend.Answer { return rolesend.Answer{Outcome: rolesend.Refused, Reason: reason} }
	unavailable := func(reason string) rolesend.Answer {
		return rolesend.Answer{Outcome: rolesend.Unavailable, Reason: reason}
	}
	ended := func(reason string) rolesend.Answer {
		return rolesend.Answer{Outcome: rolesend.EndedByEnvoy, Reason: reason}
	}
	held := apitest.Holds(holder, "steer")
	t.Run("the answer", func(t *testing.T) {
		t.Parallel()
		rig := newRoleSendRig(t)
		for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
			for _, row := range []struct {
				name    string
				read    http.HandlerFunc
				answers []rolesend.Answer
				want    apitest.RecordedAttempt
				waits   string
			}{
				{"delivered, to a holder that it names", held,
					[]rolesend.Answer{{Outcome: rolesend.Delivered, EventID: "stored-first", Holder: other}},
					apitest.RecordedAttempt{State: "sent", Session: other, Envelope: "stored-first"}, ""},
				{"delivered, with no holder named", held,
					[]rolesend.Answer{{Outcome: rolesend.Delivered, EventID: "stored-first"}},
					apitest.RecordedAttempt{State: "sent", Session: holder, Envelope: "stored-first"}, ""},
				{"stored, after a holder was recorded", held,
					[]rolesend.Answer{unavailable(""), {Outcome: rolesend.Stored, EventID: "stored-first"}},
					apitest.RecordedAttempt{State: "queued", Envelope: "stored-first"}, ""},
				{"stored, for a role that nobody holds", nobodyHolds,
					[]rolesend.Answer{{Outcome: rolesend.Stored, EventID: "stored-first"}},
					apitest.RecordedAttempt{State: "queued", Envelope: "stored-first"}, ""},
				{"delivered, after a read of the holder that answers 500", readFails,
					[]rolesend.Answer{{Outcome: rolesend.Delivered, EventID: "stored-first", Holder: other}},
					apitest.RecordedAttempt{State: "sent", Session: other, Envelope: "stored-first"}, ""},
				{"delivered, after a read of the holder that answers nothing", readGetsNoAnswer,
					[]rolesend.Answer{{Outcome: rolesend.Delivered, EventID: "stored-first"}},
					apitest.RecordedAttempt{State: "sent", Envelope: "stored-first"}, ""},
				{"delivered, to a holder that does not advertise the mode", apitest.Holds(holder, "aside"),
					[]rolesend.Answer{{Outcome: rolesend.Delivered, EventID: "stored-first", Holder: holder}},
					apitest.RecordedAttempt{State: "sent", Session: holder, Envelope: "stored-first"}, ""},

				{"refused with unclaimed", held, []rolesend.Answer{refused("unclaimed")},
					apitest.RecordedAttempt{State: "failed", Session: holder, Failure: "no session holds this role, and Envoy kept nothing (`unclaimed`)"}, ""},
				{"refused with holder_lapsed", held, []rolesend.Answer{refused("holder_lapsed")},
					apitest.RecordedAttempt{State: "failed", Session: holder, Failure: "the session that holds this role does not answer, and Envoy kept nothing (`holder_lapsed`)"}, ""},
				{"refused with sender_mismatch", held, []rolesend.Answer{refused("sender_mismatch")},
					apitest.RecordedAttempt{State: "failed", Session: holder, Failure: "it names another sender than Dispatch (`sender_mismatch`)"}, ""},
				{"refused with no_source_session", held, []rolesend.Answer{refused("no_source_session")},
					apitest.RecordedAttempt{State: "failed", Session: holder, Failure: "no session took it, and Envoy keeps nothing that names no sender (`no_source_session`)"}, ""},
				{"refused with too_large", held, []rolesend.Answer{refused("too_large")},
					apitest.RecordedAttempt{State: "failed", Session: holder, Failure: "it is too large for Envoy (`too_large`)"}, ""},
				{"refused with key_taken", held, []rolesend.Answer{refused("key_taken")},
					apitest.RecordedAttempt{State: "failed", Session: holder, Failure: "Envoy already holds another message under its id (`key_taken`)"}, ""},
				{"refused with a word that nobody knows", held, []rolesend.Answer{refused("a_later_word")},
					apitest.RecordedAttempt{State: "failed", Session: holder, Failure: "`a_later_word`"}, ""},
				{"refused with a bare 400", held, []rolesend.Answer{rolesend.StatusAnswer(400)},
					apitest.RecordedAttempt{State: "failed", Session: holder, Failure: "Envoy found a fault in Dispatch's request (`bad_request`)"}, ""},
				{"refused with forbidden_mode, by the holder that was read", apitest.Holds(holder, "aside"), []rolesend.Answer{refused("forbidden_mode")},
					apitest.RecordedAttempt{State: "failed", Session: holder, Failure: holderLacksMode, ResolveError: holderLacksMode}, ""},
				{"refused with forbidden_mode, by a holder that was not read so", held, []rolesend.Answer{refused("forbidden_mode")},
					apitest.RecordedAttempt{State: "failed", Session: holder, Failure: "the session that holds this role does not take this kind of message (`forbidden_mode`)"}, ""},

				{"ended as expired", held, []rolesend.Answer{unavailable("maybe_stored"), ended("expired")},
					apitest.RecordedAttempt{State: "failed", Session: holder, Failure: unreadSend}, ""},
				{"ended by the recipient", held, []rolesend.Answer{unavailable("maybe_stored"), ended("recipient_refused")},
					apitest.RecordedAttempt{State: "failed", Session: holder, Failure: "the session that held the role could not take it (`recipient_refused`)"}, ""},
				{"ended with a word that nobody knows", held, []rolesend.Answer{ended("a_later_word")},
					apitest.RecordedAttempt{State: "failed", Session: holder, Failure: unconfirmedSend}, ""},

				{"unavailable", held, []rolesend.Answer{unavailable("")},
					apitest.RecordedAttempt{State: "pending", Session: holder}, "Envoy could not take it"},
				{"a missing right", held, []rolesend.Answer{rolesend.StatusAnswer(403)},
					apitest.RecordedAttempt{State: "pending", Session: holder}, "Envoy could not take it"},
				{"refused with forbidden_caller", held, []rolesend.Answer{refused("forbidden_caller")},
					apitest.RecordedAttempt{State: "pending", Session: holder}, "Envoy did not let Dispatch send to this role (`forbidden_caller`)"},
				{"refused with topic_not_in_project", held, []rolesend.Answer{refused("topic_not_in_project")},
					apitest.RecordedAttempt{State: "pending", Session: holder}, "Envoy did not let Dispatch send to this role's project (`topic_not_in_project`)"},
				{"maybe_stored, then unavailable", held, []rolesend.Answer{unavailable("maybe_stored"), unavailable("")},
					apitest.RecordedAttempt{State: "pending", Session: holder}, unconfirmedSend},
				{"maybe_stored, then a refusal", held, []rolesend.Answer{unavailable("maybe_stored"), refused("key_taken")},
					apitest.RecordedAttempt{State: "failed", Session: holder, Failure: unconfirmedSend}, ""},
			} {
				t.Run(kind+", "+row.name, func(t *testing.T) {
					post := rig.Seed(t, kind)
					rig.reads.Set(row.read)
					rig.sender.tell(row.answers...)
					var delivered []string
					fence := model.Fence{OnDelivered: func(destination string) { delivered = append(delivered, destination) }}
					for _, answer := range row.answers {
						outcome, err := api.ServerRelayIntentForTest(rig.server, t.Context(), testserver.IntentOfPost(t, rig.database, post.ID), nil, fence)
						if err != nil {
							t.Fatalf("relay the %s: %v", kind, err)
						}
						if outcome.Unsent {
							t.Errorf("the relay that got %+v says that it made no send, want its send counted", answer)
						}
					}
					if told := map[string][]string{"sent": {"role_forward"}, "queued": {"role_kept"}}[row.want.State]; !slices.Equal(delivered, told) {
						t.Errorf("the relay reported deliveries to %q, want %q", delivered, told)
					}
					want := row.want
					if kind == listenerwire.DispatchPostMessage {
						want.ResolveError = ""
					}
					if got := apitest.AttemptOfPost(t, rig.database, post, 1); got != want {
						t.Errorf("the attempt is\n%+v, want\n%+v", got, want)
					}
					if sends := len(rig.sender.Requests()); sends != len(row.answers) {
						t.Errorf("the relay made %d sends, want %d", sends, len(row.answers))
					}
					intent := testserver.IntentOfPost(t, rig.database, post.ID)
					if last := core.DerefForTest(intent.LastError); last != want.Failure+row.waits || (intent.State == model.IntentPending) != (want.State == model.DeliveryStatePending) {
						t.Errorf("the intent is %s with the error %q, want the error %q beside an attempt that is %s", intent.State, last, want.Failure+row.waits, want.State)
					}
				})
			}
		}
	})

	t.Run("past the hold's deadline", func(t *testing.T) {
		t.Parallel()
		rig := newRoleSendRig(t)
		for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
			post := rig.Seed(t, kind)
			rig.reads.Set(held)
			rig.sender.tell(rolesend.Answer{Outcome: rolesend.NotSent})
			_, err := api.ServerRelayIntentForTest(rig.server, t.Context(), testserver.IntentOfPost(t, rig.database, post.ID), nil, model.Fence{})
			if !errors.Is(err, model.ErrFencePassed) || !errors.Is(err, model.ErrRelayUnsent) {
				t.Errorf("the relay of the %s answered %v, want both %v and %v", kind, err, model.ErrFencePassed, model.ErrRelayUnsent)
			}
			if got := apitest.AttemptOfPost(t, rig.database, post, 1); got != (apitest.RecordedAttempt{State: "pending"}) {
				t.Errorf("the %s's attempt is %+v, want it as before the relay", kind, got)
			}
			if intent := testserver.IntentOfPost(t, rig.database, post.ID); intent.State != model.IntentPending || intent.AttemptCount != 0 || intent.LastError != nil {
				t.Errorf("the %s's intent is %+v, want it pending with no try counted", kind, intent)
			}
		}
	})

	t.Run("a message for a running session alone", func(t *testing.T) {
		t.Parallel()
		rig := newRoleSendRig(t)
		post := rig.Seed(t, listenerwire.DispatchPostMessage)
		if _, err := rig.database.Pool.Exec(t.Context(), `update message_deliveries set connected_only = $2 where message_id = $1`,
			post.ID, model.ConnectedOnlyColumn(true)); err != nil {
			t.Fatalf("mark the message for a running session alone: %v", err)
		}
		rig.reads.Set(held)
		rig.sender.tell(refused("session_stopped"))
		testserver.RequireRelayed(t, rig.server, post.ID)
		want := apitest.RecordedAttempt{State: "failed", Session: holder, Failure: "no running session holds this role (`session_stopped`)"}
		if got := apitest.AttemptOfPost(t, rig.database, post, 1); got != want {
			t.Errorf("the attempt is\n%+v, want\n%+v", got, want)
		}
		if requests := rig.sender.Requests(); len(requests) != 1 || !requests[0].ConnectedOnly {
			t.Errorf("the relay asked %+v, want one send for a running session alone", requests)
		}
	})

	t.Run("maybe_stored, and no other answer until the limit", func(t *testing.T) {
		t.Parallel()
		rig := newRoleSendRig(t)
		for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
			for _, row := range []struct {
				name, age string
				sends     int
			}{
				{"it ends before a send", "25 hours", 2},
				{"it ends after a send", "23 hours 56 minutes", 3},
			} {
				t.Run(kind+", "+row.name, func(t *testing.T) {
					post := rig.Seed(t, kind)
					rig.reads.Set(held)
					rig.sender.tell(unavailable("maybe_stored"), unavailable(""), unavailable(""))
					testserver.RequireRelayed(t, rig.server, post.ID)
					testserver.RequireRelayed(t, rig.server, post.ID)
					if _, err := rig.database.Pool.Exec(t.Context(), `
						update delivery_intents set created_at = created_at - $2::text::interval,
						       first_tried_at = first_tried_at - $2::text::interval, attempt_count = 20 where post_id = $1
					`, post.ID, row.age); err != nil {
						t.Fatalf("put the message's commit and its first try back by %s: %v", row.age, err)
					}
					testserver.RequireRelayed(t, rig.server, post.ID)
					want := apitest.RecordedAttempt{State: "failed", Session: holder, Failure: unconfirmedSend}
					if got := apitest.AttemptOfPost(t, rig.database, post, 1); got != want {
						t.Errorf("the attempt is\n%+v, want\n%+v", got, want)
					}
					if sends := len(rig.sender.Requests()); sends != row.sends {
						t.Errorf("the relay made %d sends, want %d", sends, row.sends)
					}
				})
			}
		}
	})

	t.Run("a copy that was kept and has expired", func(t *testing.T) {
		t.Parallel()
		rig := newRoleSendRig(t)
		expire := func(t *testing.T, post listenerwire.DispatchPost, envelope string) {
			t.Helper()
			tx, err := rig.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatalf("begin the record of the copy's end: %v", err)
			}
			defer tx.Rollback(context.Background())
			if err := store.RecordKeptDeliveryExpiry(t.Context(), tx, store.KeptDeliveryExpiry{
				EnvelopeID: envelope, Role: apitest.ServedRole, PostKind: post.Kind, PostID: post.ID,
			}, false); err != nil {
				t.Fatalf("record the end of the copy %s: %v", envelope, err)
			}
			table, id := "comment_deliveries", "comment_id"
			if post.Kind == listenerwire.DispatchPostMessage {
				table, id = "message_deliveries", "message_id"
			}
			if _, err := tx.Exec(t.Context(), `update `+table+` set state = 'failed', envelope_id = null where `+id+` = $1 and state = 'queued'`, post.ID); err != nil {
				t.Fatalf("settle the attempt that the copy was kept for: %v", err)
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatalf("commit the end of the copy: %v", err)
			}
		}
		for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
			t.Run(kind+", kept with a lost answer, then tried again", func(t *testing.T) {
				post := rig.Seed(t, kind)
				rig.reads.Set(nobodyHolds)
				rig.sender.tell(unavailable("maybe_stored"), rolesend.Answer{Outcome: rolesend.Stored})
				testserver.RequireRelayed(t, rig.server, post.ID)
				requests := rig.sender.Requests()
				if len(requests) != 1 {
					t.Fatalf("the relay made %d sends before expiry, want one: %+v", len(requests), requests)
				}
				expire(t, post, requests[0].Envelope.EventID)
				testserver.RequireRelayed(t, rig.server, post.ID)
				requests = rig.sender.Requests()
				if len(requests) != 2 {
					t.Fatalf("the relay made %d sends after expiry, want two: %+v", len(requests), requests)
				}
				want := apitest.RecordedAttempt{State: "queued", Envelope: requests[1].Envelope.EventID}
				if got := apitest.AttemptOfPost(t, rig.database, post, 1); got != want {
					t.Errorf("the attempt is\n%+v, want\n%+v", got, want)
				}
			})
		}
		for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
			t.Run(kind+", kept, then retried by a person", func(t *testing.T) {
				rig.reads.Set(nobodyHolds)
				rig.sender.tell(rolesend.Answer{Outcome: rolesend.Stored}, rolesend.Answer{Outcome: rolesend.Stored})
				post := rig.Create(t, kind)
				requests := rig.sender.Requests()
				if len(requests) != 1 {
					t.Fatalf("the relay made %d sends before expiry, want one: %+v", len(requests), requests)
				}
				expire(t, post, requests[0].Envelope.EventID)
				rig.retry(t, post)
				requests = rig.sender.Requests()
				if len(requests) != 2 {
					t.Fatalf("the relay made %d sends after the Retry, want two: %+v", len(requests), requests)
				}
				want := apitest.RecordedAttempt{State: "queued", Envelope: requests[1].Envelope.EventID}
				if got := apitest.AttemptOfPost(t, rig.database, post, 2); got != want {
					t.Errorf("the Retry's attempt is\n%+v, want\n%+v", got, want)
				}
			})
		}
	})
}
