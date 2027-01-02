package mergebotstore

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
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
	return resource.Read(ctx, s.q, page, resource.Rows[mergebot.Staging]{
		Select:    stagingHistoryColumns,
		From:      stagingsFrom + `cross join lateral (select ` + column + `) day(at) where s.repo=$1 and ` + column + ` >= $2 and ` + column + ` < $3`,
		Arguments: []any{repo, start, end},
		Scan: func(row pgx.CollectableRow) (mergebot.Staging, error) {
			read, err := scanStaging(row)
			return read.staging, err
		},
		Place: func(staging mergebot.Staging) keyset.Place {
			return keyset.Place{keyset.IntegerValue(at(staging).UnixMicro()), keyset.UUIDValue(staging.ID)}
		},
	})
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

// GroupPage is the page of the groups that DayGroups answers.
func (s Reader) GroupPage(ctx context.Context, repo string, day time.Time, page resource.PlacePage) (groups []mergebot.Group, next *string, total int, err error) {
	start, end := dayBounds(day)
	return resource.Read(ctx, s.q, page, resource.Rows[mergebot.Group]{
		Select:    `select ` + groupColumns,
		From:      `from merge_bot_groups where repo = $1 and pass_at >= $2 and pass_at < $3`,
		Arguments: []any{repo, start, end},
		Scan:      scanGroup,
		Place: func(group mergebot.Group) keyset.Place {
			return keyset.Place{keyset.IntegerValue(group.Judgement), keyset.IntegerValue(group.PassAt.UnixMicro()), keyset.UUIDValue(group.ID)}
		},
	})
}

// DayGroupRanks is each rank that names an issue or a project and that a group of the day recorded for a
// pull request of numbers, as a member or as one left out.
func (s Reader) DayGroupRanks(ctx context.Context, repo string, day time.Time, numbers []int) ([]mergebot.Member, error) {
	start, end := dayBounds(day)
	rows, err := s.q.Query(ctx, `select distinct (pull->>'number')::int, coalesce(pull->'rank'->>'issue_key', ''), coalesce(pull->'rank'->>'project', '')
		from merge_bot_groups, jsonb_array_elements(members || left_out) pull
		where repo = $1 and pass_at >= $2 and pass_at < $3 and (pull->>'number')::int = any($4)
		  and (pull->'rank'->>'issue_key' <> '' or pull->'rank'->>'project' <> '')`, repo, start, end, numbers)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.Member, error) {
		member := mergebot.Member{Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true}}
		err := row.Scan(&member.Number, &member.Rank.IssueKey, &member.Rank.Project)
		return member, err
	})
}

// JournalPage is the page of the rows that DayMergeJournal answers.
func (s Reader) JournalPage(ctx context.Context, repo string, day time.Time, page resource.PlacePage) (merges []mergebot.MergeAction, next *string, total int, err error) {
	start, end := dayBounds(day)
	return resource.Read(ctx, s.q, page, resource.Rows[mergebot.MergeAction]{
		Select:    `select ` + mergeColumns,
		From:      `from merge_bot_merges where ` + journalDay,
		Arguments: []any{repo, start, end},
		Scan:      scanMerge,
		Place: func(merge mergebot.MergeAction) keyset.Place {
			return keyset.Place{keyset.IntegerValue(merge.IntendedAt.UnixMicro()), keyset.IntegerValue(merge.ID)}
		},
	})
}

// DayJournalStagings is the staging of each row that JournalPage pages.
func (s Reader) DayJournalStagings(ctx context.Context, repo string, day time.Time) ([]uuid.UUID, error) {
	start, end := dayBounds(day)
	rows, err := s.q.Query(ctx, `select distinct staging from merge_bot_merges where staging is not null and `+journalDay, repo, start, end)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}
