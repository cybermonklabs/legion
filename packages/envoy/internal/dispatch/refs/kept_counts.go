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

// An ask's inbound count is kept across requests: migrations 20261221015400 to 20261221015412
// mark, in the writer's own transaction, each ask whose count a write may change, and a worker in
// each process (KeptCounts) counts every marked ask again with the read's own statement and stores
// the count in parts, one for a reader who sees no node reserved for its author and one for each
// reader key whose own such nodes change it. QueueAskBacklinkCounts answers the stored count only
// where it is exact in the read's own snapshot, and otherwise runs the statement as before, so a
// missed or late count costs a read its speed and never its bytes. The first migration's header
// gives the tables and the marks.

// KeptCountsChannel is the channel the marking triggers notify at their writer's commit, which
// wakes each process's worker.
const KeptCountsChannel = "dispatch_backlink_marks"

// keptCountedRelations is every relation the ask's count reads, through its arms and the two
// functions it calls that read rows (block_ref_listed, block_pointer_targets): each carries the
// marking triggers backlink_mark_<relation>_<event>. TestTheKeptAskCountMarksEveryRelationItReads
// reads the list from Postgres (pg_depend of the statement and the functions' bodies).
var keptCountedRelations = []string{
	"artifacts", "ask_block_refs", "ask_blocks", "block_refs", "comment_block_refs", "comment_blocks",
	"document_blocks", "graph_nodes", "graph_tuples", "message_block_refs", "message_blocks", "refs",
}

// keptCountTables is the kept count's own tables, each with its guard.
var keptCountTables = []string{"backlink_counts", "backlink_marks", "backlink_pending", "backlink_count_epochs"}

// keptCountEvents is the events each counted relation is marked on, one trigger each.
var keptCountEvents = []string{"insert", "update", "delete", "truncate"}

// keptCountGuards is the guards of the count's own tables (migration 20261221015400).
var keptCountGuards = []store.StorageTrigger{
	{Table: "backlink_marks", Name: "backlink_marks_guard"},
	{Table: "backlink_pending", Name: "backlink_pending_guard"},
	{Table: "backlink_counts", Name: "backlink_counts_guard"},
	{Table: "backlink_count_epochs", Name: "backlink_count_epochs_guard"},
	{Table: "backlink_count_epochs", Name: "backlink_count_epochs_rise"},
}

// keptCountFunctions is every function a marking trigger calls beside its own: a replaced one
// changes what is marked, as a replaced trigger function does.
var keptCountFunctions = []string{
	"backlink_ask_of_part(text)", "backlink_mark_links(text[], text[])", "backlink_mark_pending(text, text[])",
}

// keptCountCalled is every function the count's own statement calls, which a read runs as it
// stands whatever its snapshot (store.StorageIdentity's Definitions).
var keptCountCalled = []string{"block_pointer_targets(text, text)", "block_ref_listed(text[], text)", "user_threads_login(text)"}

// keptCountStorage is the storage identity (store.StorageIdentity) a stored count is exact under:
// the counted relations and the count's own tables, every marking trigger and guard in mode A with
// its function, the functions above, and the epoch the worker raises for everything. Beside them
// it hashes every column of the counted relations by its xmin, so a column renamed or added in
// the place of another, which rewrites no table, gives another identity; and it is empty while a
// counted relation has a child table, whose rows a read of its parent counts and its parent's
// triggers do not mark.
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

// keptCountManifest is the hash of the definitions of every marking trigger and guard, of the
// functions they run and of the functions the count calls, as this build's migrations make them
// (keptCountManifestSQL). The worker stores no count where the database's differ: a trigger
// replaced by one that misses a write, then counted under, would leave the counts it stores exact
// under its own identity and stale after that write. TestTheKeptCountsManifestIsTheMigrations
// holds it to a database the build migrated.
const keptCountManifest = "b75680b6aee3ca1c4f266effe1ebbb6c"

// keptCountManifestSQL hashes what keptCountManifest names, in the database.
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

// keptCountTriggers is every guard and marking trigger of the kept count.
func keptCountTriggers() []store.StorageTrigger {
	triggers := slices.Clone(keptCountGuards)
	for _, relation := range keptCountedRelations {
		for _, event := range keptCountEvents {
			triggers = append(triggers, store.StorageTrigger{Table: relation, Name: "backlink_mark_" + relation + "_" + event})
		}
	}
	return triggers
}

// keptAskCountDefinition is what a stored count was counted under, as a hash: the statement for
// one ask (backlinkCountSQL), the kinds the count excludes, binds as $2 and compares the whole
// credential of, and the read of the reader keys the worker counts a part for. A build that
// changes any of them reads no count another build stored. It is read once the registry has
// derived its lists, at the first read.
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
// first part, plus the part of the reader's author key and that of its credential key, each 0
// where the row holds none. A reader that proves no author binds null, whose author key is an
// object of two nulls and whose credential key is null, so it takes the first part alone.
func keptReaderCount(row, param string) string {
	part := func(key string) string {
		return `coalesce(` + row + `.deltas[array_position(` + row + `.keys, ` + key + `)], 0)`
	}
	return row + `.count + ` +
		part(`'a' || (`+graphstore.BoundAuthorKeySQL(param)+`)::text`) + " + " +
		part(`'c' || (`+graphstore.BoundCredentialKeySQL(param)+`)::text`)
}

// keptAskCountStatement is the one statement every reader of the ask's count sends: the stored
// count of each asked ask whose row is exact in the statement's snapshot - counted under this
// build's definition and under the storage identity the statement reads, with no mark of that ask
// and no pending row that reaches it - and the live count (backlinkCountStatement) of every other.
// The statement expands the pending rows itself, as the worker will (keptPendingReach), so a
// pending row makes live only the reads of the asks it reaches; with more than
// keptPendingReadLimit pending rows, or a pending row of everything, every read is live. The live
// statement runs only where an asked ask has no exact row: for one ask, behind a one-time filter
// on the stored row, so its plan is the read's own as before; for several, over the asks with no
// exact row alone (missing), behind a one-time filter on any. ctx names a test's rewrite of the
// live statement, as it does for every count (WithCountStatement).
func keptAskCountStatement(ctx context.Context, who model.Actor, ids []string) (string, []any, error) {
	return keptAskCountStatementWith(ctx, who, ids, keptChecks{})
}

// keptPendingReadLimit is the most pending rows a read expands itself, as many as one unit of the
// worker expands (keptCountFillList): a new document of many blocks leaves a pending row for each,
// and its expansion still costs a read less than the live count. Past it the read counts live.
const keptPendingReadLimit = keptCountFillList

// keptPendingRead is the read's own expansion of the pending rows: pending_rows, at most one past
// the limit, and the asks they reach, pending_reached, while they are within it.
var keptPendingRead = `pending_rows as materialized (
		select p.kind, p.key from backlink_pending p limit ` + strconv.Itoa(keptPendingReadLimit+1) + `
	), ` + keptPendingReach(`select p.kind, p.key from pending_rows p
			where (select count(*) from pending_rows) <= `+strconv.Itoa(keptPendingReadLimit))

// keptChecks names a check of a stored count to leave out of the read. Every read of Dispatch
// makes all four (the zero value); a test leaves one out to show the case it alone catches.
type keptChecks struct {
	noMarkCheck, noPendingCheck, noStorageCheck, noDefinitionCheck bool
}

// keptAskCountStatementWith is keptAskCountStatement with the checks skip names left out.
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
		// Every arm of the several asks' statement keys on its addresses as `= any($1)`.
		live = strings.ReplaceAll(live, `any($1)`, `any((select missing.ids from missing)::text[])`)
		gate = `not exists (select 1 from stored s where s.id = live.to_id)
			and cardinality((select missing.ids from missing)) > 0`
	}
	checks := keptExactChecks(keyed, skip)
	if !skip.noPendingCheck {
		checks = append(checks, `(select count(*) from pending_rows) <= `+strconv.Itoa(keptPendingReadLimit),
			`not exists (select 1 from pending_rows p where p.kind = 'everything')`,
			`not exists (select 1 from pending_reached r where r.ask = c.target_id)`)
	}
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
	return checks
}

// KeptAskCountProof is the issue feed's cache check. Bind its distinct page ask IDs at $1 and
// VisibilityArg(reader) at $2. It returns each exact count beside its public part. Missing or
// marked rows prove nothing. Pending work may reach any of the asks; skip the cache rather than
// expand that work on a cache check. The feed can then use its ordinary live count path.
func KeptAskCountProof(ctx context.Context) string {
	if _, rewritten := ctx.Value(countStatementKey{}).(CountStatement); rewritten {
		return ""
	}
	return keptAskCountProofSQL()
}

var keptAskCountProofSQL = sync.OnceValue(func() string {
	checks := keptExactChecks(`c.target_id = any($1::text[])`, keptChecks{})
	return `select c.target_id, (` + keptReaderCount("c", "$2") + `)::int, c.count
		from backlink_counts c where ` + strings.Join(checks, "\n\t\tand ") + `
		and not exists (select 1 from backlink_pending)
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
