package asks

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/rows"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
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
	plan := plannedFollow{askID: id, sessionID: session, who: who, at: at}
	if row.named && graphstore.AddressFits(session) {
		switch {
		case !row.held:
			plan.marks, plan.since = true, row.now
		// kept for one release: follower-row-mark
		case !row.marked && row.since != nil:
			plan.marks, plan.since = true, *row.since
		}
	}
	following := row.following(u, session, who, true)
	following.Changed = !row.held
	return following, u.queue(ctx, func(b *store.WriteBatch) error {
		var err error
		*following.facts, err = plan.queue(b)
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
	if row.marked {
		following.facts.Tuples = []graphstore.UncausedTuple{{Tuple: followChange(id, session, false, who, at, graphstore.NoEvent)}}
	}
	return following, u.queue(ctx, func(b *store.WriteBatch) error {
		b.Queue(fmt.Sprintf("unfollow ask %q", id), `delete from ask_followers where ask_id = $1 and session_id = $2`, id, session)
		return nil
	})
}

type followerRow struct {
	ask                 Ask
	scope               *string
	named, held, marked bool
	since               *time.Time
	now                 time.Time
}

func (r followerRow) following(u *Unsent, session string, who model.Actor, follows bool) Following {
	following := Following{Changed: true, unsent: u, ask: r.ask, session: session, who: who, follows: follows, facts: new(graphstore.Uncaused)}
	if r.scope != nil {
		following.scope = *r.scope
	}
	return following
}

func (u *Unsent) follower(ctx context.Context, lock store.OwnerLock, id, session string) (followerRow, error) {
	if err := u.refusal(); err != nil {
		return followerRow{}, err
	}
	var row followerRow
	if err := u.writes.Tx().QueryRow(ctx, `
		select a.id::text, a.issue_key, a.artifact_id::text, `+refs.AskScopeColumn("a", "sp")+`::text,
		       exists (select 1 from graph_nodes node where node.kind = $3 and node.id = a.id::text),
		       f.ask_id is not null, coalesce(f.node_kind is not null, false), f.since, now()
		from asks a
		`+refs.AskScopeJoin("a", "sp")+`
		left join ask_followers f on f.ask_id = a.id and f.session_id = $2
		where a.id = $1::uuid
	`, id, session, graphstore.KindAsk).Scan(&row.ask.ID, &row.ask.IssueKey, &row.ask.ArtifactID, &row.scope, &row.named, &row.held, &row.marked, &row.since, &row.now); err != nil {
		return followerRow{}, fmt.Errorf("read the follow of ask %q: %w", id, err)
	}
	if err := lock.Covers(u.writes.Tx(), ownerOf(row.ask)); err != nil {
		return followerRow{}, notLocked(id, err)
	}
	return row, nil
}

type plannedFollow struct {
	askID, sessionID string
	who              model.Actor
	at               time.Time
	marks            bool
	since            time.Time
	dated            bool
}

func planFollowNewAsk(askID string, author model.Actor, at time.Time) plannedFollow {
	if author.Kind != "session" || author.ID == "" {
		return plannedFollow{}
	}
	return plannedFollow{
		askID: askID, sessionID: author.ID, who: author, at: at,
		marks: graphstore.AddressFits(author.ID), since: at, dated: true,
	}
}

func (p plannedFollow) queue(b *store.WriteBatch) (graphstore.Uncaused, error) {
	if p.sessionID == "" {
		return graphstore.Uncaused{}, nil
	}
	var nodes []graphstore.Node
	fits := graphstore.AddressFits(p.sessionID)
	if fits {
		nodes = []graphstore.Node{graphstore.SessionNode(p.sessionID, p.who, p.at, graphstore.NoEvent)}
	}
	arms, params, facts, err := graphstore.WriteArmsUncaused(6, nodes, nil, nil)
	if err != nil {
		return graphstore.Uncaused{}, fmt.Errorf("follow ask %q: %w", p.askID, err)
	}
	if arms != "" {
		arms = ",\n" + arms
	}
	var since *time.Time
	if p.dated {
		since = &p.since
	}
	b.Queue(fmt.Sprintf("follow ask %q", p.askID), `
		with followed as (
			insert into ask_followers (ask_id, session_id, node_kind, node_address, since)
			values ($1, $2,
				(select node.kind from graph_nodes node where $4 and node.kind = $3 and node.id = $1::uuid::text),
				(select node.id from graph_nodes node where $4 and node.kind = $3 and node.id = $1::uuid::text),
				coalesce($5::timestamptz, now()))
			on conflict (ask_id, session_id) do update -- kept for one release: follower-row-mark
				set node_kind = excluded.node_kind, node_address = excluded.node_address
				where ask_followers.node_kind is null and excluded.node_kind is not null
			returning node_kind is not null as marked, since
		)`+arms+`
		select coalesce((select marked from followed), false), (select since from followed)`,
		append([]any{p.askID, p.sessionID, graphstore.KindAsk, fits, since}, params...)...).QueryRow(func(row pgx.Row) error {
		var marked bool
		var stored *time.Time
		if err := row.Scan(&marked, &stored); err != nil {
			return err
		}
		if marked != p.marks || marked && !stored.Equal(p.since) {
			return fmt.Errorf("follow ask %q: the statement marked the follower row %t at %v, the plan read %t at %s",
				p.askID, marked, stored, p.marks, p.since)
		}
		return nil
	})
	if p.marks {
		facts.Tuples = append(facts.Tuples, graphstore.UncausedTuple{
			Tuple: followChange(p.askID, p.sessionID, true, p.who, p.since, graphstore.NoEvent),
		})
	}
	return facts, nil
}

func FollowedBy(askID, sessionID string, asserted bool, who model.Actor, at time.Time, event int64) graphstore.Tuple {
	return graphstore.Tuple{
		FromKind: graphstore.KindAsk, FromID: askID, Kind: graphstore.TupleFollowedBy,
		ToKind: graphstore.KindSession, ToID: sessionID,
		At: at, Who: who, SourceEvent: event, Asserted: asserted,
	}
}

func followChange(askID, sessionID string, asserted bool, who model.Actor, at time.Time, event int64) graphstore.Tuple {
	relation := FollowedBy(askID, sessionID, asserted, who, at, event)
	relation.Changes = true
	return relation
}

// kept for one release: catch-up
func CatchUpFollower(ctx context.Context, tx pgx.Tx, askID, sessionID string, added bool, who model.Actor, at time.Time, event int64) (bool, error) {
	if !graphstore.AddressFits(sessionID) {
		return false, nil
	}
	if added {
		var since time.Time
		err := tx.QueryRow(ctx, `
			update ask_followers f set node_kind = $3, node_address = $1::uuid::text
			where f.ask_id = $1 and f.session_id = $2 and f.node_kind is null
			  and exists (select 1 from graph_nodes node where node.kind = $3 and node.id = $1::uuid::text)
			returning f.since
		`, askID, sessionID, graphstore.KindAsk).Scan(&since)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("mark the follow of ask %q: %w", askID, err)
		}
		nodes := []graphstore.Node{graphstore.SessionNode(sessionID, who, since, event)}
		if err := graphstore.Write(ctx, tx, nodes, []graphstore.Tuple{FollowedBy(askID, sessionID, true, who, since, event)}); err != nil {
			return false, fmt.Errorf("state that a session follows ask %q: %w", askID, err)
		}
		return true, nil
	}
	var gone, asserted bool
	if err := tx.QueryRow(ctx, `
		select not exists (select 1 from ask_followers where ask_id = $1 and session_id = $2),
		       coalesce((select t.asserted from graph_tuples t
		                 where t.from_kind = $3 and t.from_id = $1::uuid::text and t.kind = $4
		                   and t.to_kind = $5 and t.to_id = $2
		                 order by t.seq desc limit 1), false)
	`, askID, sessionID, graphstore.KindAsk, graphstore.TupleFollowedBy, graphstore.KindSession).Scan(&gone, &asserted); err != nil {
		return false, fmt.Errorf("read the unfollow of ask %q: %w", askID, err)
	}
	if !gone || !asserted {
		return false, nil
	}
	if err := graphstore.Write(ctx, tx, nil, []graphstore.Tuple{FollowedBy(askID, sessionID, false, who, at, event)}); err != nil {
		return false, fmt.Errorf("state that a session no longer follows ask %q: %w", askID, err)
	}
	return true, nil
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

// FollowsUnchecked says whether the session follows the ask.
func FollowsUnchecked(ctx context.Context, q store.Queryer, askID, session string) (follows bool, err error) {
	err = q.QueryRow(ctx, `select exists(select from ask_followers where ask_id = $1::uuid and session_id = $2)`, askID, session).Scan(&follows)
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

// FollowersOfEachUnchecked are the sessions that follow each of the asks, the first to follow first.
func FollowersOfEachUnchecked(ctx context.Context, q store.Queryer, ids []string) (map[string][]model.AskFollower, error) {
	followers := make(map[string][]model.AskFollower, len(ids))
	if len(ids) == 0 {
		return followers, nil
	}
	found, err := q.Query(ctx, followersOfEachStatement, ids)
	if err != nil {
		return nil, fmt.Errorf("load ask followers: %w", err)
	}
	defer found.Close()
	return followers, giveEach(found, "ask followers", ScanFollower, followers)
}

var followersOfEachStatement = rows.FollowersOfUnchecked(`$1::text[]::uuid[]`)
