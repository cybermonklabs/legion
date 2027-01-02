package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
)

const (
	statedLinksBatch        = 500
	statedLinksLockPause    = 50 * time.Millisecond
	statedLinksLockPatience = time.Minute
)

// statedLinksCopy names a table that the release before writes, and the link of an issue that each of its rows is.
// farEnd and at are expressions over a row, which the statements call held.
type statedLinksCopy struct{ link, farKind, table, farEnd, at string }

var statedLinksCopies = []statedLinksCopy{
	{link: "needs", farKind: "issue", table: "issue_links", farEnd: "held.target_key", at: "held.created_at"},
}

// ErrStatedLinksDiffer says that an older table, stated_links and graph_tuples do not hold the same links after the copy.
var ErrStatedLinksDiffer = errors.New("the links differ between their places")

// CopiedLinks names each link of stated_links that CopyStatedLinks copies from an older table.
func CopiedLinks() []string {
	links := make([]string, len(statedLinksCopies))
	for index, source := range statedLinksCopies {
		links[index] = source.link
	}
	return links
}

// CopyStatedLinks appends to graph_tuples each row of the link's older table that stated_links lacks, and then compares
// the older table, stated_links and the graph. It answers how many links it appended.
//
// A server of the release before can serve meanwhile. Each save of an issue takes the issue's owner lock, so a batch takes
// the locks of its issues before it reads their rows: it copies no link that a save ends, and waits for no save that waits
// for it. A batch commits by itself, and a run that stopped goes on with the links that stated_links still lacks.
//
// The comparison holds the writers of the older table off, so it waits for none of them. It tries again until one try finds
// the table free. A server that reads stated_links must not start before it has ended without an error.
func CopyStatedLinks(ctx context.Context, pool *Pool, waits clock.Clock, link string) (copied int64, err error) {
	index := slices.IndexFunc(statedLinksCopies, func(source statedLinksCopy) bool { return source.link == link })
	if index < 0 {
		return 0, fmt.Errorf("no older table holds the link %q", link)
	}
	source := statedLinksCopies[index]
	for after := ""; ; {
		var last string
		var written int64
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) (err error) {
			last, written, err = source.copyBatch(ctx, tx, after)
			return err
		}); err != nil {
			return copied, fmt.Errorf("copy the links of %s after %q: %w", source.table, after, err)
		}
		if last == "" {
			break
		}
		after, copied = last, copied+written
	}
	if copied > 0 {
		if _, err := pool.Exec(ctx, `analyze public.stated_links`); err != nil {
			return copied, fmt.Errorf("analyze stated_links: %w", err)
		}
	}
	for end := waits.Now().Add(statedLinksLockPatience); ; {
		err := source.compare(ctx, pool)
		if !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) || !waits.Now().Before(end) {
			return copied, err
		}
		if err := waits.Sleep(ctx, statedLinksLockPause); err != nil {
			return copied, err
		}
	}
}

func (source statedLinksCopy) unstated() string {
	return fmt.Sprintf(`not exists (select from public.stated_links stated
		where stated.from_kind = 'issue' and stated.from_id = held.issue_key and stated.kind = '%s'
			and stated.to_kind = '%s' and stated.to_id = %s)`, source.link, source.farKind, source.farEnd)
}

func (source statedLinksCopy) copyBatch(ctx context.Context, tx pgx.Tx, after string) (last string, written int64, err error) {
	var issues []string
	if err := tx.QueryRow(ctx, `
		select coalesce(array_agg(distinct issue_key order by issue_key), '{}') from (
			select held.issue_key from public.`+source.table+` held where held.issue_key > $1 and `+source.unstated()+`
			order by held.issue_key limit $2) owed`, after, statedLinksBatch).Scan(&issues); err != nil || len(issues) == 0 {
		return "", 0, err
	}
	owners := make([]Owner, len(issues))
	for index, issue := range issues {
		owners[index] = IssueOwner(issue)
	}
	if err := LockOwners(ctx, tx, owners...); err != nil {
		return "", 0, err
	}
	appended, err := tx.Exec(ctx, fmt.Sprintf(`
		insert into public.graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select 'issue', held.issue_key, '%s', '%s', %[3]s, %s, '{"kind": "system", "id": "stated-links-copy"}', 0
		from public.%s held where held.issue_key = any($1) and %s
		order by held.issue_key, %[3]s`, source.link, source.farKind, source.farEnd, source.at, source.table, source.unstated()), issues)
	return issues[len(issues)-1], appended.RowsAffected(), err
}

func (source statedLinksCopy) compare(ctx context.Context, pool *Pool) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `lock table public.`+source.table+` in share mode nowait`); err != nil {
			return fmt.Errorf("lock %s to compare it with stated_links: %w", source.table, err)
		}
		var older, graph int
		var issues []string
		if err := tx.QueryRow(ctx, fmt.Sprintf(`
			with older as (
				select held.issue_key as from_id, %s as to_id from public.%s held
			), stated as (
				select from_id, to_id from public.stated_links where from_kind = 'issue' and kind = '%[3]s' and to_kind = '%[4]s'
			), graph as (
				select from_id, to_id from (
					select distinct on (from_id, to_id) from_id, to_id, asserted from public.graph_tuples
					where from_kind = 'issue' and kind = '%[3]s' and to_kind = '%[4]s'
					order by from_id, to_id, seq desc) newest
				where asserted
			), differs as (
				select from_id, 'older' as place from older full join stated using (from_id, to_id) where older is null or stated is null
				union all
				select from_id, 'graph' from graph full join stated using (from_id, to_id) where graph is null or stated is null
			)
			select count(*) filter (where place = 'older'), count(*) filter (where place = 'graph'),
				coalesce((array_agg(distinct from_id))[:5], '{}') from differs`,
			source.farEnd, source.table, source.link, source.farKind)).Scan(&older, &graph, &issues); err != nil {
			return fmt.Errorf("compare %s, stated_links and graph_tuples: %w", source.table, err)
		}
		if older+graph != 0 {
			return fmt.Errorf("%w: %d between %s and stated_links, and %d between stated_links and graph_tuples, among them links of %s",
				ErrStatedLinksDiffer, older, source.table, graph, strings.Join(issues, ", "))
		}
		return nil
	})
}
