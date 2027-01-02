//go:build testhooks

package outbox

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func beginBeside(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the transaction beside the write: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func TestTheRenewalOfClaimsRunsBesideAWriterOfTheAttemptsOfTwoIssues(t *testing.T) {
	t.Parallel()
	const session = "ses_renewed"
	for first := range 2 {
		t.Run(fmt.Sprintf("the writer takes the attempt of issue %d first", first+1), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			seedExec(t, database, "a second issue", `
				insert into issues (key, project_key, number, title, created_by, rank)
				values ('T-2', 'TT', 2, 'Another issue', '{"kind":"user","id":"alice"}', 'V')`)
			posts := make([]string, 2)
			for index := range posts {
				posts[index] = seedComment(t, database, fmt.Sprintf("T-%d", index+1), model.Actor{Kind: "user", ID: "alice"}, "For the session.", nil)
				seedExec(t, database, "a mention, its attempt and its intent, whose claim is due", `
					with mention as (
						insert into comment_mentions (comment_id, target, delivery) values ($1::uuid, 'session:' || $2, 'steer')
					), attempt as (
						insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at)
						values ($1::uuid, 'session:' || $2, 1, 'steer', $2, 'pending', now() - make_interval(secs => $3))
						returning *
					)
					insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, claimed_at)
					select 'comment', comment_id, target, attempt, $2, 'mention', delivery, comment_id::text, claimed_at from attempt`,
					posts[index], session, 2*intentClaimRenewEvery.Seconds())
			}
			outbox := holding(t, Deps{Store: database})
			writer := beginBeside(t, database)
			write := func(post string) {
				t.Helper()
				if _, err := writer.Exec(ctx, `update comment_deliveries set withdrawn_at = now() where comment_id = $1`, post); err != nil {
					t.Fatalf("write the attempt beside the renewal: %v", err)
				}
			}
			write(posts[first])
			renewed := make(chan error, 1)
			go func() { renewed <- outbox.renewPendingIntentClaims(ctx, outbox.instance) }()
			testwait.UntilBeforeAnswer(t, "the renewal to queue behind the held attempt", "the renewal", renewed, func() (int, bool) {
				waiting, err := storetest.LockWaiters(ctx, writer)
				if err != nil {
					t.Fatal(err)
				}
				return waiting, waiting == 1
			})
			write(posts[1-first])
			if err := writer.Commit(ctx); err != nil {
				t.Fatalf("commit beside the renewal: %v", err)
			}
			if err := testwait.Receive(t, "the renewal", renewed); err != nil {
				t.Fatalf("the renewal beside a writer of both attempts: %v", err)
			}
			var both int
			if err := database.Pool.QueryRow(ctx, `
				select count(*) from delivery_intents i
				join comment_deliveries d on d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt
				where i.claimed_at = d.claimed_at and i.claimed_at > now() - make_interval(secs => $1) and d.withdrawn_at is not null`,
				intentClaimRenewEvery.Seconds()).Scan(&both); err != nil {
				t.Fatal(err)
			}
			if both != len(posts) {
				t.Errorf("%d of the %d attempts hold the withdrawal and one renewed claim with their intent", both, len(posts))
			}
		})
	}
}

func TestTheEndOfAKeptCopyWaitsForTheRelayThatRecordsTheCopy(t *testing.T) {
	const role, envelope = "kept-copy-of-a-relay", "kept-by-the-relay"
	for _, tc := range []struct {
		name    string
		failure string
		end     func(ctx context.Context, outbox *Outbox, post listenerwire.DispatchPost) error
	}{
		{"read from its notice", hourEndedFailure(role), func(ctx context.Context, outbox *Outbox, post listenerwire.DispatchPost) error {
			return inHolderTransaction(ctx, outbox.deps, outbox.instance, "the notice of a kept copy",
				func(ctx context.Context, tx pgx.Tx) (holderWrite, error) {
					written, _, err := settleKeptDelivery(ctx, outbox.deps, tx, post, bus.KeptCopyExpiry{NoticedCopy: bus.NoticedCopy{EventID: envelope, Role: role}})
					return written, err
				})
		}},
		{"recorded before", unknownKeepEndedFailure(role), func(ctx context.Context, outbox *Outbox, post listenerwire.DispatchPost) error {
			end := store.KeptDeliveryCopy{EnvelopeID: envelope, Role: role, PostKind: post.Kind, PostID: post.ID}
			if _, err := outbox.deps.Store.Pool.Exec(ctx, `
				insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id) values ($1, $2, $3, $4)`,
				end.EnvelopeID, end.Role, end.PostKind, end.PostID); err != nil {
				return err
			}
			return settleRecordedKeptEnd(ctx, outbox.deps, outbox.instance, end)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			rig := newRoleRig(t)
			seedIssue(t, rig.database, "T-1", nil)
			post := seedRolePost(t, rig.database, listenerwire.DispatchPostComment, role)
			pending := roleAttempt{attempt: 1, delivery: "aside", session: sqlNull, envelope: sqlNull, state: model.DeliveryStatePending, failure: sqlNull, expiryEnvelope: sqlNull}
			seedRoleAttempts(t, rig.database, post, role, pending)
			outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
			relay := beginBeside(t, rig.database)
			if _, err := relay.Exec(ctx, `update comment_deliveries set state = 'queued', envelope_id = $2 where comment_id = $1`, post.ID, envelope); err != nil {
				t.Fatalf("record the kept copy on its attempt: %v", err)
			}
			ended := make(chan error, 1)
			go func() { ended <- tc.end(ctx, outbox, post) }()
			testwait.UntilBeforeAnswer(t, "the end of the copy to give its locks back and wait for the held attempt", "the end of the copy", ended, func() (int, bool) {
				waiting := rig.database.Pool.WritersInMemoryForTest()
				return waiting, waiting == 1
			})
			if err := relay.Commit(ctx); err != nil {
				t.Fatalf("commit the kept copy: %v", err)
			}
			if err := testwait.Receive(t, "the end of the copy", ended); err != nil {
				t.Fatalf("the end of the copy: %v", err)
			}
			queued := pending
			queued.state, queued.envelope = model.DeliveryStateQueued, envelope
			if got, want := roleAttempts(t, rig.database, post), []roleAttempt{expiredAttemptWith(queued, tc.failure)}; !slices.Equal(got, want) {
				t.Errorf("the attempts are %+v, want %+v", got, want)
			}
		})
	}
}

func TestTheForwardOfAKeptCopyWaitsForTheRelayThatRecordsTheCopy(t *testing.T) {
	const role, envelope, session = "kept-copy-forwarded-by-a-relay", "forwarded-by-the-relay", "ses_forwarded_by_a_relay"
	ctx := testwait.Context(t)
	rig := newRoleRig(t)
	seedIssue(t, rig.database, "T-1", nil)
	post := seedRolePost(t, rig.database, listenerwire.DispatchPostComment, role)
	pending := roleAttempt{attempt: 1, delivery: "aside", session: sqlNull, envelope: sqlNull, state: model.DeliveryStatePending, failure: sqlNull, expiryEnvelope: sqlNull}
	seedRoleAttempts(t, rig.database, post, role, pending)
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	relay := beginBeside(t, rig.database)
	if _, err := relay.Exec(ctx, `update comment_deliveries set state = 'queued', envelope_id = $2 where comment_id = $1`, post.ID, envelope); err != nil {
		t.Fatalf("record the kept copy on its attempt: %v", err)
	}
	forwarded := make(chan error, 1)
	go func() {
		forwarded <- inHolderTransaction(ctx, outbox.deps, outbox.instance, "the forward notice of a kept copy",
			func(ctx context.Context, tx pgx.Tx) (holderWrite, error) {
				notice := bus.KeptCopyForwarded{NoticedCopy: bus.NoticedCopy{EventID: envelope, Role: role}, Session: session}
				receipts, _, err := settleKeptForward(ctx, outbox.deps, tx, post, notice)
				return holderWrite{appended: receipts}, err
			})
	}()
	testwait.UntilBeforeAnswer(t, "the forward to give its locks back and wait for the held attempt", "the forward", forwarded, func() (int, bool) {
		waiting := rig.database.Pool.WritersInMemoryForTest()
		return waiting, waiting == 1
	})
	if err := relay.Commit(ctx); err != nil {
		t.Fatalf("commit the kept copy: %v", err)
	}
	if err := testwait.Receive(t, "the forward", forwarded); err != nil {
		t.Fatalf("the forward of the copy: %v", err)
	}
	queued := pending
	queued.state, queued.envelope = model.DeliveryStateQueued, envelope
	if got, want := roleAttempts(t, rig.database, post), []roleAttempt{deliveredAttempt(queued, session)}; !slices.Equal(got, want) {
		t.Errorf("the attempts are %+v, want %+v", got, want)
	}
}

func TestThePruneOfKeptCopysForwardsPassesOverACopyWhoseAttemptARelayHolds(t *testing.T) {
	const heldRole, heldEnvelope, freeRole, freeEnvelope, session = "kept-copy-held-by-a-relay", "held-by-the-relay", "kept-copy-free-to-prune", "free-to-prune", "ses_pruned_beside_a_relay"
	ctx := testwait.Context(t)
	rig := newRoleRig(t)
	seedIssue(t, rig.database, "T-1", nil)
	pending := roleAttempt{attempt: 1, delivery: "aside", session: sqlNull, envelope: sqlNull, state: model.DeliveryStatePending, failure: sqlNull, expiryEnvelope: sqlNull}
	held := seedRolePost(t, rig.database, listenerwire.DispatchPostComment, heldRole)
	seedRoleAttempts(t, rig.database, held, heldRole, pending)
	free := seedRolePost(t, rig.database, listenerwire.DispatchPostComment, freeRole)
	seedRoleAttempts(t, rig.database, free, freeRole, pending)
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	for _, forward := range []struct {
		envelope, role string
		post           listenerwire.DispatchPost
		retentions     float64
	}{{heldEnvelope, heldRole, held, 3}, {freeEnvelope, freeRole, free, 2}} {
		if _, err := rig.database.Pool.Exec(ctx, `
			insert into kept_delivery_forwards (envelope_id, role, post_kind, post_id, session_id, recorded_at)
			values ($1, $2, $3, $4, $5, now() - make_interval(secs => $6))`,
			forward.envelope, forward.role, forward.post.Kind, forward.post.ID, session, forward.retentions*store.KeptDeliveryExpiryRetention.Seconds()); err != nil {
			t.Fatalf("record the forward of %s past its retention: %v", forward.role, err)
		}
	}
	standing := func() []string {
		t.Helper()
		var envelopes []string
		if err := rig.database.Pool.QueryRow(ctx, `
			select coalesce(array_agg(envelope_id order by envelope_id), '{}') from kept_delivery_forwards`).Scan(&envelopes); err != nil {
			t.Fatal(err)
		}
		return envelopes
	}
	relay := beginBeside(t, rig.database)
	if _, err := relay.Exec(ctx, `update comment_deliveries set state = 'queued', envelope_id = $2 where comment_id = $1`, held.ID, heldEnvelope); err != nil {
		t.Fatalf("record the kept copy on its attempt: %v", err)
	}
	var deleted int64
	pruned := make(chan error, 1)
	go func() {
		var err error
		deleted, err = deleteKeptDeliveryForwards(ctx, rig.database.Pool, outbox.instance)
		pruned <- err
	}()
	if waited := testwait.Until(t, "the prune to answer or to wait for the held attempt", func() (bool, bool) {
		if len(pruned) > 0 {
			return false, true
		}
		waiting, err := storetest.LockWaiters(ctx, relay)
		if err != nil {
			t.Fatal(err)
		}
		return waiting > 0, waiting > 0
	}); waited {
		t.Fatal("the prune waited for the attempt that the relay holds")
	}
	if err := testwait.Receive(t, "the prune", pruned); err != nil {
		t.Fatalf("the prune beside the relay: %v", err)
	}
	if got, want := standing(), []string{heldEnvelope}; deleted != 1 || !slices.Equal(got, want) {
		t.Errorf("the prune beside the relay deleted %d forwards and left %v, want 1 and %v", deleted, got, want)
	}
	if err := relay.Commit(ctx); err != nil {
		t.Fatalf("commit the kept copy: %v", err)
	}
	after, err := deleteKeptDeliveryForwards(ctx, rig.database.Pool, outbox.instance)
	if err != nil {
		t.Fatalf("the prune after the relay: %v", err)
	}
	if got, want := standing(), []string{heldEnvelope}; after != 0 || !slices.Equal(got, want) {
		t.Errorf("the prune after the relay deleted %d forwards and left %v, want 0 and %v: the held copy's attempt is queued", after, got, want)
	}
}
