package mergebotstore

import (
	"context"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// StagingPage is the page of repo's stagings that started on day, or that ended on it where byEnd says so,
// with the address of the next page and the number of all the day's stagings. The page's order reads the
// time that puts a staging on the day as day.at.
func (s Reader) StagingPage(ctx context.Context, repo string, day time.Time, byEnd bool, page resource.PlacePage) (stagings []mergebot.Staging, next *string, total int, err error) {
	at, column := func(staging mergebot.Staging) time.Time { return staging.StartedAt }, stagingDayColumn(byEnd)
	if byEnd {
		at = func(staging mergebot.Staging) time.Time { return staging.EndedAt }
	}
	start, end := dayBounds(day)
	read, next, total, err := pageOf(ctx, s.q, page, listed[stagingRead]{
		rows: stagingHistorySelect, all: `select count(*) from merge_bot_stagings s `,
		where: `cross join lateral (select ` + column + `) day(at) where s.repo=$1 and ` + column + ` >= $2 and ` + column + ` < $3`,
		args:  []any{repo, start, end}, scan: scanStaging,
		place: func(read stagingRead) keyset.Place {
			return keyset.Place{keyset.IntegerValue(at(read.staging).UnixMicro()), keyset.UUIDValue(read.staging.ID)}
		},
	})
	stagings = make([]mergebot.Staging, len(read))
	for i := range read {
		stagings[i] = read[i].staging
	}
	return stagings, next, total, err
}

// DayStagingMembers is the pull requests of all the stagings that StagingPage pages, each with the rank
// that its staging recorded.
func (s Reader) DayStagingMembers(ctx context.Context, repo string, day time.Time, byEnd bool) ([]mergebot.Member, error) {
	start, end := dayBounds(day)
	column := stagingDayColumn(byEnd)
	return s.stagingMembers(ctx, column+` >= $2 and `+column+` < $3`, repo, start, end)
}

func stagingDayColumn(byEnd bool) string {
	if byEnd {
		return "s.ended_at"
	}
	return "s.started_at"
}

type listed[T any] struct {
	rows, all, where string
	args             []any
	scan             pgx.RowToFunc[T]
	place            func(T) keyset.Place
}

func pageOf[T any](ctx context.Context, q store.Queryer, page resource.PlacePage, list listed[T]) (items []T, next *string, total int, err error) {
	if err := q.QueryRow(ctx, list.all+list.where, list.args...).Scan(&total); err != nil {
		return nil, nil, 0, err
	}
	behind, place := page.Behind(len(list.args) + 1)
	rows, err := q.Query(ctx, list.rows+list.where+` and `+behind+` order by `+page.Order.Terms()+` limit `+strconv.Itoa(page.Fetch()),
		slices.Concat(list.args, place)...)
	if err != nil {
		return nil, nil, 0, err
	}
	items, err = pgx.CollectRows(rows, list.scan)
	if err != nil {
		return nil, nil, 0, err
	}
	items, next = keyset.Cut(page.Page, items, list.place)
	return items, next, total, nil
}
