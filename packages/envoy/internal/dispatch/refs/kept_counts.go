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

var keptCountCalled = []string{"block_pointer_targets(text, text)", "block_ref_listed(text[], text)", "user_threads_login(text)"}

var keptCountStorage = func() string {
	relations := make([]string, len(keptCountedRelations))
	for i, relation := range keptCountedRelations {
		relations[i] = `to_regclass('` + relation + `')`
	}
	counted := `array[` + strings.Join(relations, ", ") + `]`
	return store.StorageIdentity{
		Tables:      append(slices.Clone(keptCountedRelations), keptCountTables...),
		Triggers:    keptCountTriggers(),
		Functions:   keptCountFunctions,
		Definitions: keptCountCalled,
		Parts: []string{
			`select concat_ws(' ', 'epoch', epochs.epoch) from backlink_count_epochs epochs`,
			`select concat_ws(' ', 'columns', string_agg(concat_ws(':', a.attrelid, a.attnum, a.attname, a.atttypid, a.xmin), ',' order by a.attrelid, a.attnum))
			from pg_attribute a where a.attrelid = any(` + counted + `) and a.attnum > 0`,
			`select 'no child tables' where not exists (select 1 from pg_inherits i where i.inhparent = any(` + counted + `))`,
		},
	}.SQL()
}()

const keptCountManifest = "b75680b6aee3ca1c4f266effe1ebbb6c"

var keptCountManifestSQL = func() string {
	var triggers []string
	for _, trigger := range keptCountTriggers() {
		triggers = append(triggers, trigger.Name)
	}
	var functions []string
	for _, signature := range append(slices.Clone(keptCountFunctions), keptCountCalled...) {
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

var keptAskCountDefinition = sync.OnceValue(func() string {
	statement, _ := backlinkCountSQL("ask", AskBacklinkExclusions, true)
	sum := sha256.New()
	for _, part := range []string{
		statement, strings.Join(AskBacklinkExclusions, ","), strings.Join(nodeKinds, ","),
		strings.Join(credentialComparedKinds, ","), keptCountKeysSQL,
	} {
		sum.Write([]byte(part))
		sum.Write([]byte{0})
	}
	return hex.EncodeToString(sum.Sum(nil))
})

// keptReaderCount is the stored count of row for the reader bound at param: the
func keptReaderCount(row, param string) string {
	part := func(key string) string {
		return `coalesce(` + row + `.deltas[array_position(` + row + `.keys, ` + key + `)], 0)`
	}
	return row + `.count + ` +
		part(`'a' || (`+graphstore.BoundAuthorKeySQL(param)+`)::text`) + " + " +
		part(`'c' || (`+graphstore.BoundCredentialKeySQL(param)+`)::text`)
}

func keptAskCountStatement(ctx context.Context, who model.Actor, ids []string) (string, []any, error) {
	return keptAskCountStatementWith(ctx, who, ids, keptChecks{})
}

const keptPendingReadLimit = keptCountFillList

var keptPendingRead = `pending_rows as materialized (
		select p.kind, p.key from backlink_pending p limit ` + strconv.Itoa(keptPendingReadLimit+1) + `
	), ` + keptPendingReach(`select p.kind, p.key from pending_rows p
			where (select count(*) from pending_rows) <= `+strconv.Itoa(keptPendingReadLimit))

type keptChecks struct {
	noMarkCheck, noPendingCheck, noStorageCheck, noDefinitionCheck bool
}

func keptAskCountStatementWith(ctx context.Context, who model.Actor, ids []string, skip keptChecks) (string, []any, error) {
	live, args, err := backlinkCountStatement(ctx, who, *model.ServerViewer, "ask", ids, AskBacklinkExclusions)
	if err != nil {
		return "", nil, err
	}
	keyed, missing, gate := `c.target_id = $1`, ``, `not exists (select 1 from stored)`
	if len(ids) > 1 {
		keyed = `c.target_id = any($1)`
		missing = `, missing as materialized (
		select coalesce(array_agg(asked.id), '{}') as ids from unnest($1::text[]) asked (id)
		where not exists (select 1 from stored s where s.id = asked.id)
	)`
		live = strings.ReplaceAll(live, `any($1)`, `any((select missing.ids from missing)::text[])`)
		gate = `not exists (select 1 from stored s where s.id = live.to_id)
			and cardinality((select missing.ids from missing)) > 0`
	}
	checks := keptExactChecks(keyed, skip)
	return `with ` + keptPendingRead + `, stored as materialized (
		select c.target_id as id, ` + keptReaderCount("c", backlinkSeen) + ` as count
		from backlink_counts c
		where ` + strings.Join(checks, "\n\t\t\tand ") + `
	)` + missing + `
	select s.id, s.count::int from stored s where s.count <> 0
	union all
	select live.to_id, live.count from (` + live + `) live (to_id, count)
	where ` + gate, args, nil
}

func keptExactChecks(keyed string, skip keptChecks) []string {
	checks := []string{`c.target_kind = 'ask'`, keyed}
	if !skip.noDefinitionCheck {
		checks = append(checks, `c.definition = '`+keptAskCountDefinition()+`'`)
	}
	if !skip.noStorageCheck {
		checks = append(checks, `c.storage = `+keptCountStorage)
	}
	if !skip.noMarkCheck {
		checks = append(checks, `not exists (select 1 from backlink_marks m where m.target_kind = 'ask' and m.target_id = c.target_id)`)
	}
	if !skip.noPendingCheck {
		checks = append(checks, `(select count(*) from pending_rows) <= `+strconv.Itoa(keptPendingReadLimit),
			`not exists (select 1 from pending_rows p where p.kind = 'everything')`,
			`not exists (select 1 from pending_reached r where r.ask = c.target_id)`)
	}
	return checks
}

// KeptAskCountProof is the issue feed's cache check. Bind its distinct page ask IDs at $1 and
// VisibilityArg(reader) at $2. It returns each exact count beside its public part. Missing or
// marked rows prove nothing, nor do rows reached by pending work. Like the ordinary read, it
// proves no counts when the pending rows exceed the read limit or name everything.
func KeptAskCountProof(ctx context.Context) string {
	if _, rewritten := ctx.Value(countStatementKey{}).(CountStatement); rewritten {
		return ""
	}
	return keptAskCountProofSQL()
}

var keptAskCountProofSQL = sync.OnceValue(func() string {
	checks := keptExactChecks(`c.target_id = any($1::text[])`, keptChecks{})
	return `with ` + keptPendingRead + `
		select c.target_id, (` + keptReaderCount("c", "$2") + `)::int, c.count
		from backlink_counts c where ` + strings.Join(checks, "\n\t\tand ") + `
		order by c.target_id collate "C"`
})

// QueueAskBacklinkCounts queues the counts for reads. Stored counts are safe only for a
// viewer that sees every row. Other viewers count live so they never reuse hidden edges
// from a stored count. An ask with no counted edge stays absent from counts.
func QueueAskBacklinkCounts(ctx context.Context, b *pgx.Batch, who model.Actor, reads model.Viewer, ids []string, counts map[string]int) error {
	if len(ids) == 0 {
		return nil
	}
	if _, rewritten := ctx.Value(countStatementKey{}).(CountStatement); rewritten || !(reads.All || reads.Open && !reads.AnyPrivate) {
		return QueueBacklinkCounts(ctx, b, who, reads, "ask", ids, AskBacklinkExclusions, counts)
	}
	statement, args, err := keptAskCountStatement(ctx, who, ids)
	if err != nil {
		return err
	}
	b.Queue(statement, args...).Query(func(rows pgx.Rows) error {
		return scanBacklinkCounts(rows, "ask", counts)
	})
	return nil
}
