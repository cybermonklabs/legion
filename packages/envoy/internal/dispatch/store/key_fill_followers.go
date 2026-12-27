package store

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
)

// followerPlace is how far the fill has carried keys on: sources are the rows whose followers it reads now, by id after
// the row last, and waiting are the rows whose followers it reads next.
type followerPlace struct {
	sources, waiting []string
	last             string
}

const beforeEveryID = "00000000-0000-0000-0000-000000000000"

func (place *followerPlace) turn() {
	next := min(len(place.waiting), int(keyFillRows))
	place.sources, place.waiting, place.last = place.waiting[:next:next], place.waiting[next:], beforeEveryID
}

// keyFillTimeUsed is the part of its limit that a fill's transaction has used.
const keyFillTimeUsed = `select (extract(epoch from clock_timestamp() - transaction_timestamp())
	/ extract(epoch from current_setting('transaction_timeout')::interval))::float8`

// fillFollowers carries the keys of the rows changed on to the rows that take keys from them, to those that take keys
// from these, and so on, as far as the walk has passed them: the walk itself reaches the rest after their sources. A
// source can have more followers than one transaction has time for, so each transaction takes pages of them. A page
// starts only if one that takes as long as the last would end within half of the limit, and the pages grow while they
// take less than an eighth of it. What a crash leaves out, the next walk finds, because it compares each such row with
// its source.
func (s *Store) fillFollowers(ctx context.Context, fill keyFill, progress string, follow followerStatements, changed []string, passed string) error {
	attempt := fill.around
	if attempt == nil {
		attempt = func(_ context.Context, batch func() (bool, error)) (bool, error) { return batch() }
	}
	place := followerPlace{waiting: changed}
	place.turn()
	rows, onePage := int64(1), false
	for len(place.sources) != 0 {
		var reached followerPlace
		var size int64
		var page []string
		_, err := attempt(ctx, func() (bool, error) {
			reached, size = place, rows
			return false, s.fillBriefly(ctx, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, keyFillTableSetting(fill.table)); err != nil {
					return err
				}
				filled, used := 0, 0.0
				for room := true; room && len(reached.sources) != 0; {
					if err := tx.QueryRow(ctx, follow.next, reached.sources, passed, reached.last, size).Scan(&page); err != nil {
						return err
					}
					if len(page) == 0 {
						reached.turn()
						continue
					}
					var stale int64
					var given []string
					if err := tx.QueryRow(ctx, follow.fill, firstRowPlace, pastRowPlaces, page).Scan(&stale, &given); err != nil {
						return err
					}
					filled += len(given)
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
			place, rows, onePage = reached, size, false
			continue
		case ctx.Err() != nil:
			return ctx.Err()
		case !ReadSQLState(err).Is(keyFillRanOut...):
			return err
		case rows > 1 || !onePage:
			rows, onePage = max(rows/2, 1), true
		default:
			return unfinishedRow(fill.table, fmt.Sprintf("%q", page), err)
		}
		if err := s.clk().Sleep(ctx, keyFillPause); err != nil {
			return err
		}
	}
	return nil
}

func unfinishedRow(table, row string, err error) error {
	if ReadSQLState(err).Is("25P04") {
		return fmt.Errorf("one row of %s, %s, could not finish within half the server's deadlock_timeout: %w", table, row, err)
	}
	return fmt.Errorf("one row of %s, %s, could not be filled: %w", table, row, err)
}

// rowAt names the row of table at place by its primary key, or by the place alone where no row is left there.
func (s *Store) rowAt(ctx context.Context, table, place string) string {
	relation := pgx.Identifier{"public", table}.Sanitize()
	var name *string
	if err := s.Pool.QueryRow(ctx, `select jsonb_object_agg(key.attname::text, to_jsonb(t) -> key.attname::text)::text
		from `+relation+` t, pg_index i join pg_attribute key on key.attrelid = i.indrelid and key.attnum = any(i.indkey)
		where t.ctid = $1::tid and i.indrelid = '`+relation+`'::regclass and i.indisprimary`, place).Scan(&name); err != nil || name == nil {
		return place
	}
	return place + " " + *name
}
