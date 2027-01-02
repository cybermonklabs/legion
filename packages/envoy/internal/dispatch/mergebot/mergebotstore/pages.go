package mergebotstore

import (
	"context"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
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
	which := `where s.repo=$1 and ` + column + ` >= $2 and ` + column + ` < $3`
	if err := s.q.QueryRow(ctx, `select count(*) from merge_bot_stagings s `+which, repo, start, end).Scan(&total); err != nil {
		return nil, nil, 0, err
	}
	behind, place := page.Behind(4)
	stagings, err = s.stagingList(ctx, stagingHistorySelect+`cross join lateral (select `+column+`) day(at) `+which+
		` and `+behind+` order by `+page.Order.Terms()+` limit `+strconv.Itoa(page.Fetch()), slices.Concat([]any{repo, start, end}, place)...)
	if err != nil {
		return nil, nil, 0, err
	}
	stagings, next = keyset.Cut(page.Page, stagings, func(staging mergebot.Staging) keyset.Place {
		return keyset.Place{keyset.IntegerValue(at(staging).UnixMicro()), keyset.UUIDValue(staging.ID)}
	})
	return stagings, next, total, nil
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
