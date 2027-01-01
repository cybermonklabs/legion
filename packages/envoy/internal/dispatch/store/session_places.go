package store

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

const sessionsToPlace = `
	select coalesce(array_agg(held.id order by held.id), '{}') from public.agent_sessions held
	where held.ctid >= $1::tid and held.ctid < $2::tid and held.project_key is null
		and exists (select from public.projects known where known.key = any(held.target_project_keys))`

const laterEntriesOfSession = `
	select e.created_at, e.id, e.actor ->> 'project' as project from public.events e
	where e.actor ->> 'kind' = 'session' and e.actor ->> 'id' = given.session
		and e.created_at >= coalesce(given.at, '-infinity') and (e.created_at, e.id) > (coalesce(given.at, '-infinity'), given.entry)`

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

const placeFoundSessions = `
	with held as materialized (
		select session.id, named.project from public.agent_sessions session
		join unnest($1::text[], $2::text[]) named (id, project) on named.id = session.id
		where session.project_key is null order by session.id for no key update of session
	)
	update public.agent_sessions session set project_key = held.project, placed_by_broker = true
	from held where session.id = held.id and session.project_key is null`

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
// project at a use too, so the entry proves what a use of that token would. An entry's target_project_keys proves nothing
// by itself: it also lists the projects of a person's token and of a token of several projects, and those that a token
// has lost. A session whose entries note none stays without.
//
// It reads a session's entries in pages, each in a transaction with the limits of a key fill's batch, so no number of
// entries that note nothing stops it. around runs before and after each transaction, guard checks what each one writes,
// and nil adds nothing.
func (s *Store) PlaceSessions(ctx context.Context, sessions []string, around aroundBatch, guard *keyFillGuard) error {
	if around == nil {
		around = func(_ context.Context, batch func() (bool, error)) (bool, error) { return batch() }
	}
	waiting := make([]sessionPlace, len(sessions))
	for index, session := range sessions {
		waiting[index].Session = session
	}
	batch, page, tries := int(keyFillRows), sessionPageEntries, rowTries{}
	for len(waiting) != 0 {
		size := min(batch, len(waiting))
		var unfinished []sessionPlace
		var ran time.Duration
		_, err := around(ctx, func() (bool, error) {
			began := time.Now()
			defer func() { ran = time.Since(began) }()
			return false, s.fillBriefly(ctx, guard, func(tx pgx.Tx) (err error) {
				if _, err := tx.Exec(ctx, keyFillTableSetting("agent_sessions")+"; "+keyFillLockSetting); err != nil {
					return err
				}
				var placed int64
				unfinished, placed, err = placeSessionsIn(ctx, tx, waiting[:size], page)
				if guard != nil {
					guard.changed = placed
				}
				return err
			})
		})
		switch {
		case err == nil:
			waiting = append(unfinished, waiting[size:]...)
			batch, page, tries = min(2*batch, int(keyFillRows)), min(2*page, sessionPageEntries), rowTries{}
			continue
		case stopsKeyFill(err):
			return err
		case ctx.Err() != nil:
			return ctx.Err()
		case !ReadSQLState(err).Is(keyFillRanOut...):
			return err
		case size > 1:
			batch = size / 2
		case page > 1:
			page /= 2
		case !tries.again(err):
			return unfinishedRow("agent_sessions", s.rowWithID(ctx, "agent_sessions", waiting[0].Session), 0, ran, err)
		}
		if err := s.clk().Sleep(ctx, keyFillPause); err != nil {
			return err
		}
	}
	return nil
}

// readSessionPlaces reads the next page of entries of each session: found are the sessions of which it notes a project, with
// projects, and unfinished those that have more entries.
func readSessionPlaces(ctx context.Context, q Queryer, from []sessionPlace, page int64) (found, projects []string, unfinished []sessionPlace, err error) {
	sessions, at, entries := make([]string, len(from)), make([]*time.Time, len(from)), make([]int64, len(from))
	for index, place := range from {
		sessions[index], at[index], entries[index] = place.Session, place.At, place.Entry
	}
	rows, err := q.Query(ctx, findSessionPlaces, sessions, at, entries, page)
	if err != nil {
		return nil, nil, nil, err
	}
	var read sessionPlace
	var project *string
	_, err = pgx.ForEachRow(rows, []any{&read.Session, &project, &read.At, &read.Entry}, func() error {
		if project == nil {
			unfinished = append(unfinished, read)
		} else {
			found, projects = append(found, read.Session), append(projects, *project)
		}
		return nil
	})
	return found, projects, unfinished, err
}

func placeSessionsIn(ctx context.Context, tx pgx.Tx, from []sessionPlace, page int64) (unfinished []sessionPlace, placed int64, err error) {
	if err := prepareBounded(ctx, tx, findSessionPlaces); err != nil {
		return nil, 0, err
	}
	found, projects, unfinished, err := readSessionPlaces(ctx, tx, from, page)
	if err != nil || len(found) == 0 {
		return unfinished, 0, err
	}
	if err := prepareBounded(ctx, tx, placeFoundSessions); err != nil {
		return nil, 0, err
	}
	written, err := tx.Exec(ctx, placeFoundSessions, found, projects)
	return unfinished, written.RowsAffected(), err
}

type sessionPlacing struct {
	waiting []string
	looked  map[string]bool
}

func (p *sessionPlacing) take(candidates []string) int64 {
	p.waiting = slices.DeleteFunc(candidates, func(session string) bool { return p.looked[session] })
	return int64(len(p.waiting))
}

func (p *sessionPlacing) place(ctx context.Context, s *Store, fill keyFill) error {
	guard := sessionPlacesGuard()
	guard.turn = fill.turn
	if err := s.PlaceSessions(ctx, p.waiting, fill.around, &guard); err != nil {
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
