package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// textVersionsTimeLayout is how a time is written into the relation's SQL and into
// TextVersionsNotReachedError: in UTC, to the microsecond Postgres stores a timestamptz at.
const textVersionsTimeLayout = "2006-01-02T15:04:05.000000Z"

func textVersionsTime(t time.Time) string {
	return t.UTC().Truncate(time.Microsecond).Format(textVersionsTimeLayout)
}

// TextVersions is the keyword table at one time: each item's version of its searchable text that
// held at Cut (migration 20261120021308, search_text_versions). TextVersionsAt hands it out only
// for a cut the keyword table's fill has reached, so every version that held then is a row.
//
// EndsMissing is whether a row may lack its end (search_text_versions.ended_at, migration
// 20261230191500): it is set until the fill has written the ends of the versions stored before
// that migration (search_text_versions_fill.ends_written).
type TextVersions struct {
	Cut         time.Time
	EndsMissing bool
}

// TextVersionsRules is the version of the fill's event rules that the relation needs
// (textversions' RulesVersion): version 2 reads the edit of an issue message and the delete of a
// comment or a message, which version 1 passed. A cursor row that an earlier version wrote lacks
// the rows of those events below its cursor until the fill reads them again, and only that read
// raises the row's rules, so no time is reached while the cursor row records an earlier version.
const TextVersionsRules = 2

// TextVersionParts is the formula of the whole vector of an issue version that
// search_text_versions_spec marks 'version' (migration 20261202072449), as SQL in two parts that
// Whole joins: Head, the key and the title at weight A with their positions, ts_filter of the
// vector the row stores, which a narrowed row keeps too; and Spec, the spec version's
// artifact_versions.search at weight C. The relation answers Whole as such a version's search
// (TextVersions.SQL); textversions' pass narrows a row only where the vector it stores equals
// Whole byte for byte. Both are made from this one text, so the relation answers exactly the
// vector that the pass proved equal to the one it replaced.
type TextVersionParts struct {
	Head, Spec string
}

// TextVersionPartsOf is the parts of the whole vector of an issue version whose row's stored
// vector is the SQL expression stored and whose spec version's artifact_versions.search is the
// expression spec.
func TextVersionPartsOf(stored, spec string) TextVersionParts {
	return TextVersionParts{Head: "ts_filter(" + stored + ", '{a}')", Spec: "setweight(" + spec + ", 'C')"}
}

// Whole is the whole vector the parts make, Head || Spec: the spec's positions follow the head's.
func (p TextVersionParts) Whole() string {
	return p.Head + " || " + p.Spec
}

// SQL is the relation as one parenthesised select, for a statement to join as `from <SQL> v`
// and match, filter, rank, page and cut snippets in itself, as the present search's arms do over
// the items' own tables. Its columns, in this order, are a contract its readers build on
// (TestTheKeywordRelationAnswersTheContractColumns): kind text, id text, issue_key text,
// project_key text, event_id bigint, event_seq integer, started_at timestamptz, body text,
// spec_artifact_id uuid, spec_version integer, search tsvector, deleted_at timestamptz,
// match_search tsvector and stored_kind text.
//
// search is the version's whole vector, which a reader ranks and rechecks a match on, and
// match_search the vector the row stores, which the table's GIN index holds, so a reader that
// matches through the index names match_search (migration 20261202072449). They differ only for
// an issue version that search_text_versions_spec marks 'version': the keyword fill writes every
// issue version whole and marks none, and its background pass narrows an issue version that a
// later version of the same issue has replaced, storing ts_filter(whole, '{a}') ||
// strip(av.search), where av is the spec version's row of artifact_versions the version names
// by spec_artifact_id and spec_version, and marking it 'version' where the whole vector
// recomposes from that. For such a row search is ts_filter(search, '{a}') || setweight(av.search,
// 'C') (TextVersionParts), which the pass proved equal to the whole vector it replaced, and the
// stored vector where no av.search is found; for every other row it is the stored vector. The
// stored vector holds the same lexemes as the whole one, so it answers a query's words alone, the
// query's querytree with each phrase operator made & (lexemes, & and |), as the whole one does: a
// search at a past time matches match_search by the words alone through the index
// (api.searchAsOfQueryWords) and keeps and ranks the rows whose search matches the query, unless
// its querytree is T, which it tests on search with no index read. For a phrase it asks match_search
// for the phrase's pairs of neighbouring words too (word_pairs, migration 20270102111500), but never
// of an issue: a narrowed row has lost the places of its spec's words. The mark and av.search are
// each read by a unique key in the select list, as deleted_at is, so a statement that never reads
// search reads neither, and one that reads it for only some rows (those the index matched, say)
// reads them for those rows alone. The mark, its row and the vector it names are read in one
// statement's snapshot, and the pass writes a narrowed row and its mark in one statement, so a
// read sees a row whole and unmarked or narrowed and marked.
//
// A mark counts only while its fill_token is the token of the fill's cursor row
// (search_text_versions_fill.token), which the statement reads once, an uncorrelated scalar
// subquery inside the mark's read. Each new cursor row takes a new token from its column's
// default, the one a reset of the log writes again included, and the pass writes the token of the
// cursor row it locked into each mark. A fill of a build before migration 20261202072449 knows no
// mark: where it finds the log reset it empties the keyword table and writes the cursor row again,
// and leaves the marks, each keyed by a row of the table it emptied; the table it fills again may
// hold a whole row under such a key that does not recompose from its spec version. Such a mark
// carries the old token, so the relation reads its row as an unmarked one, its stored vector as
// search.
//
// A row of kind message is a version a build before this one wrote of a post that was a message
// and is now the comment with its id, whose later versions are rows of kind comment: the relation
// answers it as that comment's (kind comment), and reads the rows of both kinds of one id as the
// versions of one item (TextVersionKinds). stored_kind is the row's own kind, message included, which
// the table's indexes begin with: a reader that wants some kinds alone tests it, so that the index
// leaves the versions of the others out.
//
// deleted_at is the post's own delete mark as it stands now (comments.deleted_at), on every
// version of a deleted post whatever the cut, and null on every version of a post that stands and
// of an issue or an ask: no read gives a deleted post's words (R3 of dispatch://INFRA-1523), the
// words it held before its delete included, so a reader leaves out or marks each version that
// carries it, as the present search stamps a deleted post's hit. It is read by the post's primary
// key, only for a row the reader takes, and an id that is no uuid, which names no post, answers
// null rather than failing the cast.
//
// A version holds at the cut when it started at or before the cut and no later version of the
// same item, in its owner's seq order, started at or before the cut; so an item has at most one
// version at any time, and none before its first version started. The row's ended_at is the
// earliest start of its later versions, a post's of its other kind among them (migration
// 20270101105524), so the relation reads this from the row, and looks for a later version only while
// EndsMissing. An issue version that no later one has replaced is never narrowed, so with the ends
// its mark is not read. The cut is written into the
// text as a literal, cut to the microsecond in UTC, from the time value alone and never from text
// a request carried. Its tables are named with their schema, so a common table expression of the
// statement that joins it cannot stand in for them.
func (v TextVersions) SQL() string {
	return v.startedBy("v.started_at <= " + v.cutSQL())
}

// SQLWithStartTestedOnTheRow answers the rows of SQL, and no index of search_text_versions serves
// its test of started_at. That test passes most of the table. PostgreSQL still asks
// search_text_versions_item_start for it, and reads that index from end to end, where it means to
// save the rows that another index found. It is for a reader whose own index finds the rows.
func (v TextVersions) SQLWithStartTestedOnTheRow() string {
	return v.startedBy("(v.started_at <= " + v.cutSQL() + ") is true")
}

func (v TextVersions) cutSQL() string {
	return "'" + textVersionsTime(v.Cut) + "'::timestamptz"
}

func (v TextVersions) startedBy(started string) string {
	cut := v.cutSQL()
	whole := TextVersionPartsOf("v.search", `(select `+versions.SearchOf("a")+` from public.artifact_versions a
                                            where a.artifact_id = v.spec_artifact_id and a.number = v.spec_version)`).Whole()
	replaced, holds := " and v.spec_version is not null and v.ended_at < 'infinity'", `v.ended_at > `+cut
	if v.EndsMissing {
		replaced, holds = "", `not exists (select from public.search_text_versions l
                     where l.kind = any(`+TextVersionKinds("v.kind")+`) and l.id = v.id and l.event_seq > v.event_seq
                       and l.started_at <= `+cut+`)`
	}
	return `(select case v.kind when 'message' then 'comment' else v.kind end as kind, v.id, v.issue_key, v.project_key,
        v.event_id, v.event_seq, v.started_at, v.body,
        v.spec_artifact_id, v.spec_version,
        case when v.kind = 'issue'` + replaced + `
                  and (select s.spec_vector from public.search_text_versions_spec s
                        where s.id = v.id and s.event_seq = v.event_seq
                          and s.fill_token = (select f.token from public.search_text_versions_fill f where f.id = 1)) = 'version'
             then coalesce(` + whole + `, v.search)
             else v.search
        end as search,
        case when v.kind in ('comment', 'message')
             then (select c.deleted_at from public.comments c
                    where c.id = case when pg_input_is_valid(v.id, 'uuid') then v.id::uuid end)
        end as deleted_at,
        v.search as match_search,
        v.kind as stored_kind
   from public.search_text_versions v
  where ` + started + `
    and ` + holds + `)`
}

// TextVersionKinds is the kinds of the keyword table's rows that are versions of one item, for
// the SQL expression kind, a row's kind: a comment's rows are of kind comment and of kind message,
// under which a build before this one wrote the versions of a post that was a message and is now
// the comment with its id (TextVersions.SQL); any other item's are of its own kind alone.
func TextVersionKinds(kind string) string {
	return `case when ` + kind + ` in ('comment', 'message') then '{comment,message}'::text[] else array[` + kind + `] end`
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

const textVersionsCursorQuery = `select event_id, reach, ends_written from public.search_text_versions_fill where id = 1 and rules >= $1`

type textVersionsCursor struct {
	event       int64
	reach       *time.Time
	endsWritten bool
	found       bool
}

func scanTextVersionsCursor(row pgx.Row) (textVersionsCursor, error) {
	var cursor textVersionsCursor
	if err := row.Scan(&cursor.event, &cursor.reach, &cursor.endsWritten); errors.Is(err, pgx.ErrNoRows) {
		return textVersionsCursor{}, nil
	} else if err != nil {
		return textVersionsCursor{}, fmt.Errorf("read the keyword table's fill cursor: %w", err)
	}
	cursor.found = true
	return cursor, nil
}

// TextVersionsAt answers the keyword table at cut, or *TextVersionsNotReachedError when the fill
// has not reached cut, so a search at a past time never reads a table that lacks a version that
// held then. The cut is judged as SQL writes it, cut to the microsecond.
//
// With no cursor row the fill has reached no time, and the error says so (Reached false); so too
// while the row records rules earlier than TextVersionsRules, until the fill has read again the
// events those rules passed. A cut at or before the stored reach is answered from that row alone.
// A cut past it has the reach computed again (TextVersionsReach), so a database whose fill is
// caught up and quiet is not refused a cut it has reached merely because no batch has stored a
// later reach since; the cut is answered when it is at or before the greater of the two, and
// refused naming that reach otherwise.
//
// Its statements decide whether a cut can be answered, so they read the present tables and never
// the database as it stood at a past time: the fill's row, public.events, pg_stat_activity and
// pg_locks, each table of Dispatch's named with its schema. Each runs under a statement_timeout
// of what is left of bound as it starts (QueueBoundedRead for the cursor's read, a `set local` for
// the reach's transaction), so PostgreSQL ends one its caller's deadline leaves no time for.
func (s *Store) TextVersionsAt(ctx context.Context, cut time.Time, bound time.Duration) (TextVersions, error) {
	started := time.Now()
	at := cut.Truncate(time.Microsecond)
	var cursor textVersionsCursor
	batch := &pgx.Batch{}
	QueueBoundedRead(batch, bound)
	batch.Queue(textVersionsCursorQuery, TextVersionsRules).QueryRow(func(row pgx.Row) (err error) {
		cursor, err = scanTextVersionsCursor(row)
		return err
	})
	if err := s.Pool.SendBatch(ctx, batch).Close(); err != nil {
		return TextVersions{}, err
	}
	if !cursor.found {
		return TextVersions{}, &TextVersionsNotReachedError{Cut: cut}
	}
	held := TextVersions{Cut: cut, EndsMissing: !cursor.endsWritten}
	if cursor.reach != nil && !at.After(*cursor.reach) {
		return held, nil
	}
	reach, reached, err := s.TextVersionsReach(ctx, StatementTimeoutSetting(bound-time.Since(started)))
	if err != nil {
		return TextVersions{}, err
	}
	if reached && !at.After(reach) {
		return held, nil
	}
	return TextVersions{}, &TextVersionsNotReachedError{Cut: cut, Reach: reach, Reached: reached}
}

// TextVersionsReach answers how far the keyword table's fill has reached: the latest time at or
// before which every event, one a transaction still open will commit included, has its rows.
// reached is false while the fill has written no cursor row, while that row records rules earlier
// than TextVersionsRules, and while it has stored no reach and none can be computed now.
//
// It reads the cursor row and computes the reach again (ComputeTextVersionsReach), with the
// store's TextVersionsReachMargin, in one read-only READ COMMITTED transaction, and answers the
// greater of the stored reach and the computed one, so the reach it answers is never earlier than
// the one the fill stored. The transaction runs each statement of settings first.
func (s *Store) TextVersionsReach(ctx context.Context, settings ...string) (reach time.Time, reached bool, err error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly})
	if err != nil {
		return time.Time{}, false, fmt.Errorf("begin the keyword table's reach read: %w", err)
	}
	defer tx.Rollback(ctx)
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return time.Time{}, false, fmt.Errorf("bound the keyword table's reach read: %w", err)
		}
	}
	cursor, err := scanTextVersionsCursor(tx.QueryRow(ctx, textVersionsCursorQuery, TextVersionsRules))
	if err != nil || !cursor.found {
		return time.Time{}, false, err
	}
	computed, ok, err := ComputeTextVersionsReach(ctx, tx, cursor.event, s.TextVersionsReachMargin)
	if err != nil {
		return time.Time{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return time.Time{}, false, fmt.Errorf("end the keyword table's reach read: %w", err)
	}
	switch {
	case cursor.reach != nil && (!ok || !computed.After(*cursor.reach)):
		return *cursor.reach, true, nil
	case ok:
		return computed, true, nil
	default:
		return time.Time{}, false, nil
	}
}

const ClientBackend = `(a.backend_type = 'client backend' or a.backend_type is null and a.usesysid is not null)`

// WritingClientBackend is the condition, over pg_stat_activity a, of a client backend that may write a
// row (ClientBackend). Each read that waits for the open transactions of all clients, or counts them,
// asks for it. It leaves out three sessions of this server and, of any session, each VACUUM and each
// concurrent index build, none of which commits a row of a table:
//
//   - A meaning graph build, whose transaction can stay open for hours and outlives the process that
//     sent it. Once its connection has the name and the key, it sends the build of one index, the drop
//     of that index's leftover, reads and settings of its own session, and closes (graphPass.launch).
//   - A step of the search index compaction, which works for up to SearchIndexStepTimeout, or up to
//     its statement_timeout where no process ends it, and then cleans up (CompactSearchIndex).
//   - The write-out of one search index, with a limit of its own (WriteOutSearchIndexes). It rolls back the
//     only row that it writes, the index's in pg_class.
//   - A VACUUM or a concurrent index build, which runs in no transaction block and can run for long: a
//     VACUUM of a partition of meaning_vectors (hnswfreeze), a build of an owed index. PostgreSQL reads
//     their progress from the same copy of the sessions as pg_stat_activity, so no session ends one and
//     begins to write between the two. An index build that is not concurrent counts, since its
//     transaction can write too, and so does one whose command PostgreSQL hides from the reader.
//
// So passing over them misses no event below the keyword table's reach, no event that the recipients'
// catch-up has to update, and no write that search upkeep has to mark. The keyword fill's load signal
// needs it for another reason: a pause as long as a build would leave every search at a recent past
// time refused.
//
// A build has IndexBuildApplication, or EarlierGraphBuildApplication where an earlier release sent it,
// and holds MeaningGraphBuildsKey. A step has SearchIndexStepApplicationName and holds the lease of the
// steps, and a write-out has SearchIndexWriteOutApplicationName and holds the lease of the write-outs.
// The name alone proves nothing: each background index build has the build's name, and the graph pass's
// coordinator writes rows (markRepeatRange).
//
// The case looks in pg_locks only for a session that has one of these names: PostgreSQL reads that whole
// list again for each session it looks up.
var WritingClientBackend = ClientBackend + `
   and case when a.application_name in ('` + IndexBuildApplication + `', '` + EarlierGraphBuildApplication + `', '` + SearchIndexStepApplicationName + `', '` + SearchIndexWriteOutApplicationName + `')
            then not exists (select from pg_catalog.pg_locks k
                 where k.pid = a.pid and k.locktype = 'advisory' and k.granted
                   and (a.application_name in ('` + IndexBuildApplication + `', '` + EarlierGraphBuildApplication + `') and k.objsubid = 1
                        and k.classid = ` + strconv.FormatInt(MeaningGraphBuildsKey>>32, 10) + `::oid
                        and k.objid = ` + strconv.FormatInt(MeaningGraphBuildsKey&0xffffffff, 10) + `::oid
                     or a.application_name = '` + SearchIndexStepApplicationName + `'
                        and ` + duty.LeaseHeldCondition("k", QuoteLiteral(searchIndexCompactionLease)) + `
                     or a.application_name = '` + SearchIndexWriteOutApplicationName + `'
                        and ` + duty.LeaseHeldCondition("k", QuoteLiteral(searchIndexWriteOutLease)) + `))
            else true
       end
   and not exists (select from pg_catalog.pg_stat_progress_vacuum v where v.pid = a.pid)
   and not exists (select from pg_catalog.pg_stat_progress_create_index i
        where i.pid = a.pid and i.command in ('CREATE INDEX CONCURRENTLY', 'REINDEX CONCURRENTLY'))`

// textVersionsOpenWritersQuery reads, over the other backends of this database that can write an
// event, the oldest start of a transaction whose start it can read, and the virtual transaction ids
// of those whose start it cannot read, of $2 alone where that is not null. $1 is the privilege on
// public.events that makes a writer: INSERT for the keyword table's reach, whose fill reads each
// event its insert wrote (ComputeTextVersionsReach), and UPDATE for the recipients' catch-up pass,
// whose events a publish updates (CatchUpRecipients). oldestOpenWriter runs it.
//
// A backend can write an event when its login is a superuser, or is a member of a role with the
// privilege on public.events (its login included: SET ROLE works for a member whatever INHERIT
// says, which has_table_privilege on the login alone misses for a NOINHERIT member), or when its
// usesysid names a role this query cannot resolve. Only client backends that may write a row are
// read (WritingClientBackend). A client backend is one that Postgres shows as such, and, to a role
// without pg_read_all_stats, another role's backend, which Postgres shows with backend_type, state
// and xact_start null and usesysid shown. A row with usesysid null too is no client (only client
// backends, WAL senders and background workers record a user, and a client of another role shows its
// role), so it counts in neither answer.
//
// The second answer reads the transactions that show no start: a backend in a transaction holds the
// lock of its virtual transaction id. One that shows no xact_start yet holds that lock and is not
// idle is in a transaction whose start this role cannot read, or was just beginning or ending one,
// since Postgres takes the lock before it reports xact_start and the two views are read at two
// moments (oldestOpenWriter tells them apart). An idle one that holds it began its transaction after
// pg_stat_activity was read, which is later than the T0 read before. state is compared with
// `is distinct from`, since a hidden row's state is null.
var textVersionsOpenWritersQuery = `
with writers as materialized (
       select r.oid from pg_roles r where has_table_privilege(r.oid, 'public.events', $1)),
     in_transaction as materialized (
       select l.pid, l.virtualxid from pg_locks l
        where l.locktype = 'virtualxid' and l.mode = 'ExclusiveLock' and l.granted)
select min(a.xact_start) filter (where a.backend_type = 'client backend'),
       array_agg(t.virtualxid) filter (where a.xact_start is null and a.state is distinct from 'idle'
         and t.pid is not null and ($2::text[] is null or t.virtualxid = any($2)))
  from pg_stat_activity a
  left join pg_roles u on u.oid = a.usesysid
  left join in_transaction t on t.pid = a.pid
 where a.datname = current_database() and a.pid <> pg_backend_pid()
   and ` + WritingClientBackend + `
   and case when u.oid is null then true
            when u.rolsuper then true
            else exists (select from writers r where pg_has_role(a.usesysid, r.oid, 'MEMBER'))
       end`

var openWriterPauses = [...]time.Duration{time.Millisecond, 20 * time.Millisecond}

func oldestOpenWriter(ctx context.Context, q interface {
	Queryer
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}, privilege string) (oldest *time.Time, hidden bool, err error) {
	var unstarted []string
	for look := 0; ; look++ {
		if _, err := q.Exec(ctx, `select pg_stat_clear_snapshot()`); err != nil {
			return nil, false, fmt.Errorf("clear the activity snapshot: %w", err)
		}
		if err := q.QueryRow(ctx, textVersionsOpenWritersQuery, privilege, unstarted).Scan(&oldest, &unstarted); err != nil {
			return nil, false, fmt.Errorf("read the open transactions: %w", err)
		}
		if len(unstarted) == 0 || look == len(openWriterPauses) {
			return oldest, len(unstarted) > 0, nil
		}
		if err := clock.Real().Sleep(ctx, openWriterPauses[look]); err != nil {
			return nil, false, err
		}
	}
}

// textVersionsFillWindow bounds the number of unwritten events above the cursor for which the
// reach is computed. A larger backlog keeps the stored reach until the fill catches up.
const textVersionsFillWindow = 5000

const textVersionsStartQuery = `select clock_timestamp(), current_setting('transaction_isolation'),
       coalesce((select max(id) from public.events), 0) >= $1
       and not exists (select 1 from public.events where id > $1 order by id offset $2 limit 1)`

// textVersionsUnwrittenQuery answers whether at most textVersionsFillWindow rows stand above
// the cursor, with the cursor at or below the newest id, and their oldest created_at.
// The ordered limit bounds the primary-key read to the window plus one row even when ids jump,
// and fences the aggregate from a min(created_at) plan over events_created_at.
// TestTextVersionsUnwrittenQueryReadsEventsThroughItsPrimaryKey holds both custom and generic plans.
const textVersionsUnwrittenQuery = `
select n.near, case when n.near then n.oldest end
  from (select coalesce((select max(id) from public.events), 0) >= $1
               and count(*) <= $2 as near, min(w.created_at) as oldest
          from (select e.created_at from public.events e
                 where e.id > $1 order by e.id limit $2 + 1) w) n`

// textVersionsReachMargin is the margin the keyword table's reach stays before T0
// (ComputeTextVersionsReach): 1 s, which covers the moment between a transaction's start and its
// report of xact_start. A margin of zero, which every serving process passes, is this one.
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
//  2. A, the oldest xact_start of another backend of this database that can write an event, and
//     whether one is in a transaction whose start cannot be read (oldestOpenWriter, with the
//     privilege INSERT). A transaction that is just beginning or ending shows no start either, for
//     a moment. So while one shows none the step looks again, at most twice, and counts only a
//     transaction that shows none at each look. The last look gives A. Each look first clears the
//     transaction's copy of pg_stat_activity, which would show the same moment again.
//  3. In a later statement, with a snapshot of its own: whether the cursor is still in the
//     window, and B, the oldest created_at of the committed events above the cursor
//     (textVersionsUnwrittenQuery).
//  4. The reach: least(A, B, T0 − margin) − 1 µs.
//
// The order is what makes it safe. An event's created_at is the start of the transaction that
// wrote it. A transaction open at step 2's last look is in A; one that commits before step 3's
// snapshot is in B; one that starts after step 2's first look started after T0, and so did one that
// shows no start at a later look and was not among those of the first. The margin covers the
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
	// Under a snapshot taken once per transaction, step 3 would read the events as they stood
	// before step 2, and miss one committed between the two.
	if isolation != "read committed" {
		return time.Time{}, false, fmt.Errorf("compute the keyword table's reach: the transaction's isolation is %s, not read committed", isolation)
	}
	if !near {
		return time.Time{}, false, nil
	}
	oldestOpen, hidden, err := oldestOpenWriter(ctx, tx, "INSERT")
	if err != nil {
		return time.Time{}, false, fmt.Errorf("compute the keyword table's reach: %w", err)
	}
	if hidden {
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
