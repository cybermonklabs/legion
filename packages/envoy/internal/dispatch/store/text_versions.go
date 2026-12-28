package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const textVersionsTimeLayout = "2006-01-02T15:04:05.000000Z"

func textVersionsTime(t time.Time) string {
	return t.UTC().Truncate(time.Microsecond).Format(textVersionsTimeLayout)
}

type TextVersions struct {
	Cut time.Time
}

const TextVersionsRules = 2

type TextVersionParts struct {
	Head, Spec string
}

func TextVersionPartsOf(stored, spec string) TextVersionParts {
	return TextVersionParts{Head: "ts_filter(" + stored + ", '{a}')", Spec: "setweight(" + spec + ", 'C')"}
}

func (p TextVersionParts) Whole() string {
	return p.Head + " || " + p.Spec
}

func (v TextVersions) SQL() string {
	cut := "'" + textVersionsTime(v.Cut) + "'::timestamptz"
	whole := TextVersionPartsOf("v.search", `(select `+versions.SearchOf("a")+` from public.artifact_versions a
                                            where a.artifact_id = v.spec_artifact_id and a.number = v.spec_version)`).Whole()
	return `(select v.kind, v.id, v.issue_key, v.project_key, v.event_id, v.event_seq, v.started_at, v.body,
        v.spec_artifact_id, v.spec_version,
        case when v.kind = 'issue'
                  and (select s.spec_vector from public.search_text_versions_spec s
                        where s.id = v.id and s.event_seq = v.event_seq
                          and s.fill_token = (select f.token from public.search_text_versions_fill f where f.id = 1)) = 'version'
             then coalesce(` + whole + `, v.search)
             else v.search
        end as search,
        case v.kind
          when 'comment' then (select c.deleted_at from public.comments c
                                where c.id = case when pg_input_is_valid(v.id, 'uuid') then v.id::uuid end)
          when 'message' then (select m.deleted_at from public.messages m
                                where m.id = case when pg_input_is_valid(v.id, 'uuid') then v.id::uuid end)
        end as deleted_at,
        v.search as match_search
   from public.search_text_versions v
  where v.started_at <= ` + cut + `
    and not exists (select from public.search_text_versions l
                     where l.kind = v.kind and l.id = v.id and l.event_seq > v.event_seq
                       and l.started_at <= ` + cut + `))`
}

type TextVersionsNotReachedError struct {
	Cut, Reach time.Time
	Reached    bool
}

func (e *TextVersionsNotReachedError) Error() string {
	if !e.Reached {
		return "the keyword table's fill has reached no time yet"
	}
	return "the keyword table's fill has reached " + textVersionsTime(e.Reach) + ", before the cut " + textVersionsTime(e.Cut)
}

const textVersionsCursorQuery = `select event_id, reach from public.search_text_versions_fill where id = 1 and rules >= $1`

func scanTextVersionsCursor(row pgx.Row) (cursor int64, reach *time.Time, found bool, err error) {
	if err := row.Scan(&cursor, &reach); errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, false, nil
	} else if err != nil {
		return 0, nil, false, fmt.Errorf("read the keyword table's fill cursor: %w", err)
	}
	return cursor, reach, true, nil
}

func (s *Store) TextVersionsAt(ctx context.Context, cut time.Time) (TextVersions, error) {
	at := cut.Truncate(time.Microsecond)
	_, stored, found, err := scanTextVersionsCursor(s.Pool.QueryRow(ctx, textVersionsCursorQuery, TextVersionsRules))
	if err != nil {
		return TextVersions{}, err
	}
	if !found {
		return TextVersions{}, &TextVersionsNotReachedError{Cut: cut}
	}
	if stored != nil && !at.After(*stored) {
		return TextVersions{Cut: cut}, nil
	}
	reach, reached, err := s.TextVersionsReach(ctx)
	if err != nil {
		return TextVersions{}, err
	}
	if reached && !at.After(reach) {
		return TextVersions{Cut: cut}, nil
	}
	return TextVersions{}, &TextVersionsNotReachedError{Cut: cut, Reach: reach, Reached: reached}
}

func (s *Store) TextVersionsReach(ctx context.Context) (reach time.Time, reached bool, err error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly})
	if err != nil {
		return time.Time{}, false, fmt.Errorf("begin the keyword table's reach read: %w", err)
	}
	defer tx.Rollback(ctx)
	cursor, stored, found, err := scanTextVersionsCursor(tx.QueryRow(ctx, textVersionsCursorQuery, TextVersionsRules))
	if err != nil || !found {
		return time.Time{}, false, err
	}
	computed, ok, err := ComputeTextVersionsReach(ctx, tx, cursor, s.TextVersionsReachMargin)
	if err != nil {
		return time.Time{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return time.Time{}, false, fmt.Errorf("end the keyword table's reach read: %w", err)
	}
	switch {
	case stored != nil && (!ok || !computed.After(*stored)):
		return *stored, true, nil
	case ok:
		return computed, true, nil
	default:
		return time.Time{}, false, nil
	}
}

const ClientBackend = `(a.backend_type = 'client backend' or a.backend_type is null and a.usesysid is not null)`

const textVersionsOpenWritersQuery = `
with inserters as materialized (
       select r.oid from pg_roles r where has_table_privilege(r.oid, 'public.events', 'INSERT')),
     in_transaction as materialized (
       select distinct l.pid from pg_locks l where l.locktype = 'virtualxid')
select min(a.xact_start) filter (where a.backend_type = 'client backend'),
       coalesce(bool_or(a.xact_start is null and a.state is distinct from 'idle' and x.pid is not null), false)
  from pg_stat_activity a
  left join pg_roles u on u.oid = a.usesysid
  left join in_transaction x on x.pid = a.pid
 where a.datname = current_database() and a.pid <> pg_backend_pid()
   and ` + ClientBackend + `
   and case when u.oid is null then true
            when u.rolsuper then true
            else exists (select from inserters r where pg_has_role(a.usesysid, r.oid, 'MEMBER'))
       end`

const textVersionsFillWindow = 5000

const textVersionsStartQuery = `select clock_timestamp(), current_setting('transaction_isolation'),
       coalesce((select max(id) from public.events), 0) >= $1
       and not exists (select 1 from public.events where id > $1 order by id offset $2 limit 1)`

const textVersionsUnwrittenQuery = `
select n.near, case when n.near then n.oldest end
  from (select coalesce((select max(id) from public.events), 0) >= $1
               and count(*) <= $2 as near, min(w.created_at) as oldest
          from (select e.created_at from public.events e
                 where e.id > $1 order by e.id limit $2 + 1) w) n`

const textVersionsReachMargin = time.Second

// ComputeTextVersionsReach computes the keyword table's reach for a fill whose cursor is cursor,
// on tx, which must be a READ COMMITTED transaction: the latest time T such that every event whose
// created_at is at or before T has its rows, an event a transaction still open will commit
// included. Its bool is false when no value can be computed now, and the stored reach stands:
// while a backend that can write an event is in a transaction whose start this role cannot read,
// while more than 5,000 event rows stand above the cursor, and while the cursor is past
// the newest event, which is a log reset the fill has not met yet.
//
// One computation, each step its own statement, in this order:
//
//  1. T0, clock_timestamp(), with whether at most 5,000 event rows stand above the cursor
//     and the cursor is at or below the newest id (textVersionsStartQuery). Otherwise no value
//     is computed, and no later step runs.
//  2. pg_stat_clear_snapshot(), so the next read of pg_stat_activity is fresh rather than the
//     transaction's copy, then A, the oldest xact_start of another backend of this database that
//     can write an event, and whether one is in a transaction whose start cannot be read
//     (textVersionsOpenWritersQuery).
//  3. In a later statement, with a snapshot of its own: whether the cursor is still in the
//     window, and B, the oldest created_at of the committed events above the cursor
//     (textVersionsUnwrittenQuery).
//  4. The reach: least(A, B, T0 − margin) − 1 µs.
//
// The order is what makes it safe. An event's created_at is the start of the transaction that
// wrote it. A transaction open at step 2 is in A; one that commits after step 2 and before step
// 3's snapshot is in B; one that starts after step 2 started after T0. The margin covers the
// moment between a transaction's start and its report of xact_start: zero is
// textVersionsReachMargin, 1 s, and only a test passes a shorter one
// (Store.TextVersionsReachMargin, and the fill's own), so its waits on the database's clock pass
// it sooner.
//
// The fill calls it inside each batch's transaction, and TextVersionsReach inside its own.
func ComputeTextVersionsReach(ctx context.Context, tx pgx.Tx, cursor int64, margin time.Duration) (time.Time, bool, error) {
	margin = cmp.Or(margin, textVersionsReachMargin)
	var t0 time.Time
	var isolation string
	var near bool
	if err := tx.QueryRow(ctx, textVersionsStartQuery, cursor, textVersionsFillWindow).Scan(&t0, &isolation, &near); err != nil {
		return time.Time{}, false, fmt.Errorf("compute the keyword table's reach: read the time and the newest event: %w", err)
	}
	if isolation != "read committed" {
		return time.Time{}, false, fmt.Errorf("compute the keyword table's reach: the transaction's isolation is %s, not read committed", isolation)
	}
	if !near {
		return time.Time{}, false, nil
	}
	if _, err := tx.Exec(ctx, `select pg_stat_clear_snapshot()`); err != nil {
		return time.Time{}, false, fmt.Errorf("compute the keyword table's reach: clear the activity snapshot: %w", err)
	}
	var oldestOpen *time.Time
	var unreadable bool
	if err := tx.QueryRow(ctx, textVersionsOpenWritersQuery).Scan(&oldestOpen, &unreadable); err != nil {
		return time.Time{}, false, fmt.Errorf("compute the keyword table's reach: read the open transactions: %w", err)
	}
	if unreadable {
		return time.Time{}, false, nil
	}
	var oldestUnwritten *time.Time
	if err := tx.QueryRow(ctx, textVersionsUnwrittenQuery, cursor, textVersionsFillWindow).Scan(&near, &oldestUnwritten); err != nil {
		return time.Time{}, false, fmt.Errorf("compute the keyword table's reach: read the events past the cursor: %w", err)
	}
	if !near {
		return time.Time{}, false, nil
	}
	reach := t0.Add(-margin)
	for _, bound := range []*time.Time{oldestOpen, oldestUnwritten} {
		if bound != nil && bound.Before(reach) {
			reach = *bound
		}
	}
	return reach.Add(-time.Microsecond), true, nil
}
