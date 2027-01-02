//go:build testhooks

package delivery_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/poolguard"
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

func (s *toldRoleSender) requests() []rolesend.Request {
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

func (r *holderReads) set(answer http.HandlerFunc) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answer = answer
}

func nobodyHolds(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"error":"no holder for role ` + servedRole + `","reason":"unclaimed"}`))
}

func readFails(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusInternalServerError)
	_, _ = w.Write([]byte(`{"error":"the role store does not answer"}`))
}

func readUnavailable(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte(`{"error":"the role store is away"}`))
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
	input := testserver.TestServerOptions{EnvoyURL: rig.reads.url, EnvoyTimeout: apitest.PastAnyRun, RoleSender: rig.sender, RolesAtService: true}
	for _, option := range options {
		option(&input)
	}
	var deps core.Deps
	rig.handler, rig.database, deps = testserver.NewTestServer(t, input)
	rig.server = testserver.DirectServer(deps)
	rig.issue = apitest.CreateInteractionIssue(t, rig.handler, "TEST", "A message for a role", "before").Key
	return rig
}

// newSplitRoleSendRig is a rig whose API is served by a process that relays nothing and has no RoleSender.
func newSplitRoleSendRig(t *testing.T) *roleSendRig {
	t.Helper()
	rig := newRoleSendRig(t, func(input *testserver.TestServerOptions) { input.RoleSender = nil })
	relays := *api.ServerDepsForTest(rig.server)
	relays.RoleSender = rig.sender
	rig.server = testserver.DirectServer(relays)
	return rig
}

func (rig *roleSendRig) exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func (rig *roleSendRig) seed(t *testing.T, kind string) listenerwire.DispatchPost {
	t.Helper()
	return testserver.SeedKeptAttempt(t, rig.server, rig.database, rig.issue, kind, "role:"+servedRole).Post
}

func (rig *roleSendRig) create(t *testing.T, kind string) listenerwire.DispatchPost {
	t.Helper()
	testserver.RelayBesideServing(t, rig.handler)
	path, body := "/comments", map[string]any{
		"body": "For the role.", "mentions": []map[string]any{{"target": "role:" + servedRole}},
	}
	if kind == listenerwire.DispatchPostMessage {
		path, body = "/messages", map[string]any{"body": "For the role.", "target": "role:" + servedRole, "delivery": "steer"}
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
	path, body := "/api/v1/comments/", map[string]any{"target": "role:" + servedRole, "delivery": "steer"}
	if post.Kind == listenerwire.DispatchPostMessage {
		path, body = "/api/v1/messages/", map[string]any{"delivery": "steer"}
	}
	response := apitest.DispatchRequest(t, rig.handler, http.MethodPost, path+post.ID+"/deliveries", body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("retry the %s: status=%d body=%s", post.Kind, response.Code, response.Body.String())
	}
	testserver.AwaitIntentsSettled(t, rig.database, post.ID)
}

func TestEveryRoleTopicDispatchWritesSaysTheRolesProject(t *testing.T) {
	t.Parallel()
	rig := newRoleSendRig(t)
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		for _, named := range []struct{ role, topic string }{
			{"legion-infra-infra-9-planner", "notifications.role.INFRA.legion-infra-infra-9-planner"},
			{"lead-reviewer", "notifications.role._.lead-reviewer"},
		} {
			t.Run(kind+", "+named.role, func(t *testing.T) {
				post := testserver.SeedKeptAttempt(t, rig.server, rig.database, rig.issue, kind, "role:"+named.role).Post
				rig.sender.tell(rolesend.Answer{Outcome: rolesend.Stored})
				requireRelayed(t, rig.server, post.ID)
				requests := rig.sender.requests()
				if len(requests) != 1 {
					t.Fatalf("the relay made %d sends, want 1: %+v", len(requests), requests)
				}
				request := requests[0]
				if request.Envelope.Topic != named.topic {
					t.Errorf("the relay sent the %s on %q, want %q", kind, request.Envelope.Topic, named.topic)
				}
				if request.Role != named.role || !slices.Equal(request.Projects, []string{"TEST"}) {
					t.Errorf("the relay asked for role %q with projects %v, want role %q with the post's project TEST", request.Role, request.Projects, named.role)
				}
			})
		}
	}
}

func TestEachCopyOfAPostForARoleNamesTheHiddenProjectsOfThePost(t *testing.T) {
	t.Parallel()
	rig := newRoleSendRig(t)
	rig.exec(t, `update projects set visibility = 'private', owner = 'alice' where key = 'TEST'`)
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		t.Run(kind, func(t *testing.T) {
			post := rig.seed(t, kind)
			rig.sender.tell(rolesend.Answer{Outcome: rolesend.Refused, Reason: rolesend.TooLarge}, rolesend.Answer{Outcome: rolesend.Stored})
			requireRelayed(t, rig.server, post.ID)
			requests := rig.sender.requests()
			if len(requests) != 2 {
				t.Fatalf("the relay made %d sends, want the whole copy and the small one: %+v", len(requests), requests)
			}
			for index, request := range requests {
				var frame struct {
					Event struct {
						Protected []string `json:"protected_projects"`
					} `json:"event"`
				}
				if err := json.Unmarshal([]byte(request.Envelope.Payload), &frame); err != nil {
					t.Fatalf("decode copy %d: %v", index+1, err)
				}
				if !slices.Equal(frame.Event.Protected, []string{"TEST"}) {
					t.Errorf("copy %d names the hidden projects %q, want the post's project TEST: %s", index+1, frame.Event.Protected, request.Envelope.Payload)
				}
			}
		})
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
		legionkit.TaskFixFindingIntentPrefix).Scan(&finding); err != nil {
		t.Fatalf("read the finding that the failed review owes the active fix: %v", err)
	}

	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		joiner.Token: {title: "joiner", capabilities: []string{"steer"}},
	}, map[string]string{servedRole: joiner.Token})
	listened, roles := newListenerLog(t, listener.url), &toldRoleSender{}
	deps := (*api.ServerDepsForTest(f.Served))
	deps.Envoy = envoy.New(listened.url, envoy.WithTimeout(apitest.PastAnyRun), envoy.WithAccountTokenFile(apitest.TestEnvoyAccountTokenFile(t, listened.url)))
	deps.RoleSender, deps.RolesAtService = roles, true
	relay := testserver.DirectServer(deps)
	for _, row := range []struct {
		name, target, addressee, state string
		sends                          int
	}{
		{"a finding addressed to a role", "role:" + servedRole, servedRole, model.IntentRefused, 0},
		{"the check passes", "role:" + servedRole, joiner.Token, model.IntentSent, 1},
		{"the role lookup finds no holder", "role:unheld", joiner.Token, model.IntentFailed, 0},
		{"a finding addressed to a session", "session:" + joiner.Token, joiner.Token, model.IntentSent, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := len(listened.sendsOf("For the role."))
			post := testserver.SeedKeptAttempt(t, relay, f.Database, f.Issue.Key, listenerwire.DispatchPostMessage, row.target).Post
			if _, err := f.Database.Pool.Exec(t.Context(), `update delivery_intents set dedupe_id = $2, addressee = $3 where post_id = $1`,
				post.ID, finding, row.addressee); err != nil {
				t.Fatalf("make the message for %s the finding: %v", row.target, err)
			}
			requireRelayed(t, relay, post.ID)
			if intent := testserver.IntentOfPost(t, f.Database, post.ID); intent.State != row.state {
				t.Errorf("the finding for %s ended %s (%s), want %s", row.target, intent.State, core.DerefForTest(intent.LastError), row.state)
			}
			if asked, sends := roles.requests(), len(listened.sendsOf("For the role."))-before; len(asked) != 0 || sends != row.sends {
				t.Errorf("the role service was asked %+v and the listener took %d sends, want no ask and %d sends",
					asked, sends, row.sends)
			}
		})
	}
}

const (
	unconfirmedSend = "Envoy did not confirm that it took the message for the role; the message may already have been delivered."
	unreadSend      = "Envoy stored the message for the role, and no session confirmed in time that it read it; the message may already have been delivered."
	holderLacksMode = "session s-role-holder (Holder) does not advertise steer"
	idIsTaken       = "Envoy already holds another message under its id (`key_taken`)"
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
	held := holds(holder, "steer")
	t.Run("the answer", func(t *testing.T) {
		t.Parallel()
		rig := newRoleSendRig(t)
		for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
			for _, row := range []struct {
				name    string
				read    http.HandlerFunc
				answers []rolesend.Answer
				want    recordedAttempt
				waits   string
			}{
				{"delivered, to a holder that it names", held,
					[]rolesend.Answer{{Outcome: rolesend.Delivered, EventID: "stored-first", Holder: other}},
					recordedAttempt{state: "sent", session: other, envelope: "stored-first"}, ""},
				{"delivered, with no holder named", held,
					[]rolesend.Answer{{Outcome: rolesend.Delivered, EventID: "stored-first"}},
					recordedAttempt{state: "sent", session: holder, envelope: "stored-first"}, ""},
				{"stored, after a holder was recorded", held,
					[]rolesend.Answer{unavailable(""), {Outcome: rolesend.Stored, EventID: "stored-first"}},
					recordedAttempt{state: "queued", envelope: "stored-first"}, ""},
				{"stored, for a role that nobody holds", nobodyHolds,
					[]rolesend.Answer{{Outcome: rolesend.Stored, EventID: "stored-first"}},
					recordedAttempt{state: "queued", envelope: "stored-first"}, ""},
				{"delivered, after a read of the holder that answers 500", readFails,
					[]rolesend.Answer{{Outcome: rolesend.Delivered, EventID: "stored-first", Holder: other}},
					recordedAttempt{state: "sent", session: other, envelope: "stored-first"}, ""},
				{"delivered, after a read of the holder that answers nothing", readGetsNoAnswer,
					[]rolesend.Answer{{Outcome: rolesend.Delivered, EventID: "stored-first"}},
					recordedAttempt{state: "sent", envelope: "stored-first"}, ""},
				{"delivered, to a holder that does not advertise the mode", holds(holder, "aside"),
					[]rolesend.Answer{{Outcome: rolesend.Delivered, EventID: "stored-first", Holder: holder}},
					recordedAttempt{state: "sent", session: holder, envelope: "stored-first"}, ""},

				{"refused with unclaimed", held, []rolesend.Answer{refused("unclaimed")},
					recordedAttempt{state: "failed", session: holder, failure: "no session holds this role, and Envoy kept nothing (`unclaimed`)"}, ""},
				{"refused with holder_lapsed", held, []rolesend.Answer{refused("holder_lapsed")},
					recordedAttempt{state: "failed", session: holder, failure: "the session that holds this role does not answer, and Envoy kept nothing (`holder_lapsed`)"}, ""},
				{"refused with sender_mismatch", held, []rolesend.Answer{refused("sender_mismatch")},
					recordedAttempt{state: "failed", session: holder, failure: "it names another sender than Dispatch (`sender_mismatch`)"}, ""},
				{"refused with no_source_session", held, []rolesend.Answer{refused("no_source_session")},
					recordedAttempt{state: "failed", session: holder, failure: "no session took it, and Envoy keeps nothing that names no sender (`no_source_session`)"}, ""},
				{"refused with key_taken", held, []rolesend.Answer{refused("key_taken")},
					recordedAttempt{state: "failed", session: holder, failure: idIsTaken}, ""},
				{"refused with a word that nobody knows", held, []rolesend.Answer{refused("a_later_word")},
					recordedAttempt{state: "failed", session: holder, failure: "`a_later_word`"}, ""},
				{"refused with a bare 400", held, []rolesend.Answer{rolesend.StatusAnswer(400)},
					recordedAttempt{state: "failed", session: holder, failure: "Envoy found a fault in Dispatch's request (`bad_request`)"}, ""},
				{"refused with forbidden_mode, by the holder that was read", holds(holder, "aside"), []rolesend.Answer{refused("forbidden_mode")},
					recordedAttempt{state: "failed", session: holder, failure: holderLacksMode, resolveError: holderLacksMode}, ""},
				{"refused with forbidden_mode, by a holder that was not read so", held, []rolesend.Answer{refused("forbidden_mode")},
					recordedAttempt{state: "failed", session: holder, failure: "the session that holds this role does not take this kind of message (`forbidden_mode`)"}, ""},

				{"ended as expired", held, []rolesend.Answer{unavailable("maybe_stored"), ended("expired")},
					recordedAttempt{state: "failed", session: holder, failure: unreadSend}, ""},
				{"ended by the recipient", held, []rolesend.Answer{unavailable("maybe_stored"), ended("recipient_refused")},
					recordedAttempt{state: "failed", session: holder, failure: "the session that held the role could not take it (`recipient_refused`)"}, ""},
				{"ended with a word that nobody knows", held, []rolesend.Answer{ended("a_later_word")},
					recordedAttempt{state: "failed", session: holder, failure: unconfirmedSend}, ""},

				{"unavailable", held, []rolesend.Answer{unavailable("")},
					recordedAttempt{state: "pending"}, "Envoy could not take it"},
				{"a missing right", held, []rolesend.Answer{rolesend.StatusAnswer(403)},
					recordedAttempt{state: "pending"}, "Envoy could not take it"},
				{"refused with forbidden_caller", held, []rolesend.Answer{refused("forbidden_caller")},
					recordedAttempt{state: "pending"}, "Envoy did not let Dispatch send to this role (`forbidden_caller`)"},
				{"refused with topic_not_in_project", held, []rolesend.Answer{refused("topic_not_in_project")},
					recordedAttempt{state: "pending"}, "Envoy did not let Dispatch send to this role's project (`topic_not_in_project`)"},
				{"maybe_stored, then unavailable", held, []rolesend.Answer{unavailable("maybe_stored"), unavailable("")},
					recordedAttempt{state: "pending", session: holder}, unconfirmedSend},
				{"maybe_stored, then a refusal", held, []rolesend.Answer{unavailable("maybe_stored"), refused("key_taken")},
					recordedAttempt{state: "failed", session: holder, failure: unconfirmedSend}, ""},
			} {
				t.Run(kind+", "+row.name, func(t *testing.T) {
					post := rig.seed(t, kind)
					rig.reads.set(row.read)
					rig.sender.tell(row.answers...)
					var delivered []string
					fence := model.Fence{OnDelivered: func(destination string) { delivered = append(delivered, destination) }}
					for _, answer := range row.answers {
						outcome, err := api.ServerBackgroundForTest(rig.server).RelayIntent(t.Context(), testserver.IntentOfPost(t, rig.database, post.ID), nil, fence)
						if err != nil {
							t.Fatalf("relay the %s: %v", kind, err)
						}
						if outcome.Unsent {
							t.Errorf("the relay that got %+v says that it made no send, want its send counted", answer)
						}
					}
					if told := map[string][]string{"sent": {"role_forward"}, "queued": {"role_kept"}}[row.want.state]; !slices.Equal(delivered, told) {
						t.Errorf("the relay reported deliveries to %q, want %q", delivered, told)
					}
					want := row.want
					if kind == listenerwire.DispatchPostMessage {
						want.resolveError = ""
					}
					if got := attemptOfPost(t, rig.database, post, 1); got != want {
						t.Errorf("the attempt is\n%+v, want\n%+v", got, want)
					}
					if sends := len(rig.sender.requests()); sends != len(row.answers) {
						t.Errorf("the relay made %d sends, want %d", sends, len(row.answers))
					}
					intent := testserver.IntentOfPost(t, rig.database, post.ID)
					if last := core.DerefForTest(intent.LastError); last != want.failure+row.waits || (intent.State == model.IntentPending) != (want.state == model.DeliveryStatePending) {
						t.Errorf("the intent is %s with the error %q, want the error %q beside an attempt that is %s", intent.State, last, want.failure+row.waits, want.state)
					}
				})
			}
		}
	})

	t.Run("past the hold's deadline", func(t *testing.T) {
		t.Parallel()
		rig := newRoleSendRig(t)
		for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
			post := rig.seed(t, kind)
			rig.reads.set(held)
			rig.sender.tell(rolesend.Answer{Outcome: rolesend.NotSent})
			_, err := api.ServerBackgroundForTest(rig.server).RelayIntent(t.Context(), testserver.IntentOfPost(t, rig.database, post.ID), nil, model.Fence{})
			if !errors.Is(err, model.ErrFencePassed) || !errors.Is(err, model.ErrRelayUnsent) {
				t.Errorf("the relay of the %s answered %v, want both %v and %v", kind, err, model.ErrFencePassed, model.ErrRelayUnsent)
			}
			if got := attemptOfPost(t, rig.database, post, 1); got != (recordedAttempt{state: "pending"}) {
				t.Errorf("the %s's attempt is %+v, want it as before the relay", kind, got)
			}
			if intent := testserver.IntentOfPost(t, rig.database, post.ID); intent.State != model.IntentPending || intent.AttemptCount != 0 || intent.LastError != nil {
				t.Errorf("the %s's intent is %+v, want it pending with no try counted", kind, intent)
			}
		}
	})

	t.Run("a definite no-send preserves the first try past the commit-age bound", func(t *testing.T) {
		t.Parallel()
		rig := newRoleSendRig(t)
		rig.reads.set(held)
		for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
			t.Run(kind, func(t *testing.T) {
				post := rig.seed(t, kind)
				rig.sender.tell(rolesend.Answer{Outcome: rolesend.NotSent},
					rolesend.Answer{Outcome: rolesend.Delivered, Holder: holder})
				intent := testserver.IntentOfPost(t, rig.database, post.ID)
				if _, err := api.ServerBackgroundForTest(rig.server).RelayIntent(t.Context(), intent, nil, model.Fence{}); !errors.Is(err, model.ErrFencePassed) {
					t.Fatalf("UNKNOWN: the definite no-send answered %v, want %v", err, model.ErrFencePassed)
				}
				untried := testserver.IntentOfPost(t, rig.database, post.ID)
				if untried.State != model.IntentPending || untried.AttemptCount != 0 || len(rig.sender.requests()) != 1 {
					t.Fatalf("UNKNOWN: after the definite no-send, the intent is %+v and the sender got %+v",
						untried, rig.sender.requests())
				}
				if untried.FirstTriedAt != nil {
					t.Errorf("the definite no-send left a first try at %v", untried.FirstTriedAt)
				}
				if _, err := rig.database.Pool.Exec(t.Context(), `
					update delivery_intents set created_at = now() - interval '25 hours' where id = $1
				`, intent.ID); err != nil {
					t.Fatal(err)
				}
				requireRelayed(t, rig.server, post.ID)
				got := testserver.IntentOfPost(t, rig.database, post.ID)
				if requests := rig.sender.requests(); got.State != model.IntentSent || got.FirstTriedAt == nil || len(requests) != 2 {
					t.Fatalf("past the old bound, the intent is %+v and the sender got %d requests, want the first acknowledged send", got, len(requests))
				}
				key := "publish." + intent.DedupeID
				requireKeys(t, rig.sender.requests(), post, key, key)
			})
		}
	})

	t.Run("an unrecognized outcome preserves its first try", func(t *testing.T) {
		t.Parallel()
		rig := newRoleSendRig(t)
		rig.reads.set(held)
		for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
			t.Run(kind, func(t *testing.T) {
				post := rig.seed(t, kind)
				rig.sender.tell(rolesend.Answer{Outcome: "future_outcome"}, rolesend.Answer{Outcome: rolesend.NotSent})
				intent := testserver.IntentOfPost(t, rig.database, post.ID)
				if outcome, err := api.ServerBackgroundForTest(rig.server).RelayIntent(t.Context(), intent, nil, model.Fence{}); err != nil || !outcome.Retry {
					t.Fatalf("UNKNOWN: the unrecognized outcome answered %+v, %v; want a retry", outcome, err)
				}
				first := testserver.IntentOfPost(t, rig.database, post.ID)
				if first.FirstTriedAt == nil || first.AttemptCount != 1 || len(rig.sender.requests()) != 1 {
					t.Fatalf("the unrecognized outcome left %+v and %d requests, want a recorded first try", first, len(rig.sender.requests()))
				}
				if _, err := api.ServerBackgroundForTest(rig.server).RelayIntent(t.Context(), first, nil, model.Fence{}); !errors.Is(err, model.ErrFencePassed) {
					t.Fatalf("UNKNOWN: the later definite no-send answered %v, want %v", err, model.ErrFencePassed)
				}
				got := testserver.IntentOfPost(t, rig.database, post.ID)
				if got.FirstTriedAt == nil || !got.FirstTriedAt.Equal(*first.FirstTriedAt) ||
					got.State != model.IntentPending || got.AttemptCount != 1 {
					t.Fatalf("after the later no-send, the intent is %+v, want the original first try at %v", got, *first.FirstTriedAt)
				}
				key := "publish." + intent.DedupeID
				requireKeys(t, rig.sender.requests(), post, key, key)
			})
		}
	})

	t.Run("a message for a running session alone", func(t *testing.T) {
		t.Parallel()
		rig := newRoleSendRig(t)
		post := rig.seed(t, listenerwire.DispatchPostMessage)
		if _, err := rig.database.Pool.Exec(t.Context(), `update message_deliveries set connected_only = $2 where message_id = $1`,
			post.ID, model.ConnectedOnlyColumn(true)); err != nil {
			t.Fatalf("mark the message for a running session alone: %v", err)
		}
		rig.reads.set(held)
		rig.sender.tell(refused("session_stopped"))
		requireRelayed(t, rig.server, post.ID)
		want := recordedAttempt{state: "failed", session: holder, failure: "no running session holds this role (`session_stopped`)"}
		if got := attemptOfPost(t, rig.database, post, 1); got != want {
			t.Errorf("the attempt is\n%+v, want\n%+v", got, want)
		}
		if requests := rig.sender.requests(); len(requests) != 1 || !requests[0].ConnectedOnly {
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
				{"it ends before a send", "73 hours", 3},
				{"it ends after a send", "71 hours 56 minutes", 4},
			} {
				t.Run(kind+", "+row.name, func(t *testing.T) {
					post := rig.seed(t, kind)
					rig.reads.set(held)
					rig.sender.tell(unavailable("maybe_stored"), unavailable(""), unavailable(""), unavailable(""))
					requireRelayed(t, rig.server, post.ID)
					requireRelayed(t, rig.server, post.ID)
					if _, err := rig.database.Pool.Exec(t.Context(), `
						update delivery_intents set created_at = now() - interval '73 hours',
						       first_tried_at = now() - interval '71 hours', attempt_count = 20 where post_id = $1
					`, post.ID); err != nil {
						t.Fatalf("put the first try 71 hours back, two hours after its write: %v", err)
					}
					requireRelayed(t, rig.server, post.ID)
					if got := attemptOfPost(t, rig.database, post, 1); got.state != model.DeliveryStatePending {
						t.Fatalf("71 hours after its first try the attempt is %+v, want it pending", got)
					}
					if sends := len(rig.sender.requests()); sends != 3 {
						t.Errorf("71 hours after its first try the relay made %d sends, want 3", sends)
					}
					if _, err := rig.database.Pool.Exec(t.Context(), `
						update delivery_intents set created_at = now() - $2::text::interval - interval '2 hours',
						       first_tried_at = now() - $2::text::interval, attempt_count = 20 where post_id = $1
					`, post.ID, row.age); err != nil {
						t.Fatalf("put the first try back by %s, two hours after its write: %v", row.age, err)
					}
					requireRelayed(t, rig.server, post.ID)
					want := recordedAttempt{state: "failed", session: holder, failure: unconfirmedSend}
					if got := attemptOfPost(t, rig.database, post, 1); got != want {
						t.Errorf("the attempt is\n%+v, want\n%+v", got, want)
					}
					if sends := len(rig.sender.requests()); sends != row.sends {
						t.Errorf("the relay made %d sends, want %d", sends, row.sends)
					}
				})
			}
		}
	})

	t.Run("a refusal, after a try that stopped before its record", func(t *testing.T) {
		t.Parallel()
		rig := newRoleSendRig(t)
		rig.reads.set(held)
		for _, row := range []struct {
			name, kind, want       string
			nobody, selectedBefore bool
		}{
			{name: "of the listener, which had found nobody to send to", kind: listenerwire.DispatchPostComment, nobody: true, want: idIsTaken},
			{name: "of a comment, selected before that try", kind: listenerwire.DispatchPostComment, selectedBefore: true, want: unconfirmedSend},
			{name: "of a message, selected before that try", kind: listenerwire.DispatchPostMessage, selectedBefore: true, want: unconfirmedSend},
		} {
			t.Run(row.name, func(t *testing.T) {
				post := rig.seed(t, row.kind)
				rig.sender.tell(refused("key_taken"))
				selected := testserver.IntentOfPost(t, rig.database, post.ID)
				rig.exec(t, `update delivery_intents set first_tried_at = now(), last_error = case when $2 then 'no holder' end where post_id = $1`, post.ID, row.nobody)
				if !row.selectedBefore {
					selected = testserver.IntentOfPost(t, rig.database, post.ID)
				}
				if _, err := api.ServerBackgroundForTest(rig.server).RelayIntent(t.Context(), selected, nil, model.Fence{}); err != nil {
					t.Fatalf("relay the post: %v", err)
				}
				if got := attemptOfPost(t, rig.database, post, 1); got.state != model.DeliveryStateFailed || got.failure != row.want {
					t.Errorf("the attempt is %s with the failure %q, want failed with %q", got.state, got.failure, row.want)
				}
			})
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
				EnvelopeID: envelope, Role: servedRole, PostKind: post.Kind, PostID: post.ID,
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
				post := rig.seed(t, kind)
				rig.reads.set(nobodyHolds)
				rig.sender.tell(unavailable("maybe_stored"), rolesend.Answer{Outcome: rolesend.Stored})
				requireRelayed(t, rig.server, post.ID)
				requests := rig.sender.requests()
				if len(requests) != 1 {
					t.Fatalf("the relay made %d sends before expiry, want one: %+v", len(requests), requests)
				}
				expire(t, post, requests[0].Envelope.EventID)
				requireRelayed(t, rig.server, post.ID)
				requests = rig.sender.requests()
				if len(requests) != 2 {
					t.Fatalf("the relay made %d sends after expiry, want two: %+v", len(requests), requests)
				}
				want := recordedAttempt{state: "queued", envelope: requests[1].Envelope.EventID}
				if got := attemptOfPost(t, rig.database, post, 1); got != want {
					t.Errorf("the attempt is\n%+v, want\n%+v", got, want)
				}
			})
		}
		for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
			t.Run(kind+", kept, then retried by a person", func(t *testing.T) {
				rig.reads.set(nobodyHolds)
				rig.sender.tell(rolesend.Answer{Outcome: rolesend.Stored}, rolesend.Answer{Outcome: rolesend.Stored})
				post := rig.create(t, kind)
				requests := rig.sender.requests()
				if len(requests) != 1 {
					t.Fatalf("the relay made %d sends before expiry, want one: %+v", len(requests), requests)
				}
				expire(t, post, requests[0].Envelope.EventID)
				rig.retry(t, post)
				requests = rig.sender.requests()
				if len(requests) != 2 {
					t.Fatalf("the relay made %d sends after the Retry, want two: %+v", len(requests), requests)
				}
				want := recordedAttempt{state: "queued", envelope: requests[1].Envelope.EventID}
				if got := attemptOfPost(t, rig.database, post, 2); got != want {
					t.Errorf("the Retry's attempt is\n%+v, want\n%+v", got, want)
				}
			})
		}
	})
}

func TestReleasedRoleRetryUsesTheRoleAfterAClasslessRefusal(t *testing.T) {
	t.Parallel()
	const (
		gone      = "s-former-gone"
		noMode    = "s-former-no-steer"
		successor = "s-current-holder"
		envelope  = "kept-for-the-current-holder"
	)
	classless := func(pin string) string {
		return `envoy listener: listener returned 503: controller delivery classification "" refused from source "dispatch" session "" event "old-event" to "notifications.agent.` + pin + `"`
	}
	for _, row := range []struct {
		name, pin, lastError string
		tries                int
		mention              bool
		connectedOnly        bool
		checked              bool
		recoverRole          bool
	}{
		{name: "message_former_holder_gone", pin: gone, lastError: classless(gone), tries: 1, recoverRole: true},
		{name: "message_former_holder_lost_mode", pin: noMode, lastError: classless(noMode), tries: 1, recoverRole: true},
		{name: "mention_former_holder_gone", pin: gone, lastError: classless(gone), tries: 1, mention: true, recoverRole: true},
		{name: "mention_former_holder_lost_mode", pin: noMode, lastError: classless(noMode), tries: 1, mention: true, recoverRole: true},
		{name: "classless_refusal_for_another_session", pin: noMode, lastError: classless(gone), tries: 1},
		{name: "another_503", pin: noMode, lastError: "envoy listener: listener returned 503: service starting", tries: 1},
		{name: "store_unconfirmed", pin: noMode, lastError: conversations.StoreUnconfirmedTextForTest, tries: 1},
		{name: "earlier_attempt_unaccounted_for", pin: noMode, lastError: classless(noMode), tries: 2},
		{name: "first_try_unconfirmed", pin: gone},
		{name: "connected_only", pin: noMode, lastError: classless(noMode), tries: 1, connectedOnly: true},
		{name: "checked", pin: noMode, lastError: classless(noMode), tries: 1, checked: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			registry := &readAsBeforeListener{
				sessions: map[string]readAsBeforeSession{
					noMode:    {title: "Former holder", capabilities: []string{"aside"}},
					successor: {title: "Successor", capabilities: []string{"steer"}},
				},
				roles: map[string]string{controllerRole: successor},
			}
			var mu sync.Mutex
			var sends []listenerwire.SendRequest
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/"+row.pin:
					registry.writeRegistry(w, r)
				case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/"+controllerRole:
					registry.writeRole(w, controllerRole)
				case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
					var send listenerwire.SendRequest
					if err := json.NewDecoder(r.Body).Decode(&send); err != nil {
						t.Errorf("decode the relay send: %v", err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					mu.Lock()
					sends = append(sends, send)
					mu.Unlock()
					if send.Role != controllerRole || send.TargetSession != row.pin || send.ConnectedOnly ||
						send.ControllerDelivery != contracts.ControllerDeliveryDeliberate {
						w.WriteHeader(http.StatusConflict)
						_, _ = w.Write([]byte(`{"error":"the send does not let the role's successor take it"}`))
						return
					}
					w.WriteHeader(http.StatusAccepted)
					_, _ = w.Write([]byte(`{"event_id":"` + envelope + `","recipient":"` + row.pin +
						`","holder":"` + registry.roles[send.Role] + `","kept":true}`))
				default:
					t.Errorf("unexpected listener request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			testcleanup.Add(t, listener.Close)
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, EnvoyTimeout: apitest.PastAnyRun})
			relay := testserver.DirectServer(deps)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A released role delivery", "before").Key
			target := "role:" + controllerRole
			kind, keySuffix := listenerwire.DispatchPostMessage, ":steer"
			pin := `update message_deliveries set session_id = $2, connected_only = $3 where message_id = $1 and attempt = 1`
			var pinPolicy any = model.ConnectedOnlyColumn(row.connectedOnly)
			if row.mention {
				kind, keySuffix = listenerwire.DispatchPostComment, ":"+target+":steer"
				pin = `update comment_deliveries set session_id = $2 where comment_id = $1 and attempt = 1 and target = $3`
				pinPolicy = target
			}
			post := testserver.SeedKeptAttempt(t, relay, database, issue, kind, target).Post
			key := post.ID + keySuffix
			if row.checked {
				key = legionkit.TaskFixFindingIntentPrefix + "TEST-1:deadbeef:fix:1"
			}
			ctx := t.Context()
			if _, err := database.Pool.Exec(ctx, pin, post.ID, row.pin, pinPolicy); err != nil {
				t.Fatalf("record the released relay's holder: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, `
				update delivery_intents set addressee = $2, dedupe_id = $3, attempt_count = $4,
				    last_error = nullif($5, ''), first_tried_at = now(), created_at = claimed_at,
				    next_attempt_at = now()
				where post_id = $1
			`, post.ID, controllerRole, key, row.tries, row.lastError); err != nil {
				t.Fatalf("record the released relay's retry state: %v", err)
			}
			before := testserver.IntentOfPost(t, database, post.ID)
			outcome, err := api.ServerBackgroundForTest(relay).RelayIntent(ctx, before, nil, model.Fence{})
			if err != nil {
				t.Fatalf("relay the persisted intent: %v", err)
			}
			mu.Lock()
			sent := slices.Clone(sends)
			mu.Unlock()
			intents := testserver.IntentsOf(t, database, post.ID)
			if len(intents) != 1 {
				t.Fatalf("the message has %d intents, want the original intent alone", len(intents))
			}
			after := intents[0]
			if after.ID != before.ID || after.DedupeID != key || after.Attempt != 1 ||
				after.FirstTriedAt == nil || !after.FirstTriedAt.Equal(*before.FirstTriedAt) {
				t.Errorf("the relay changed the intent's identity or first try: before %+v, after %+v", before, after)
			}
			attempt := attemptOfPost(t, database, post, 1)
			if !row.recoverRole {
				if len(sent) != 0 || attempt.session != row.pin || attempt.envelope != "" {
					t.Fatalf("the pinned attempt is %+v and the listener received %d sends, want the original pin and no send", attempt, len(sent))
				}
				if row.tries == 0 && (after.State != model.IntentPending || after.AttemptCount != 0 || after.LastError != nil) {
					t.Errorf("reconciling the unanswered first try left %+v, want it pending with no new failure", after)
				}
				if row.lastError == conversations.StoreUnconfirmedTextForTest && attempt.failure != conversations.StoreUnconfirmedTextForTest {
					t.Errorf("the attempt failed as %q, want the earlier unconfirmed store retained", attempt.failure)
				}
				if row.checked && after.State != model.IntentFailed {
					t.Errorf("the checked intent ended %s, want the pinned session's mode refusal", after.State)
				}
				return
			}
			if len(sent) != 1 {
				t.Fatalf("the listener received %d sends, want one marked for the role under %q, relay outcome %+v", len(sent), key, outcome)
			}
			if send := sent[0]; send.TargetSession != row.pin || send.Role != controllerRole || send.IdempotencyKey != key ||
				send.ControllerDelivery != contracts.ControllerDeliveryDeliberate || send.ConnectedOnly {
				t.Errorf("the retry sent to %q for role %q with key %q and class %q, connected only %t",
					send.TargetSession, send.Role, send.IdempotencyKey, send.ControllerDelivery, send.ConnectedOnly)
			}
			if !outcome.Settled || after.State != model.IntentKept || after.AttemptCount != before.AttemptCount ||
				attempt.state != model.DeliveryStateSent || attempt.session != row.pin || attempt.envelope != envelope {
				t.Errorf("the original retry ended as %+v, intent %+v and attempt %+v, want a kept copy under the original pin and count",
					outcome, after, attempt)
			}
		})
	}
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
			envelope.SourceEventID != "dispatch-post:"+post.Kind+":"+post.ID || envelope.Topic != subjectnamestest.RoleTopic(servedRole) ||
			request.Role != servedRole || request.ConnectedOnly || !slices.Equal(request.Projects, []string{"TEST"}) {
			t.Errorf("try %d was %+v, want the post %+v to the role %s alone", index+1, request, post, servedRole)
		}
		if kind := envoybustest.ClassifyKeptCopy(envelope); kind != envoybustest.KeptCopyDispatchDelivery {
			t.Errorf("a copy of try %d that is kept is of kind %d, want %d: its end is told to Dispatch by that kind", index+1, kind, envoybustest.KeptCopyDispatchDelivery)
		}
	}
	if first := requests[0].Envelope.EventID; first == "" || first == requests[1].Envelope.EventID {
		t.Errorf("both tries carried the event id %q, want one of its own for each", first)
	}
}

func TestAPostTooLargeForTheRoleServiceGoesAsItsSmallCopy(t *testing.T) {
	t.Parallel()
	const holder = "s-role-holder"
	tooLarge := rolesend.Answer{Outcome: rolesend.Refused, Reason: rolesend.TooLarge}
	taken := rolesend.Answer{Outcome: rolesend.Delivered, Holder: holder}
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		for _, row := range []struct {
			name    string
			answers []rolesend.Answer
			unsent  bool
			want    recordedAttempt
			told    int
		}{
			{"it fits", []rolesend.Answer{taken}, false, recordedAttempt{state: "sent", session: holder}, 0},
			{"too large once", []rolesend.Answer{tooLarge, taken}, false, recordedAttempt{state: "sent", session: holder}, 0},
			{"too large twice", []rolesend.Answer{tooLarge, tooLarge}, false,
				recordedAttempt{state: "failed", session: holder, failure: "it is too large for Envoy (`too_large`)"}, 1},
			{"the small copy never leaves", []rolesend.Answer{tooLarge, {Outcome: rolesend.NotSent}}, true, recordedAttempt{state: "pending"}, 0},
			{"the small copy's answer is lost", []rolesend.Answer{tooLarge, {Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored}}, false,
				recordedAttempt{state: "pending", session: holder}, 0},
		} {
			t.Run(kind+", "+row.name, func(t *testing.T) {
				t.Parallel()
				rig := newRoleSendRig(t)
				logged := &logtest.Recorder{}
				(*api.ServerDepsForTest(rig.server)).Logger = slog.New(logged)
				post := rig.seed(t, kind)
				rig.reads.set(holds(holder, "steer"))
				rig.sender.tell(row.answers...)
				_, err := api.ServerBackgroundForTest(rig.server).RelayIntent(t.Context(), testserver.IntentOfPost(t, rig.database, post.ID), nil, model.Fence{})
				if unsent := errors.Is(err, model.ErrRelayUnsent); unsent != row.unsent || err != nil && !unsent {
					t.Fatalf("the relay answered %v, want it to say that nothing was sent: %t", err, row.unsent)
				}

				requests := rig.sender.requests()
				if len(requests) != len(row.answers) {
					t.Fatalf("the relay made %d sends, want %d", len(requests), len(row.answers))
				}
				whole := requests[0]
				if strings.Contains(whole.Envelope.Payload, "payload_omitted") {
					t.Errorf("the first send left its payload out: %s", whole.Envelope.Payload)
				}
				small := whole
				small.Deadline, small.Envelope.Payload = nil, model.StandInFrame(whole.Envelope.Payload)
				for _, request := range requests[1:] {
					if request.Deadline == nil {
						t.Error("the second send has no deadline")
					}
					request.Deadline = nil
					if !reflect.DeepEqual(request, small) {
						t.Errorf("the second send is\n%+v, want the first one with its payload left out\n%+v", request, small)
					}
				}

				got := attemptOfPost(t, rig.database, post, 1)
				got.envelope = ""
				if got != row.want {
					t.Errorf("the attempt is\n%+v, want\n%+v", got, row.want)
				}
				if intent := testserver.IntentOfPost(t, rig.database, post.ID); (intent.FirstTriedAt == nil) != row.unsent {
					t.Errorf("the intent's first try is %v, want none only where nothing was sent", intent.FirstTriedAt)
				}
				if told := apitest.UndeliveredComments(t, rig.database); len(told) != row.told {
					t.Errorf("the undelivered comments are %q, want %d", told, row.told)
				}
				warned := 0
				for _, line := range logged.Records() {
					if line.Message == "dispatch: a message is too large for the role service, so it goes out again with the payload left out" {
						warned++
					}
				}
				if warned != len(row.answers)-1 {
					t.Errorf("the relay warned of a small copy %d times, want %d", warned, len(row.answers)-1)
				}
			})
		}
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
				{"held", holds(first, "steer"), holds(first, "steer"), false},
				{"not held", nobodyHolds, nobodyHolds, false},
				{"held only at the second try", nobodyHolds, holds(first, "steer"), false},
				{"held by another session at the second try", holds(first, "steer"), holds(second, "steer"), false},
				{"after a crash between the send and its record", holds(first, "steer"), holds(first, "steer"), true},
			} {
				t.Run(kind+", "+row.name, func(t *testing.T) {
					post := rig.seed(t, kind)
					rig.reads.set(row.firstRead)
					if row.crash {
						rig.sender.tell(delivered, delivered)
						ctx, die := context.WithCancel(t.Context())
						_, err := api.ServerBackgroundForTest(rig.server).RelayIntent(ctx, testserver.IntentOfPost(t, rig.database, post.ID), nil, model.Fence{FenceHooks: model.FenceHooks{OnAnswered: die}})
						if err == nil {
							t.Fatal("the relay recorded an answer after its process was gone")
						}
					} else {
						rig.sender.tell(unavailable, delivered)
						requireRelayed(t, rig.server, post.ID)
					}
					if state := attemptOfPost(t, rig.database, post, 1).state; state != model.DeliveryStatePending {
						t.Fatalf("after its first try the attempt is %s, want it pending", state)
					}
					rig.reads.set(row.secondRead)
					requireRelayed(t, rig.server, post.ID)
					requireKeys(t, rig.sender.requests(), post, "publish.kept-"+post.ID, "publish.kept-"+post.ID)
					if state := attemptOfPost(t, rig.database, post, 1).state; state != model.DeliveryStateSent {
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
				post := rig.create(t, kind)
				rig.retry(t, post)
				intents := testserver.IntentsOf(t, rig.database, post.ID)
				if len(intents) != 2 {
					t.Fatalf("the post holds %+v, want both attempts' intents", intents)
				}
				firstKey, retryKey := intents[0].DedupeID, intents[0].DedupeID
				if kind == listenerwire.DispatchPostComment {
					firstKey = post.ID + ":role:" + servedRole + ":steer"
					retryKey = firstKey + ":2"
				}
				if intents[0].DedupeID != firstKey || intents[1].DedupeID != retryKey {
					t.Errorf("the intents keep %q and %q, want %q and %q", intents[0].DedupeID, intents[1].DedupeID, firstKey, retryKey)
				}
				requireKeys(t, rig.sender.requests(), post, "publish."+firstKey, "publish."+retryKey)
			})
		}
	})
}

func TestAnAttemptOfALaterReleaseIsNotSentToTheRoleService(t *testing.T) {
	t.Parallel()
	rig := newRoleSendRig(t)
	for name, age := range map[string]string{"due": "0 hours", "past its limit": "73 hours"} {
		t.Run(name, func(t *testing.T) {
			post := rig.seed(t, listenerwire.DispatchPostMessage)
			rig.reads.set(holds("s-role-holder", "steer"))
			rig.sender.tell()
			if _, err := rig.database.Pool.Exec(t.Context(), `update delivery_intents set created_at = now() - $2::interval where post_id = $1`, post.ID, age); err != nil {
				t.Fatalf("age the message's intent: %v", err)
			}
			laterReleaseTakesTheAttempt(t, rig.database, post.ID)
			own, err := testserver.ReadDeliveryIntents(t.Context(), rig.database.Pool, `post_id = $1::uuid and post_kind = 'message'`, post.ID)
			if err != nil || len(own) != 1 {
				t.Fatalf("the message's own intents are %+v (%v), want one", own, err)
			}
			if outcome, err := api.ServerBackgroundForTest(rig.server).RelayIntent(t.Context(), own[0], nil, model.Fence{}); err != nil || !outcome.LeftToLaterRelease {
				t.Errorf("the relay answered %+v (%v), want the attempt left to the later release", outcome, err)
			}
			if requests := rig.sender.requests(); len(requests) != 0 {
				t.Errorf("the role service was asked %+v, want nothing", requests)
			}
			if state := attemptOfPost(t, rig.database, post, 1).state; state != model.DeliveryStatePending {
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
			post := rig.seed(t, listenerwire.DispatchPostMessage)
			if tried {
				if _, err := rig.database.Pool.Exec(t.Context(),
					`update delivery_intents set first_tried_at = created_at where post_id = $1`, post.ID); err != nil {
					t.Fatalf("record the earlier try: %v", err)
				}
			}
			intent := testserver.IntentOfPost(t, rig.database, post.ID)
			var taken bool
			stamp.Arm(stampsAFirstTry, func(context.Context, *pgx.Conn) {
				taken = true
				laterReleaseTakesTheAttempt(t, rig.database, post.ID)
			})
			if outcome, err := api.ServerBackgroundForTest(rig.server).RelayIntent(t.Context(), intent, nil, model.Fence{}); err != nil || outcome != (model.IntentOutcome{LeftToLaterRelease: true, Unsent: true}) {
				t.Errorf("the relay answered %+v (%v), want the attempt left to the later release", outcome, err)
			}
			if !taken {
				t.Error("the relay did not recheck ownership before the send")
			}
			if requests := rig.sender.requests(); len(requests) != 0 {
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

func TestADeliverySettleWaitsForItsTurnWithoutAConnection(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			rig := newRoleSendRig(t)
			apitest.AwaitNoSettlementOwed(t, rig.database)
			post := rig.seed(t, kind)
			rig.reads.set(holds(roleHolder, "steer"))
			rig.sender.tell(rolesend.Answer{Outcome: rolesend.Delivered, EventID: "stored-first"})
			intent := testserver.IntentOfPost(t, rig.database, post.ID)
			published, unsubscribe := rig.server.Deps.Events.Subscribe()
			defer unsubscribe()
			storetest.RequireWaitWithoutConnection(t, rig.database, store.IssueOwner(rig.issue), "the settle of a send that was answered", func(ctx context.Context) error {
				outcome, err := api.ServerBackgroundForTest(rig.server).RelayIntent(poolguard.WithTransactionTracking(ctx), intent, nil, model.Fence{})
				if err == nil && (!outcome.Settled || outcome.State != model.IntentSent) {
					err = fmt.Errorf("the relay answered %+v, want the intent settled sent", outcome)
				}
				return err
			})
			if got := attemptOfPost(t, rig.database, post, 1); got.state != model.DeliveryStateSent || got.envelope != "stored-first" {
				t.Errorf("the attempt is %+v, want it sent as stored-first", got)
			}
			if settled := testserver.IntentOfPost(t, rig.database, post.ID); settled.State != model.IntentSent {
				t.Errorf("the intent is %s, want %s", settled.State, model.IntentSent)
			}
			if sends := len(rig.sender.requests()); sends != 1 {
				t.Errorf("the relay made %d sends, want 1", sends)
			}
			var receipts int
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1 and type = $2`,
				rig.issue, kind+".delivery").Scan(&receipts); err != nil || receipts != 1 {
				t.Errorf("the attempt has %d receipts (%v), want 1", receipts, err)
			}
			if sent := len(published); sent != 1 {
				t.Errorf("the broker's subscriber holds %d events, want the receipt alone", sent)
			}
		})
	}
}
