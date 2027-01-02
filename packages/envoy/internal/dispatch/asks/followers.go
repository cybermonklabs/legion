package asks

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Following is a change of who follows an ask.
type Following struct {
	// Changed says that the session did not follow the ask before, or that it did before an
	// Unfollow.
	Changed bool

	unsent  *Unsent
	ask     Ask
	scope   string
	session string
	who     model.Actor
	follows bool
	facts   *graphstore.Uncaused
}

// Event returns the event of the change, for a caller that appends none which causes it.
func (f Following) Event() *Event {
	kind := model.AskFollowerAdded
	if !f.follows {
		kind = model.AskFollowerRemoved
	}
	return handOut(f.unsent, f.ask, kind, f.who, model.AskFollowerEventPayload{
		AskID: f.ask.ID, SessionID: f.session, By: f.who, ScopeArtifactID: f.scope,
	}, Event{facts: []*graphstore.Uncaused{f.facts}})
}

// QueueCaused names event as the cause of the change. It goes after the event in the queue.
func (f Following) QueueCaused(b *store.WriteBatch, event int64) {
	if f.facts != nil {
		graphstore.QueueCaused(b, *f.facts, event)
	}
}

// Follow makes the session a follower of the ask.
func Follow(ctx context.Context, u *Unsent, lock store.OwnerLock, id, session string, who model.Actor, at time.Time) (Following, error) {
	row, err := u.follower(ctx, lock, id, session)
	if err != nil {
		return Following{}, err
	}
	following := row.following(u, session, who, true)
	following.Changed = !row.held && graphstore.AddressFits(session)
	if !following.Changed {
		return following, nil
	}
	return following, u.queue(ctx, func(b *store.WriteBatch) error {
		var err error
		*following.facts, err = queueFollow(b, row.ask.ID, who, session, at, row.now)
		return err
	})
}

// FollowAuthor makes the session that wrote in an ask's thread its follower, and changes nothing
// for a person.
func FollowAuthor(ctx context.Context, u *Unsent, lock store.OwnerLock, id string, author model.Actor, at time.Time) (Following, error) {
	if author.Kind != "session" || author.ID == "" {
		return Following{}, nil
	}
	return Follow(ctx, u, lock, id, author.ID, author, at)
}

// Unfollow ends that the session follows the ask.
func Unfollow(ctx context.Context, u *Unsent, lock store.OwnerLock, id, session string, who model.Actor, at time.Time) (Following, error) {
	row, err := u.follower(ctx, lock, id, session)
	if err != nil || !row.held {
		return Following{}, err
	}
	following := row.following(u, session, who, false)
	following.facts.Tuples = []graphstore.UncausedTuple{{Tuple: followChange(row.ask.ID, session, false, who, at, graphstore.NoEvent)}}
	return following, nil
}

type followerRow struct {
	ask   Ask
	scope *string
	held  bool
	now   time.Time
}

func (r followerRow) following(u *Unsent, session string, who model.Actor, follows bool) Following {
	following := Following{Changed: true, unsent: u, ask: r.ask, session: session, who: who, follows: follows, facts: new(graphstore.Uncaused)}
	if r.scope != nil {
		following.scope = *r.scope
	}
	return following
}

const followFromTheAsk = `lateral (
			select newest.at as since
			from (
				select t.asserted, t.at from graph_tuples t
				where t.from_kind = 'ask' and t.from_id = a.id::text and t.kind = 'followed_by'
				  and t.to_kind = 'session' and t.to_id || '' = $2
				order by t.seq desc limit 1
			) newest
			where newest.asserted
		) f`

func (u *Unsent) follower(ctx context.Context, lock store.OwnerLock, id, session string) (followerRow, error) {
	if err := u.refusal(); err != nil {
		return followerRow{}, err
	}
	var row followerRow
	if err := u.writes.Tx().QueryRow(ctx, `
		select a.id::text, a.issue_key, a.artifact_id::text, `+refs.AskScopeColumn("a", "sp")+`::text,
		       f.since is not null, now()
		from asks a
		`+refs.AskScopeJoin("a", "sp")+`
		left join `+followFromTheAsk+` on true
		where a.id = $1::uuid
	`, id, session).Scan(&row.ask.ID, &row.ask.IssueKey, &row.ask.ArtifactID, &row.scope, &row.held, &row.now); err != nil {
		return followerRow{}, fmt.Errorf("read the follow of ask %q: %w", id, err)
	}
	if err := lock.Covers(u.writes.Tx(), ownerOf(row.ask)); err != nil {
		return followerRow{}, notLocked(id, err)
	}
	return row, nil
}

func queueFollow(b *store.WriteBatch, askID string, who model.Actor, session string, at, since time.Time) (graphstore.Uncaused, error) {
	arms, params, facts, err := graphstore.WriteArmsUncaused(1,
		[]graphstore.Node{graphstore.SessionNode(session, who, at, graphstore.NoEvent)})
	if err != nil {
		return graphstore.Uncaused{}, fmt.Errorf("follow ask %q: %w", askID, err)
	}
	store.QueueAsOwner(b, store.OwnerStatesDerivedGraph, func(b *store.WriteBatch) {
		b.Queue(fmt.Sprintf("record the session that follows ask %q", askID), "with "+arms+"\nselect count(*) from graph_nodes_written", params...)
	})
	facts.Tuples = []graphstore.UncausedTuple{{Tuple: followChange(askID, session, true, who, since, graphstore.NoEvent)}}
	return facts, nil
}

func FollowedBy(askID, sessionID string, asserted bool, who model.Actor, at time.Time, event int64) graphstore.Tuple {
	return graphstore.Tuple{
		FromKind: graphstore.KindAsk, FromID: askID, Kind: graphstore.LinkFollowedBy,
		ToKind: graphstore.KindSession, ToID: sessionID,
		At: at, Who: who, SourceEvent: event, Asserted: asserted,
	}
}

func followChange(askID, sessionID string, asserted bool, who model.Actor, at time.Time, event int64) graphstore.Tuple {
	relation := FollowedBy(askID, sessionID, asserted, who, at, event)
	relation.Changes = true
	return relation
}

// FollowersUnchecked are the sessions that follow the ask, the first to follow first.
func FollowersUnchecked(ctx context.Context, db store.Queryer, askID string) ([]model.AskFollower, error) {
	found, err := db.Query(ctx, followersOfEachStatement, []string{askID})
	if err != nil {
		return nil, fmt.Errorf("load ask followers: %w", err)
	}
	return collectFollowers(found)
}

func collectFollowers(found pgx.Rows) ([]model.AskFollower, error) {
	followers, err := pgx.CollectRows(found, func(row pgx.CollectableRow) (model.AskFollower, error) {
		_, follower, err := ScanFollower(row)
		return follower, err
	})
	if err != nil {
		return nil, fmt.Errorf("load ask followers: %w", err)
	}
	return followers, nil
}

// FollowersUnchecked is the function of that name on what the reads run on.
func (r *Reads) FollowersUnchecked(ctx context.Context, askID string) ([]model.AskFollower, error) {
	return FollowersUnchecked(ctx, r.db, askID)
}

// FollowersOfHeldUnchecked is FollowersUnchecked for an ask that may not be there. It fails with
// ErrNone then.
func (r *Reads) FollowersOfHeldUnchecked(ctx context.Context, askID string) ([]model.AskFollower, error) {
	if _, err := FactsUnchecked(ctx, r.db, askID); err != nil {
		return nil, err
	}
	return r.FollowersUnchecked(ctx, askID)
}

// QueueFollowersUnchecked is FollowersUnchecked in a batch.
func QueueFollowersUnchecked(b *pgx.Batch, askID string, followers *[]model.AskFollower) {
	b.Queue(followersOfEachStatement, []string{askID}).Query(func(found pgx.Rows) (err error) {
		*followers, err = collectFollowers(found)
		return err
	})
}

// FollowsUnchecked says whether the session follows the ask. It compares the session as an
// expression that no index holds, because a plan that starts at the session reads each ask that it
// ever followed.
func FollowsUnchecked(ctx context.Context, q store.Queryer, askID, session string) (follows bool, err error) {
	err = q.QueryRow(ctx, `select exists(select from asks a cross join `+followFromTheAsk+` where a.id = $1::uuid)`, askID, session).Scan(&follows)
	return follows, err
}

// ScanFollower reads the id of an ask and a session that follows it.
func ScanFollower(row pgx.Row) (string, model.AskFollower, error) {
	var askID string
	var follower model.AskFollower
	if err := row.Scan(&askID, &follower.SessionID, &follower.Since); err != nil {
		return "", model.AskFollower{}, fmt.Errorf("scan ask follower: %w", err)
	}
	return askID, follower, nil
}

var followersOfEachStatement = rows.FollowersOfUnchecked(`$1::text[]::uuid[]`)
