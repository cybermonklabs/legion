package onesource

import (
	"context"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"
)

// KeysEnded counts each open step of the fill of the stored keys as ended and ends its pause, so that no worker fills
// rows in the hours of a clone and -check-complete takes the copy. A migration or a newer server opens such steps again,
// and almost every row has its keys from the copy. A copy whose rows have none keeps its pause. Every server has to have
// named its steps before.
func KeysEnded(ctx context.Context, log *Log, db *pgx.Conn) (ended []string, err error) {
	const step = "the fill of the stored keys"
	var there bool
	if err := db.QueryRow(ctx, `select to_regclass('public.key_fill_control') is not null and to_regclass('public.key_fills') is not null`).Scan(&there); err != nil {
		return nil, Fail(step, err)
	}
	if !there {
		return nil, nil
	}
	if ended, err = column(ctx, db, `with begun as (
			select from key_fills where started_at is not null limit 1
		), ended as (
			update key_fills set started_at = coalesce(started_at, now()), done_at = now() where done_at is null and exists (select from begun) returning table_name
		), goes as (
			update key_fill_control set paused = false, stopped_because = null where (paused or stopped_because is not null) and exists (select from ended)
		) select table_name from ended order by 1`); err != nil {
		return nil, Fail(step, err)
	}
	for _, name := range ended {
		log.Say("the program counts a step of the fill of the stored keys as ended, which nobody filled", Name("step", nameOf(name)))
	}
	return ended, nil
}

func endedBy(all map[Build][]string, build Build, more []string) map[Build][]string {
	if len(more) == 0 {
		return all
	}
	with := maps.Clone(all)
	if with == nil {
		with = map[Build][]string{}
	}
	with[build] = slices.Compact(slices.Sorted(slices.Values(slices.Concat(with[build], more))))
	return with
}
