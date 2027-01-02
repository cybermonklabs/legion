package onesource

import (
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

func upkeptHere(ctx context.Context, log *Log, db *pgx.Conn) error {
	whole, err := Upkept(ctx, log, db, upkeptWithin, searchedEvery)
	if err == nil && !whole {
		return ErrUnkept
	}
	return err
}
