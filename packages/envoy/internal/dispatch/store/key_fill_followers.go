package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

type followerPlace struct {
	sources, waiting []string
	last             string
}

const beforeEveryID = "00000000-0000-0000-0000-000000000000"

func (place *followerPlace) turn() {
	next := min(len(place.waiting), int(keyFillRows))
	place.sources, place.waiting, place.last = place.waiting[:next:next], place.waiting[next:], beforeEveryID
}

const keyFillTimeUsed = `select (extract(epoch from clock_timestamp() - transaction_timestamp())
	/ extract(epoch from current_setting('transaction_timeout')::interval))::float8`

func (s *Store) fillFollowers(ctx context.Context, fill keyFill, guard *keyFillGuard, progress string, follow followerStatements, changed []string, passed string) error {
	attempt := fill.around
	if attempt == nil {
		attempt = func(_ context.Context, batch func() (bool, error)) (bool, error) { return batch() }
	}
	place := followerPlace{waiting: changed}
	place.turn()
	rows, onePage, tries := int64(1), false, rowTries{}
	for len(place.sources) != 0 {
		var reached followerPlace
		var size int64
		var page []string
		var ran time.Duration
		_, err := attempt(ctx, func() (bool, error) {
			reached, size = place, rows
			began := time.Now()
			defer func() { ran = time.Since(began) }()
			return false, s.fillBriefly(ctx, guard, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, keyFillTableSetting(fill.table)); err != nil {
					return err
				}
				filled, used := 0, 0.0
				for room := true; room && len(reached.sources) != 0; {
					if err := prepareBounded(ctx, tx, follow.next); err != nil {
						return err
					}
					if err := tx.QueryRow(ctx, follow.next, reached.sources, passed, reached.last, size).Scan(&page); err != nil {
						return err
					}
					if len(page) == 0 {
						reached.turn()
						continue
					}
					var stale, strayed int64
					var given []string
					if err := prepareBounded(ctx, tx, follow.fill); err != nil {
						return err
					}
					if err := tx.QueryRow(ctx, follow.fill, firstRowPlace, pastRowPlaces, page).Scan(&stale, &given, &strayed); err != nil {
						return err
					}
					filled += len(given)
					guard.changed += int64(len(given))
					guard.strayed += strayed
					reached.waiting = append(slices.Clip(reached.waiting), given...)
					reached.last = page[len(page)-1]
					began := used
					if err := tx.QueryRow(ctx, keyFillTimeUsed).Scan(&used); err != nil {
						return err
					}
					next := used - began
					if int64(len(page)) == size && size < keyFillRows && next < 1.0/8 {
						size, next = size*2, next*2
					}
					room = !onePage && used+next < 1.0/2
				}
				if filled == 0 {
					return nil
				}
				_, err := tx.Exec(ctx, `update key_fills set filled = filled + $2 where table_name = $1`, progress, filled)
				return err
			})
		})
		switch {
		case err == nil:
			place, rows, onePage, tries = reached, size, false, rowTries{}
			continue
		case errors.Is(err, ErrKeyFillStrayed):
			return err
		case ctx.Err() != nil:
			return ctx.Err()
		case !ReadSQLState(err).Is(keyFillRanOut...):
			return err
		case rows > 1 || !onePage:
			rows, onePage = max(rows/2, 1), true
		case !tries.again(err):
			return unfinishedRow(fill.table, s.rowWithID(ctx, fill.table, cmp.Or(page...)), 0, ran, err)
		}
		if err := s.clk().Sleep(ctx, keyFillPause); err != nil {
			return err
		}
	}
	return nil
}

type unfinishedRowError struct {
	table, row, reason string
	ran                time.Duration
	err                error
}

func (e *unfinishedRowError) Error() string {
	return fmt.Sprintf("one row of %s, %s, %s, and its last try ran %s: %v", e.table, e.row, e.reason, e.ran.Round(time.Millisecond), e.err)
}

func (e *unfinishedRowError) Unwrap() error { return e.err }

func unfinishedRow(table, row string, limit, ran time.Duration, err error) error {
	reason := "could not be filled"
	if ReadSQLState(err).Is(pgerrcode.QueryCanceled, TransactionTimeout) {
		reason = "could not finish within half the server's deadlock_timeout"
		if limit != 0 {
			reason = "could not finish within " + limit.String()
		}
	}
	return &unfinishedRowError{table: table, row: row, reason: reason, ran: ran, err: err}
}

const rowNotReached = "which it did not reach"

func (s *Store) rowWithID(ctx context.Context, table, id string) string {
	if id == "" {
		return rowNotReached
	}
	var place string
	if err := s.Pool.QueryRow(ctx, `select ctid::text from `+pgx.Identifier{"public", table}.Sanitize()+` where id = $1`, id).Scan(&place); err != nil {
		return fmt.Sprintf("%q", id)
	}
	return s.rowAt(ctx, table, place)
}

func (s *Store) rowAt(ctx context.Context, table, place string) string {
	if place == "" {
		return rowNotReached
	}
	relation := pgx.Identifier{"public", table}.Sanitize()
	var name *string
	if err := s.Pool.QueryRow(ctx, `select jsonb_object_agg(key.attname::text, to_jsonb(t) -> key.attname::text)::text
		from `+relation+` t, pg_index i join pg_attribute key on key.attrelid = i.indrelid and key.attnum = any(i.indkey)
		where t.ctid = $1::tid and i.indrelid = '`+relation+`'::regclass and i.indisprimary
			and has_column_privilege('dispatch_reader', i.indrelid, key.attnum, 'select')`, place).Scan(&name); err != nil || name == nil {
		return place
	}
	return place + " " + *name
}
