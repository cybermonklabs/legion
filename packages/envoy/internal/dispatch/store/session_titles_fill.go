package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/poolguard"
)

const SessionTitlesFillBatch = 1000

const fillSessionTitlesCursorQuery = `select session_id from session_titles_backfill for update`

const fillSessionTitlesBatchQuery = `
	with batch as (
		select distinct e.actor->>'id' as session_id
		  from events e
		 where e.actor->>'kind' = 'session' and e.actor->>'id' > $1
		 order by 1
		 limit $2
	), latest as (
		select b.session_id, t.title, t.created_at, t.actor
		  from batch b
		 cross join lateral (
			select e.actor->'origin'->>'session_title' as title, e.created_at, e.actor
			  from events e
			 where e.actor->>'kind' = 'session' and e.actor->>'id' = b.session_id
			   and nullif(e.actor->'origin'->>'session_title', '') is not null
			 order by e.created_at desc, e.id
			 limit 1
		 ) t
	), filled as (
		insert into session_titles (session_id, title, titled_at, writer_actor)
		select session_id, title, created_at, actor from latest
		on conflict (session_id) do update
		   set title = excluded.title, titled_at = excluded.titled_at, writer_actor = excluded.writer_actor
		 where excluded.titled_at > session_titles.titled_at
		    or (session_titles.writer_actor is null and excluded.titled_at = session_titles.titled_at
		        and excluded.title = session_titles.title)
		returning 1
	)
	select (select count(*) from filled), (select max(session_id) from batch)
`

const sessionTitleWritersOfEvents = `
	with sources as materialized (
		select title.ctid as row_place, title.session_id, title.title, title.titled_at, source.actor
		from public.session_titles title
		cross join lateral (
			select event.actor
			from public.events event
			where event.actor->>'kind' = 'session' and event.actor->>'id' = title.session_id
				and event.created_at = title.titled_at
				and event.actor->'origin'->>'session_title' = title.title
			order by event.id
			limit 1
		) source
		where title.ctid >= $1::tid and title.ctid < $2::tid and title.writer_actor is null
	), changed as (
		update public.session_titles title set writer_actor = source.actor
		from sources source
		where title.ctid = source.row_place and title.writer_actor is null
			and title.session_id = source.session_id and title.title = source.title and title.titled_at = source.titled_at
		returning 1
	)
	select count(*) from changed
`

func (s *Store) FillSessionTitles(ctx context.Context) (int64, error) {
	var written, batches int64
	for {
		rows, finished, err := s.fillSessionTitlesBatch(ctx)
		if err != nil {
			return written, err
		}
		written += rows
		if finished {
			if batches > 0 {
				slog.Info("dispatch: session_titles fill finished", "rows", written, "batches", batches)
			}
			return written, nil
		}
		batches++
		slog.Info("dispatch: session_titles fill committed a batch", "rows", rows, "written", written, "batches", batches)
	}
}

func (s *Store) fillSessionTitlesBatch(ctx context.Context) (int64, bool, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("begin a session_titles fill batch: %w", err)
	}
	defer tx.Rollback(ctx)
	var cursor string
	if err := tx.QueryRow(ctx, fillSessionTitlesCursorQuery).Scan(&cursor); errors.Is(err, pgx.ErrNoRows) {
		return 0, true, nil
	} else if err != nil {
		return 0, false, fmt.Errorf("read the session_titles fill's progress: %w", err)
	}
	var written int64
	var last *string
	if err := tx.QueryRow(ctx, fillSessionTitlesBatchQuery, cursor, SessionTitlesFillBatch).Scan(&written, &last); err != nil {
		return 0, false, fmt.Errorf("fill a batch of session_titles: %w", err)
	}
	if last == nil {
		if _, err := tx.Exec(ctx, `delete from session_titles_backfill`); err != nil {
			return 0, false, fmt.Errorf("finish the session_titles fill: %w", err)
		}
	} else if _, err := tx.Exec(ctx, `update session_titles_backfill set session_id = $1`, *last); err != nil {
		return 0, false, fmt.Errorf("move the session_titles fill's cursor: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, fmt.Errorf("commit a session_titles fill batch: %w", err)
	}
	return written, last == nil, nil
}
