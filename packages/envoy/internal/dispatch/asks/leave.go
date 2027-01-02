package asks

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Leave is Unfollow for a session that may not follow the ask, such as one that an issue's spec credits: its
// leave is stored too, so that it hears no more of the ask until it writes there or follows it again. It changes
// nothing for a session that left already.
func Leave(ctx context.Context, u *Unsent, lock store.OwnerLock, id, session string, who model.Actor, at time.Time) (Following, error) {
	unfollowed, err := Unfollow(ctx, u, lock, id, session, who, at)
	if err != nil || unfollowed.Changed || !graphstore.AddressFits(session) {
		return unfollowed, err
	}
	row, err := u.follower(ctx, lock, id, session)
	if err != nil || !row.named {
		return Following{}, err
	}
	newest, linked, err := newestFollow(ctx, u.writes.Tx(), id, session)
	if err != nil || linked && !newest.Asserted {
		return Following{}, err
	}
	left := row.following(u, session, who, false)
	*left.facts = graphstore.PlanUncaused(
		[]graphstore.Node{graphstore.SessionNode(session, who, at, graphstore.NoEvent)},
		[]graphstore.Tuple{followChange(id, session, false, who, at, graphstore.NoEvent)},
	)
	return left, u.queue(ctx, func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, *left.facts)
		return nil
	})
}

func newestFollow(ctx context.Context, q store.Queryer, id, session string) (newest graphstore.Tuple, linked bool, err error) {
	links, err := graphstore.History(ctx, q, graphstore.KindAsk, id, graphstore.TupleFollowedBy)
	if err != nil {
		return newest, false, fmt.Errorf("read who followed ask %q: %w", id, err)
	}
	for _, link := range links {
		if link.ToKind == graphstore.KindSession && link.ToID == session {
			newest, linked = link, true
		}
	}
	return newest, linked, nil
}

// FollowSinceUnchecked is the time since which the session follows the ask or, for follows false, since which it
// does not, and nil where the store has no such time.
func (r *Reads) FollowSinceUnchecked(ctx context.Context, id, session string, follows bool) (*time.Time, error) {
	if follows {
		followers, err := r.FollowersUnchecked(ctx, id)
		if err != nil {
			return nil, err
		}
		for index := range followers {
			if followers[index].SessionID == session {
				return &followers[index].Since, nil
			}
		}
		return nil, fmt.Errorf("session %s follows ask %q, and the read of its followers finds no such row", session, id)
	}
	newest, linked, err := newestFollow(ctx, r.db, id, session)
	if err != nil || !linked || newest.Asserted {
		return nil, err
	}
	return &newest.At, nil
}
