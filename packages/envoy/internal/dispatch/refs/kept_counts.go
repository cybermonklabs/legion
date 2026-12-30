package refs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const KeptCountsChannel = "dispatch_backlink_marks"

var keptCountedRelations = []string{
	"artifacts", "ask_block_refs", "ask_blocks", "block_refs", "comment_block_refs", "comment_blocks",
	"document_blocks", "graph_nodes", "graph_tuples", "message_block_refs", "message_blocks", "refs",
}

var keptCountTables = []string{"backlink_counts", "backlink_marks", "backlink_pending", "backlink_count_epochs"}

var keptCountEvents = []string{"insert", "update", "delete", "truncate"}

var keptCountGuards = []store.StorageTrigger{
	{Table: "backlink_marks", Name: "backlink_marks_guard"},
	{Table: "backlink_pending", Name: "backlink_pending_guard"},
	{Table: "backlink_counts", Name: "backlink_counts_guard"},
	{Table: "backlink_count_epochs", Name: "backlink_count_epochs_guard"},
	{Table: "backlink_count_epochs", Name: "backlink_count_epochs_rise"},
}

var keptCountFunctions = []string{
	"backlink_ask_of_part(text)", "backlink_mark_links(text[], text[])", "backlink_mark_pending(text, text[])",
}

var keptCountCoreCalled = []string{"block_pointer_targets(text, text)", "block_ref_listed(text[], text)", "user_threads_login(text)"}

var keptCountSchemaHelperCalled = []string{
	"dispatch_block_type_pointer_targets(text, text)",
	"dispatch_block_type_pointer_targets_direct(text, text)",
	"dispatch_viewer_block_type_pointer_targets(text, text)",
}

var keptCountCalled = slices.Concat(keptCountCoreCalled, keptCountSchemaHelperCalled)

var keptCountStorage = func() string {
	relations := make([]string, len(keptCountedRelations))
	for i, relation := range keptCountedRelations {
		relations[i] = `to_regclass('` + relation + `')`
	}
	counted := `array[` + strings.Join(relations, ", ") + `]`
	tables := slices.Concat(keptCountedRelations, keptCountTables, keptSourceTables, keptUntrackedSourceTables)
	slices.Sort(tables)
	return store.StorageIdentity{
		Tables:      slices.Compact(tables),
		Triggers:    keptStorageTriggers(),
		Functions:   keptCountFunctions,
		Definitions: append(slices.Clone(keptCountCoreCalled), keptSourceCalled()...),
		Parts: []string{
			`select concat_ws(' ', 'epoch', epochs.epoch, (
			select string_agg(concat_ws(' ', 'definition', p.proname, p.oid, p.xmin, md5(pg_get_functiondef(p.oid))), ',' order by p.proname, p.oid)
			from unnest(array[` + store.QuoteLiterals(keptCountSchemaHelperCalled) + `]) as kept(signature)
			join pg_proc p on p.oid = to_regprocedure(kept.signature)
		)) from backlink_count_epochs epochs`,
			`select concat_ws(' ', 'columns', string_agg(concat_ws(':', a.attrelid, a.attnum, a.attname, a.atttypid, a.xmin), ',' order by a.attrelid, a.attnum))
			from pg_attribute a where a.attrelid = any(` + counted + `) and a.attnum > 0`,
			`select 'no child tables' where not exists (select 1 from pg_inherits i where i.inhparent = any(` + counted + `))`,
		},
	}.SQL()
}()

const keptCountManifest = "b8cef8f50f8061571cbecdbc59ac5d80"

var keptCountManifestSQL = func() string {
	var triggers []string
	for _, trigger := range keptStorageTriggers() {
		triggers = append(triggers, trigger.Name)
	}
	var functions []string
	for _, signature := range slices.Concat(keptCountFunctions, keptCountCalled, keptSourceCalled()) {
		functions = append(functions, `to_regprocedure('`+signature+`')`)
	}
	named := `t.tgname = any(array[` + store.QuoteLiterals(triggers) + `])`
	return `select coalesce(md5(string_agg(definition, E'\n' order by definition)), '') from (
		select pg_get_triggerdef(t.oid) as definition from pg_trigger t where ` + named + `
		union all
		select pg_get_functiondef(p.oid) from pg_proc p
		where p.oid in (select t.tgfoid from pg_trigger t where ` + named + `) or p.oid = any(array[` + strings.Join(functions, ", ") + `])
	) manifest`
}()

func keptCountTriggers() []store.StorageTrigger {
	triggers := slices.Clone(keptCountGuards)
	for _, relation := range keptCountedRelations {
		for _, event := range keptCountEvents {
			triggers = append(triggers, store.StorageTrigger{Table: relation, Name: "backlink_mark_" + relation + "_" + event})
		}
	}
	return triggers
}

// keptAskCountSQL is the count of an ask that the worker stores. The row rule of the ask passes for the worker, which is
// no request, so the count leaves it out: the storage identity would else have to name each function that the rule calls.
var keptAskCountSQL = sync.OnceValue(func() string {
	statement, _ := backlinkCountSQL("ask", AskBacklinkExclusions, true)
	return strings.Replace(statement, sourceVisibility("'ask'", "edge.to_id"), "true", 1)
})

var keptAskCountDefinition = sync.OnceValue(func() string {
	sum := sha256.New()
	for _, part := range []string{
		keptAskCountSQL(), strings.Join(AskBacklinkExclusions, ","), strings.Join(nodeKinds, ","),
		strings.Join(credentialComparedKinds, ","), keptCountKeysSQL, keptSourceRestrictedSQL, "canonical-source-readers-v1",
	} {
		sum.Write([]byte(part))
		sum.Write([]byte{0})
	}
	return hex.EncodeToString(sum.Sum(nil))
})

func keptReaderCount(row string) string {
	part := func(key string) string {
		return `coalesce(` + row + `.deltas[array_position(` + row + `.keys, ` + key + `)], 0)`
	}
	return row + `.count + ` +
		part(`'a' || (`+graphstore.BoundAuthorKeySQL(backlinkSeen)+`)::text`) + ` + ` +
		part(`'c' || (`+graphstore.BoundCredentialKeySQL(backlinkSeen)+`)::text`)
}

func keptAskCountStatement(ctx context.Context, who model.Actor, ids []string) (string, []any, error) {
	return keptAskCountStatementFrom(ctx, who, ids, "public.dispatch_kept_ask_counts_v1")
}

const keptPendingReadLimit = keptCountFillList

var keptPendingRead = `pending_rows as materialized (
		select p.kind, p.key from backlink_pending p limit ` + strconv.Itoa(keptPendingReadLimit+1) + `
	), ` + keptPendingReach(`select p.kind, p.key from pending_rows p
			where (select count(*) from pending_rows) <= `+strconv.Itoa(keptPendingReadLimit))

func keptAskCountStatementFrom(ctx context.Context, who model.Actor, ids []string, reader string) (string, []any, error) {
	live, args, err := backlinkCountStatement(ctx, who, "ask", ids, AskBacklinkExclusions)
	if err != nil {
		return "", nil, err
	}
	requested, missing, gate := `$1::text[]`, ``, `not exists (select 1 from stored)`
	if len(ids) == 1 {
		requested = `array[$1::text]`
	} else {
		missing = `, missing as materialized (
		select coalesce(array_agg(asked.id), '{}') as ids from unnest($1::text[]) asked (id)
		where not exists (select 1 from stored s where s.id = asked.id)
	)`
		live = strings.ReplaceAll(live, `$1`, `(select missing.ids from missing)::text[]`)
		gate = `not exists (select 1 from stored s where s.id = live.to_id)
			and cardinality((select missing.ids from missing)) > 0`
	}
	return `with stored as materialized (
		select c.ask_id as id, c.kept_count as count
		from ` + reader + `(` + requested + `, '` + keptAskCountDefinition() + `', $3::jsonb) c
		where ` + VisibleKind("ask", "c.ask_id", backlinkSeen) + `
	)` + missing + `
	select s.id, s.count from stored s where s.count <> 0
	union all
	select live.to_id, live.count from (` + live + `) live (to_id, count)
	where ` + gate, args, nil
}

func QueueAskBacklinkCounts(ctx context.Context, b *pgx.Batch, who model.Actor, ids []string, counts map[string]int) error {
	if len(ids) == 0 {
		return nil
	}
	statement, args, err := keptAskCountStatement(ctx, who, ids)
	if err != nil {
		return err
	}
	restore := store.QueueStatementTimeout(b, backlinkCountStatementTimeout)
	b.Queue(statement, args...).Query(func(rows pgx.Rows) error {
		return scanBacklinkCounts(rows, "ask", counts)
	})
	restore()
	return nil
}
