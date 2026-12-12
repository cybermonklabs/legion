package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// sourceMessage writes through the same storage and delivery path a Rewrite uses. The result is
// read through the registered message route in the rows below, not inferred from an input field.
func sourceMessage(t *testing.T, w *sendsWorld, project, session string) model.Message {
	t.Helper()
	target, mode := "session:"+session, "btw"
	message, _, err := w.served.createStoredMessage(w.ownerContext(t), "", nil,
		createMessageInput{Body: project + "'s distinct source text.", Target: &target, Delivery: &mode, sourceProject: &project},
		mode, false, model.Actor{Kind: "user", ID: rlsOwner})
	if err != nil {
		t.Fatalf("store and send %s's conversation: %v", project, err)
	}
	if message.IssueKey != nil || message.SourceProject == nil || *message.SourceProject != project || len(message.Deliveries) != 1 {
		t.Fatalf("source conversation = %+v, want one delivery, source %s and no issue", message, project)
	}
	read := w.as(t, rlsOwner, http.MethodGet, "/api/v1/messages/"+message.ID, nil)
	if read.Code != http.StatusOK || !strings.Contains(read.Body.String(), message.Body) || strings.Contains(read.Body.String(), "source_project") {
		t.Fatalf("source conversation read: %d %s", read.Code, read.Body.String())
	}
	return message
}

func TestSourceMessagesRejudgeAdmissionOnRetrySweepAndKeyRecovery(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"Retry", "sweep", "key recovery"} {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			w := newSendsWorld(t, sendsSessions, nil)
			w.seeHush(t, true)
			hidden := sourceMessage(t, w, rlsHush, sendsOutside)
			public := sourceMessage(t, w, rlsOpen, sendsOutside)
			w.seeHush(t, false)
			for _, message := range []model.Message{hidden, public} {
				strandStoredAttempt(t, w.database, "message_deliveries", "message_id", message.ID, "'10 minutes'", "'10 minutes'")
			}
			before := w.listener.sentTo(sendsOutside)
			switch route {
			case "Retry":
				for _, message := range []model.Message{hidden, public} {
					response := w.as(t, rlsOwner, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries", map[string]any{"delivery": "btw"})
					if response.Code != http.StatusCreated {
						t.Fatalf("Retry: %d %s", response.Code, response.Body.String())
					}
				}
			case "sweep":
				if err := w.served.resumeOwedDeliveries(store.WithSystemWork(t.Context())); err != nil {
					t.Fatal(err)
				}
			case "key recovery":
				for _, message := range []model.Message{hidden, public} {
					recovered, err := w.served.recoveredMessage(w.ownerContext(t), model.Actor{Kind: "user", ID: rlsOwner}, messageRecovery{MessageID: message.ID, Delivery: "btw"})
					if err != nil || recovered.SourceProject == nil || *recovered.SourceProject != *message.SourceProject {
						t.Fatalf("recover %s: %+v, %v", message.ID, recovered, err)
					}
				}
			}
			w.awaitWork(t)
			if state, failure := w.lastAttempt(t, "message_deliveries", "message_id", hidden.ID); state != "failed" || !withholds(failure, sendsOutside, rlsHush) {
				t.Fatalf("%s of hidden source: %s %q", route, state, failure)
			}
			if state, failure := w.lastAttempt(t, "message_deliveries", "message_id", public.ID); state != "sent" || failure != "" {
				t.Fatalf("%s public control: %s %q", route, state, failure)
			}
			if sent := w.listener.sentTo(sendsOutside) - before; sent != 1 {
				t.Fatalf("%s sent %d copies, want only the public control", route, sent)
			}
		})
	}
}

func TestSourceMessageRetryUsesTheCurrentPrivateTransport(t *testing.T) {
	t.Parallel()
	rig := newSourceQuestionRig(t)
	target, project := "session:"+askWriter, "RWD"
	message, _, err := rig.served.createStoredMessage(asPerson(t, rig.served, "alice"), "", nil,
		createMessageInput{Body: "The source project's held text.", Target: &target, sourceProject: &project},
		"btw", false, model.Actor{Kind: "user", ID: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	rig.requireTransport(t, message.ID, "")
	rig.private(t, true)
	response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries", map[string]any{"delivery": "btw"}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("Retry after making the source private: %d %s", response.Code, response.Body.String())
	}
	rig.listener.mu.Lock()
	defer rig.listener.mu.Unlock()
	if len(rig.listener.sends) != 2 {
		t.Fatalf("source retry sent %d copies, want the public first send and private retry", len(rig.listener.sends))
	}
	for index, project := range []string{"", "RWD"} {
		namesProject(t, "the source message's try", rig.listener.sends[index], project)
	}
}

func TestSourceMessagesKeepTheirProjectWhenQueuedAndRecovered(t *testing.T) {
	t.Parallel()
	w := newSendsWorld(t, sendsSessions, nil)
	w.seeHush(t, true)
	w.exec(t, `insert into session_owners (session_id, login) values ($1, $2)`, sendsUnknown, rlsMember)
	placeSessions(t, w.database, rlsOpen, sendsUnknown)
	if err := access.RecordTokenProjects(t.Context(), w.database.Pool, sendsUnknown, []string{rlsHush}, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	hidden := sourceMessage(t, w, rlsHush, sendsUnknown)
	public := sourceMessage(t, w, rlsOpen, sendsUnknown)
	copies := w.deps.AgentPublisher.(*AgentPublishRecorder).recorded()
	if len(copies) != 2 {
		t.Fatalf("queued %d copies, want two", len(copies))
	}
	for index, message := range []model.Message{hidden, public} {
		copy := copies[index]
		agent := contracts.LegacyAgentSubject(sendsUnknown)
		project := ""
		if message.ID == hidden.ID {
			project = rlsHush
		}
		if copy.subject != contracts.InProjectForm(project, agent) || copy.envelope.Topic != agent {
			t.Fatalf("queued copy %d subject %q, topic %q", index, copy.subject, copy.envelope.Topic)
		}
		var frame struct {
			Event struct {
				Payload model.Message `json:"payload"`
			} `json:"event"`
		}
		if err := json.Unmarshal([]byte(copy.envelope.Payload), &frame); err != nil || frame.Event.Payload.ID != message.ID || frame.Event.Payload.Body != message.Body || frame.Event.Payload.IssueKey != nil {
			t.Fatalf("queued consumer frame = %+v, error %v; want %s's body %q on %q", frame, err, message.ID, message.Body, contracts.InProjectForm(project, agent))
		}
	}
	w.seeHush(t, false)
	for _, message := range []model.Message{hidden, public} {
		strandStoredAttempt(t, w.database, "message_deliveries", "message_id", message.ID, "'10 minutes'", "'10 minutes'")
	}
	if err := w.served.resumeOwedDeliveries(store.WithSystemWork(t.Context())); err != nil {
		t.Fatal(err)
	}
	w.awaitWork(t)
	if state, failure := w.lastAttempt(t, "message_deliveries", "message_id", hidden.ID); state != "failed" || !withholds(failure, sendsUnknown, rlsHush) {
		t.Fatalf("recovered hidden queue: %s %q", state, failure)
	}
	if state, failure := w.lastAttempt(t, "message_deliveries", "message_id", public.ID); state != "queued" || failure != "" {
		t.Fatalf("recovered public queue: %s %q", state, failure)
	}
	if got := len(w.deps.AgentPublisher.(*AgentPublishRecorder).recorded()); got != 2 {
		t.Fatalf("recovery stored %d envelopes, want the original two only", got)
	}
}

func TestSourceMessageSightFailureSendsNothingUntilItsRetryReadsSight(t *testing.T) {
	t.Parallel()
	failer := &sightReadFailer{}
	w := newSendsWorld(t, sendsSessions, func(database *store.Store) *store.Store {
		return storetest.TracedStore(t, database, failer)
	})
	message := sourceMessage(t, w, rlsOpen, sendsOutside)
	before, reads := w.listener.sentTo(sendsOutside), failer.reads.Load()
	failer.armed.Store(true)
	if _, err := w.served.deliverMessage(w.ownerContext(t), message, "btw", model.Actor{Kind: "user", ID: rlsOwner}, nil); err != nil {
		t.Fatal(err)
	}
	if failer.failed.Load() != 1 || failer.reads.Load()-reads != 2 || w.listener.sentTo(sendsOutside)-before != 1 {
		t.Fatalf("source retry: failed reads %d, sight reads %d, sends %d; want one failed read, two reads and one send", failer.failed.Load(), failer.reads.Load()-reads, w.listener.sentTo(sendsOutside)-before)
	}
}

func TestAReplyInheritsItsSourceBeforeRefreshingAnExpiredRecipientList(t *testing.T) {
	t.Parallel()
	w := newSendsWorld(t, `[{"session_id":"`+sendsOutside+`","title":"Bob's agent","capabilities":["btw","steer"],"projects":["`+rlsHush+`"]}]`, nil)
	w.seeHush(t, true)
	w.asOK(t, rlsOwner, http.MethodGet, "/api/v1/agents", nil, http.StatusOK)
	root := sourceMessage(t, w, rlsHush, sendsOutside)
	reply := func() *httptest.ResponseRecorder {
		return w.as(t, rlsOwner, http.MethodPost, "/api/v1/agents/"+sendsOutside+"/messages",
			map[string]any{"body": "A reply carrying the same private source.", "delivery": "btw", "in_reply_to": root.ID})
	}
	expire := func() { w.exec(t, `update route_roster set expires_at = now() - interval '1 minute'`) }
	expire()
	asked := w.listener.listings.Load()
	allowed := reply()
	if allowed.Code != http.StatusCreated || w.listener.listings.Load() <= asked {
		t.Fatalf("the source reply did not refresh its expired recipient list: %d %s, listings %d -> %d", allowed.Code, allowed.Body.String(), asked, w.listener.listings.Load())
	}
	var project string
	if err := w.database.Pool.QueryRow(t.Context(), `select source_project from messages where id = $1::uuid`, decodeBody[model.Message](t, allowed).ID).Scan(&project); err != nil || project != rlsHush {
		t.Fatalf("the stored reply's inherited source = %q, error %v", project, err)
	}
	for _, unavailable := range []bool{false, true} {
		if unavailable {
			w.seeHush(t, true)
			w.listener.silent.Store(true)
			expire()
		} else {
			w.seeHush(t, false)
		}
		before, sent := countRows(t, w.database, `select count(*) from messages`), w.listener.sentTo(sendsOutside)
		refused := reply()
		want := http.StatusForbidden
		if unavailable {
			want = http.StatusServiceUnavailable
		}
		if refused.Code != want || countRows(t, w.database, `select count(*) from messages`) != before || w.listener.sentTo(sendsOutside) != sent {
			t.Fatalf("source reply (reader unavailable %t): %d %s; message count %d -> %d, sends %d -> %d", unavailable, refused.Code, refused.Body.String(), before, countRows(t, w.database, `select count(*) from messages`), sent, w.listener.sentTo(sendsOutside))
		}
	}
}
