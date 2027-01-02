package outbox

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/roleresolution"
)

var leasedSequence atomic.Uint64

func finalNoticeOf(t *testing.T, request rolesend.Request, reason string) envoybustest.KeptCopyExpiry {
	t.Helper()
	claim, err := contracts.RoleClaimOf(request.Role)
	if err != nil {
		t.Errorf("name the role of the notice: %v", err)
	}
	now := time.Now()
	return envoybustest.KeptCopyExpiry{
		EventID: request.Envelope.EventID, SourceEventID: request.Envelope.SourceEventID, Role: claim.Key, Attempt: 1,
		DedupeKey: request.Envelope.DedupeKey, Sequence: 1<<40 + leasedSequence.Add(1),
		KeptAt: now.UnixMilli(), DroppedAt: now.UnixMilli(), FinalReason: reason,
	}
}

func (rig *servedRig) notify(t *testing.T, notice envoybustest.KeptCopyExpiry) {
	t.Helper()
	if err := rig.client.PublishKeptCopyExpiry(context.Background(), notice); err != nil {
		t.Errorf("store the notice of role %s's message: %v", notice.Role, err)
	}
	rig.outbox.passKeptExpiries(context.Background(), unfenced{})
}

func (rig *servedRig) requireNoMoreTold(t *testing.T, when string) {
	t.Helper()
	if comments := undeliveredComments(t, rig.database); len(comments) != rig.comments {
		t.Errorf("%s left %d undelivered comments, want the %d before it: %+v", when, len(comments), rig.comments, comments)
	}
}

func (rig *servedRig) requireAttempt(t *testing.T, post sentPost, state string) {
	t.Helper()
	var got string
	if err := rig.database.Pool.QueryRow(t.Context(),
		`select state from comment_deliveries where comment_id = $1 order by attempt desc limit 1`, post.id).Scan(&got); err != nil {
		t.Fatalf("read the attempt of the %s: %v", post.kind, err)
	}
	if got != state {
		t.Errorf("the %s's attempt is %s, want %s", post.kind, got, state)
	}
}

func finalEnds(notTaken string) map[string][]string {
	return map[string][]string{
		"expired":           {noReadSeen, "(`expired`)", lookFirst},
		"recipient_refused": {notDelivered, "(`recipient_refused`)", notTaken},
		"a_later_word":      {mayBeThere, inTheServersLog, lookFirst},
	}
}

func TestAFinalNoticeEndsACopyOfTheService(t *testing.T) {
	t.Parallel()
	const holder = "ses_final_holder"
	answers := map[string]rolesend.Answer{
		"stored for nobody":   {Outcome: rolesend.Stored},
		"delivered to a live": {Outcome: rolesend.Delivered, Holder: holder, HolderEpoch: 3},
	}
	newRig := func(t *testing.T) *servedRig {
		t.Helper()
		rig := newServedRig(t, true)
		rig.told.stores = nil
		return rig
	}

	ofEvent, ofPost := finalEnds(tellHolder), finalEnds(sendAgain)
	for reason := range ofPost {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			rig := newRig(t)
			for name, answer := range answers {
				t.Run("an event "+name+" holder", func(t *testing.T) {
					rig.told.tell(answer)
					event := rig.event(t)
					rig.pass(t)
					notice := finalNoticeOf(t, rig.asked(fmt.Sprint(event.ID))[0], reason)
					rig.notify(t, notice)
					rig.requireEventTold(t, event, rig.now(), ofEvent[reason]...)
					notice.Sequence = 1<<40 + leasedSequence.Add(1)
					rig.notify(t, notice)
					rig.requireNoMoreTold(t, "the notice again")
				})
				for _, write := range []func(*testing.T) sentPost{rig.comment, rig.message} {
					rig.told.tell(answer)
					post := write(t)
					t.Run("a "+post.kind+" "+name+" holder", func(t *testing.T) {
						rig.pass(t)
						notice := finalNoticeOf(t, rig.askedFor(post)[0], reason)
						rig.notify(t, notice)
						rig.requireAttempt(t, post, model.DeliveryStateFailed)
						rig.requirePostToldWithoutSession(t, post, holder, ofPost[reason]...)
						notice.Sequence = 1<<40 + leasedSequence.Add(1)
						rig.notify(t, notice)
						rig.requireNoMoreTold(t, "the notice again")
					})
				}
			}
		})
	}

	t.Run("the notice comes before the relay settles", func(t *testing.T) {
		t.Parallel()
		for name, answer := range answers {
			t.Run(name+" holder", func(t *testing.T) {
				t.Parallel()
				rig := newRigSending(t, func(rig *servedRig) rolesend.Sender {
					return sendsRoles(func(request rolesend.Request) rolesend.Answer {
						rig.notify(t, finalNoticeOf(t, request, "expired"))
						told := answer
						told.EventID = request.Envelope.EventID
						return told
					})
				})
				for _, write := range []func(*testing.T) sentPost{rig.comment, rig.message} {
					post := write(t)
					rig.pass(t)
					rig.requireAttempt(t, post, model.DeliveryStateFailed)
					rig.requirePostTold(t, post, ofPost["expired"]...)
				}
			})
		}
	})

	t.Run("a post with a reply", func(t *testing.T) {
		t.Parallel()
		rig := newRig(t)
		for _, write := range []func(*testing.T) sentPost{rig.comment, rig.message} {
			rig.told.tell(answers["delivered to a live"])
			post := write(t)
			rig.pass(t)
			answer := createdID(t, "the reply", rig.reply(t, post, holder))
			rig.notify(t, finalNoticeOf(t, rig.askedFor(post)[0], "expired"))
			rig.requireAttempt(t, post, model.DeliveryStateSent)
			rig.requireNoMoreTold(t, "the notice about the "+post.kind+" that "+answer+" answers")
		}
	})

	t.Run("an event that waited 26 hours", func(t *testing.T) {
		t.Parallel()
		rig := newRig(t)
		event := rig.event(t)
		first := rig.now()
		rig.told.tell(rolesend.Answer{Outcome: rolesend.Unavailable})
		rig.pass(t)
		rig.age(t, 26*time.Hour)
		rig.told.tell(answers["stored for nobody"])
		rig.pass(t)
		notice := finalNoticeOf(t, rig.asked(fmt.Sprint(event.ID))[0], "expired")
		rig.age(t, 72*time.Hour)
		deleteUnlistedRecipients(t, rig.database)
		rig.notify(t, notice)
		rig.requireEventTold(t, event, first, ofEvent["expired"]...)
	})

	t.Run("an event with no recipient's row", func(t *testing.T) {
		t.Parallel()
		rig := newRig(t)
		rig.told.tell(answers["stored for nobody"])
		event := rig.event(t)
		rig.pass(t)
		rig.exec(t, `delete from event_recipients where event_id = $1`, event.ID)
		rig.notify(t, finalNoticeOf(t, rig.asked(fmt.Sprint(event.ID))[0], "expired"))
		rig.requireEventTold(t, event, time.Time{}, ofEvent["expired"]...)
	})

	t.Run("a feed event", func(t *testing.T) {
		t.Parallel()
		rig := newRig(t)
		rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{SelfSubscribed: true})
		rig.told.tell(answers["stored for nobody"])
		feed := appendFeedCopy(t, rig.roleRig, model.Actor{Kind: "user", ID: "alice"})
		rig.pass(t)
		asked := rig.told.requests()
		rig.notify(t, finalNoticeOf(t, asked[0], "expired"))
		rig.pass(t)
		rig.outbox.passKeptExpiries(t.Context(), unfenced{})
		if again := len(rig.told.requests()) - len(asked); again != 0 {
			t.Errorf("the feed event was sent %d times more after its end, want none", again)
		}
		if rows := expiryRows(t, rig.database, feed.ID, feedRole); len(rows) != 1 || !rows[0].settled || *rows[0].outcome != expiryUndelivered {
			t.Errorf("the feed event's ends are %+v, want one that is settled undelivered", rows)
		}
	})

	t.Run("a takeover's copy that was kept again", func(t *testing.T) {
		t.Parallel()
		rig := newRig(t)
		rig.told.tell(answers["stored for nobody"])
		event := rig.event(t)
		rig.pass(t)
		taken := rig.asked(fmt.Sprint(event.ID))[0].Envelope
		taken.DedupeKey = envoybustest.TakenFrameDedupeKey(taken.DedupeKey, "dispatch", 7)
		if err := rig.client.PublishStoredAs(t.Context(), envoybustest.KeptRoleSubject(rig.route), taken, "takeover-of-"+taken.DedupeKey); err != nil {
			t.Fatalf("store the takeover's copy: %v", err)
		}
		expire(t, rig.client, rig.route, keptLane(t, rig.client, rig.route)[0])
		rig.outbox.passKeptExpiries(t.Context(), unfenced{})
		asked := rig.asked(fmt.Sprint(event.ID))
		if len(asked) != 2 || asked[1].Envelope.DedupeKey != taken.DedupeKey {
			t.Fatalf("the event was asked for as %+v, want its own copy and the takeover's, kept again", asked)
		}
		rig.notify(t, finalNoticeOf(t, asked[1], "expired"))
		rig.requireEventTold(t, event, rig.now(), ofEvent["expired"]...)
	})

	t.Run("a notice of no copy of Dispatch's", func(t *testing.T) {
		t.Parallel()
		rig := newRig(t)
		rig.told.tell(answers["stored for nobody"])
		event, post := rig.event(t), rig.comment(t)
		rig.pass(t)
		sent := rig.asked(fmt.Sprint(event.ID))[0]
		for what, change := range map[string]func(*envoybustest.KeptCopyExpiry){
			"another role":       func(notice *envoybustest.KeptCopyExpiry) { notice.Role = "another-role" },
			"another dedupe key": func(notice *envoybustest.KeptCopyExpiry) { notice.DedupeKey += "0" },
			"another envelope of the comment": func(notice *envoybustest.KeptCopyExpiry) {
				*notice = finalNoticeOf(t, rig.askedFor(post)[0], "expired")
				notice.EventID = "another-envelope"
			},
		} {
			notice := finalNoticeOf(t, sent, "expired")
			change(&notice)
			rig.notify(t, notice)
			rig.requireNoMoreTold(t, "a notice of "+what)
		}
		if rows := expiryRows(t, rig.database, event.ID, rig.route); len(rows) != 0 {
			t.Errorf("the event's ends are %+v, want none", rows)
		}
		rig.requireAttempt(t, post, model.DeliveryStateQueued)
	})

	t.Run("a notice after the answer ended", func(t *testing.T) {
		t.Parallel()
		rig := newRig(t)
		ended := rolesend.Answer{Outcome: rolesend.EndedByEnvoy, Reason: "expired"}
		for _, write := range []func(*testing.T) sentPost{rig.comment, rig.message} {
			rig.told.tell(ended)
			post := write(t)
			rig.pass(t)
			rig.requirePostTold(t, post, ofPost["expired"]...)
			rig.notify(t, finalNoticeOf(t, rig.askedFor(post)[0], "expired"))
			rig.requireNoMoreTold(t, "the notice after the "+post.kind+"'s answer")
		}
		rig.told.tell(ended)
		event := rig.event(t)
		rig.pass(t)
		rig.requireEventTold(t, event, rig.now(), ofEvent["expired"]...)
		rig.notify(t, finalNoticeOf(t, rig.asked(fmt.Sprint(event.ID))[0], "expired"))
		rig.requireNoMoreTold(t, "the notice after the event's answer")
	})
}

func deleteUnlistedRecipients(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := store.DeleteUnlistedRecipients(t.Context(), database.Pool, time.Now().Add(-contracts.IdempotencyKeyTTL-time.Hour), func() bool { return false }); err != nil {
		t.Fatalf("run the deletion pass: %v", err)
	}
}

func (rig *servedRig) reply(t *testing.T, post sentPost, session string) *httptest.ResponseRecorder {
	t.Helper()
	return rig.answerAs(t, session, "/api/v2/"+post.kind+"s/"+post.id+"/replies", `"body":"Done."`)
}

func (rig *servedRig) answerAs(t *testing.T, session, path, answer string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"actor":{"kind":"session","id":"`+session+`"},"attempt":1,`+answer+`}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, request)
	return response
}
