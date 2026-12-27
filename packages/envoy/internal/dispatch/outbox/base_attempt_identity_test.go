package outbox

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	identitySecond    = "s-second"
	identityBystander = "s-bystander"
)

func newIdentityRig(t *testing.T) (rig *compatibleRig, moved string) {
	t.Helper()
	rig = newCompatibleRig(t, map[string]string{
		compatibleClaimant: answersStored, identitySecond: answersStored, identityBystander: answersStored,
	}, nil)
	return rig, rig.moved(t, untargeted("The message before the move."))[0]
}

func (rig *compatibleRig) replyToBoth(t *testing.T, moved string) string {
	t.Helper()
	return rig.mention(t, "Can you both take this?", map[string]any{"reply_to": moved, "delivery": "steer"},
		claimantTarget, "session:"+identitySecond)
}

func TestEnterPostAttemptCreationStaysWithItsEventsBatch(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig, moved := newIdentityRig(t)
	earlier := rig.mention(t, "A comment that is sent before the rest.", nil, "session:"+identityBystander)
	rig.scan(t)
	reply := rig.replyToBoth(t, moved)
	created := eventOfPost(t, rig.database, "comment.created", reply)
	edited := rig.edit(t, moved, mentionOfS)

	creations := []struct {
		name, post, target string
		event              int64
		number             string
	}{
		{"the reply's first mention", reply, claimantTarget, created, "1"},
		{"the reply's second mention", reply, "session:" + identitySecond, created, "2"},
		{"the mention that the edit gives", moved, claimantTarget, edited, "1"},
	}
	requireWaiting := func(when string) {
		t.Helper()
		for _, creation := range creations {
			intent := rig.intent(t, model.IntentPostComment, creation.post, creation.target, 1)
			if intent.State != model.IntentPending || intent.NextAttemptAt != nil || intent.EventID == nil || *intent.EventID != creation.event {
				t.Fatalf("%s %s has the intent %+v, want it pending, due and on event %d", when, creation.name, intent, creation.event)
			}
			if at := publishedAt(t, rig.database, creation.event); at != nil {
				t.Fatalf("%s the event of %s was published at %s, want it unpublished", when, creation.name, at)
			}
		}
	}
	requireWaiting("before the pass")
	for _, creation := range creations {
		if number := laterString(t, rig.database, "a creation's number on the post", `
			select post_attempt::text from comment_deliveries where comment_id = $1 and target = $2 and attempt = 1
		`, creation.post, creation.target); number != creation.number {
			t.Fatalf("%s has the number %s on the post, want %s beside the local number 1", creation.name, number, creation.number)
		}
	}
	if number := rig.retry(t, "comments", earlier, map[string]any{"target": "session:" + identityBystander, "delivery": "aside"}); number != 2 {
		t.Fatalf("the earlier comment's Retry answers attempt %d, want 2", number)
	}

	sent := len(rig.listener.allSends())
	rig.pass(t)
	if sends := rig.listener.allSends()[sent:]; len(sends) != 1 || sends[0].session != identityBystander {
		t.Errorf("the pass sends %v, want the earlier comment's Retry alone", sends)
	}
	requireWaiting("after the pass")

	handed := len(rig.listener.lanes.of(compatibleClaimant))
	rig.box.scan(ctx, unfenced{})
	rig.box.scan(ctx, unfenced{})
	for _, creation := range creations {
		if publishedAt(t, rig.database, creation.event) == nil {
			t.Errorf("the scan leaves the event of %s unpublished", creation.name)
		}
		if intent := rig.intent(t, model.IntentPostComment, creation.post, creation.target, 1); intent.State != model.IntentSent {
			t.Errorf("after its event's batch %s has the intent %+v, want it sent", creation.name, intent)
		}
	}
	if got, want := rig.handedSince(compatibleClaimant, handed), []string{sendOf(reply + ":steer"), sendOf(moved + ":steer")}; !slices.Equal(got, want) {
		t.Errorf("S is handed %q, want the reply's mention and then the edit's, %q", got, want)
	}
	if got, want := rig.handedSince(identitySecond, 0), []string{sendOf(reply + ":steer")}; !slices.Equal(got, want) {
		t.Errorf("the second session is handed %q, want %q", got, want)
	}
}

func TestEnterPostAttemptRetryIsSentWhateverItsEventsState(t *testing.T) {
	t.Parallel()
	const target = "session:" + identitySecond
	rig, moved := newIdentityRig(t)
	reply := rig.replyToBoth(t, moved)
	rig.scan(t)
	laterExec(t, rig.database, "a reply that one mention is left of", `
		delete from comment_mentions where comment_id = $1 and target = $2
	`, reply, claimantTarget)
	if got := laterString(t, rig.database, "the message's target", `select coalesce(target, 'none') from messages where id = $1`, reply); got != target {
		t.Fatalf("the reply's message side has the target %s, want %s", got, target)
	}
	if number := rig.retry(t, "messages", reply, map[string]any{"delivery": "aside"}); number != 3 {
		t.Fatalf("the message Retry answers attempt %d, want 3", number)
	}
	if address := laterString(t, rig.database, "the Retry's comment address", `
		select target || '/' || attempt from comment_deliveries where comment_id = $1 and post_attempt = 3
	`, reply); address != target+"/2" {
		t.Fatalf("the message's attempt 3 is the comment attempt %s, want %s/2", address, target)
	}
	retried := rig.intent(t, model.IntentPostMessage, reply, target, 3)
	if retried.EventID == nil {
		t.Fatalf("the Retry's intent %+v names no event", retried)
	}
	laterExec(t, rig.database, "an event that no batch has published yet", `
		update events set published_at = null, next_attempt_at = now() + interval '1 hour' where id = $1
	`, *retried.EventID)

	sent := len(rig.listener.allSends())
	rig.pass(t)
	sends := rig.listener.allSends()[sent:]
	if len(sends) != 1 || sends[0].session != identitySecond || sends[0].key != reply+":aside" || sends[0].attempt != 2 {
		t.Errorf("the pass sends %v, want the Retry once to %s under %s:aside as attempt 2", sends, identitySecond, reply)
	}
	if intent := intentByID(t, rig.database, retried.ID); intent.State != model.IntentSent {
		t.Errorf("after the pass the Retry has the intent %+v, want it sent", intent)
	}
	if at := publishedAt(t, rig.database, *retried.EventID); at != nil {
		t.Errorf("the pass published the event at %s, want it left unpublished", at)
	}
}
