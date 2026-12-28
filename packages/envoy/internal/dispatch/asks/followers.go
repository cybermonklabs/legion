package asks

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Followed struct {
	Added    bool
	Uncaused graphstore.Uncaused
}

func Follow(ctx context.Context, tx pgx.Tx, askID, sessionID string, who model.Actor, at time.Time, event int64) (Followed, error) {
	var followed Followed
	var result followResult
	err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		var err error
		followed.Uncaused, err = queueFollow(b, askID, sessionID, who, at, nil, event, func(got followResult) error {
			result = got
			return nil
		})
		return err
	})
	if err != nil {
		return Followed{}, err
	}
	followed.Added = result.added
	if !result.marked {
		return followed, nil
	}
	relation := followChange(askID, sessionID, true, who, result.since, event)
	if event == graphstore.NoEvent {
		followed.Uncaused.Tuples = append(followed.Uncaused.Tuples, graphstore.UncausedTuple{Tuple: relation})
		return followed, nil
	}
	if err := graphstore.Write(ctx, tx, nil, []graphstore.Tuple{relation}); err != nil {
		return Followed{}, fmt.Errorf("state that a session follows ask %q: %w", askID, err)
	}
	return followed, nil
}

type followResult struct {
	added, marked bool
	since         time.Time
}

func queueFollow(b *store.WriteBatch, askID, sessionID string, who model.Actor, at time.Time, since *time.Time, event int64, read func(followResult) error) (graphstore.Uncaused, error) {
	var nodes []graphstore.Node
	fits := sessionID != "" && graphstore.AddressFits(sessionID)
	if fits {
		nodes = []graphstore.Node{graphstore.SessionNode(sessionID, who, at, event)}
	}
	var (
		arms   string
		params []any
		held   graphstore.Uncaused
		err    error
	)
	if event == graphstore.NoEvent {
		arms, params, held, err = graphstore.WriteArmsUncaused(1, nodes, nil, nil)
	} else {
		arms, params, err = graphstore.WriteArms(1, nodes, nil, nil)
	}
	if err != nil {
		return graphstore.Uncaused{}, fmt.Errorf("follow ask %q: %w", askID, err)
	}
	if arms != "" {
		store.QueueAsOwner(b, store.OwnerStatesDerivedGraph, func(b *store.WriteBatch) {
			b.Queue("record the session that follows", "with "+arms+"\nselect count(*) from graph_nodes_written", params...)
		})
	}
	b.Queue(fmt.Sprintf("follow ask %q", askID), `
		with followed as (
			insert into ask_followers (ask_id, session_id, node_kind, node_address, since)
			values ($1, $2,
				(select node.kind from graph_nodes node where $4 and node.kind = $3 and node.id = $1::uuid::text),
				(select node.id from graph_nodes node where $4 and node.kind = $3 and node.id = $1::uuid::text),
				coalesce($5::timestamptz, now()))
			on conflict (ask_id, session_id) do update -- kept for one release: follower-row-mark
				set node_kind = excluded.node_kind, node_address = excluded.node_address
				where ask_followers.node_kind is null and excluded.node_kind is not null
			returning xmax = 0 as added, node_kind is not null as marked, since
		)
		select coalesce((select added from followed), false), coalesce((select marked from followed), false),
			(select since from followed)`,
		askID, sessionID, graphstore.KindAsk, fits, since).QueryRow(func(row pgx.Row) error {
		var result followResult
		var stored *time.Time
		if err := row.Scan(&result.added, &result.marked, &stored); err != nil {
			return err
		}
		if stored != nil {
			result.since = *stored
		} else {
			result.marked = false
		}
		return read(result)
	})
	return held, nil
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

type PlannedFollow struct {
	askID, sessionID string
	who              model.Actor
	at               time.Time
	Added            bool
	marks            bool
	since            time.Time
	dated            bool
}

func PlanFollowNewAsk(askID string, author model.Actor, at time.Time) PlannedFollow {
	if author.Kind != "session" || author.ID == "" {
		return PlannedFollow{}
	}
	return PlannedFollow{
		askID: askID, sessionID: author.ID, who: author, at: at, Added: true,
		marks: graphstore.AddressFits(author.ID), since: at, dated: true,
	}
}

func PlanFollowAuthor(ctx context.Context, q store.Queryer, askID string, author model.Actor, at time.Time) (PlannedFollow, error) {
	if author.Kind != "session" || author.ID == "" {
		return PlannedFollow{}, nil
	}
	plan := PlannedFollow{askID: askID, sessionID: author.ID, who: author, at: at}
	var named, held, marked bool
	var since *time.Time
	var now time.Time
	if err := q.QueryRow(ctx, `
		select exists (select 1 from graph_nodes node where node.kind = $3 and node.id = $1::uuid::text),
		       f.ask_id is not null, coalesce(f.node_kind is not null, false), f.since, now()
		from (select 1) one
		left join ask_followers f on f.ask_id = $1::uuid and f.session_id = $2
	`, askID, author.ID, graphstore.KindAsk).Scan(&named, &held, &marked, &since, &now); err != nil {
		return PlannedFollow{}, fmt.Errorf("read the follow of ask %q: %w", askID, err)
	}
	plan.Added = !held
	if !graphstore.AddressFits(author.ID) || !named {
		return plan, nil
	}
	switch {
	case !held:
		plan.marks, plan.since = true, now
	// kept for one release: follower-row-mark
	case !marked && since != nil:
		plan.marks, plan.since = true, *since
	}
	return plan, nil
}

func (p PlannedFollow) Queue(b *store.WriteBatch, event int64) (graphstore.Uncaused, error) {
	if p.sessionID == "" {
		return graphstore.Uncaused{}, nil
	}
	var since *time.Time
	if p.dated {
		since = &p.since
	}
	held, err := queueFollow(b, p.askID, p.sessionID, p.who, p.at, since, event, func(got followResult) error {
		if got.marked != p.marks || got.marked && !got.since.Equal(p.since) {
			return fmt.Errorf("follow ask %q: the statement marked the follower row %t at %s, the plan read %t at %s",
				p.askID, got.marked, got.since, p.marks, p.since)
		}
		return nil
	})
	if err != nil || !p.marks {
		return held, err
	}
	relation := followChange(p.askID, p.sessionID, true, p.who, p.since, event)
	if event == graphstore.NoEvent {
		held.Tuples = append(held.Tuples, graphstore.UncausedTuple{Tuple: relation})
		return held, nil
	}
	graphstore.QueueWrite(b, nil, []graphstore.Tuple{relation})
	return held, nil
}

type Unfollowed struct {
	Removed  bool
	Uncaused graphstore.Uncaused
}

func Unfollow(ctx context.Context, tx pgx.Tx, askID, sessionID string, who model.Actor, at time.Time) (Unfollowed, error) {
	var marked bool
	err := tx.QueryRow(ctx, `
		delete from ask_followers where ask_id = $1 and session_id = $2
		returning node_kind is not null
	`, askID, sessionID).Scan(&marked)
	if errors.Is(err, pgx.ErrNoRows) {
		return Unfollowed{}, nil
	}
	if err != nil {
		return Unfollowed{}, fmt.Errorf("unfollow ask %q: %w", askID, err)
	}
	unfollowed := Unfollowed{Removed: true}
	if marked {
		retraction := followChange(askID, sessionID, false, who, at, graphstore.NoEvent)
		unfollowed.Uncaused.Tuples = []graphstore.UncausedTuple{{Tuple: retraction}}
	}
	return unfollowed, nil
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

func Followers(ctx context.Context, db store.Queryer, askID string) ([]model.AskFollower, error) {
	rows, err := db.Query(ctx, followersStatement, askID)
	if err != nil {
		return nil, fmt.Errorf("load followers of ask %q: %w", askID, err)
	}
	return scanFollowers(rows, askID)
}

func QueueFollowers(b *pgx.Batch, askID string, followers *[]model.AskFollower) {
	b.Queue(followersStatement, askID).Query(func(rows pgx.Rows) error {
		read, err := scanFollowers(rows, askID)
		if err != nil {
			return err
		}
		*followers = read
		return nil
	})
}

const followersStatement = `
		select session_id, since from ask_followers
		where ask_id = $1
		order by since, session_id
	`

const (
	followEntryOpened  = "ask.opened"
	followEntryRemoved = "ask.follower_removed"
)

// FollowEntry is an entry that made a session follow an ask or ended its follow, with the event that recorded it and the
// actor that wrote it.
type FollowEntry struct {
	Event int64
	Type  string
	At    time.Time
	By    model.Actor
}

var followEntriesStatement = `
	select entry.ask_id, entry.session_id, entry.id, entry.type, entry.created_at, entry.by
	from (` + asof.AskFollowEntries(`$1::uuid[]`) + `) entry
	order by entry.id`

// FollowEntries reads each session's entries on the asks, oldest first, by the ask's id and then the session's.
func FollowEntries(ctx context.Context, q store.Queryer, askIDs []string) (map[string]map[string][]FollowEntry, error) {
	rows, err := q.Query(ctx, followEntriesStatement, askIDs)
	if err != nil {
		return nil, fmt.Errorf("read what made the followers of the asks follow them: %w", err)
	}
	entries := map[string]map[string][]FollowEntry{}
	var askID, sessionID string
	var entry FollowEntry
	if _, err := pgx.ForEachRow(rows, []any{&askID, &sessionID, &entry.Event, &entry.Type, &entry.At, &entry.By}, func() error {
		if entries[askID] == nil {
			entries[askID] = map[string][]FollowEntry{}
		}
		entries[askID][sessionID] = append(entries[askID][sessionID], entry)
		entry.By = model.Actor{}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read what made the followers of the asks follow them: %w", err)
	}
	return entries, nil
}

// FollowAt is the part of a session's entries on an ask that its follow at the event through rests on: those after it last
// left.
func FollowAt(entries []FollowEntry, through int64) []FollowEntry {
	entries = entriesThrough(entries, through)
	left := -1
	for index, entry := range entries {
		if entry.Type == followEntryRemoved {
			left = index
		}
	}
	return entries[left+1:]
}

// NamedAt is the part of a session's entries on an ask that the list of its followers in the event through rests on: those
// of its follow at that event and, since the list always names who asked, the ask itself.
func NamedAt(entries []FollowEntry, through int64) []FollowEntry {
	follow := FollowAt(entries, through)
	if entries = entriesThrough(entries, through); len(follow) < len(entries) && entries[0].Type == followEntryOpened {
		return append([]FollowEntry{entries[0]}, follow...)
	}
	return follow
}

func entriesThrough(entries []FollowEntry, through int64) []FollowEntry {
	for index, entry := range entries {
		if entry.Event > through {
			return entries[:index]
		}
	}
	return entries
}

func scanFollowers(rows pgx.Rows, askID string) ([]model.AskFollower, error) {
	defer rows.Close()
	followers := []model.AskFollower{}
	for rows.Next() {
		var follower model.AskFollower
		if err := rows.Scan(&follower.SessionID, &follower.Since); err != nil {
			return nil, fmt.Errorf("scan follower of ask %q: %w", askID, err)
		}
		followers = append(followers, follower)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate followers of ask %q: %w", askID, err)
	}
	return followers, nil
}
