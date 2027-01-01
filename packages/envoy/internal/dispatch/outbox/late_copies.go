package outbox

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/subjectnames"
)

type lateCopyKey struct {
	event   int64
	session string
}

type lateCopy struct {
	subject    string
	unrecorded bool
	recipient  *eventRecipient
	delivered  []graphstore.Tuple
}

type lateCopies struct {
	store *store.Store
	mu    sync.Mutex
	kept  map[lateCopyKey]lateCopy
}

func (l *lateCopies) keep(events []*batchEvent, holds bool, updated []int64) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	at := time.Now()
	for _, event := range events {
		written := slices.Contains(updated, event.event.ID)
		for _, subject := range event.outcome.reached {
			if written && (holds || !slices.Contains(event.outcome.batched, subject)) {
				continue
			}
			session, ok := subjectnames.AgentSession(subject)
			if !ok {
				continue
			}
			key := lateCopyKey{event: event.event.ID, session: session}
			if _, held := l.kept[key]; held {
				continue
			}
			late := lateCopy{subject: subject}
			late.unrecorded = slices.ContainsFunc(event.outcome.unrecorded, func(left unrecordedCopy) bool { return left.subject == subject })
			for _, row := range event.outcome.recipients {
				if row.Kind == model.RecipientKindSession && row.Addressee == session {
					late.recipient = &row
				}
			}
			kind, id, delivers := deliveredItem(event.event)
			if delivers && graphstore.AddressFits(id) && graphstore.AddressFits(session) {
				late.delivered = []graphstore.Tuple{deliveredTo(kind, id, graphstore.KindSession, session, at, event.event.ID)}
			}
			l.kept[key] = late
		}
	}
}

func (o *Outbox) recordLateCopies(ctx context.Context) {
	if err := o.deps.late.record(ctx); err != nil && ctx.Err() == nil {
		slog.Error("dispatch outbox: name the sessions of late copies", "instance", o.instance, "error", err)
	}
}

func (l *lateCopies) record(ctx context.Context) error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	kept := maps.Clone(l.kept)
	l.mu.Unlock()
	if len(kept) == 0 {
		return nil
	}
	settled, err := l.nameSessions(ctx, kept)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, key := range settled {
		delete(l.kept, key)
	}
	return nil
}

func (l *lateCopies) nameSessions(ctx context.Context, kept map[lateCopyKey]lateCopy) ([]lateCopyKey, error) {
	ctx, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	ofEvent := map[int64][]lateCopyKey{}
	for key := range kept {
		ofEvent[key.event] = append(ofEvent[key.event], key)
	}
	tx, err := l.store.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `
		with published as materialized (
			select e.id from event_delivery e
			where e.id = any($1) and e.published_at is not null
			order by e.id offset 0
		), locked as materialized (
			select s.id, s.published_destinations, s.refused_destinations
			from published p
			cross join lateral event_delivery_lock(p.id) s
		)
		select k.id, l.id is null, l.published_destinations, array(select jsonb_object_keys(l.refused_destinations))
		from unnest($1::bigint[]) as k(id)
		left join locked l on l.id = k.id
		where l.id is not null or not exists (select from events e where e.id = k.id)
	`, slices.Collect(maps.Keys(ofEvent)))
	if err != nil {
		return nil, err
	}
	var settled []lateCopyKey
	var named []int64
	var subjects []string
	var delivered []graphstore.Tuple
	var listed, places []int64
	var sessions, reasons []string
	var follows []bool
	var event int64
	var gone bool
	var published, refused []string
	if _, err := pgx.ForEachRow(rows, []any{&event, &gone, &published, &refused}, func() error {
		recorded := recordedSetOf(published)
		for _, subject := range refused {
			recorded.add(subject)
		}
		for _, key := range ofEvent[event] {
			settled = append(settled, key)
			late := kept[key]
			if gone {
				continue
			}
			if row := late.recipient; row != nil {
				listed, places = append(listed, event), append(places, int64(row.Place))
				sessions, reasons = append(sessions, row.Addressee), append(reasons, row.Reason)
				follows = append(follows, row.Follows)
			}
			if recorded.has(late.subject) {
				continue
			}
			if !late.unrecorded {
				named, subjects = append(named, event), append(subjects, late.subject)
			}
			delivered = append(delivered, late.delivered...)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if len(named)+len(listed)+len(delivered) == 0 {
		return settled, nil
	}
	if _, err := tx.Exec(ctx, `
		with named as materialized (
			select n.event as id, array_agg(n.subject order by n.subject) as subjects
			from unnest($1::bigint[], $2::text[]) as n(event, subject)
			group by n.event
		), legacy as (
			update events e set published_destinations = e.published_destinations || n.subjects
			from named n
			where e.id = n.id and (select legacy_writes from event_delivery_rollout where one)
		)
		update event_delivery_state s set published_destinations = s.published_destinations || n.subjects
		from named n
		where s.id = n.id and not (select legacy_writes from event_delivery_rollout where one)
	`, named, subjects); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, insertRecipientRows(`(
			select $1::text as kind, named.*
			from unnest($2::bigint[], $3::text[], $4::text[], $5::bigint[], $6::boolean[]) as named(id, addressee, reason, place, follows_thread)
		) r
		join events e on e.id = r.id
		where `+model.PersonWordsSQL("e")+` or public.event_comment_id(e.type, e.payload) is not null`), model.RecipientKindSession, listed, sessions, reasons, places, follows); err != nil {
		return nil, err
	}
	if len(delivered) != 0 {
		if err := graphstore.Write(ctx, tx, nil, delivered); err != nil {
			return nil, err
		}
	}
	return settled, tx.Commit(ctx)
}
