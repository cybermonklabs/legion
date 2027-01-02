package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/roleresolution"
)

const (
	backsOffAtError = "dispatch outbox: publish event"
	waitsAtInfo     = "dispatch outbox: event waits for the role service"
	deadLetter      = "dispatch outbox: event reached dead-letter threshold"
)

type contractRoles struct{ told *toldRoles }

func (contractRoles) MaxPayload() int64 { return native.RoleServiceRequestMaxBytes }

func (s contractRoles) Request(ctx context.Context, body []byte, _ func() bool) (envoybus.RoleServiceAnswer, error) {
	sent, err := native.DecodeRoleSendRequest(body)
	if err != nil {
		return envoybus.RoleServiceAnswer{}, fmt.Errorf("the role service cannot read %s: %w", body, err)
	}
	request := rolesend.Request{
		Role: sent.Role, PublicationID: sent.PublicationID, Projects: sent.Projects, ConnectedOnly: sent.DeliveryMode == native.RoleDeliveryConnectedOnly,
	}
	if err := json.Unmarshal(sent.Envelope, &request.Envelope); err != nil {
		return envoybus.RoleServiceAnswer{}, fmt.Errorf("the role service cannot read the envelope %s: %w", sent.Envelope, err)
	}
	told := s.told.Send(ctx, request)
	if told.Reason == rolesend.MaybeStored {
		return envoybus.RoleServiceAnswer{}, context.DeadlineExceeded
	}
	answer := map[string]any{"publication_id": sent.PublicationID, "outcome": told.Outcome}
	if told.EventID != "" {
		answer["event_id"] = told.EventID
	}
	if told.Reason != "" {
		answer["reason"] = told.Reason
	}
	if told.Holder != "" {
		answer["holder"] = map[string]any{"session": told.Holder}
	}
	if told.Outcome == rolesend.Unavailable {
		answer["retry_after_ms"] = native.RoleUnavailableRetryMS
	}
	encoded, err := json.Marshal(answer)
	return envoybus.RoleServiceAnswer{Body: encoded}, err
}

// servedRig is Dispatch's outbox and API server on one database and a real stream. At service both
// send to told, which puts what it answers stored on the role's kept lane, as the listener does.
type servedRig struct {
	*roleRig
	handler  http.Handler
	listener *standInListener
	told     *toldRoles
	outbox   *Outbox
	logs     *storetest.LockedLog
	mention  string
	route    string
	comments int
	aged     time.Duration
}

func newServedRig(t *testing.T, service bool, change ...func(*Deps)) *servedRig {
	t.Helper()
	if !service {
		return newRigSending(t, nil, change...)
	}
	return newRigSending(t, func(rig *servedRig) rolesend.Sender {
		caller, err := dispatchenvoy.NewRoleCaller("example-dispatch")
		if err != nil {
			t.Fatal(err)
		}
		return dispatchenvoy.NewRoleSender(caller, contractRoles{rig.told}, clock.Real(), slog.New(slog.DiscardHandler))
	}, change...)
}

// newRigSending is the rig at service with sender's Sender, or at listener where sender is nil.
func newRigSending(t *testing.T, sender func(*servedRig) rolesend.Sender, change ...func(*Deps)) *servedRig {
	t.Helper()
	rig := &servedRig{
		roleRig: newRoleRig(t), listener: newStandInListener(t, nil, nil), told: &toldRoles{}, logs: &storetest.LockedLog{},
		mention: legionclaim.RoleToken("t", relayIssue, "planner"), route: legionclaim.RoleToken("t", relayIssue, "reviewer"),
	}
	rig.told.stores = rig.client
	var sends rolesend.Sender
	if sender != nil {
		sends = sender(rig)
	}
	seedIssue(t, rig.database, relayIssue, nil)
	handler, background := relayAPI(t, rig.database, rig.broker, rig.listener.url, func(input *api.DepsInput) {
		input.RoleSender = sends
	})
	rig.handler = handler
	deps := rig.deps()
	deps.Intents, deps.Undelivered = background.RelayIntent, background.Undelivered
	deps.Logger = slog.New(slog.NewTextHandler(rig.logs, nil))
	deps.RoleSender = sends
	for _, set := range change {
		set(&deps)
	}
	rig.outbox = holding(t, deps)
	return rig
}

func (rig *servedRig) exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func (rig *servedRig) pass(t *testing.T) {
	t.Helper()
	rig.exec(t, `update delivery_intents set next_attempt_at = now() where state = 'pending' and next_attempt_at is not null`)
	rig.exec(t, `update event_delivery_state set next_attempt_at = now() where published_at is null and next_attempt_at is not null`)
	rig.outbox.scan(t.Context(), unfenced{})
}

// passWithNoRecord is a pass of a process that is gone once its sends have left: none of them is recorded.
func (rig *servedRig) passWithNoRecord(t *testing.T) {
	t.Helper()
	rig.exec(t, `
		create function refuse_the_record() returns trigger language plpgsql as $$ begin raise exception 'the process is gone'; end $$;
		create trigger refuse_the_record before update on delivery_intents for each row
		when (new.attempt_count > old.attempt_count or new.state <> old.state) execute function refuse_the_record()
	`)
	rig.pass(t)
	rig.exec(t, `drop trigger refuse_the_record on delivery_intents; drop function refuse_the_record()`)
}

func (rig *servedRig) age(t *testing.T, by time.Duration) {
	t.Helper()
	rig.aged += by
	rig.exec(t, `update events set created_at = created_at - $1::interval`, by)
	rig.exec(t, `update event_delivery_state set published_at = published_at - $1::interval`, by)
	rig.exec(t, `update event_recipients set event_at = event_at - $1::interval, first_tried_at = first_tried_at - $1::interval`, by)
	rig.exec(t, `
		update outbox_role_copy_expiries
		set first_tried_at = first_tried_at - $1::interval, kept_at = kept_at - $1::interval, dropped_at = dropped_at - $1::interval
	`, by)
	rig.exec(t, `update delivery_intents set created_at = created_at - $1::interval, first_tried_at = first_tried_at - $1::interval`, by)
	rig.exec(t, `update comment_deliveries set created_at = created_at - $1::interval`, by)
}

func (rig *servedRig) now() time.Time { return time.Now().Add(rig.aged) }

func (rig *servedRig) isAt(stored, moment time.Time) bool {
	return stored.Sub(moment.Add(-rig.aged)).Abs() < 2*time.Minute
}

type sentPost struct{ kind, id string }

func (rig *servedRig) comment(t *testing.T) sentPost {
	t.Helper()
	return sentPost{"comment", createdID(t, "the comment", dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/issues/"+relayIssue+"/comments",
		map[string]any{"body": "For the role.", "mentions": []map[string]any{{"target": "role:" + rig.mention}}}))}
}

func (rig *servedRig) message(t *testing.T) sentPost {
	t.Helper()
	return sentPost{"comment", createdID(t, "the message", dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/issues/"+relayIssue+"/messages",
		map[string]any{"body": "For the role.", "target": "role:" + rig.mention, "delivery": "steer"}))}
}

func (rig *servedRig) carriedMessage(t *testing.T) sentPost {
	t.Helper()
	post := rig.message(t)
	post.kind = "message"
	rig.exec(t, ofAMessage+` where post_id = $1`, post.id)
	return post
}

func (rig *servedRig) event(t *testing.T) model.Event {
	t.Helper()
	return rig.routed(t, "issue.updated", model.IssueEventPayload{Issue: model.Issue{Title: "An issue"}})
}

func (rig *servedRig) routed(t *testing.T, eventType string, payload any) model.Event {
	t.Helper()
	rig.exec(t, `update issues set route = $1 where key = $2`, "role:"+rig.route, relayIssue)
	event := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(relayIssue), Type: eventType, Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: payload,
	})
	rig.exec(t, `update events set notify = true where id = $1`, event.ID)
	return event
}

func (rig *servedRig) asked(sourceEventID string) []rolesend.Request {
	return slices.DeleteFunc(rig.told.requests(), func(request rolesend.Request) bool {
		return request.Envelope.SourceEventID != sourceEventID
	})
}

func (rig *servedRig) askedFor(post sentPost) []rolesend.Request {
	return rig.asked("dispatch-post:" + post.kind + ":" + post.id)
}

func (rig *servedRig) firstTried(t *testing.T, post sentPost) time.Time {
	t.Helper()
	var at time.Time
	if err := rig.database.Pool.QueryRow(t.Context(), `select first_tried_at from delivery_intents where post_id = $1`, post.id).Scan(&at); err != nil {
		t.Fatalf("read when the %s was first tried: %v", post.kind, err)
	}
	return at.Add(rig.aged)
}

func (rig *servedRig) requireTold(t *testing.T, what string, asked func() int, says ...string) string {
	t.Helper()
	sends := asked()
	rig.pass(t)
	rig.pass(t)
	if again := asked() - sends; again != 0 {
		t.Errorf("%s was sent %d times more after its end, want none", what, again)
	}
	comments := undeliveredComments(t, rig.database)
	found := comments[min(rig.comments, len(comments)):]
	rig.comments = len(comments)
	if len(found) != 1 {
		t.Fatalf("the end of %s left the undelivered comments %+v, want one", what, found)
	}
	body := found[0].body
	for _, say := range says {
		if !strings.Contains(body, say) {
			t.Errorf("the undelivered comment about %s does not say %q:\n%s", what, say, body)
		}
	}
	return body
}

func (rig *servedRig) requirePostTold(t *testing.T, post sentPost, says ...string) {
	t.Helper()
	reference := "the comment dispatch://" + relayIssue + "/comment/" + post.id
	body := rig.requireTold(t, reference, func() int { return len(rig.askedFor(post)) }, append(says, reference, "`"+rig.mention+"`")...)
	rig.requireTimes(t, reference, body, rig.firstTried(t, post))
}

var toldTimes = regexp.MustCompile(`It was first tried at (.+? UTC), and Dispatch stopped at (.+? UTC)[:.] `)

func (rig *servedRig) requireTimes(t *testing.T, what, body string, first time.Time) {
	t.Helper()
	times := toldTimes.FindStringSubmatch(body)
	if times == nil {
		t.Errorf("the undelivered comment about %s gives no first try and end:\n%s", what, body)
		return
	}
	for index, want := range []time.Time{first, rig.now()} {
		if told, err := time.Parse("2006-01-02 15:04 UTC", times[index+1]); err != nil || !rig.isAt(told, want) {
			t.Errorf("the undelivered comment about %s gives the time %s, want %s:\n%s", what, times[index+1], want.Add(-rig.aged).UTC(), body)
		}
	}
}

func (rig *servedRig) requireEventTold(t *testing.T, event model.Event, first time.Time, says ...string) {
	t.Helper()
	what := fmt.Sprintf("event %d", event.ID)
	body := rig.requireTold(t, what, func() int { return len(rig.asked(fmt.Sprint(event.ID))) }, append(says, "`"+event.Type+"`", "`"+rig.route+"`")...)
	if !first.IsZero() {
		rig.requireTimes(t, what, body, first)
	} else if !strings.Contains(body, string(rolesend.FirstTryUnknown)) {
		t.Errorf("the undelivered comment about %s does not say %q:\n%s", what, rolesend.FirstTryUnknown, body)
	}
	if publishedAt(t, rig.database, event.ID) == nil {
		t.Errorf("event %d is still owed after its end", event.ID)
	}
}

func (rig *servedRig) requireNothingTold(t *testing.T) {
	t.Helper()
	if comments := undeliveredComments(t, rig.database); len(comments) != 0 {
		t.Fatalf("the undelivered comments are %+v, want none", comments)
	}
}

const (
	notDelivered = "Dispatch did not deliver "
	mayBeThere   = "Dispatch does not know whether "
	noReadSeen   = "No read of "
	sendAgain    = "send it the work again"
	lookFirst    = rolesend.MayHaveArrivedAdvice

	inTheServersLog = "The details are in the server's log"
)

func TestEachEndOfARoleSendIsTold(t *testing.T) {
	t.Parallel()
	refuse := func(reason string) rolesend.Answer { return rolesend.Answer{Outcome: rolesend.Refused, Reason: reason} }
	unavailable := rolesend.Answer{Outcome: rolesend.Unavailable}
	maybeStored := rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored}
	stored := rolesend.Answer{Outcome: rolesend.Stored}

	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		rig := newServedRig(t, true)
		for _, write := range []func(*testing.T) sentPost{rig.comment, rig.message} {
			rig.told.tell(refuse(rolesend.ForbiddenMode))
			post := write(t)
			rig.pass(t)
			rig.requirePostTold(t, post, notDelivered, "(`forbidden_mode`)", sendAgain)
			if asked := rig.askedFor(post); post.kind == "comment" && !slices.Equal(asked[0].Projects, []string{"TT"}) {
				t.Errorf("the comment's request names the projects %v, want its own", asked[0].Projects)
			}
		}
		event := rig.event(t)
		rig.told.tell(refuse("key_taken"))
		rig.pass(t)
		rig.requireEventTold(t, event, rig.now(), notDelivered, "(`key_taken`)", sendAgain)

		for eventType, payload := range map[string]any{
			contracts.DispatchChildStatus: model.ChildStatusEventPayload{ChildKey: "KID-7", From: "todo", To: "done"},
			"result.recorded":             model.CheckResultEventPayload{Issue: "KID-7", CheckIssue: relayIssue, Verdict: "pass"},
		} {
			ofAnother := rig.routed(t, eventType, payload)
			sent := func() []rolesend.Request { return rig.asked(fmt.Sprint(ofAnother.ID)) }
			rig.pass(t)
			if asked := sent(); len(asked) == 0 || !slices.Equal(asked[0].Projects, []string{"KID", "TT"}) {
				t.Errorf("the requests of %s are %+v, want one that names its project and the other issue's", eventType, asked)
			}
			rig.requireTold(t, eventType, func() int { return len(sent()) },
				notDelivered+"an event to the role `"+rig.route+"`. "+inTheServersLog+".")
		}
	})

	for _, row := range []struct {
		name     string
		firstTry func(t *testing.T, rig *servedRig, write func(*testing.T) sentPost) sentPost
		says     []string
	}{
		{"expired after a lost answer", func(t *testing.T, rig *servedRig, write func(*testing.T) sentPost) sentPost {
			rig.told.tell(maybeStored)
			post := write(t)
			rig.pass(t)
			return post
		}, []string{mayBeThere, "(`expired`), but an earlier try may have arrived", lookFirst}},
		{"expired after a try that left no record", func(t *testing.T, rig *servedRig, write func(*testing.T) sentPost) sentPost {
			post := write(t)
			if _, err := rig.database.Pool.Exec(t.Context(), `update delivery_intents set first_tried_at = now() where post_id = $1`, post.id); err != nil {
				t.Fatalf("leave the mark of a process that was killed after its send: %v", err)
			}
			return post
		}, []string{mayBeThere, "(`expired`), but an earlier try may have arrived", lookFirst}},
		{"expired after a try that never left", func(t *testing.T, rig *servedRig, write func(*testing.T) sentPost) sentPost {
			rig.told.tell(rolesend.Answer{Outcome: rolesend.NotSent})
			post := write(t)
			rig.pass(t)
			return post
		}, []string{notDelivered, "(`expired`)", sendAgain}},
		{"expired after a failed try and one that left no record", func(t *testing.T, rig *servedRig, write func(*testing.T) sentPost) sentPost {
			rig.told.tell(unavailable)
			post := write(t)
			rig.pass(t)
			rig.passWithNoRecord(t)
			if sends := len(rig.askedFor(post)); sends != 2 {
				t.Fatalf("the %s was sent %d times, want 2", post.kind, sends)
			}
			return post
		}, []string{mayBeThere, "(`expired`), but an earlier try may have arrived", lookFirst}},
		{"expired after a failed try and one that never left", func(t *testing.T, rig *servedRig, write func(*testing.T) sentPost) sentPost {
			rig.told.tell(rolesend.Answer{Outcome: rolesend.NotSent}, unavailable)
			post := write(t)
			rig.pass(t)
			rig.pass(t)
			return post
		}, []string{notDelivered, "(`expired`)", sendAgain}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRigSending(t, func(rig *servedRig) rolesend.Sender { return rig.told })
			for _, write := range []func(*testing.T) sentPost{rig.comment, rig.message, rig.carriedMessage} {
				post := row.firstTry(t, rig, write)
				rig.told.tell(stored)
				rig.pass(t)
				copies := keptLane(t, rig.client, rig.mention)
				if len(copies) == 0 {
					t.Fatalf("Envoy keeps no copy of the %s after its second try", post.kind)
				}
				expire(t, rig.client, rig.mention, copies[len(copies)-1])
				rig.outbox.passKeptExpiries(t.Context(), unfenced{})
				rig.requirePostTold(t, post, row.says...)
			}
		})
	}

	t.Run("expired", func(t *testing.T) {
		t.Parallel()
		rig := newServedRig(t, true)
		rig.told.tell(stored)
		post := rig.comment(t)
		rig.pass(t)
		copies := keptLane(t, rig.client, rig.mention)
		if len(copies) != 1 {
			t.Fatalf("the role's kept lane holds %d copies of the comment, want one", len(copies))
		}
		notice, err := json.Marshal(expire(t, rig.client, rig.mention, copies[0]))
		if err != nil {
			t.Fatal(err)
		}
		rig.outbox.passKeptExpiries(t.Context(), unfenced{})
		if _, err := rig.client.JS().Publish(envoybustest.KeptExpiredSubject(rig.mention), notice, natsgo.MsgId("the same notice again")); err != nil {
			t.Fatalf("store the same notice under a second message id: %v", err)
		}
		if notices := storedCopies(t, rig.client, envoybustest.KeptExpiredSubject(rig.mention)); notices != 2 {
			t.Fatalf("the stream holds %d notices of the copy, want the two that the test stored", notices)
		}
		rig.outbox.passKeptExpiries(t.Context(), unfenced{})
		rig.requirePostTold(t, post, notDelivered, "(`expired`)", sendAgain)

		event := rig.event(t)
		rig.pass(t)
		expireUpTo(t, rig.roleRig, rig.outbox, unfenced{}, rig.route, event.ID, maxRoleKeeps)
		if asked := rig.asked(fmt.Sprint(event.ID)); len(asked) != maxRoleKeeps ||
			asked[0].PublicationID != asked[0].Envelope.DedupeKey ||
			asked[1].PublicationID != envoybustest.KeptAttemptMsgID(asked[1].Envelope.DedupeKey, rig.route, 2) ||
			asked[2].PublicationID != envoybustest.KeptAttemptMsgID(asked[2].Envelope.DedupeKey, rig.route, 3) {
			t.Errorf("the event was kept by the requests %+v, want one for each keep, each keep again under an id of its own", asked)
		}
		rig.requireEventTold(t, event, rig.now(), notDelivered, sendAgain)
	})

	t.Run("expired, in the role service's words", func(t *testing.T) {
		t.Parallel()
		rig := newServedRig(t, true)
		want := "The role service deferred the message for 72 hours, and no live session was the holder of role:" + rig.mention + " in that time."
		for _, write := range []func(*testing.T) sentPost{rig.comment, rig.message} {
			rig.told.tell(stored)
			post := write(t)
			rig.pass(t)
			copies := keptLane(t, rig.client, rig.mention)
			if len(copies) == 0 {
				t.Fatalf("the role's kept lane holds no copy of the %s", post.kind)
			}
			expire(t, rig.client, rig.mention, copies[len(copies)-1])
			rig.outbox.passKeptExpiries(t.Context(), unfenced{})
			if state, failure := lastAttemptEnd(t, rig.database, post); state != model.DeliveryStateFailed || failure != want {
				t.Errorf("the %s's attempt whose copy the role service kept ended %s with %q, want failed with %q", post.kind, state, failure, want)
			}
		}
	})

	t.Run("no-answer, an event waits on", func(t *testing.T) {
		t.Parallel()
		registry := metrics.New()
		rig := newServedRig(t, true, func(deps *Deps) {
			deps.PublishFailures = registry.NewCounter("envoy_dispatch_outbox_publish_failures_total", "Destinations that were not reached")
		})
		event := rig.event(t)
		rig.age(t, 2*time.Hour)
		rig.told.tell(unavailable, maybeStored)
		for range 12 {
			rig.pass(t)
		}
		rig.age(t, 71*time.Hour)
		rig.pass(t)
		if publishedAt(t, rig.database, event.ID) != nil {
			t.Fatal("the event ended without an answer inside its limit")
		}
		logs := rig.logs.String()
		if strings.Contains(logs, backsOffAtError) || strings.Count(logs, waitsAtInfo) != 13 || strings.Count(logs, deadLetter) != 1 {
			t.Errorf("the 13 tries logged\n%s\nwant %q for each, none of %q, and %q for the tenth", logs, waitsAtInfo, backsOffAtError, deadLetter)
		}
		if counted := failureReasons(t, registry); !strings.Contains(counted, `{reason="role_service"} 13`) || strings.Contains(counted, `reason="failed"`) {
			t.Errorf("the 13 tries were counted\n%s\nwant them under role_service alone", counted)
		}
		rig.told.tell(stored)
		rig.pass(t)
		if publishedAt(t, rig.database, event.ID) == nil || len(rig.asked(fmt.Sprint(event.ID))) != 1 {
			t.Error("the event did not go out once the role service answered")
		}
		rig.requireNothingTold(t)
	})

	t.Run("too-large", func(t *testing.T) {
		t.Parallel()
		rig := newServedRig(t, true)
		event := rig.event(t)
		rig.told.tell(stored, refuse(rolesend.TooLarge))
		rig.pass(t)
		asked := rig.asked(fmt.Sprint(event.ID))
		if len(asked) != 2 || asked[0].PublicationID != asked[1].PublicationID || payloadLeftOut(t, asked[0]) || !payloadLeftOut(t, asked[1]) {
			t.Fatalf("the event was sent by %+v, want it whole and then once without its payload, under one id", asked)
		}
		if publishedAt(t, rig.database, event.ID) == nil {
			t.Error("the event is still owed after its small copy arrived")
		}
		rig.requireNothingTold(t)

		event = rig.event(t)
		rig.told.tell(refuse(rolesend.TooLarge))
		rig.pass(t)
		if asked := rig.asked(fmt.Sprint(event.ID)); len(asked) != 2 {
			t.Errorf("the event was sent %d times, want twice", len(asked))
		}
		rig.requireEventTold(t, event, rig.now(), notDelivered, "(`too_large`)")

		const quotes = 150_000
		event = rig.event(t)
		rig.exec(t, `update events set payload = jsonb_set(payload, '{title}', to_jsonb(repeat('"', $2))) where id = $1`, event.ID, quotes)
		event.Payload = map[string]any{"title": strings.Repeat(`"`, quotes)}
		whole, err := envelope(event, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		if encoded, err := json.Marshal(whole); err != nil || len(encoded) >= native.RoleServiceRequestMaxBytes {
			t.Fatalf("the envelope has %d bytes (%v), want one that fits where its request does not", len(encoded), err)
		}
		rig.told.tell(stored)
		rig.pass(t)
		if asked := rig.asked(fmt.Sprint(event.ID)); len(asked) != 1 || !payloadLeftOut(t, asked[0]) {
			t.Fatalf("the event whose request is too large was sent by %+v, want once and without its payload", asked)
		}
		if publishedAt(t, rig.database, event.ID) == nil {
			t.Error("the event is still owed after its small copy arrived")
		}
		if told := undeliveredComments(t, rig.database); len(told) != 1 {
			t.Errorf("the undelivered comments are %+v, want that of the refused event alone", told)
		}
	})

	t.Run("controller-feed", func(t *testing.T) {
		t.Parallel()
		rig := newServedRig(t, true)
		rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{SelfSubscribed: true})
		refused := appendFeedCopy(t, rig.roleRig, model.Actor{Kind: "user", ID: "alice"})
		rig.told.tell(refuse(rolesend.SessionStopped))
		rig.pass(t)
		if attempts, _, _ := eventState(t, rig.database, refused.ID); attempts != 0 {
			t.Errorf("the feed counts %d attempts for a controller that has left, want none", attempts)
		}
		rig.claimRegisteredAt(t, feedRole, feedHolder, 2*roleresolution.GoneHorizon)
		sends := len(rig.told.requests())
		rig.age(t, 73*time.Hour)
		rig.pass(t)
		rig.pass(t)
		if again := len(rig.told.requests()); again != sends || publishedAt(t, rig.database, refused.ID) != nil {
			t.Fatalf("the feed made %d sends while nobody held the controller's role, want it to wait", again-sends)
		}
		rig.claim(t, feedRole, "ses_next_controller", roleresolution.SessionEntry{SelfSubscribed: true})
		rig.told.tell(unavailable)
		for range 3 {
			rig.pass(t)
		}
		rig.age(t, 73*time.Hour)
		rig.pass(t)
		if publishedAt(t, rig.database, refused.ID) != nil {
			t.Fatal("the feed ended without an answer")
		}
		for _, request := range rig.told.requests() {
			if !request.ConnectedOnly {
				t.Errorf("the feed asked %+v, want a running session alone", request)
			}
		}
		rig.told.tell(rolesend.Answer{Outcome: rolesend.Delivered, Holder: "ses_next_controller"})
		rig.pass(t)
		if publishedAt(t, rig.database, refused.ID) == nil {
			t.Error("the feed did not go out once a controller was back")
		}
		rig.requireNothingTold(t)
	})

	for _, row := range []struct {
		word, opens, says, advice string
	}{
		{"expired", noReadSeen, "was recorded", lookFirst},
		{"recipient_refused", notDelivered, "the session that held the role could not take it", sendAgain},
		{rolesend.TooLarge, mayBeThere, "it is too large for Envoy", lookFirst},
		{"a_later_word", mayBeThere, inTheServersLog, lookFirst},
	} {
		t.Run("ended, "+row.word, func(t *testing.T) {
			t.Parallel()
			rig := newServedRig(t, true)
			ended := rolesend.Answer{Outcome: rolesend.EndedByEnvoy, Reason: row.word}
			rig.told.tell(ended, unavailable)
			post := rig.comment(t)
			rig.pass(t)
			rig.pass(t)
			rig.requirePostTold(t, post, row.opens, row.says, row.advice)
			event := rig.event(t)
			rig.told.tell(ended, unavailable)
			rig.pass(t)
			rig.pass(t)
			rig.requireEventTold(t, event, rig.now(), row.opens, row.says, row.advice)
			if sends := len(rig.asked(fmt.Sprint(event.ID))); sends != 2 {
				t.Errorf("the event was sent %d times, want no send after the final answer to the second", sends)
			}
		})
	}
}

func TestTheEndOfARetrySaysWhatAnEarlierAttemptLeftOpen(t *testing.T) {
	t.Parallel()
	unavailable := rolesend.Answer{Outcome: rolesend.Unavailable}
	lost := rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored}
	taken := rolesend.Answer{Outcome: rolesend.Refused, Reason: "key_taken"}
	doubt := []string{mayBeThere, "but an earlier try may have arrived", lookFirst}
	comment, message := (*servedRig).comment, (*servedRig).message
	relay := func(t *testing.T, rig *servedRig) {
		t.Helper()
		rig.pass(t)
		rig.outbox.relayDueIntents(t.Context(), unfenced{}, false)
	}
	for _, first := range []struct {
		name  string
		posts []func(*servedRig, *testing.T) sentPost
		leave func(t *testing.T, rig *servedRig, post sentPost)
		mode  string
		says  []string
	}{
		{"an answer was lost before a refusal", []func(*servedRig, *testing.T) sentPost{comment, message}, func(t *testing.T, rig *servedRig, post sentPost) {
			rig.told.tell(taken, lost)
			rig.pass(t)
			rig.pass(t)
			rig.requirePostTold(t, post, doubt...)
		}, "steer", doubt},
		{"its answer was lost, and an older build replaced it in another mode", []func(*servedRig, *testing.T) sentPost{message}, func(t *testing.T, rig *servedRig, post sentPost) {
			rig.told.tell(lost)
			rig.pass(t)
			rig.exec(t, `update comment_deliveries set state = 'failed', claimed_at = null, error = $2 where comment_id = $1`,
				post.id, model.MessageSupersededByModeChange)
			rig.exec(t, ofAMessage+`, state = 'failed', settled_at = now(), last_error = $2 where post_id = $1`,
				post.id, model.MessageSupersededByModeChange)
		}, "aside", doubt},
		{"a session got it and reported an error", []func(*servedRig, *testing.T) sentPost{comment, message}, func(t *testing.T, rig *servedRig, post sentPost) {
			const reader = "ses_reported_an_error"
			rig.told.tell(rolesend.Answer{Outcome: rolesend.Delivered, Holder: reader})
			rig.pass(t)
			agentWrite(t, &relayRig{handler: rig.handler}, http.MethodPost, "/api/v1/"+post.kind+"s/"+post.id+"/reply", reader,
				map[string]any{"attempt": 1, "error": "No active model on session"})
		}, "steer", doubt},
		{"it was refused", []func(*servedRig, *testing.T) sentPost{comment, message}, func(t *testing.T, rig *servedRig, post sentPost) {
			rig.told.tell(taken)
			rig.pass(t)
			rig.requirePostTold(t, post, notDelivered, "(`key_taken`)", sendAgain)
		}, "steer", []string{notDelivered, sendAgain}},
	} {
		for _, end := range []struct {
			name string
			run  func(t *testing.T, rig *servedRig)
			says string
		}{
			{"is kept and expires", func(t *testing.T, rig *servedRig) {
				rig.told.tell(rolesend.Answer{Outcome: rolesend.Stored})
				relay(t, rig)
				copies := keptLane(t, rig.client, rig.mention)
				if len(copies) == 0 {
					t.Fatal("Envoy keeps no copy of the Retry")
				}
				expire(t, rig.client, rig.mention, copies[len(copies)-1])
				rig.outbox.passKeptExpiries(t.Context(), unfenced{})
			}, "(`expired`)"},
			{"finds a holder without its mode", func(t *testing.T, rig *servedRig) {
				rig.told.tell(rolesend.Answer{Outcome: rolesend.Refused, Reason: rolesend.ForbiddenMode})
				relay(t, rig)
			}, "(`forbidden_mode`)"},
			{"passes its limit", func(t *testing.T, rig *servedRig) {
				rig.told.tell(unavailable)
				relay(t, rig)
				rig.age(t, 73*time.Hour)
				relay(t, rig)
			}, "Envoy could not take it"},
		} {
			t.Run(first.name+", and the Retry "+end.name, func(t *testing.T) {
				t.Parallel()
				rig := newRigSending(t, func(rig *servedRig) rolesend.Sender { return rig.told })
				for _, write := range first.posts {
					post := write(rig, t)
					first.leave(t, rig, post)
					retried := dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/"+post.kind+"s/"+post.id+"/deliveries",
						map[string]any{"target": "role:" + rig.mention, "delivery": first.mode})
					if retried.Code != http.StatusCreated {
						t.Fatalf("retry the %s: status=%d body=%s", post.kind, retried.Code, retried.Body.String())
					}
					rig.requireNewAttempt(t, post)
					end.run(t, rig)
					rig.requirePostTold(t, post, append([]string{end.says}, first.says...)...)
				}
			})
		}
	}
}

func (rig *servedRig) requireNewAttempt(t *testing.T, post sentPost) {
	t.Helper()
	var states []string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select array_agg(state order by attempt) from comment_deliveries where comment_id = $1
	`, post.id).Scan(&states); err != nil {
		t.Fatalf("read the attempts of the %s: %v", post.kind, err)
	}
	if want := []string{model.DeliveryStateFailed, model.DeliveryStatePending}; !slices.Equal(states, want) {
		t.Fatalf("after its Retry the %s has attempts %q, want %q", post.kind, states, want)
	}
}

type brokenClaims struct {
	roleresolution.ClaimStore
	broken atomic.Bool
	read   func()
}

func (c *brokenClaims) RoleClaim(ctx context.Context, role string) (roleresolution.RoleClaim, error) {
	if c.read != nil {
		c.read()
	}
	if c.broken.Load() {
		return roleresolution.RoleClaim{}, errors.New("the claims do not answer")
	}
	return c.ClaimStore.RoleClaim(ctx, role)
}

func payloadLeftOut(t *testing.T, request rolesend.Request) bool {
	t.Helper()
	var frame struct {
		Payload struct {
			Omitted bool `json:"payload_omitted"`
		} `json:"payload"`
	}
	if err := json.Unmarshal([]byte(request.Envelope.Payload), &frame); err != nil {
		t.Fatalf("decode the sent event: %v", err)
	}
	return frame.Payload.Omitted
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestARefusalIsWrittenOnce(t *testing.T) {
	refused := rolesend.Answer{Outcome: rolesend.Refused, Reason: "key_taken"}

	t.Run("the process dies between the comment and the batch's record", func(t *testing.T) {
		rig := newServedRig(t, true)
		event := rig.event(t)
		rig.told.tell(refused)
		rig.exec(t, `
			create function die() returns trigger language plpgsql as $$ begin raise exception 'the process is gone'; end $$;
			create trigger die before update on event_delivery_state for each row
				when (new.published_at is distinct from old.published_at) execute function die();
		`)
		rig.pass(t)
		if publishedAt(t, rig.database, event.ID) != nil || len(undeliveredComments(t, rig.database)) != 1 {
			t.Fatalf("the crash left %d comments and the event published %v, want the comment alone",
				len(undeliveredComments(t, rig.database)), publishedAt(t, rig.database, event.ID))
		}
		rig.exec(t, `drop trigger die on event_delivery_state`)
		rig.pass(t)
		rig.requireEventTold(t, event, rig.now(), "(`key_taken`)")
		if sends := len(rig.asked(fmt.Sprint(event.ID))); sends != 1 {
			t.Errorf("the event was sent %d times, want once", sends)
		}
	})

	t.Run("the hold is lost in the refusal's transaction", func(t *testing.T) {
		var deps Deps
		rig := newServedRig(t, true, func(built *Deps) { deps = *built })
		event := rig.event(t)
		rig.told.tell(refused)
		armed := armTakeover(t, rig.database, &deps)
		rig.outbox = holding(t, deps)
		armed.Store(true)
		rig.pass(t)
		if armed.Load() {
			t.Fatal("the pass never reached the refusal's transaction")
		}
		var refusals *string
		if err := rig.database.Pool.QueryRow(t.Context(), `select refused_destinations::text from event_delivery where id = $1`, event.ID).Scan(&refusals); err != nil {
			t.Fatalf("read the event's refused destinations: %v", err)
		}
		if comments := undeliveredComments(t, rig.database); refusals != nil || len(comments) != 0 || publishedAt(t, rig.database, event.ID) != nil {
			t.Fatalf("the lost hold left the refusal %v and the comments %+v, want neither", refusals, comments)
		}
		rig.outbox = holding(t, deps)
		rig.pass(t)
		rig.requireEventTold(t, event, rig.now(), "(`key_taken`)")
	})

	t.Run("a feed that is kept again hears ended", func(t *testing.T) {
		rig := newServedRig(t, true)
		rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{SelfSubscribed: true})
		feed := appendFeedCopy(t, rig.roleRig, model.Actor{Kind: "user", ID: "alice"})
		rig.told.tell(rolesend.Answer{Outcome: rolesend.Stored})
		rig.pass(t)
		lines := &storetest.LockedLog{}
		logtest.SetDefault(t, slog.NewTextHandler(lines, nil))
		rig.told.tell(rolesend.Answer{Outcome: rolesend.EndedByEnvoy, Reason: "expired"})
		expireUpTo(t, rig.roleRig, rig.outbox, unfenced{}, feedRole, feed.ID, 1)
		if rows := expiryRows(t, rig.database, feed.ID, feedRole); len(rows) != 1 || !rows[0].settled {
			t.Fatalf("the feed's expiries are %+v, want one that is settled", rows)
		}
		if errors := strings.Count(lines.String(), "level=ERROR"); errors != 1 {
			t.Errorf("the feed's end logged %d ERROR lines, want one:\n%s", errors, lines.String())
		}
		sends := len(rig.told.requests())
		rig.outbox.passKeptExpiries(t.Context(), unfenced{})
		if again := len(rig.told.requests()); again != sends {
			t.Errorf("the next pass sent the feed %d times more, want none", again-sends)
		}
		rig.requireNothingTold(t)
	})
}

func TestAKeepAgainThroughTheRoleServiceWaitsForAPendingMention(t *testing.T) {
	t.Parallel()
	rig := newServedRig(t, true)
	rig.exec(t, `update issues set route = $1 where key = $2`, "role:"+rig.route, relayIssue)
	rig.told.tell(rolesend.Answer{Outcome: rolesend.Stored})
	const mentioned = "s-mentioned"
	comment := createdID(t, "the comment", dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/issues/"+relayIssue+"/comments",
		map[string]any{"body": "For the session.", "mentions": []map[string]any{{"target": "session:" + mentioned}}}))
	event := eventOfPost(t, rig.database, "comment.created", comment)
	rig.exec(t, `update comment_deliveries set state = 'sent', session_id = $2 where comment_id = $1`, comment, mentioned)
	rig.exec(t, `update delivery_intents set state = 'sent', settled_at = now() where post_id = $1`, comment)
	rig.pass(t)
	if copies := keptLane(t, rig.client, rig.route); len(copies) != 1 {
		t.Fatalf("the role's kept lane holds %d copies, want one", len(copies))
	}
	rig.exec(t, `update comment_deliveries set state = 'pending', claimed_at = now() where comment_id = $1`, comment)

	expireUpTo(t, rig.roleRig, rig.outbox, unfenced{}, rig.route, event, 1)

	rows := expiryRows(t, rig.database, event, rig.route)
	if len(keptLane(t, rig.client, rig.route)) != 1 || len(rows) != 1 || rows[0].settled || rows[0].failures != 0 || rows[0].due == nil {
		t.Fatalf("with the mention on its way the expiries are %+v, want one that waits with no attempt counted", rows)
	}
	if wait := time.Until(*rows[0].due); wait <= 0 || wait > mentionPendingDelay+time.Second {
		t.Errorf("the row is looked at again in %s, want %s", wait, mentionPendingDelay)
	}
	rig.exec(t, `update comment_deliveries set state = 'sent' where comment_id = $1`, comment)
	rig.exec(t, `update outbox_role_copy_expiries set next_attempt_at = now() where event_id = $1`, event)
	rig.outbox.passKeptExpiries(t.Context(), unfenced{})
	copies := keptLane(t, rig.client, rig.route)
	want := "agent." + mentioned + "." + comment + ":session:" + mentioned + ":steer"
	if len(copies) != 2 || envelopeOf(t, copies[1]).MentionDedupeKeys[mentioned] != want {
		t.Fatalf("once the mention settled the lane holds %d copies, the last with the keys %v, want a second with %s",
			len(copies), envelopeOf(t, copies[len(copies)-1]).MentionDedupeKeys, want)
	}
}

func TestCopiesThatTheRoleServiceKeepsAgainStayInOrder(t *testing.T) {
	t.Parallel()
	stored := rolesend.Answer{Outcome: rolesend.Stored}
	for _, row := range []struct {
		name        string
		first       rolesend.Answer
		then, later []int
	}{
		{"the first is too large", rolesend.Answer{Outcome: rolesend.Refused, Reason: rolesend.TooLarge}, []int{0, 0, 1, 2}, nil},
		{"the first is not taken", rolesend.Answer{Outcome: rolesend.Unavailable}, []int{0}, []int{0, 1, 2}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newServedRig(t, true)
			rig.told.tell(stored)
			var written []int64
			for range 3 {
				written = append(written, rig.event(t).ID)
			}
			rig.pass(t)
			lane := keptLane(t, rig.client, rig.route)
			if len(lane) != len(written) {
				t.Fatalf("the role's kept lane holds %d copies, want %d", len(lane), len(written))
			}
			for _, kept := range lane {
				expire(t, rig.client, rig.route, kept)
			}
			for _, pass := range []struct {
				next []rolesend.Answer
				want []int
			}{{[]rolesend.Answer{row.first}, row.then}, {nil, row.later}} {
				rig.told.tell(stored, pass.next...)
				rig.exec(t, `update outbox_role_copy_expiries set next_attempt_at = now() where settled_at is null and next_attempt_at is not null`)
				rig.outbox.passKeptExpiries(t.Context(), unfenced{})
				var asked, want []string
				for _, request := range rig.told.requests() {
					asked = append(asked, request.Envelope.SourceEventID)
				}
				for _, index := range pass.want {
					want = append(want, fmt.Sprint(written[index]))
				}
				if !slices.Equal(asked, want) {
					t.Fatalf("the pass asked for the events %v, want %v of %v", asked, want, written)
				}
			}
			for _, event := range written[1:] {
				if rows := expiryRows(t, rig.database, event, rig.route); len(rows) != 1 || !rows[0].settled || rows[0].failures != 0 {
					t.Errorf("event %d's expiries are %+v, want one that was kept again with no attempt counted for its wait", event, rows)
				}
			}
		})
	}
}

func TestTheRoleIsHeldByWhomTheRoleServiceNames(t *testing.T) {
	t.Parallel()
	rig := newServedRig(t, true)
	const read, named = "s-read", "s-named"
	rig.claim(t, rig.route, read, roleresolution.SessionEntry{SelfSubscribed: true})
	for _, row := range []struct {
		name   string
		answer rolesend.Answer
		want   string
	}{
		{"delivered to a session that it names", rolesend.Answer{Outcome: rolesend.Delivered, Holder: named}, named},
		{"delivered, with no name", rolesend.Answer{Outcome: rolesend.Delivered}, read},
		{"stored", rolesend.Answer{Outcome: rolesend.Stored}, read},
	} {
		event := rig.event(t)
		rig.told.tell(row.answer)
		rig.pass(t)
		if publishedAt(t, rig.database, event.ID) == nil {
			t.Fatalf("%s: event %d is still owed", row.name, event.ID)
		}
		if holder := currentHolder(t, rig.database, rig.route); holder != row.want {
			t.Errorf("%s: the role is held by %q, want %q", row.name, holder, row.want)
		}
	}
}

func TestASendPastTheHoldsDeadlineCountsAsNoTry(t *testing.T) {
	t.Parallel()
	rig := newRigSending(t, func(rig *servedRig) rolesend.Sender { return rig.told })
	rig.told.tell(rolesend.Answer{Outcome: rolesend.NotSent})
	post := rig.comment(t)
	event := rig.event(t)
	if end := rig.outbox.scan(t.Context(), unfenced{}); !end.fenced {
		t.Errorf("the scan ended %+v, want it fenced", end)
	}
	if attempts, failure, _ := eventState(t, rig.database, event.ID); attempts != 0 || failure != nil || publishedAt(t, rig.database, event.ID) != nil {
		t.Errorf("the event counts %d attempts with the failure %v, want it owed as before", attempts, publishFailure(failure))
	}
	requireNoTry(t, rig.database, event.ID, rig.route)
	if intent := intentsOfPost(t, rig.database, post.id)[0]; intent.State != model.IntentPending || intent.AttemptCount != 0 || intent.LastError != nil || intent.FirstTriedAt != nil {
		t.Errorf("the comment's intent reads %+v, want it pending with no first try or retry counted", intent)
	}
	sentComment := false
	for _, request := range rig.told.requests() {
		if request.Deadline == nil {
			t.Errorf("the request %s has no deadline", request.PublicationID)
			continue
		}
		if request.Envelope.SourceEventID == "dispatch-post:comment:"+post.id {
			sentComment = true
			if left := time.Until(request.Deadline()); left <= 0 || left > model.IntentMaxRetryAge {
				t.Errorf("the comment's send has %s left, want its first-day limit", left)
			}
		} else {
			if !request.Deadline().Equal(openDeadline) {
				t.Errorf("the event's request %s has the wrong deadline, want the hold's", request.PublicationID)
			}
		}
	}
	if !sentComment {
		t.Error("the role service saw no request for the comment")
	}
	eventRig := newRigSending(t, func(rig *servedRig) rolesend.Sender { return rig.told })
	eventRig.told.tell(rolesend.Answer{Outcome: rolesend.NotSent})
	onlyEvent := eventRig.event(t)
	if end := eventRig.outbox.scan(t.Context(), unfenced{}); !end.fenced {
		t.Errorf("the event-only scan ended %+v, want it fenced", end)
	}
	requests := eventRig.told.requests()
	if len(requests) != 1 {
		t.Fatalf("the event-only scan made %d requests, want one", len(requests))
	}
	if request := requests[0]; request.Envelope.SourceEventID != fmt.Sprint(onlyEvent.ID) ||
		request.Deadline == nil || !request.Deadline().Equal(openDeadline) {
		t.Errorf("the event's request %+v does not keep the hold's deadline", request)
	}
	if attempts, failure, _ := eventState(t, eventRig.database, onlyEvent.ID); attempts != 0 || failure != nil ||
		publishedAt(t, eventRig.database, onlyEvent.ID) != nil {
		t.Errorf("the event-only scan counts %d attempts with the failure %v, want it owed as before", attempts, publishFailure(failure))
	}
}

func TestABatchIsRecordedWhenTheEndsOfItsCopiesUseUpTheirTime(t *testing.T) {
	t.Parallel()
	rig := newServedRig(t, true, func(deps *Deps) { setSendEndsTime(t, deps, 500*time.Millisecond) })
	refusedCopy := rig.event(t)
	rig.told.tell(rolesend.Answer{Outcome: rolesend.Refused, Reason: "key_taken"})
	holder, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() { _ = holder.Rollback(context.Background()) })
	t.Cleanup(release)
	if err := store.LockOwner(t.Context(), holder, store.IssueOwner(relayIssue)); err != nil {
		t.Fatal(err)
	}
	rig.pass(t)
	var tries int
	if err := rig.database.Pool.QueryRow(t.Context(), `select attempt_count from event_delivery where id = $1`, refusedCopy.ID).Scan(&tries); err != nil || tries != 1 {
		t.Errorf("the event counts %d tries, %v; want one: its batch was not recorded, since the end of its refused copy waited for the busy issue %s", tries, err, relayIssue)
	}
	release()
	setSendEndsTime(t, &rig.outbox.deps, 0)
	rig.told.tell(rolesend.Answer{Outcome: rolesend.Refused, Reason: "key_taken"})
	rig.pass(t)
	rig.requireEventTold(t, refusedCopy, rig.now(), notDelivered, "(`key_taken`)", sendAgain)
}

func TestAnUnsentPostsWindowIsNotAWaitForTheRoleService(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	var sends atomic.Int32
	sender := sendsRoles(func(rolesend.Request) rolesend.Answer {
		sends.Add(1)
		fake.Advance(2 * time.Hour)
		return rolesend.Answer{Outcome: rolesend.NotSent}
	})
	rig := newRelayRig(t, newStandInListener(t, nil, nil), func(input *api.DepsInput) {
		input.Clock, input.RoleSender = fake, sender
	})
	post := rig.mention(t, "For the role.", nil, "role:reviewer")
	intent := intentsOfPost(t, rig.database, post)[0]
	fake.Set(intent.CreatedAt.Add(23 * time.Hour))
	registry := metrics.New()
	logged := &storetest.LockedLog{}
	deps := rig.deps(t)
	deps.RoleSender = sender
	deps.Logger = slog.New(slog.NewTextHandler(logged, nil))
	deps.PublishFailures = registry.NewCounter("envoy_dispatch_outbox_publish_failures_total", "Destinations that were not reached")
	outbox := holding(t, deps)
	outbox.scan(t.Context(), unfenced{})
	if sends.Load() != 1 {
		t.Fatalf("the relay made %d sends, want one unsent try", sends.Load())
	}
	if counted := failureReasons(t, registry); !strings.Contains(counted, `{reason="send_window"} 1`) || strings.Contains(counted, `reason="role_service"`) {
		t.Errorf("the post's passed send window was counted\n%s\nwant send_window alone", counted)
	}
	if lines := logged.String(); !strings.Contains(lines, "dispatch outbox: event waits for its post's send window") || strings.Contains(lines, waitsAtInfo) {
		t.Errorf("the post's passed send window logged:\n%s\nwant its own wait, not a role-service wait", lines)
	}
	stored := intentsOfPost(t, rig.database, post)[0]
	if stored.State != model.IntentPending || stored.FirstTriedAt != nil || stored.AttemptCount != 0 || stored.LastError != nil {
		t.Errorf("the unsent post is %+v, want it pending with no first try or retry counted", stored)
	}
}

// TestAKeptPostThatItsHolderRefusedSaysSo holds that the attempt of a comment and of a message whose
// copy the role service kept, and that the role's holder then refused for good (the role service's
// notice of the copy's end names the final_reason recipient_refused), fails with the role service's
// words for that refusal, and that the comment about its end says that the session could not take
// it. The outbox's settle of an attempt that was queued before it read the notice, and the API's
// settle of an attempt whose send reports after the outbox read the notice, word it the same. An
// attempt that an earlier build queued through the role service records no keeper (deferred_by is
// null), and the role service's notice of its copy's end, the one writer of final_reason, words its
// failure in the role service's words all the same, for a refusal and for an expiry. The role
// service's notice of an expiry, and the listener's, keep their own words. With the notice's
// final_reason unread, a refused copy reads as the end of the role service's 72 hours, and the rows
// of the refusal fail.
func TestAKeptPostThatItsHolderRefusedSaysSo(t *testing.T) {
	t.Parallel()
	refused := func(role string) string {
		return "The role service deferred the message, and the session that was the holder of role:" + role +
			" could not take it (`recipient_refused`)."
	}
	const couldNotTake = "the session that held the role could not take it (`recipient_refused`)"

	t.Run("the notice read after the attempt was queued", func(t *testing.T) {
		t.Parallel()
		rig := newServedRig(t, true)
		for _, write := range []func(*testing.T) sentPost{rig.comment, rig.message} {
			rig.told.tell(rolesend.Answer{Outcome: rolesend.Stored})
			post := write(t)
			rig.pass(t)
			copies := keptLane(t, rig.client, rig.mention)
			if len(copies) == 0 {
				t.Fatalf("the role's kept lane holds no copy of the %s", post.kind)
			}
			endAtTheRoleService(t, rig, copies[len(copies)-1], native.RoleEndedRecipientRefused)
			rig.outbox.passKeptExpiries(t.Context(), unfenced{})
			requireKeptAttemptEnded(t, rig, post, refused(rig.mention))
			rig.requirePostTold(t, post, notDelivered, couldNotTake, sendAgain)
		}
	})

	t.Run("the notice read before the attempt's send reports", func(t *testing.T) {
		t.Parallel()
		rig := newServedRig(t, true)
		rig.told.stores = nil
		for _, write := range []func(*testing.T) sentPost{rig.comment, rig.message} {
			rig.told.tell(rolesend.Answer{Outcome: rolesend.Unavailable})
			post := write(t)
			rig.pass(t)
			asked := rig.askedFor(post)
			if len(asked) != 1 {
				t.Fatalf("the %s was sent %d times, want once: %+v", post.kind, len(asked), asked)
			}
			kept := keepCopy(t, rig.roleRig, rig.mention, asked[0].Envelope)
			endAtTheRoleService(t, rig, kept, native.RoleEndedRecipientRefused)
			rig.outbox.passKeptExpiries(t.Context(), unfenced{})
			if state, failure := lastAttemptEnd(t, rig.database, post); state != model.DeliveryStatePending {
				t.Fatalf("before its send reports, the %s's attempt is %s with %q, want it pending", post.kind, state, failure)
			}
			rig.told.tell(rolesend.Answer{Outcome: rolesend.Stored, EventID: asked[0].Envelope.EventID})
			rig.pass(t)
			requireKeptAttemptEnded(t, rig, post, refused(rig.mention))
			rig.requirePostTold(t, post, notDelivered, couldNotTake, sendAgain)
		}
	})

	t.Run("the notice of an attempt that an earlier build queued, which records no keeper", func(t *testing.T) {
		t.Parallel()
		rig := newServedRig(t, true)
		expired := "The role service deferred the message for 72 hours, and no live session was the holder of role:" + rig.mention + " in that time."
		for _, end := range []struct {
			reason, want, told string
		}{
			{native.RoleEndedRecipientRefused, refused(rig.mention), couldNotTake},
			{native.RoleEndedExpired, expired, "(`expired`)"},
		} {
			for _, write := range []func(*testing.T) sentPost{rig.comment, rig.message} {
				rig.told.tell(rolesend.Answer{Outcome: rolesend.Stored})
				post := write(t)
				rig.pass(t)
				copies := keptLane(t, rig.client, rig.mention)
				if len(copies) == 0 {
					t.Fatalf("the role's kept lane holds no copy of the %s", post.kind)
				}
				var forgot int64
				if err := rig.database.Pool.QueryRow(t.Context(), `with forgot as (update comment_deliveries set deferred_by = null
					where comment_id = $1::uuid and deferred_by = $2 returning 1) select count(*) from forgot`,
					post.id, model.DeferredByRoleService).Scan(&forgot); err != nil || forgot != 1 {
					t.Fatalf("control: take the keeper off the %s's attempt as an earlier build wrote it: %d rows, %v; want its one attempt that the role service deferred", post.kind, forgot, err)
				}
				endAtTheRoleService(t, rig, copies[len(copies)-1], end.reason)
				rig.outbox.passKeptExpiries(t.Context(), unfenced{})
				requireKeptAttemptEnded(t, rig, post, end.want)
				rig.requirePostTold(t, post, notDelivered, end.told, sendAgain)
			}
		}
	})

	t.Run("an expiry that the role service's notice names", func(t *testing.T) {
		t.Parallel()
		rig := newServedRig(t, true)
		want := "The role service deferred the message for 72 hours, and no live session was the holder of role:" + rig.mention + " in that time."
		for _, write := range []func(*testing.T) sentPost{rig.comment, rig.message} {
			rig.told.tell(rolesend.Answer{Outcome: rolesend.Stored})
			post := write(t)
			rig.pass(t)
			copies := keptLane(t, rig.client, rig.mention)
			if len(copies) == 0 {
				t.Fatalf("the role's kept lane holds no copy of the %s", post.kind)
			}
			endAtTheRoleService(t, rig, copies[len(copies)-1], native.RoleEndedExpired)
			rig.outbox.passKeptExpiries(t.Context(), unfenced{})
			requireKeptAttemptEnded(t, rig, post, want)
			rig.requirePostTold(t, post, notDelivered, "(`expired`)", sendAgain)
		}
	})

	t.Run("an expiry that the listener's notice names", func(t *testing.T) {
		t.Parallel()
		for _, kind := range keptDeliveryKinds {
			role := "kept-delivery-listener-" + kind.post
			rig := newRoleRig(t)
			seedIssue(t, rig.database, "T-1", nil)
			post := seedRolePost(t, rig.database, kind.post, role)
			kept := keepDelivery(t, rig, role, post)
			carried := roleAttempt{
				attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, kept).EventID,
				state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
			}
			seedRoleAttempts(t, rig.database, post, role, carried)
			outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
			notice := expiryNoticeOf(t, role, kept)
			notice.Cause = listenerwire.KeptExpiryCauseExpired
			if err := rig.client.PublishKeptCopyExpiry(t.Context(), notice); err != nil {
				t.Fatalf("store the listener's expiry notice: %v", err)
			}
			passExpiries(t, outbox)
			if got, want := roleAttempts(t, rig.database, post), []roleAttempt{expiredAttempt(carried, role)}; !slices.Equal(got, want) {
				t.Errorf("the %s's attempt whose copy the listener kept is %+v, want %+v", kind.post, got, want)
			}
		}
	})
}

func endAtTheRoleService(t *testing.T, rig *servedRig, kept envoybustest.StoredMessage, reason string) {
	t.Helper()
	notice, err := json.Marshal(struct {
		envoybustest.KeptCopyExpiry
		FinalReason string `json:"final_reason"`
	}{expiryNoticeOf(t, rig.mention, kept), reason})
	if err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("role-service-end-%d", kept.Sequence)
	if _, err := rig.client.JS().Publish(envoybustest.KeptExpiredSubject(rig.mention), notice, natsgo.MsgId(id)); err != nil {
		t.Fatalf("store the role service's notice of the end of the copy %d: %v", kept.Sequence, err)
	}
}

func requireKeptAttemptEnded(t *testing.T, rig *servedRig, post sentPost, want string) {
	t.Helper()
	if state, failure := lastAttemptEnd(t, rig.database, post); state != model.DeliveryStateFailed || failure != want {
		t.Errorf("the %s's attempt whose copy the role service kept ended %s with %q, want failed with %q", post.kind, state, failure, want)
	}
}

func lastAttemptEnd(t *testing.T, database *store.Store, post sentPost) (state, failure string) {
	t.Helper()
	read := `select state, coalesce(error, '') from comment_deliveries where comment_id = $1 order by attempt desc limit 1`
	if err := database.Pool.QueryRow(t.Context(), read, post.id).Scan(&state, &failure); err != nil {
		t.Fatalf("read the last attempt of the %s %s: %v", post.kind, post.id, err)
	}
	return state, failure
}

func TestTheEndOfACopyTheRoleServiceKeptRecordsItsKeepTime(t *testing.T) {
	for _, tc := range []struct {
		name    string
		service bool
		want    time.Duration
	}{
		{"the listener kept the copy", false, time.Hour},
		{"the role service kept the copy", true, model.RoleServiceKeepFor},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newServedRig(t, true)
			rig.told.tell(rolesend.Answer{Outcome: rolesend.Stored})
			post := rig.comment(t)
			rig.pass(t)
			copies := keptLane(t, rig.client, rig.mention)
			if len(copies) != 1 {
				t.Fatalf("kept %d copies, want one", len(copies))
			}
			if tc.service {
				endAtTheRoleService(t, rig, copies[0], native.RoleEndedExpired)
			} else {
				expire(t, rig.client, rig.mention, copies[0])
			}
			rig.outbox.passKeptExpiries(t.Context(), unfenced{})
			var cause, keepFor string
			if err := rig.database.Pool.QueryRow(t.Context(), `select cause, keep_for from kept_delivery_expiries where post_id = $1`, post.id).Scan(&cause, &keepFor); err != nil {
				t.Fatalf("read the recorded end of the copy: %v", err)
			}
			if cause != listenerwire.KeptExpiryCauseExpired || keepFor != tc.want.String() {
				t.Fatalf("the recorded end of the copy holds cause %q and keep time %q, want %q and %q", cause, keepFor, listenerwire.KeptExpiryCauseExpired, tc.want.String())
			}
		})
	}
}
