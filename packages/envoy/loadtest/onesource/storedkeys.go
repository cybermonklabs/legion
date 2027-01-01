package onesource

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const keysStill = 15 * time.Minute

// writersStep is the step of the fill that only a pass of the migrate step ends, and postsStep the one that waits for it.
const (
	writersStep = "moved_post_writers"
	postsStep   = "direct_posts"
)

type keyFill struct {
	begun, paused, stopped, writers bool
	builds                          int
	open                            []string
	next, filled                    []int64
	at                              string
}

func fillNow(ctx context.Context, db *pgx.Conn) (now keyFill, err error) {
	var there bool
	if err := db.QueryRow(ctx, `select to_regclass('public.key_fill_control') is not null and to_regclass('public.key_fills') is not null`).Scan(&there); err != nil || !there {
		return now, err
	}
	err = db.QueryRow(ctx, `select exists (select from key_fills where started_at is not null), c.paused, c.stopped_because is not null, (select count(distinct commit) from server_processes),
		exists (select from key_fills where table_name = $1 and done_at is not null),
		array(select table_name from key_fills where done_at is null order by table_name),
		array(select next_block from key_fills where done_at is null order by table_name),
		array(select filled from key_fills where done_at is null order by table_name),
		coalesce((select string_agg(concat_ws(' ', table_name, next_block, stale, filled), ', ' order by table_name) from key_fills where done_at is null), '')
		from key_fill_control c`, writersStep).Scan(&now.begun, &now.paused, &now.stopped, &now.builds, &now.writers, &now.open, &now.next, &now.filled, &now.at)
	return now, err
}

func (k keyFill) onlyAPassIsLeft() bool {
	return !k.writers && !slices.ContainsFunc(k.open, func(step string) bool { return step != writersStep && step != postsStep })
}

// KeysFilled has the workers give the rows their stored keys again, where a migration or a newer server has opened steps
// of that fill. A copy whose rows have no keys gets none: its fill stays paused. The fill stops itself beside an older
// build, so it goes on only once the servers are of one. Without names steps that the program ends itself, since
// their tables are too large to fill in the hours of a clone. Again runs the passes of the migrate step once more, for the one
// step that no worker ends. Filled says whether a step was open.
func KeysFilled(ctx context.Context, log *Log, db *pgx.Conn, without []string, still, every time.Duration, again func(context.Context) error) (filled bool, err error) {
	const step = "the fill of the stored keys"
	var last string
	var moved, said, began time.Time
	goes, asked := false, false
	for {
		now, err := fillNow(ctx, db)
		if err != nil {
			return filled, Fail(step, err)
		}
		if !now.begun || len(now.open) == 0 {
			break
		}
		if now.stopped {
			return true, Refuse("the fill of the stored keys has stopped itself, and key_fill_control.stopped_because says why")
		}
		if now.at != last {
			last, moved = now.at, time.Now()
		}
		if !filled || time.Since(said) >= saidOnce {
			filled, said = true, time.Now()
			for i, open := range now.open {
				log.Say("a step of the fill of the stored keys is open", Name("step", nameOf(open)), Count("next_block", now.next[i]), Count("filled", now.filled[i]))
			}
		}
		if !goes && now.builds < 2 {
			var left []string
			if err := db.QueryRow(ctx, `with left_out as (
					update key_fills set started_at = coalesce(started_at, now()), done_at = now() where table_name = any($1::text[]) and done_at is null returning table_name
				), goes as (
					update key_fill_control set paused = false, duty = 1, wal_bytes_per_second = 1073741824, watched_until = null where stopped_because is null returning 1
				) select clock_timestamp(), array(select table_name from left_out order by table_name) from goes`, append([]string{}, without...)).Scan(&began, &left); err != nil {
				return true, Fail(step, err)
			}
			for _, name := range left {
				log.Say("the program ends this step of the fill of the stored keys itself", Name("step", nameOf(name)))
			}
			goes, moved = true, time.Now()
			log.Say("the fill of the stored keys goes on", Yes("it_was_paused", now.paused))
			continue
		}
		if goes && !asked && now.onlyAPassIsLeft() {
			asked = true
			if err := again(ctx); err != nil {
				return true, Fail("the migrate step once more, for the fill of the stored keys", err)
			}
			moved = time.Now()
			continue
		}
		if time.Since(moved) >= still {
			return true, Refuse("the fill of the stored keys does not move, and these steps are still open: " + Word(strings.Join(now.open, " ")))
		}
		if err := pause(ctx, every); err != nil {
			return true, err
		}
	}
	if !goes {
		return filled, nil
	}
	if _, err := db.Exec(ctx, `update key_fill_control set duty = default, wal_bytes_per_second = default`); err != nil {
		return true, Fail(step, err)
	}
	return true, log.keys(ctx, db, began)
}

// quietAfterTheFill waits first, so that each server has named the steps that it knows, and once more after a fill,
// which writes rows that the worker then brings into its indexes.
func quietAfterTheFill(ctx context.Context, log *Log, db *pgx.Conn, without []string, again func(context.Context) error, quiet func() error) error {
	if err := quiet(); err != nil {
		return err
	}
	if filled, err := KeysFilled(ctx, log, db, without, keysStill, searchedEvery, again); err != nil || !filled {
		return err
	}
	return quiet()
}

func (l *Log) keys(ctx context.Context, db *pgx.Conn, began time.Time) error {
	rows, err := db.Query(ctx, `select table_name, filled, 1000 * extract(epoch from done_at - greatest($1, lag(done_at) over (order by done_at, table_name)))::float8 from key_fills where done_at >= $1 order by done_at, table_name`, began)
	if err != nil {
		return Fail("the steps of the fill of the stored keys", err)
	}
	var name string
	var filled int64
	var took float64
	if _, err = pgx.ForEachRow(rows, []any{&name, &filled, &took}, func() error {
		l.Say("a step of the fill of the stored keys has ended", Name("step", nameOf(name)), Count("filled", filled), Count("took_ms", took))
		return nil
	}); err != nil {
		return Fail("the steps of the fill of the stored keys", err)
	}
	return nil
}
