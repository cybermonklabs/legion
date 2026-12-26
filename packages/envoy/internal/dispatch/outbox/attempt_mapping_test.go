package outbox

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func seedMappedRelayPost(t *testing.T, rig *relayRig, target string, n, k int, moved bool) string {
	t.Helper()
	ctx := t.Context()
	post := uuid.NewString()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`set local session_replication_role = replica`, nil},
		{`select set_config('dispatch.mirroring', 'on', true)`, nil},
		{`insert into comments (id, issue_key, author, body, moved)
		  values ($1, $2, '{"kind":"user","id":"alice"}', 'A mapped relay attempt.', $3)`, []any{post, relayIssue, moved}},
		{`insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')`, []any{post, target}},
		{`insert into comment_deliveries (comment_id, target, attempt, post_attempt, delivery, state, claimed_at)
		  values ($1, $2, $3, $4, 'steer', 'pending', now())`, []any{post, target, n, k}},
	} {
		if _, err := tx.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("seed a mapped relay post: %v", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return post
}

func seedMappedRelayIntent(t *testing.T, rig *relayRig, post, kind, target string, number int, key string, committed time.Duration) model.DeliveryIntent {
	t.Helper()
	var id string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		insert into delivery_intents (`+model.DeliveryIntentInsertColumns+`, created_at)
		select $2, $1, $3, $4, null, 'issue:T-1', 0, 's-mapped', 'mention', 'steer', false, $5,
		       d.claimed_at, now() + $6::interval
		from comment_deliveries d where d.comment_id = $1 and d.target = $3
		order by d.attempt limit 1 returning id::text`, post, kind, target, number, key, committed).Scan(&id); err != nil {
		t.Fatalf("seed the %s intent of %s: %v", kind, post, err)
	}
	return intentByID(t, rig.database, id)
}

func TestMappedAttemptPairRelaysFirstCommittedAndKeepsItsLaneMoving(t *testing.T) {
	t.Parallel()
	for _, firstKind := range []string{model.IntentPostMessage, model.IntentPostComment} {
		t.Run(firstKind, func(t *testing.T) {
			listener := newStandInListener(t, map[string]string{"s-mapped": answersStored}, nil)
			rig := newRelayRig(t, listener)
			deps := rig.deps(t)
			deps.EarlierCommentPosts = func(context.Context) (bool, error) { return true, nil }
			box := holding(t, deps)
			post := seedMappedRelayPost(t, rig, "session:s-mapped", 1, 7, false)
			messageAge, commentAge := -2*time.Minute, -time.Minute
			if firstKind == model.IntentPostComment {
				messageAge, commentAge = commentAge, messageAge
			}
			message := seedMappedRelayIntent(t, rig, post, model.IntentPostMessage, "session:s-mapped", 7, post+":message", messageAge)
			comment := seedMappedRelayIntent(t, rig, post, model.IntentPostComment, "session:s-mapped", 1, post+":comment", commentAge)
			laterPost := seedMappedRelayPost(t, rig, "session:s-mapped", 1, 4, false)
			later := seedMappedRelayIntent(t, rig, laterPost, model.IntentPostComment, "session:s-mapped", 1, laterPost+":later", 0)
			first, other := message, comment
			if firstKind == model.IntentPostComment {
				first, other = comment, message
			}
			full, failed, fenced, _ := box.relayDueIntents(t.Context(), unfenced{}, false)
			if failed || fenced || !full {
				t.Fatalf("first mapped pass: full=%v failed=%v fenced=%v", full, failed, fenced)
			}
			for _, intent := range []model.DeliveryIntent{first, later} {
				if settled := intentByID(t, rig.database, intent.ID); settled.State != model.IntentSent {
					t.Errorf("intent %s settled %+v, want sent", intent.ID, settled)
				}
				if sends := listener.sendsUnder(intent.DedupeID); len(sends) != 1 || sends[0].answered != sendStored {
					t.Errorf("sends under %s: %v, want one stored send", intent.DedupeID, sends)
				}
			}
			if pending := intentByID(t, rig.database, other.ID); pending.State != model.IntentPending {
				t.Errorf("later twin settled %+v in the first pass, want pending", pending)
			}
			if _, failed, fenced, _ := box.relayDueIntents(t.Context(), unfenced{}, false); failed || fenced {
				t.Fatalf("second mapped pass: failed=%v fenced=%v", failed, fenced)
			}
			if settled := intentByID(t, rig.database, other.ID); settled.State != model.IntentSent {
				t.Errorf("later twin settled %+v, want the first intent's sent outcome", settled)
			}
			if sends := listener.sendsUnder(other.DedupeID); len(sends) != 0 {
				t.Errorf("later twin sent %v under its own key", sends)
			}
			if sends := listener.sendsUnder(first.DedupeID); len(sends) != 1 {
				t.Errorf("first intent sent %v, want one send across both passes", sends)
			}
			if receipt := commentReceiptsIn(t, rig.database, post, "session:s-mapped", 1, model.DeliveryStateSent); receipt != 1 {
				t.Errorf("local attempt 1 has %d sent receipts, want one", receipt)
			}
		})
	}
}

func TestMappedTargetsWithTheSameLocalNumberRemainSeparate(t *testing.T) {
	t.Parallel()
	listener := newStandInListener(t, map[string]string{"s-mapped": answersStored}, map[string]string{"mapped-reviewer": "s-mapped"})
	rig := newRelayRig(t, listener)
	box := holding(t, rig.deps(t))
	post := seedMappedRelayPost(t, rig, "session:s-mapped", 1, 3, false)
	tx, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `
		with mention as (
			insert into comment_mentions (comment_id, target, delivery) values ($1, 'role:mapped-reviewer', 'steer')
		)
		insert into comment_deliveries (comment_id, target, attempt, post_attempt, delivery, state, claimed_at)
		values ($1, 'role:mapped-reviewer', 1, 8, 'steer', 'pending', now())`, post); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	intents := []model.DeliveryIntent{
		seedMappedRelayIntent(t, rig, post, model.IntentPostComment, "session:s-mapped", 1, post+":session", 0),
		seedMappedRelayIntent(t, rig, post, model.IntentPostComment, "role:mapped-reviewer", 1, post+":role", 0),
	}
	if _, failed, fenced, _ := box.relayDueIntents(t.Context(), unfenced{}, false); failed || fenced {
		t.Fatalf("relay both target-local attempts: failed=%v fenced=%v", failed, fenced)
	}
	for _, intent := range intents {
		target := intent.Target
		if settled := intentByID(t, rig.database, intent.ID); settled.State != model.IntentSent {
			t.Fatalf("%s settled %+v, want sent", target, settled)
		}
		sends := listener.sendsUnder(intent.DedupeID)
		if len(sends) != 1 {
			t.Fatalf("%s sent %v, want one send", target, sends)
		}
		var frame struct {
			Delivery struct {
				Target  string `json:"target"`
				Attempt int    `json:"attempt"`
			} `json:"delivery"`
		}
		if err := json.Unmarshal([]byte(sends[0].frame), &frame); err != nil {
			t.Fatal(err)
		}
		if frame.Delivery.Target != target || frame.Delivery.Attempt != 1 {
			t.Errorf("%s frame delivery: %+v, want the literal target and local attempt 1", target, frame.Delivery)
		}
	}
}

func TestMappedCarriedAdoptionUsesLegacyNumberAndSharesEligibility(t *testing.T) {
	t.Parallel()
	listener := newStandInListener(t, map[string]string{"s-mapped": answersStored}, nil)
	rig := newRelayRig(t, listener)
	box := holding(t, rig.deps(t))
	post := seedMappedRelayPost(t, rig, "session:s-mapped", 1, 7, true)
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update comment_deliveries set created_at = now() - interval '5 minutes', claimed_at = null where comment_id = $1`, post); err != nil {
		t.Fatal(err)
	}
	before := box.nextIntentPass(t.Context(), false, intentPassState{})
	if !before.adopting {
		t.Fatalf("unowned carried attempt has no adoption timer: %+v", before)
	}
	done, lost, err := box.adoptOldBuildAttempts(t.Context(), heldHold{}, false)
	if err != nil || lost || done.took != 1 {
		t.Fatalf("adopt carried attempt: %+v lost=%v err=%v", done, lost, err)
	}
	intents := intentsOfPost(t, rig.database, post)
	if len(intents) != 1 || intents[0].PostKind != model.IntentPostMessage || intents[0].Attempt != 7 || intents[0].Target != "session:s-mapped" {
		t.Fatalf("adopted intents: %+v, want message legacy attempt 7 at its literal target", intents)
	}
	if owed, err := box.readOwedAttempts(t.Context(), false); err != nil || len(owed) != 0 {
		t.Errorf("already-owned canonical row remains owed: %+v, %v", owed, err)
	}
	if due := box.nextIntentPass(t.Context(), false, intentPassState{}); due.adopting {
		t.Errorf("already-owned canonical row still arms adoption: %+v", due)
	}
	if _, failed, fenced, _ := box.relayDueIntents(t.Context(), unfenced{}, false); failed || fenced {
		t.Fatalf("relay adopted legacy attempt: failed=%v fenced=%v", failed, fenced)
	}
	if attempt := commentAttempt(t, rig.database, post, "session:s-mapped", 1); attempt.state != model.DeliveryStateSent {
		t.Errorf("canonical adopted row: %+v", attempt)
	}
	if sends := listener.sendsUnder(model.MessageIdempotencyKey(post, "steer")); len(sends) != 1 || sends[0].attempt != 1 {
		t.Errorf("adopted legacy intent sends: %+v, want one local-attempt-1 frame", sends)
	}

	ownedPost := seedMappedRelayPost(t, rig, "session:s-mapped", 1, 9, true)
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update comment_deliveries set created_at = now() - interval '5 minutes', claimed_at = null where comment_id = $1`, ownedPost); err != nil {
		t.Fatal(err)
	}
	competing := seedMappedRelayIntent(t, rig, ownedPost, model.IntentPostComment, "session:s-mapped", 1, ownedPost+":comment", 0)
	legacy := competing
	legacy.PostKind, legacy.Attempt, legacy.DedupeID = model.IntentPostMessage, 9, ownedPost+":legacy"
	mine, took, err := box.adoptAttempt(t.Context(), legacy)
	if err != nil || !mine || took {
		t.Errorf("adopt a row whose comment intent committed first: mine=%v took=%v err=%v", mine, took, err)
	}
	if intents := intentsOfPost(t, rig.database, ownedPost); len(intents) != 1 || intents[0].ID != competing.ID {
		t.Errorf("competing canonical intent was ignored: %+v", intents)
	}
}

func TestMappedClaimRenewalKeepsBothTwinsOnTheExactAttempt(t *testing.T) {
	t.Parallel()
	listener := newStandInListener(t, map[string]string{"s-mapped": answersStored}, nil)
	rig := newRelayRig(t, listener)
	box := holding(t, rig.deps(t))
	post := seedMappedRelayPost(t, rig, "session:s-mapped", 1, 7, false)
	message := seedMappedRelayIntent(t, rig, post, model.IntentPostMessage, "session:s-mapped", 7, post+":message", -time.Minute)
	comment := seedMappedRelayIntent(t, rig, post, model.IntentPostComment, "session:s-mapped", 1, post+":comment", 0)
	if _, err := rig.database.Pool.Exec(t.Context(), `
		with aged as (
			update comment_deliveries set claimed_at = now() - interval '5 minutes' where comment_id = $1 returning claimed_at
		)
		update delivery_intents set claimed_at = aged.claimed_at from aged where post_id = $1`, post); err != nil {
		t.Fatal(err)
	}
	before := commentAttempt(t, rig.database, post, "session:s-mapped", 1)
	if err := box.renewPendingIntentClaims(t.Context(), box.instance); err != nil {
		t.Fatal(err)
	}
	after := commentAttempt(t, rig.database, post, "session:s-mapped", 1)
	if after.claimedAt == nil || before.claimedAt == nil || !after.claimedAt.After(*before.claimedAt) {
		t.Fatalf("canonical claim was not renewed: before=%+v after=%+v", before, after)
	}
	for _, id := range []string{message.ID, comment.ID} {
		intent := intentByID(t, rig.database, id)
		if intent.ClaimedAt == nil || !intent.ClaimedAt.Equal(*after.claimedAt) {
			t.Errorf("twin %s claim=%v, canonical claim=%v", id, intent.ClaimedAt, after.claimedAt)
		}
	}
}

func TestMappedCreationNumberKeepsItsEventBatchEligibility(t *testing.T) {
	t.Parallel()
	listener := newStandInListener(t, map[string]string{"s-mapped": answersStored}, nil)
	rig := newRelayRig(t, listener)
	box := holding(t, rig.deps(t))
	post := seedMappedRelayPost(t, rig, "session:s-mapped", 1, 7, false)
	comment := seedMappedRelayIntent(t, rig, post, model.IntentPostComment, "session:s-mapped", 1, post+":comment", 0)
	event := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new(relayIssue), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{Comment: model.Comment{ID: post, Body: "A local creation attempt."}},
	})
	if _, err := rig.database.Pool.Exec(t.Context(), `update delivery_intents set event_id = $2 where id = $1`, comment.ID, event.ID); err != nil {
		t.Fatal(err)
	}
	due, err := box.loadDuePassIntents(t.Context(), false, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, intent := range due {
		if intent.ID == comment.ID {
			t.Fatal("local creation attempt 1 escaped its unpublished event batch")
		}
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `update delivery_intents set state = 'refused' where id = $1`, comment.ID); err != nil {
		t.Fatal(err)
	}
	message := seedMappedRelayIntent(t, rig, post, model.IntentPostMessage, "session:s-mapped", 7, post+":message", 0)
	if _, err := rig.database.Pool.Exec(t.Context(), `update delivery_intents set event_id = $2 where id = $1`, message.ID, event.ID); err != nil {
		t.Fatal(err)
	}
	due, err = box.loadDuePassIntents(t.Context(), false, false)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, intent := range due {
		found = found || intent.ID == message.ID
	}
	if !found {
		t.Fatal("message-kind legacy attempt 7 lost its existing eligibility")
	}
}

func TestMappedIntentBoundUsesCanonicalAttemptCreation(t *testing.T) {
	t.Parallel()
	listener := newStandInListener(t, map[string]string{"s-mapped": answersStored}, nil)
	rig := newRelayRig(t, listener)
	box := holding(t, rig.deps(t))
	post := seedMappedRelayPost(t, rig, "session:s-mapped", 1, 7, false)
	intent := seedMappedRelayIntent(t, rig, post, model.IntentPostMessage, "session:s-mapped", 7, post+":message", 0)
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update comment_deliveries set created_at = now() - interval '80 hours' where comment_id = $1`, post); err != nil {
		t.Fatal(err)
	}
	due, err := box.loadDuePassIntents(t.Context(), false, false)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, candidate := range due {
		if candidate.ID == intent.ID {
			found = true
			if !candidate.GivesUp() {
				t.Errorf("legacy intent ignored its canonical attempt's expired duplicate window: %+v", candidate)
			}
		}
	}
	if !found {
		t.Fatal("expired mapped intent was not selected")
	}
}

//nolint:paralleltest // The lock-wait proof runs under a 200 ms role default that parallel load could exceed outside the held wait.
func TestAdoptableAttemptLocksWaitPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	seedIssue(t, database, relayIssue, nil)
	post := seedMappedRelayPost(t, &relayRig{database: database}, "session:s-mapped", 1, 7, false)
	holder := uuid.New()
	holdRow(t, database, holder)
	hold := func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			select 1 from comment_deliveries
			where comment_id = $1 and target = 'session:s-mapped' and attempt = 1
			for update`, post)
		return err
	}
	var waits []storetest.LockWait
	for _, row := range []struct {
		kind    string
		attempt int
	}{
		{model.IntentPostComment, 1},
		{model.IntentPostMessage, 7},
	} {
		intent := model.DeliveryIntent{
			PostKind: row.kind, PostID: post, Target: "session:s-mapped", Attempt: row.attempt,
		}
		waits = append(waits, storetest.LockWait{
			Name: row.kind + " canonical attempt (lockAdoptableAttempt)",
			Hold: hold,
			Wait: func(ctx context.Context, tx pgx.Tx) error {
				return lockAdoptableAttempt(ctx, tx, intent, holder)
			},
		})
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, waits)
}
