package main

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/rank"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const copyProgressDDL = `create table if not exists public.loadtest_copy_progress (
	copy_id text not null,
	step text not null,
	table_name text not null,
	replica integer not null,
	done_at timestamptz not null default now(),
	record jsonb,
	primary key (copy_id, step, table_name, replica)
)`

const (
	copyStepCensus     = "census"
	copyStepScrub      = "scrub"
	copyStepMaps       = "maps"
	copyStepShift      = "shift"
	copyStepDropIndex  = "dropindex"
	copyStepReplicate  = "replicate"
	copyStepRooms      = "rooms"
	copyStepBuildIndex = "buildindex"
	copyStepNumbers    = "numbers"
	copyStepRebuild    = "rebuild"
	copyStepOwed       = "owed"
	copyStepSeed       = "seed"
)

var errCopyStopped = errors.New("copy stopped by StopAfterSteps")

const copyOwedSchema = "loadtest_copy_owed"

const copyOneSourceSeedBatch = 1000

func copyOwedTables() []string {
	var tables []string
	for table, rule := range copyRules {
		if rule.Table == copyRuleOwed {
			tables = append(tables, table)
		}
	}
	slices.Sort(tables)
	return tables
}

func saveOwedQueues(ctx context.Context, pool *store.Pool, progress copyProgress, scrubbed bool) error {
	done, err := progress.done(ctx, copyStepOwed, "", 0)
	if err != nil || done {
		return err
	}
	if scrubbed {
		return errors.New("the copy's scrub ran before its owed queues were saved, so what the snapshot owed can no longer be told from what the scrub's writes owe: copy the dump again from its start")
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `create schema if not exists `+copyOwedSchema); err != nil {
		return fmt.Errorf("create schema %s: %w", copyOwedSchema, err)
	}
	for _, table := range copyOwedTables() {
		var held bool
		if err := tx.QueryRow(ctx, `select to_regclass('public.' || $1) is not null`, table).Scan(&held); err != nil {
			return fmt.Errorf("look for the owed queue %s: %w", table, err)
		}
		if !held {
			continue
		}
		saved := copyOwedSchema + "." + quoteIdent(table)
		if _, err := tx.Exec(ctx, `drop table if exists `+saved); err != nil {
			return fmt.Errorf("save the owed queue %s: %w", table, err)
		}
		if _, err := tx.Exec(ctx, `create table `+saved+` as select kind, id, enqueued_at from public.`+quoteIdent(table)); err != nil {
			return fmt.Errorf("save the owed queue %s: %w", table, err)
		}
	}
	if err := saveSearchUpkeep(ctx, tx); err != nil {
		return err
	}
	if err := progress.mark(ctx, tx, copyStepOwed, "", 0, nil); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func restoreOwedQueues(ctx context.Context, tx pgx.Tx, multiple int, shift float64) error {
	if shift < 1 && shift > -1 {
		shift = 0
	}
	for _, table := range copyOwedTables() {
		var saved bool
		if err := tx.QueryRow(ctx, `select to_regclass($1) is not null`, copyOwedSchema+"."+quoteIdent(table)).Scan(&saved); err != nil {
			return fmt.Errorf("look for the saved owed queue %s: %w", table, err)
		}
		if !saved {
			continue
		}
		if _, err := tx.Exec(ctx, `truncate `+quoteIdent(table)); err != nil {
			return fmt.Errorf("empty the owed queue %s of the copy's own writes: %w", table, err)
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`insert into %s (kind, id, enqueued_at)
			select o.kind, case when r = 0 then o.id else loadtest_copy.uid(o.id, r) end, o.enqueued_at + make_interval(secs => $2)
			from %s.%s o cross join generate_series(0, $1::integer - 1) r
			on conflict (kind, id) do nothing`, quoteIdent(table), copyOwedSchema, quoteIdent(table)), multiple, shift); err != nil {
			return fmt.Errorf("owe the copy's %s what the snapshot owed, at the multiple: %w", table, err)
		}
	}
	if _, err := tx.Exec(ctx, `drop schema if exists `+copyOwedSchema+` cascade`); err != nil {
		return fmt.Errorf("drop schema %s: %w", copyOwedSchema, err)
	}
	return nil
}

func saveSearchUpkeep(ctx context.Context, tx pgx.Tx) error {
	for _, table := range []string{"search_upkeep_state", "search_upkeep_mark_texts", "search_upkeep_titles", "search_upkeep_items"} {
		if _, err := tx.Exec(ctx, `drop table if exists `+copyOwedSchema+"."+quoteIdent(table)); err != nil {
			return fmt.Errorf("clear saved %s: %w", table, err)
		}
	}
	statements := []string{
		`create table ` + copyOwedSchema + `.search_upkeep_state as
			select marking, activated_at, ages_filled_at from search_upkeep_state where id`,
		`create table ` + copyOwedSchema + `.search_upkeep_mark_texts as
			select mark_id from search_upkeep_mark_texts`,
		`create table ` + copyOwedSchema + `.search_upkeep_titles as
			select m.id from search_upkeep_marks m join issues i on i.key=m.key
			where m.source='issue_text' and m.title=i.title`,
		`create table ` + copyOwedSchema + `.search_upkeep_items as
			select coalesce(q.kind,e.kind) as kind, coalesce(q.id,e.id) as id,
				coalesce(q.text_snapshot=src.body,false) as queued_current,
				coalesce(e.text_snapshot=src.body,false) as stored_current,
				coalesce(q.content_hash=e.content_hash,false) as same_text,
				coalesce(e.embedded_hash=e.content_hash,false) as stored_matched,
				coalesce(q.content_hash=e.embedded_hash,false) as queued_matched,
				q.pending_since as queued_since
			from embedding_queue q full join embeddings e using(kind,id)
			left join issues i on coalesce(q.kind,e.kind)='issue' and i.key=coalesce(q.id,e.id)
			cross join lateral (select case when i.key is not null
				then issue_embedding_text(i.title,issue_embedding_spec(i.key)) end as body) src
			where q.id is not null or e.kind='issue'`,
		`alter table ` + copyOwedSchema + `.search_upkeep_items add primary key (kind,id)`,
		`update search_upkeep_state set marking=false, holder=null where id`,
	}
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return fmt.Errorf("save source search upkeep: %w", err)
		}
	}
	return nil
}

func finishScrubbedSearchUpkeep(ctx context.Context, pool *store.Pool) error {
	var saved bool
	if err := pool.QueryRow(ctx, `select to_regclass($1) is not null`,
		copyOwedSchema+".search_upkeep_state").Scan(&saved); err != nil || !saved {
		return err
	}
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		statements := []string{
			`delete from search_upkeep_mark_texts t where not exists (
				select from ` + copyOwedSchema + `.search_upkeep_mark_texts s where s.mark_id=t.mark_id)`,
			`update search_upkeep_marks m set title=i.title from issues i, ` + copyOwedSchema + `.search_upkeep_titles s
				where s.id=m.id and i.key=m.key and m.title is distinct from i.title`,
			`update embeddings e set text_snapshot=issue_embedding_text(i.title,issue_embedding_spec(i.key))
				from ` + copyOwedSchema + `.search_upkeep_items s, issues i
				where s.stored_current and e.kind=s.kind and e.id=s.id and e.kind='issue' and i.key=e.id
					and e.text_snapshot is distinct from issue_embedding_text(i.title,issue_embedding_spec(i.key))`,
			`update embedding_queue q set text_snapshot=issue_embedding_text(i.title,issue_embedding_spec(i.key))
				from ` + copyOwedSchema + `.search_upkeep_items s, issues i
				where s.queued_current and q.kind=s.kind and q.id=s.id and q.kind='issue' and i.key=q.id
					and q.text_snapshot is distinct from issue_embedding_text(i.title,issue_embedding_spec(i.key))`,
			`update embedding_queue q set text_snapshot=e.text_snapshot
				from ` + copyOwedSchema + `.search_upkeep_items s, embeddings e
				where s.same_text and not s.queued_current and (q.kind,q.id)=(s.kind,s.id)
				and (e.kind,e.id)=(s.kind,s.id) and q.text_snapshot is distinct from e.text_snapshot`,
			`update embeddings e set content_hash=encode(sha256(convert_to(e.text_snapshot,'UTF8')),'hex')
				from ` + copyOwedSchema + `.search_upkeep_items s where (e.kind,e.id)=(s.kind,s.id)
					and e.content_hash is distinct from encode(sha256(convert_to(e.text_snapshot,'UTF8')),'hex')`,
			`update embedding_queue q set content_hash=encode(sha256(convert_to(q.text_snapshot,'UTF8')),'hex')
				from ` + copyOwedSchema + `.search_upkeep_items s where (q.kind,q.id)=(s.kind,s.id)
					and q.content_hash is distinct from encode(sha256(convert_to(q.text_snapshot,'UTF8')),'hex')`,
			`update embeddings e set embedded_hash=case when s.stored_matched then e.content_hash
				when s.queued_matched then q.content_hash else null end
				from ` + copyOwedSchema + `.search_upkeep_items s
				left join embedding_queue q on (q.kind,q.id)=(s.kind,s.id)
				where (e.kind,e.id)=(s.kind,s.id)
					and (s.stored_matched or s.queued_matched or e.embedded_hash=e.content_hash)
					and e.embedded_hash is distinct from case when s.stored_matched then e.content_hash
						when s.queued_matched then q.content_hash else null end`,
			`update search_upkeep_enqueues a set content_hash=q.content_hash
				from ` + copyOwedSchema + `.search_upkeep_items s join embedding_queue q using(kind,id)
				where (a.kind,a.id,a.written_at)=(s.kind,s.id,s.queued_since)`,
		}
		for _, statement := range statements {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return fmt.Errorf("keep scrubbed search upkeep text identities: %w", err)
			}
		}
		return nil
	})
}

func saveCopiedSearchUpkeep(ctx context.Context, tx pgx.Tx) error {
	for _, table := range []string{"embedding_queue", "search_upkeep_marks", "search_upkeep_mark_texts", "search_upkeep_enqueues"} {
		if _, err := tx.Exec(ctx, `create table loadtest_copy.`+quoteIdent("upkeep_"+table)+
			` as select * from `+quoteIdent(table)); err != nil {
			return fmt.Errorf("save scrubbed %s: %w", table, err)
		}
	}
	if _, err := tx.Exec(ctx, `alter table loadtest_copy.upkeep_embedding_queue add primary key (kind,id);
		alter table loadtest_copy.upkeep_search_upkeep_marks add primary key (id);
		alter table loadtest_copy.upkeep_search_upkeep_mark_texts add primary key (mark_id)`); err != nil {
		return fmt.Errorf("index saved search upkeep identities: %w", err)
	}
	if _, err := tx.Exec(ctx, `select setval(pg_get_serial_sequence('public.search_upkeep_marks','id'),
		greatest(coalesce((select max(id) from search_upkeep_marks),1),
			(select last_value from public.search_upkeep_marks_id_seq)),true)`); err != nil {
		return fmt.Errorf("advance the source mark sequence: %w", err)
	}
	return nil
}

func restoreCopiedSearchUpkeep(ctx context.Context, tx pgx.Tx, multiple int, shift float64) error {
	if shift < 1 && shift > -1 {
		shift = 0
	}
	statements := []string{
		`delete from embedding_queue`,
		`insert into embedding_queue (kind,id,text_snapshot,content_hash,covers,project_key,
			attempt_count,confirmed_failures,next_attempt_at,dead,dead_model,pending_since)
			select q.kind,case when r=0 then q.id else loadtest_copy.ids(q.id,r) end,
				case when r=0 then q.text_snapshot else loadtest_copy.ids(q.text_snapshot,r) end,
				q.content_hash,case when r=0 then q.covers else loadtest_copy.idsa(q.covers,r) end,
				q.project_key,q.attempt_count,q.confirmed_failures,
				q.next_attempt_at+make_interval(secs=>$2),q.dead,q.dead_model,
				q.pending_since+make_interval(secs=>$2)
			from loadtest_copy.upkeep_embedding_queue q cross join generate_series(0,$1::int-1) r
			where true on conflict (kind,id) do nothing`,
		`update embedding_queue q set text_snapshot=issue_embedding_text(i.title,issue_embedding_spec(i.key))
			from loadtest_copy.upkeep_embedding_queue s
			join ` + copyOwedSchema + `.search_upkeep_items b on (b.kind,b.id)=(s.kind,s.id),
			generate_series(0,$1::int-1) r,issues i
			where b.queued_current and q.kind='issue' and i.key=q.id
				and q.id=case when r=0 then s.id else loadtest_copy.ids(s.id,r) end`,
		`update embeddings e set text_snapshot=issue_embedding_text(i.title,issue_embedding_spec(i.key))
			from ` + copyOwedSchema + `.search_upkeep_items s,generate_series(0,$1::int-1) r,issues i
			where s.stored_current and e.kind='issue' and i.key=e.id
				and e.id=case when r=0 then s.id else loadtest_copy.ids(s.id,r) end
				and e.text_snapshot is distinct from issue_embedding_text(i.title,issue_embedding_spec(i.key))`,
		`update embedding_queue q set text_snapshot=e.text_snapshot
			from ` + copyOwedSchema + `.search_upkeep_items s,generate_series(0,$1::int-1) r,embeddings e
			where s.same_text and not s.queued_current and q.kind=s.kind
				and q.id=case when r=0 then s.id else loadtest_copy.ids(s.id,r) end
				and (e.kind,e.id)=(q.kind,q.id) and q.text_snapshot is distinct from e.text_snapshot`,
		`update embeddings e set content_hash=encode(sha256(convert_to(e.text_snapshot,'UTF8')),'hex')
			from ` + copyOwedSchema + `.search_upkeep_items s,generate_series(0,$1::int-1) r
			where e.kind=s.kind and e.id=case when r=0 then s.id else loadtest_copy.ids(s.id,r) end
				and e.content_hash is distinct from encode(sha256(convert_to(e.text_snapshot,'UTF8')),'hex')`,
		`update embedding_queue set content_hash=encode(sha256(convert_to(text_snapshot,'UTF8')),'hex')
			where content_hash is distinct from encode(sha256(convert_to(text_snapshot,'UTF8')),'hex')`,
		`update embeddings e set embedded_hash=case when s.stored_matched then e.content_hash
			when s.queued_matched then q.content_hash else null end
			from ` + copyOwedSchema + `.search_upkeep_items s cross join generate_series(0,$1::int-1) r
			left join embedding_queue q on q.kind=s.kind
				and q.id=case when r=0 then s.id else loadtest_copy.ids(s.id,r) end
			where e.kind=s.kind and e.id=case when r=0 then s.id else loadtest_copy.ids(s.id,r) end
				and (s.stored_matched or s.queued_matched or e.embedded_hash=e.content_hash)
				and e.embedded_hash is distinct from case when s.stored_matched then e.content_hash
					when s.queued_matched then q.content_hash else null end`,
		`delete from search_upkeep_mark_texts`,
		`delete from search_upkeep_marks`,
		`create temp table loadtest_upkeep_mark_map on commit drop as
			select old_id,r,case when r=0 then old_id else nextval(pg_get_serial_sequence(
				'public.search_upkeep_marks','id')) end as new_id from (
				select m.id as old_id,r from loadtest_copy.upkeep_search_upkeep_marks m
				cross join generate_series(0,$1::int-1) r
				where r=0 or m.source not in ('count','window') or
					(m.source='count' and m.kind in ('document_version','result','handoff')) or m.source='window'
				order by r,m.id offset 0) ordered`,
		`insert into search_upkeep_marks (id,xid,written_at,source,kind,key,items,title,spec_version,version_id)
			overriding system value
			select x.new_id,m.xid,m.written_at+make_interval(secs=>$2),m.source,m.kind,
				case when x.r=0 or m.source='window' then m.key else loadtest_copy.ids(m.key,x.r) end,
				m.items,case when x.r=0 then m.title else loadtest_copy.ids(m.title,x.r) end,m.spec_version,
				case when x.r=0 then m.version_id else loadtest_copy.uid(m.version_id,x.r) end
			from loadtest_copy.upkeep_search_upkeep_marks m join loadtest_upkeep_mark_map x on x.old_id=m.id`,
		`insert into search_upkeep_mark_texts (mark_id,markdown)
			select x.new_id,case when x.r=0 then t.markdown else loadtest_copy.ids(t.markdown,x.r) end
			from loadtest_copy.upkeep_search_upkeep_mark_texts t join loadtest_upkeep_mark_map x on x.old_id=t.mark_id`,
		`delete from search_upkeep_enqueues`,
		`insert into search_upkeep_enqueues (write_xid,written_at,kind,id,content_hash,outcome)
			select a.write_xid,a.written_at+make_interval(secs=>$2),a.kind,
				case when r=0 then a.id else loadtest_copy.ids(a.id,r) end,
				coalesce(q.content_hash,a.content_hash),a.outcome
			from loadtest_copy.upkeep_search_upkeep_enqueues a cross join generate_series(0,$1::int-1) r
			left join loadtest_copy.upkeep_embedding_queue s
				on (s.kind,s.id,s.content_hash)=(a.kind,a.id,a.content_hash)
			left join embedding_queue q on q.kind=s.kind and q.id=case when r=0 then s.id else loadtest_copy.ids(s.id,r) end`,
		`delete from search_upkeep_issues`,
		`insert into search_upkeep_issues select * from search_upkeep_issue_classes(null)`,
		`delete from search_upkeep_counts`,
		`insert into search_upkeep_counts (kind,model,matched,dead,items)
			select kind,model,matched,dead,sum(items)::bigint from (
				select 'issue' as kind,model,matched,dead,count(*) as items from search_upkeep_issues
					where has_text group by model,matched,dead
				union all
				select coalesce(q.kind,e.kind),case when coalesce(e.embedding is not null
					and e.embedded_hash=coalesce(q.content_hash,e.content_hash),false) then coalesce(e.model,'') else '' end,
					coalesce(e.embedding is not null and e.embedded_hash=coalesce(q.content_hash,e.content_hash),false),
					coalesce(q.dead,false),count(*)
				from embeddings e full join embedding_queue q using(kind,id)
				where coalesce(q.kind,e.kind) in ('document_block','comment_block','message_block','ask_part')
					and coalesce(q.text_snapshot,e.text_snapshot) ~ '[^[:space:]]' group by 1,2,3,4
				union all select 'document_version','',false,false,count(*) from artifact_versions
				union all select 'result','',false,false,count(*) from check_results
				union all select 'handoff','',false,false,count(*) from handoffs
				union all select 'component','',false,false,count(*) from components
				union all select kind,case when source='window' then key::jsonb->>0 else '' end,
					case when source='window' then (key::jsonb->>1)::bool else false end,
					case when source='window' then (key::jsonb->>2)::bool else false end,-sum(items)::bigint
					from search_upkeep_marks where source in ('count','window') group by source,kind,key
			) c group by kind,model,matched,dead`,
		`delete from search_upkeep_window_ages`,
		`update search_upkeep_marks m set title=i.title
			from loadtest_upkeep_mark_map x join ` + copyOwedSchema + `.search_upkeep_titles s on s.id=x.old_id,issues i
			where m.id=x.new_id and i.key=m.key`,
		`insert into search_upkeep_window_ages (kind,id,model,written_at)
			select e.kind,e.id,e.model,e.pending_since from embeddings e
			where e.kind in ('document_block','comment_block','message_block','ask_part')
				and e.embedding is not null and e.embedded_hash=e.content_hash and e.text_snapshot ~ '[^[:space:]]'
				and not exists(select from embedding_queue q where (q.kind,q.id)=(e.kind,e.id))`,
		`update search_upkeep_state set marking=s.marking,
			activated_at=s.activated_at+make_interval(secs=>$2),holder=null,older_seen_at=null,
			ages_filled_at=case when s.activated_at is not null then coalesce(s.ages_filled_at+make_interval(secs=>$2),now())
				else s.ages_filled_at+make_interval(secs=>$2) end,ages_cursor=null
			from ` + copyOwedSchema + `.search_upkeep_state s where search_upkeep_state.id`,
	}
	for _, statement := range statements {
		args := []any{multiple, shift}
		if !strings.Contains(statement, "$1") && !strings.Contains(statement, "$2") {
			args = nil
		} else if !strings.Contains(statement, "$2") {
			args = args[:1]
		} else if !strings.Contains(statement, "$1") {
			statement = strings.ReplaceAll(statement, "$2", "$1")
			args = []any{shift}
		}
		if _, err := tx.Exec(ctx, statement, args...); err != nil {
			return fmt.Errorf("restore copied search upkeep (%s): %w", firstLine(statement), err)
		}
	}
	return nil
}

type copyExecer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

type copyProgress struct {
	pool   *store.Pool
	copyID string
}

func (p copyProgress) ensure(ctx context.Context) error {
	if _, err := p.pool.Exec(ctx, copyProgressDDL); err != nil {
		return fmt.Errorf("create public.loadtest_copy_progress: %w", err)
	}
	return nil
}

func (p copyProgress) done(ctx context.Context, step, table string, replica int) (bool, error) {
	var done bool
	err := p.pool.QueryRow(ctx, `select exists (select 1 from public.loadtest_copy_progress
		where copy_id = $1 and step = $2 and table_name = $3 and replica = $4)`, p.copyID, step, table, replica).Scan(&done)
	if err != nil {
		return false, fmt.Errorf("read copy progress %s %s %d: %w", step, table, replica, err)
	}
	return done, nil
}

func (p copyProgress) mark(ctx context.Context, q copyExecer, step, table string, replica int, record *copyRecord) error {
	var raw []byte
	if record != nil {
		encoded, err := json.Marshal(record)
		if err != nil {
			return err
		}
		raw = encoded
	}
	_, err := q.Exec(ctx, `insert into public.loadtest_copy_progress (copy_id, step, table_name, replica, record)
		values ($1, $2, $3, $4, $5::jsonb)
		on conflict (copy_id, step, table_name, replica) do update set record = excluded.record, done_at = now()`,
		p.copyID, step, table, replica, raw)
	if err != nil {
		return fmt.Errorf("write copy progress %s %s %d: %w", step, table, replica, err)
	}
	return nil
}

func (p copyProgress) savedRecord(ctx context.Context) (*copyRecord, error) {
	var raw []byte
	err := p.pool.QueryRow(ctx, `select record from public.loadtest_copy_progress
		where copy_id = $1 and step = $2 and table_name = '' and replica = 0`, p.copyID, copyStepCensus).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read saved copy record: %w", err)
	}
	var rec copyRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, fmt.Errorf("decode saved copy record: %w", err)
	}
	return &rec, nil
}

type copyColumn struct {
	Name      string
	UDT       string
	Serial    bool
	Generated bool
	TimeTZ    bool
}

type copyTableMeta struct {
	Name       string
	Columns    []copyColumn
	PK         []string
	ParentCols map[string][]string
}

func loadCopyTableMeta(ctx context.Context, pool *store.Pool) (map[string]*copyTableMeta, error) {
	out := map[string]*copyTableMeta{}
	rows, err := pool.Query(ctx, `
		select c.relname::text, a.attname::text, coalesce(bt.typname, t.typname)::text,
		       coalesce(case when a.attgenerated = '' then pg_get_expr(d.adbin, d.adrelid) end, ''), a.attgenerated <> '',
		       coalesce(bt.oid, t.oid) = 'timestamptz'::regtype, a.attidentity <> ''
		from pg_attribute a
		join pg_class c on c.oid = a.attrelid
		join pg_type t on t.oid = a.atttypid
		left join pg_type bt on t.typtype = 'd' and bt.oid = t.typbasetype
		left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and a.attnum > 0 and not a.attisdropped
		order by c.relname, a.attnum`)
	if err != nil {
		return nil, fmt.Errorf("read columns: %w", err)
	}
	for rows.Next() {
		var table, name, udt, def string
		var generated, tz, identity bool
		if err := rows.Scan(&table, &name, &udt, &def, &generated, &tz, &identity); err != nil {
			rows.Close()
			return nil, err
		}
		meta := out[table]
		if meta == nil {
			meta = &copyTableMeta{Name: table}
			out[table] = meta
		}
		meta.Columns = append(meta.Columns, copyColumn{Name: name, UDT: udt, Serial: identity || strings.HasPrefix(def, "nextval("), Generated: generated, TimeTZ: tz})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	rows, err = pool.Query(ctx, `
		select c.relname, a.attname
		from pg_index i
		join pg_class c on c.oid = i.indrelid
		join pg_namespace n on n.oid = c.relnamespace
		join lateral unnest(i.indkey) with ordinality k(attnum, ord) on true
		join pg_attribute a on a.attrelid = c.oid and a.attnum = k.attnum
		where i.indisprimary and n.nspname = 'public'
		order by c.relname, k.ord`)
	if err != nil {
		return nil, fmt.Errorf("read primary keys: %w", err)
	}
	for rows.Next() {
		var table, col string
		if err := rows.Scan(&table, &col); err != nil {
			rows.Close()
			return nil, err
		}
		if meta := out[table]; meta != nil {
			meta.PK = append(meta.PK, col)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	rows, err = pool.Query(ctx, `
		select cl.relname, rf.relname, a.attname
		from pg_constraint co
		join pg_class cl on cl.oid = co.conrelid
		join pg_class rf on rf.oid = co.confrelid
		join lateral unnest(co.conkey) k(attnum) on true
		join pg_attribute a on a.attrelid = cl.oid and a.attnum = k.attnum
		where co.contype = 'f' and co.connamespace = 'public'::regnamespace and cl.oid <> rf.oid
		order by 1, 2, 3`)
	if err != nil {
		return nil, fmt.Errorf("read foreign keys: %w", err)
	}
	for rows.Next() {
		var child, parent, col string
		if err := rows.Scan(&child, &parent, &col); err != nil {
			rows.Close()
			return nil, err
		}
		if meta := out[child]; meta != nil {
			if meta.ParentCols == nil {
				meta.ParentCols = map[string][]string{}
			}
			if !slices.Contains(meta.ParentCols[parent], col) {
				meta.ParentCols[parent] = append(meta.ParentCols[parent], col)
			}
		}
	}
	rows.Close()
	return out, rows.Err()
}

var copyWrittenAfter = map[string][]string{
	"document_block_versions":       {"artifact_versions"},
	"search_text_versions":          {"artifact_versions"},
	"user_threads":                  {"asks", "comments", "messages"},
	"session_titles":                {"events"},
	"priority_tuples":               {"issues"},
	"workflow_nodes":                {"issues"},
	"workflow_tuples":               {"workflow_nodes"},
	"embeddings":                    {"artifact_versions", "artifacts", "asks", "comments", "embedding_issue_sources", "issues", "messages"},
	"ask_block_state":               {"asks", "comments", "messages"},
	"comment_block_state":           {"asks", "comments", "messages"},
	"message_block_state":           {"asks", "comments", "messages"},
	"delivery_rank_issue_revisions": {"issue_links", "issues"},
	"issue_role_session_holders":    {"issue_role_holders"},
	"legion_current":                {"legion_observations"},
	"check_state_serials":           {"artifact_reviews"},
}

func copyReplicatedTables(meta map[string]*copyTableMeta) (order []string, deferred map[string][]string) {
	var tables []string
	for name, rule := range copyRules {
		if rule.Table == copyRuleReplicate && rule.KeptBy == "" && meta[name] != nil {
			tables = append(tables, name)
		}
	}
	slices.Sort(tables)
	in := map[string]bool{}
	for _, t := range tables {
		in[t] = true
	}
	placed := map[string]bool{}
	deferred = map[string][]string{}
	unplaced := func(t string) []string {
		var out []string
		for p := range meta[t].ParentCols {
			if in[p] && !placed[p] {
				out = append(out, p)
			}
		}
		for _, p := range copyWrittenAfter[t] {
			if in[p] && !placed[p] {
				out = append(out, p)
			}
		}
		return out
	}
	for len(order) < len(tables) {
		progressed := false
		for _, t := range tables {
			if !placed[t] && len(unplaced(t)) == 0 {
				placed[t] = true
				order = append(order, t)
				progressed = true
			}
		}
		if progressed {
			continue
		}
		inCycle := func(start string) bool {
			seen := map[string]bool{}
			stack := unplaced(start)
			for len(stack) > 0 {
				t := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				if t == start {
					return true
				}
				if !seen[t] {
					seen[t] = true
					stack = append(stack, unplaced(t)...)
				}
			}
			return false
		}
		best := ""
		for _, t := range tables {
			if !placed[t] && inCycle(t) && (best == "" || len(unplaced(t)) < len(unplaced(best))) {
				best = t
			}
		}
		if best == "" {
			for _, t := range tables {
				if !placed[t] {
					best = t
					break
				}
			}
		}
		for _, p := range unplaced(best) {
			deferred[best] = append(deferred[best], meta[best].ParentCols[p]...)
		}
		placed[best] = true
		order = append(order, best)
	}
	return order, deferred
}

const copyFunctionsSQL = `
create function loadtest_copy.key(text, integer) returns text language sql stable as $f$
	select coalesce((select m.new_key from loadtest_copy.issue_map m where m.old_key = $1 and m.r = $2), $1)
$f$;
create function loadtest_copy.keys(text[], integer) returns text[] language sql stable as $f$
	select case when $1 is null then null else array(select loadtest_copy.key(x, $2) from unnest($1) with ordinality u(x, o) order by o) end
$f$;
create function loadtest_copy.uid(uuid, integer) returns uuid language sql stable as $f$
	select case when $1 is null then null
		when exists (select 1 from loadtest_copy.uuid_set s where s.id = $1) then md5($1::text || ':' || $2)::uuid
		else $1 end
$f$;
create function loadtest_copy.uids(uuid[], integer) returns uuid[] language sql stable as $f$
	select case when $1 is null then null else array(select loadtest_copy.uid(x, $2) from unnest($1) with ordinality u(x, o) order by o) end
$f$;
create function loadtest_copy.ev(bigint, integer) returns bigint language sql stable as $f$
	select coalesce((select m.new_id from loadtest_copy.event_map m where m.old_id = $1 and m.r = $2), $1)
$f$;
create function loadtest_copy.vec(vector, integer) returns vector language sql immutable as $f$
	select case when $1 is null then null else (
		with n as (
			select o, x + 0.002 * (hashtext($2::text || ':' || o::text)::float8 / 2147483648.0) as y
			from unnest($1::real[]) with ordinality u(x, o))
		select array_agg((y / (select sqrt(sum(y * y)) from n))::real order by o)::vector from n) end
$f$;
create function loadtest_copy.ses(text, integer) returns text language sql immutable as $f$
	select case when $1 is null or $1 = '' then $1 else $1 || '-r' || $2 end
$f$;
create function loadtest_copy.sesa(text[], integer) returns text[] language sql immutable as $f$
	select case when $1 is null then null else array(select loadtest_copy.ses(x, $2) from unnest($1) with ordinality u(x, o) order by o) end
$f$;
create function loadtest_copy.ids(s text, rr integer) returns text language plpgsql stable as $f$
declare
	o text := s;
	tok text;
	nk text;
begin
	if s is null or s = '' then
		return s;
	end if;
	if s ~ '[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}' then
		for tok in select distinct x[1] from regexp_matches(s, '([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})', 'g') x loop
			if exists (select 1 from loadtest_copy.uuid_set u where u.id = tok::uuid) then
				o := replace(o, tok, md5(tok || ':' || rr)::uuid::text);
			end if;
		end loop;
	end if;
	if s ~ '[A-Z][A-Z0-9]{1,9}-[0-9]' then
		for tok in select distinct x[1] from regexp_matches(s, '(?<![A-Za-z0-9])([A-Z][A-Z0-9]{1,9}-[0-9]+)(?![0-9])', 'g') x loop
			select m.new_key into nk from loadtest_copy.issue_map m where m.old_key = tok and m.r = rr;
			if nk is not null then
				o := regexp_replace(o, '(?<![A-Za-z0-9])' || tok || '(?![0-9])', nk, 'g');
			end if;
		end loop;
	end if;
	if s ~ 'agent/' then
		o := regexp_replace(o, '(agent/)([A-Za-z0-9._:-]+)', '\1\2-r' || rr, 'g');
	end if;
	if s ~ '[A-Z][A-Z0-9]{1,9}/' then
		for tok in select distinct x[1] || '/' || x[2] from regexp_matches(s, '(?<![A-Za-z0-9/-])([A-Z][A-Z0-9]{1,9})/([A-Za-z0-9._-]+)', 'g') x loop
			if exists (select 1 from loadtest_copy.project_docs d where d.project_key || '/' || d.slug = tok) then
				o := regexp_replace(o, '(?<![A-Za-z0-9/-])' || regexp_replace(tok, '([.])', '\\\1', 'g') || '(?![A-Za-z0-9._-])', tok || '-r' || rr, 'g');
			end if;
		end loop;
	end if;
	return o;
end
$f$;
create function loadtest_copy.idsa(text[], integer) returns text[] language sql stable as $f$
	select case when $1 is null then null else array(select loadtest_copy.ids(x, $2) from unnest($1) with ordinality u(x, o) order by o) end
$f$;
create function loadtest_copy.idsj(jsonb, integer) returns jsonb language sql stable as $f$
	select case when $1 is null then null else loadtest_copy.ids($1::text, $2)::jsonb end
$f$;
`

func copyEventPayloadFunctionsSQL() string {
	return `
create function loadtest_copy.evp_walk(p jsonb, r integer, listed boolean) returns jsonb language plpgsql stable as $f$
begin
	case jsonb_typeof(p)
	when 'number' then
		if listed then
			return to_jsonb(loadtest_copy.ev((p #>> '{}')::bigint, r));
		end if;
	when 'object' then
		return (select coalesce(jsonb_object_agg(k.key, loadtest_copy.evp_walk(k.value, r, k.key = any('{` + strings.Join(copyPayloadEventIDKeys, ",") + `}'::text[]))), '{}'::jsonb)
			from jsonb_each(p) k);
	when 'array' then
		return (select coalesce(jsonb_agg(loadtest_copy.evp_walk(a.value, r, listed) order by a.o), '[]'::jsonb)
			from jsonb_array_elements(p) with ordinality a(value, o));
	else
		null;
	end case;
	return p;
end
$f$;
create function loadtest_copy.evp(jsonb, integer) returns jsonb language sql stable as $f$
	select case when $1::text ~ '"(` + strings.Join(copyPayloadEventIDKeys, "|") + `)": ' then loadtest_copy.evp_walk($1, $2, false) else $1 end
$f$;`
}

type copyMultiplier struct {
	db       *store.Store
	progress copyProgress
	rec      *copyRecord
	meta     map[string]*copyTableMeta
	stopper  *copyStopper
	remap    *copyRemapper
	deferred map[string][]string
}

type copyStopper struct{ left int }

func (s *copyStopper) step() error {
	if s == nil || s.left <= 0 {
		return nil
	}
	s.left--
	if s.left == 0 {
		return errCopyStopped
	}
	return nil
}

func multiplyCopy(ctx context.Context, database *store.Store, rec *copyRecord, opts copyOptions, progress copyProgress) error {
	meta, err := loadCopyTableMeta(ctx, database.Pool)
	if err != nil {
		return err
	}
	mp := &copyMultiplier{db: database, progress: progress, rec: rec, meta: meta}
	if opts.StopAfterSteps > 0 {
		mp.stopper = &copyStopper{left: opts.StopAfterSteps}
	}
	tables, deferred := copyReplicatedTables(meta)
	mp.deferred = deferred

	if err := mp.maps(ctx, tables); err != nil {
		return err
	}
	if err := mp.dropEmbeddingsIndexes(ctx); err != nil {
		return err
	}
	if err := mp.shiftTimes(ctx); err != nil {
		return err
	}
	if err := mp.finishSeededKind(ctx); err != nil {
		return err
	}
	for r := 1; r < mp.rec.Multiple; r++ {
		for _, table := range tables {
			if err := mp.replicate(ctx, table, r); err != nil {
				return fmt.Errorf("replicate %s replica %d: %w", table, r, err)
			}
		}
		for _, table := range tables {
			if err := mp.writeDeferred(ctx, table, r); err != nil {
				return fmt.Errorf("deferred columns of %s replica %d: %w", table, r, err)
			}
		}
		if err := mp.rooms(ctx, r); err != nil {
			return fmt.Errorf("seed rooms of replica %d: %w", r, err)
		}
	}
	if err := mp.buildEmbeddingsIndexes(ctx); err != nil {
		return err
	}
	if err := mp.numbers(ctx); err != nil {
		return err
	}
	return mp.rebuild(ctx)
}

func (mp *copyMultiplier) runStep(ctx context.Context, step, table string, replica int, fn func(tx pgx.Tx) error) (bool, error) {
	done, err := mp.progress.done(ctx, step, table, replica)
	if err != nil || done {
		return false, err
	}
	tx, err := mp.db.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := fn(tx); err != nil {
		return false, err
	}
	if err := mp.progress.mark(ctx, tx, step, table, replica, nil); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

const copyHNSWIndexesSQL = `create table loadtest_copy.hnsw_indexes as
	select i.relname::text as name, pg_get_indexdef(i.oid) as definition
	from pg_index x
	join pg_class i on i.oid = x.indexrelid
	join pg_am a on a.oid = i.relam
	where x.indrelid = 'public.embeddings'::regclass and a.amname = 'hnsw'`

func (mp *copyMultiplier) dropEmbeddingsIndexes(ctx context.Context) error {
	_, err := mp.runStep(ctx, copyStepDropIndex, "", 0, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, copyHNSWIndexesSQL); err != nil {
			return fmt.Errorf("record the HNSW indexes of embeddings: %w", err)
		}
		rows, err := tx.Query(ctx, `select name from loadtest_copy.hnsw_indexes order by name`)
		if err != nil {
			return fmt.Errorf("read the HNSW indexes of embeddings: %w", err)
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("read the HNSW indexes of embeddings: %w", err)
		}
		for _, name := range names {
			if _, err := tx.Exec(ctx, `drop index public.`+quoteIdent(name)); err != nil {
				return fmt.Errorf("drop the HNSW index %s: %w", name, err)
			}
		}
		return nil
	})
	return err
}

func (mp *copyMultiplier) buildEmbeddingsIndexes(ctx context.Context) error {
	_, err := mp.runStep(ctx, copyStepBuildIndex, "", 0, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local max_parallel_maintenance_workers = 0`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select name, definition from loadtest_copy.hnsw_indexes order by name`)
		if err != nil {
			return fmt.Errorf("read the HNSW indexes the drop step recorded: %w", err)
		}
		var name, definition string
		var indexes [][2]string
		if _, err := pgx.ForEachRow(rows, []any{&name, &definition}, func() error {
			indexes = append(indexes, [2]string{name, definition})
			return nil
		}); err != nil {
			return fmt.Errorf("read the HNSW indexes the drop step recorded: %w", err)
		}
		for _, index := range indexes {
			if _, err := tx.Exec(ctx, index[1]); err != nil {
				return fmt.Errorf("build the HNSW index %s: %w", index[0], err)
			}
		}
		return nil
	})
	return err
}

func (mp *copyMultiplier) maps(ctx context.Context, tables []string) error {
	_, err := mp.runStep(ctx, copyStepMaps, "", 0, func(tx pgx.Tx) error {
		stmts := []string{
			`drop schema if exists loadtest_copy cascade`,
			`create schema loadtest_copy`,
			`create table loadtest_copy.projects as
			select p.key, ` + copyProjectNP + ` as n_p,
			       greatest(p.last_seq, coalesce((select max(e.seq) from events e where e.project_key = p.key and e.issue_key is null and e.artifact_id is null), 0))::integer as s_p
			from projects p left join issues i on i.project_key = p.key
			group by p.key`,
			`alter table loadtest_copy.projects add primary key (key)`,
			`create table loadtest_copy.issue_map as
			select i.key as old_key, r, i.project_key || '-' || (i.number + r * lp.n_p) as new_key
			from issues i join loadtest_copy.projects lp on lp.key = i.project_key
			cross join generate_series(1, $1::integer - 1) r`,
			`alter table loadtest_copy.issue_map add primary key (old_key, r)`,
			`create table loadtest_copy.event_map as
			select old_id, r, nextval('events_id_seq') as new_id
			from (select e.id as old_id, r from events e cross join generate_series(1, $1::integer - 1) r order by r, e.id) s`,
			`alter table loadtest_copy.event_map add primary key (old_id, r)`,
			`create table loadtest_copy.project_docs as
			select distinct project_key, slug from artifacts where issue_key is null and project_key is not null`,
			`create table loadtest_copy.uuid_set (id uuid primary key)`,
		}
		for _, table := range tables {
			for _, c := range mp.meta[table].Columns {
				if !c.Serial {
					continue
				}
				var seq *string
				if err := tx.QueryRow(ctx, `select pg_get_serial_sequence($1, $2)`, "public."+quoteIdent(table), c.Name).Scan(&seq); err != nil {
					return fmt.Errorf("sequence of %s.%s: %w", table, c.Name, err)
				}
				if seq == nil {
					continue
				}
				if _, err := tx.Exec(ctx, fmt.Sprintf(`select setval(%s::regclass, greatest((select coalesce(max(%s), 0) from %s), (select last_value from %s), 1))`,
					store.QuoteLiteral(*seq), quoteIdent(c.Name), quoteIdent(table), *seq)); err != nil {
					return fmt.Errorf("move sequence of %s.%s: %w", table, c.Name, err)
				}
			}
		}
		for _, stmt := range stmts {
			args := []any{}
			if strings.Contains(stmt, "$1") {
				args = append(args, mp.rec.Multiple)
			}
			if _, err := tx.Exec(ctx, stmt, args...); err != nil {
				return fmt.Errorf("copy maps (%s): %w", firstLine(stmt), err)
			}
		}
		for _, table := range tables {
			meta := mp.meta[table]
			if len(meta.PK) == 1 && meta.column(meta.PK[0]).UDT == "uuid" {
				if _, err := tx.Exec(ctx, fmt.Sprintf(`insert into loadtest_copy.uuid_set select %s from %s on conflict do nothing`,
					quoteIdent(meta.PK[0]), quoteIdent(table))); err != nil {
					return fmt.Errorf("uuid set of %s: %w", table, err)
				}
			}
			if table == "workflow_nodes" {
				if _, err := tx.Exec(ctx, `insert into loadtest_copy.uuid_set
					select distinct n.id::uuid from workflow_nodes n
					where n.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
					  and `+copyWorkflowReplicaWhere("n.kind", "n.id")+`
					on conflict do nothing`, 1); err != nil {
					return fmt.Errorf("uuid set of workflow_nodes: %w", err)
				}
			}
			if table == "events" {
				continue
			}
			src := quoteIdent("src_" + table)
			var err error
			if len(meta.PK) == 0 {
				_, err = tx.Exec(ctx, fmt.Sprintf(`create table loadtest_copy.%s as select * from %s`, src, quoteIdent(table)))
			} else {
				_, err = tx.Exec(ctx, fmt.Sprintf(`create table loadtest_copy.%s as select %s from %s`, src, quotedList(meta.PK), quoteIdent(table)))
				if err == nil {
					_, err = tx.Exec(ctx, fmt.Sprintf(`alter table loadtest_copy.%s add primary key (%s)`, src, quotedList(meta.PK)))
				}
			}
			if err != nil {
				return fmt.Errorf("source rows of %s: %w", table, err)
			}
		}
		if err := populateIssueRankMap(ctx, tx, mp.rec.Multiple); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, copyFunctionsSQL); err != nil {
			return fmt.Errorf("copy functions: %w", err)
		}
		if _, err := tx.Exec(ctx, copyEventPayloadFunctionsSQL()); err != nil {
			return fmt.Errorf("copy functions over events' payloads: %w", err)
		}
		if err := saveCopiedSearchUpkeep(ctx, tx); err != nil {
			return err
		}
		return nil
	})
	return err
}

func populateIssueRankMap(ctx context.Context, tx pgx.Tx, multiple int) error {
	if _, err := tx.Exec(ctx, `create table loadtest_copy.issue_rank_map (
		old_key text not null,
		r integer not null,
		new_rank text collate "C" not null
	)`); err != nil {
		return fmt.Errorf("create issue_rank_map: %w", err)
	}
	if multiple > 1 {
		type sourceIssueRank struct {
			project string
			key     string
			rank    string
		}
		rows, err := tx.Query(ctx, `select project_key, key, rank from issues order by project_key, rank collate "C", key`)
		if err != nil {
			return fmt.Errorf("read source issue ranks: %w", err)
		}
		var byProject [][]sourceIssueRank
		for rows.Next() {
			var row sourceIssueRank
			if err := rows.Scan(&row.project, &row.key, &row.rank); err != nil {
				rows.Close()
				return fmt.Errorf("scan source issue rank: %w", err)
			}
			if len(byProject) == 0 || byProject[len(byProject)-1][0].project != row.project {
				byProject = append(byProject, []sourceIssueRank{row})
			} else {
				last := len(byProject) - 1
				byProject[last] = append(byProject[last], row)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("iterate source issue ranks: %w", err)
		}
		var rankRows [][]any
		for _, list := range byProject {
			for i := 0; i < len(list); {
				j := i + 1
				for j < len(list) && list[j].rank == list[i].rank {
					j++
				}
				nextRank := ""
				if j < len(list) {
					nextRank = list[j].rank
				}
				prev := list[i].rank
				for k := i; k < j; k++ {
					for r := 1; r < multiple; r++ {
						rk := rank.Between(prev, nextRank)
						rankRows = append(rankRows, []any{list[k].key, r, rk})
						prev = rk
					}
				}
				i = j
			}
		}
		if len(rankRows) > 0 {
			if _, err := tx.CopyFrom(ctx, pgx.Identifier{"loadtest_copy", "issue_rank_map"}, []string{"old_key", "r", "new_rank"}, pgx.CopyFromRows(rankRows)); err != nil {
				return fmt.Errorf("populate issue_rank_map: %w", err)
			}
		}
	}
	if _, err := tx.Exec(ctx, `alter table loadtest_copy.issue_rank_map add primary key (old_key, r)`); err != nil {
		return fmt.Errorf("index issue_rank_map: %w", err)
	}
	return nil
}

func (mp *copyMultiplier) shiftTimes(ctx context.Context) error {
	shift := mp.rec.TimeShiftSeconds
	names := make([]string, 0, len(mp.meta))
	for name := range mp.meta {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, table := range names {
		rule, ok := copyRules[table]
		if !ok || rule.Table == copyRuleOmit || rule.Table == copyRuleOwed || table == "schema_migrations" {
			continue
		}
		var sets []string
		for _, c := range mp.meta[table].Columns {
			if c.TimeTZ && !c.Generated {
				sets = append(sets, fmt.Sprintf("%s = %s + make_interval(secs => $1)", quoteIdent(c.Name), quoteIdent(c.Name)))
			}
		}
		if len(sets) == 0 {
			continue
		}
		if _, err := mp.runStep(ctx, copyStepShift, table, 0, func(tx pgx.Tx) error {
			if shift >= 1 || shift <= -1 {
				return shiftTableTimes(ctx, tx, table, sets, shift)
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

func shiftTableTimes(ctx context.Context, tx pgx.Tx, table string, sets []string, shift float64) error {
	type userTrigger struct {
		Name, Enabled string
	}
	rows, err := tx.Query(ctx, `select tgname, tgenabled::text from pg_trigger where tgrelid = $1::regclass and not tgisinternal and tgenabled in ('O', 'A') order by tgname`, quoteIdent(table))
	if err != nil {
		return fmt.Errorf("read the triggers of %s: %w", table, err)
	}
	triggers, err := pgx.CollectRows(rows, pgx.RowToStructByPos[userTrigger])
	if err != nil {
		return fmt.Errorf("read the triggers of %s: %w", table, err)
	}
	for _, trigger := range triggers {
		if _, err := tx.Exec(ctx, fmt.Sprintf("alter table %s disable trigger %s", quoteIdent(table), quoteIdent(trigger.Name))); err != nil {
			return fmt.Errorf("disable trigger %s of %s for the shift: %w", trigger.Name, table, err)
		}
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf("update %s set %s", quoteIdent(table), strings.Join(sets, ", ")), shift); err != nil {
		return fmt.Errorf("shift times of %s: %w", table, err)
	}
	for _, trigger := range triggers {
		mode := "enable"
		if trigger.Enabled == "A" {
			mode = "enable always"
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf("alter table %s %s trigger %s", quoteIdent(table), mode, quoteIdent(trigger.Name))); err != nil {
			return fmt.Errorf("enable trigger %s of %s after the shift: %w", trigger.Name, table, err)
		}
	}
	return nil
}

func (meta *copyTableMeta) column(name string) copyColumn {
	for _, c := range meta.Columns {
		if c.Name == name {
			return c
		}
	}
	return copyColumn{}
}

func columnExpr(table string, rule copyTableRule, c copyColumn) (string, bool) {
	if c.Generated {
		return "", false
	}
	col := "t." + quoteIdent(c.Name)
	switch {
	case table == "events" && c.Name == "id":
		return "em.new_id", true
	case c.Serial:
		return "", false
	case table == "issues" && c.Name == "number":
		return col + " + $1 * lp.n_p", true
	case table == "issues" && c.Name == "rank":
		return "rk.new_rank", true
	case table == "artifacts" && c.Name == "slug":
		return "case when t.issue_key is null and t.project_key is not null then t.slug || '-r' || $1 else t.slug end", true
	case table == "events" && c.Name == "seq":
		return "case when t.issue_key is null and t.artifact_id is null and t.project_key is not null then t.seq + $1 * lp.s_p else t.seq end", true
	case table == "events" && c.Name == "payload":
		return "loadtest_copy.evp(loadtest_copy.idsj(t.payload, $1), $1)", true
	case table == "issue_role_session_holders" && c.Name == "claim":
		return `case when t.claim = '' then '' else regexp_replace(t.claim,
			'^(legion-[a-z0-9]+-)[a-z][a-z0-9]*-[0-9]+-',
			'\1' || lower(loadtest_copy.key(t.issue_key, $1)) || '-') end`, true
	}
	in := func(list []string) bool { return slices.Contains(list, c.Name) }
	if in(rule.VectorCols) {
		return fmt.Sprintf("loadtest_copy.vec(%s, $1)", col), true
	}
	textual := c.UDT == "text" || c.UDT == "varchar"
	switch {
	case in(rule.EventIDCols) && c.UDT == "int8":
		return fmt.Sprintf("loadtest_copy.ev(%s, $1)", col), true
	case in(rule.KeyCols) || c.Name == rule.IssueKeyCol:
		switch {
		case c.UDT == "_text":
			return fmt.Sprintf("loadtest_copy.keys(%s, $1)", col), true
		case textual:
			return fmt.Sprintf("loadtest_copy.key(%s, $1)", col), true
		}
	case in(rule.UUIDCols):
		switch {
		case c.UDT == "uuid":
			return fmt.Sprintf("loadtest_copy.uid(%s, $1)", col), true
		case c.UDT == "_uuid":
			return fmt.Sprintf("loadtest_copy.uids(%s, $1)", col), true
		case textual:
			return fmt.Sprintf("loadtest_copy.ids(%s, $1)", col), true
		}
	case in(rule.IDCols):
		session := strings.Contains(c.Name, "session")
		switch {
		case session && textual:
			return fmt.Sprintf("loadtest_copy.ses(%s, $1)", col), true
		case session && c.UDT == "_text":
			return fmt.Sprintf("loadtest_copy.sesa(%s, $1)", col), true
		case c.UDT == "jsonb":
			return fmt.Sprintf("loadtest_copy.idsj(%s, $1)", col), true
		case c.UDT == "_text":
			return fmt.Sprintf("loadtest_copy.idsa(%s, $1)", col), true
		case textual:
			return fmt.Sprintf("loadtest_copy.ids(%s, $1)", col), true
		case c.UDT == "uuid":
			return fmt.Sprintf("loadtest_copy.uid(%s, $1)", col), true
		}
	case in(rule.TextCols) && c.UDT == "jsonb":
		return fmt.Sprintf("loadtest_copy.idsj(%s, $1)", col), true
	case in(rule.TextCols) && c.UDT == "json":
		return fmt.Sprintf("loadtest_copy.idsj(%s::jsonb, $1)::json", col), true
	}
	return col, true
}

func (meta *copyTableMeta) replicaFrom() string {
	table := quoteIdent(meta.Name)
	src := "loadtest_copy." + quoteIdent("src_"+meta.Name)
	switch {
	case meta.Name == "events":
		return `from events t join loadtest_copy.event_map em on em.old_id = t.id and em.r = $1
			left join loadtest_copy.projects lp on lp.key = t.project_key`
	case len(meta.PK) == 0:
		return "from " + src + " t"
	}
	on := make([]string, len(meta.PK))
	for i, pk := range meta.PK {
		on[i] = fmt.Sprintf("s.%s = t.%s", quoteIdent(pk), quoteIdent(pk))
	}
	from := fmt.Sprintf("from %s t join %s s on %s", table, src, strings.Join(on, " and "))
	if meta.Name == "issues" {
		from += " join loadtest_copy.projects lp on lp.key = t.project_key join loadtest_copy.issue_rank_map rk on rk.old_key = t.key and rk.r = $1"
	}
	return from
}

func (meta *copyTableMeta) replicaInsertSQL(rule copyTableRule, remapped []copyColumn, deferred []string) string {
	var cols, exprs []string
	pkWritten := len(meta.PK) > 0
	for _, c := range meta.Columns {
		expr, ok := columnExpr(meta.Name, rule, c)
		if ok && slices.Contains(deferred, c.Name) {
			expr = "null"
		}
		if !ok {
			if slices.Contains(meta.PK, c.Name) {
				pkWritten = false
			}
			continue
		}
		for i, rc := range remapped {
			if rc.Name == c.Name {
				expr = fmt.Sprintf("coalesce(rm.c%d, %s)", i, expr)
			}
		}
		if meta.Name == "search_text_versions" && c.Name == "search" {
			bodyExpr := `t."body"`
			for i, rc := range remapped {
				if rc.Name == "body" {
					bodyExpr = fmt.Sprintf("coalesce(rm.c%d, %s)", i, bodyExpr)
					break
				}
			}
			expr = fmt.Sprintf(`case t.kind when 'issue' then issue_search_vector(loadtest_copy.ids(t.id, $1), %s, (select %s from public.artifact_versions a where a.artifact_id = loadtest_copy.uid(t.spec_artifact_id, $1) and a.number = t.spec_version)) else search_vector('', search_text(%s)) end`, bodyExpr, versions.TextOf("a"), bodyExpr)
		}
		cols = append(cols, quoteIdent(c.Name))
		exprs = append(exprs, expr)
	}
	from := meta.replicaFrom()
	if len(remapped) > 0 {
		from += " left join loadtest_copy_remap rm on rm.k = " + meta.sourceKey() + "::text"
	}
	where := "$1::integer > 0"
	if rule.ReplicaWhere != "" {
		where += " and (" + rule.ReplicaWhere + ")"
	}
	stmt := fmt.Sprintf("insert into %s (%s) select %s %s where %s", quoteIdent(meta.Name), strings.Join(cols, ", "), strings.Join(exprs, ", "), from, where)
	if !pkWritten {
		return stmt
	}
	var sets []string
	for _, col := range cols {
		name := strings.Trim(col, `"`)
		if !slices.Contains(meta.PK, name) {
			sets = append(sets, fmt.Sprintf("%s = excluded.%s", col, col))
		}
	}
	if len(sets) == 0 {
		return stmt + fmt.Sprintf(" on conflict (%s) do nothing", quotedList(meta.PK))
	}
	return stmt + fmt.Sprintf(" on conflict (%s) do update set %s", quotedList(meta.PK), strings.Join(sets, ", "))
}

func (mp *copyMultiplier) writeDeferred(ctx context.Context, table string, r int) error {
	cols := mp.deferred[table]
	if len(cols) == 0 {
		return nil
	}
	step := table + "#deferred"
	meta := mp.meta[table]
	rule := copyRules[table]
	if len(meta.PK) == 0 {
		return fmt.Errorf("table %s has a deferred foreign key and no primary key", table)
	}
	var selects, conds, sets []string
	for i, pk := range meta.PK {
		expr, _ := columnExpr(table, rule, meta.column(pk))
		selects = append(selects, fmt.Sprintf("%s as k%d", expr, i))
		conds = append(conds, fmt.Sprintf("x.%s = sub.k%d", quoteIdent(pk), i))
	}
	for i, col := range cols {
		expr, _ := columnExpr(table, rule, meta.column(col))
		selects = append(selects, fmt.Sprintf("%s as c%d", expr, i))
		sets = append(sets, fmt.Sprintf("%s = sub.c%d", quoteIdent(col), i))
	}
	stmt := fmt.Sprintf("update %s x set %s from (select %s %s where $1::integer > 0) sub where %s",
		quoteIdent(table), strings.Join(sets, ", "), strings.Join(selects, ", "), meta.replicaFrom(), strings.Join(conds, " and "))
	_, err := mp.runStep(ctx, copyStepReplicate, step, r, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, stmt, r); err != nil {
			return fmt.Errorf("%w\n%s", err, stmt)
		}
		return nil
	})
	return err
}

func (meta *copyTableMeta) sourceKey() string {
	parts := make([]string, len(meta.PK))
	for i, pk := range meta.PK {
		parts[i] = "t." + quoteIdent(pk)
	}
	return "jsonb_build_array(" + strings.Join(parts, ", ") + ")"
}

func (mp *copyMultiplier) replicate(ctx context.Context, table string, r int) error {
	meta := mp.meta[table]
	rule := copyRules[table]
	ran, err := mp.runStep(ctx, copyStepReplicate, table, r, func(tx pgx.Tx) error {
		if table == "issue_role_holders" || table == "issue_role_session_holders" {
			if _, err := tx.Exec(ctx, `set local legion.role_holders_by_session = 'on'`); err != nil {
				return err
			}
		}
		remapped, err := mp.remapTexts(ctx, tx, meta, rule, r)
		if err != nil {
			return err
		}
		insert := meta.replicaInsertSQL(rule, remapped, mp.deferred[table])
		if _, err := tx.Exec(ctx, insert, r); err != nil {
			return fmt.Errorf("%w\n%s", err, insert)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !ran {
		return nil
	}
	return mp.stopper.step()
}

const copyRemapCandidate = `[A-Z][A-Z0-9]{1,9}-[0-9]|dispatch://|https?://|agent/|[0-9a-f]{8}-[0-9a-f]{4}-`

const copyRemapBatch = 500

func (mp *copyMultiplier) remapTexts(ctx context.Context, tx pgx.Tx, meta *copyTableMeta, rule copyTableRule, r int) ([]copyColumn, error) {
	if len(meta.PK) == 0 {
		return nil, nil
	}
	var textCols []copyColumn
	for _, name := range rule.TextCols {
		c := meta.column(name)
		if c.UDT == "text" || c.UDT == "varchar" || c.UDT == "_text" {
			textCols = append(textCols, c)
		}
	}
	if len(textCols) == 0 {
		return nil, nil
	}
	if err := mp.loadRemapper(ctx, tx); err != nil {
		return nil, err
	}
	defs := []string{"k text primary key"}
	names := []string{"k"}
	for i, c := range textCols {
		typ := "text"
		if c.UDT == "_text" {
			typ = "text[]"
		}
		defs = append(defs, fmt.Sprintf("c%d %s", i, typ))
		names = append(names, fmt.Sprintf("c%d", i))
	}

	selects := []string{meta.sourceKey() + "::text"}
	var where []string
	for _, c := range textCols {
		col := "t." + quoteIdent(c.Name)
		selects = append(selects, col)
		where = append(where, fmt.Sprintf("%s::text ~ $2", col))
	}
	declare := fmt.Sprintf("declare loadtest_copy_remap_rows no scroll cursor for select %s %s where $1::integer > 0 and (%s)",
		strings.Join(selects, ", "), meta.replicaFrom(), strings.Join(where, " or "))
	if _, err := tx.Exec(ctx, declare, r, copyRemapCandidate); err != nil {
		return nil, fmt.Errorf("read texts to remap: %w\n%s", err, declare)
	}
	fetch := fmt.Sprintf("fetch forward %d from loadtest_copy_remap_rows", copyRemapBatch)

	created := false
	for {
		rows, err := tx.Query(ctx, fetch, pgx.QueryExecModeSimpleProtocol)
		if err != nil {
			return nil, fmt.Errorf("read texts to remap: %w\n%s", err, declare)
		}
		var changed [][]any
		pageCount := 0
		for rows.Next() {
			vals, err := rows.Values()
			if err != nil {
				rows.Close()
				return nil, err
			}
			pageCount++
			row := make([]any, len(textCols)+1)
			row[0] = vals[0]
			differs := false
			for i := range textCols {
				switch old := vals[i+1].(type) {
				case string:
					if nv := mp.remap.remapText(old, r); nv != old {
						row[i+1] = nv
						differs = true
					}
				case []any:
					out := make([]string, len(old))
					elementDiffers := false
					for j, e := range old {
						s, _ := e.(string)
						out[j] = mp.remap.remapText(s, r)
						elementDiffers = elementDiffers || out[j] != s
					}
					if elementDiffers {
						row[i+1] = out
						differs = true
					}
				}
			}
			if differs {
				changed = append(changed, row)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		if len(changed) > 0 {
			if !created {
				if _, err := tx.Exec(ctx, "create temporary table loadtest_copy_remap ("+strings.Join(defs, ", ")+") on commit drop"); err != nil {
					return nil, err
				}
				created = true
			}
			if _, err := tx.CopyFrom(ctx, pgx.Identifier{"loadtest_copy_remap"}, names, pgx.CopyFromRows(changed)); err != nil {
				return nil, fmt.Errorf("write remapped texts: %w", err)
			}
		}
		if pageCount < copyRemapBatch {
			break
		}
	}
	if _, err := tx.Exec(ctx, "close loadtest_copy_remap_rows"); err != nil {
		return nil, err
	}
	if !created {
		return nil, nil
	}
	return textCols, nil
}

func (mp *copyMultiplier) rooms(ctx context.Context, r int) error {
	_, err := mp.runStep(ctx, copyStepRooms, "", r, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
		select ra.id::text, rv.body
		from loadtest_copy.src_artifacts s
		join artifacts sa on sa.id = s.id
		join artifacts ra on ra.id = loadtest_copy.uid(sa.id, $1)
		join lateral (select `+versions.TextOf("v")+` as body from artifact_versions v where v.artifact_id = sa.id order by v.number desc limit 1) sv on true
		join lateral (select `+versions.TextOf("v")+` as body from artifact_versions v where v.artifact_id = ra.id order by v.number desc limit 1) rv on true
		where sa.kind = 'doc' and rv.body is not null and sv.body is distinct from rv.body
		order by ra.id`, r)
		if err != nil {
			return err
		}
		type room struct{ id, markdown string }
		var seeds []room
		for rows.Next() {
			var x room
			if err := rows.Scan(&x.id, &x.markdown); err != nil {
				rows.Close()
				return err
			}
			seeds = append(seeds, x)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		persist := docs.NewPgVersioned(mp.db)
		for _, x := range seeds {
			seed, err := docs.CopySeedUpdate(x.markdown)
			if err != nil {
				return fmt.Errorf("CopySeedUpdate for %s: %w", x.id, err)
			}
			if err := reseedOneDocumentRoomTx(ctx, tx, persist, x.id, seed); err != nil {
				return fmt.Errorf("seed room of %s: %w", x.id, err)
			}
		}
		return nil
	})
	return err
}

func (mp *copyMultiplier) finishSeededKind(ctx context.Context) error {
	_, err := mp.runStep(ctx, copyStepSeed, "", 0, func(tx pgx.Tx) error {
		seed := copyOneSourceSeed{Multiple: mp.rec.Multiple}
		var after *string
		err := tx.QueryRow(ctx, `select kind, after_id::text from refs_one_source_seed_cursor
			where done_at is null order by position limit 1`).Scan(&seed.Kind, &after)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read where the one source seed stopped: %w", err)
		}
		seed.Inside = after != nil
		for reading := seed.Inside && mp.rec.Multiple > 1; reading; {
			batch, err := refs.SeedOneSourceBatch(ctx, tx, copyOneSourceSeedBatch, text.Origins{}, clock.Real())
			if err != nil {
				return fmt.Errorf("seed the clone's sources to the end of the kind the one source seed stopped inside: %w", err)
			}
			seed.TailRead += int64(batch.Read)
			reading = !batch.NewKind
		}
		if seed.TailRead > 0 {
			if _, err := tx.Exec(ctx, `insert into `+copyOwedSchema+`.refs_one_source_seed_owed (kind, id, enqueued_at)
				select o.kind, o.id, $1 from refs_one_source_seed_owed o
				where not exists (select 1 from `+copyOwedSchema+`.refs_one_source_seed_owed s where s.kind = o.kind and s.id = o.id)`,
				mp.rec.Clone.RecoveryPoint); err != nil {
				return fmt.Errorf("save what the copy's one source seed owed with the snapshot's owed queues: %w", err)
			}
		}
		mp.rec.OneSourceSeed = &seed
		return mp.progress.mark(ctx, tx, copyStepCensus, "", 0, mp.rec)
	})
	return err
}

func (mp *copyMultiplier) numbers(ctx context.Context) error {
	_, err := mp.runStep(ctx, copyStepNumbers, "", 0, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
		update projects p
		set next_number = greatest(p.next_number, lp.n_p * $1 + 1),
		    last_seq = greatest(p.last_seq, lp.s_p * $1)
		from loadtest_copy.projects lp
		where lp.key = p.key`, mp.rec.Multiple); err != nil {
			return fmt.Errorf("move project numbers: %w", err)
		}
		if _, err := tx.Exec(ctx, `
		update search_text_versions_fill
		set event_id = coalesce((select max(id) from events), event_id),
		    event_at = coalesce((select created_at from events where id = (select max(id) from events)), event_at),
		    reach = case when reach is not null then greatest(reach, coalesce((select created_at from events where id = (select max(id) from events)), reach)) else null end,
		    holder = null,
		    updated_at = now()
		where id = 1`); err != nil {
			return fmt.Errorf("move search_text_versions_fill cursor: %w", err)
		}
		if _, err := tx.Exec(ctx, `
		update search_items_fill
		set kind = '', id = '', done = false, completed_at = null`); err != nil {
			return fmt.Errorf("reset search_items_fill cursor: %w", err)
		}
		if _, err := tx.Exec(ctx, `update suggestion_outcome_cursor set event_id = null`); err != nil {
			return fmt.Errorf("move the suggestion outcome cursor to the start of a pass: %w", err)
		}
		return nil
	})
	return err
}

func (mp *copyMultiplier) rebuild(ctx context.Context) error {
	done, err := mp.progress.done(ctx, copyStepRebuild, "", 0)
	if err != nil || done {
		return err
	}
	if err := checkReplicaDeltaVersions(ctx, mp.db.Pool, mp.rec.Multiple); err != nil {
		return err
	}
	if err := truncateNonKeptTables(ctx, mp.db.Pool); err != nil {
		return fmt.Errorf("empty omit, derived and cache tables after the multiply: %w", err)
	}
	tx, err := mp.db.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := rebuildDeltaSearch(ctx, tx, versions.SearchOf("t")+" is null"); err != nil {
		return fmt.Errorf("replicas: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into doc_compaction_owed (artifact_id) select artifact_id from doc_updates group by artifact_id having count(*) > 1`); err != nil {
		return fmt.Errorf("name the documents owing a compaction: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into task_progress_owed (issue_key) select i.key from issues i where `+docs.TaskProgressDrift); err != nil {
		return fmt.Errorf("owe the issues whose task count is drift: %w", err)
	}
	if err := restoreCopiedSearchUpkeep(ctx, tx, mp.rec.Multiple, mp.rec.TimeShiftSeconds); err != nil {
		return err
	}
	if err := restoreOwedQueues(ctx, tx, mp.rec.Multiple, mp.rec.TimeShiftSeconds); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `drop schema if exists loadtest_copy cascade`); err != nil {
		return err
	}
	if err := mp.progress.mark(ctx, tx, copyStepRebuild, "", 0, nil); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (mp *copyMultiplier) loadRemapper(ctx context.Context, tx pgx.Tx) error {
	if mp.remap != nil {
		return nil
	}
	x := &copyRemapper{issues: map[string][]string{}, uuids: map[[16]byte]struct{}{}, projectDocs: map[string]struct{}{}}
	rows, err := tx.Query(ctx, `select old_key, r, new_key from loadtest_copy.issue_map order by old_key, r`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var oldKey, newKey string
		var r int
		if err := rows.Scan(&oldKey, &r, &newKey); err != nil {
			rows.Close()
			return err
		}
		keys := x.issues[oldKey]
		if keys == nil {
			keys = make([]string, mp.rec.Multiple)
			x.issues[oldKey] = keys
		}
		keys[r] = newKey
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, `select id from loadtest_copy.uuid_set`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id [16]byte
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		x.uuids[id] = struct{}{}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, `select project_key || '/' || slug from loadtest_copy.project_docs`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var doc string
		if err := rows.Scan(&doc); err != nil {
			rows.Close()
			return err
		}
		x.projectDocs[doc] = struct{}{}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	mp.remap = x
	return nil
}

type copyRemapper struct {
	issues      map[string][]string
	uuids       map[[16]byte]struct{}
	projectDocs map[string]struct{}
}

// Issues is mentions.Resolver's: a bare key the copy holds is a mention.
func (x *copyRemapper) Issues(keys []string) (map[string]bool, error) {
	out := make(map[string]bool, len(keys))
	for _, k := range keys {
		_, ok := x.issues[k]
		out[k] = ok
	}
	return out, nil
}

// Questions is mentions.Resolver's: the copy rewrites no `#id`, which names a block of the text's own
// document and so stays inside the replica as written.
func (x *copyRemapper) Questions() (map[string]text.Ref, error) { return nil, nil }

// Items is mentions.Resolver's: a short id stays as written.
func (x *copyRemapper) Items([]mentions.Prefix) (map[int]string, error) { return nil, nil }

func (x *copyRemapper) remapText(body string, r int) string {
	located, err := mentions.Mentions(body, text.Origins{}, x)
	if err != nil || len(located) == 0 {
		return body
	}
	var out strings.Builder
	at := 0
	for _, loc := range located {
		if loc.Offset < at {
			continue
		}
		span := text.ReferenceAt(body, loc.Offset)
		if span == "" && loc.IssueKey != "" && strings.HasPrefix(body[loc.Offset:], loc.IssueKey) {
			span = loc.IssueKey
		}
		if span == "" {
			continue
		}
		mapped := x.remapSpan(span, r)
		if mapped == span {
			continue
		}
		out.WriteString(body[at:loc.Offset])
		out.WriteString(mapped)
		at = loc.Offset + len(span)
	}
	if at == 0 {
		return body
	}
	out.WriteString(body[at:])
	return out.String()
}

var (
	copyUUIDToken    = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	copyKeyToken     = regexp.MustCompile(`[A-Z][A-Z0-9]{1,9}-[0-9]+`)
	copySessionToken = regexp.MustCompile(`agent/[A-Za-z0-9._:-]+`)
	copyDocToken     = regexp.MustCompile(`[A-Z][A-Z0-9]{1,9}/[A-Za-z0-9._-]+`)
)

func (x *copyRemapper) remapSpan(span string, r int) string {
	out := copyUUIDToken.ReplaceAllStringFunc(span, func(tok string) string {
		if id, ok := parseUUIDBytes(tok); ok {
			if _, held := x.uuids[id]; held {
				return copyReplicaUUID(tok, r)
			}
		}
		return tok
	})
	out = replaceBounded(out, copyKeyToken, func(s string, start, end int) bool {
		return (start == 0 || !isASCIIAlnum(s[start-1])) && (end == len(s) || !isASCIIDigit(s[end]))
	}, func(tok string) string {
		if keys, ok := x.issues[tok]; ok && r < len(keys) && keys[r] != "" {
			return keys[r]
		}
		return tok
	})
	out = copySessionToken.ReplaceAllStringFunc(out, func(tok string) string { return tok + "-r" + strconv.Itoa(r) })
	out = replaceBounded(out, copyDocToken, func(s string, start, end int) bool {
		return (start == 0 || (!isASCIIAlnum(s[start-1]) && s[start-1] != '/' && s[start-1] != '-')) &&
			(end == len(s) || (!isASCIIAlnum(s[end]) && s[end] != '.' && s[end] != '_' && s[end] != '-'))
	}, func(tok string) string {
		if _, ok := x.projectDocs[tok]; ok {
			return tok + "-r" + strconv.Itoa(r)
		}
		return tok
	})
	return out
}

func replaceBounded(s string, re *regexp.Regexp, bounded func(s string, start, end int) bool, fn func(string) string) string {
	matches := re.FindAllStringIndex(s, -1)
	if len(matches) == 0 {
		return s
	}
	var b strings.Builder
	at := 0
	for _, m := range matches {
		if !bounded(s, m[0], m[1]) {
			continue
		}
		b.WriteString(s[at:m[0]])
		b.WriteString(fn(s[m[0]:m[1]]))
		at = m[1]
	}
	b.WriteString(s[at:])
	return b.String()
}

func isASCIIAlnum(c byte) bool {
	return isASCIIDigit(c) || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isASCIIDigit(c byte) bool { return c >= '0' && c <= '9' }

func copyReplicaUUID(id string, r int) string {
	sum := md5.Sum([]byte(id + ":" + strconv.Itoa(r)))
	h := hex.EncodeToString(sum[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func parseUUIDBytes(s string) ([16]byte, bool) {
	var out [16]byte
	raw, err := hex.DecodeString(strings.ReplaceAll(s, "-", ""))
	if err != nil || len(raw) != 16 {
		return out, false
	}
	copy(out[:], raw)
	return out, true
}

func quotedList(names []string) string {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = quoteIdent(n)
	}
	return strings.Join(quoted, ", ")
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func copyIDFor(recoveryPoint time.Time, multiple int) string {
	m := "auto"
	if multiple > 0 {
		m = strconv.Itoa(multiple)
	}
	return fmt.Sprintf("copy-%s-m%s", recoveryPoint.UTC().Format("20060102T150405Z"), m)
}

func countCopySide(ctx context.Context, pool *store.Pool, rec *copyRecord) error {
	kinds, err := countCopyKinds(ctx, pool)
	if err != nil {
		return err
	}
	byKind := map[string]int64{}
	for _, k := range kinds {
		byKind[k.Kind] = k.Clone
	}
	for i := range rec.Kinds {
		rec.Kinds[i].Copy = byKind[rec.Kinds[i].Kind]
	}
	statuses, err := countIssuesByProjectStatus(ctx, pool)
	if err != nil {
		return err
	}
	index := map[[2]string]int{}
	for i, s := range rec.Census.IssuesByProjectStatus {
		index[[2]string{s.Project, s.Status}] = i
	}
	for _, s := range statuses {
		if i, ok := index[[2]string{s.Project, s.Status}]; ok {
			rec.Census.IssuesByProjectStatus[i].Copy = s.Clone
			continue
		}
		rec.Census.IssuesByProjectStatus = append(rec.Census.IssuesByProjectStatus, copyProjectStatusCount{Project: s.Project, Status: s.Status, Copy: s.Clone})
	}
	sizes, err := measureSizeDistributions(ctx, pool, rec.StartedAt)
	if err != nil {
		return err
	}
	rec.Census.Sizes.Copy = sizes
	return nil
}

func checkCopySizes(rec *copyRecord) error {
	m := int64(rec.Multiple)
	clone, cp := rec.Census.Sizes.Clone, rec.Census.Sizes.Copy
	var failures []string
	for _, d := range []struct {
		name        string
		clone, copy copyDistribution
	}{
		{"issue_bytes", clone.IssueBytes, cp.IssueBytes},
		{"versions_per_document", clone.VersionsPerDocument, cp.VersionsPerDocument},
		{"backlinks_per_issue", clone.BacklinksPerIssue, cp.BacklinksPerIssue},
	} {
		if d.copy.Count != m*d.clone.Count {
			failures = append(failures, fmt.Sprintf("%s count %d, want %d", d.name, d.copy.Count, m*d.clone.Count))
		}
		for _, q := range []struct {
			name        string
			clone, copy float64
		}{
			{"p50", d.clone.P50, d.copy.P50}, {"p90", d.clone.P90, d.copy.P90}, {"p95", d.clone.P95, d.copy.P95},
			{"p99", d.clone.P99, d.copy.P99}, {"max", d.clone.Max, d.copy.Max},
		} {
			if diff := q.copy - q.clone; diff > 0.1*max(q.clone, 1) || -diff > 0.1*max(q.clone, 1) {
				failures = append(failures, fmt.Sprintf("%s %s %.1f, the clone's %.1f", d.name, q.name, q.copy, q.clone))
			}
		}
	}
	if len(cp.AgeBands) != len(clone.AgeBands) {
		failures = append(failures, fmt.Sprintf("%d age bands, the clone's %d", len(cp.AgeBands), len(clone.AgeBands)))
	} else {
		for i, band := range clone.AgeBands {
			if cp.AgeBands[i].Count != m*band.Count {
				failures = append(failures, fmt.Sprintf("age band below %d days holds %d, want %d", band.BelowDays, cp.AgeBands[i].Count, m*band.Count))
			}
		}
	}
	if len(failures) > 0 {
		return fmt.Errorf("the copy's sizes are not the clone's times %d: %s", m, strings.Join(failures, "; "))
	}
	return nil
}
