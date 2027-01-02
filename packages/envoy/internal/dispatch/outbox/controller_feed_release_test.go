package outbox

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleresolution"
	"github.com/sjawhar/envoy/roleresolution/roleresolutiontest"
)

type claimOnFirstRead struct {
	roleresolution.ClaimStore
	role    string
	once    sync.Once
	claim   func() error
	claimed error
}

func (c *claimOnFirstRead) RoleClaim(ctx context.Context, role string) (roleresolution.RoleClaim, error) {
	claim, err := c.ClaimStore.RoleClaim(ctx, role)
	if role == c.role {
		c.once.Do(func() { c.claimed = c.claim() })
	}
	return claim, err
}

// TestAClaimsReleaseThatFailsIsTriedAgainUntilTheParkedFeedGoes: TT's feed is parked, and the
// database refuses the release that the claim of TT's controller role makes. No claim changes
// after that, so the outbox itself must try the release again until it commits and the feed
// reaches the new holder.
func TestAClaimsReleaseThatFailsIsTriedAgainUntilTheParkedFeedGoes(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	seedProject(t, rig.database)
	event := appendFeedCopy(t, rig, model.Actor{Kind: "user", ID: "alice"})
	var logs lockedBuffer
	deps := rig.deps()
	deps.Listen = rig.database.Pool.Listener
	deps.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	deps.WatchControllerClaims = func(ctx context.Context, wake func(project string)) error {
		return roles.WatchControllerClaims(ctx, rig.client, wake)
	}
	stop := runDeps(t, deps)
	defer stop()
	testwait.Eventually(t, "the feed parked while no session claims TT's controller role", func() bool {
		return readFeedRowState(t, rig.database, event.ID).parked
	})
	if _, err := rig.database.Pool.Exec(t.Context(), `
		create function refuse_feed_release() returns trigger language plpgsql as $$
		begin raise exception 'the release is refused'; end $$;
		create trigger refuse_feed_release before update of next_attempt_at on events
		for each row when (old.next_attempt_at = 'infinity' and new.next_attempt_at is distinct from 'infinity')
		execute function refuse_feed_release();
	`); err != nil {
		t.Fatalf("make the release fail: %v", err)
	}
	recv := rig.receiver(t, feedHolder)
	rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{Delivery: roleresolutiontest.DeliveryConsumer})
	testwait.Eventually(t, "the claim's release refused", func() bool {
		return strings.Contains(logs.String(), "the release is refused")
	})
	if _, err := rig.database.Pool.Exec(t.Context(), `drop trigger refuse_feed_release on events`); err != nil {
		t.Fatalf("let the release commit: %v", err)
	}
	testwait.Eventually(t, "the parked feed published once a release commits, with no claim changed since the refused one", func() bool {
		return publishedAt(t, rig.database, event.ID) != nil
	})
	requireOneFeedForward(t, rig, recv, event)
}

// TestAClaimMadeWhileTheBatchParksTheFeedReleasesIt: the claim of TT's controller role lands
// after the batch read the role as unclaimed and before it recorded the park, and no claim watch
// tells the outbox. The outbox reads the role again once it parked the feed, finds the claim and
// releases the feed, which the next scan sends to the holder.
func TestAClaimMadeWhileTheBatchParksTheFeedReleasesIt(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	seedProject(t, rig.database)
	recv := rig.receiver(t, feedHolder)
	event := appendFeedCopy(t, rig, model.Actor{Kind: "user", ID: "alice"})
	deps := parkingDeps(rig)
	claims := &claimOnFirstRead{ClaimStore: deps.RoleClaims, role: feedRole, claim: func() error {
		return rig.claimUnder(feedRole, feedHolder, roleresolution.SessionEntry{Delivery: roleresolutiontest.DeliveryConsumer})
	}}
	deps.RoleClaims = claims
	outbox := holding(t, deps)
	outbox.scan(t.Context(), unfenced{})
	if claims.claimed != nil {
		t.Fatalf("claim TT's controller role during the batch: %v", claims.claimed)
	}
	outbox.scan(t.Context(), unfenced{})
	if row := readFeedRowState(t, rig.database, event.ID); !row.published {
		t.Fatalf("the feed has %d attempts, parked %t, published %t after the claim made during its park, want it released and sent",
			row.attempts, row.parked, row.published)
	}
	requireOneFeedForward(t, rig, recv, event)
}
