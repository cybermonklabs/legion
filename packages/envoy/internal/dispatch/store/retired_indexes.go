package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

type retiredIndex struct {
	schema, table, name   string
	replacement           string
	replacementDefinition string
	definition            string
	build                 string
	meaningGraph          bool
	olderUpkeep           bool
}

const graphTuplesRepeatKey = `CREATE UNIQUE INDEX %I ON public.graph_tuples USING btree (source_event, ((md5((((((((((((((((octet_length(from_kind))::text || ' '::text) || (octet_length(from_id))::text) || ' '::text) || (octet_length(kind))::text) || ' '::text) || (octet_length(to_kind))::text) || ' '::text) || (asserted)::text) || ' '::text) || from_kind) || from_id) || kind) || to_kind) || to_id)))::uuid)) WHERE (source_event <> 0)`

var retiredIndexes = []retiredIndex{{
	schema:     "public",
	table:      "embeddings",
	name:       "embeddings_cosine",
	definition: "CREATE INDEX %I ON public.embeddings USING hnsw (embedding vector_cosine_ops) WHERE (embedding IS NOT NULL)",
	build:      "using hnsw (embedding vector_cosine_ops) where embedding is not null",
}, {
	schema:     "public",
	table:      "embeddings",
	name:       "embeddings_cosine_message_block",
	definition: "CREATE INDEX %I ON public.embeddings USING hnsw (embedding vector_cosine_ops) WHERE ((kind = 'message_block'::text) AND (embedding IS NOT NULL))",
	build:      "using hnsw (embedding vector_cosine_ops) where kind = 'message_block' and embedding is not null",
}, {
	schema:     "public",
	table:      "search_items",
	name:       "search_items_bm25_message",
	definition: "CREATE INDEX %I ON public.search_items USING bm25 (text) WITH (text_config='pg_catalog.english') WHERE (kind = 'message'::text)",
	build:      "using bm25 (text) with (text_config = 'pg_catalog.english') where kind = 'message'",
}, {
	schema:     "public",
	table:      "embeddings",
	name:       "embeddings_window_embedded",
	definition: "CREATE INDEX %I ON public.embeddings USING btree (kind) WHERE ((kind ~ '^(document_block|comment_block|message_block|ask_part)$'::text) AND (text_snapshot ~ '[^[:space:]]'::text) AND (embedding IS NOT NULL) AND (embedded_hash = content_hash))",
	build:      "(kind) where kind ~ '^(document_block|comment_block|message_block|ask_part)$' and text_snapshot ~ '[^[:space:]]' and embedding is not null and embedded_hash = content_hash",
}, {
	schema:     "public",
	table:      "embeddings",
	name:       "embeddings_window_unembedded",
	definition: "CREATE INDEX %I ON public.embeddings USING btree (kind) WHERE ((kind ~ '^(document_block|comment_block|message_block|ask_part)$'::text) AND (text_snapshot ~ '[^[:space:]]'::text) AND ((embedding IS NULL) OR (embedded_hash IS DISTINCT FROM content_hash)))",
	build:      "(kind) where kind ~ '^(document_block|comment_block|message_block|ask_part)$' and text_snapshot ~ '[^[:space:]]' and (embedding is null or embedded_hash is distinct from content_hash)",
}, {
	schema:     "public",
	table:      "delivery_run_jobs",
	name:       "delivery_run_jobs_failed",
	definition: "CREATE INDEX %I ON public.delivery_run_jobs USING btree (repo, run_id) WHERE (conclusion = 'failure'::text)",
	build:      "(repo, run_id) where conclusion = 'failure'",
}, {
	schema:     "public",
	table:      "issues",
	name:       "issues_in_flight",
	definition: "CREATE INDEX %I ON public.issues USING btree (key) WHERE ((closed_at IS NULL) AND (status = ANY (ARRAY['in_progress'::text, 'testing'::text, 'needs_review'::text, 'retro'::text])))",
	build:      "(key) where closed_at is null and status in ('in_progress', 'testing', 'needs_review', 'retro')",
}, {
	schema:                "public",
	table:                 "user_threads",
	name:                  "user_threads_unread",
	replacement:           "user_threads_unread_covering",
	replacementDefinition: "CREATE INDEX %I ON public.user_threads USING btree (login, replied_at DESC, thread_id DESC) INCLUDE (project_key, issue_key, artifact_id) WHERE unread",
	definition:            "CREATE INDEX %I ON public.user_threads USING btree (login, replied_at DESC, thread_id DESC) WHERE unread",
	build:                 "(login, replied_at desc, thread_id desc) where unread",
}, {
	schema:                "public",
	table:                 "user_threads",
	name:                  "user_threads_dismissed",
	replacement:           "user_threads_dismissed_covering",
	replacementDefinition: "CREATE INDEX %I ON public.user_threads USING btree (login, dismissed_at DESC, thread_id DESC) INCLUDE (project_key, issue_key, artifact_id) WHERE (dismissed_at IS NOT NULL)",
	definition:            "CREATE INDEX %I ON public.user_threads USING btree (login, dismissed_at DESC, thread_id DESC) WHERE (dismissed_at IS NOT NULL)",
	build:                 "(login, dismissed_at desc, thread_id desc) where dismissed_at is not null",
}, {
	schema:                "public",
	table:                 "issues",
	name:                  "issues_rank_order",
	replacement:           "issues_rank_list_order",
	replacementDefinition: `CREATE INDEX %I ON public.issues USING btree (rank, created_at, key COLLATE "C") INCLUDE (project_key, status)`,
	definition:            `CREATE INDEX %I ON public.issues USING btree (rank, created_at, key COLLATE "C")`,
	build:                 `(rank, created_at, key collate "C")`,
}, {
	schema:                "public",
	table:                 "comments",
	name:                  "comments_artifact_id",
	replacement:           "comments_artifact_created",
	replacementDefinition: "CREATE INDEX %I ON public.comments USING btree (artifact_id, created_at, id) WHERE (artifact_id IS NOT NULL)",
	definition:            "CREATE INDEX %I ON public.comments USING btree (artifact_id) WHERE (artifact_id IS NOT NULL)",
	build:                 "(artifact_id) where artifact_id is not null",
}, {
	schema:                "public",
	table:                 "user_threads",
	name:                  "user_threads_login_thread_project",
	replacement:           "user_threads_login_thread_part",
	replacementDefinition: "CREATE INDEX %I ON public.user_threads USING btree (login, thread_id) INCLUDE (project_key, read_through)",
	definition:            "CREATE INDEX %I ON public.user_threads USING btree (login, thread_id) INCLUDE (project_key)",
	build:                 "(login, thread_id) include (project_key)",
}, {
	schema:     "public",
	table:      "check_states",
	name:       "check_states_unpublished",
	definition: "CREATE INDEX %I ON public.check_states USING btree (issue_key) WHERE (event_seq = 0)",
	build:      "(issue_key) where event_seq = 0",
}, {
	schema:     "public",
	table:      "check_state_sets",
	name:       "check_state_sets_unpublished",
	definition: "CREATE INDEX %I ON public.check_state_sets USING btree (issue_key) WHERE (event_seq = 0)",
	build:      "(issue_key) where event_seq = 0",
}, {
	schema:                "public",
	table:                 "graph_tuples",
	name:                  "graph_tuples_once",
	replacement:           "graph_tuples_repeat_key",
	replacementDefinition: graphTuplesRepeatKey,
	definition:            "CREATE UNIQUE INDEX %I ON public.graph_tuples USING btree (from_kind, from_id, kind, to_kind, to_id, source_event, asserted) WHERE ((to_kind <> 'value'::text) AND (source_event <> 0))",
	build:                 "(from_kind, from_id, kind, to_kind, to_id, source_event, asserted) where to_kind <> 'value' and source_event <> 0",
}, {
	schema:                "public",
	table:                 "graph_tuples",
	name:                  "graph_tuples_value_once",
	replacement:           "graph_tuples_repeat_key",
	replacementDefinition: graphTuplesRepeatKey,
	definition:            "CREATE UNIQUE INDEX %I ON public.graph_tuples USING btree (from_kind, from_id, kind, md5(to_id), source_event, asserted) WHERE ((to_kind = 'value'::text) AND (source_event <> 0))",
	build:                 "(from_kind, from_id, kind, md5(to_id), source_event, asserted) where to_kind = 'value' and source_event <> 0",
}, {
	schema:     "public",
	table:      "message_deliveries",
	name:       "message_deliveries_session_taken",
	definition: "CREATE INDEX %I ON public.message_deliveries USING btree (session_id, created_at DESC) INCLUDE (message_id, state) WHERE (state = ANY (ARRAY['sent'::text, 'queued'::text]))",
	build:      "(session_id, created_at desc) include (message_id, state) where state in ('sent', 'queued')",
}, {
	schema:     "public",
	table:      "messages",
	name:       "messages_deleted",
	definition: "CREATE INDEX %I ON public.messages USING btree (id) WHERE (deleted_at IS NOT NULL)",
	build:      "(id) where deleted_at is not null",
}, {
	schema:     "public",
	table:      "message_block_refs",
	name:       "message_block_refs_to_block_range",
	definition: `CREATE INDEX %I ON public.message_block_refs USING btree (to_kind, to_id COLLATE "C") WHERE (to_kind = ANY (ARRAY['block'::text, 'comment_block'::text, 'message_block'::text, 'ask_block'::text]))`,
	build:      `(to_kind, to_id collate "C") where to_kind in ('block', 'comment_block', 'message_block', 'ask_block')`,
}, {
	schema:      "public",
	table:       "embeddings",
	name:        "embeddings_pending",
	definition:  "CREATE INDEX %I ON public.embeddings USING btree (next_attempt_at, kind, id) WHERE ((embedded_hash IS DISTINCT FROM content_hash) AND (NOT dead))",
	build:       "(next_attempt_at, kind, id) where embedded_hash is distinct from content_hash and not dead",
	olderUpkeep: true,
}, {
	schema:      "public",
	table:       "embeddings",
	name:        "embeddings_window_unembedded_since",
	definition:  "CREATE INDEX %I ON public.embeddings USING btree (kind, dead, pending_since) WHERE ((kind ~ '^(document_block|comment_block|message_block|ask_part)$'::text) AND (text_snapshot ~ '[^[:space:]]'::text) AND ((embedding IS NULL) OR (embedded_hash IS DISTINCT FROM content_hash)))",
	build:       "(kind, dead, pending_since) where kind ~ '^(document_block|comment_block|message_block|ask_part)$' and text_snapshot ~ '[^[:space:]]' and (embedding is null or embedded_hash is distinct from content_hash)",
	olderUpkeep: true,
}, {
	schema:      "public",
	table:       "embeddings",
	name:        "embeddings_window_embedded_since",
	definition:  "CREATE INDEX %I ON public.embeddings USING btree (kind, dead, model, pending_since) WHERE ((kind ~ '^(document_block|comment_block|message_block|ask_part)$'::text) AND (text_snapshot ~ '[^[:space:]]'::text) AND (embedding IS NOT NULL) AND (embedded_hash = content_hash))",
	build:       "(kind, dead, model, pending_since) where kind ~ '^(document_block|comment_block|message_block|ask_part)$' and text_snapshot ~ '[^[:space:]]' and embedding is not null and embedded_hash = content_hash",
	olderUpkeep: true,
}, {
	schema:      "public",
	table:       "embeddings",
	name:        "embeddings_dead_model",
	definition:  "CREATE INDEX %I ON public.embeddings USING btree (dead_model) WHERE ((kind = ANY (ARRAY['issue'::text, 'document_block'::text, 'comment_block'::text, 'message_block'::text, 'ask_part'::text])) AND dead)",
	build:       "(dead_model) where kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part') and dead",
	olderUpkeep: true,
}}

var indexesOfDroppedTables = []retiredIndex{{
	schema: "public",
	table:  "ci_merged_head_runs",
	name:   "ci_merged_head_runs_pull_request",
}}

func allRetiredIndexes() []retiredIndex { return slices.Concat(retiredIndexes, indexesOfDroppedTables) }

type retiredPartitionIndex struct {
	schema, parent, suffix string
	partitions             *regexp.Regexp
	definition             string
}

var retiredPartitionIndexes = []retiredPartitionIndex{{
	schema:     "public",
	parent:     "meaning_vectors",
	suffix:     MeaningVectorGraphSuffix,
	partitions: regexp.MustCompile(`^meaning_vectors_p_[a-z][a-z0-9]{1,9}$`),
	definition: "CREATE INDEX %I ON public.%s USING hnsw (embedding_prefix halfvec_cosine_ops) WITH (m='48', ef_construction='400')",
}, {
	schema:     "public",
	parent:     "meaning_vectors",
	suffix:     "_message_hnsw",
	partitions: regexp.MustCompile(`^meaning_vectors_p_[a-z][a-z0-9]{1,9}$`),
	definition: "CREATE INDEX %I ON public.%s USING hnsw (embedding_prefix halfvec_cosine_ops) WITH (m='16', ef_construction='64') WHERE (kind = 'message_block'::text)",
}}

func (r retiredPartitionIndex) on(partition string) retiredIndex {
	return retiredIndex{schema: r.schema, table: partition, name: partition + r.suffix, definition: strings.Replace(r.definition, "%s", partition, 1), meaningGraph: true}
}

const retiredPartitionIndexOwedSQL = `select c.relname::text from pg_inherits h
	join pg_class c on c.oid = h.inhrelid join pg_namespace n on n.oid = c.relnamespace
	where h.inhparent = to_regclass($1) and n.nspname = $2
	  and exists (select from pg_index i join pg_class x on x.oid = i.indexrelid where i.indrelid = c.oid
		and (x.relname = c.relname || $3
		  or (not (` + searchIndexReadable + `) and pg_get_indexdef(i.indexrelid) = format($4, x.relname, c.relname))))
	order by c.relname`

func (r retiredPartitionIndex) owed(ctx context.Context, query func(context.Context, string, ...any) (pgx.Rows, error)) ([]retiredIndex, error) {
	rows, err := query(ctx, retiredPartitionIndexOwedSQL, pgx.Identifier{r.schema, r.parent}.Sanitize(), r.schema, r.suffix, r.definition)
	if err != nil {
		return nil, fmt.Errorf("read the partitions of %s.%s whose retired index stands: %w", r.schema, r.parent, err)
	}
	partitions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the partitions of %s.%s whose retired index stands: %w", r.schema, r.parent, err)
	}
	owed := make([]retiredIndex, len(partitions))
	for i, partition := range partitions {
		owed[i] = r.on(partition)
	}
	return owed, nil
}

func (r retiredIndex) qualified(name string) string {
	return r.schema + "." + name
}

func (r retiredIndex) qualifiedTable() string {
	return pgx.Identifier{r.schema, r.table}.Sanitize()
}

func RetiredIndexes() []string {
	all := allRetiredIndexes()
	names := make([]string, len(all))
	for i, index := range all {
		names[i] = index.qualified(index.name)
	}
	return names
}

func retiredUpkeepIndexes() []retiredIndex {
	return slices.DeleteFunc(slices.Clone(retiredIndexes), func(index retiredIndex) bool { return !index.olderUpkeep })
}

func IndexRetired(qualifiedName string) bool {
	if slices.Contains(RetiredIndexes(), qualifiedName) {
		return true
	}
	return slices.ContainsFunc(retiredPartitionIndexes, func(index retiredPartitionIndex) bool {
		partition, inSchema := strings.CutPrefix(qualifiedName, index.schema+".")
		partition, suffixed := strings.CutSuffix(partition, index.suffix)
		return inSchema && suffixed && index.partitions.MatchString(partition)
	})
}

func (s *Store) retires(index IndexName) bool {
	return IndexRetired(index.String()) || s.alsoRetires(index)
}

const IndexRetirementLockKey int64 = 0x5245544952454958

const indexRetirementKeyName = "the index retirement's advisory lock"

var ErrIndexRetirementHeld = errors.New("another session holds the index retirement's advisory lock (store.IndexRetirementLockKey), so this process drops nothing now")

var ErrIndexRetirementDeferred = errors.New("the retirement of an index is deferred to a later try")

// ErrIndexRetirementBehindBuild is the ErrIndexRetirementDeferred of a retirement that waits for an
// index build alone: a session holds another index build's key, or the build of a replacement is
// declared in index_build_declarations and no other index stands under its name. That wait ends with
// the build, which can take hours, so it needs no one's attention; the other deferrals can.
var ErrIndexRetirementBehindBuild = fmt.Errorf("%w, after another index build", ErrIndexRetirementDeferred)

const deleteRetiredDeclarationsSQL = `delete from public.index_build_declarations d
	using unnest($1::text[], $2::text[]) r (schema, index_name)
	where d.schema = r.schema and d.index_name = r.index_name`

func (s *Store) retiredIndexes() []retiredIndex { return s.retiredFor(allRetiredIndexes()) }

// RetireIndexes deletes the rows of index_build_declarations of the indexes the store retires
// (RetiredIndexes), keyed by each one's schema and name, and then drops each of
// those indexes that stands, with the leftovers of its concurrent rebuilds, under
// IndexRetirementLockKey (store/README.md, "Retired indexes"). An index that waits for its
// replacement holds back no other, and the error at the end names each such wait; every other
// deferral ends the round, and hides no wait that a build does not end. It answers each index it
// dropped, as schema.name. It leaves the older search upkeep's indexes, which coverage reads until
// the database switches, to RetireSearchUpkeep.
func (s *Store) RetireIndexes(ctx context.Context) (dropped []string, err error) {
	retired := s.retiredIndexes()
	schemas, names := make([]string, len(retired)), make([]string, len(retired))
	for i, index := range retired {
		schemas[i], names[i] = index.schema, index.name
	}
	if _, err := s.Pool.Exec(ctx, deleteRetiredDeclarationsSQL, schemas, names); err != nil {
		return nil, fmt.Errorf("delete the declarations of the retired indexes: %w", err)
	}
	retired = slices.DeleteFunc(retired, func(index retiredIndex) bool { return index.olderUpkeep })
	owed, err := s.indexRetirementOwed(ctx, retired)
	if err != nil || !owed {
		return nil, err
	}
	pooled, err := s.acquireIndexBuildSession(ctx, s.Pool, IndexRetirementLockKey, ErrIndexRetirementHeld)
	if err != nil {
		return nil, err
	}
	defer func() {
		err = s.finishIndexBuildSession(ctx, pooled, IndexRetirementLockKey, indexRetirementKeyName, err)
	}()
	for _, index := range retiredPartitionIndexes {
		owed, err := index.owed(ctx, pooled.Conn().Query)
		if err != nil {
			return nil, err
		}
		retired = append(retired, owed...)
	}
	return s.retireIndexesOn(ctx, pooled.Conn(), retired)
}

func (s *Store) retireIndexesOn(ctx context.Context, conn *pgx.Conn, retired []retiredIndex) (dropped []string, err error) {
	locking := s.locking
	locking.WatchConn = s.indexBuildWatchConn(s.Pool)
	var waits replacementWaits
	for _, index := range retired {
		gone, err := s.retireIndex(ctx, conn, locking, index)
		dropped = append(dropped, gone...)
		var wait replacementWait
		if errors.As(err, &wait) {
			waits = append(waits, wait)
			continue
		}
		if len(waits) != 0 && errors.Is(err, ErrIndexRetirementBehindBuild) && !errors.Is(waits, ErrIndexRetirementBehindBuild) {
			return dropped, fmt.Errorf("%w; %v", waits, err)
		}
		if err != nil {
			return dropped, backgroundGiveWay(err)
		}
	}
	if len(waits) != 0 {
		return dropped, waits
	}
	return dropped, nil
}

type replacementWait struct {
	index, replacement string
	owed               bool
}

func (w replacementWait) Error() string { return replacementWaits{w}.Error() }

func (w replacementWait) Unwrap() error { return replacementWaits{w}.Unwrap() }

type replacementWaits []replacementWait

func (w replacementWaits) Error() string {
	each := make([]string, len(w))
	for i, wait := range w {
		until := "to match its definition and be valid, ready and live"
		if wait.owed {
			until = "whose build is owed"
		}
		each[i] = fmt.Sprintf("%s waits for its replacement %s %s", wait.index, wait.replacement, until)
	}
	return fmt.Sprintf("%v: %s", w.Unwrap(), strings.Join(each, "; "))
}

func (w replacementWaits) Unwrap() error {
	if slices.ContainsFunc(w, func(wait replacementWait) bool { return !wait.owed }) {
		return ErrIndexRetirementDeferred
	}
	return ErrIndexRetirementBehindBuild
}

const indexRetirementOwedSQL = `select exists (
	select from pg_index i join pg_class c on c.oid = i.indexrelid
	where i.indrelid = to_regclass($1)
	  and (c.relname = $2
	    or (not (` + searchIndexReadable + `) and pg_get_indexdef(i.indexrelid) = format($3, c.relname))))`

func (s *Store) indexRetirementOwed(ctx context.Context, retired []retiredIndex) (bool, error) {
	for _, index := range retired {
		var owed bool
		if err := s.Pool.QueryRow(ctx, indexRetirementOwedSQL, index.qualifiedTable(), index.name, index.definition).Scan(&owed); err != nil {
			return false, fmt.Errorf("read whether the retired index %s stands: %w", index.qualified(index.name), err)
		}
		if owed {
			return true, nil
		}
	}
	for _, index := range retiredPartitionIndexes {
		owed, err := index.owed(ctx, s.Pool.Query)
		if err != nil || len(owed) != 0 {
			return len(owed) != 0, err
		}
	}
	return false, nil
}

func (s *Store) retireIndex(ctx context.Context, conn *pgx.Conn, locking pgmigrate.Locking, index retiredIndex) (dropped []string, err error) {
	done := map[string]bool{}
	for {
		state, err := readRetirementState(ctx, conn, index)
		if err != nil {
			return dropped, err
		}
		owed := state.owed(index)
		if len(owed) == 0 {
			return dropped, nil
		}
		if err := state.checkReplacement(index); err != nil {
			return dropped, err
		}
		if len(state.builds) != 0 {
			return dropped, fmt.Errorf("%w: %s wait while an index build of %s is in progress (%s)",
				ErrIndexRetirementDeferred, strings.Join(qualifiedNames(index, owed), ", "), index.qualifiedTable(), strings.Join(state.builds, "; "))
		}
		keys := []indexBuildKey{searchIndexBuildKey, meaningGraphBuildsKey}
		if index.meaningGraph {
			keys = append(keys, meaningVectorsIndexBuildKey)
		}
		building, err := heldIndexBuildKeys(ctx, conn, keys...)
		if err != nil {
			return dropped, err
		}
		if len(building) != 0 {
			return dropped, fmt.Errorf("%w: %s wait while a session holds %s, since that build's last wait would wait for the snapshot of a drop",
				ErrIndexRetirementBehindBuild, strings.Join(qualifiedNames(index, owed), ", "), building[0].name)
		}
		next := owed[0]
		if done[next.name] {
			return dropped, fmt.Errorf("%w: %s stands again after its drop, so a session is making it again", ErrIndexRetirementDeferred, index.qualified(next.name))
		}
		done[next.name] = true
		skipped, err := s.dropRetiredIndex(ctx, conn, locking, index, next)
		if err != nil {
			return dropped, err
		}
		if skipped {
			continue
		}
		dropped = append(dropped, index.qualified(next.name))
		s.afterRetirementDrop(ctx, index.qualified(next.name))
	}
}

type retirementDrop struct{ name, what string }

type retirementState struct {
	stands, readable  bool
	replacementUsable bool
	replacementOwed   bool
	leftovers         []string
	builds            []string
}

func (state retirementState) checkReplacement(index retiredIndex) error {
	if state.replacementUsable {
		return nil
	}
	return replacementWait{index: index.qualified(index.name), replacement: index.qualified(index.replacement), owed: state.replacementOwed}
}

func (state retirementState) owed(index retiredIndex) []retirementDrop {
	var owed []retirementDrop
	if state.stands {
		what := "retired index"
		if !state.readable {
			what = "retired index a cut-short drop left not valid"
		}
		owed = append(owed, retirementDrop{index.name, what})
	}
	for _, leftover := range state.leftovers {
		owed = append(owed, retirementDrop{leftover, "leftover of a concurrent rebuild"})
	}
	return owed
}

func qualifiedNames(index retiredIndex, drops []retirementDrop) []string {
	names := make([]string, 0, len(drops))
	for _, each := range drops {
		names = append(names, index.qualified(each.name))
	}
	return names
}

const readRetirementStateSQL = `select
	exists (select from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = to_regclass($1) and c.relname = $2),
	coalesce((select ` + searchIndexReadable + ` from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = to_regclass($1) and c.relname = $2), false),
	coalesce((select array_agg(c.relname::text order by c.relname)
		from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = to_regclass($1) and c.relname <> $2
		  and not (` + searchIndexReadable + `)
		  and pg_get_indexdef(i.indexrelid) = format($3, c.relname)), '{}'),
	coalesce((select array_agg(format('pid %s, %s, index %s', p.pid, coalesce(p.phase, 'phase unreadable'),
			coalesce(p.index_relid::regclass::text, 'unreadable')) order by p.pid)
		from pg_stat_progress_create_index p
		where p.datid = (select oid from pg_database where datname = current_database())
		  and (p.relid is null or p.relid = to_regclass($1))), '{}'),
	$4::text = '' or exists (
		select from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = to_regclass($1) and c.relname = $4 and ` + searchIndexReadable + `
		  and pg_get_indexdef(i.indexrelid) = format($5, c.relname)),
	exists (select from ` + declarationsTable + ` where schema = $6 and index_name = $4)
		and not exists (select from pg_class c join pg_namespace n on n.oid = c.relnamespace
			where n.nspname = $6 and c.relname = $4 and pg_get_indexdef(c.oid) is distinct from format($5, c.relname))`

func readRetirementState(ctx context.Context, conn *pgx.Conn, index retiredIndex) (retirementState, error) {
	var state retirementState
	if err := conn.QueryRow(ctx, readRetirementStateSQL, index.qualifiedTable(), index.name, index.definition, index.replacement, index.replacementDefinition, index.schema).
		Scan(&state.stands, &state.readable, &state.leftovers, &state.builds, &state.replacementUsable, &state.replacementOwed); err != nil {
		return retirementState{}, fmt.Errorf("read the catalog's state of the retired index %s: %w", index.qualified(index.name), err)
	}
	return state, nil
}

func (s *Store) dropRetiredIndex(ctx context.Context, conn *pgx.Conn, locking pgmigrate.Locking, index retiredIndex, next retirementDrop) (skipped bool, err error) {
	qualified := index.qualified(next.name)
	var started time.Time
	var notOwed error
	drop := pgmigrate.IndexDrop{Name: "index retirement " + qualified, Schema: index.schema, Index: next.name,
		Before: func(ctx context.Context, session *pgx.Conn) error {
			s.beforeRetirementCheck(ctx, qualified)
			state, err := readRetirementState(ctx, session, index)
			if err != nil {
				return fmt.Errorf("its last check before the drop, which sent no drop: %w", err)
			}
			stillOwed := state.stands && next.name == index.name || slices.Contains(state.leftovers, next.name)
			if !stillOwed {
				notOwed = fmt.Errorf("%s is no longer owed a drop by its last check, which sent no drop (a rebuild finished it, or another session dropped it)", qualified)
				return notOwed
			}
			if err := state.checkReplacement(index); err != nil {
				return err
			}
			if len(state.builds) != 0 {
				return fmt.Errorf("%w: %s waits while an index build of %s is in progress (%s)",
					ErrIndexRetirementDeferred, qualified, index.qualifiedTable(), strings.Join(state.builds, "; "))
			}
			started = time.Now()
			slog.Info(indexRetirementDropLine, "index", qualified, "as", next.what)
			return nil
		}}
	if err := locking.ExecIndexDrop(ctx, conn, drop); err != nil {
		if notOwed != nil && errors.Is(err, notOwed) {
			return true, nil
		}
		var timedOut *pgmigrate.LockTimeoutError
		if errors.As(err, &timedOut) {
			return false, deferredRetirementError(err)
		}
		if errors.Is(err, ErrIndexRetirementDeferred) {
			return false, err
		}
		return false, fmt.Errorf("drop the retired index %s: %w", qualified, err)
	}
	slog.Info(indexRetirementDroppedLine, "index", qualified, "took", time.Since(started).String())
	return false, nil
}

func deferredRetirementError(err error) error {
	return deferredRetirement{err}
}

type deferredRetirement struct{ reason error }

func (d deferredRetirement) Error() string {
	return ErrIndexRetirementDeferred.Error() + ": " + d.reason.Error()
}

func (d deferredRetirement) Unwrap() []error { return []error{ErrIndexRetirementDeferred, d.reason} }

const (
	indexRetirementDropLine    = "dispatch: dropping a retired index concurrently"
	indexRetirementDroppedLine = "dispatch: dropped a retired index"
)
