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

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/rank"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// The copy's progress (Part B of the plan: `loadgen copy` is resumable). Every step writes its row
// of public.loadtest_copy_progress in the transaction that does the step's work, so a copy that
// stops is run again with the same -copy-id and does only the steps that have no row: one row per
// table and replica for the multiply, and one per step for the census (which holds the record the
// census wrote, so a resumed copy keeps the clone's counts rather than counting a half-made copy),
// the private-text replacement, the maps, each table's time shift, each replica's rooms, the
// numbers and the rebuild.
const copyProgressDDL = `create table if not exists public.loadtest_copy_progress (
	copy_id text not null,
	step text not null,
	table_name text not null,
	replica integer not null,
	done_at timestamptz not null default now(),
	record jsonb,
	primary key (copy_id, step, table_name, replica)
)`

// The steps of public.loadtest_copy_progress.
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
)

// errCopyStopped is what a copy that its StopAfterSteps seam stopped returns.
var errCopyStopped = errors.New("copy stopped by StopAfterSteps")

type copyExecer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// copyProgress reads and writes one copy's rows of public.loadtest_copy_progress.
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

// savedRecord is the record the census step saved, or nil when this copy has no census yet.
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

// copyColumn is one column of a table the copy writes.
type copyColumn struct {
	Name      string
	UDT       string
	Serial    bool
	Generated bool
	TimeTZ    bool
}

// copyTableMeta is one base table of public as the copy reads it from the catalog.
type copyTableMeta struct {
	Name    string
	Columns []copyColumn
	PK      []string
	// ParentCols are, for each table a foreign key of this one names, that key's columns.
	ParentCols map[string][]string
}

func loadCopyTableMeta(ctx context.Context, pool *store.Pool) (map[string]*copyTableMeta, error) {
	out := map[string]*copyTableMeta{}
	rows, err := pool.Query(ctx, `
		select c.table_name, c.column_name, c.udt_name, coalesce(c.column_default, ''), c.is_generated = 'ALWAYS',
		       c.data_type = 'timestamp with time zone', c.is_identity = 'YES'
		from information_schema.columns c
		join information_schema.tables t on t.table_schema = c.table_schema and t.table_name = c.table_name
		where c.table_schema = 'public' and t.table_type = 'BASE TABLE'
		order by c.table_name, c.ordinal_position`)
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

// copyWrittenAfter are the tables whose replication must follow another table because of a trigger
// relationship: either a trigger of the listed table also writes rows of this table (so the copy
// writes this table after it and the replica keeps its source's row rather than the trigger's), or
// a trigger on this table reads the listed table at commit (priority_tuples_priority_members reads
// the replica's issues rows when priority_tuples commits; embeddings' meaning_vectors triggers read
// the replica's owner of each embedding). TestEveryTriggerOwnerIsWrittenInOrder reads both from
// pg_trigger and the triggers' functions, and fails naming each pair this map lacks.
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
}

// copyReplicatedTables is every replicate table the copy writes itself (a table a trigger keeps,
// KeptBy, it leaves to its trigger), parents before children. Where foreign keys make a cycle
// (comments and asks name each other), the table of the cycle with the fewest unwritten parents
// goes first and its columns naming them are deferred: written null by the insert and set once
// every table of the replica is written.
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
		// Only a table on a cycle of unwritten tables may go first: one that merely hangs off a
		// cycle waits for it.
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

// copyFunctionsSQL are the copy's own functions, in the schema loadtest_copy that the maps step
// makes and the rebuild step drops. Each maps one value of a source row to its value in replica
// $2: an issue key by the issue map, a uuid of a row the copy holds by md5(id || ':' || r), an
// event id by the event map, a session id to <id>-r<r>, and a structural id or a JSON value by
// each of those tokens it holds and a project document's <key>/<slug> to <key>/<slug>-r<r>. A
// key or id the copy does not hold stays as it was.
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

// copyEventPayloadFunctionsSQL are the copy's functions over an event's payload, made after
// copyFunctionsSQL: loadtest_copy.evp maps, by the event map, each number that a key of
// copyPayloadEventIDKeys holds, itself or in an array, at any depth of the payload. A payload
// whose text names none of the keys is answered as it is, unwalked.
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

// copyMultiplier is Part B step 4: it writes replicas 1..m-1 of every row of every replicate
// table, inside each project (decision 3), resumably.
type copyMultiplier struct {
	db       *store.Store
	progress copyProgress
	rec      *copyRecord
	meta     map[string]*copyTableMeta
	stopper  *copyStopper
	remap    *copyRemapper
	// deferred are the foreign-key columns of each table that a cycle makes the copy write after
	// every table of a replica (copyReplicatedTables).
	deferred map[string][]string
}

// copyStopper is the StopAfterSteps seam of TestCopyResumesWhereItStopped.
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

// multiplyCopy runs step 4 and the cleanup after it: the maps, the time shift, each replica of
// each table, each replica's rooms, the projects' numbers, and the cleanup of the omit, derived
// and cache tables the copy's own writes filled.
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

// runStep runs one resumable step of the multiply in its own transaction: it skips when the step's
// row of public.loadtest_copy_progress is already present, else begins a transaction, runs fn with
// it, marks the step done and commits. A deferred rollback uses context.WithoutCancel so a cancelled
// ctx still rolls the transaction back. It reports whether it ran (false when the step was already
// done) so a caller can act only on a step it actually ran.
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

// copyHNSWIndexesSQL records every HNSW index of embeddings, read from the catalog by its access
// method, with its name and its definition (pg_get_indexdef), in the copy's own schema, which the
// maps step made before the drop step runs.
const copyHNSWIndexesSQL = `create table loadtest_copy.hnsw_indexes as
	select i.relname::text as name, pg_get_indexdef(i.oid) as definition
	from pg_index x
	join pg_class i on i.oid = x.indexrelid
	join pg_am a on a.oid = i.relam
	where x.indrelid = 'public.embeddings'::regclass and a.amname = 'hnsw'`

// dropEmbeddingsIndexes drops every HNSW index of embeddings before the time shift and replica
// writes, and buildEmbeddingsIndexes rebuilds each once every replica is written. The shift updates
// next_attempt_at, indexed by embeddings_pending, so it cannot use HOT updates and would maintain
// every live HNSW index row by row too. A vector goes into each HNSW index whose predicate it meets:
// embeddings_cosine holds every kind's vectors, and migrations 20261206023335 to 20261206023337 add
// partial indexes for issue, ask and message windows. Dropping them avoids per-row HNSW insertions
// during both the shift and replication.
//
// The drop reads every HNSW index of embeddings from the catalog, so one a later migration adds is
// dropped and rebuilt too. It records each name and definition in loadtest_copy.hnsw_indexes in the
// transaction that drops them. Both steps are resumable rows of public.loadtest_copy_progress, so a
// copy resumed between them rebuilds the recorded definitions once, and checkCopyComplete refuses
// a copy whose buildindex row is missing.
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

// buildEmbeddingsIndexes rebuilds each HNSW index the drop step recorded from its recorded
// definition, serial (max_parallel_maintenance_workers = 0) so each build holds its graph in the
// backend's own memory and asks the host's shared memory for nothing.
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
		// A serial whose sequence stands below its table's largest id (a row written with its id,
		// as a seed or a restore writes) would give a replica row an id the table holds already.
		// tables already holds events, whose sequence is moved here once.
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
				// Workflow UUIDs are text in a composite key, so the native-UUID primary-key
				// inventory above cannot register the IDs their tuples and attributes name.
				if _, err := tx.Exec(ctx, `insert into loadtest_copy.uuid_set
					select distinct n.id::uuid from workflow_nodes n
					where n.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
					  and `+copyWorkflowReplicaWhere("n.kind", "n.id")+`
					on conflict do nothing`, 1); err != nil {
					return fmt.Errorf("uuid set of workflow_nodes: %w", err)
				}
			}
			// events' replicas read loadtest_copy.event_map, never a src_events table, so skip it.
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
		return nil
	})
	return err
}

// populateIssueRankMap computes a distinct base-62 rank for every replica of every source issue,
// ordered strictly between its source's rank and the next distinct source rank of its project
// (after the last source rank for the project's last issue), using internal/dispatch/rank.Between.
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

// shiftTimes moves every time column of every row the copy keeps forward by the time from the
// clone's recovery point to the copy's start, before any replica is written, so each replica
// copies its source's shifted times and a row a trigger writes for a replica takes them too.
// The shift relabels times and states no new fact, so each kept table moves its own time columns
// exactly once, by its own update, and no trigger fires during it: each table's update runs with
// that table's enabled triggers disabled, and enabled again, in the update's own transaction
// (shiftTableTimes). A trigger that derives a time of another table from this one's would add the
// shift to that table a second time: events_issue_sessions_updated recomputes issue_sessions'
// first_at from the shifted events.created_at, and the update of issue_sessions then moves it too.
// The replicas are written after the shift, with every trigger on.
func (mp *copyMultiplier) shiftTimes(ctx context.Context) error {
	shift := mp.rec.TimeShiftSeconds
	names := make([]string, 0, len(mp.meta))
	for name := range mp.meta {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, table := range names {
		rule, ok := copyRules[table]
		if !ok || rule.Table == copyRuleOmit || table == "schema_migrations" {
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

// shiftTableTimes runs the shift's update of table, sets, inside tx with each of table's triggers
// that fires in an ordinary session disabled, and enables each again in its own mode before tx
// commits, so that a failure rolls the triggers' state back with the update. It takes the user
// triggers enabled as ordinary triggers (pg_trigger.tgenabled 'O') and those enabled always ('A'),
// such as the comment lists' deferred watermark triggers: a deferred trigger the update fired
// would leave events pending, which the alter table that enables it again refuses. One already
// disabled, or set to fire on a replica alone, stays as it is, and so does every constraint's
// internal trigger.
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

// columnExpr is the value of column c of a replica row of table, over the source row t, for the
// replica $1; false leaves the column to its default (a serial id, a generated column).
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

// replicaFrom is the FROM clause of table's source rows for replica $1.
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

// replicaInsertSQL is the statement that writes replica $1 of every source row of table. remapped
// are the text columns whose rewritten values the transaction's loadtest_copy_remap holds, by the
// source row's primary key.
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

// writeDeferred sets, on table's replica r rows, the foreign-key columns the insert wrote null
// because they name a table of a cycle written after it.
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

// sourceKey is the source row's primary key as one jsonb value.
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

// copyRemapCandidate is the SQL test of a text that may hold a reference the remap rewrites.
const copyRemapCandidate = `[A-Z][A-Z0-9]{1,9}-[0-9]|dispatch://|https?://|agent/|[0-9a-f]{8}-[0-9a-f]{4}-`

// copyRemapBatch bounds how many of a table's rewritten texts remapTexts holds in memory and writes
// into loadtest_copy_remap at once, so a table ten times production's size never buffers every
// rewritten value before the first write.
const copyRemapBatch = 500

// remapTexts reads the text columns of table's source rows (TextCols of a text type; JSON ones the
// insert rewrites through loadtest_copy.idsj) that may hold a reference, rewrites each reference
// the server's reference reader finds for replica r, and writes every changed value into the
// transaction's temporary table loadtest_copy_remap by the source row's primary key. It answers
// the columns that table holds, or none when no value changed.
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
	// The temporary table loadtest_copy_remap and the column names the CopyFrom targets, built once
	// and created lazily when the first changed row appears, so a table with no remapped text adds no
	// join to the insert and this function answers none.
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
	// One pass over the source rows, through a cursor of the transaction fetched a page at a time:
	// a table ten times production's size is read once and never held whole in memory, where a page
	// that starts past the previous one's key would read the whole table again for every page.
	declare := fmt.Sprintf("declare loadtest_copy_remap_rows no scroll cursor for select %s %s where $1::integer > 0 and (%s)",
		strings.Join(selects, ", "), meta.replicaFrom(), strings.Join(where, " or "))
	if _, err := tx.Exec(ctx, declare, r, copyRemapCandidate); err != nil {
		return nil, fmt.Errorf("read texts to remap: %w\n%s", err, declare)
	}
	fetch := fmt.Sprintf("fetch forward %d from loadtest_copy_remap_rows", copyRemapBatch)

	created := false
	for {
		// Each table's cursor answers columns of its own, so the fetch is sent unprepared: a
		// statement prepared for one table's columns would not fit the next's.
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

// rooms gives each replica document whose newest version's text the remap changed a room of one
// update made from that text (docs.CopySeedUpdate), appended with PgVersioned.AppendUpdateTx
// on the emptied room with the version's doc_update_version set in the same transaction. A
// replica document whose text the remap left as it was keeps the copy of its source's room.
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

// numbers moves each project's next_number past its replicas' numbers and its event counter
// past its replicas' project events, and sets the cursors of the server's passes over the copied
// log and items: the keyword fill's to the copy's newest event, the search items fill's and the
// suggestion outcome sweep's to the start of a pass.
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
		// search_items (migrations 20261201082431 and 20261201082432) is emptied by the copy (its omit
		// rule, truncated in the rebuild step below) and rebuilt by the server's fill over the multiplied
		// items (store.FillSearchItems). The clone recorded its own fill done once production filled every
		// item, so reset the cursor to the start of a pass here - a fresh row holds no kind or id and done
		// false (store/search_items.go, migration 20261201082431's default) - so a server booted on the
		// copy walks every multiplied item again rather than reading the pass done and leaving the table
		// empty. seed-finish waits for that pass to finish (loadtest/seedfinish.go).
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

// rebuild refuses a replica's delta version the multiply left unreadable
// (checkReplicaDeltaVersions), while the maps it reads the replicas by are there, then empties
// again every omit, derived and cache table that the copy's own writes filled (owed re-reads of
// rows the copy already carries, queues), names in doc_compaction_owed each document whose
// doc_updates a compaction could fold and in task_progress_owed each issue whose task count is
// drift (docs.TaskProgressDrift), and drops the copy's maps.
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
	// The server's append names a document owed as it writes its second row; the copy writes
	// doc_updates rows without it, so this is migration 20261028195714's rule for the rows held.
	if _, err := tx.Exec(ctx, `insert into doc_compaction_owed (artifact_id) select artifact_id from doc_updates group by artifact_id having count(*) > 1`); err != nil {
		return fmt.Errorf("name the documents owing a compaction: %w", err)
	}
	// The server's triggers owe an issue whose count a write left behind its latest version, and the
	// truncate above empties what they owed while the copy wrote; this is the rule migration
	// 20261222175309 owed the standing drift by, so each replica of an owed issue is owed as its
	// source is.
	if _, err := tx.Exec(ctx, `insert into task_progress_owed (issue_key) select i.key from issues i where `+docs.TaskProgressDrift); err != nil {
		return fmt.Errorf("owe the issues whose task count is drift: %w", err)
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

// copyRemapper rewrites the references of a copied text for its replica: it finds each with the
// server's reference grammar (mentions.Mentions, the reader refs.Reader runs every write's text
// through), resolving bare keys against the copy's own issues, and rewrites the issue key, the
// project document's slug, the uuid and the session id in it as the replica's rule maps them.
type copyRemapper struct {
	// issues maps each source issue key to its replica keys, index r.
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

// remapText is body with each reference the reader finds in it rewritten for replica r.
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

// remapSpan is loadtest_copy.ids of one reference span, in Go.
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

// replaceBounded replaces each match of re in s that bounded accepts with fn of it.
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

// copyReplicaUUID is md5(id || ':' || r)::uuid, as loadtest_copy.uid computes it.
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

// copyIDFor is the copy id of a copy of the clone at recoveryPoint by multiple, when -copy-id
// names none; multiple 0 is the multiple the copy chooses.
func copyIDFor(recoveryPoint time.Time, multiple int) string {
	m := "auto"
	if multiple > 0 {
		m = strconv.Itoa(multiple)
	}
	return fmt.Sprintf("copy-%s-m%s", recoveryPoint.UTC().Format("20060102T150405Z"), m)
}

// countCopySide counts each kind, each project's issues by status and each size distribution of
// the copy once it is multiplied, before any probe project is written, so the probe projects'
// rows stay apart from these counts.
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
	// Ages are measured at the copy's start, to which every time column moved.
	sizes, err := measureSizeDistributions(ctx, pool, rec.StartedAt)
	if err != nil {
		return err
	}
	rec.Census.Sizes.Copy = sizes
	return nil
}

// checkCopySizes compares the copy's size distributions with the clone's: each holds m times the
// clone's count, each quantile within 10% of the clone's, and each age band m times its count. A
// copy whose counts are right and whose sizes are even (every issue the mean) fails it.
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
