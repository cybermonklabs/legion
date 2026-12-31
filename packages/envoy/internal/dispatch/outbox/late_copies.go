package outbox

import (
	"context"
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

type lateCopyKey struct {
	event   int64
	session string
}

type lateCopy struct {
	subject   string
	delivered []graphstore.Tuple
}

type lateCopies struct {
	store *store.Store
	mu    sync.Mutex
	kept  map[lateCopyKey]lateCopy
}

func (l *lateCopies) keep(events []*batchEvent) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	at := time.Now()
	for _, event := range events {
		kind, id, delivers := deliveredItem(event.event)
		for _, subject := range event.outcome.reached {
			session, ok := subjectnames.AgentSession(subject)
			if !ok {
				continue
			}
			key := lateCopyKey{event: event.event.ID, session: session}
			if _, held := l.kept[key]; held {
				continue
			}
			late := lateCopy{subject: subject}
			if delivers && graphstore.AddressFits(id) && graphstore.AddressFits(session) {
				late.delivered = []graphstore.Tuple{deliveredTo(kind, id, graphstore.KindSession, session, at, event.event.ID)}
			}
			l.kept[key] = late
		}
	}
}

func namesSessionSQL(subjects, session string) string {
	return `exists (select from unnest(` + subjects + `) as d(subject) where ` + subjectnames.AgentSessionSQL("d.subject") + ` = ` + session + `)`
}

var nameLateCopiesSQL = `
	with kept as (
		select * from unnest($1::bigint[], $2::text[], $3::text[]) as k(event, session, subject)
	), published as materialized (
		select e.id, e.published_destinations, e.refused_destinations
		from events e
		where e.id = any($1) and e.published_at is not null
		order by e.id
		for no key update
	), late as (
		select k.event, k.session, k.subject
		from kept k
		join published p on p.id = k.event
		where not ` + namesSessionSQL("p.published_destinations", "k.session") + `
		  and not exists (
			select from jsonb_object_keys(p.refused_destinations) as r(subject)
			where case when starts_with(r.subject, '` + contracts.AgentTopicPrefix + `')
				then r.subject = '` + contracts.AgentTopicPrefix + `' || k.session
				else ` + subjectnames.AgentSessionSQL("r.subject") + ` = k.session end
		  )
	), named as (
		update events e set published_destinations = e.published_destinations || array(
			select l.subject from late l where l.event = e.id order by l.subject
		)
		where e.id in (select event from late)
	)
	select k.event, k.session, l.event is not null,
		e.id is null or e.published_at is not null or ` + namesSessionSQL("e.published_destinations", "k.session") + `
	from kept k
	left join events e on e.id = k.event
	left join late l on l.event = k.event and l.session = k.session
`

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
	events := make([]int64, 0, len(kept))
	sessions := make([]string, 0, len(kept))
	subjects := make([]string, 0, len(kept))
	for key, late := range kept {
		events, sessions, subjects = append(events, key.event), append(sessions, key.session), append(subjects, late.subject)
	}
	tx, err := l.store.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, nameLateCopiesSQL, events, sessions, subjects)
	if err != nil {
		return nil, err
	}
	var settled []lateCopyKey
	var delivered []graphstore.Tuple
	var key lateCopyKey
	var added, done bool
	if _, err := pgx.ForEachRow(rows, []any{&key.event, &key.session, &added, &done}, func() error {
		if added {
			delivered = append(delivered, kept[key].delivered...)
		}
		if done {
			settled = append(settled, key)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if len(delivered) != 0 {
		if err := graphstore.Write(ctx, tx, nil, delivered); err != nil {
			return nil, err
		}
	}
	return settled, tx.Commit(ctx)
}
