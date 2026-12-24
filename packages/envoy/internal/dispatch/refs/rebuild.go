package refs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type Pool interface {
	store.Queryer
	Begin(ctx context.Context) (pgx.Tx, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

type Rebuild struct {
	Documents  int
	Asks       int
	Comments   int
	Messages   int
	Orphans    int
	Edges      int
	BlocksOwed int
	ItemsOwed  int
}

func RebuildAll(ctx context.Context, pool Pool, origins text.Origins) (Rebuild, error) {
	var report Rebuild
	var started time.Time
	if err := pool.QueryRow(ctx, `select now()`).Scan(&started); err != nil {
		return report, fmt.Errorf("read the database's clock: %w", err)
	}
	sources := []struct {
		kind  string
		query string
		count *int
	}{
		{"artifact", rebuildArtifactSources, &report.Documents},
		{"ask", `select id::text from asks order by id`, &report.Asks},
		{"comment", `select id::text from comments order by id`, &report.Comments},
		{"message", `select id::text from messages where issue_key is not null order by id`, &report.Messages},
	}
	for _, source := range sources {
		ids, err := loadSourceIDs(ctx, pool, source.query)
		if err != nil {
			return report, fmt.Errorf("load %s sources: %w", source.kind, err)
		}
		for _, id := range ids {
			rebuilt, err := replaceInTx(ctx, pool, source.kind, id, origins)
			if err != nil {
				return report, fmt.Errorf("rebuild %s %s: %w", source.kind, id, err)
			}
			if rebuilt {
				*source.count++
			}
		}
	}
	if _, err := pool.Exec(ctx, `delete from refs_grammar_owed where kind = 'scope' and enqueued_at <= $1`, started); err != nil {
		return report, fmt.Errorf("clear the scopes owed an index with the whole grammar: %w", err)
	}
	orphans, err := sweepOrphans(ctx, pool)
	if err != nil {
		return report, err
	}
	report.Orphans = orphans
	owed, err := pool.Exec(ctx, RebuildMarkStatement, BlockIndexMarkingRule)
	if err != nil {
		return report, fmt.Errorf("mark every document owed a block index: %w", err)
	}
	report.BlocksOwed = int(owed.RowsAffected())
	for _, mark := range []struct{ kind, query string }{
		{"comment", `
			insert into comment_block_state (comment_id, owed_at, windows_owed_at) select id, now(), now() from comments
			on conflict (comment_id) do update set owed_at = excluded.owed_at, windows_owed_at = excluded.windows_owed_at`},
		{"message", `
			insert into message_block_state (message_id, owed_at, windows_owed_at) select id, now(), now() from messages
			on conflict (message_id) do update set owed_at = excluded.owed_at, windows_owed_at = excluded.windows_owed_at`},
		{"ask", `
			insert into ask_block_state (ask_id, owed_at, windows_owed_at) select id, now(), now() from asks
			on conflict (ask_id) do update set owed_at = excluded.owed_at, windows_owed_at = excluded.windows_owed_at`},
	} {
		owed, err := pool.Exec(ctx, mark.query)
		if err != nil {
			return report, fmt.Errorf("mark every %s owed a block index: %w", mark.kind, err)
		}
		report.ItemsOwed += int(owed.RowsAffected())
	}
	if err := pool.QueryRow(ctx, `select count(*) from refs`).Scan(&report.Edges); err != nil {
		return report, fmt.Errorf("count references: %w", err)
	}
	return report, nil
}

var RebuildMarkStatement = `
	insert into document_block_versions (artifact_id, store_owed_at, store_owed_rule)
	select id, now(), $1::integer from artifacts where kind = 'doc'
	on conflict (artifact_id) do update set version = null,
		store_owed_at = coalesce(document_block_versions.store_owed_at, excluded.store_owed_at),
		store_owed_rule = ` + OwedRuleKept("document_block_versions", "excluded.store_owed_rule") + `
`

func loadSourceIDs(ctx context.Context, pool Pool, query string) ([]string, error) {
	rows, err := pool.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

const goneSourceOwed = `
		where not exists (
			select 1 from artifacts a where o.kind = 'artifact' and a.id = o.id
			union all
			select 1 from asks k where o.kind = 'ask' and k.id = o.id
			union all
			select 1 from comments c where o.kind = 'comment' and c.id = o.id
			union all
			select 1 from messages m where o.kind = 'message' and m.issue_key is not null and m.id = o.id
		)
	`

func sweepOrphans(ctx context.Context, pool Pool) (int, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	orphans, err := tx.Exec(ctx, `
		delete from refs r
		where not exists (
			select 1 from artifacts a where r.from_kind = 'artifact' and a.id::text = r.from_id
			union all
			select 1 from asks k where r.from_kind = 'ask' and k.id::text = r.from_id
			union all
			select 1 from comments c where r.from_kind = 'comment' and c.id::text = r.from_id
			union all
			select 1 from messages m where r.from_kind = 'message' and m.issue_key is not null and m.id::text = r.from_id
		)
	`)
	if err != nil {
		return 0, fmt.Errorf("delete orphan references: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		delete from refs_forms_owed o`+goneSourceOwed); err != nil {
		return 0, fmt.Errorf("settle the index owed by the sources the orphan sweep found gone: %w", err)
	}
	// kept for one release: store-forms-ref-repair
	if _, err := tx.Exec(ctx, `
		delete from refs_store_forms_owed o`+goneSourceOwed); err != nil {
		return 0, fmt.Errorf("settle the store forms index owed by the sources the orphan sweep found gone: %w", err)
	}
	// kept for one release: result-forms-ref-repair
	if _, err := tx.Exec(ctx, `
		delete from refs_result_forms_owed o`+goneSourceOwed); err != nil {
		return 0, fmt.Errorf("settle the result forms index owed by the sources the orphan sweep found gone: %w", err)
	}
	// kept for one release: one-source-ref-repair
	if _, err := tx.Exec(ctx, `
		delete from refs_one_source_owed o`+goneSourceOwed); err != nil {
		return 0, fmt.Errorf("settle the one source index owed by the sources the orphan sweep found gone: %w", err)
	}
	// kept for one release: one-source-ref-repair
	if _, err := tx.Exec(ctx, `
		delete from refs_one_source_seed_owed o`+goneSourceOwed); err != nil {
		return 0, fmt.Errorf("settle the bootstrap one source index owed by the sources the orphan sweep found gone: %w", err)
	}
	// kept for one release: decisions-ref-repair
	if _, err := tx.Exec(ctx, `
		delete from refs_decisions_forms_owed o`+goneSourceOwed); err != nil {
		return 0, fmt.Errorf("settle the decisions index owed by the sources the orphan sweep found gone: %w", err)
	}
	// kept for one release: decisions-ref-repair
	if _, err := tx.Exec(ctx, `
		delete from refs_decisions_forms_seed_owed o`+goneSourceOwed); err != nil {
		return 0, fmt.Errorf("settle the bootstrap decisions index owed by the sources the orphan sweep found gone: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		with owed as (
			delete from reference_excerpt_owed o
			where not exists (select 1 from artifacts a where a.id = o.artifact_id)
		)
		delete from reference_excerpt_freshness f
		where not exists (select 1 from artifacts a where a.id = f.artifact_id)
	`); err != nil {
		return 0, fmt.Errorf("delete the excerpt freshness and owed rows of the documents the orphan sweep found gone: %w", err)
	}
	return int(orphans.RowsAffected()), tx.Commit(ctx)
}

func replaceInTx(ctx context.Context, pool Pool, fromKind, fromID string, origins text.Origins) (bool, error) {
	read, err := sourceRead(fromKind, fromID)
	if err != nil {
		return false, err
	}
	if fromKind == "artifact" {
		read = unretiredDocumentRead
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var body string
	var author []byte
	found, err := readSourceUnderOwner(ctx, tx, fromKind, fromID, read, &body, &author, new(time.Time))
	if err != nil || !found {
		return false, err
	}
	writer, err := writerOf(author)
	if err != nil {
		return false, fmt.Errorf("read the author of %s %s: %w", fromKind, fromID, err)
	}
	located := NewReader(ctx, tx, writer, fromKind, fromID, origins).Mentions(body)
	if _, err := replaceRefs(ctx, tx, fromKind, fromID, text.Refs(located), nil, false); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

var rebuildArtifactSources = `
			select a.id::text from artifacts a
			where exists (select 1 from artifact_versions v where v.artifact_id = a.id and ` + versions.IsDocument("v") + `)
			  and not ` + DocumentRetired(`a.id`) + `
			order by a.id`

var artifactSourceRead = `select ` + versions.TextOf("v") + `, v.authors->0, v.created_at from artifact_versions v
			where v.artifact_id = $1::uuid and ` + versions.IsDocument("v") + ` order by v.number desc limit 1`

var unretiredDocumentRead = `select ` + versions.TextOf("v") + `, v.authors->0, v.created_at from artifact_versions v
			where v.artifact_id = $1::uuid and ` + versions.IsDocument("v") + ` and not ` + DocumentRetired(`$1::uuid`) + `
			order by v.number desc limit 1`

func sourceRead(kind, id string) (string, error) {
	switch kind {
	case "artifact":
		return artifactSourceRead, nil
	case "ask":
		// AskIndexedText's rule in SQL (AskBlockHeldSQL): an ask a document block holds writes no
		// refs rows of its own, so its text is empty here and its question is the document's to
		// index; an ask whose block has left its document is read whole again.
		return `select case when ` + AskBlockHeldSQL("a") + ` then '' else a.question end, a.author, coalesce(a.edited_at, a.created_at)
			from asks a where a.id = $1::uuid`, nil
	case "comment":
		return `select body, author, coalesce(edited_at, created_at) from comments where id = $1::uuid`, nil
	case "message":
		return `select body, author, coalesce(edited_at, created_at) from messages where id = $1::uuid and issue_key is not null`, nil
	}
	return "", fmt.Errorf("read the text of %s %s: not a reference source", kind, id)
}

func sourceText(ctx context.Context, q store.Queryer, kind, id string) (string, time.Time, bool, error) {
	read, err := sourceRead(kind, id)
	if err != nil {
		return "", time.Time{}, false, err
	}
	var body string
	var writtenAt time.Time
	switch err := q.QueryRow(ctx, read, id).Scan(&body, nil, &writtenAt); {
	case errors.Is(err, pgx.ErrNoRows):
		return "", time.Time{}, false, nil
	case err != nil:
		return "", time.Time{}, false, fmt.Errorf("read the text of %s %s: %w", kind, id, err)
	}
	return body, writtenAt, true, nil
}

func readSourceUnderOwner(ctx context.Context, tx pgx.Tx, kind, id, read string, dest ...any) (bool, error) {
	owner, found, err := sourceOwner(ctx, tx, kind, id)
	if err != nil || !found {
		return false, err
	}
	if owner != nil {
		err = store.LockOwnerAndRead(ctx, tx, *owner, read, []any{id}, dest...)
	} else {
		err = tx.QueryRow(ctx, read, id).Scan(dest...)
	}
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("read %s %s under its owner: %w", kind, id, err)
	}
	return true, nil
}

func sourceOwner(ctx context.Context, q store.Queryer, kind, id string) (*store.Owner, bool, error) {
	var query string
	switch kind {
	case "artifact":
		query = `select issue_key, id::text from artifacts where id = $1::uuid`
	case "ask":
		query = `select issue_key, artifact_id::text from asks where id = $1::uuid`
	case "comment":
		query = `select issue_key, artifact_id::text from comments where id = $1::uuid`
	case "message":
		query = `select issue_key, null::text from messages where id = $1::uuid`
	default:
		return nil, false, fmt.Errorf("read the owner of %s %s: not a reference source", kind, id)
	}
	var issueKey, artifactID *string
	switch err := q.QueryRow(ctx, query, id).Scan(&issueKey, &artifactID); {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, false, nil
	case err != nil:
		return nil, false, fmt.Errorf("read the owner of %s %s: %w", kind, id, err)
	}
	return store.OwnerOf(issueKey, artifactID), true, nil
}

type OwedQueue struct {
	table string
}

var BlockGrammarOwed = OwedQueue{table: "block_grammar_owed"}

var RefsGrammarOwed = OwedQueue{table: "refs_grammar_owed"}

var RefsFormsOwed = OwedQueue{table: "refs_forms_owed"}

// kept for one release: store-forms-ref-repair
var RefsStoreFormsOwed = OwedQueue{table: "refs_store_forms_owed"}

// kept for one release: result-forms-ref-repair
var RefsResultFormsOwed = OwedQueue{table: "refs_result_forms_owed"}

// RefsOneSourceOwed is the queue of sources a build that read a mention from more than one source
// indexed: it indexed a mention inside an ask
// block under the ask as well as the document, a mention in the `selected` or `answer` value of an
// old ask opener under the document, and a key or a `#id` written bare in code as an edge, where
// this build indexes the first under the document alone (AskIndexedText), the second under the
// ask alone (DocumentIndexed) and the third not at all (text.Indexed). It is RefsFormsOwed's rule
// again, for a source that release has already settled: a row stays owed until a build that reads
// each mention from one source has indexed that text itself.
//
// A queue of its own because none of the queues the release before drains can hold the debt. That
// release settles RefsFormsOwed and clears the rows the settle relays into RefsDecisionsFormsOwed,
// RefsStoreFormsOwed and RefsResultFormsOwed in the transaction that wrote the edges of its rule,
// so nothing in any of them says the text was indexed by it. A trigger on RefsFormsOwed relays
// each row a delete removes from it into this queue too, whoever
// deletes it, and that release knows nothing of this table, so the row it relays stays. This
// build deletes the row its own settle relays in settleRelayedFormsStatement, after the delete
// from RefsFormsOwed, in every transaction that indexed the source's whole text, and the forms
// duty drains it (docs.Service.RunRefsFormsReconciliation).
// kept for one release: one-source-ref-repair
var RefsOneSourceOwed = OwedQueue{table: "refs_one_source_owed"}

// RefsDecisionsFormsOwed is the queue of sources a build that reads an issue's Decisions page as
// no more than its document indexed (migration 20261126040000, refs_decisions_forms_owed):
// `dispatch://KEY/decisions` and the page's own link, `/issues/KEY/decisions`, both name the issue
// the page reads the decision nodes of, where the release before reads the first as no reference
// and the second as the issue's retired decisions document (RetiredDecisionsSlug). It is
// RefsFormsOwed's rule again, for a source that release has already settled: a row stays owed
// until a build that reads the page has indexed that text itself.
//
// A queue of its own because RefsFormsOwed alone cannot hold the debt. The release before drains
// RefsFormsOwed too, and settles a row of it as soon as it has indexed the text with the grammar
// it knows, in the transaction that deleted the edges of this reading, so nothing there says the
// text was ever indexed without them. A trigger on that table relays each row a delete removes
// from it (migration 20261126040100), whoever deletes it, and a trigger on each block table owes
// the owner of a block edge to the retired document, the one edge that build can add and delete
// none (migrations 20261126040200-20261126040500). This build deletes the row it relayed in a
// statement of its own, after the delete from RefsFormsOwed, in every transaction that indexed
// the source's whole text (settleDecisionsFormsExpressions): the relay fires at the end of the
// statement that deletes the row it relays, so a delete beside it, in one statement, would run
// before the relay and leave the row for good. It is drained by the duty that drains RefsFormsOwed
// (docs.Service.RunRefsFormsReconciliation).
// kept for one release: decisions-ref-repair
var RefsDecisionsFormsOwed = OwedQueue{table: "refs_decisions_forms_owed"}

// kept for one release: decisions-ref-repair
var RefsDecisionsFormsSeedOwed = OwedQueue{table: "refs_decisions_forms_seed_owed"}

// RefsOneSourceSeedOwed is the bootstrap half of RefsOneSourceOwed.
// It contains the sources already stored when this release was deployed whose
// edges its rule can change, which the forms duty's seed owes an index by that rule, in batches by
// primary key (SeedOneSourceBatch): every ask a document
// block holds, every document whose latest version holds an old ask opener's answer, and every
// text holding a code marker. Nothing else inserts into it, and the relay inserts nowhere else, so
// no writer of either build waits for a seed batch's uncommitted rows. A source in both queues is
// indexed once, and a complete index clears its row of each (settleRelayedFormsStatement). It has
// no trigger, so no delete from it relays anything. It is drained by the same duty, after the
// seed in each pass, and once the seed is finished a drain that finds it empty never reads it
// again.
// kept for one release: one-source-ref-repair
var RefsOneSourceSeedOwed = OwedQueue{table: "refs_one_source_seed_owed"}

// settleRelayedFormsStatement is the delete that clears one source's row of each queue a delete
// from RefsFormsOwed relays into, RefsOneSourceOwed, RefsResultFormsOwed, RefsStoreFormsOwed and
// the live half of the Decisions page's queue, and the rows of the two bootstrap queues,
// RefsOneSourceSeedOwed and the Decisions page's (settleDecisionsFormsExpressions), with the
// source's kind as $1 and its id as $2. A write that indexed the source's whole text queues it as
// a statement of its own after every delete from RefsFormsOwed it queued, and never inside one:
// each relay fires after the statement that deletes the row it relays. The other queues' deletes
// ride in it as common table expressions, so the write clears every such queue in the one
// statement.
const settleRelayedFormsStatement = settleDecisionsFormsExpressions + `,
	store as (delete from refs_store_forms_owed where kind = $1 and id = $2::uuid), -- kept for one release: store-forms-ref-repair
	result as (delete from refs_result_forms_owed where kind = $1 and id = $2::uuid), -- kept for one release: result-forms-ref-repair
	one_source_seed as (delete from refs_one_source_seed_owed where kind = $1 and id = $2::uuid) -- kept for one release: one-source-ref-repair
	delete from refs_one_source_owed where kind = $1 and id = $2::uuid` // kept for one release: one-source-ref-repair

// kept for one release: decisions-ref-repair
const settleDecisionsFormsExpressions = `
	with seed as (delete from refs_decisions_forms_seed_owed where kind = $1 and id = $2::uuid),
	     decisions as (delete from refs_decisions_forms_owed where kind = $1 and id = $2::uuid)`

type Owed struct {
	Queue      OwedQueue
	Kind       string
	ID         string
	EnqueuedAt time.Time
}

func (owed Owed) reindexable() bool {
	switch ItemKind(owed.Kind) {
	case ItemComment, ItemAsk, ItemMessage:
		return true
	}
	return false
}

func (queue OwedQueue) listQuery() string {
	return `
		select o.kind, o.id::text, o.enqueued_at from ` + queue.table + ` o
		order by o.enqueued_at, o.kind, o.id limit $1
	`
}

func (queue OwedQueue) listAfterQuery() string {
	return `
		select o.kind, o.id::text, o.enqueued_at from ` + queue.table + ` o
		where (o.enqueued_at, o.kind, o.id) > ($2, $3, $4::uuid)
		order by o.enqueued_at, o.kind, o.id limit $1
	`
}

func (queue OwedQueue) Table() string {
	return queue.table
}

func (queue OwedQueue) Count(ctx context.Context, q store.Queryer) (int, error) {
	var owed int
	if err := q.QueryRow(ctx, `select count(*) from `+queue.table).Scan(&owed); err != nil {
		return 0, fmt.Errorf("count what %s owes an index: %w", queue.table, err)
	}
	return owed, nil
}

func (queue OwedQueue) settleOwedStatement() string {
	return `delete from ` + queue.table + ` where kind = $1 and id = $2::uuid and enqueued_at = $3`
}

func ListOwed(ctx context.Context, q store.Queryer, queue OwedQueue, limit int) ([]Owed, error) {
	return ListOwedAfter(ctx, q, queue, Owed{}, limit)
}

func ListOwedAfter(ctx context.Context, q store.Queryer, queue OwedQueue, after Owed, limit int) ([]Owed, error) {
	query, args := queue.listQuery(), []any{limit}
	if !after.EnqueuedAt.IsZero() {
		query, args = queue.listAfterQuery(), []any{limit, after.EnqueuedAt, after.Kind, after.ID}
	}
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list what %s owes an index: %w", queue.table, err)
	}
	defer rows.Close()
	owed := []Owed{}
	for rows.Next() {
		source := Owed{Queue: queue}
		if err := rows.Scan(&source.Kind, &source.ID, &source.EnqueuedAt); err != nil {
			return nil, fmt.Errorf("scan a row of %s: %w", queue.table, err)
		}
		owed = append(owed, source)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list what %s owes an index: %w", queue.table, err)
	}
	return owed, nil
}

func (owed Owed) Before(other Owed) bool {
	if !owed.EnqueuedAt.Equal(other.EnqueuedAt) {
		return owed.EnqueuedAt.Before(other.EnqueuedAt)
	}
	if owed.Kind != other.Kind {
		return owed.Kind < other.Kind
	}
	return owed.ID < other.ID
}

func SettleOwed(ctx context.Context, q Execer, source Owed) (bool, error) {
	settled, err := q.Exec(ctx, source.Queue.settleOwedStatement(), source.Kind, source.ID, source.EnqueuedAt)
	if err != nil {
		return false, fmt.Errorf("settle the index %s owes for %s %s: %w", source.Queue.table, source.Kind, source.ID, err)
	}
	return settled.RowsAffected() > 0, nil
}

func StillOwed(ctx context.Context, q store.Queryer, source Owed) (bool, error) {
	var enqueuedAt time.Time
	switch err := q.QueryRow(ctx,
		`select enqueued_at from `+source.Queue.table+` where kind = $1 and id = $2::uuid`,
		source.Kind, source.ID).Scan(&enqueuedAt); {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("read the index %s owes for %s %s: %w", source.Queue.table, source.Kind, source.ID, err)
	}
	return enqueuedAt.Equal(source.EnqueuedAt), nil
}

func QueueSettleOwed(b *store.WriteBatch, source Owed) {
	b.Queue(fmt.Sprintf("settle the index %s owes for %s %s", source.Queue.table, source.Kind, source.ID),
		source.Queue.settleOwedStatement(), source.Kind, source.ID, source.EnqueuedAt)
}

func ReindexOwed(ctx context.Context, pool Pool, source Owed, origins text.Origins) (bool, error) {
	if !source.reindexable() {
		return false, fmt.Errorf("re-index %s %s: a %s row of %s names no text of its own",
			source.Kind, source.ID, source.Kind, source.Queue.table)
	}
	read, err := sourceRead(source.Kind, source.ID)
	if err != nil {
		return false, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var body string
	var writtenAt time.Time
	var author []byte
	found, err := readSourceUnderOwner(ctx, tx, source.Kind, source.ID, read, &body, &author, &writtenAt)
	if err != nil {
		return false, err
	}
	owes, err := StillOwed(ctx, tx, source)
	if err != nil || !owes {
		return false, err
	}
	plan, err := planReindex(ctx, tx, source.Kind, source.ID, body, origins, author, writtenAt, found)
	if err != nil {
		return false, err
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		QueueSettleOwed(b, source)
		plan.queue(b)
		return nil
	}); err != nil {
		return false, fmt.Errorf("re-index %s %s with this build's grammar: %w", source.Kind, source.ID, err)
	}
	return true, tx.Commit(ctx)
}

type reindexPlan struct {
	kind, id       string
	found, indexed bool
	indexing       ItemIndexing
	replacement    Replacement
}

func planReindex(ctx context.Context, tx pgx.Tx, kind, id, body string, origins text.Origins, author []byte, writtenAt time.Time, found bool) (reindexPlan, error) {
	plan := reindexPlan{kind: kind, id: id, found: found}
	if !found {
		return plan, nil
	}
	writer, err := writerOf(author)
	if err != nil {
		return reindexPlan{}, fmt.Errorf("read the author of %s %s: %w", kind, id, err)
	}
	resolve := NewReader(ctx, tx, writer, kind, id, origins)
	located := resolve.Mentions(body)
	switch itemKind := ItemKind(kind); itemKind {
	case ItemComment, ItemMessage:
		index, err := ReadItemIndex(ctx, tx, itemKind, id)
		if err != nil {
			return reindexPlan{}, fmt.Errorf("index the blocks of %s %s: %w", kind, id, err)
		}
		if plan.indexing, err = PlanItemIndex(index, itemKind, id, body, origins, writtenAt, located, nil); err != nil {
			return reindexPlan{}, fmt.Errorf("index the blocks of %s %s: %w", kind, id, err)
		}
		plan.indexed = true
	case ItemAsk:
		// An ask's parts are its question, its options and its answer, where sourceRead reads
		// the question alone, which is what the ask's own refs are written from. They are read
		// from the row the owner lock guards, in the read phase, and planned as every other
		// item's blocks are.
		read, found, err := askForParts(ctx, tx, id)
		if err != nil {
			return reindexPlan{}, err
		}
		if found {
			index, err := ReadItemIndex(ctx, tx, ItemAsk, id)
			if err != nil {
				return reindexPlan{}, fmt.Errorf("index the parts of ask %s: %w", id, err)
			}
			if plan.indexing, err = PlanAskParts(index, resolve, read.ask, AskIndexedText(read.ask, read.held), writtenAt); err != nil {
				return reindexPlan{}, err
			}
			plan.indexed = true
		}
	}
	replacement, err := PlanReplace(ctx, tx, kind, id, text.Refs(located), &writtenAt)
	if err != nil {
		return reindexPlan{}, fmt.Errorf("index %s %s: %w", kind, id, err)
	}
	if plan.indexed {
		replacement = replacement.SettlingForms()
	}
	plan.replacement = replacement
	return plan, nil
}

func (p reindexPlan) queue(b *store.WriteBatch) {
	if !p.found {
		b.Queue(fmt.Sprintf("delete the references of %s %s, which is gone", p.kind, p.id),
			`delete from refs where from_kind = $1 and from_id = $2`, p.kind, p.id)
		queueSettleSourceOwed(b, p.kind, p.id, true)
		return
	}
	if p.indexed {
		p.indexing.Queue(b)
	}
	p.replacement.Queue(b)
}

func ReindexScopeSource(ctx context.Context, pool Pool, kind, id string, origins text.Origins) (bool, error) {
	unlocked, _, found, err := SourceText(ctx, pool, kind, id)
	if err != nil || !found || !HoldsQuestionCandidate(unlocked, origins) {
		return false, err
	}
	read, err := sourceRead(kind, id)
	if err != nil {
		return false, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var body string
	var writtenAt time.Time
	var author []byte
	found, err = readSourceUnderOwner(ctx, tx, kind, id, read, &body, &author, &writtenAt)
	if err != nil || !found {
		return false, err
	}
	if !HoldsQuestionCandidate(body, origins) {
		return false, nil
	}
	plan, err := planReindex(ctx, tx, kind, id, body, origins, author, writtenAt, true)
	if err != nil {
		return false, err
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		plan.queue(b)
		return nil
	}); err != nil {
		return false, fmt.Errorf("re-index %s %s against the questions of its document: %w", kind, id, err)
	}
	return true, tx.Commit(ctx)
}

func SourceText(ctx context.Context, q store.Queryer, kind, id string) (body string, writtenAt time.Time, found bool, err error) {
	return sourceText(ctx, q, kind, id)
}

func HoldsQuestionCandidate(body string, origins text.Origins) bool {
	probe := &questionProbe{}
	_, _ = mentions.Mentions(body, origins, probe)
	return probe.asked
}

type questionProbe struct {
	asked bool
}

func (p *questionProbe) Issues(keys []string) (map[string]bool, error) { return nil, nil }

func (p *questionProbe) Questions() (map[string]text.Ref, error) {
	p.asked = true
	return nil, nil
}

func (p *questionProbe) Items(prefixes []mentions.Prefix) (map[int]string, error) { return nil, nil }
