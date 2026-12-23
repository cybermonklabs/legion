package outbox

import (
	"context"
	"fmt"
	"regexp"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// renewalAge is how old the seeded claims are: past intentClaimRenewEvery, so each is due.
const renewalAge = intentClaimRenewEvery + 10*time.Second

// renewalRig is a database of two issues' comment lists, RN-1 and RN-2, and the attempts whose
// claims the renewal renews, each pending under a claim renewalAge old with its intent under the
// same claim: a mention on each list's comments, and an issue message on RN-1.
type renewalRig struct {
	database *store.Store
}

func newRenewalRig(t *testing.T) renewalRig {
	t.Helper()
	rig := renewalRig{database: storetest.Open(t)}
	if _, err := rig.database.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee) values ('RN', 'Renewal', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('RN-1', 'RN', 1, 'One list', '{"kind":"user","id":"alice"}', 'U'),
			('RN-2', 'RN', 2, 'Another list', '{"kind":"user","id":"alice"}', 'V')
	`); err != nil {
		t.Fatalf("seed the issues: %v", err)
	}
	return rig
}

// mention seeds a comment on issue mentioning session:s1, its due attempt and its intent, and
// answers the comment's id.
func (r renewalRig) mention(t *testing.T, issue string) string {
	t.Helper()
	comment := seedComment(t, r.database, issue, model.Actor{Kind: "user", ID: "alice"}, "A mention whose claim the renewal keeps.", nil)
	if _, err := r.database.Pool.Exec(context.Background(), `
		with mentioned as (
			insert into comment_mentions (comment_id, target, delivery) values ($1, 'session:s1', 'steer')
		),
		attempt as (
			insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at)
			values ($1, 'session:s1', 1, 'steer', 'pending', now() - make_interval(secs => $2))
			returning claimed_at
		)
		insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, claimed_at)
		select 'comment', $1, 'session:s1', 1, 's1', 'mention', 'steer', 'renewal-' || $1::text, claimed_at from attempt
	`, comment, renewalAge.Seconds()); err != nil {
		t.Fatalf("seed the mention of comment %s: %v", comment, err)
	}
	return comment
}

// message seeds an issue message on issue to session:s1, its due attempt and its intent, and
// answers the message's id.
func (r renewalRig) message(t *testing.T, issue string) string {
	t.Helper()
	message := seedMessage(t, r.database, issue, model.Actor{Kind: "user", ID: "alice"}, "A message whose claim the renewal keeps.", nil)
	if _, err := r.database.Pool.Exec(context.Background(), `
		with attempt as (
			insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at)
			values ($1, 1, 'steer', '', 'pending', now() - make_interval(secs => $2))
			returning claimed_at
		)
		insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, claimed_at)
		select 'message', $1, 'session:s1', 1, 's1', 'direct', 'steer', 'renewal-' || $1::text, claimed_at from attempt
	`, message, renewalAge.Seconds()); err != nil {
		t.Fatalf("seed the message %s's attempt: %v", message, err)
	}
	return message
}

// claimOf is post's attempt's claim and its intent's, as the database holds them committed.
func (r renewalRig) claimOf(t *testing.T, post string) (attempt, intent time.Time) {
	t.Helper()
	if err := r.database.Pool.QueryRow(context.Background(), `
		select coalesce(
		         (select claimed_at from comment_deliveries where comment_id::text = $1 and attempt = 1),
		         (select claimed_at from message_deliveries where message_id::text = $1 and attempt = 1)),
		       (select claimed_at from delivery_intents where post_id::text = $1 and attempt = 1)
	`, post).Scan(&attempt, &intent); err != nil {
		t.Fatalf("read the claims of %s: %v", post, err)
	}
	return attempt, intent
}

// renewed is whether post's claim was renewed: its attempt and its intent under one claim younger
// than the seeded one.
func (r renewalRig) renewed(t *testing.T, post string) (bool, time.Time) {
	t.Helper()
	attempt, intent := r.claimOf(t, post)
	var young bool
	if err := r.database.Pool.QueryRow(context.Background(),
		`select $1::timestamptz > now() - make_interval(secs => $2)`, attempt, intentClaimRenewEvery.Seconds()).Scan(&young); err != nil {
		t.Fatalf("read the age of %s's claim: %v", post, err)
	}
	return young && attempt.Equal(intent), attempt
}

// holdingOn is an outbox on database that holds the publisher hold.
func holdingOn(t *testing.T, database *store.Store) *Outbox {
	t.Helper()
	return holding(t, Deps{Store: database, Publisher: &recordingPublisher{}, Broker: events.NewBroker(), Listen: database.Pool.Listener})
}

// oneConnection is database's pool cut to one connection, and that connection's backend.
func oneConnection(t *testing.T, database *store.Store) (*store.Store, uint32) {
	t.Helper()
	config := database.Pool.Config().Copy()
	config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	opened, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open a pool of one connection: %v", err)
	}
	one := &store.Store{Pool: store.NewPool(opened)}
	testcleanup.Add(t, one.Pool.Close)
	conn, err := one.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire the pool's connection: %v", err)
	}
	defer conn.Release()
	return one, conn.Conn().PgConn().PID()
}

// The claim renewal renews a comment attempt's claim on its list, whose watermark row its commit
// raises and which every writer of the list holds through its commit. Here another writer holds
// RN-1's list - its owner and its watermark row - past storetest.HeldWaitSpan while the renewal
// runs: the renewal of RN-2's mention and of the message commits at once, before the list is let
// go, and the renewal waits for RN-1's owner outside any transaction of its own, on the hold's
// statement, with no transaction older than storetest.HeldWaitTransactionBound, then renews RN-1's
// mention once the list is let go, in another virtualtransaction than its waits.
//
//nolint:paralleltest // it holds a wall-clock bound (storetest.HeldWaitTransactionBound) over a hold past 5 s.
func TestTheClaimRenewalWaitsForAHeldListOutsideItsTransactionsAndRenewsTheRestAtOnce(t *testing.T) {
	rig := newRenewalRig(t)
	held, other, message := rig.mention(t, "RN-1"), rig.mention(t, "RN-2"), rig.message(t, "RN-1")
	outbox := holdingOn(t, rig.database)
	list := storetest.HeldWaitLock{Take: func(ctx context.Context, tx pgx.Tx) error {
		if err := store.LockOwner(ctx, tx, store.IssueOwner("RN-1")); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `select 1 from comment_watermarks where issue_key = 'RN-1' for update`)
		return err
	}, Statement: store.OwnerHoldStatement}.Writing("comment_deliveries")
	failure, samples := storetest.HoldPastTries(t, rig.database, 0, list, func() error {
		return outbox.renewPendingIntentClaims(context.Background(), outbox.instance)
	})
	samples.RequireOutside(t, store.OwnerHoldStatement)
	if failure != nil {
		t.Fatalf("renew the claims: %v", failure)
	}
	heldRenewed, heldAt := rig.renewed(t, held)
	otherRenewed, otherAt := rig.renewed(t, other)
	messageRenewed, messageAt := rig.renewed(t, message)
	if !heldRenewed || !otherRenewed || !messageRenewed {
		t.Fatalf("renewed: RN-1's mention %t, RN-2's mention %t, the message %t; want every claim renewed on its attempt and its intent",
			heldRenewed, otherRenewed, messageRenewed)
	}
	if heldAt.Sub(otherAt) < storetest.HeldWaitSpan || heldAt.Sub(messageAt) < storetest.HeldWaitSpan {
		t.Fatalf("RN-1's mention was renewed at %v, RN-2's at %v and the message at %v: want the two others renewed before "+
			"RN-1's list was let go, %v or more before it", heldAt, otherAt, messageAt, storetest.HeldWaitSpan)
	}
}

// An attempt row another sender holds - an earlier build's sender, which holds no owner - is left
// to a later pass: here one mention's attempt row is held while the renewal runs on a backend of
// its own, and the renewal answers without queueing behind it, the other mention of the same list
// renewed, and the next pass, once the row is let go, renews the held one.
func TestTheClaimRenewalLeavesAHeldAttemptRowForItsNextPass(t *testing.T) {
	t.Parallel()
	rig := newRenewalRig(t)
	held, other := rig.mention(t, "RN-2"), rig.mention(t, "RN-2")
	one, pid := oneConnection(t, rig.database)
	outbox := holdingOn(t, one)
	ctx := context.Background()
	holder, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `select 1 from comment_deliveries where comment_id = $1 and attempt = 1 for no key update`, held); err != nil {
		t.Fatalf("hold the attempt row: %v", err)
	}
	answered := make(chan error, 1)
	go func() { answered <- outbox.renewPendingIntentClaims(ctx, outbox.instance) }()
	failure, early := storetest.WaitForQueuedBehind(t, holder, pid, answered)
	if !early {
		t.Fatal("the renewal queued behind the held attempt row: it waits for the row inside its transaction")
	}
	if failure != nil {
		t.Fatalf("renew the claims beside the held row: %v", failure)
	}
	if renewed, _ := rig.renewed(t, other); !renewed {
		t.Fatal("the renewal left the free mention of the list unrenewed beside the held row")
	}
	if renewed, _ := rig.renewed(t, held); renewed {
		t.Fatal("the renewal renewed the held attempt's claim while another transaction held its row")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let the row go: %v", err)
	}
	if err := outbox.renewPendingIntentClaims(ctx, outbox.instance); err != nil {
		t.Fatalf("renew the claims at the next pass: %v", err)
	}
	if renewed, _ := rig.renewed(t, held); !renewed {
		t.Fatal("the next pass left the attempt unrenewed once its row was let go")
	}
}

// An earlier build's mention attempt is adopted on its list, as it is renewed: here another
// writer holds the list's owner and watermark row past storetest.HeldWaitSpan while the adoption
// takes the attempt, which waits for the owner outside its transaction, on the hold's statement,
// and adopts it once the list is let go, in another virtualtransaction than its waits.
//
//nolint:paralleltest // it holds a wall-clock bound (storetest.HeldWaitTransactionBound) over a hold past 5 s.
func TestAnAdoptionWaitsForItsMentionsListOutsideItsTransaction(t *testing.T) {
	rig := newRenewalRig(t)
	comment, intent := rig.earlierBuildMention(t, "RN-1")
	outbox := holdingOn(t, rig.database)
	owner := store.IssueOwner("RN-1")
	list := storetest.HeldWaitLock{Take: func(ctx context.Context, tx pgx.Tx) error {
		if err := store.LockOwner(ctx, tx, owner); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `select 1 from comment_watermarks where issue_key = 'RN-1' for update`)
		return err
	}, Statement: store.OwnerHoldStatement}.Writing("comment_deliveries")
	type adoption struct {
		mine, took bool
		err        error
	}
	done, samples := storetest.HoldPastTries(t, rig.database, 0, list, func() adoption {
		mine, took, err := outbox.adoptAttempt(context.Background(), intent, &owner)
		return adoption{mine, took, err}
	})
	samples.RequireOutside(t, store.OwnerHoldStatement)
	if done.err != nil || !done.mine || !done.took {
		t.Fatalf("the adoption once the list was let go: mine %t, took %t, %v; want it adopted", done.mine, done.took, done.err)
	}
	if attempt, intent := rig.claimOf(t, comment); !attempt.Equal(intent) {
		t.Fatalf("the adopted attempt is claimed at %v and its intent at %v, want one claim", attempt, intent)
	}
}

// earlierBuildMention seeds a comment on issue mentioning session:s1 and the attempt a build
// before the delivery intents leaves for it, pending with no claim and no intent, and answers the
// comment's id and the intent the adoption writes for it.
func (r renewalRig) earlierBuildMention(t *testing.T, issue string) (string, model.DeliveryIntent) {
	t.Helper()
	comment := seedComment(t, r.database, issue, model.Actor{Kind: "user", ID: "alice"}, "A mention an earlier build left.", nil)
	if _, err := r.database.Pool.Exec(context.Background(), `
		with mentioned as (
			insert into comment_mentions (comment_id, target, delivery) values ($1, 'session:s1', 'steer')
		)
		insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at)
		values ($1, 'session:s1', 1, 'steer', 'pending', null)
	`, comment); err != nil {
		t.Fatalf("seed the earlier build's mention attempt of comment %s: %v", comment, err)
	}
	return comment, model.DeliveryIntent{
		PostKind: model.IntentPostComment, PostID: comment, Target: "session:s1", Attempt: 1,
		EventOwner: store.IssueOwner(issue).LockKey(), Addressee: "s1", Reason: model.IntentReasonMention, Delivery: "steer",
		DedupeID: model.CommentMentionIdempotencyKey(comment, "session:s1", "steer"),
	}
}

// Under the test hooks each transaction of the claim renewal and of the adoption, and each wait
// of its hold, shows its prefix's invocation (RenewalApplicationName, AdoptionApplicationName,
// store.TestHookName), so a reader of pg_stat_activity tells their waits for a held list from
// another writer's: here each waits for a list another writer holds, and its backend's name while
// it waits is the invocation's.
func TestTheClaimRenewalAndTheAdoptionNameTheirWaitsForAHeldListUnderTestHooks(t *testing.T) {
	t.Parallel()
	for _, writer := range []struct {
		name, prefix string
		// seed writes what the writer takes and answers the writer's run over it.
		seed func(t *testing.T, rig renewalRig) func(*Outbox) error
	}{
		{"renewal", RenewalApplicationName, func(t *testing.T, rig renewalRig) func(*Outbox) error {
			rig.mention(t, "RN-1")
			return func(outbox *Outbox) error {
				return outbox.renewPendingIntentClaims(context.Background(), outbox.instance)
			}
		}},
		{"adoption", AdoptionApplicationName, func(t *testing.T, rig renewalRig) func(*Outbox) error {
			_, intent := rig.earlierBuildMention(t, "RN-1")
			owner := store.IssueOwner("RN-1")
			return func(outbox *Outbox) error {
				_, _, err := outbox.adoptAttempt(context.Background(), intent, &owner)
				return err
			}
		}},
	} {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			rig := newRenewalRig(t)
			run := writer.seed(t, rig)
			one, pid := oneConnection(t, rig.database)
			outbox := holding(t, Deps{
				Store: one, Publisher: &recordingPublisher{}, Broker: events.NewBroker(), Listen: rig.database.Pool.Listener,
				TestHooksEnabled: true, TestBootID: "boot-7a",
			})
			ctx := context.Background()
			holder, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the holder: %v", err)
			}
			defer holder.Rollback(ctx)
			if err := store.LockOwner(ctx, holder, store.IssueOwner("RN-1")); err != nil {
				t.Fatalf("hold the list's owner: %v", err)
			}
			answered := make(chan error, 1)
			go func() { answered <- run(outbox) }()
			if failure, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
				t.Fatalf("the %s answered %v before it waited for the held list", writer.name, failure)
			}
			name := testwait.Until(t, fmt.Sprintf("backend %d's name while it queues behind the held list", pid), func() (string, bool) {
				var name string
				var queued bool
				if err := rig.database.Pool.QueryRow(ctx, `
					select application_name, cardinality(pg_blocking_pids(pid)) > 0 from pg_stat_activity where pid = $1
				`, pid).Scan(&name, &queued); err != nil {
					t.Fatalf("read backend %d's name: %v", pid, err)
				}
				return name, queued
			})
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("let the list go: %v", err)
			}
			if err := testwait.Receive(t, "the "+writer.name+" once the list is let go", answered); err != nil {
				t.Fatalf("the %s: %v", writer.name, err)
			}
			if want := regexp.MustCompile(`^` + regexp.QuoteMeta(writer.prefix) + `:boot-7a:[1-9][0-9]*$`); !want.MatchString(name) {
				t.Fatalf("the %s waited for the held list as %q, want %s", writer.name, name, want)
			}
		})
	}
}
