package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheMessageIDOfASendIsOneWayAndStable(t *testing.T) {
	t.Parallel()
	value := uuid.MustParse("12345678-1234-4234-8234-123456789abc")
	first := "notifications.dispatch.issue.T-1.message.created"
	second := "notifications.dispatch.issue.TT.T-1.message.created"
	id := messageID(value, first)
	if want := "dispatch-m1-73ff6412775c2b7556e59b8acd7ed6d2c1e7db24f911cea1ecad695f605d73b5"; id != want {
		t.Fatalf("messageID = %q, want %q: SHA-256 of the 64-bit big-endian length of the value's 16 bytes, those bytes, the subject's length and the subject", id, want)
	}
	if id != messageID(value, first) || id == messageID(value, second) || id == messageID(uuid.MustParse("87654321-1234-4234-8234-123456789abc"), first) {
		t.Fatal("the message ID is not the same on every call, or ignores its stored value or its subject")
	}
	item := contracts.Envelope{EventID: "dispatch-77", DedupeKey: "dispatch-77", SourceEventID: "77", Topic: first}
	if strings.Contains(id, value.String()) || strings.Contains(id, bus.StoredMsgID(item)) {
		t.Fatalf("message ID %q holds the value's text or today's form", id)
	}
	if got := topicSendID(formedRow{form: idFormToday, value: value}, item); got != bus.StoredMsgID(item) {
		t.Fatalf("today's form of a topic send is %q, want the bus's own %q", got, bus.StoredMsgID(item))
	}
	if got := topicSendID(formedRow{form: idFormNew, value: value}, item); got != id {
		t.Fatalf("the new form of a topic send is %q, want %q", got, id)
	}
}

func TestTheFormIsRecordedAtTheFirstTopicSend(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		value    bool
		cutoff   string
		earlier  string
		existing idForm
		want     idForm
	}{
		{"no value", false, "below", "", idFormUnset, idFormToday},
		{"no cutoff", true, "unset", "", idFormUnset, idFormToday},
		{"at the cutoff", true, "equal", "", idFormUnset, idFormToday},
		{"below the cutoff", true, "above", "", idFormUnset, idFormToday},
		{"an earlier build live", true, "below", "1 hour", idFormUnset, idFormToday},
		{"an earlier build whose heartbeat lapsed and whose row stands", true, "below", "-1 hour", idFormUnset, idFormToday},
		{"above the cutoff with a value and no earlier build", true, "below", "", idFormUnset, idFormNew},
		{"recorded today", true, "below", "", idFormToday, idFormToday},
		{"recorded new", true, "above", "1 hour", idFormNew, idFormNew},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			box := holding(t, Deps{Store: database, Publisher: &recordingPublisher{}})
			event := appendIssueMessage(t, database, events.NewBroker())
			var cutoff *int64
			switch c.cutoff {
			case "below":
				cutoff = new(event.ID - 1)
			case "equal":
				cutoff = new(event.ID)
			case "above":
				cutoff = new(event.ID + 1)
			}
			var form *int16
			if c.existing != idFormUnset {
				form = new(int16(c.existing))
			}
			if c.value {
				if _, err := database.Pool.Exec(t.Context(), `
					update event_message_ids set message_id_form = $2 where event_id = $1
				`, event.ID, form); err != nil {
					t.Fatal(err)
				}
			} else if _, err := database.Pool.Exec(t.Context(), `delete from event_message_ids where event_id = $1`, event.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(t.Context(), `
				update outbox_message_id_state set event_cutoff = $1, cutoff_at = case when $1::bigint is not null then now() end where id
			`, cutoff); err != nil {
				t.Fatal(err)
			}
			if c.earlier != "" {
				if _, err := database.Pool.Exec(t.Context(), `
					insert into server_processes (instance, owner_lock_protocol, heartbeat_at) values (gen_random_uuid(), $1, now() + $2::text::interval)
				`, store.OwnerLockProtocol, c.earlier); err != nil {
					t.Fatal(err)
				}
			}
			ids := []int64{event.ID}
			predicted, err := predictForms(t.Context(), database.Pool, ids)
			if err != nil {
				t.Fatal(err)
			}
			if predicted[event.ID].form != c.want {
				t.Fatalf("predictForms answered form %d, want %d", predicted[event.ID].form, c.want)
			}
			rows := readMessageIDRows(t, database, ids)
			existing := c.existing
			if !c.value {
				existing = idFormToday
			}
			if rows[event.ID].form != existing {
				t.Fatalf("predictForms left form %d on the row, want the %d it held", rows[event.ID].form, existing)
			}
			if mine, err := recordForms(t.Context(), box.deps, box.instance, rows); err != nil || !mine {
				t.Fatalf("record the forms: mine=%t error=%v", mine, err)
			}
			if rows[event.ID].form != c.want {
				t.Fatalf("recordForms answered form %d, want %d", rows[event.ID].form, c.want)
			}
			assertMessageIDForms(t, database, ids, c.want)
			var companions int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from event_message_ids where event_id = $1`, event.ID).Scan(&companions); err != nil {
				t.Fatal(err)
			}
			if !c.value && companions != 0 {
				t.Fatal("the publisher created a companion for an earlier-build event")
			}
		})
	}
}

func TestEachTopicSendTakesTheNewForm(t *testing.T) {
	t.Parallel()
	for _, window := range []int{1, 200} {
		t.Run(fmt.Sprintf("a window of %d", window), func(t *testing.T) {
			t.Parallel()
			scene := newLaneScene(t, bus.WithMaxPayloadCap(4096))
			scene.outbox.deps.LaneWindow = window
			commitMessageIDCutoff(t, scene.database)
			if _, err := scene.database.Pool.Exec(t.Context(), `update issues set route = 'session:ordinary-copy' where key = 'T-1'`); err != nil {
				t.Fatal(err)
			}
			written := scene.append(t, 20, 0, 5, 10)
			scene.scan(t).await(t)
			scene.assertPublishedWithoutAttempts(t, written)
			assertMessageIDHeaders(t, scene, written, idFormNew)
			standIns, copies := 0, 0
			for _, message := range streamMessages(t, scene.conn) {
				var item contracts.Envelope
				if err := json.Unmarshal(message.Data, &item); err != nil {
					t.Fatal(err)
				}
				if destinationKey(message.Subject) != ownerTopicKey {
					copies++
					if got := message.Header.Get(natsgo.MsgIdHdr); got != bus.StoredMsgID(item) {
						t.Fatalf("the session copy on %s goes under %q, want the bus's own %q", message.Subject, got, bus.StoredMsgID(item))
					}
				}
				if sourceEventID(t, item) == written[4].ID && strings.Contains(item.Payload, `"payload_omitted":true`) {
					standIns++
				}
			}
			if standIns != 2 || copies != 1 {
				t.Fatalf("the stream holds %d stand-ins and %d session copies, want one stand-in on each issue subject and one copy", standIns, copies)
			}
			scene.publisher.mu.Lock()
			defer scene.publisher.mu.Unlock()
			for _, preflight := range scene.publisher.preflights {
				for _, item := range preflight.items {
					if !strings.HasPrefix(item.MsgID, "dispatch-m1-") {
						t.Fatalf("a batch's refusals were asked of %+v, want its new-form id", item)
					}
				}
			}
			for _, call := range scene.publisher.calls {
				for _, item := range call.items {
					if !strings.HasPrefix(item.MsgID, "dispatch-m1-") {
						t.Fatalf("a batch carried %+v, want its new-form id", item)
					}
				}
			}
		})
	}
	t.Run("a role forward and a kept copy", func(t *testing.T) {
		t.Parallel()
		scene := newLaneScene(t)
		roles := newRoleRigOn(t, scene.url, scene.client, scene.conn)
		roles.claim(t, "message-id-forward", "message-id-holder", session.SessionEntry{SelfSubscribed: true})
		roleDeps := roles.deps()
		scene.outbox.deps.RoleClaims, scene.outbox.deps.Sessions = roleDeps.RoleClaims, roleDeps.Sessions
		commitMessageIDCutoff(t, scene.database)
		if _, err := scene.database.Pool.Exec(t.Context(), `update issues set route = 'role:message-id-forward' where key = 'T-1'`); err != nil {
			t.Fatal(err)
		}
		written := scene.append(t, 20, 0, 0, 10)
		scene.scan(t).await(t)
		if _, err := scene.database.Pool.Exec(t.Context(), `update issues set route = 'role:message-id-kept' where key = 'T-1'`); err != nil {
			t.Fatal(err)
		}
		written = append(written, scene.append(t, 20, 20, 0, 30)...)
		scene.scan(t).await(t)
		assertMessageIDHeaders(t, scene, written, idFormNew)
		forwarded, kept := 0, 0
		for _, message := range streamMessages(t, scene.conn) {
			var item contracts.Envelope
			if err := json.Unmarshal(message.Data, &item); err != nil {
				t.Fatal(err)
			}
			var want string
			switch message.Subject {
			case contracts.LegacyAgentSubject("message-id-holder"):
				forwarded++
				want = bus.ForwardMsgID(item.DedupeKey, message.Subject)
			case bus.KeptRoleSubject("message-id-kept"):
				kept++
				want = bus.KeptMsgID(item.DedupeKey, "message-id-kept")
			default:
				continue
			}
			if got := message.Header.Get(natsgo.MsgIdHdr); got != want {
				t.Fatalf("the copy on %s goes under %q, want the bus's own %q", message.Subject, got, want)
			}
		}
		if forwarded != 1 || kept != 1 {
			t.Fatalf("the stream holds %d forwards and %d kept copies, want one of each", forwarded, kept)
		}
	})
	t.Run("a mention's copy and an intent's copy", func(t *testing.T) {
		t.Parallel()
		for _, intent := range []bool{false, true} {
			t.Run(fmt.Sprintf("intent %t", intent), func(t *testing.T) {
				t.Parallel()
				scene := newLaneScene(t)
				commitMessageIDCutoff(t, scene.database)
				const comment = "00000000-0000-4000-8000-000000000047"
				const mentioned = "message-id-mentioned"
				seedMentionDelivery(t, scene.database, comment, mentioned, "failed")
				if _, err := scene.database.Pool.Exec(t.Context(), `update issues set route = $1 where key = 'T-1'`, "session:"+mentioned); err != nil {
					t.Fatal(err)
				}
				lane := make([]model.Event, 20)
				for index := range lane {
					lane[index] = model.Event{
						IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "session", ID: "lane-writer"},
						Payload: model.Message{ID: fmt.Sprintf("message-id-scope-%02d", index), IssueKey: new("T-1"), Body: "lane"},
					}
				}
				lane[9] = model.Event{
					IssueKey: new("T-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
					Payload: map[string]any{"id": comment, "body": "Read this.", "mentions": mentionsOf(mentioned)},
				}
				written := appendEvents(t, scene.database, scene.broker, lane...)
				if intent {
					if _, err := scene.database.Pool.Exec(t.Context(), `
						insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq,
							addressee, reason, delivery, dedupe_id, state, settled_at)
						values ('comment', $1, $2, 1, $3, 'issue:T-1', $4, $5, 'mention', 'steer', $6, 'failed', now())
					`, comment, "session:"+mentioned, written[9].ID, written[9].Seq, mentioned,
						model.CommentMentionIdempotencyKey(comment, "session:"+mentioned, "steer")); err != nil {
						t.Fatal(err)
					}
				}
				scene.scan(t).await(t)
				assertMessageIDHeaders(t, scene, written, idFormNew)
				wantKey := contracts.AgentSendDedupeKey(mentioned, model.CommentMentionIdempotencyKey(comment, "session:"+mentioned, "steer"))
				copies := 0
				for _, message := range streamMessages(t, scene.conn) {
					if message.Subject != contracts.LegacyAgentSubject(mentioned) {
						continue
					}
					copies++
					var item contracts.Envelope
					if err := json.Unmarshal(message.Data, &item); err != nil {
						t.Fatal(err)
					}
					if got := message.Header.Get(natsgo.MsgIdHdr); item.DedupeKey != wantKey || got != bus.StoredMsgID(item) {
						t.Fatalf("the copy under the failed mention's key is keyed %q and goes under %q, want %q and the bus's own %q",
							item.DedupeKey, got, wantKey, bus.StoredMsgID(item))
					}
				}
				if copies != 1 {
					t.Fatalf("the mentioned session's subject holds %d copies of the comment, want one", copies)
				}
			})
		}
	})
	t.Run("the record, document and project families", func(t *testing.T) {
		t.Parallel()
		scene := newLaneScene(t)
		commitMessageIDCutoff(t, scene.database)
		writer := model.Actor{Kind: "session", ID: "lane-writer"}
		document := seedDocument(t, scene.database, nil, "private-ids", writer)
		var families []model.Event
		for index := range 20 {
			families = append(families,
				model.Event{Type: model.StepRecordedEventType, Actor: writer, Payload: model.StepRecordedEventPayload{
					StepRecord: model.StepRecord{ID: uuid.NewString(), Issue: "T-1", Task: "default", Step: index + 1, Kind: "step", Role: "tester"},
					Changed:    []string{"issue"},
				}},
				model.Event{ArtifactID: &document, Type: "artifact.human_edited", Actor: writer,
					Payload: map[string]any{"artifact_id": document, "name": "private-ids.md", "from_version": index + 1, "to_version": index + 2}},
				model.Event{ProjectKey: new("TT"), Type: "project.updated", Actor: writer, Payload: map[string]any{"name": fmt.Sprintf("private ids %d", index)}},
			)
		}
		written := appendEvents(t, scene.database, scene.broker, families...)
		waitFor(t, "every family's events published", func() bool {
			scene.scan(t).await(t)
			for _, event := range written {
				if publishedAt(t, scene.database, event.ID) == nil {
					return false
				}
			}
			return true
		})
		assertMessageIDHeaders(t, scene, written, idFormNew)
		type send struct {
			event   int64
			subject string
		}
		stored := map[send]int{}
		for _, message := range streamMessages(t, scene.conn) {
			stored[send{envelopeEventID(t, message.Data), message.Subject}]++
		}
		for _, event := range written {
			sent := 0
			for key, count := range stored {
				if key.event != event.ID {
					continue
				}
				sent++
				if count != 1 || destinationKey(key.subject) != ownerTopicKey {
					t.Fatalf("%s holds %s event %d %d times, want once on its owner's topic family", key.subject, event.Type, event.ID, count)
				}
			}
			if sent == 0 {
				t.Fatalf("the stream holds no topic send of %s event %d", event.Type, event.ID)
			}
		}
	})
}

func TestAPrePublishedTodayFormIDDoesNotTakeDispatchsEvent(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	commitMessageIDCutoff(t, scene.database)
	written := scene.append(t, 20, 0, 0, 0)
	item, _, err := Envelope(written[4], "", model.ProjectPublic)
	if err != nil {
		t.Fatal(err)
	}
	item.Topic = laneSubjects()[0]
	js, err := scene.conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	foreign := item
	foreign.Topic = contracts.LegacyAgentSubject("another-publisher")
	data, err := json.Marshal(foreign)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.PublishMsg(&natsgo.Msg{Subject: foreign.Topic, Data: data,
		Header: natsgo.Header{natsgo.MsgIdHdr: []string{bus.StoredMsgID(item)}}}); err != nil {
		t.Fatalf("publish first under the 5th event's today-form id: %v", err)
	}
	scene.scan(t).await(t)
	bySubject, _ := streamOrder(t, scene.conn)
	want := eventMessageIDs(written)
	for _, subject := range laneSubjects() {
		if !slices.Equal(bySubject[subject], want) {
			t.Fatalf("%s holds %v, want all 20 once and in order, the 5th (%d) among them", subject, bySubject[subject], written[4].ID)
		}
	}
	assertMessageIDForms(t, scene.database, want, idFormNew)
}

func TestAFormReadBeforeTheCutoffIsKeptByTheNextPass(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t, bus.WithPublishAcknowledgementClock(laneAckWait(300*time.Millisecond)))
	cutoff, err := scene.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer cutoff.Rollback(context.Background())
	if err := RecordMessageIDCutoff(t.Context(), cutoff); err != nil {
		t.Fatal(err)
	}
	written := scene.append(t, 20, 0, 0, 0)
	ids := eventMessageIDs(written)
	recorded := make(chan error, 1)
	scene.outbox.deps.afterFormsWrite = sync.OnceFunc(func() {
		forms, err := readMessageIDForms(context.Background(), scene.database, ids)
		for id, row := range forms {
			if err == nil && row.form != idFormToday {
				err = fmt.Errorf("event %d recorded form %d before the cutoff committed, want today's", id, row.form)
			}
		}
		if err == nil {
			err = cutoff.Commit(context.Background())
		}
		recorded <- err
	})
	held := scene.proxy.WithholdPublishAck(bus.Stream, 40)
	defer held.Release()
	run := scene.scan(t)
	testwait.Receive(t, "the stream storing the lane with its answer withheld", held.Held())
	run.await(t)
	if err := testwait.Receive(t, "the forms' write and the cutoff's commit", recorded); err != nil {
		t.Fatal(err)
	}
	held.Release()
	scene.makeDue(t)
	scene.scan(t).await(t)
	scene.assertStored(t, written, "")
	assertMessageIDHeaders(t, scene, written, idFormToday)
}

func TestAnAgreementLeavesAStandingCutoffWhereItIs(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	commitMessageIDCutoff(t, scene.database)
	lapseMessageIDHold(t, scene.database, scene.outbox.instance)
	written := scene.append(t, 20, 0, 0, 0)
	before := readMessageIDCutoff(t, scene.database)
	if before == nil || *before >= written[0].ID {
		t.Fatalf("the cutoff before the agreement is %s, want one below the lane's first event %d", cutoffText(before), written[0].ID)
	}
	if !holdNamesItsHolder(t, scene.database, scene.outbox.instance) {
		t.Fatal("the lapsed hold's row names no build of this tree")
	}
	commitMessageIDCutoff(t, scene.database)
	if after := readMessageIDCutoff(t, scene.database); after == nil || *after != *before {
		t.Fatalf("an agreement while the hold's row names this build moved the cutoff from %d to %s", *before, cutoffText(after))
	}
	runMessageIDSuccessor(t, New(scene.outbox.deps), scene, written)
	scene.assertStored(t, written, "")
	assertMessageIDHeaders(t, scene, written, idFormNew)
}

func TestAFreshDatabasesFirstTakeOpensTheNewForm(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	if _, err := scene.database.Pool.Exec(t.Context(), `delete from duty_holds where name = $1`, publisherHold); err != nil {
		t.Fatal(err)
	}
	box := New(scene.outbox.deps)
	stop := runOn(t, box)
	defer stop()
	waitFor(t, "the first take's revert naming its build", func() bool { return holdNamesItsHolder(t, scene.database, box.instance) })
	if cutoff := readMessageIDCutoff(t, scene.database); cutoff == nil {
		t.Fatal("the first take's revert recorded no cutoff on a database no earlier build serves")
	}
	written := scene.append(t, 20, 0, 0, 0)
	waitFor(t, "the events published", func() bool { return publishedAt(t, scene.database, written[19].ID) != nil })
	scene.assertStored(t, written, "")
	assertMessageIDHeaders(t, scene, written, idFormNew)
}

func TestARevertPastTheHoldsExpiryChangesNothing(t *testing.T) {
	t.Parallel()
	t.Run("a later holder has named the build", func(t *testing.T) {
		t.Parallel()
		scene := newLaneScene(t)
		if _, err := scene.database.Pool.Exec(t.Context(), `delete from duty_holds where name = $1`, publisherHold); err != nil {
			t.Fatal(err)
		}
		stale := New(scene.outbox.deps)
		reached, release := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		stale.beforeRevert = func() {
			close(reached)
			<-release
		}
		staleHold := takeMessageIDHold(t, stale)
		ended := make(chan holdEnd, 1)
		go func() { ended <- stale.publish(t.Context(), staleHold) }()
		testwait.Receive(t, "the stale holder stopped before its revert", reached)
		lapseMessageIDHold(t, scene.database, stale.instance)
		current := New(scene.outbox.deps)
		currentHold := takeMessageIDHold(t, current)
		if err := revertAfterTake(t.Context(), current.deps, current.instance); err != nil {
			t.Fatal(err)
		}
		written := scene.append(t, 20, 0, 0, 0)
		recordFormsAs(t, current.deps, current.instance, scene.database, written...)
		unblock()
		if got := testwait.Receive(t, "the stale holder's revert", ended); got != revertFailed {
			t.Fatalf("the stale holder ended %q, want %q", got, revertFailed)
		}
		assertMessageIDForms(t, scene.database, eventMessageIDs(written), idFormNew)
		if messages := streamMessages(t, scene.conn); len(messages) != 0 {
			t.Fatalf("the stale holder sent %d messages", len(messages))
		}
		if got := current.scan(t.Context(), currentHold); got.failed || got.fenced || got.natsLost {
			t.Fatalf("the current holder's scan ended %+v", got)
		}
		scene.assertStored(t, written, "")
		assertMessageIDHeaders(t, scene, written, idFormNew)
	})
	t.Run("the hold lapses while the revert waits for the state row", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		seedIssue(t, database, "T-1", nil)
		box := holding(t, Deps{Store: database, Publisher: &recordingPublisher{}})
		commitMessageIDCutoff(t, database)
		written := appendIssueMessage(t, database, events.NewBroker())
		recordFormsAs(t, box.deps, box.instance, database, written)
		state, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer state.Rollback(context.Background())
		var statePID uint32
		if err := state.QueryRow(t.Context(), `select pg_backend_pid() from outbox_message_id_state where id for update`).Scan(&statePID); err != nil {
			t.Fatal(err)
		}
		revert := backendMatching("from outbox_message_id_state where id for update")
		deps := box.deps
		deps.Store = tracedStore(t, database, backendPIDTrace{revert})
		done := make(chan error, 1)
		go func() { done <- revertAfterTake(context.Background(), deps, box.instance) }()
		waitFor(t, "the revert waiting for the state row", func() bool { return backendWaitsOn(t, database, revert.pid.Load(), statePID) })
		lapseMessageIDHold(t, database, box.instance)
		if err := state.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "the revert past its hold's expiry", done); !errors.Is(err, errNotTheHolder) {
			t.Fatalf("the revert answered %v, want %v", err, errNotTheHolder)
		}
		assertMessageIDForms(t, database, []int64{written.ID}, idFormNew)
	})
	t.Run("a revert that fails waits holdRetry", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		trace := &statementTracer{}
		box := New(Deps{Store: tracedStore(t, database, trace), Publisher: &recordingPublisher{}, Broker: events.NewBroker(), Listen: database.Pool.Listener})
		fake := clocktest.New(time.Time{})
		box.clock = fake
		lapsed := make(chan error, 1)
		box.beforeRevert = sync.OnceFunc(func() { lapsed <- lapseMessageIDHolder(context.Background(), database, box.instance) })
		listening := make(chan struct{})
		box.afterListening = sync.OnceFunc(func() { close(listening) })
		var waits atomic.Int64
		box.afterStandbyWait = func() { waits.Add(1) }
		base := startBaseProcess(t, database)
		takes := func() int { return len(trace.matching("insert into duty_holds")) }
		stop := runOn(t, box)
		defer stop()
		testwait.Receive(t, "the outbox's LISTEN connection", listening)
		since := waits.Load()
		waitFor(t, "the standby waiting with its LISTEN catch-up wake taken", func() bool {
			return waits.Load() > since && len(box.standbyWake) == 0
		})
		base.stop(t)
		if err := testwait.Receive(t, "the take's revert meeting its lapsed hold", lapsed); err != nil {
			t.Fatal(err)
		}
		retryAt := fake.Now().Add(holdRetry)
		fake.AwaitArmedAt(t, "the wait after the failed revert", retryAt)
		failed := takes()
		waitFor(t, "the failed revert's own Lapse waking the standby channel", func() bool {
			if got := takes(); got != failed {
				t.Fatalf("the outbox took the hold again (%d takes after %d) on its own Lapse's wake", got, failed)
			}
			return len(box.standbyWake) == 1
		})
		crossDeadline(fake, retryAt, func() {
			if got := takes(); got != failed {
				t.Fatalf("the outbox took the hold again (%d takes after %d) before holdRetry", got, failed)
			}
		})
		waitFor(t, "the take after holdRetry", box.Publishing)
		if got := takes(); got != failed+1 {
			t.Fatalf("the outbox made %d takes after the failed one, want one", got-failed)
		}
	})
}

func TestTwoDatabasesGiveOneEventTwoIDs(t *testing.T) {
	t.Parallel()
	var ids []string
	var events []int64
	for range 2 {
		scene := newLaneScene(t)
		commitMessageIDCutoff(t, scene.database)
		written := scene.append(t, 20, 0, 0, 0)
		scene.scan(t).await(t)
		scene.assertStored(t, written, "")
		assertMessageIDHeaders(t, scene, written, idFormNew)
		ids = append(ids, storedMsgIDs(t, scene.conn, laneSubjects()[0])[0])
		events = append(events, written[0].ID)
	}
	if events[0] != events[1] {
		t.Fatalf("the two databases' first events are %v, want one id", events)
	}
	if ids[0] == ids[1] {
		t.Fatalf("event %d goes under %q on both databases, want two ids", events[0], ids[0])
	}
}

func TestACutoffWriterReadsTheFleetOnlyAfterItLocksTheState(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ writer, heartbeat string }{
		{"the agreement", "1 hour"}, {"the agreement", "-1 hour"}, {"the revert", "1 hour"}, {"the revert", "-1 hour"},
	} {
		writer := row.writer
		t.Run(writer+" beside a heartbeat at now() + "+row.heartbeat, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			box := holding(t, Deps{Store: database, Publisher: &recordingPublisher{}})
			state, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer state.Rollback(context.Background())
			var statePID uint32
			if err := state.QueryRow(t.Context(), `select pg_backend_pid() from outbox_message_id_state where id for update`).Scan(&statePID); err != nil {
				t.Fatal(err)
			}
			waiting := backendMatching("from outbox_message_id_state where id for update")
			traced := tracedStore(t, database, backendPIDTrace{waiting})
			done := make(chan error, 1)
			go func() {
				if writer == "the revert" {
					deps := box.deps
					deps.Store = traced
					done <- revertAfterTake(context.Background(), deps, box.instance)
					return
				}
				tx, err := traced.Pool.Begin(context.Background())
				if err != nil {
					done <- err
					return
				}
				defer tx.Rollback(context.Background())
				if err := RecordMessageIDCutoff(context.Background(), tx); err != nil {
					done <- err
					return
				}
				done <- tx.Commit(context.Background())
			}()
			waitFor(t, "the cutoff's write waiting for the state row", func() bool {
				select {
				case err := <-done:
					t.Fatalf("the cutoff's write ended (%v) before it waited for the state row", err)
				default:
				}
				return backendWaitsOn(t, database, waiting.pid.Load(), statePID)
			})
			if _, err := state.Exec(t.Context(), `
				insert into server_processes (instance, owner_lock_protocol, heartbeat_at) values (gen_random_uuid(), $1, now() + $2::text::interval)
			`, store.OwnerLockProtocol, row.heartbeat); err != nil {
				t.Fatal(err)
			}
			if err := state.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the cutoff's write", done); err != nil {
				t.Fatal(err)
			}
			var cutoff *int64
			var at *time.Time
			if err := database.Pool.QueryRow(t.Context(), `select event_cutoff, cutoff_at from outbox_message_id_state where id`).Scan(&cutoff, &at); err != nil {
				t.Fatal(err)
			}
			if cutoff != nil || at != nil {
				t.Fatalf("%s recorded the cutoff %d at %v though an earlier build registered before its lock was granted", writer, *cutoff, at)
			}
		})
	}
}

func TestAnAgreementRecordsTheCutoffOnlyWhileTheHoldNamesThisBuild(t *testing.T) {
	t.Parallel()
	for _, shape := range []string{"no hold", "a hold another build took", "a hold naming this build"} {
		t.Run(shape, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			written := appendIssueMessage(t, database, events.NewBroker())
			holding(t, Deps{Store: database, Publisher: &recordingPublisher{}})
			switch shape {
			case "no hold":
				if _, err := database.Pool.Exec(t.Context(), `delete from duty_holds where name = $1`, publisherHold); err != nil {
					t.Fatal(err)
				}
			case "a hold another build took":
				if _, err := database.Pool.Exec(t.Context(), `update duty_holds set holder = $2 where name = $1`, publisherHold, uuid.New()); err != nil {
					t.Fatal(err)
				}
			}
			commitMessageIDCutoff(t, database)
			if shape != "a hold naming this build" {
				if cutoff := readMessageIDCutoff(t, database); cutoff != nil {
					t.Fatalf("the agreement recorded the cutoff %d under %s", *cutoff, shape)
				}
				return
			}
			if cutoff := readMessageIDCutoff(t, database); cutoff == nil || *cutoff != written.ID {
				t.Fatalf("the agreement recorded the cutoff %s, want %d", cutoffText(cutoff), written.ID)
			}
			appendIssueMessage(t, database, events.NewBroker())
			commitMessageIDCutoff(t, database)
			if cutoff := readMessageIDCutoff(t, database); cutoff == nil || *cutoff != written.ID {
				t.Fatalf("a later agreement moved the cutoff to %s, want it kept at %d", cutoffText(cutoff), written.ID)
			}
		})
	}
}

func TestAnAgreementLeftOpenFreesTheStateRowWithinTheOutboxsIdleBound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	box := holding(t, Deps{Store: database, Publisher: &recordingPublisher{}})
	agreement, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer agreement.Rollback(context.Background())
	if err := RecordMessageIDCutoff(t.Context(), agreement); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*store.OutboxIdleTransactionTimeout)
	defer cancel()
	if err := revertAfterTake(ctx, box.deps, box.instance); err != nil {
		t.Fatalf("the revert after a take answered %v while an agreement sat idle on the state row, want it committed once the outbox's idle bound ended the agreement", err)
	}
	if err := agreement.Commit(context.Background()); err == nil {
		t.Fatal("the agreement left idle past the outbox's idle bound committed, want its session ended")
	}
}

func TestTheRevertRewritesEveryRowTheOutboxCanSendAndNoOther(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	broker := events.NewBroker()
	pending := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "subscription.remove_requested", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: map[string]any{"session_id": "session-removed", "topics": []string{"notifications.dispatch.issue.T-1"}, "pending": true},
	})
	box := holding(t, Deps{Store: database, Publisher: &recordingPublisher{}})
	commitMessageIDCutoff(t, database)
	backlog := make([]model.Event, revertChunk+1)
	for i := range backlog {
		backlog[i] = model.Event{
			IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: "Next"}},
		}
	}
	sendable := appendEvents(t, database, broker, backlog...)
	recordFormsAs(t, box.deps, box.instance, database, sendable...)
	assertMessageIDForms(t, database, eventMessageIDs(sendable), idFormNew)
	if err := revertAfterTake(t.Context(), box.deps, box.instance); err != nil {
		t.Fatal(err)
	}
	if row := readMessageIDRows(t, database, []int64{pending.ID})[pending.ID]; row.form != idFormUnset {
		t.Errorf("the revert recorded form %d on a pending command, which the outbox never sends", row.form)
	}
	assertMessageIDForms(t, database, eventMessageIDs(sendable), idFormToday)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(t.Context(), `set local enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	var raw []byte
	if err := tx.QueryRow(t.Context(), `explain (format json) `+revertRows).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if plan := explaintest.OnePlan(t, raw); explaintest.SeqScansRelation(t, plan, "events") {
		t.Fatalf("the revert scans events sequentially:\n%s", plan)
	}
}
