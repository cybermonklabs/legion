package main

import (
	"cmp"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"math"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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
	copyStepCensus      = "census"
	copyStepScrub       = "scrub"
	copyStepMaps        = "maps"
	copyStepShift       = "shift"
	copyStepTitleCheck  = "title-check"
	copyStepDropIndex   = "dropindex"
	copyStepTexts       = "texts"
	copyStepSpans       = "number spans"
	copyStepPause       = "pause triggers"
	copyStepIssueHashes = "issue hashes"
	copyStepResume      = "resume triggers"
	copyStepReplicate   = "replicate"
	copyStepBulk        = "bulk"
	copyStepRooms       = "rooms"
	copyStepRoomShard   = "rooms shard"
	copyStepBuildIndex  = "buildindex"
	copyStepNumbers     = "numbers"
	copyStepRebuild     = "rebuild"
	copyStepSettle      = "settle"
	copyStepConstraints = "constraints"
	copyStepSearch      = "search-items"
	copyStepCoverage    = "coverage"
	copyStepCoverageAt  = "coverage at"
	copyStepOwed        = "owed"
	copyStepSeed        = "seed"
	copyStepTrees       = "trees"
	copyStepVacuum      = "vacuum"
	copyStepRepeats     = "repeats"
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
	if err := saveOwedMarks(ctx, tx); err != nil {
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
	if err := restoreOwedMarks(ctx, tx, multiple); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `drop schema if exists `+copyOwedSchema+` cascade`); err != nil {
		return fmt.Errorf("drop schema %s: %w", copyOwedSchema, err)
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
	return p.markRaw(ctx, q, step, table, replica, raw)
}

func (p copyProgress) markRaw(ctx context.Context, q copyExecer, step, table string, replica int, raw []byte) error {
	_, err := q.Exec(ctx, `insert into public.loadtest_copy_progress (copy_id, step, table_name, replica, record, done_at)
		values ($1, $2, $3, $4, $5::jsonb, clock_timestamp())
		on conflict (copy_id, step, table_name, replica) do update set record = excluded.record`,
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
	"artifact_reviews":              {"artifact_versions", "artifact_version_forms"},
	"document_block_versions":       {"artifact_versions"},
	"search_text_versions":          {"artifact_versions"},
	"user_threads":                  {"asks", "comments", "messages"},
	"session_titles":                {"events"},
	"priority_tuples":               {"issues"},
	"workflow_nodes":                {"issues"},
	"workflow_tuples":               {"workflow_nodes"},
	"embeddings":                    {"artifact_deletions", "artifact_versions", "artifacts", "asks", "comments", "embedding_issue_sources", "issues", "messages"},
	"meaning_vectors":               {"embeddings"},
	"ask_block_state":               {"asks", "comments", "messages"},
	"comment_block_state":           {"asks", "comments", "messages"},
	"message_block_state":           {"asks", "comments", "messages"},
	"delivery_rank_issue_revisions": {"issue_links", "issues"},
	"issue_role_holder_revisions":   {"issue_role_holders", "issue_role_session_holders"},
	"issue_role_session_holders":    {"issue_role_holders"},
	"legion_current":                {"legion_observations"},
	"check_state_serials":           {"artifact_reviews"},
	"check_state_pull_scope_owed":   {"issues"},
	"comment_list_marks":            {"artifacts", "issues"},
	"comment_watermarks":            {"artifacts", "issues"},
	"doc_ask_block_authors":         {"artifacts"},
	"item_person_mentions":          {"asks", "comments", "messages"},
	"question_document_revisions":   {"artifacts"},
	"question_owner_revisions":      {"artifacts", "issues"},
	"question_version_revisions":    {"artifacts"},
}

var copyReplicaIDs = map[string][]string{
	"issue_close_requests":         {"request_id"},
	"workflow_people_waits":        {"id"},
	"workflow_run_launches":        {"binding_id"},
	"workflow_task_attempts":       {"id"},
	"workflow_task_failure_rounds": {"id"},
	"workflow_task_imports":        {"import_id"},
	"workflow_task_slots":          {"release_id"},
	"workflow_task_take_requests":  {"request_id"},
	"workflow_task_waits":          {"id"},
}

func copyReplicatedTables(meta map[string]*copyTableMeta) (order []string, deferred map[string][]string) {
	var tables []string
	for name, rule := range copyRules {
		if rule.replicated() && meta[name] != nil {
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

// copyFunctionsSQL writes a replica's columns from its source's. evbound writes an order boundary
// (EventBoundaryCols): what stood before it in the source stands before it in the replica, and what
// stood after it, after it. It takes the source's newest event at or below the boundary from events,
// where every replica's id is above each number drawn before the maps and above each boundary, so
// that a map that lacks the event's replica is an error rather than an earlier boundary.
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
create function loadtest_copy.evbound(bound bigint, rr integer) returns bigint language plpgsql stable as $f$
declare
	source bigint;
	image bigint;
begin
	if bound is null or bound = 0 then
		return bound;
	end if;
	select e.id into source from public.events e where e.id <= bound order by e.id desc limit 1;
	if source is null then
		return 0;
	end if;
	select m.new_id into image from loadtest_copy.event_map m where m.old_id = source and m.r = rr;
	if image is null then
		raise exception 'the event map holds no event % for replica %, which is the newest at or below the boundary %', source, rr, bound;
	end if;
	return image;
end
$f$;
create function loadtest_copy.evs(bigint[], integer) returns bigint[] language sql stable as $f$
	select case when $1 is null then null else array(select loadtest_copy.ev(x, $2) from unnest($1) with ordinality u(x, o) order by o) end
$f$;
create function loadtest_copy.vec(vector, integer) returns vector language sql immutable as $f$
	select case when $1 is null then null else (
		with n as (
			select o, x + 0.002 * (hashtext($2::text || ':' || o::text)::float8 / 2147483648.0) as y
			from unnest($1::real[]) with ordinality u(x, o))
		select array_agg((y / (select sqrt(sum(y * y)) from n))::real order by o)::vector from n) end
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
-- ids takes no key that follows a letter or a digit, and an escape of JSON text, such as \n, ends in one. So a
-- character that JSON text never holds stands after each escape while ids reads it.
create function loadtest_copy.idsjt(j text, rr integer) returns text language plpgsql stable as $f$
begin
	if j ~ '\\(u[0-9a-f]{4}|[bfnrt])[A-Z][A-Z0-9]{1,9}[-/]' then
		return replace(loadtest_copy.ids(regexp_replace(j, '\\(u[0-9a-f]{4}|.)', '\\\1' || chr(1), 'g'), rr), chr(1), '');
	end if;
	return loadtest_copy.ids(j, rr);
end
$f$;
create function loadtest_copy.idsj(jsonb, integer) returns jsonb language sql stable as $f$
	select loadtest_copy.idsjt($1::text, $2)::jsonb
$f$;
` + copyMaskFunctionsSQL + copyTimeFunctionsSQL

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

func copySessionFunctionsSQL() string {
	daemon := store.QuoteLiteral(contracts.LegionDaemonSessionPrefix)
	agent := store.QuoteLiteral(contracts.AgentTopicPrefix)
	project := store.QuoteLiteral(contracts.ProjectKeyPattern)
	rest := "substr($1, length(" + agent + ") + 1)"
	sessionKind := store.QuoteLiteral(graphstore.KindSession)
	sessionPage := store.QuoteLiteral(graphstore.SessionPageID(""))
	return `
create function loadtest_copy.ses(text, integer) returns text language sql immutable as $f$
	select case when $1 is null or $1 = '' then $1
		when starts_with($1, ` + daemon + `) and substr($1, length(` + daemon + `) + 1) ~ ` + project + ` then $1
		else $1 || '-r' || $2 end
$f$;
create function loadtest_copy.sesa(text[], integer) returns text[] language sql immutable as $f$
	select case when $1 is null then null else array(select loadtest_copy.ses(x, $2) from unnest($1) with ordinality u(x, o) order by o) end
$f$;
-- A session stands under a key that names one, as the id of an object of the kind session, in a target or in a
-- topic. named says which of these a value's key makes it, for the elements of a list too. Most of a payload names no
-- session, and a value is walked only where its key or its text speaks of one.
create function loadtest_copy.sesj(p jsonb, r integer, named text default null) returns jsonb language plpgsql immutable as $f$
begin
	case jsonb_typeof(p)
	when 'object' then
		return (select coalesce(jsonb_object_agg(k.key, case when k.named is not null or k.value::text ~ 'session|"topics"'
				then loadtest_copy.sesj(k.value, r, k.named) else k.value end), '{}'::jsonb)
			from (select e.key, e.value, case
				when e.key ~ '(^|_)session(s|_id)?$' or e.key = 'id' and p->>'kind' = ` + sessionKind + ` then 'session'
				when e.key ~ '(^|_)(targets?|route)$' then 'target'
				when e.key = 'topics' then 'topic' end as named from jsonb_each(p) e) k);
	when 'array' then
		return (select coalesce(jsonb_agg(loadtest_copy.sesj(a.value, r, named) order by a.o), '[]'::jsonb)
			from jsonb_array_elements(p) with ordinality a(value, o));
	when 'string' then
		return case
			when named = 'session' then to_jsonb(loadtest_copy.ses(p #>> '{}', r))
			when named = 'target' and starts_with(p #>> '{}', 'session:') then to_jsonb('session:' || loadtest_copy.ses(substr(p #>> '{}', 9), r))
			when named = 'topic' then to_jsonb(loadtest_copy.topic(p #>> '{}', r))
			else p end;
	else
		return p;
	end case;
end
$f$;
create function loadtest_copy.actorobj(a jsonb, r integer) returns jsonb language sql immutable as $f$
	select a
		|| case when a->>'kind' = 'session' and jsonb_typeof(a->'id') = 'string'
			then jsonb_build_object('id', loadtest_copy.ses(a->>'id', r)) else '{}'::jsonb end
		|| case when jsonb_typeof(a->'act'->'session') = 'string'
			then jsonb_build_object('act', (a->'act') || jsonb_build_object('session', loadtest_copy.ses(a->'act'->>'session', r))) else '{}'::jsonb end
$f$;
create function loadtest_copy.actor(a jsonb, r integer) returns jsonb language sql immutable as $f$
	select case jsonb_typeof(a)
		when 'object' then loadtest_copy.actorobj(a, r)
		when 'array' then (select coalesce(jsonb_agg(case when jsonb_typeof(x.value) = 'object' then loadtest_copy.actorobj(x.value, r) else x.value end order by x.o), '[]'::jsonb)
			from jsonb_array_elements(a) with ordinality x(value, o))
		else a end
$f$;
create function loadtest_copy.topic(text, integer) returns text language sql immutable as $f$
	select case
		when not starts_with($1, ` + agent + `) then $1
		when strpos(` + rest + `, '.') = 0 then ` + agent + ` || loadtest_copy.ses(` + rest + `, $2)
		when ` + rest + ` ~ '^[^.]+\.[^.*>]+$' and (split_part(` + rest + `, '.', 1) ~ ` + project + ` or split_part(` + rest + `, '.', 1) = ` + store.QuoteLiteral(contracts.NoProject) + `)
			then ` + agent + ` || split_part(` + rest + `, '.', 1) || '.' || loadtest_copy.ses(split_part(` + rest + `, '.', 2), $2)
		else $1 end
$f$;
create function loadtest_copy.topica(text[], integer) returns text[] language sql immutable as $f$
	select case when $1 is null then null else array(select loadtest_copy.topic(x, $2) from unnest($1) with ordinality u(x, o) order by o) end
$f$;
create function loadtest_copy.topicj(jsonb, integer) returns jsonb language sql immutable as $f$
	select case when jsonb_typeof($1) = 'object'
		then (select coalesce(jsonb_object_agg(loadtest_copy.topic(k.key, $2), k.value), '{}'::jsonb) from jsonb_each($1) k)
		else $1 end
$f$;
create function loadtest_copy.target(text, integer) returns text language sql stable as $f$
	select case when starts_with($1, 'session:') then 'session:' || loadtest_copy.ses(substr($1, 9), $2) else loadtest_copy.ids($1, $2) end
$f$;
create function loadtest_copy.targeta(text[], integer) returns text[] language sql stable as $f$
	select case when $1 is null then null else array(select loadtest_copy.target(x, $2) from unnest($1) with ordinality u(x, o) order by o) end
$f$;
-- A fact's value can be JSON as text. An answer is a person's plain text, whatever it looks like.
create function loadtest_copy.factvalue(kind text, v text, r integer) returns text language sql stable as $f$
	select case when $1 <> ` + store.QuoteLiteral(graphstore.TupleAnswer) + ` and $2 ~ '^[[{]' and pg_input_is_valid($2, 'json')
		then loadtest_copy.idsjt($2, $3) else loadtest_copy.ids($2, $3) end
$f$;
create function loadtest_copy.node(text, text, integer) returns text language sql stable as $f$
	select case when $1 = ` + sessionKind + ` then loadtest_copy.ses($2, $3)
		when $1 = ` + store.QuoteLiteral(graphstore.KindPage) + ` and starts_with($2, ` + sessionPage + `)
			then ` + sessionPage + ` || loadtest_copy.ses(substr($2, length(` + sessionPage + `) + 1), $3)
		else loadtest_copy.ids($2, $3) end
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

	writeWorkers  int
	serverCommit  string
	imageMigrated bool
	boundaries    []string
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

func copyReplicaEndCheck(logger *log.Logger, r int, took time.Duration, left int, indexAllowance time.Duration, now, endBy time.Time) error {
	need := time.Duration(left)*took + indexAllowance
	end := now.Add(need)
	rest, forecast := fmt.Sprintf("the %d replicas left", left), "the index builds are not in that forecast"
	if indexAllowance > 0 {
		rest += fmt.Sprintf(" and the index builds' allowance of %s", indexAllowance)
		forecast = fmt.Sprintf("that forecast allows %s for the index builds", indexAllowance)
	}
	logger.Printf("replica %d took %s; %d replicas left, so the multiply ends at about %s; %s", r, took.Round(time.Second), left, end.UTC().Format(time.RFC3339), forecast)
	if endBy.IsZero() || !end.After(endBy) {
		return nil
	}
	next := "the next replica"
	if left == 0 {
		next = "the index builds"
	}
	return fmt.Errorf("replica %d took %s, so %s need about %s and the multiply would end at about %s, after -end-by %s: the copy stops before %s",
		r, took.Round(time.Second), rest, need.Round(time.Second), end.UTC().Format(time.RFC3339), endBy.UTC().Format(time.RFC3339), next)
}

func multiplyCopy(ctx context.Context, database *store.Store, rec *copyRecord, opts copyOptions, progress copyProgress) error {
	meta, err := loadCopyTableMeta(ctx, database.Pool)
	if err != nil {
		return err
	}
	mp := &copyMultiplier{db: database, progress: progress, rec: rec, meta: meta, writeWorkers: cmp.Or(opts.WriteWorkers, copyWriteWorkers), serverCommit: opts.ServerCommit, imageMigrated: opts.ImageMigrated}
	if opts.StopAfterSteps > 0 {
		mp.stopper = &copyStopper{left: opts.StopAfterSteps}
	}
	tables, deferred := copyReplicatedTables(meta)
	mp.deferred = deferred
	if rec.Multiple > 1 {
		mp.boundaries = copyBoundaryTables(meta)
	}
	if err := mp.refuseStepsWithoutBoundaries(ctx); err != nil {
		return err
	}
	if err := setKeyTriggers(ctx, database.Pool, false); err != nil {
		return err
	}
	logger := newLogger("copy")
	if err := mp.fillSource(ctx, logger, opts); err != nil {
		return err
	}

	if err := mp.maps(ctx, tables); err != nil {
		return err
	}
	tupleIndexes, vectorIndexes := copyIndexSets(opts)
	partitionIndexes := copyPartitionIndexSet(opts)
	versionIndexes := copyVersionIndexSet(opts)
	if err := mp.dropIndexes(ctx, vectorIndexes); err != nil {
		return err
	}
	earlySets, lateSets := []copyIndexSet{tupleIndexes, partitionIndexes, versionIndexes}, []copyIndexSet(nil)
	if os.Getenv("LOADTEST_DROP_LATE") != "" {
		earlySets, lateSets = earlySets[:2], earlySets[2:]
	}
	if mp.rec.Multiple > 1 {
		for _, set := range earlySets {
			written, err := progress.done(ctx, copyStepReplicate, set.table, mp.rec.Multiple-1)
			if err != nil {
				return err
			}
			if !written {
				if err := mp.dropIndexes(ctx, set); err != nil {
					return err
				}
			}
		}
	}
	if err := mp.shiftTimes(ctx, logger); err != nil {
		return err
	}
	if mp.rec.Multiple > 1 {
		for _, set := range lateSets {
			written, err := progress.done(ctx, copyStepReplicate, set.table, mp.rec.Multiple-1)
			if err != nil {
				return err
			}
			if !written {
				if err := mp.dropIndexes(ctx, set); err != nil {
					return err
				}
			}
		}
	}
	if err := mp.finishSeed(ctx); err != nil {
		return err
	}
	if rec.carriesKeys() {
		if err := mp.fillStoredKeys(ctx, logger); err != nil {
			return err
		}
	}
	if err := mp.writeTexts(ctx, logger, opts, tables); err != nil {
		return err
	}
	indexesBuilt, err := progress.done(ctx, copyStepBuildIndex, "", 0)
	if err != nil {
		return err
	}
	indexAllowance := opts.IndexAllowance
	if indexesBuilt {
		indexAllowance = 0
	}
	if mp.rec.Multiple > 1 {
		if !indexesBuilt {
			if err := mp.reserveNumbers(ctx, tables); err != nil {
				return err
			}
		}
		if err := mp.listOwnReviewPins(ctx); err != nil {
			return err
		}
		if err := mp.cutReplicas(ctx, opts, tables); err != nil {
			return err
		}
		if err := mp.pauseQuietTriggers(ctx); err != nil {
			return err
		}
	}
	for r := 1; r < mp.rec.Multiple; r++ {
		began := time.Now()
		if rec.carriesKeys() {
			if err := mp.replicateSessions(ctx, r); err != nil {
				return fmt.Errorf("replicate agent_sessions replica %d: %w", r, err)
			}
		}
		for _, table := range tables {
			if err := mp.replicate(ctx, logger, table, r); err != nil {
				return fmt.Errorf("replicate %s replica %d: %w", table, r, err)
			}
		}
		for _, table := range tables {
			if err := mp.writeDeferred(ctx, table, r); err != nil {
				return fmt.Errorf("deferred columns of %s replica %d: %w", table, r, err)
			}
		}
		if err := mp.writeBulk(ctx, logger, r); err != nil {
			return fmt.Errorf("replica %d: %w", r, err)
		}
		if err := mp.rooms(ctx, logger, r); err != nil {
			return fmt.Errorf("seed rooms of replica %d: %w", r, err)
		}
		if err := copyReplicaEndCheck(logger, r, time.Since(began), mp.rec.Multiple-1-r, indexAllowance, time.Now(), opts.EndBy); err != nil {
			return err
		}
	}
	if mp.rec.Multiple > 1 {
		if err := mp.hashIssueTexts(ctx); err != nil {
			return err
		}
		if err := mp.resumeQuietTriggers(ctx); err != nil {
			return err
		}
	}
	if err := mp.markRepeats(ctx); err != nil {
		return err
	}
	if !indexesBuilt {
		if err := mp.rebuildNumberKeys(ctx, logger, tupleIndexes); err != nil {
			return err
		}
		if err := mp.buildIndexes(ctx, logger, opts.EndBy, tupleIndexes, vectorIndexes, partitionIndexes, versionIndexes); err != nil {
			return err
		}
	}
	if err := mp.numbers(ctx); err != nil {
		return err
	}
	if err := mp.rebuild(ctx); err != nil {
		return err
	}
	if err := mp.restoreConstraints(ctx); err != nil {
		return err
	}
	if !mp.imageMigrated || mp.rec.WriteDisplayTrees {
		if err := mp.writeTrees(ctx, logger); err != nil {
			return err
		}
	}
	if !mp.imageMigrated {
		if err := mp.writeSearchItems(ctx, logger, opts); err != nil {
			return err
		}
	} else if _, err := database.Pool.Exec(ctx, "drop schema if exists "+copyScratchSchema+" cascade"); err != nil {
		return err
	}
	if err := checkCopyScratchGone(ctx, database.Pool); err != nil {
		return err
	}
	if err := setKeyTriggers(ctx, database.Pool, true); err != nil {
		return err
	}
	if rec.carriesKeys() {
		if err := openServerKeyFill(ctx, database.Pool); err != nil {
			return err
		}
	}
	if err := mp.vacuumLarge(ctx, logger, cmp.Or(opts.VacuumFrom, copyWriteShardBytes)); err != nil {
		return err
	}
	if err := mp.renewStatistics(ctx, copyStepStatistics, logger); err != nil {
		return err
	}
	if rec.Multiple > 1 {
		if rec.RoomsKept, err = mp.roomsKept(ctx, 1, rec.Multiple-1); err != nil {
			return err
		}
	}
	logger.Printf("the schema %s is gone, which the title check left out of its count", copyScratchSchema)
	return nil
}

// copyBoundaryMark names the form in which the multiply keeps an order boundary (evbound), with a
// version that a change of that form moves. Each step that the boundaries of the replicas rest on
// records it with its work, so that a resume tells such a step of another multiply from its own.
const copyBoundaryMark = `{"event_boundaries": "newest-event-at-or-below/1"}`

func copyBoundaryTables(meta map[string]*copyTableMeta) []string {
	var tables []string
	for name, rule := range copyRules {
		if table := meta[name]; table != nil && slices.ContainsFunc(rule.EventBoundaryCols, func(c string) bool { return table.column(c).UDT == "int8" }) {
			tables = append(tables, name)
		}
	}
	slices.Sort(tables)
	return tables
}

// boundariesRestOn says whether the order boundaries of the replicas rest on a step: on the maps, on
// the pause of the triggers that would compute them, or on the rows of a table that has one.
func (mp *copyMultiplier) boundariesRestOn(step, table string) bool {
	if len(mp.boundaries) == 0 {
		return false
	}
	switch step {
	case copyStepMaps, copyStepPause:
		return true
	case copyStepReplicate, copyStepReplicate + " shard":
		name, _, _ := strings.Cut(table, "#")
		return slices.Contains(mp.boundaries, name)
	}
	return false
}

// refuseStepsWithoutBoundaries refuses to resume a copy that holds a step made without
// copyBoundaryMark. Its replicas' boundaries are wrong or would come out so, and the resume, which
// skips each step that is done, would pass them on.
func (mp *copyMultiplier) refuseStepsWithoutBoundaries(ctx context.Context) error {
	if len(mp.boundaries) == 0 {
		return nil
	}
	rows, err := mp.db.Pool.Query(ctx, `select step, table_name, replica from public.loadtest_copy_progress
		where copy_id = $1 and not coalesce(record @> $2::jsonb, false) order by done_at, step, table_name, replica`, mp.progress.copyID, copyBoundaryMark)
	if err != nil {
		return fmt.Errorf("read the copy's steps made without order boundaries: %w", err)
	}
	var step, table, made string
	var replica int
	if _, err := pgx.ForEachRow(rows, []any{&step, &table, &replica}, func() error {
		if made == "" && mp.boundariesRestOn(step, table) {
			made = step
			if table != "" {
				made += fmt.Sprintf(" of %s, replica %d", table, replica)
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("read the copy's steps made without order boundaries: %w", err)
	}
	if made != "" {
		return fmt.Errorf("the copy's step %s was made by a multiply that does not keep the order boundaries of %s as this one does, and no later step sets them right: copy the dump again from its start",
			made, strings.Join(mp.boundaries, ", "))
	}
	return nil
}

func (mp *copyMultiplier) runStep(ctx context.Context, step, table string, replica int, fn func(tx pgx.Tx) error) (bool, error) {
	return mp.runRecordedStep(ctx, step, table, replica, func(tx pgx.Tx) ([]byte, error) {
		var record []byte
		if mp.boundariesRestOn(step, table) {
			record = []byte(copyBoundaryMark)
		}
		return record, fn(tx)
	})
}

func (mp *copyMultiplier) runRecordedStep(ctx context.Context, step, table string, replica int, fn func(tx pgx.Tx) ([]byte, error)) (bool, error) {
	done, err := mp.progress.done(ctx, step, table, replica)
	if err != nil || done {
		return false, err
	}
	began := time.Now()
	tx, err := mp.db.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	record, err := fn(tx)
	if err != nil {
		return false, err
	}
	if err := mp.progress.markRaw(ctx, tx, step, table, replica, record); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	newLogger("copy").Print(stepEnded(step, table, replica, time.Since(began)))
	return true, nil
}

func stepEnded(step, table string, replica int, took time.Duration) string {
	line := "step " + step
	if table != "" {
		line += " of " + table
	}
	if replica > 0 {
		line += fmt.Sprintf(", replica %d,", replica)
	}
	return line + fmt.Sprintf(" ended in %.3f s", took.Seconds())
}

const copyIssueHash = `encode(sha256(convert_to(%s, 'UTF8')), 'hex')`

const copyIssueText = `public.issue_embedding_text(i.title, public.issue_embedding_spec(i.key))`

var copyIssueHashes = `with sources as materialized (
	select i.key from public.issues i join public.embeddings e on e.kind = 'issue' and e.id = i.key
	where exists (select from loadtest_copy.issue_map m where m.old_key = i.key)
	  and e.embedding is not null and not e.dead and e.embedded_hash = e.content_hash
	  and e.content_hash = ` + fmt.Sprintf(copyIssueHash, copyIssueText) + `
)
update public.embeddings e set text_snapshot = own.text, content_hash = own.hash, embedded_hash = own.hash
from sources s
join loadtest_copy.issue_map m on m.old_key = s.key
join public.issues i on i.key = m.new_key
cross join lateral (
	select t.text, ` + fmt.Sprintf(copyIssueHash, "t.text") + ` as hash
	from (select ` + copyIssueText + ` as text offset 0) t offset 0
) own
where e.kind = 'issue' and e.id = m.new_key and own.hash <> e.content_hash`

// hashIssueTexts gives the replicas of an issue whose vector is of its present text the hash of their
// own text, which names their own keys, addresses and ids. With their source's hash the server would
// make a new vector of each such replica. A replica whose source owes a vector keeps owing it. The
// step runs before the vector indexes are built, since content_hash and embedded_hash stand in their
// predicates, so each row would enter them again. The trigger that is off meanwhile refreshes the
// coverage of each issue of the update, under an advisory lock for each until the transaction ends,
// more than a server has room for. The rebuild refreshes every issue.
func (mp *copyMultiplier) hashIssueTexts(ctx context.Context) error {
	if _, err := mp.runStep(ctx, copyStepIssueHashes, "", 0, func(tx pgx.Tx) error {
		resume, err := pauseTriggers(ctx, tx, []string{"search_coverage_embeddings_update"}, nil)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, copyIssueHashes); err != nil {
			return err
		}
		return resume()
	}); err != nil {
		return fmt.Errorf("give the replicas' issues the hash of their own text: %w", err)
	}
	return nil
}

const copyRepeatRanges = 256

func (mp *copyMultiplier) markRepeats(ctx context.Context) error {
	rows, err := mp.db.Pool.Query(ctx, `select p.key from public.projects p
		where exists (select from public.meaning_vectors m where m.project_key = p.key and m.kind in ('document_block', 'comment_block'))
		order by p.key`)
	if err != nil {
		return fmt.Errorf("read the projects that hold document or comment windows: %w", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the projects that hold document or comment windows: %w", err)
	}
	for _, project := range projects {
		for i := range copyRepeatRanges {
			var lo string
			if i > 0 {
				lo = fmt.Sprintf("%02x", i)
			}
			var hi *string
			if i+1 < copyRepeatRanges {
				next := fmt.Sprintf("%02x", i+1)
				hi = &next
			}
			if _, err := mp.runStep(ctx, copyStepRepeats, project, i, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `select public.meaning_vectors_set_repeats($1, null, $2, $3)`, project, lo, hi)
				return err
			}); err != nil {
				return fmt.Errorf("mark the repeated windows of %s's owners from %q: %w", project, lo, err)
			}
		}
	}
	return nil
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
			`create table loadtest_copy.shards (use text, table_name text, number integer, from_block bigint, upto_block bigint)`,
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
		for _, table := range mp.boundaries {
			for _, col := range copyRules[table].EventBoundaryCols {
				if mp.meta[table].column(col).UDT != "int8" {
					continue
				}
				if _, err := tx.Exec(ctx, fmt.Sprintf(`select setval('events_id_seq', greatest((select max(%s) from %s), (select last_value from events_id_seq)))`,
					quoteIdent(col), quoteIdent(table))); err != nil {
					return fmt.Errorf("move the event sequence above %s.%s: %w", table, col, err)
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
		if err := setConstraintsAside(ctx, tx); err != nil {
			return err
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
			for _, column := range copyReplicaIDs[table] {
				if meta.column(column).Name == "" {
					continue
				}
				if _, err := tx.Exec(ctx, fmt.Sprintf(`insert into loadtest_copy.uuid_set select %[1]s from %[2]s where %[1]s is not null on conflict do nothing`,
					quoteIdent(column), quoteIdent(table))); err != nil {
					return fmt.Errorf("uuid set of %s.%s: %w", table, column, err)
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
		if _, err := tx.Exec(ctx, copySessionFunctionsSQL()); err != nil {
			return fmt.Errorf("copy functions over sessions: %w", err)
		}
		if _, err := tx.Exec(ctx, copyJSONFunctionSQL); err != nil {
			return fmt.Errorf("copy function over stored documents: %w", err)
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

// shiftTimes moves the times of each table in a transaction of its own, the largest tables first and
// as many at once as the copy has connections, since one connection takes hours for them all.
func (mp *copyMultiplier) shiftTimes(ctx context.Context, logger *log.Logger) error {
	names, err := mp.largestFirst(ctx)
	if err != nil {
		return err
	}
	return inParallel(ctx, mp.writeWorkers, names, func(ctx context.Context, table string) error {
		began := time.Now()
		shifted, err := mp.shiftTable(ctx, table)
		if err != nil {
			return fmt.Errorf("shift the times of %s: %w", table, err)
		}
		if took := time.Since(began); shifted && took >= time.Second {
			logger.Printf("%s: %s in %s", copyStepShift, table, took.Round(time.Millisecond))
		}
		return nil
	})
}

func (mp *copyMultiplier) largestFirst(ctx context.Context) ([]string, error) {
	rows, err := mp.db.Pool.Query(ctx, `select t.name from unnest($1::text[]) t (name) order by (
		select coalesce(sum(pg_table_size(p.oid)), 0) from (
			select ('public.' || quote_ident(t.name))::regclass::oid union select relid from pg_partition_tree(('public.' || quote_ident(t.name))::regclass)) p (oid)) desc, t.name`,
		slices.Sorted(maps.Keys(mp.meta)))
	if err != nil {
		return nil, fmt.Errorf("order the tables by size: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (mp *copyMultiplier) shiftTable(ctx context.Context, table string) (bool, error) {
	if !copyKeepsRows(table) {
		return false, nil
	}
	sets, args := mp.timeSets(table, copyRules[table].OwnTimes)
	if len(sets) == 0 {
		return false, nil
	}
	return mp.runStep(ctx, copyStepShift, table, 0, func(tx pgx.Tx) error {
		if len(args) == 0 {
			return nil
		}
		return updateWithoutTriggers(ctx, tx, table, sets, "", args...)
	})
}

// timeSets gives what moves the times of a table's rows, where own says that a server on the copy can have
// written some of them (ownTimeSQL). There are no arguments where the shift is under a second and moves none.
func (mp *copyMultiplier) timeSets(table string, own bool) (sets []string, args []any) {
	shift, bound := mp.rec.TimeShiftSeconds, ""
	if shift >= 1 || shift <= -1 {
		bound = "$1"
	}
	for _, c := range mp.meta[table].Columns {
		col := quoteIdent(c.Name)
		out, timed := copyShifted(table, c, col, bound)
		if !timed {
			continue
		}
		if c.TimeTZ && own {
			out = mp.rec.ownTimeSQL(col, out)
		}
		sets = append(sets, col+" = "+out)
	}
	if bound == "" {
		return sets, nil
	}
	args = []any{shift}
	if own {
		args = append(args, mp.rec.ownTimeArgs()...)
	}
	return sets, args
}

// copyKeepsRows says whether the copy holds the source's rows of a table.
func copyKeepsRows(table string) bool {
	rule, ok := copyRules[table]
	return ok && rule.Table != copyRuleOmit && rule.Table != copyRuleOwed && table != "schema_migrations"
}

func copyShifted(table string, c copyColumn, expr, shift string) (out string, timed bool) {
	if shift != "" {
		if moved, ok := copyTimesMoved(table, c, expr, shift); ok {
			return moved, true
		}
	}
	switch {
	case c.Generated:
	case c.TimeTZ && shift == "":
		return expr, true
	case table == "priority_members" && c.Name == "newest_event_hour":
		return `case when last_seq > 0 and last_event_at_seq = last_seq
			then date_bin('1 hour', last_event_at + make_interval(secs => ` + shift + `), timestamptz '2000-01-01 00:00:00+00') end`, true
	case c.TimeTZ:
		return "(" + expr + ") + make_interval(secs => " + shift + ")", true
	}
	return expr, false
}

func copyShiftLiteral(shift float64) string {
	if shift >= 1 || shift <= -1 {
		return strconv.FormatFloat(shift, 'f', -1, 64) + "::float8"
	}
	return ""
}

// updateWithoutTriggers updates a table's rows with its triggers off, and turns them on again in the same
// transaction.
func updateWithoutTriggers(ctx context.Context, tx pgx.Tx, table string, sets []string, where string, args ...any) error {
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
	ident := quoteIdent(table)
	update := fmt.Sprintf("update %s set %s", ident, strings.Join(sets, ", "))
	if where != "" {
		update += " where " + where
	}
	if len(triggers) == 0 {
		if _, err := tx.Exec(ctx, update, args...); err != nil {
			return fmt.Errorf("update %s: %w", table, err)
		}
		return nil
	}
	batch := &pgx.Batch{QueuedQueries: make([]*pgx.QueuedQuery, 0, 2*len(triggers)+1)}
	for _, trigger := range triggers {
		batch.Queue(fmt.Sprintf("alter table %s disable trigger %s", ident, quoteIdent(trigger.Name)))
	}
	batch.Queue(update, args...)
	for _, trigger := range triggers {
		mode := "enable"
		if trigger.Enabled == "A" {
			mode = "enable always"
		}
		batch.Queue(fmt.Sprintf("alter table %s %s trigger %s", ident, mode, quoteIdent(trigger.Name)))
	}
	br := tx.SendBatch(ctx, batch)
	var firstErr error
	for i := range batch.QueuedQueries {
		if _, err := br.Exec(); err != nil && firstErr == nil {
			var preprocessing pgx.ErrPreprocessingBatch
			if errors.As(err, &preprocessing) {
				for j, query := range batch.QueuedQueries {
					if query.SQL == preprocessing.SQL() {
						i = j
						break
					}
				}
				err = preprocessing.Unwrap()
			}
			switch {
			case i < len(triggers):
				firstErr = fmt.Errorf("disable trigger %s of %s: %w", triggers[i].Name, table, err)
			case i == len(triggers):
				firstErr = fmt.Errorf("update %s: %w", table, err)
			default:
				firstErr = fmt.Errorf("enable trigger %s of %s: %w", triggers[i-len(triggers)-1].Name, table, err)
			}
		}
	}
	if err := br.Close(); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

func (meta *copyTableMeta) column(name string) copyColumn {
	for _, c := range meta.Columns {
		if c.Name == name {
			return c
		}
	}
	return copyColumn{}
}

var copyReportAnswers = map[string]bool{"workflow_run_report_acceptances": true, "workflow_run_report_refusals": true}

const copyAnswerOwnerSQL = `case when t.key_owner ~ '^delegation:"[^"\\]*":"[^"\\]*"$'
	then 'delegation:"' || loadtest_copy.ses(split_part(t.key_owner, '"', 2), $1) || '":"' || loadtest_copy.ses(split_part(t.key_owner, '"', 4), $1) || '"'
	else loadtest_copy.ids(t.key_owner, $1) end`

// copySharedRowEvents are the events that speak of a row that every replica shares (copyRuleGlobal). That row keeps
// the source's session, so their payloads do too.
var copySharedRowEvents = []string{
	"deploy.written", "project.controller_changed",
	"settings.architecture_source.updated", "settings.repo_project.updated", "settings.spec_source.updated",
}

func columnExpr(table string, rule copyTableRule, c copyColumn) (string, bool) {
	if c.Generated {
		return "", false
	}
	col := "t." + quoteIdent(c.Name)
	if shape := copyJSONShapes[table][c.Name]; shape != nil {
		return shape.replicaSQL(col, c.UDT), true
	}
	switch {
	case table == "check_state_serials" && (c.Name == "basis_owed" || c.Name == "parent_verification_owed"):
		return "case when " + col + " is not null then " + copyOwedToken + " end", true
	case table == "artifact_reviews" && c.Name == "content_sha256":
		return copyReviewPinSQL, true
	case table == "issue_role_holder_revisions" && c.Name == "xid":
		return "pg_current_xact_id()", true
	case c.UDT == "xid8" && table != "check_state_pull_scope_owed":
		return "", false
	case table == "events" && c.Name == "id":
		return "em.new_id", true
	case c.Serial:
		return fmt.Sprintf("%s + $1::integer * (select n.span from loadtest_copy.number_spans n where n.table_name = %s and n.column_name = %s)",
			col, store.QuoteLiteral(table), store.QuoteLiteral(c.Name)), true
	case table == "issues" && c.Name == "number":
		return col + " + $1 * lp.n_p", true
	case table == "issues" && c.Name == "rank":
		return "rk.new_rank", true
	case table == "artifacts" && c.Name == "slug":
		return "case when t.issue_key is null and t.project_key is not null then t.slug || '-r' || $1 else t.slug end", true
	case table == "events" && c.Name == "seq":
		return "case when t.issue_key is null and t.artifact_id is null and t.project_key is not null then t.seq + $1 * lp.s_p else t.seq end", true
	case table == "events" && c.Name == "payload":
		return `loadtest_copy.evp(case when t.type in ('` + strings.Join(copySharedRowEvents, "', '") + `')
			then loadtest_copy.idsj(t.payload, $1)
			else loadtest_copy.sesj(loadtest_copy.idsj(t.payload, $1), $1) end, $1)`, true
	case table == "issue_role_session_holders" && c.Name == "claim":
		return `case when t.claim = '' then '' else regexp_replace(t.claim,
			'^(legion-[a-z0-9]+-)[a-z][a-z0-9]*-[0-9]+-',
			'\1' || lower(loadtest_copy.key(t.issue_key, $1)) || '-') end`, true
	case table == "workflow_nodes" && c.Name == "attributes":
		return "loadtest_copy.sesj(loadtest_copy.idsj(t.attributes, $1), $1)", true
	case table == "workflow_tuples" && c.Name == "to_id":
		return `case when t.kind = 'session' and t.to_kind = 'value'
			then loadtest_copy.ses(t.to_id, $1) else loadtest_copy.factvalue(t.kind, t.to_id, $1) end`, true
	case copyReportAnswers[table] && c.Name == "request_key":
		return "t.request_key || '-r' || $1::integer", true
	case copyReportAnswers[table] && c.Name == "key_owner":
		return copyAnswerOwnerSQL, true
	case table == "graph_nodes" && c.Name == "id":
		return "loadtest_copy.node(t.kind, t.id, $1)", true
	case table == "graph_tuples" && c.Name == "from_id":
		return "loadtest_copy.node(t.from_kind, t.from_id, $1)", true
	case table == "graph_tuples" && c.Name == "to_id":
		return `case when t.to_kind = 'value' then loadtest_copy.factvalue(t.kind, t.to_id, $1)
			else loadtest_copy.node(t.to_kind, t.to_id, $1) end`, true
	}
	in := func(list []string) bool { return slices.Contains(list, c.Name) }
	if in(copyEmptyOf(table)) {
		return storedKeyExpr(c.Name, col), true
	}
	if in(rule.VectorCols) {
		if c.UDT == "halfvec" {
			return fmt.Sprintf("loadtest_copy.vec(%s::vector, $1)::halfvec", col), true
		}
		return fmt.Sprintf("loadtest_copy.vec(%s, $1)", col), true
	}
	textual := c.UDT == "text" || c.UDT == "varchar"
	switch {
	case in(rule.EventBoundaryCols) && c.UDT == "int8":
		return fmt.Sprintf("loadtest_copy.evbound(%s, $1)", col), true
	case in(rule.EventIDCols) && c.UDT == "int8":
		return fmt.Sprintf("loadtest_copy.ev(%s, $1)", col), true
	case in(rule.EventIDCols) && c.UDT == "_int8":
		return fmt.Sprintf("loadtest_copy.evs(%s, $1)", col), true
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
		case c.UDT == "_text":
			return fmt.Sprintf("loadtest_copy.idsa(%s, $1)", col), true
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
	case in(rule.ActorCols):
		return fmt.Sprintf("loadtest_copy.actor(%s, $1)", col), true
	case in(rule.TopicCols):
		switch {
		case c.UDT == "_text":
			return fmt.Sprintf("loadtest_copy.topica(%s, $1)", col), true
		case c.UDT == "jsonb":
			return fmt.Sprintf("loadtest_copy.topicj(%s, $1)", col), true
		case textual:
			return fmt.Sprintf("loadtest_copy.topic(%s, $1)", col), true
		}
	case in(rule.TargetCols):
		switch {
		case c.UDT == "_text":
			return fmt.Sprintf("loadtest_copy.targeta(%s, $1)", col), true
		case textual:
			return fmt.Sprintf("loadtest_copy.target(%s, $1)", col), true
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

func (meta *copyTableMeta) replicaInsertSQL(rule copyTableRule, remapped []copyColumn, deferred []string, shift, rows string) string {
	var cols, exprs []string
	var overriding string
	upsert := len(meta.PK) > 0
	for _, c := range meta.Columns {
		expr, ok := columnExpr(meta.Name, rule, c)
		if ok && slices.Contains(deferred, c.Name) {
			expr = "null"
		}
		if !ok {
			if slices.Contains(meta.PK, c.Name) {
				upsert = false
			}
			continue
		}
		if len(meta.PK) == 0 && expr != "null" {
			// A snapshot taken before its table was masked still holds the sessions' words.
			masked, _ := copyMasked(meta.Name, c, expr)
			expr, _ = copyShifted(meta.Name, c, masked, shift)
		}
		for i, rc := range remapped {
			if rc.Name == c.Name {
				expr = fmt.Sprintf("coalesce(rm.c%d, %s)", i, expr)
			}
		}
		if meta.Name == "workflow_run_reports" && c.Name == "rating_reason" {
			expr = copyRatingReason(expr)
		}
		if v, ok := copyTextVectors[meta.Name]; ok && c.Name == v.column {
			for i, rc := range remapped {
				if rc.Name == v.of {
					expr = fmt.Sprintf("case when rm.c%d is null then %s else rm.vector end", i, expr)
				}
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
			expr = copyKeywordVectorSQL(bodyExpr)
		}
		if c.Serial {
			overriding = " overriding system value"
			if meta.Name != "events" && slices.Contains(meta.PK, c.Name) {
				upsert = false
			}
		}
		cols = append(cols, quoteIdent(c.Name))
		exprs = append(exprs, copyPackedColumn(meta.Name, c.Name, expr))
	}
	from := meta.replicaFrom() + copyPackedJoin(meta.Name)
	if len(remapped) > 0 {
		from += " left join " + copyTextsTable(meta.Name) + " rm on rm.r = $1 and rm.k = " + meta.sourceKey() + "::text"
	}
	where := "$1::integer > 0"
	if rows != "" {
		where += " and " + rows
	}
	if rule.ReplicaWhere != "" {
		where += " and (" + rule.ReplicaWhere + ")"
	}
	stmt := fmt.Sprintf("insert into %s (%s)%s select %s %s where %s", quoteIdent(meta.Name), strings.Join(cols, ", "), overriding, strings.Join(exprs, ", "), from, where)
	if !upsert {
		return stmt
	}
	var sets []string
	for _, col := range cols {
		name := strings.Trim(col, `"`)
		if !slices.Contains(meta.PK, name) && !meta.column(name).Serial && !slices.Contains(rule.ActorCols, name) && !slices.Contains(rule.TopicCols, name) && !slices.Contains(rule.TargetCols, name) {
			sets = append(sets, fmt.Sprintf("%s = excluded.%s", col, col))
		}
	}
	if len(sets) == 0 {
		return stmt + fmt.Sprintf(" on conflict (%s) do nothing", quotedList(meta.PK))
	}
	return stmt + fmt.Sprintf(" on conflict (%s) do update set %s", quotedList(meta.PK), strings.Join(sets, ", "))
}

func copyRatingReason(expr string) string {
	return fmt.Sprintf("right(%s, %d)", expr, contracts.PlanReasonMax)
}

// copyKeywordVectorSQL is the vector of a replica's keyword row, narrowed as textversions narrows it
// where the source's row is marked so (search_text_versions_spec).
func copyKeywordVectorSQL(body string) string {
	vector := func(spec string) string {
		return "issue_search_vector(loadtest_copy.ids(t.id, $1), " + body + ", " + spec + ")"
	}
	spec := func(column string) string {
		return "(select " + column + " from public.artifact_versions a where a.artifact_id = loadtest_copy.uid(t.spec_artifact_id, $1) and a.number = t.spec_version)"
	}
	whole := vector(spec(versions.TextOf("a")))
	return `case when t.kind = 'issue' and exists (select 1 from public.search_text_versions_spec m where m.id = t.id and m.event_seq = t.event_seq and m.spec_vector = 'version')
		then coalesce(ts_filter(` + vector("''") + `, '{a}') || strip(` + spec(versions.SearchOf("a")) + `), ` + whole + `)
		when t.kind = 'issue' then ` + whole + `
		when rm.k is null then t.search else search_vector('', search_text(` + body + `)) end`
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
	var selects, conds, sets, held []string
	for i, pk := range meta.PK {
		expr, _ := columnExpr(table, rule, meta.column(pk))
		selects = append(selects, fmt.Sprintf("%s as k%d", expr, i))
		conds = append(conds, fmt.Sprintf("x.%s = sub.k%d", quoteIdent(pk), i))
	}
	for i, col := range cols {
		expr, _ := columnExpr(table, rule, meta.column(col))
		selects = append(selects, fmt.Sprintf("%s as c%d", expr, i))
		sets = append(sets, fmt.Sprintf("%s = sub.c%d", quoteIdent(col), i))
		held = append(held, fmt.Sprintf("t.%s is not null", quoteIdent(col)))
	}
	stmt := fmt.Sprintf("update %s x set %s from (select %s %s where $1::integer > 0 and (%s)) sub where %s",
		quoteIdent(table), strings.Join(sets, ", "), strings.Join(selects, ", "), meta.replicaFrom(), strings.Join(held, " or "), strings.Join(conds, " and "))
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

const copyRoomShards = 256

// copyRoomsKept counts the replica documents that keep the room of their source, by why the parser
// refuses their text. It names no document and none of the parser's own words, which can quote one:
// a Job's log and copy.json are kept where production's texts may not be.
type copyRoomsKept struct {
	Documents int64            `json:"documents"`
	Refusals  map[string]int64 `json:"refusals,omitempty"`
}

const copyRoomOtherRefusal = "a refusal of no known class"

func copyRoomRefusal(err error) string {
	class := docs.RefusalClass(err)
	if class == "" && errors.Is(err, pmdoc.ErrPanic) {
		class = pmdoc.ErrPanic.Error()
	}
	return cmp.Or(class, copyRoomOtherRefusal)
}

func (mp *copyMultiplier) rooms(ctx context.Context, logger *log.Logger, r int) error {
	if done, err := mp.progress.done(ctx, copyStepRooms, "", r); err != nil || done {
		return err
	}
	shards := make([]int, copyRoomShards)
	for i := range shards {
		shards[i] = i
	}
	if err := inParallel(ctx, min(copyTextWorkers, runtime.GOMAXPROCS(0)), shards, func(ctx context.Context, shard int) error {
		return mp.roomShard(ctx, r, shard)
	}); err != nil {
		return err
	}
	if err := mp.logRoomsKept(ctx, logger, r); err != nil {
		return err
	}
	_, err := mp.runStep(ctx, copyStepRooms, "", r, func(pgx.Tx) error { return nil })
	return err
}

func (mp *copyMultiplier) roomShard(ctx context.Context, r, shard int) error {
	first := fmt.Sprintf("%02x", shard)
	_, err := mp.runRecordedStep(ctx, copyStepRoomShard, first, r, func(tx pgx.Tx) ([]byte, error) {
		rows, err := tx.Query(ctx, `
		select ra.id::text, rv.body
		from loadtest_copy.src_artifacts s
		join artifacts sa on sa.id = s.id
		join artifacts ra on ra.id = loadtest_copy.uid(sa.id, $1)
		join lateral (select `+versions.TextOf("v")+` as body from artifact_versions v where v.artifact_id = sa.id order by v.number desc limit 1) sv on true
		join lateral (select `+versions.TextOf("v")+` as body from artifact_versions v where v.artifact_id = ra.id order by v.number desc limit 1) rv on true
		where s.id between ($2 || '000000-0000-0000-0000-000000000000')::uuid and ($2 || 'ffffff-ffff-ffff-ffff-ffffffffffff')::uuid
			and sa.kind = 'doc' and rv.body is not null and sv.body is distinct from rv.body
		order by ra.id`, r, first)
		if err != nil {
			return nil, err
		}
		type room struct{ id, markdown string }
		var seeds []room
		for rows.Next() {
			var x room
			if err := rows.Scan(&x.id, &x.markdown); err != nil {
				rows.Close()
				return nil, err
			}
			seeds = append(seeds, x)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		persist := docs.NewPgVersioned(mp.db)
		kept := copyRoomsKept{Refusals: map[string]int64{}}
		for _, x := range seeds {
			// CopySeedUpdate reads the text alone, so each of its errors is about the text.
			seed, err := docs.CopySeedUpdate(x.markdown)
			if err != nil {
				kept.Documents++
				kept.Refusals[copyRoomRefusal(err)]++
				continue
			}
			if err := reseedOneDocumentRoomTx(ctx, tx, persist, x.id, seed); err != nil {
				return nil, fmt.Errorf("seed room of %s: %w", x.id, err)
			}
		}
		if kept.Documents == 0 {
			return nil, nil
		}
		return json.Marshal(kept)
	})
	return err
}

// roomsKept sums what the shards of the replicas from to to recorded, so a shard that an earlier start
// of the copy wrote counts too.
func (mp *copyMultiplier) roomsKept(ctx context.Context, from, to int) (*copyRoomsKept, error) {
	rows, err := mp.db.Pool.Query(ctx, `select record from public.loadtest_copy_progress
		where copy_id = $1 and step = $2 and replica between $3 and $4 and record is not null`, mp.progress.copyID, copyStepRoomShard, from, to)
	if err != nil {
		return nil, fmt.Errorf("read the rooms kept: %w", err)
	}
	shards, err := pgx.CollectRows(rows, pgx.RowTo[copyRoomsKept])
	if err != nil {
		return nil, fmt.Errorf("read the rooms kept: %w", err)
	}
	sum := &copyRoomsKept{Refusals: map[string]int64{}}
	for _, shard := range shards {
		sum.Documents += shard.Documents
		for class, n := range shard.Refusals {
			sum.Refusals[class] += n
		}
	}
	return sum, nil
}

func (mp *copyMultiplier) logRoomsKept(ctx context.Context, logger *log.Logger, r int) error {
	kept, err := mp.roomsKept(ctx, r, r)
	if err != nil {
		return err
	}
	var documents int64
	if err := mp.db.Pool.QueryRow(ctx, `select count(*) from loadtest_copy.src_artifacts s join artifacts a on a.id = s.id where a.kind = 'doc'`).Scan(&documents); err != nil {
		return fmt.Errorf("count the documents of replica %d: %w", r, err)
	}
	classes := make([]string, 0, len(kept.Refusals))
	for _, class := range slices.Sorted(maps.Keys(kept.Refusals)) {
		classes = append(classes, fmt.Sprintf("%d: %s", kept.Refusals[class], class))
	}
	logger.Printf("replica %d: %d of its %d documents keep the room of their source, since the parser refuses their text (%s)", r, kept.Documents, documents, cmp.Or(strings.Join(classes, "; "), "none"))
	return nil
}

func (mp *copyMultiplier) finishSeed(ctx context.Context) error {
	_, err := mp.runStep(ctx, copyStepSeed, "", 0, func(tx pgx.Tx) error {
		seed := copyOneSourceSeed{Multiple: mp.rec.Multiple}
		var after *string
		err := tx.QueryRow(ctx, `select kind, after_id::text from refs_one_source_seed_cursor
			where done_at is null order by position limit 1`).Scan(&seed.Kind, &after)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read where the one source seed stopped: %w", err)
		}
		seed.Inside = after != nil
		for reading := seed.Kind != "" && mp.rec.Multiple > 1; reading; {
			batch, err := refs.SeedOneSourceBatch(ctx, tx, copyOneSourceSeedBatch, text.Origins{}, clock.Real())
			if err != nil {
				return fmt.Errorf("run the one source seed over the clone's sources to its end: %w", err)
			}
			seed.TailRead += int64(batch.Read)
			reading = !batch.Done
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

func (mp *copyMultiplier) reserveNumbers(ctx context.Context, tables []string) error {
	_, err := mp.runStep(ctx, copyStepSpans, "", 0, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `create table loadtest_copy.number_spans (table_name text, column_name text, span bigint)`); err != nil {
			return fmt.Errorf("make the table of the replicas' number spans: %w", err)
		}
		for _, table := range tables {
			for _, c := range mp.meta[table].Columns {
				if !c.Serial || table == "events" {
					continue
				}
				var some, all bool
				if err := tx.QueryRow(ctx, `select count(*) > 0, coalesce(bool_or(step = $3::text and replica = $4::integer), false)
					from public.loadtest_copy_progress
					where copy_id = $1 and split_part(table_name, '#', 1) = $2 and step in ($3::text, $3::text || ' shard')`,
					mp.progress.copyID, table, copyStepReplicate, mp.rec.Multiple-1).Scan(&some, &all); err != nil {
					return fmt.Errorf("read which replicas of %s are written: %w", table, err)
				}
				if all {
					continue
				}
				if some {
					return fmt.Errorf("the copy holds some of the replicas of %s, not all, and their rows are numbered in the order they were written: copy the dump again from its start", table)
				}
				var seq *string
				if err := tx.QueryRow(ctx, `select pg_get_serial_sequence($1, $2)`, "public."+quoteIdent(table), c.Name).Scan(&seq); err != nil {
					return fmt.Errorf("sequence of %s.%s: %w", table, c.Name, err)
				}
				if seq == nil {
					return fmt.Errorf("%s.%s takes its numbers from a sequence that is not its own, so the copy cannot keep its replicas' numbers in their source's order", table, c.Name)
				}
				var span int64
				if err := tx.QueryRow(ctx, fmt.Sprintf(`insert into loadtest_copy.number_spans select $1, $2, coalesce(max(%s), 0) from %s returning span`,
					quoteIdent(c.Name), quoteIdent(table)), table, c.Name).Scan(&span); err != nil {
					return fmt.Errorf("record the span of %s.%s: %w", table, c.Name, err)
				}
				if _, err := tx.Exec(ctx, `select setval($1::regclass, greatest($2::bigint, pg_sequence_last_value($1::regclass), 1))`,
					*seq, span*int64(mp.rec.Multiple)); err != nil {
					return fmt.Errorf("move the sequence of %s.%s above its replicas: %w", table, c.Name, err)
				}
			}
		}
		return nil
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
		return mp.settleCursors(ctx, tx)
	})
	return err
}

func (mp *copyMultiplier) rebuild(ctx context.Context) error {
	done, err := mp.progress.done(ctx, copyStepRebuild, "", 0)
	if err != nil || done {
		return err
	}
	if err := mp.settle(ctx); err != nil {
		return err
	}
	at, err := mp.refreshCoverage(ctx)
	if err != nil {
		return fmt.Errorf("refresh each issue's search coverage state: %w", err)
	}
	var ended time.Time
	if _, err := mp.runStep(ctx, copyStepRebuild, "", 0, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `insert into public.loadtest_copy_progress (copy_id, step, table_name, replica, done_at, record)
			values ($1, $2, '', 0, clock_timestamp(), jsonb_build_object('started_at', $3::timestamptz, 'issues', $4::bigint))
			on conflict (copy_id, step, table_name, replica) do update set done_at = excluded.done_at, record = excluded.record
			returning done_at`, mp.progress.copyID, copyStepCoverage, at.StartedAt, at.Issues).Scan(&ended); err != nil {
			return fmt.Errorf("write copy progress %s: %w", copyStepCoverage, err)
		}
		return restoreOwedQueues(ctx, tx, mp.rec.Multiple, mp.rec.TimeShiftSeconds)
	}); err != nil {
		return err
	}
	newLogger("copy").Printf("%s: refreshed the search coverage state of %d issues in %s, from %s to %s", copyStepCoverage, at.Issues,
		ended.Sub(at.StartedAt).Round(time.Millisecond), at.StartedAt.UTC().Format(time.RFC3339Nano), ended.UTC().Format(time.RFC3339Nano))
	return nil
}

func (mp *copyMultiplier) settle(ctx context.Context) error {
	done, err := mp.progress.done(ctx, copyStepSettle, "", 0)
	if err != nil || done {
		return err
	}
	if err := mp.checkReplicaVersions(ctx); err != nil {
		return err
	}
	var filled []string
	if mp.rec.carriesKeys() {
		filled = []string{"agent_sessions", "key_fills"}
	}
	if err := truncateNonKeptTables(ctx, mp.db.Pool, filled...); err != nil {
		return fmt.Errorf("empty omit, derived and cache tables after the multiply: %w", err)
	}
	_, err = mp.runStep(ctx, copyStepSettle, "", 0, func(tx pgx.Tx) error {
		if err := rebuildDeltaSearch(ctx, tx, versions.SearchOf("t")+" is null"); err != nil {
			return fmt.Errorf("replicas: %w", err)
		}
		if err := settleDocuments(ctx, tx); err != nil {
			return err
		}
		if err := settlePersonAnswers(ctx, tx); err != nil {
			return err
		}
		if err := settleNewerTables(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into doc_compaction_owed (artifact_id) select artifact_id from doc_updates group by artifact_id having count(*) > 1`); err != nil {
			return fmt.Errorf("name the documents owing a compaction: %w", err)
		}
		if _, err := tx.Exec(ctx, `insert into task_progress_owed (issue_key) select i.key from issues i where `+docs.TaskProgressDrift); err != nil {
			return fmt.Errorf("owe the issues whose task count is drift: %w", err)
		}
		return nil
	})
	return err
}

// copyCoverageBatch bounds the issues of one transaction of the refresh, which holds an advisory lock
// for each until it ends. A server's lock table has far less room than a copy has issues.
const copyCoverageBatch = 200

// copyCoverageAt is how far the refresh is: every issue up to Last is done.
type copyCoverageAt struct {
	Last      string    `json:"last"`
	StartedAt time.Time `json:"started_at"`
	Issues    int64     `json:"issues"`
}

func (mp *copyMultiplier) refreshCoverage(ctx context.Context) (copyCoverageAt, error) {
	var at copyCoverageAt
	if err := mp.db.Pool.QueryRow(ctx, `select coalesce(max(record->>'last'), ''), coalesce(max((record->>'started_at')::timestamptz), clock_timestamp()),
		coalesce(max((record->>'issues')::bigint), 0) from public.loadtest_copy_progress where copy_id = $1 and step = $2`,
		mp.progress.copyID, copyStepCoverageAt).Scan(&at.Last, &at.StartedAt, &at.Issues); err != nil {
		return at, err
	}
	for {
		var refreshed int64
		if err := pgx.BeginFunc(ctx, mp.db.Pool, func(tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `select count(*), coalesce(max(key), $1) from (select key, search_coverage_issue_refresh(key)
				from (select key from issues where key > $1 order by key limit $2) batch order by key) refreshed`, at.Last, copyCoverageBatch).Scan(&refreshed, &at.Last); err != nil {
				return err
			}
			at.Issues += refreshed
			record, err := json.Marshal(at)
			if err != nil {
				return err
			}
			return mp.progress.markRaw(ctx, tx, copyStepCoverageAt, "", 0, record)
		}); err != nil {
			return at, err
		}
		if refreshed < copyCoverageBatch {
			return at, nil
		}
	}
}

func (mp *copyMultiplier) loadRemapper(ctx context.Context) error {
	if mp.remap != nil {
		return nil
	}
	x := &copyRemapper{issues: map[string][]string{}, uuids: map[[16]byte]struct{}{}, projectDocs: map[string]struct{}{}}
	rows, err := mp.db.Pool.Query(ctx, `select old_key, r, new_key from loadtest_copy.issue_map order by old_key, r`)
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
	rows, err = mp.db.Pool.Query(ctx, `select id from loadtest_copy.uuid_set`)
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
	rows, err = mp.db.Pool.Query(ctx, `select project_key || '/' || slug from loadtest_copy.project_docs`)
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
func (x *copyRemapper) Questions() (mentions.Questions, error) { return mentions.Questions{}, nil }

// Items is mentions.Resolver's: a short id stays as written.
func (x *copyRemapper) Items([]mentions.Prefix) (map[int]string, error) { return nil, nil }

type copySpan struct {
	at   int
	text string
}

// spans finds the references of a text, and replaced writes them as one replica holds them. The
// parse takes nearly all the time, and it is the same for each replica.
func (x *copyRemapper) spans(body string) []copySpan {
	located, err := mentions.Mentions(body, text.Origins{}, x)
	if err != nil {
		return nil
	}
	ends := map[int]int{}
	for _, reference := range text.ReferenceSpans(body) {
		ends[reference[0]] = reference[1]
	}
	var spans []copySpan
	at := 0
	for _, loc := range located {
		if loc.Offset < at {
			continue
		}
		span := ""
		if end, ok := ends[loc.Offset]; ok {
			span = text.SpanReference(body, loc.Offset, end)
		}
		if span == "" && loc.IssueKey != "" && strings.HasPrefix(body[loc.Offset:], loc.IssueKey) {
			span = loc.IssueKey
		}
		if span == "" || x.remapSpan(span, 1) == span {
			continue
		}
		spans = append(spans, copySpan{at: loc.Offset, text: span})
		at = loc.Offset + len(span)
	}
	return spans
}

func (x *copyRemapper) replaced(body string, spans []copySpan, r int) string {
	if len(spans) == 0 {
		return body
	}
	var out strings.Builder
	at := 0
	for _, span := range spans {
		out.WriteString(body[at:span.at])
		out.WriteString(x.remapSpan(span.text, r))
		at = span.at + len(span.text)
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
	return scrubOnlyCopyID(recoveryPoint) + "-m" + m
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
	if rec.Census.EventTypes.Copy, err = countEventTypes(ctx, pool); err != nil {
		return err
	}
	if ls := rec.Census.LiveSessions; ls != nil {
		shift := copyShiftDuration(rec.TimeShiftSeconds)
		if ls.Copy, err = countLiveSessions(ctx, pool, ls.Clone.From.Add(shift), ls.Clone.To.Add(shift)); err != nil {
			return err
		}
	}
	return nil
}

func copyShiftDuration(shift float64) time.Duration {
	if copyShiftLiteral(shift) == "" {
		return 0
	}
	return time.Duration(math.RoundToEven(shift*1e6)) * time.Microsecond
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
