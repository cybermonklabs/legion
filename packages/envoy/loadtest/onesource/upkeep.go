package onesource

import (
	"cmp"
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	owesUpkeep = "the servers' upkeep of the search"
	dropsOlder = 20270101114500
)

// ErrUnkept says that a search on this database does not run as in production, or that its writes do work that
// production no longer has.
var ErrUnkept = Refuse("the servers never began their own upkeep of the search, or never removed the older one, so nothing is measured here")

type upkeep struct {
	none  bool
	since *time.Time
	older bool
}

func (u upkeep) whole() bool { return u.none || u.since != nil && !u.older }

func upkeepOf(ctx context.Context, db *pgx.Conn) (now upkeep, err error) {
	there, err := column(ctx, db, `select 'yes' where to_regclass('public.search_upkeep_state') is not null`)
	if err == nil && len(there) > 0 {
		err = db.QueryRow(ctx, `select (select activated_at from public.search_upkeep_state where id),
			to_regclass('public.embedding_issue_sources') is not null and exists (select from public.schema_migrations where version = $1)`, dropsOlder).Scan(&now.since, &now.older)
	}
	if err != nil {
		return upkeep{}, Fail(owesUpkeep, err)
	}
	now.none = len(there) == 0
	return now, nil
}

// Upkept waits until the servers keep the search of a database up by themselves. That begins once a worker has counted
// each window and each issue, which Dispatch's guide wants before a newer release runs. A later release (from migration
// 20270101114500 on) then removes what did that work before, which each write still pays for until it is gone. Both are the
// work of a worker that runs. Upkept says what it finds first and last, and gives false where the time ends before.
func Upkept(ctx context.Context, log *Log, db *pgx.Conn, within, every time.Duration) (whole bool, err error) {
	for began, looks := time.Now(), 0; ; looks++ {
		now, err := upkeepOf(ctx, db)
		if err != nil {
			return false, err
		}
		waited := time.Since(began)
		last := now.whole() || waited >= within
		if looks == 0 || last {
			fields := []Field{Yes("this_build_has_it", !now.none), Yes("has_begun", now.since != nil), Yes("the_older_one_still_stands", now.older), Millis("waited", waited), Millis("at_most", within)}
			if now.since != nil {
				fields = append(fields, At("since", *now.since))
			}
			log.Say(owesUpkeep, fields...)
		}
		if last {
			return now.whole(), nil
		}
		if err := pause(ctx, every); err != nil {
			return false, err
		}
	}
}

type settling struct {
	Range   int64
	Whole   bool
	Wait    IndexWait
	Upkept  time.Duration
	Owing   func(context.Context) ([]string, error)
	Dropped []string
}

func (s settling) end(ctx context.Context, log *Log, db *pgx.Conn) (keys []string, err error) {
	if s.Whole {
		owes, err := seeding(ctx, db)
		if err != nil {
			return nil, err
		}
		if owes {
			return nil, stop{error: Refuse("the old events of this clone have no delivery yet, and hours of it would go by until they had one")}
		}
	}
	if err := Deliver(ctx, log, db.Config(), s.Range); err != nil {
		return nil, err
	}
	if err := Searched(ctx, log, db, searchedStill, searchedEvery); err != nil {
		return nil, err
	}
	if err := Indexed(ctx, log, db, s.Wait); err != nil {
		return nil, err
	}
	if err := Built(ctx, log, db, builtStill, searchedEvery, s.Owing, s.Dropped...); err != nil {
		return nil, err
	}
	whole, err := Upkept(ctx, log, db, cmp.Or(s.Upkept, upkeptWithin), searchedEvery)
	if err != nil {
		return nil, err
	}
	if !whole {
		return nil, ErrUnkept
	}
	if err := Meanings(ctx, log, db, s.Whole); err != nil {
		return nil, err
	}
	if keys, err = KeysEnded(ctx, log, db); err != nil {
		return nil, err
	}
	return keys, log.searches(ctx, db)
}

// Meanings says whether the fill of the copies of the vectors is done or paused. Hours that count are refused
// while it is neither, since it would run in them.
func Meanings(ctx context.Context, log *Log, db *pgx.Conn, counts bool) error {
	const step = "the fill of the copies of the vectors"
	var there, done, paused bool
	err := db.QueryRow(ctx, `select to_regclass('public.meaning_vectors_fill') is not null`).Scan(&there)
	if err == nil && there {
		err = db.QueryRow(ctx, `select done, paused from public.meaning_vectors_fill where singleton`).Scan(&done, &paused)
	}
	if err != nil {
		return Fail(step, err)
	}
	if !there {
		return nil
	}
	log.Say(step, Yes("done", done), Yes("paused", paused))
	if counts && !done && !paused {
		return Refuse("the fill of the copies of the vectors would run in the hours that count, so somebody has to pause it first")
	}
	return nil
}
