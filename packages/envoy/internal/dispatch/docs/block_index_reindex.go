package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// blockIndexMemo is what the loop that runs the block-index ticks (RunBlockIndexReconciliation)
// keeps across them: the owed documents its ticks found live ahead (liveAheadDocuments), and, by
// id, the latest version at which this build's own arms derived a document and left it with
// nothing more to derive (underivable). A document is in underivable only for a cause one of those
// arms reports: the documents arm indexed it with no block (indexOwedDocument's blockless), or the
// window arm wrote its windows as none (windowDocument's windowless). The roll-forward step passes
// such a document at that version (rederive), so a document whose loss no mark can mend is marked
// once per version and not on every wrap. A loss of another cause stands only where another
// process wrote it - a mention an earlier build's reconciliation recorded with no excerpt, a
// document an earlier build indexed as none again - so it is never remembered, and the next wrap
// marks it again.
type blockIndexMemo struct {
	liveAhead   liveAheadDocuments
	underivable map[string]int
}

func newBlockIndexMemo() *blockIndexMemo {
	return &blockIndexMemo{liveAhead: liveAheadDocuments{}, underivable: map[string]int{}}
}

// underived remembers that this build's own arm derived document artifactID at version and left it
// with nothing more to derive.
func (memo *blockIndexMemo) underived(artifactID string, version int) {
	memo.underivable[artifactID] = version
}

// passes reports whether the step passes found because an arm of this build derived it at its
// latest version already (underived), and forgets a document the step reads at another version or
// no longer owes anything, so the memo holds no more than one version of each document.
func (memo *blockIndexMemo) passes(found rederiveRow) bool {
	at, held := memo.underivable[found.id]
	if held && (!found.candidate || at != found.latest) {
		delete(memo.underivable, found.id)
		return false
	}
	return held
}

// rederiveWalkStart is where the step's walk of document_block_versions starts: the nil uuid, which
// no artifact has, since gen_random_uuid never makes it.
const rederiveWalkStart = "00000000-0000-0000-0000-000000000000"

// rederiveStatement reads the roll-forward step's columns over rows, a select of whole
// document_block_versions rows, with $2 this build's marking rule (refs.OwedMarkListed): each
// row's document, its latest version that holds document text (versions.IsDocument, 0 for none),
// and whether it is a candidate - its block index stands at that version, it carries no mark this
// build lists, and it is not retired (refs.DocumentRetired) - then, for a candidate alone, its
// three losses:
//
//   - no_block: no document_blocks row, and a latest version whose markdown is not blank, the
//     only row whose version text the statement reads for this;
//   - no_window: a document_blocks row with text, no window marker (windows_owed_at), and no
//     window row at all, read through embeddings_window_owner whether or not a vector was
//     computed: the window pass of a build that read the document as holding no block deleted
//     every window of it and settled its marker. A document whose windows leave out nested blocks
//     still holds window rows, so the test is of the document and not of each block;
//   - unexcerpted: the targets of the mention rows stamped at the latest version with no excerpt
//     (refs.MentionsUnexcerptedAt), where the document holds a block row, and only then the latest
//     version's text with the schema version it declares, which the step parses to place those
//     mentions (placed).
//
// Each lateral read is a keyed probe of one document, gated on the row being a candidate, so a row
// that is not costs its own probe of artifact_versions and artifact_retirements alone.
func rederiveStatement(rows string) string {
	return `
	select v.artifact_id::text, coalesce(latest.number, 0), c.candidate,
	       c.candidate and held.block is null and coalesce(btrim(body.text, E' \t\n\r\f') <> '', false),
	       texted.block is not null and windowed.present is null,
	       coalesce(unexcerpted.kinds, '{}'), coalesce(unexcerpted.ids, '{}'),
	       case when unexcerpted.kinds is not null then body.text end,
	       coalesce(body.declared, 0)
	from (` + rows + `) v
	left join lateral (
		select l.number from artifact_versions l
		where l.artifact_id = v.artifact_id and ` + versions.IsDocument("l") + `
		order by l.number desc limit 1
	) latest on true
	cross join lateral (
		select coalesce(v.version = latest.number, false)
		       and not (` + refs.OwedMarkListed("v", "$2::integer") + `)
		       and not ` + refs.DocumentRetired("v.artifact_id") + ` as candidate
	) c
	left join lateral (
		select 1 from document_blocks b where c.candidate and b.artifact_id = v.artifact_id limit 1
	) held (block) on true
	left join lateral (
		select 1 from document_blocks b
		where held.block is not null and v.windows_owed_at is null
		  and b.artifact_id = v.artifact_id and b.excerpt <> '' limit 1
	) texted (block) on true
	left join lateral (
		select 1 from embeddings e
		where texted.block is not null
		  and e.kind = '` + refs.DocumentWindowKind + `' and split_part(e.id, '#', 1) = v.artifact_id::text limit 1
	) windowed (present) on true
	left join lateral (
		select array_agg(u.to_kind order by u.to_kind, u.to_id), array_agg(u.to_id order by u.to_kind, u.to_id)
		from (` + refs.MentionsUnexcerptedAt("v.artifact_id", "latest.number") + `) u
		where held.block is not null
	) unexcerpted (kinds, ids) on true
	left join lateral (
		select ` + versions.TextOf("t") + ` as text, coalesce(` + versions.SchemaVersionOf("t") + `, 0) as declared
		from artifact_versions t
		where (c.candidate and held.block is null or unexcerpted.kinds is not null)
		  and t.artifact_id = v.artifact_id and t.number = latest.number
	) body on true
	order by v.artifact_id`
}

// rederiveRowColumns is the document_block_versions columns rederiveStatement reads of each row.
const rederiveRowColumns = `d.artifact_id, d.version, d.store_version, d.store_owed_at, d.store_owed_rule, d.windows_owed_at`

// rederiveScanStatement is the step's walk: at most $3 rows of document_block_versions past the
// document $1, in id order through the table's primary key, whatever they hold.
var rederiveScanStatement = rederiveStatement(`
		select ` + rederiveRowColumns + ` from document_block_versions d
		where d.artifact_id > $1::uuid
		order by d.artifact_id
		limit $3`)

// rederiveReadStatement is the step's read of the one document $1 again, under its owner's lock.
var rederiveReadStatement = rederiveStatement(`
		select ` + rederiveRowColumns + ` from document_block_versions d
		where d.artifact_id = $1::uuid`)

// oweWindowsAgainStatement owes document $1 its windows (windows_owed_at), for the window arm to
// write (refs.DocumentsOwedWindows); a marker that stands keeps its time.
const oweWindowsAgainStatement = `
	update document_block_versions set windows_owed_at = now()
	where artifact_id = $1::uuid and windows_owed_at is null`

// rederiveRow is one row rederiveStatement reads.
type rederiveRow struct {
	id                string
	latest            int
	candidate         bool
	noBlock, noWindow bool
	unexcerpted       []refs.Target
	text              string
	declared          int
}

func collectRederiveRows(rows pgx.Rows, err error) ([]rederiveRow, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (rederiveRow, error) {
		var found rederiveRow
		var kinds, ids []string
		var text *string
		if err := row.Scan(&found.id, &found.latest, &found.candidate, &found.noBlock, &found.noWindow,
			&kinds, &ids, &text, &found.declared); err != nil {
			return rederiveRow{}, err
		}
		for index := range kinds {
			found.unexcerpted = append(found.unexcerpted, refs.Target{Kind: kinds[index], ID: ids[index]})
		}
		if text != nil {
			found.text = *text
		}
		return found, nil
	})
}

// rederiveLoss is what a candidate's derived rows lack against its latest version, each mended by
// a mark an arm of this build drains: noBlock and placed by a block index (oweDocumentIndex),
// whose excerpts are recorded once the document's mention rows are owed (refs.ClearExcerpts), and
// noWindow by its windows (oweWindowsAgainStatement).
type rederiveLoss struct {
	noBlock, noWindow bool
	placed            []refs.Target
}

func (loss rederiveLoss) owesIndex() bool { return loss.noBlock || len(loss.placed) > 0 }

func (loss rederiveLoss) any() bool { return loss.owesIndex() || loss.noWindow }

// standsIn reports whether the loss still stands in again, the row read again under the owner's
// lock, for a document read at version latest: still a candidate at that version, with the same
// block and window losses, and, where the loss holds placed mentions, one of them still stamped at
// that version with no excerpt. The version's text has not moved, so where each mention lies has
// not either.
func (loss rederiveLoss) standsIn(latest int, again rederiveRow) bool {
	return again.candidate && again.latest == latest && again.noBlock == loss.noBlock && again.noWindow == loss.noWindow &&
		(len(loss.placed) == 0 || slices.ContainsFunc(loss.placed, func(target refs.Target) bool {
			return slices.Contains(again.unexcerpted, target)
		}))
}

// rederiveSeams is a test's hold on the roll-forward step of the ticks run with a context carrying
// it, so tests running beside each other each hold their own; production carries none. beforeLock,
// where set, runs with each document the step's walk found owing a mark, before the transaction
// that marks it takes the owner's lock; marked, where set, runs once that mark has committed.
type rederiveSeams struct {
	beforeLock func(artifactID string)
	marked     func(artifactID string)
}

// rederiveSeamsKey is the context key rederiveSeams travel under.
type rederiveSeamsKey struct{}

// rederive is the roll-forward step of one tick (ReconcileBlockIndex). A build that reads a
// document holding a list as outside its schema - the release before the lists, during a roll or
// after a rollback - indexes it as holding no block and records its mentions with no excerpt, and
// its window pass deletes every window of it; once this build serves again, nothing owes those
// rows to any arm, and the revision fence refuses a direct index of a version the row already
// stands at with no mark (refs.RevisionFenceStatement). So the step reads the next
// reindexScanBatch rows of document_block_versions past after, whatever they hold, and marks each
// candidate whose derived rows lack what its latest version holds, read from the rows themselves
// and never from which build wrote them (rederiveStatement): a document with no block row, and one
// with block rows and a mention stamped at its latest version with no excerpt inside one of the
// blocks that version parses to (placed), have their mention rows owed again (refs.ClearExcerpts:
// a record at the same version writes only an owed row) and are owed a block index
// (oweDocumentIndex), which the documents arm writes whole, excerpts included; one with block rows
// holding text and no window row is owed its windows, which the window arm writes. A document the
// memo holds at its latest version is passed (blockIndexMemo).
//
// The step reads no event, cursor or horizon, and sets its marks at this build's marking rule:
// its set is rebuilt from the rows on every wrap, so a mark a build of the same rule clears before
// this build's arm drains it is found again on the next wrap, and the rule need not move (the
// marking-rule guard, TestTheMarkingRuleNamesTheStatementsItMarksWith, names its statements apart).
//
// It moves tick.Cursor.Rederive past every row it read, those it marked, passed or found nothing
// in included, and back to the start once it read fewer than a full slice: one wrap is one pass
// over the store, and a document is marked within one wrap of its loss. It counts its marks in
// tick.Rederived. A document it cannot place or mark for a reason of its own is logged and passed,
// so one never holds back the rest of the slice.
func (s *Service) rederive(ctx context.Context, after string, memo *blockIndexMemo, tick *BlockIndexTick) error {
	tick.Cursor.Rederive = after
	start := after
	if start == "" {
		start = rederiveWalkStart
	}
	found, err := collectRederiveRows(s.store.Pool.Query(ctx, rederiveScanStatement, start, s.markingRule, reindexScanBatch))
	if err != nil {
		return fmt.Errorf("read the documents the roll forward walks: %w", err)
	}
	seams, _ := ctx.Value(rederiveSeamsKey{}).(rederiveSeams)
	for _, row := range found {
		if memo.passes(row) || !row.candidate {
			continue
		}
		placed, err := s.placedUnexcerpted(ctx, row)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			s.log().Error("dispatch: block index could not place the mentions of a document an earlier build recorded with no excerpt",
				"artifact", row.id, "version", row.latest, "error", err)
		}
		loss := rederiveLoss{noBlock: row.noBlock, noWindow: row.noWindow, placed: placed}
		if !loss.any() {
			continue
		}
		if seams.beforeLock != nil {
			seams.beforeLock(row.id)
		}
		marked, err := s.markRederived(ctx, row, loss)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil:
			s.log().Error("dispatch: block index could not mark a document an earlier build wrote without its lists",
				"artifact", row.id, "error", err)
		case marked:
			tick.Rederived++
			if seams.marked != nil {
				seams.marked(row.id)
			}
		}
	}
	tick.Cursor.Rederive = ""
	if len(found) == reindexScanBatch {
		tick.Cursor.Rederive = found[len(found)-1].id
	}
	return nil
}

// placedUnexcerpted is, of found's mention rows stamped at its latest version with no excerpt
// (unexcerpted), each whose mention lies inside a block of that version, cut as the reconciliation
// cuts a version's excerpts (versionExcerpts) from the latest version's text parsed and rendered.
// No column records the block of a mention stored with no excerpt, and a mention outside every
// block rightly has none, so only these are a loss. A version this build cannot read, or that
// declares a schema version it does not read, places none.
func (s *Service) placedUnexcerpted(ctx context.Context, found rederiveRow) ([]refs.Target, error) {
	if len(found.unexcerpted) == 0 || pmdoc.AdmitDeclared(found.declared) != nil {
		return nil, nil
	}
	tree, err := pmdoc.ParseRendering(found.text)
	if err != nil {
		return nil, nil
	}
	markdown, offsets, err := documentMarkdownWithOffsets(tree)
	if err != nil {
		return nil, nil
	}
	cut, err := s.versionExcerpts(ctx, found.id, found.latest, markdown, offsetBlocks(offsets))
	if err != nil {
		return nil, err
	}
	var placed []refs.Target
	for _, target := range found.unexcerpted {
		if _, inside := cut[target]; inside {
			placed = append(placed, target)
		}
	}
	return placed, nil
}

// markRederived writes the marks loss owes found's document, in one transaction under the
// document owner's lock (lockArtifactOwner), which every version write, the block-index pass, the
// excerpt reconciliation, refs.MarkStaleExcerpts and RetireDocument take, and which
// refs.ClearExcerpts' order of row locks assumes. Under it the document's retirement, its latest
// version and its loss are read again (rederiveReadStatement), and it writes nothing where any of
// them moved since the walk read them: a document retired since keeps its excerpts, and one a
// writer indexed since is the next wrap's to judge. It answers whether it wrote the marks.
func (s *Service) markRederived(ctx context.Context, found rederiveRow, loss rederiveLoss) (bool, error) {
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	owner, _, err := lockArtifactOwner(ctx, tx, found.id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, err
	case owner.Retired:
		return false, nil
	}
	again, err := collectRederiveRows(tx.Query(ctx, rederiveReadStatement, found.id, s.markingRule))
	if err != nil {
		return false, fmt.Errorf("read %s again under its owner's lock: %w", found.id, err)
	}
	if len(again) != 1 || !loss.standsIn(found.latest, again[0]) {
		return false, nil
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		if loss.owesIndex() {
			refs.ClearExcerpts(b, found.id)
			b.Queue(fmt.Sprintf("owe document %s a block index again", found.id), oweDocumentIndexStatement, found.id, s.markingRule)
		}
		if loss.noWindow {
			b.Queue(fmt.Sprintf("owe document %s its windows again", found.id), oweWindowsAgainStatement, found.id)
		}
		return nil
	}); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}
