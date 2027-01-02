package refs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func MentionExcerpts(markdown string, blocks []pmdoc.BlockOffset, located []text.Located, origins text.Origins) map[Target]model.GraphExcerpt {
	starts := make([]int, len(located))
	for i, mention := range located {
		starts[i] = mention.Offset
	}
	holders := innermostBlocks(everyBlock(blocks), starts)
	excerpts := make(map[Target]model.GraphExcerpt)
	for i, mention := range located {
		if holders[i] < 0 {
			continue
		}
		target, ok := TargetOf(mention.Ref)
		if !ok {
			continue
		}
		if _, found := excerpts[target]; found {
			continue
		}
		block := blocks[holders[i]]
		excerpts[target] = model.GraphExcerpt{
			BlockID: block.ID,
			Text:    BlockExcerpt(markdown[block.From:block.To], origins),
		}
	}
	return excerpts
}

// RecordExcerpts writes the excerpts of version on at most most of the document's references, and answers
// those whose served excerpt moved. more says that it left some. A reference that it wrote needs no write
// again, so the caller repeats the call until none is left, and only that last call records that the
// document's excerpts are those of version.
func RecordExcerpts(ctx context.Context, q BatchQueryer, fromID string, version int, excerpts map[Target]model.GraphExcerpt, most int) (moved []Target, more bool, err error) {
	kinds, ids, blockIDs, texts := ExcerptColumns(excerpts)
	batch := &pgx.Batch{}
	restoreTimeout := store.QueueStatementTimeout(batch, excerptWriteStatementTimeout)
	restorePlan := store.QueueListPlan(batch, len(ids))
	batch.Queue(recordExcerptsStatement, fromID, version, kinds, ids, blockIDs, texts, most).Query(func(rows pgx.Rows) error {
		var kind, id *string
		_, err := pgx.ForEachRow(rows, []any{&more, &kind, &id}, func() error {
			if kind != nil && id != nil {
				moved = append(moved, Target{Kind: *kind, ID: *id})
			}
			return nil
		})
		return err
	})
	restorePlan()
	restoreTimeout()
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		return nil, false, fmt.Errorf("record reference excerpts of %s: %w", fromID, err)
	}
	return moved, more, nil
}

const excerptWriteStatementTimeout = 150 * time.Second

func QueueRecordExcerpts(b *store.WriteBatch, fromID string, version int, excerpts map[Target]model.GraphExcerpt) {
	kinds, ids, blockIDs, texts := ExcerptColumns(excerpts)
	store.QueueAsOwner(b, store.OwnerWritesTextReferences, func(b *store.WriteBatch) {
		b.QueueList(len(ids), "record reference excerpts of "+fromID, queueRecordExcerptsStatement, fromID, version, kinds, ids, blockIDs, texts)
	})
}

// ExcerptRecord is the write of the excerpts of one document version, as ExcerptsMoved plans it: of
// the mentions the document already holds, those whose row owes an excerpt or holds another than
// the version cuts.
type ExcerptRecord struct {
	fromID    string
	version   int
	excerpts  map[Target]model.GraphExcerpt
	differing []Target
	whole     bool
}

// Whole answers the record that sends every excerpt of the version, which the database compares. A
// transaction that queued an earlier version of the document needs it: ExcerptsMoved read none of
// the rows that the earlier version writes.
func (r ExcerptRecord) Whole() ExcerptRecord {
	r.whole = true
	return r
}

// Queue queues the record behind the version's references (Replacement.QueueWithExcerpts), whose
// insert carries the excerpts of new mentions. The caller holds the document owner's lock from
// ExcerptsMoved to the write, as each writer of a stored excerpt or of an owed row does, so the
// rows are still as ExcerptsMoved read them. A document with a row in reference_excerpt_owed gets
// the whole record, since that one also settles the row.
func (r ExcerptRecord) Queue(b *store.WriteBatch) {
	if r.whole {
		QueueRecordExcerpts(b, r.fromID, r.version, r.excerpts)
		return
	}
	n := len(r.differing)
	kinds, ids := make([]string, n), make([]string, n)
	blockIDs, texts, cleared := make([]string, n), make([]string, n), make([]bool, n)
	for index, target := range r.differing {
		excerpt, found := r.excerpts[target]
		kinds[index], ids[index] = target.Kind, target.ID
		blockIDs[index], texts[index], cleared[index] = excerpt.BlockID, excerpt.Text, !found
	}
	store.QueueAsOwner(b, store.OwnerWritesTextReferences, func(b *store.WriteBatch) {
		b.QueueList(n, "record the differing reference excerpts of "+r.fromID, recordDifferingExcerptsStatement,
			r.fromID, r.version, kinds, ids, blockIDs, texts, cleared)
	})
}

const unnestedExcerpts = `with e(kind, id, block_id, text) as (select * from unnest($3::text[], $4::text[], $5::text[], $6::text[]))`

const freshnessBelowVersion = `not exists (select 1 from reference_excerpt_freshness f where f.artifact_id = $1::text::uuid and f.version >= $2)`

const raiseFreshness = `on conflict (artifact_id) do update set version = excluded.version where f.version < excluded.version`

func documentOwedWhole(id string) string {
	return `exists (select 1 from reference_excerpt_owed o where o.artifact_id = ` + id + `
		and o.version > coalesce((select f.version from reference_excerpt_freshness f where f.artifact_id = o.artifact_id), 0))`
}

func documentHoldsMention(id string) string {
	return `(select 1 from refs m where m.from_kind = 'artifact' and m.from_id = ` + id + `::text limit 1) is not null`
}

func excerptNeedsWrite(cut string) string {
	return `(r.excerpt_version is null
		       or (r.excerpt_version < $2 and (select unchecked from document)
		           and (r.excerpt_block_id, r.excerpt_text) is distinct from (` + cut + `.block_id, ` + cut + `.text)))`
}

// recordRuleWrites is the write of a version's excerpts behind the CTEs e and document. bound ends the
// query of the references to write, and last is a condition on the two writes that end the document's debt.
func recordRuleWrites(bound, last string) string {
	return `
	cut as materialized (
		select r.from_kind, r.from_id, r.to_kind, r.to_id, e.block_id, e.text,
		       case when r.excerpt_version is not null then r.excerpt_text end as served_text,
		       case when r.excerpt_version is not null and r.excerpt_text is not null then coalesce(r.excerpt_block_id, '') end as served_block
		from (
			select * from refs
			where from_kind = 'artifact' and from_id = $1::text and (select recorded from document)
		) r
		full join e on e.kind = r.to_kind and e.id = r.to_id
		where ` + excerptNeedsWrite("e") + bound + `
	),
	written as (
		update refs r
		set excerpt_version = $2, excerpt_block_id = p.block_id, excerpt_text = p.text
		from cut p
		where ` + isNamedReference + `
		  and ` + excerptNeedsWrite("p") + `
		returning r.to_kind, r.to_id, p.served_block, p.served_text, r.excerpt_text as text_after,
		          case when r.excerpt_text is not null then coalesce(r.excerpt_block_id, '') end as block_after
	),
	checked as (
		insert into reference_excerpt_freshness as f (artifact_id, version)
		select $1::text::uuid, $2 from document where recorded and unchecked` + last + `
		` + raiseFreshness + `
	),
	settled as (
		delete from reference_excerpt_owed o
		where o.artifact_id = $1::text::uuid and o.version <= $2 and (select recorded from document)` + last + `
	)`
}

const movedByRecord = `(w.served_block, w.served_text) is distinct from (w.block_after, w.text_after)`

// The full join of cut also holds the excerpts with no reference. They are never written, so they must
// not count among the references that one call takes.
var recordExcerptsStatement = `
	` + unnestedExcerpts + `,
	document as (
		select (select coalesce(max(v.number), 0) from artifact_versions v where v.artifact_id = $1::text::uuid) <= $2 as recorded,
		       ` + freshnessBelowVersion + ` as unchecked
	),` + recordRuleWrites(` and num_nonnulls(r.to_id) = 1
		limit $7`, ` and (select count(*) from cut) < $7`) + `
	select (select count(*) from cut) >= $7, w.to_kind, w.to_id
	from (select 1) one left join written w on ` + movedByRecord + `
	order by w.to_kind, w.to_id`

var queueRecordExcerptsStatement = `
	` + unnestedExcerpts + `,
	document as (
		select true as recorded,
		       ` + freshnessBelowVersion + ` as unchecked
	),` + recordRuleWrites("", "") + `
	select w.to_kind, w.to_id from written w
	where ` + movedByRecord + `
	order by w.to_kind, w.to_id`

var recordDifferingExcerptsStatement = `
	with p(from_kind, from_id, to_kind, to_id, block_id, text) as materialized (
		select 'artifact', $1::text, s.kind, s.id, case when not s.cleared then s.block_id end, case when not s.cleared then s.text end
		from unnest($3::text[], $4::text[], $5::text[], $6::text[], $7::bool[]) as s(kind, id, block_id, text, cleared)
	),
	document as (select ` + freshnessBelowVersion + ` as unchecked),
	written as (
		update refs r
		set excerpt_version = $2, excerpt_block_id = p.block_id, excerpt_text = p.text
		from p
		where ` + isNamedReference + `
		  and ` + excerptNeedsWrite("p") + `
	)
	insert into reference_excerpt_freshness as f (artifact_id, version)
	select $1::text::uuid, $2 from document where unchecked
	` + raiseFreshness

func ExcerptsMoved(ctx context.Context, q store.Queryer, fromID string, version int, held []Target, excerpts map[Target]model.GraphExcerpt) ([]Target, ExcerptRecord, error) {
	type storedExcerpt struct {
		version     *int
		block, text *string
	}
	rows, err := queryAsOwner(ctx, q, store.OwnerWritesTextReferences, excerptsMovedQuery, fromID, version)
	if err != nil {
		return nil, ExcerptRecord{}, fmt.Errorf("read the reference excerpts of %s: %w", fromID, err)
	}
	defer rows.Close()
	stored := make(map[Target]storedExcerpt)
	unchecked, owedWhole := false, false
	record := ExcerptRecord{fromID: fromID, version: version, excerpts: excerpts}
	differs := func(row storedExcerpt, target Target) bool {
		excerpt, found := excerpts[target]
		if !found {
			return row.block != nil || row.text != nil
		}
		return row.block == nil || row.text == nil || *row.block != excerpt.BlockID || *row.text != excerpt.Text
	}
	for rows.Next() {
		var kind, id *string
		var row storedExcerpt
		if err := rows.Scan(&kind, &id, &row.version, &row.block, &row.text, &unchecked, &owedWhole, &record.whole); err != nil {
			return nil, ExcerptRecord{}, fmt.Errorf("scan a reference excerpt of %s: %w", fromID, err)
		}
		if kind == nil || id == nil {
			continue
		}
		target := Target{Kind: *kind, ID: *id}
		stored[target] = row
		if row.version == nil || (*row.version < version && unchecked && differs(row, target)) {
			record.differing = append(record.differing, target)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, ExcerptRecord{}, fmt.Errorf("read the reference excerpts of %s: %w", fromID, err)
	}
	servedFrom := func(row storedExcerpt) (model.GraphExcerpt, bool) {
		if row.version == nil || row.text == nil {
			return model.GraphExcerpt{}, false
		}
		excerpt := model.GraphExcerpt{Text: *row.text}
		if row.block != nil {
			excerpt.BlockID = *row.block
		}
		return excerpt, true
	}
	moved := []Target{}
	seen := make(map[Target]struct{}, len(held))
	for _, target := range held {
		if _, dup := seen[target]; dup {
			continue
		}
		seen[target] = struct{}{}
		row := stored[target]
		after, servedAfter := excerpts[target]
		if row.version != nil && (*row.version >= version || !unchecked) {
			if !owedWhole {
				continue
			}
			after, servedAfter = servedFrom(row)
		}
		var before model.GraphExcerpt
		servedBefore := false
		if !owedWhole {
			before, servedBefore = servedFrom(row)
		}
		if servedBefore != servedAfter || (servedAfter && before != after) {
			moved = append(moved, target)
		}
	}
	slices.SortFunc(moved, func(a, b Target) int {
		return cmp.Or(strings.Compare(a.Kind, b.Kind), strings.Compare(a.ID, b.ID))
	})
	return moved, record, nil
}

var excerptsMovedQuery = `
	select r.to_kind, r.to_id, r.excerpt_version, r.excerpt_block_id, r.excerpt_text,
	       ` + freshnessBelowVersion + `,
	       ` + documentOwedWhole("$1::text::uuid") + `,
	       exists (select 1 from reference_excerpt_owed o where o.artifact_id = $1::text::uuid)
	from (select 1) document
	left join refs r on r.from_kind = 'artifact' and r.from_id = $1::text`

func ExcerptColumns(excerpts map[Target]model.GraphExcerpt) (kinds, ids, blockIDs, texts []string) {
	kinds = make([]string, 0, len(excerpts))
	ids = make([]string, 0, len(excerpts))
	blockIDs = make([]string, 0, len(excerpts))
	texts = make([]string, 0, len(excerpts))
	for target, excerpt := range excerpts {
		kinds = append(kinds, target.Kind)
		ids = append(ids, target.ID)
		blockIDs = append(blockIDs, excerpt.BlockID)
		texts = append(texts, excerpt.Text)
	}
	return kinds, ids, blockIDs, texts
}

func StoredExcerptsOf(ctx context.Context, q store.Queryer, who model.Actor, toKind, toID string, documents []string) (map[string]model.GraphExcerpt, error) {
	if len(documents) == 0 {
		return make(map[string]model.GraphExcerpt), nil
	}
	excerpts := make(map[string]model.GraphExcerpt)
	rows, err := q.Query(ctx, storedExcerptsStatement(), toKind, toID, VisibilityArg(who), documents)
	if err != nil {
		return nil, fmt.Errorf("read reference excerpts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var fromID string
		var excerpt model.GraphExcerpt
		if err := rows.Scan(&fromID, &excerpt.BlockID, &excerpt.Text); err != nil {
			return nil, fmt.Errorf("scan reference excerpt: %w", err)
		}
		excerpts[fromID] = excerpt
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read reference excerpts: %w", err)
	}
	return excerpts, nil
}

func storedExcerptsStatement() string {
	return `
		select r.from_id, coalesce(r.excerpt_block_id, ''), r.excerpt_text from refs r
		cross join lateral ` + store.RowByKey(`artifacts`, `a`, `id`, store.CanonicalUUID(`r.from_id`)) + `
		where r.to_kind = (select $1::text) and r.to_id = (select $2::text) and r.from_kind = 'artifact'
		  and r.from_id = any($4)
		  and r.excerpt_text is not null and r.excerpt_version is not null
		  and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
		  and ` + citingDocumentNotOwedWhole + `
		  and ` + VisibleKind("artifact", "a.ref_key", "$3") + `
		  and ` + VisibleKind("block", `a.ref_key || '#' || r.excerpt_block_id`, "$3") + `
	`
}

func SetDocumentMentionExcerpts(ctx context.Context, q store.Queryer, who model.Actor, query Query, edges []Edge) error {
	documents := mentioningDocuments(edges)
	if len(documents) == 0 {
		return nil
	}
	stored, err := StoredExcerptsOf(ctx, q, who, query.Kind, query.ID, documents)
	if err != nil {
		return err
	}
	applyStoredExcerpts(edges, stored)
	return nil
}

func mentioningDocuments(edges []Edge) []string {
	var documents []string
	held := map[string]bool{}
	for _, edge := range edges {
		if isDocumentMention(edge.GraphEdge) && !held[edge.Node.ID] {
			held[edge.Node.ID] = true
			documents = append(documents, edge.Node.ID)
		}
	}
	return documents
}

func isDocumentMention(edge model.GraphEdge) bool {
	return edge.Kind == "mentions" && edge.Node.Kind == "artifact"
}

func applyStoredExcerpts(edges []Edge, stored map[string]model.GraphExcerpt) {
	for index := range edges {
		edge := &edges[index]
		if !isDocumentMention(edge.GraphEdge) {
			continue
		}
		if excerpt, found := stored[edge.Node.ID]; found {
			edge.ReplaceExcerpt(&excerpt, ExcerptSource{})
		}
	}
}

var citingDocumentNotOwedWhole = `not ` + documentOwedWhole("a.id")

type ExcerptDrift struct {
	FromID    string
	Version   int
	BackedOff bool
}

var driftedExcerptsAtQuery = `
	select d.from_id,
	       (select coalesce(max(v.number), 0) from artifact_versions v where v.artifact_id = d.from_id::uuid),
	       exists (select 1 from reference_excerpt_backoff b where b.artifact_id = d.from_id::uuid)
	from (
		select distinct owing.from_id
		from (
			select r.from_id from refs r
			where r.from_kind = 'artifact' and r.excerpt_version is null
			union all
			select o.artifact_id::text from reference_excerpt_owed o
			where o.version > coalesce((select f.version from reference_excerpt_freshness f where f.artifact_id = o.artifact_id), 0)
			  and ` + documentHoldsMention("o.artifact_id") + `
		) owing
		where not exists (
			select 1 from reference_excerpt_backoff b
			where b.artifact_id = owing.from_id::uuid and b.next_attempt_at > coalesce($2::timestamptz, now())
			  and b.version = (select coalesce(max(v.number), 0) from artifact_versions v where v.artifact_id = b.artifact_id)
		)
		  and not ` + DocumentRetired("owing.from_id::uuid") + `
		order by owing.from_id
		limit $1
	) d
	order by d.from_id`

func DriftedExcerptsAt(ctx context.Context, q store.Queryer, limit int, at *time.Time) ([]ExcerptDrift, error) {
	rows, err := q.Query(ctx, driftedExcerptsAtQuery, limit, at)
	if err != nil {
		return nil, fmt.Errorf("list drifted reference excerpts: %w", err)
	}
	defer rows.Close()
	drifted := []ExcerptDrift{}
	for rows.Next() {
		var document ExcerptDrift
		if err := rows.Scan(&document.FromID, &document.Version, &document.BackedOff); err != nil {
			return nil, fmt.Errorf("scan drifted reference excerpt: %w", err)
		}
		drifted = append(drifted, document)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list drifted reference excerpts: %w", err)
	}
	return drifted, nil
}

func DeferExcerptsAt(ctx context.Context, q Execer, fromID string, version int, base, ceiling time.Duration, at *time.Time) error {
	if _, err := q.Exec(ctx, `
		insert into reference_excerpt_backoff as b (artifact_id, version, attempts, next_attempt_at)
		values ($1::uuid, $2, 1, coalesce($5::timestamptz, now()) + make_interval(secs => least($3::float8, $4::float8) * (1 + 0.2 * random())))
		on conflict (artifact_id) do update set
			version = excluded.version,
			attempts = case when b.version = excluded.version then b.attempts + 1 else 1 end,
			next_attempt_at = coalesce($5::timestamptz, now()) + make_interval(secs => least(
				$3::float8 * power(2, case when b.version = excluded.version then least(b.attempts, 30) else 0 end),
				$4::float8
			) * (1 + 0.2 * random()))
	`, fromID, version, base.Seconds(), ceiling.Seconds(), at); err != nil {
		return fmt.Errorf("defer the reference excerpts of %s: %w", fromID, err)
	}
	return nil
}

// RestartExcerptBackoffsAt makes each deferred document due within base, as if it had not failed yet.
// A process counts the ends of a step at its limit by itself (store.Pool.InBackground), so three in a
// row must fit in its life, however long an earlier process had put the document off.
func RestartExcerptBackoffsAt(ctx context.Context, q Execer, base time.Duration, at *time.Time) error {
	if _, err := q.Exec(ctx, `
		update reference_excerpt_backoff set attempts = 0,
			next_attempt_at = least(next_attempt_at, coalesce($2::timestamptz, now()) + make_interval(secs => $1::float8))
	`, base.Seconds(), at); err != nil {
		return fmt.Errorf("restart the backoff of the deferred reference excerpts: %w", err)
	}
	return nil
}

func ClearExcerptBackoff(ctx context.Context, q Execer, fromID string) error {
	if _, err := q.Exec(ctx, `delete from reference_excerpt_backoff where artifact_id = $1::uuid`, fromID); err != nil {
		return fmt.Errorf("clear the reference excerpt backoff of %s: %w", fromID, err)
	}
	return nil
}

func documentOwes(id string) string {
	return `((exists (select 1 from refs r where r.from_kind = 'artifact' and r.excerpt_version is null and r.from_id = ` + id + `::text)
		or (` + documentOwedWhole(id) + ` and ` + documentHoldsMention(id) + `))
		and not ` + DocumentRetired(id) + `)`
}

var (
	settledExcerptBackoff = `
		with settled as (
			delete from reference_excerpt_backoff b
			where not ` + documentOwes("b.artifact_id") + `
		)`
	countedExcerptBackoff = `
		from reference_excerpt_backoff b
		where b.version = (select coalesce(max(v.number), 0) from artifact_versions v where v.artifact_id = b.artifact_id)
		  and ` + documentOwes("b.artifact_id")
)

var (
	nextExcerptRetryQuery   = settledExcerptBackoff + ` select min(b.next_attempt_at) ` + countedExcerptBackoff
	nextExcerptRetryAtQuery = settledExcerptBackoff + `
		select round(extract(epoch from min(b.next_attempt_at) - coalesce($1::timestamptz, now())) * 1000000)::bigint ` + countedExcerptBackoff
)

func NextExcerptRetry(ctx context.Context, q store.Queryer) (time.Time, error) {
	var next *time.Time
	if err := q.QueryRow(ctx, nextExcerptRetryQuery).Scan(&next); err != nil {
		return time.Time{}, fmt.Errorf("read the next reference excerpt retry: %w", err)
	}
	if next == nil {
		return time.Time{}, nil
	}
	return *next, nil
}

func NextExcerptRetryAt(ctx context.Context, q store.Queryer, at *time.Time) (wait time.Duration, owed bool, err error) {
	var micros *int64
	if err := q.QueryRow(ctx, nextExcerptRetryAtQuery, at).Scan(&micros); err != nil {
		return 0, false, fmt.Errorf("read the next reference excerpt retry: %w", err)
	}
	if micros == nil {
		return 0, false, nil
	}
	return time.Duration(*micros) * time.Microsecond, true, nil
}

func OweExcerpts(b *store.WriteBatch, fromID string, version int) {
	store.QueueAsOwner(b, store.OwnerWritesTextReferences, func(b *store.WriteBatch) {
		b.Queue("owe the reference excerpts of "+fromID, `
		with owed as (
			insert into reference_excerpt_owed as o (artifact_id, version) values ($1::text::uuid, $2)
			on conflict (artifact_id) do update set version = excluded.version where o.version < excluded.version
		)
		select pg_notify('dispatch_excerpts_owed', '')
		where `+documentHoldsMention("$1")+`
	`, fromID, version)
	})
}

func ClearExcerpts(b *store.WriteBatch, fromID string) {
	store.QueueAsOwner(b, store.OwnerWritesTextReferences, func(b *store.WriteBatch) {
		b.QueueLockWait("lock the reference excerpts of "+fromID, `
		select 1 from refs where from_kind = 'artifact' and from_id = $1
		order by to_kind, to_id
		for no key update
	`, fromID)
		b.Queue("mark the reference excerpts of "+fromID+" owed", `
		with owed as (
			update refs set excerpt_version = null
			where from_kind = 'artifact' and from_id = $1 and excerpt_version is not null
		)
		select pg_notify('dispatch_excerpts_owed', '')
		where exists (select 1 from refs where from_kind = 'artifact' and from_id = $1)
	`, fromID)
	})
}

const staleExcerptsBatch = 100

// staleExcerptsPart is the most references that a batch marks of one document: one document can hold so
// many that a mark of all of them never fits in the limit of a step.
const staleExcerptsPart = 10_000

const staleExcerptsWalkStart = "00000000-0000-0000-0000-000000000000"

type StaleExcerptsReport struct {
	Batches      int
	LongestBatch time.Duration
}

type staleExcerptsReportKey struct{}

func WithStaleExcerptsReport(ctx context.Context, report *StaleExcerptsReport) context.Context {
	return context.WithValue(ctx, staleExcerptsReportKey{}, report)
}

func MarkStaleExcerpts(ctx context.Context, steps Background) (int64, error) {
	return markStaleExcerpts(ctx, steps, staleExcerptsWalkRows)
}

func markStaleExcerpts(ctx context.Context, steps Background, walkRows int) (int64, error) {
	seams := staleExcerptsSeamsOf(ctx)
	report, _ := ctx.Value(staleExcerptsReportKey{}).(*StaleExcerptsReport)
	size := staleExcerptsBatch
	seams.runBeforeFirstBatch(&size)
	var owed int64
	after := staleExcerptsWalkStart
	for {
		started := time.Now()
		documents, through, marked, err := markStaleExcerptsBatch(ctx, steps, after, walkRows, size, seams)
		if ended := (*store.HoldEndedError)(nil); errors.As(err, &ended) && size > 1 {
			size /= 2
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("mark stale reference excerpts: %w", err)
		}
		owed += marked
		if report != nil && len(documents) > 0 {
			report.Batches++
			if elapsed := time.Since(started); elapsed > report.LongestBatch {
				report.LongestBatch = elapsed
			}
		}
		seams.runAfterBatch(documents)
		if through == "" {
			return owed, nil
		}
		after = through
	}
}

const staleExcerptsWalkRows = 10000

const staleExcerptsWalkKeys = `select id as key from artifacts where id > $1::uuid order by id`

var staleExcerptDocumentsQuery = `
	select a.id::text, a.issue_key
	from artifacts a
	cross join lateral (select 1 from refs r where r.from_kind = 'artifact' and r.from_id = a.id::text limit 1) mention
	where a.id > $1::uuid and a.id <= $3::uuid
	  and greatest(coalesce((select f.version from reference_excerpt_freshness f where f.artifact_id = a.id), 0),
	               coalesce((select o.version from reference_excerpt_owed o where o.artifact_id = a.id), 0))
	      < (select coalesce(max(v.number), 0) from artifact_versions v where v.artifact_id = a.id)
	  and not ` + DocumentRetired("a.id") + `
	order by a.id
	limit $2`

var markStaleDocumentStatement = `
	with document as (
		select (select coalesce(max(v.number), 0) from artifact_versions v where v.artifact_id = $1::text::uuid) as latest,
		       (select f.version from reference_excerpt_freshness f where f.artifact_id = $1::text::uuid) as freshness,
		       (select o.version from reference_excerpt_owed o where o.artifact_id = $1::text::uuid) as owed_version
	),
	stale as (
		select latest, coalesce(owed_version, 0) > coalesce(freshness, 0) as owed_whole from document
		where latest > greatest(coalesce(freshness, 0), coalesce(owed_version, 0))
		  and not ` + DocumentRetired("$1::text::uuid") + `
	),
	part as (
		select r.from_kind, r.from_id, r.to_kind, r.to_id from refs r
		where r.from_kind = 'artifact' and r.from_id = $1::text and r.excerpt_version < (select latest from stale)
		limit ` + strconv.Itoa(staleExcerptsPart) + `
	),
	owed as (
		update refs r set excerpt_version = null
		from part p
		where ` + isNamedReference + `
		returning 1
	),
	checked as (
		insert into reference_excerpt_freshness as f (artifact_id, version)
		select $1::text::uuid, latest from stale
		where not owed_whole
		  and not exists (select 1 from owed)
		  and not (select coalesce(bool_or(r.excerpt_version is null), false) from refs r where r.from_kind = 'artifact' and r.from_id = $1::text)
		` + raiseFreshness + `
	)
	select count(*) from owed`

// markStaleExcerptsBatch answers the documents that it marked, and the document after which the next batch
// starts, which is empty after the last. It starts after the same one where a document has more to mark.
func markStaleExcerptsBatch(ctx context.Context, steps Background, after string, walkRows, size int, seams staleExcerptsSeams) (documents []string, through string, owed int64, err error) {
	unfinished := false
	err = steps.InBackground(ctx, store.BackgroundStep{
		Name: "stale-excerpts",
		Opening: func(ctx context.Context, tx pgx.Tx, most int) (err error) {
			var more bool
			documents = nil
			if through, more, err = store.KeysetStep(ctx, tx, walkRows, staleExcerptsWalkKeys, after); err != nil {
				return fmt.Errorf("read the next documents of the walk for stale excerpts: %w", err)
			}
			if through == "" {
				return nil
			}
			listed, owners, err := listStaleExcerpts(ctx, tx, after, through, size)
			if err != nil {
				return err
			}
			taken, owners := store.OwnersOfFirst(owners, most)
			documents = listed[:taken]
			switch {
			case taken < len(listed) || taken == size:
				through = documents[taken-1]
			case !more:
				through = ""
			}
			return store.LockOwners(ctx, tx, owners...)
		},
		Work: func(ctx context.Context, tx pgx.Tx) error {
			if len(documents) == 0 {
				return nil
			}
			seams.runAfterOwnersLocked(tx, documents)
			return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				restore := b.QueueStatementTimeout(excerptWriteStatementTimeout)
				for _, document := range documents {
					b.Queue("owe the stale reference excerpts of "+document, markStaleDocumentStatement, document).QueryRow(func(row pgx.Row) error {
						var marked int64
						if err := row.Scan(&marked); err != nil {
							return err
						}
						owed += marked
						unfinished = unfinished || marked == staleExcerptsPart
						return nil
					})
				}
				restore()
				return nil
			})
		},
	})
	if unfinished {
		through = after
	}
	return documents, through, owed, err
}

func listStaleExcerpts(ctx context.Context, tx pgx.Tx, after, through string, size int) (documents []string, owners []store.Owner, err error) {
	rows, err := tx.Query(ctx, staleExcerptDocumentsQuery, after, size, through)
	if err != nil {
		return nil, nil, fmt.Errorf("list the documents whose excerpts are behind: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var document string
		var issueKey *string
		if err := rows.Scan(&document, &issueKey); err != nil {
			return nil, nil, fmt.Errorf("scan a document whose excerpts are behind: %w", err)
		}
		documents = append(documents, document)
		owners = append(owners, *store.OwnerOf(issueKey, &document))
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("list the documents whose excerpts are behind: %w", err)
	}
	return documents, owners, nil
}
