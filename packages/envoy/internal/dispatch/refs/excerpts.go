package refs

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func MentionExcerpts(markdown string, blocks []model.ArtifactBlock, located []text.Located, origins text.Origins) map[Target]model.GraphExcerpt {
	starts := make([]int, len(located))
	for i, mention := range located {
		starts[i] = mention.Offset
	}
	holders := innermostBlocks(blocks, starts)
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

func RecordExcerpts(ctx context.Context, q BatchQueryer, fromID string, version int, excerpts map[Target]model.GraphExcerpt) ([]Target, error) {
	kinds, ids, blockIDs, texts := ExcerptColumns(excerpts)
	batch := &pgx.Batch{}
	restore := store.QueueStatementTimeout(batch, excerptWriteStatementTimeout)
	var moved []Target
	batch.Queue(recordExcerptsStatement, fromID, version, kinds, ids, blockIDs, texts).Query(func(rows pgx.Rows) error {
		var err error
		moved, err = scanTargets(rows, nil)
		return err
	})
	restore()
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		return nil, fmt.Errorf("record reference excerpts of %s: %w", fromID, err)
	}
	return moved, nil
}

const excerptWriteStatementTimeout = 150 * time.Second

func QueueRecordExcerpts(b *store.WriteBatch, fromID string, version int, excerpts map[Target]model.GraphExcerpt) {
	kinds, ids, blockIDs, texts := ExcerptColumns(excerpts)
	b.Queue("record reference excerpts of "+fromID, queueRecordExcerptsStatement, fromID, version, kinds, ids, blockIDs, texts)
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

const recordRuleWrites = `
	cut as (
		select r.to_kind, r.to_id, e.block_id, e.text,
		       case when r.excerpt_version is not null then r.excerpt_text end as served_text,
		       case when r.excerpt_version is not null and r.excerpt_text is not null then coalesce(r.excerpt_block_id, '') end as served_block
		from refs r left join e on e.kind = r.to_kind and e.id = r.to_id
		where r.from_kind = 'artifact' and r.from_id = $1::text and (select recorded from document)
	),
	written as (
		update refs r
		set excerpt_version = $2, excerpt_block_id = c.block_id, excerpt_text = c.text
		from cut c
		where r.from_kind = 'artifact' and r.from_id = $1::text and r.to_kind = c.to_kind and r.to_id = c.to_id
		  and (r.excerpt_version is null
		       or (r.excerpt_version < $2 and (select unchecked from document)
		           and (r.excerpt_block_id, r.excerpt_text) is distinct from (c.block_id, c.text)))
		returning r.to_kind, r.to_id, c.served_block, c.served_text, r.excerpt_text as text_after,
		          case when r.excerpt_text is not null then coalesce(r.excerpt_block_id, '') end as block_after
	),
	checked as (
		insert into reference_excerpt_freshness as f (artifact_id, version)
		select $1::text::uuid, $2 from document where recorded and unchecked
		` + raiseFreshness + `
	),
	settled as (
		delete from reference_excerpt_owed o
		where o.artifact_id = $1::text::uuid and o.version <= $2 and (select recorded from document)
	)
	select w.to_kind, w.to_id from written w
	where (w.served_block, w.served_text) is distinct from (w.block_after, w.text_after)
	order by w.to_kind, w.to_id`

const recordExcerptsStatement = `
	` + unnestedExcerpts + `,
	document as (
		select (select coalesce(max(v.number), 0) from artifact_versions v where v.artifact_id = $1::text::uuid) <= $2 as recorded,
		       ` + freshnessBelowVersion + ` as unchecked
	),` + recordRuleWrites

const queueRecordExcerptsStatement = `
	` + unnestedExcerpts + `,
	document as (
		select true as recorded,
		       ` + freshnessBelowVersion + ` as unchecked
	),` + recordRuleWrites

func ExcerptsMoved(ctx context.Context, q store.Queryer, fromID string, version int, held []Target, excerpts map[Target]model.GraphExcerpt) ([]Target, error) {
	type storedExcerpt struct {
		version     *int
		block, text *string
	}
	rows, err := q.Query(ctx, excerptsMovedQuery, fromID, version)
	if err != nil {
		return nil, fmt.Errorf("read the reference excerpts of %s: %w", fromID, err)
	}
	defer rows.Close()
	stored := make(map[Target]storedExcerpt)
	unchecked, owedWhole := false, false
	for rows.Next() {
		var target Target
		var row storedExcerpt
		if err := rows.Scan(&target.Kind, &target.ID, &row.version, &row.block, &row.text, &unchecked, &owedWhole); err != nil {
			return nil, fmt.Errorf("scan a reference excerpt of %s: %w", fromID, err)
		}
		stored[target] = row
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the reference excerpts of %s: %w", fromID, err)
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
	return moved, nil
}

var excerptsMovedQuery = `
	select r.to_kind, r.to_id, r.excerpt_version, r.excerpt_block_id, r.excerpt_text,
	       ` + freshnessBelowVersion + `,
	       ` + documentOwedWhole("$1::text::uuid") + `
	from refs r
	where r.from_kind = 'artifact' and r.from_id = $1::text`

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
	return readStoredExcerpts(ctx, q, storedExcerptsStatement(), toKind, toID, VisibilityArg(who), documents)
}

func readStoredExcerpts(ctx context.Context, q store.Queryer, statement string, args ...any) (map[string]model.GraphExcerpt, error) {
	excerpts := make(map[string]model.GraphExcerpt)
	rows, err := q.Query(ctx, statement, args...)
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
	return storedExcerptsSelect(storedExcerptBlockVisible())
}

func pageStoredExcerptsStatement(viewer func() string) string {
	return storedExcerptsSelect(`(coalesce(r.excerpt_block_id, '') = '' or (` + storedExcerptBlockVisible() + ` and ` +
		writtenBlockReadable("a.id", "r.excerpt_block_id", "$3", viewer) + `))`)
}

func storedExcerptBlockVisible() string {
	return VisibleKind("block", `a.ref_key || '#' || r.excerpt_block_id`, "$3")
}

func storedExcerptsSelect(block string) string {
	return `
		select r.from_id, coalesce(r.excerpt_block_id, ''), r.excerpt_text from refs r
		join artifacts a on a.id = r.from_id::uuid
		where r.to_kind = (select $1::text) and r.to_id = (select $2::text) and r.from_kind = 'artifact'
		  and r.from_id = any($4)
		  and r.excerpt_text is not null and r.excerpt_version is not null
		  and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
		  and ` + citingDocumentNotOwedWhole + `
		  and ` + VisibleKind("artifact", "a.ref_key", "$3") + `
		  and ` + block + `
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

// SetPageMentionExcerpts is SetDocumentMentionExcerpts for edges of a page of listing's list
// (ReferencedByRows): each document's mention takes the excerpt stored on it only where who may
// see the block node at the address the document's ref_key and the excerpt's block id spell, as
// StoredExcerptsOf holds it, and who and the reader (listing.Viewer) may read the block the excerpt
// was cut from (writtenBlockReadable): the document's own document_blocks row of that block id -
// that row's own reservation and the document's rule - never by the address its node id spells,
// which moves keep and other documents reuse. A block no row of the document holds now keeps its
// node's reservation beside the document's rule.
func SetPageMentionExcerpts(ctx context.Context, q store.Queryer, who model.Actor, listing ReferencedByQuery, edges []Edge) error {
	documents := mentioningDocuments(edges)
	if len(documents) == 0 {
		return nil
	}
	args := []any{"issue", listing.Issue, VisibilityArg(who), documents}
	viewer, err := readerArgument(binder(&args), who)
	if err != nil {
		return err
	}
	statement := pageStoredExcerptsStatement(viewer)
	stored, err := readStoredExcerpts(ctx, q, statement, args...)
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
	b.Queue("owe the reference excerpts of "+fromID, `
		with owed as (
			insert into reference_excerpt_owed as o (artifact_id, version) values ($1::text::uuid, $2)
			on conflict (artifact_id) do update set version = excluded.version where o.version < excluded.version
		)
		select pg_notify('dispatch_excerpts_owed', '')
		where `+documentHoldsMention("$1")+`
	`, fromID, version)
}

func ClearExcerpts(b *store.WriteBatch, fromID string) {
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
}

const staleExcerptsBatch = 100

const staleExcerptsWalkStart = "00000000-0000-0000-0000-000000000000"

type staleExcerptsSeams struct {
	batch   int
	locked  func(tx pgx.Tx, documents []string)
	between func(documents []string)
}

type staleExcerptsSeamsKey struct{}

type StaleExcerptsReport struct {
	Batches      int
	LongestBatch time.Duration
}

type staleExcerptsReportKey struct{}

func WithStaleExcerptsReport(ctx context.Context, report *StaleExcerptsReport) context.Context {
	return context.WithValue(ctx, staleExcerptsReportKey{}, report)
}

func withStaleExcerptsSeams(ctx context.Context, seams staleExcerptsSeams) context.Context {
	return context.WithValue(ctx, staleExcerptsSeamsKey{}, seams)
}

func MarkStaleExcerpts(ctx context.Context, pool Pool) (int64, error) {
	seams, _ := ctx.Value(staleExcerptsSeamsKey{}).(staleExcerptsSeams)
	report, _ := ctx.Value(staleExcerptsReportKey{}).(*StaleExcerptsReport)
	size := staleExcerptsBatch
	if seams.batch > 0 {
		size = seams.batch
	}
	var owed int64
	after := staleExcerptsWalkStart
	for {
		started := time.Now()
		documents, marked, err := markStaleExcerptsBatch(ctx, pool, after, size, seams.locked)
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
		if len(documents) > 0 && seams.between != nil {
			seams.between(documents)
		}
		if len(documents) < size {
			return owed, nil
		}
		after = documents[len(documents)-1]
	}
}

var staleExcerptDocumentsQuery = `
	select a.id::text, a.issue_key
	from artifacts a
	cross join lateral (select 1 from refs r where r.from_kind = 'artifact' and r.from_id = a.id::text limit 1) mention
	where a.id > $1::uuid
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
	owed as (
		update refs r set excerpt_version = null
		where r.from_kind = 'artifact' and r.from_id = $1::text and r.excerpt_version < (select latest from stale)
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

func markStaleExcerptsBatch(ctx context.Context, pool Pool, after string, size int, locked func(pgx.Tx, []string)) ([]string, int64, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, staleExcerptDocumentsQuery, after, size)
	if err != nil {
		return nil, 0, fmt.Errorf("list the documents whose excerpts are behind: %w", err)
	}
	var documents []string
	var owners []store.Owner
	for rows.Next() {
		var document string
		var issueKey *string
		if err := rows.Scan(&document, &issueKey); err != nil {
			rows.Close()
			return nil, 0, fmt.Errorf("scan a document whose excerpts are behind: %w", err)
		}
		documents = append(documents, document)
		owners = append(owners, *store.OwnerOf(issueKey, &document))
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("list the documents whose excerpts are behind: %w", err)
	}
	if len(documents) == 0 {
		return nil, 0, nil
	}
	if err := store.LockOwners(ctx, tx, owners...); err != nil {
		return nil, 0, err
	}
	if locked != nil {
		locked(tx, documents)
	}
	var owed int64
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		restore := b.QueueStatementTimeout(excerptWriteStatementTimeout)
		for _, document := range documents {
			b.Queue("owe the stale reference excerpts of "+document, markStaleDocumentStatement, document).QueryRow(func(row pgx.Row) error {
				var marked int64
				if err := row.Scan(&marked); err != nil {
					return err
				}
				owed += marked
				return nil
			})
		}
		restore()
		return nil
	}); err != nil {
		return nil, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	return documents, owed, nil
}

func heldByAReadableBlock(alias, seen string, reader func() string) string {
	onTarget := func(table string) string {
		return table + `.to_kind = ` + alias + `.to_kind and ` + table + `.to_id = ` + alias + `.to_id`
	}
	readableHolder := `exists (select 1 from block_refs readable_holder where ` + onTarget("readable_holder") +
		` and readable_holder.artifact_id::text = ` + alias + `.from_id and ` +
		writtenBlockReadable("readable_holder.artifact_id", "readable_holder.block_id", seen, reader) + `)`
	shownByItsExcerpt := `exists (select 1 from refs excerpt_ref where excerpt_ref.from_kind = 'artifact'
		and excerpt_ref.from_id = ` + alias + `.from_id and ` + onTarget("excerpt_ref") + ` and case
		when excerpt_ref.excerpt_block_id is null then false
		when exists (select 1 from block_refs excerpt_holder where excerpt_holder.artifact_id = excerpt_ref.from_id::uuid
			and excerpt_holder.block_id = excerpt_ref.excerpt_block_id and ` + onTarget("excerpt_holder") + `) then false
		when not ` + writtenBlockReadable("excerpt_ref.from_id::uuid", "excerpt_ref.excerpt_block_id", seen, reader) + ` then false
		else not ` + readableHolder + ` end)`
	holds := blockHolds(alias, "artifact", "block_refs", "artifact_id")
	return mentionHeld(alias, `(`+holds+` and not `+shownByItsExcerpt+`)`)
}
