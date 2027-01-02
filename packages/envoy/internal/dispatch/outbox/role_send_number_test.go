package outbox

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/metrics"
	roleserver "github.com/sjawhar/envoy/internal/roleservice/server"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/roleresolution"
)

type toldEndpoint struct{ told *toldRoles }

func (e toldEndpoint) Send(ctx context.Context, _ roleserver.Caller, sent native.RoleSendRequest) (native.RoleSendAnswer, error) {
	request, err := toldRequest(sent)
	if err != nil {
		return native.RoleSendAnswer{}, err
	}
	told := e.told.Send(ctx, request)
	answer := native.RoleSendAnswer{PublicationID: sent.PublicationID, Outcome: string(told.Outcome), EventID: told.EventID, Reason: told.Reason}
	if told.Holder != "" {
		answer.Holder = &native.RoleSendHolder{Session: told.Holder, HolderEpoch: told.HolderEpoch}
	}
	if told.Outcome == rolesend.Unavailable {
		answer.RetryAfterMS = native.RoleUnavailableRetryMS
	}
	return answer, nil
}

func newContractRig(t *testing.T) *servedRig {
	t.Helper()
	return newRigSending(t, func(rig *servedRig) rolesend.Sender {
		quiet := slog.New(slog.DiscardHandler)
		endpoint, err := roleserver.Serve(testnats.Connect(t, rig.url), toldEndpoint{rig.told}, nil, roleserver.NewSends(metrics.New()), quiet)
		if err != nil {
			t.Fatalf("serve the role service's contract: %v", err)
		}
		t.Cleanup(func() { _ = endpoint.Stop(context.Background()) })
		caller, client := connectToRoleService(t, rig.url)
		return dispatchenvoy.NewRoleSender(caller, client, clock.Real(), quiet)
	})
}

func connectToRoleService(t *testing.T, url string) (dispatchenvoy.RoleCaller, *envoybus.RoleService) {
	t.Helper()
	caller, err := dispatchenvoy.NewRoleCaller(dispatchMachine)
	if err != nil {
		t.Fatal(err)
	}
	client, err := envoybus.ConnectRoleService(t.Name(), []string{url}, func(string) (string, bool) { return "", false }, caller.ReplyPrefix, caller.Subject)
	if err != nil {
		t.Fatalf("connect Dispatch to the role service: %v", err)
	}
	t.Cleanup(client.Close)
	if err := client.AwaitReplies(testwait.Context(t)); err != nil {
		t.Fatalf("wait until the answers can arrive: %v", err)
	}
	return caller, client
}

func requireNumbers(t *testing.T, what string, requests []rolesend.Request, want ...int) {
	t.Helper()
	var got []int
	for _, request := range requests {
		claim, err := contracts.RoleClaimOf(request.Role)
		if err != nil {
			t.Fatal(err)
		}
		if request.PublicationID == request.Envelope.DedupeKey {
			got = append(got, 1)
			continue
		}
		number := envoybustest.KeptCopyAttempt(request.PublicationID, request.Envelope.DedupeKey, claim.Key)
		if number < 2 {
			t.Fatalf("%s went out under %q, which is no id of the dedupe key %q", what, request.PublicationID, request.Envelope.DedupeKey)
		}
		got = append(got, number)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s went out under the numbers %v, want %v", what, got, want)
	}
}

func (rig *servedRig) losing(t *testing.T, writes string, do func()) {
	t.Helper()
	rig.exec(t, `create function lost_record() returns trigger language plpgsql as $$ begin raise exception 'the record is lost'; end $$`)
	rig.exec(t, `create trigger lost_record before `+writes+` for each row execute function lost_record()`)
	do()
	rig.exec(t, `drop function lost_record() cascade`)
}

func (rig *servedRig) retry(t *testing.T, post sentPost) {
	t.Helper()
	body := map[string]any{"delivery": "steer"}
	if post.kind == "comment" {
		body["target"] = "role:" + rig.mention
	}
	createdAttempt(t, "the Retry of the "+post.kind, dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/"+post.kind+"s/"+post.id+"/deliveries", body))
	rig.relayIntents(t)
}

func (rig *servedRig) relayIntents(t *testing.T) {
	t.Helper()
	for again := true; again; {
		var failed, fenced bool
		if again, failed, fenced, _ = rig.outbox.relayDueIntents(t.Context(), unfenced{}, false); fenced {
			t.Fatalf("the intent pass lost its hold (failed: %v)", failed)
		}
	}
}

func TestANewIdFollowsARefusalAlone(t *testing.T) {
	t.Parallel()
	stopped := rolesend.Answer{Outcome: rolesend.Refused, Reason: rolesend.SessionStopped}
	tooLarge := rolesend.Answer{Outcome: rolesend.Refused, Reason: rolesend.TooLarge}
	noAnswer := rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored}
	unavailable := rolesend.Answer{Outcome: rolesend.Unavailable}
	stored := rolesend.Answer{Outcome: rolesend.Stored}
	ended := rolesend.Answer{Outcome: rolesend.EndedByEnvoy, Reason: "expired"}
	newFeed := func(t *testing.T) (*servedRig, model.Event) {
		t.Helper()
		rig := newContractRig(t)
		rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{SelfSubscribed: true})
		return rig, appendFeedCopy(t, rig.roleRig, model.Actor{Kind: "user", ID: "alice"})
	}

	t.Run("a feed event", func(t *testing.T) {
		t.Parallel()
		rig, feed := newFeed(t)
		rig.told.tell(stored, stopped, noAnswer, unavailable, stopped)
		for range 4 {
			rig.pass(t)
		}
		rig.age(t, time.Minute)
		rig.pass(t)
		requireNumbers(t, "the feed event", rig.told.requests(), 1, 2, 2, 2, 3)
		if publishedAt(t, rig.database, feed.ID) == nil {
			t.Error("the feed event is still owed after it was stored")
		}
	})

	t.Run("ten passes within a minute", func(t *testing.T) {
		t.Parallel()
		rig, feed := newFeed(t)
		rig.told.tell(stopped)
		rig.pass(t)
		passes := func() {
			for range 10 {
				rig.exec(t, `update event_delivery_state set next_attempt_at = now() where id = $1 and published_at is null`, feed.ID)
				rig.outbox.scan(t.Context(), unfenced{})
			}
		}
		passes()
		requireNumbers(t, "the feed event", rig.told.requests(), 1, 2)
		if _, due := nextAttempt(t, rig.database, feed.ID); due == nil || time.Until(*due) < 30*time.Second || time.Until(*due) > time.Minute {
			t.Errorf("the feed event is due at %v, want the end of the minute", due)
		}
		rig.age(t, time.Minute)
		passes()
		requireNumbers(t, "the feed event a minute later", rig.told.requests(), 1, 2, 3)
	})

	t.Run("a crash between the answer and its record", func(t *testing.T) {
		t.Parallel()
		const refusal = "update of publication_number on event_recipients"
		rig, _ := newFeed(t)
		rig.told.tell(stopped)
		rig.losing(t, refusal, func() { rig.pass(t) })
		rig.pass(t)
		rig.pass(t)
		requireNumbers(t, "the feed event", rig.told.requests(), 1, 1, 2)

		rig = newContractRig(t)
		event := rig.event(t)
		rig.told.tell(stored, tooLarge, tooLarge)
		rig.losing(t, refusal, func() { rig.pass(t) })
		rig.pass(t)
		requireNumbers(t, "the event that is too large", rig.asked(fmt.Sprint(event.ID)), 1, 1, 2)
	})

	t.Run("an event that is too large", func(t *testing.T) {
		t.Parallel()
		rig := newContractRig(t)
		event := rig.event(t)
		asked := func() []rolesend.Request { return rig.asked(fmt.Sprint(event.ID)) }
		rig.told.tell(stored, tooLarge, noAnswer)
		rig.pass(t)
		rig.pass(t)
		requireNumbers(t, "the event", asked(), 1, 2, 2)
		expire(t, rig.client, rig.route, newestCopyOf(t, rig.roleRig, rig.route, event.ID))
		rig.outbox.passKeptExpiries(t.Context(), unfenced{})
		requireNumbers(t, "the event after its notice", asked(), 1, 2, 2)
		for index, request := range asked() {
			if leftOut := payloadLeftOut(t, request); leftOut != (index > 0) {
				t.Errorf("send %d of the event leaves its payload out: %t", index+1, leftOut)
			}
		}
		if rows := expiryRows(t, rig.database, event.ID, rig.route); len(rows) != 1 || rows[0].outcome == nil || *rows[0].outcome != expiryUndelivered {
			t.Errorf("the event's expiries are %+v, want one that ended it undelivered", rows)
		}
	})

	t.Run("nothing goes out by itself after ended", func(t *testing.T) {
		t.Parallel()
		rig, feed := newFeed(t)
		rig.told.tell(ended)
		event, comment, message := rig.event(t), rig.comment(t), rig.message(t)
		for range 3 {
			rig.pass(t)
			rig.age(t, time.Minute)
		}
		requireNumbers(t, "the feed event", rig.asked(fmt.Sprint(feed.ID)), 1)
		requireNumbers(t, "the event", rig.asked(fmt.Sprint(event.ID)), 1)
		requireNumbers(t, "the comment", rig.askedFor(comment), 1)
		requireNumbers(t, "the message", rig.askedFor(message), 1)
	})

	for name, end := range map[string]func(*testing.T, *servedRig) sentPost{
		"ended": func(t *testing.T, rig *servedRig) sentPost {
			rig.told.tell(ended)
			post := rig.message(t)
			rig.pass(t)
			return post
		},
		"a refusal": func(t *testing.T, rig *servedRig) sentPost {
			rig.told.tell(rolesend.Answer{Outcome: rolesend.Refused, Reason: "unclaimed"})
			post := rig.message(t)
			rig.pass(t)
			return post
		},
		"a final notice": func(t *testing.T, rig *servedRig) sentPost {
			rig.told.tell(stored)
			post := rig.message(t)
			rig.pass(t)
			rig.notify(t, finalNoticeOf(t, rig.askedFor(post)[0], "expired"))
			return post
		},
	} {
		t.Run("a Retry after "+name, func(t *testing.T) {
			t.Parallel()
			rig := newContractRig(t)
			post := end(t, rig)
			requireNumbers(t, "the message", rig.askedFor(post), 1)
			rig.told.tell(noAnswer)
			rig.retry(t, post)
			requireNumbers(t, "the Retry", rig.askedFor(post), 2)
			rig.told.tell(noAnswer)
			rig.retry(t, post)
			requireNumbers(t, "a Retry beside the one that waits", rig.askedFor(post), 2)
			rig.told.tell(ended)
			rig.makeIntentsDue(t)
			rig.relayIntents(t)
			requireNumbers(t, "both Retries that waited", rig.askedFor(post), 2, 2)
			rig.told.tell(stored)
			rig.retry(t, post)
			requireNumbers(t, "the Retry after the second end", rig.askedFor(post), 4)
		})
	}

	t.Run("a Retry after no answer", func(t *testing.T) {
		t.Parallel()
		rig := newContractRig(t)
		rig.told.tell(noAnswer)
		post := rig.message(t)
		rig.pass(t)
		rig.told.tell(stored)
		rig.retry(t, post)
		requireNumbers(t, "the Retry", rig.askedFor(post), 1)
	})

	t.Run("a Retry of a mention", func(t *testing.T) {
		t.Parallel()
		rig := newContractRig(t)
		rig.told.tell(ended)
		post := rig.comment(t)
		rig.pass(t)
		rig.told.tell(stored)
		rig.retry(t, post)
		asked := rig.askedFor(post)
		requireNumbers(t, "the Retry", asked, 1)
		if want := envoybus.PublishDedupePrefix + model.CommentMentionIdempotencyKey(post.id, "role:"+rig.mention, "steer", 2); asked[0].PublicationID != want {
			t.Errorf("the Retry went out under %q, want its attempt's own key %q", asked[0].PublicationID, want)
		}
	})
}
