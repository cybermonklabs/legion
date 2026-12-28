package store

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// The list of a session's projects only says which sessions are worth a look: the projects of a person's token and of a
// token of several projects stand in it too, and neither gives a session its project.
const sessionsToPlace = `
	select coalesce(array_agg(held.id order by held.id), '{}') from public.agent_sessions held
	where held.ctid >= $1::tid and held.ctid < $2::tid and held.project_key is null
		and exists (select from public.projects known where known.key = any(held.target_project_keys))`

const laterEntriesOfSession = `
	select e.created_at, e.id, e.actor ->> 'project' as project from public.events e
	where e.actor ->> 'kind' = 'session' and e.actor ->> 'id' = given.session
		and e.created_at >= coalesce(given.at, '-infinity') and (e.created_at, e.id) > (coalesce(given.at, '-infinity'), given.entry)`

// The index of a session's entries is in the order of their time, so that order finds the earliest without reading them all.
const findSessionPlaces = `
	with given as (
		select named.* from unnest($1::text[], $2::timestamptz[], $3::bigint[]) named (session, at, entry)
		join public.agent_sessions unplaced on unplaced.id = named.session and unplaced.project_key is null
	)
	select given.session, noted.project, rest.created_at, coalesce(rest.id, 0)
	from given
	left join lateral (
		select known.key as project
		from (` + laterEntriesOfSession + ` order by e.created_at, e.id limit $4) page
		join public.projects known on known.key = page.project
		order by page.created_at, page.id limit 1
	) noted on true
	left join lateral (` + laterEntriesOfSession + ` and noted.project is null
		order by e.created_at, e.id offset $4 - 1 limit 1
	) rest on true
	where noted.project is not null or rest.created_at is not null
	order by given.session`

// A use can place a session after the read above, and its project stays.
const placeFoundSessions = `
	with held as materialized (
		select session.id, named.project from public.agent_sessions session
		join unnest($1::text[], $2::text[]) named (id, project) on named.id = session.id
		where session.project_key is null order by session.id for no key update of session
	)
	update public.agent_sessions session set project_key = held.project, placed_by_broker = true
	from held where session.id = held.id and session.project_key is null`

// A row from before the release does not know whether a credential without a list used the session, and unknown counts as
// used by one. Such a session is taken as used with lists alone. A use that says otherwise, before this or later, stays.
const settleUsedWithoutList = `
	update public.agent_sessions set used_without_list = false
	where ctid >= $1::tid and ctid < $2::tid and used_without_list is null`

const sessionsWithoutProject = `
	select count(*), count(*) filter (where exists (
		select from public.events e where e.actor ->> 'kind' = 'session' and e.actor ->> 'id' = held.id
			and e.created_at > now() - interval '30 days'))
	from public.agent_sessions held where held.project_key is null`

const sessionPageEntries = int64(256)

type sessionPlace struct {
	Session string
	At      *time.Time
	Entry   int64
}

// PlaceSessions gives each of sessions that has a row and no project the project of its earliest entry in the event log
// that notes one which exists. Only a broker's token of exactly one project notes one, and that token gives a session its
// project at a use too. A session whose entries note none stays without.
//
// It reads a session's entries in pages, each in a transaction with the limits of a key fill's batch, so no number of
// entries that note nothing stops it. around runs before and after each transaction, and nil adds nothing.
func (s *Store) PlaceSessions(ctx context.Context, sessions []string, around aroundBatch) error {
	if around == nil {
		around = func(_ context.Context, batch func() (bool, error)) (bool, error) { return batch() }
	}
	waiting := make([]sessionPlace, len(sessions))
	for index, session := range sessions {
		waiting[index].Session = session
	}
	batch, page, held := int(keyFillRows), sessionPageEntries, heldRow(0)
	for len(waiting) != 0 {
		size := min(batch, len(waiting))
		var unfinished []sessionPlace
		_, err := around(ctx, func() (bool, error) {
			return false, s.fillBriefly(ctx, func(tx pgx.Tx) (err error) {
				if _, err := tx.Exec(ctx, keyFillTableSetting("agent_sessions")+"; "+keyFillLockSetting); err != nil {
					return err
				}
				unfinished, err = placeSessionsIn(ctx, tx, waiting[:size], page)
				return err
			})
		})
		switch {
		case err == nil:
			waiting = append(unfinished, waiting[size:]...)
			batch, page, held = min(2*batch, int(keyFillRows)), min(2*page, sessionPageEntries), 0
			continue
		case ctx.Err() != nil:
			return ctx.Err()
		case !ReadSQLState(err).Is(keyFillRanOut...):
			return err
		case size > 1:
			batch = size / 2
		case page > 1:
			page /= 2
		case !held.again(err):
			return unfinishedRow("agent_sessions", fmt.Sprintf("%q", waiting[0].Session), err)
		}
		if err := s.clk().Sleep(ctx, keyFillPause); err != nil {
			return err
		}
	}
	return nil
}

func placeSessionsIn(ctx context.Context, tx pgx.Tx, from []sessionPlace, page int64) ([]sessionPlace, error) {
	sessions, at, entries := make([]string, len(from)), make([]*time.Time, len(from)), make([]int64, len(from))
	for index, place := range from {
		sessions[index], at[index], entries[index] = place.Session, place.At, place.Entry
	}
	rows, err := tx.Query(ctx, findSessionPlaces, sessions, at, entries, page)
	if err != nil {
		return nil, err
	}
	var unfinished []sessionPlace
	var found, projects []string
	var read sessionPlace
	var project *string
	if _, err := pgx.ForEachRow(rows, []any{&read.Session, &project, &read.At, &read.Entry}, func() error {
		if project == nil {
			unfinished = append(unfinished, read)
		} else {
			found, projects = append(found, read.Session), append(projects, *project)
		}
		return nil
	}); err != nil || len(found) == 0 {
		return unfinished, err
	}
	_, err = tx.Exec(ctx, placeFoundSessions, found, projects)
	return unfinished, err
}

type sessionPlacing struct {
	waiting []string
	looked  map[string]bool
}

func (p *sessionPlacing) take(candidates []string) int64 {
	p.waiting = slices.DeleteFunc(candidates, func(session string) bool { return p.looked[session] })
	return int64(len(p.waiting))
}

func (p *sessionPlacing) place(ctx context.Context, s *Store, around aroundBatch) error {
	if err := s.PlaceSessions(ctx, p.waiting, around); err != nil {
		return err
	}
	for _, session := range p.waiting {
		p.looked[session] = true
	}
	p.waiting = nil
	return nil
}

func (s *Store) logSessionsWithoutProject(ctx context.Context, log *slog.Logger) {
	var sessions, recent int64
	if err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local transaction_timeout = 0; set local statement_timeout = '1min'`); err != nil {
			return err
		}
		return tx.QueryRow(ctx, sessionsWithoutProject).Scan(&sessions, &recent)
	}); err != nil {
		log.Warn("dispatch: the key fill could not count the sessions that stay without a project", "error", err)
		return
	}
	log.Info("dispatch: the key fill leaves sessions without a project", "sessions", sessions, "wrote_in_the_last_30_days", recent)
}
