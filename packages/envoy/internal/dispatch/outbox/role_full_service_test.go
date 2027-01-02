package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/envoybus/roleservicetest"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/roleresolution"
)

const heldFor = 72*time.Hour + time.Minute

type realRoles struct {
	to    rolesend.Sender
	told  *toldRoles
	loses atomic.Bool
}

func (r *realRoles) Send(ctx context.Context, request rolesend.Request) rolesend.Answer {
	r.told.mu.Lock()
	r.told.asked = append(r.told.asked, request)
	r.told.mu.Unlock()
	answer := r.to.Send(ctx, request)
	if r.loses.Load() {
		return rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored}
	}
	return answer
}

type fullRig struct {
	*servedRig
	service *roleservicetest.Service
	sends   *realRoles
}

func newFullRig(t *testing.T) *fullRig {
	t.Helper()
	full := &fullRig{sends: &realRoles{}}
	full.servedRig = newRigSending(t, func(rig *servedRig) rolesend.Sender {
		full.service = roleservicetest.Start(t, roleservicetest.At(rig.url), roleservicetest.ByService)
		caller, client := connectToRoleService(t, rig.url)
		quiet := slog.New(slog.DiscardHandler)
		rig.held.service = client
		full.sends.to, full.sends.told = dispatchenvoy.NewRoleSender(caller, client, clock.Real(), quiet), rig.told
		return full.sends
	})
	return full
}

func (rig *fullRig) session(t *testing.T, id string) *roleservicetest.Session {
	t.Helper()
	return roleservicetest.NewSession(t, roleservicetest.At(rig.url), id, "process-of-"+id, "TT")
}

func (rig *servedRig) readNotices(t *testing.T) {
	t.Helper()
	rig.outbox.passKeptExpiries(t.Context(), unfenced{})
}

func (rig *fullRig) repeatNotice(t *testing.T, role string) {
	t.Helper()
	notices := storedOn(t, rig.client, envoybustest.KeptExpiredSubject(role))
	if len(notices) == 0 {
		t.Fatalf("the role service stored no notice of a message for %s", role)
	}
	last := notices[len(notices)-1]
	if _, err := rig.client.JS().Publish(last.Subject, last.Data, natsgo.MsgId(last.MsgID+"-again")); err != nil {
		t.Fatalf("store the notice again: %v", err)
	}
	rig.readNotices(t)
}

func TestARoleMessageEndsOnceUnderTheFullService(t *testing.T) {
	t.Parallel()
	ends := map[string]func(t *testing.T, rig *fullRig, role string){
		"expired": func(t *testing.T, rig *fullRig, _ string) { rig.service.Pass(t, heldFor) },
		"recipient_refused": func(t *testing.T, rig *fullRig, role string) {
			holder := rig.session(t, "ses_refuses")
			holder.Take(t, role)
			holder.Refuse(t, role)
		},
	}
	type message struct {
		role string
		told func(t *testing.T, reason string)
	}
	ofEvent, ofPost := finalEnds(tellHolder), finalEnds(sendAgain)
	writes := map[string]func(t *testing.T, rig *fullRig) message{
		"an event": func(t *testing.T, rig *fullRig) message {
			event, first := rig.event(t), rig.now()
			return message{rig.route, func(t *testing.T, reason string) { rig.requireEventTold(t, event, first, ofEvent[reason]...) }}
		},
		"a comment": func(t *testing.T, rig *fullRig) message {
			post := rig.comment(t)
			return message{rig.mention, func(t *testing.T, reason string) { rig.requirePostTold(t, post, ofPost[reason]...) }}
		},
		"a message": func(t *testing.T, rig *fullRig) message {
			post := rig.message(t)
			return message{rig.mention, func(t *testing.T, reason string) { rig.requirePostTold(t, post, ofPost[reason]...) }}
		},
	}

	for reason, end := range ends {
		for what, write := range writes {
			t.Run(what+" stored for nobody ends as "+reason, func(t *testing.T) {
				t.Parallel()
				rig := newFullRig(t)
				sent := write(t, rig)
				rig.pass(t)
				end(t, rig, sent.role)
				rig.readNotices(t)
				sent.told(t, reason)
				rig.repeatNotice(t, sent.role)
				rig.requireNoMoreTold(t, "the same notice again")
			})
			for _, noticeFirst := range []bool{true, false} {
				order := "before"
				if !noticeFirst {
					order = "after"
				}
				t.Run(what+" whose answer is lost ends as "+reason+", with the notice "+order+" the next try", func(t *testing.T) {
					t.Parallel()
					rig := newFullRig(t)
					sent := write(t, rig)
					rig.sends.loses.Store(true)
					rig.pass(t)
					rig.sends.loses.Store(false)
					end(t, rig, sent.role)
					if noticeFirst {
						rig.readNotices(t)
						rig.requireNoMoreTold(t, "the notice of a message whose answer was lost")
					}
					rig.pass(t)
					sent.told(t, reason)
					rig.readNotices(t)
					rig.requireNoMoreTold(t, "the notice after the next try")
				})
			}
		}
	}

	t.Run("an earlier event of the issue expires before a session claims the role", func(t *testing.T) {
		t.Parallel()
		const between = 5 * time.Hour
		rig := newFullRig(t)
		earlier, first := rig.event(t), rig.now()
		rig.pass(t)
		rig.service.Pass(t, between)
		later := rig.event(t)
		rig.pass(t)
		rig.service.Pass(t, heldFor-between)
		rig.readNotices(t)
		rig.pass(t)

		holder := rig.session(t, "ses_claims_late")
		holder.Take(t, rig.route)
		var read []string
		for _, waiting := range holder.Waiting(t, rig.route) {
			var item contracts.Envelope
			if err := json.Unmarshal([]byte(waiting.Body), &item); err != nil {
				t.Fatalf("read the message %s: %v", waiting.Copy, err)
			}
			read = append(read, item.SourceEventID)
		}
		if want := []string{fmt.Sprint(later.ID)}; !slices.Equal(read, want) {
			t.Errorf("the session reads the events %v, want the later one alone, %v", read, want)
		}
		if asked := rig.asked(fmt.Sprint(earlier.ID)); len(asked) != 1 {
			t.Errorf("the earlier event was sent %d times, want once", len(asked))
		}
		rig.requireEventTold(t, earlier, first, ofEvent["expired"]...)
	})

	t.Run("a notice without a last word", func(t *testing.T) {
		t.Parallel()
		rig := newContractRig(t)
		event, first := rig.event(t), rig.now()
		rig.told.tell(rolesend.Answer{Outcome: rolesend.Stored})
		rig.pass(t)
		expireCopy(t, rig.roleRig, rig.outbox, unfenced{}, rig.route, event.ID)
		if asked := rig.asked(fmt.Sprint(event.ID)); len(asked) != 1 {
			t.Errorf("the event was sent %d times, want once", len(asked))
		}
		rig.requireEventTold(t, event, first, notDelivered, keptForItsHour, tellHolder)
	})

	t.Run("the notice of a first copy comes after a holder had a later one", func(t *testing.T) {
		t.Parallel()
		var loses atomic.Bool
		rig := newRigSending(t, func(rig *servedRig) rolesend.Sender {
			return sendsRoles(func(request rolesend.Request) rolesend.Answer {
				answer := rig.told.Send(t.Context(), request)
				if loses.Load() {
					return rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored}
				}
				return answer
			})
		})
		event, tried := rig.event(t), rig.now()
		rig.told.tell(rolesend.Answer{Outcome: rolesend.Delivered, Holder: "ses_later_holder"}, rolesend.Answer{Outcome: rolesend.Stored})
		loses.Store(true)
		rig.pass(t)
		loses.Store(false)
		first := newestCopyOf(t, rig.roleRig, rig.route, event.ID)
		rig.pass(t)
		if publishedAt(t, rig.database, event.ID) == nil {
			t.Fatal("the event is still owed after its second try reached the holder")
		}
		expire(t, rig.client, rig.route, first)
		rig.readNotices(t)
		if asked := rig.asked(fmt.Sprint(event.ID)); len(asked) != 2 {
			t.Errorf("the event was sent %d times, want no send after the one that reached the holder", len(asked))
		}
		rig.requireEventTold(t, event, tried, mayBeThere, lookFirst)
	})

	t.Run("a refusal is repeated for its id", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var asked []rolesend.Request
		refused := map[string]rolesend.Answer{}
		var controllerRuns atomic.Bool
		rig := newRigSending(t, func(*servedRig) rolesend.Sender {
			return sendsRoles(func(request rolesend.Request) rolesend.Answer {
				mu.Lock()
				defer mu.Unlock()
				asked = append(asked, request)
				if before, known := refused[request.PublicationID]; known {
					return before
				}
				switch {
				case request.Role == feedRole && !controllerRuns.Load():
					refused[request.PublicationID] = rolesend.Answer{Outcome: rolesend.Refused, Reason: rolesend.SessionStopped}
				case request.Role != feedRole && !strings.Contains(request.Envelope.Payload, "payload_omitted"):
					refused[request.PublicationID] = rolesend.Answer{Outcome: rolesend.Refused, Reason: rolesend.TooLarge}
				default:
					return rolesend.Answer{Outcome: rolesend.Stored, EventID: request.Envelope.EventID}
				}
				return refused[request.PublicationID]
			})
		})
		event := rig.event(t)
		rig.pass(t)
		requireNumbers(t, "the event that is too large", asked, 1, 2)
		if publishedAt(t, rig.database, event.ID) == nil {
			t.Error("the event is still owed after its small copy was sent")
		}

		asked = nil
		rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{SelfSubscribed: true})
		feed := appendFeedCopy(t, rig.roleRig, model.Actor{Kind: "user", ID: "alice"})
		rig.pass(t)
		controllerRuns.Store(true)
		rig.pass(t)
		requireNumbers(t, "the feed event", asked, 1, 2)
		if publishedAt(t, rig.database, feed.ID) == nil {
			t.Error("the feed event is still owed once a controller runs")
		}

		for _, write := range []func(*testing.T) sentPost{rig.comment, rig.message} {
			asked = nil
			post := write(t)
			rig.pass(t)
			sent := slices.DeleteFunc(asked, func(request rolesend.Request) bool { return request.Role != rig.mention })
			requireNumbers(t, "the "+post.kind+" that is too large", sent, 1, 2)
			rig.requireAttempt(t, post, model.DeliveryStateQueued)
		}
		rig.requireNothingTold(t)
	})

	for _, write := range []string{"comment", "message"} {
		t.Run("a "+write+" that a session was sent", func(t *testing.T) {
			t.Parallel()
			const holder = "ses_reads"
			rig := newFullRig(t)
			rig.listener.answer(holder, answersStored)
			rig.session(t, holder).Take(t, rig.mention)
			post := map[string]func(*testing.T) sentPost{"comment": rig.comment, "message": rig.message}[write]
			unread, answered := post(t), post(t)
			rig.pass(t)
			for _, sent := range []sentPost{unread, answered} {
				rig.requireAttempt(t, sent, model.DeliveryStateSent)
			}
			createdID(t, "the reply", rig.reply(t, answered, holder))
			rig.service.Pass(t, heldFor)
			rig.readNotices(t)
			rig.requireAttempt(t, answered, model.DeliveryStateSent)
			rig.requireAttempt(t, unread, model.DeliveryStateFailed)
			rig.requirePostToldWithoutSession(t, unread, holder, ofPost["expired"]...)
		})
	}
}
