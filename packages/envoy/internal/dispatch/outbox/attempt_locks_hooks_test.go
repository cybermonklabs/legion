//go:build testhooks

package outbox

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/attempts"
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

func seedDueClaims(t *testing.T, database *store.Store, session string) (posts [2]string) {
	t.Helper()
	seedIssue(t, database, "T-1", nil)
	seedExec(t, database, "a second issue", `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('T-2', 'TT', 2, 'Another issue', '{"kind":"user","id":"alice"}', 'V')`)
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
	return posts
}

func TestTheRenewalOfClaimsRunsBesideAWriterOfTheAttemptsOfTwoIssues(t *testing.T) {
	t.Parallel()
	const session = "ses_renewed"
	for first := range 2 {
		t.Run(fmt.Sprintf("the writer takes the attempt of issue %d first", first+1), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := storetest.Open(t)
			posts := seedDueClaims(t, database, session)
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

// The renewal reads both due claims and then waits for the attempt of the first. What changes meanwhile is for the
// write of the second to see.
func TestTheRenewalLeavesAClaimThatIsNotItsOwnAnyMore(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		meanwhile func(t *testing.T, database *store.Store, post string)
	}{
		{"another process took the publisher's hold", func(t *testing.T, database *store.Store, _ string) {
			holdRow(t, database, uuid.New())
		}},
		{"the publisher's hold ended", func(t *testing.T, database *store.Store, _ string) {
			seedExec(t, database, "the end of the hold", `update duty_holds set expires_at = now() where name = $1`, publisherHold)
		}},
		{"another relay claimed the attempt", func(t *testing.T, database *store.Store, post string) {
			seedExec(t, database, "the claim of another relay", `update comment_deliveries set claimed_at = now() where comment_id = $1`, post)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := storetest.Open(t)
			posts := seedDueClaims(t, database, "ses_renewed")
			claimOf := func(post string) (claimedAt time.Time) {
				t.Helper()
				if err := database.Pool.QueryRow(ctx, `select claimed_at from comment_deliveries where comment_id = $1`, post).Scan(&claimedAt); err != nil {
					t.Fatalf("read the claim on the attempt of %s: %v", post, err)
				}
				return claimedAt
			}
			first := claimOf(posts[0])
			outbox := holding(t, Deps{Store: database})
			holder := beginBeside(t, database)
			if _, err := holder.Exec(ctx, `select from comment_deliveries where comment_id = $1 for update`, posts[0]); err != nil {
				t.Fatalf("hold the attempt that the renewal writes first: %v", err)
			}
			renewed := make(chan error, 1)
			go func() { renewed <- outbox.renewPendingIntentClaims(ctx, outbox.instance) }()
			testwait.UntilBeforeAnswer(t, "the renewal to queue behind the held attempt", "the renewal", renewed, func() (int, bool) {
				waiting, err := storetest.LockWaiters(ctx, holder)
				if err != nil {
					t.Fatal(err)
				}
				return waiting, waiting == 1
			})
			row.meanwhile(t, database, posts[1])
			changed := claimOf(posts[1])
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("release the attempt that the renewal writes first: %v", err)
			}
			if err := testwait.Receive(t, "the renewal", renewed); err != nil {
				t.Fatalf("the renewal: %v", err)
			}
			if got := claimOf(posts[0]); !got.After(first) {
				t.Errorf("the first claim is still of %v, so the renewal wrote none", got)
			}
			if got := claimOf(posts[1]); !got.Equal(changed) {
				t.Errorf("the renewal moved the second claim from %v to %v", changed, got)
			}
		})
	}
}

func TestTheEndOfAKeptCopyWaitsForTheRelayThatRecordsTheCopy(t *testing.T) {
	const role, envelope = "kept-copy-of-a-relay", "kept-by-the-relay"
	for _, tc := range []struct {
		name     string
		recorded bool
		end      func(ctx context.Context, outbox *Outbox, post listenerwire.DispatchPost) error
	}{
		{"read from its notice", false, func(ctx context.Context, outbox *Outbox, post listenerwire.DispatchPost) error {
			return inHolderTransaction(ctx, outbox.deps, outbox.instance, "the notice of a kept copy",
				func(ctx context.Context, tx pgx.Tx) (holderWrite, error) {
					written, _, err := settleKeptDelivery(ctx, outbox.deps, tx, post, bus.KeptCopyExpiry{EventID: envelope, Role: role})
					return written, err
				})
		}},
		{"recorded before", true, func(ctx context.Context, outbox *Outbox, post listenerwire.DispatchPost) error {
			return settleRecordedKeptEnd(ctx, outbox.deps, outbox.instance, attempts.KeptCopy{PostID: post.ID, Role: role, EnvelopeID: envelope})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			rig := newRoleRig(t)
			seedIssue(t, rig.database, "T-1", nil)
			post := seedRolePost(t, rig.database, listenerwire.DispatchPostComment, role)
			pending := roleAttempt{attempt: 1, delivery: "aside", session: sqlNull, envelope: sqlNull, state: model.DeliveryStatePending, failure: sqlNull}
			seedRoleAttempts(t, rig.database, post, role, pending)
			if tc.recorded {
				seedExec(t, rig.database, "the end of the copy, recorded before the relay's commit", `
					insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id) values ($1, $2, $3, $4)`,
					envelope, role, post.Kind, post.ID)
			}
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
			if got, want := roleAttempts(t, rig.database, post), []roleAttempt{expiredAttempt(queued)}; !slices.Equal(got, want) {
				t.Errorf("the attempts are %+v, want %+v", got, want)
			}
		})
	}
}
