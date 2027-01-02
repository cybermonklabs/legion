package docs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type versionWrite struct {
	named            bool
	summary          *string
	authors          []model.Actor
	capture          *authorCapture
	docUpdateVersion *int64
	settled          *askBlockSources
	closedIssue      bool
	settlement       bool
	places           settledPlaces
	removals         func(tree *pmdoc.Node) error
	index            indexPart
	keptEditor       *model.Actor
	staged           *stagedVersion
	before           versions.TextBefore
}

type storedVersionText struct {
	markdown string
	before   versions.TextBefore
	sha256   []byte
}

func (v latestVersionRow) before(ctx context.Context, artifactID string) versions.TextBefore {
	before := versions.TextBefore{ArtifactID: artifactID, Number: v.Number, Text: v.markdown}
	if !v.otherText {
		return before
	}
	write := joinedLiveWrite(ctx, artifactID)
	if write == nil || v.textSum == nil || !bytes.Equal(write.copied.text.sha256, v.textSum) {
		return versions.TextBefore{}
	}
	before.Text = write.copied.text.markdown
	return before
}

func (s *Service) SnapshotVersion(ctx context.Context, artifactID string, actor model.Actor) (VersionResult, error) {
	return s.snapshotVersion(ctx, artifactID, actor, false)
}

func (s *Service) SettleVersion(ctx context.Context, artifactID string, actor model.Actor) (VersionResult, error) {
	return s.snapshotVersion(ctx, artifactID, actor, true)
}

func (s *Service) snapshotVersion(ctx context.Context, artifactID string, actor model.Actor, settles bool) (VersionResult, error) {
	ctx = commentMarkOperation(ctx)
	tx, joined := txFromContext(ctx)
	if !joined {
		return VersionResult{}, errUnjoined
	}
	rendered, capture, err := s.captureLiveTextAndAuthors(ctx, artifactID, nil)
	if err != nil {
		return VersionResult{}, err
	}
	latest, err := latestVersionBeside(ctx, tx, artifactID, rendered.markdown)
	if err != nil {
		return VersionResult{}, err
	}
	unwritten := func() (VersionResult, error) {
		if err := refreshUnstoredAnchors(ctx, artifactID, rendered.tree); err != nil {
			return VersionResult{}, err
		}
		return VersionResult{Version: latest.Version}, nil
	}
	if latest.holds(rendered.markdown) {
		return unwritten()
	}
	if !pmdoc.OtherRenderer(latest.rendererVersion) {
		changed, err := contentChangedSinceVersion(ctx, tx, artifactID, latest.docUpdateVersion)
		if err != nil {
			return VersionResult{}, err
		}
		if !changed {
			if latest.otherText {
				if latest, err = newestVersionRow(ctx, tx, artifactID); err != nil {
					return VersionResult{}, err
				}
			}
			if readsAs(latest.markdown, latest.schemaVersion, rendered.markdown) {
				return unwritten()
			}
		}
	}
	mergeAuthor(capture.authors, actor)
	owner, open, err := lockArtifactOwner(ctx, tx, artifactID)
	if err != nil {
		return VersionResult{}, err
	}
	if err := s.retiredWriteRefusal(ctx, tx, artifactID, owner); err != nil {
		return VersionResult{}, err
	}
	if !open && !isOwnerVerified(ctx) {
		return VersionResult{}, ErrIssueClosed
	}
	closedIssue := settles && !open
	result, err := s.writeVersionTx(ctx, tx, artifactID, rendered, actor, &versionWrite{
		authors:          actorSlice(capture.authors),
		capture:          &capture,
		docUpdateVersion: rendered.head,
		closedIssue:      closedIssue,
		settlement:       settles,
		before:           latest.before(ctx, artifactID),
		index:            indexUnlessMuchChanged,
		removals: func(tree *pmdoc.Node) error {
			return holdRoomRemovals(ctx, tx, artifactID, roomReadTree(ctx, artifactID, tree), capture.roomAuthors())
		},
	})
	if err != nil {
		return VersionResult{}, err
	}
	if err := s.settledEditNotice(ctx, tx, artifactID, closedIssue, result.version.Number, actorSlice(capture.authors), capture.latest); err != nil {
		return VersionResult{}, err
	}
	return VersionResult{Version: result.version, Wrote: true, Changes: result.changes, Blocks: result.blocks}, nil
}

type versionReading struct {
	versions.Stored
	digest string
	tried  bool
	parsed bool
}

func (r *versionReading) readsAs(markdown string) bool {
	r.tried = true
	if r.Admit() != nil {
		return false
	}
	again, parsed, rendered := renderAgain(r.Text)
	r.parsed = parsed
	return rendered && pmdoc.SameRendering(again, markdown)
}

func (r *versionReading) holds(rendering string) bool {
	return r.Text == rendering || pmdoc.OtherRenderer(r.RendererVersion) && pmdoc.MayHold(r.RendererVersion, r.Text, rendering) && r.readsAs(rendering)
}

func (r *versionReading) holdsUnder(schema pmdoc.Schema, rendering string) bool {
	return r.holds(rendering) ||
		!pmdoc.OtherRenderer(r.RendererVersion) && r.digest != schema.Digest() && r.readsAs(rendering)
}

func (r *versionReading) parses() bool {
	if !r.tried {
		_, err := r.Tree()
		r.tried, r.parsed = true, err == nil
	}
	return r.parsed
}

func (s *Service) NamedVersion(ctx context.Context, artifactID, summary string, actor model.Actor) (VersionResult, error) {
	tx, joined := txFromContext(ctx)
	if !joined {
		return VersionResult{}, errUnjoined
	}
	owner, open, err := lockArtifactOwner(ctx, tx, artifactID)
	if err != nil {
		return VersionResult{}, err
	}
	if err := s.retiredWriteRefusal(ctx, tx, artifactID, owner); err != nil {
		return VersionResult{}, err
	}
	if !open {
		return VersionResult{}, ErrIssueClosed
	}
	rendered, capture, err := s.captureLiveTextAndAuthors(ctx, artifactID, &actor)
	if err != nil {
		return VersionResult{}, err
	}
	result, err := s.writeVersionTx(ctx, tx, artifactID, rendered, actor, &versionWrite{
		named:            true,
		summary:          new(summary),
		authors:          actorSlice(capture.authors),
		capture:          &capture,
		docUpdateVersion: rendered.head,
		index:            indexUnlessMuchChanged,
		removals: func(tree *pmdoc.Node) error {
			return holdRoomRemovals(ctx, tx, artifactID, roomReadTree(ctx, artifactID, tree), capture.roomAuthors())
		},
	})
	if err != nil {
		return VersionResult{}, err
	}
	if err := s.recordEditNotice(ctx, tx, artifactID, result.version.Number, actorSlice(capture.authors), capture.latest); err != nil {
		return VersionResult{}, err
	}
	return VersionResult{Version: result.version, Wrote: true, Changes: result.changes, Blocks: result.blocks}, nil
}

type versionWriteResult struct {
	version    model.Version
	changes    model.ReferenceChanges
	blocks     graphstore.Uncaused
	leftBlocks bool // to the block-index pass
}

type stagedVersion struct {
	rendered renderedTree
	stamp    RenderStamp
	since    int
}

func (s *Service) writeVersionTx(ctx context.Context, tx pgx.Tx, artifactID string, rendered renderedTree, actor model.Actor, spec *versionWrite) (versionWriteResult, error) {
	staged := spec.staged
	if staged == nil {
		made, err := s.stageVersion(ctx, artifactID, rendered, spec.removals)
		if err != nil {
			return versionWriteResult{}, err
		}
		staged = &made
	}
	rendered = staged.rendered
	markdown, tree := rendered.markdown, rendered.tree
	runs, err := prepareVersionTaskRuns(ctx, tx, artifactID, planTaskIDs(tree))
	if err != nil {
		return versionWriteResult{}, err
	}
	part := spec.index
	if part == indexUnlessMuchChanged {
		// The insert of a version owes the index too, so what the document owed is read before it.
		ofEdit, err := s.indexPartOfEdit(ctx, tx, artifactID, rendered.offsets)
		if err != nil {
			return versionWriteResult{}, err
		}
		part = ofEdit
	}

	version, err := queueVersionInsert(ctx, tx, artifactID, storedVersionText{markdown: markdown, before: spec.before}, spec.authors, spec.named, spec.summary, spec.docUpdateVersion, staged.stamp, staged.since, runs, rendered.layout)
	if err != nil {
		return versionWriteResult{}, err
	}
	if err := RecordTaskProgress(ctx, tx, artifactID, tree); err != nil {
		return versionWriteResult{}, err
	}
	index, err := s.indexDocument(ctx, tx, artifactID, version.Number, version.CreatedAt, markdown, rendered, spec.settled, part)
	if err != nil {
		return versionWriteResult{}, err
	}
	if !spec.closedIssue {
		if err := moveApprovalAsk(ctx, tx, s.events, artifactID, version, versions.Stored{Text: markdown}, tree, actor, spec.keptEditor, spec.settlement); err != nil {
			return versionWriteResult{}, err
		}
		if err := s.carryApproval(ctx, tx, artifactID, version, rendered, eventSink(ctx)); err != nil {
			return versionWriteResult{}, err
		}
	}
	if live := joinedLiveWrite(ctx, artifactID); live == nil || live.anchorsTree != tree {
		refreshing := anchorRefreshing{}
		if spec.settlement {
			refreshing.settled = &spec.places
		}
		if err := s.refreshAnchorsOf(ctx, tx, artifactID, tree, actor, refreshing); err != nil {
			return versionWriteResult{}, err
		}
	}
	if spec.capture != nil {
		if ledger := ledgerFrom(ctx); ledger != nil && ledger.tx == tx {
			ledger.recordVersion(artifactID, version, *spec.capture)
		}
	}
	return versionWriteResult{version: version, changes: index.changes, blocks: index.stated, leftBlocks: index.left}, nil
}

func (s *Service) stageVersion(ctx context.Context, artifactID string, rendered renderedTree, removals func(tree *pmdoc.Node) error) (stagedVersion, error) {
	return underDocumentSchema(ctx, artifactID, func() (stagedVersion, error) {
		made := rendered
		if made.schema != pmdoc.ServedSchema() {
			var err error
			if made, err = rendered.again(); err != nil {
				return stagedVersion{}, err
			}
			made.head = rendered.head
		}
		if removals != nil {
			if err := removals(made.tree); err != nil {
				return stagedVersion{}, err
			}
		}
		return s.stampedVersion(artifactID, made), nil
	})
}

func (s *Service) stampedVersion(artifactID string, rendered renderedTree) stagedVersion {
	stamp := renderStampOf(s.logger, artifactID, rendered, rendered.schema)
	stamp.otherTree = rendered.otherTree
	return stagedVersion{rendered: rendered, stamp: stamp, since: pmdoc.DocumentSince(rendered.tree)}
}

func prepareVersionTaskRuns(ctx context.Context, tx pgx.Tx, artifactID string, ids []string) (versionTaskRuns, error) {
	if len(ids) == 0 {
		return versionTaskRuns{starts: map[string]int{}}, nil
	}
	var runs versionTaskRuns
	var pending *map[string]int
	if ledger := queueFor(ctx, tx); ledger != nil {
		if number, numbered := ledger.numbers[artifactID]; numbered {
			runs.number = number + 1
			if previous, queued := ledger.latest[artifactID]; queued && previous.Number == number {
				pending = &previous.taskRunStarts
			}
		}
	}
	if runs.number == 0 {
		previous, _, err := latestStoredVersion(ctx, tx, artifactID)
		if err != nil {
			return versionTaskRuns{}, err
		}
		runs.number = previous + 1
	}
	starts, err := versions.TaskRunStartsForWrite(ctx, tx, artifactID, runs.number, ids, pending)
	if err != nil {
		return versionTaskRuns{}, fmt.Errorf("read task run starts for document %s version %d: %w", artifactID, runs.number, err)
	}
	runs.starts = starts
	return runs, nil
}

const (
	insertReadingStatement = `
	insert into document_version_totals (artifact_id, doc_update_version, text_sha256, schema_digest, renderer_version, elements, nodes, cells, history_generation)
	values ($1, $2, $3, $4, $5, $6, $7, $8, `
	replaceReadingStatement = `)
	on conflict (artifact_id) do update set doc_update_version = excluded.doc_update_version, history_generation = excluded.history_generation,
		text_sha256 = excluded.text_sha256, schema_digest = excluded.schema_digest, renderer_version = excluded.renderer_version,
		elements = excluded.elements, nodes = excluded.nodes, cells = excluded.cells`
	storeReadingStatement     = insertReadingStatement + historyGenerationSQL + replaceReadingStatement
	storeLateReadingStatement = insertReadingStatement + `$9` + replaceReadingStatement + `
	where (document_version_totals.history_generation, document_version_totals.doc_update_version) < (excluded.history_generation, excluded.doc_update_version)`
)

const readingStandsStatement = `
	select exists (select from document_version_totals
		where artifact_id = $1 and (history_generation, doc_update_version) >= ($2, $3))`

const moveReadingStatement = `
	update document_version_totals set doc_update_version = $2
	where artifact_id = $1 and doc_update_version = $2 - 1`

func queueVersionInsert(ctx context.Context, tx pgx.Tx, artifactID string, text storedVersionText, authors []model.Actor, named bool, summary *string, docUpdateVersion *int64, stamp RenderStamp, schemaVersion int, runs versionTaskRuns, layout *pmdoc.Layout) (model.Version, error) {
	number, createdAt, err := versionSlot(ctx, tx, artifactID)
	if err != nil {
		return model.Version{}, err
	}
	var cursor int64
	if docUpdateVersion != nil {
		cursor = *docUpdateVersion
	} else {
		stored, err := transactionHistoryHead(ctx, tx, artifactID)
		if err != nil {
			return model.Version{}, err
		}
		cursor = stored.head
	}
	if runs.number != 0 && runs.number != number {
		return model.Version{}, fmt.Errorf("queue document %s version %d: task runs were prepared for version %d", artifactID, number, runs.number)
	}
	ledger := queueFor(ctx, tx)
	reading, known := layout.ReadingRecord(text.markdown)
	text.sha256 = reading.TextSHA256
	version, insert, err := versionInsert(artifactID, text, authors, number, createdAt, named, summary, cursor, stamp, schemaVersion, runs.starts)
	if err != nil {
		return model.Version{}, err
	}
	if err := write(ctx, tx, func(b *store.WriteBatch) error {
		if err := insert(b); err != nil || !known {
			return err
		}
		b.Queue("store the reading of a document version", storeReadingStatement, artifactID, cursor, reading.TextSHA256,
			reading.SchemaDigest, reading.RendererVersion, reading.Elements, reading.Nodes, reading.Cells)
		return nil
	}); err != nil {
		return model.Version{}, err
	}
	if ledger != nil {
		ledger.queuedVersion(artifactID, latestVersionRow{
			Version: version, markdown: text.markdown, docUpdateVersion: cursor, rendererVersion: stamp.Renderer,
			schemaVersion: schemaVersion, taskRunStarts: runs.starts,
		})
	}
	return version, nil
}

func versionInsert(artifactID string, text storedVersionText, authors []model.Actor, number int, createdAt time.Time, named bool, summary *string, docUpdateVersion int64, stamp RenderStamp, schemaVersion int, taskRunStarts map[string]int) (model.Version, writequeue.Step, error) {
	encodedAuthors, err := json.Marshal(authors)
	if err != nil {
		return model.Version{}, nil, fmt.Errorf("encode document version authors: %w", err)
	}
	size := len(text.markdown)
	version := model.Version{Number: number, Named: named, Summary: summary, CreatedAt: createdAt, Size: &size}
	if err := json.Unmarshal(encodedAuthors, &version.Authors); err != nil {
		return model.Version{}, nil, fmt.Errorf("decode document version authors: %w", err)
	}
	statement, args, err := versions.Insert(versions.InsertParams{
		With:          RenderStampHead,
		Columns:       `artifact_id, number, authors, named, summary, doc_update_version, created_at, ` + RenderStampColumns,
		Values:        `$1, $2, $3, $4, $5, $6, $7, ` + RenderStampValues + `, $8, $9`,
		Returning:     "search is not null, markdown is not null",
		Args:          []any{artifactID, number, encodedAuthors, named, summary, docUpdateVersion, createdAt, stamp.Token, stamp.Renderer, stamp.otherTree},
		Markdown:      text.markdown,
		Before:        text.before,
		TextSHA256:    text.sha256,
		SchemaVersion: schemaVersion,
		SchemaDigest:  stamp.schema,
		TaskRunStarts: taskRunStarts,
	})
	if err != nil {
		return model.Version{}, nil, fmt.Errorf("write document version %d of %s: %w", number, artifactID, err)
	}
	before := text.before.Number
	return version, func(b *store.WriteBatch) error {
		restore := b.QueueStatementTimeout(versionInsertStatementTimeout)
		b.Queue("write document version", statement, args...).QueryRow(func(row pgx.Row) error {
			var madeWords, holdsText bool
			if err := row.Scan(&madeWords, &holdsText); err != nil {
				return err
			}
			if !holdsText {
				return fmt.Errorf("version %d of document %s does not hold the text that version %d was made from", before, artifactID, number)
			}
			if madeWords {
				slog.Info("dispatch: a save made the search words of its version itself, because too many document versions wait for theirs",
					"artifact", artifactID, "version", number, "bytes", size)
			}
			return nil
		})
		restore()
		return nil
	}, nil
}

const versionInsertStatementTimeout = 150 * time.Second

func versionSlot(ctx context.Context, tx pgx.Tx, artifactID string) (int, time.Time, error) {
	if ledger := queueFor(ctx, tx); ledger != nil {
		return ledger.NextVersion(ctx, artifactID)
	}
	latest, at, err := latestStoredVersion(ctx, tx, artifactID)
	if err != nil {
		return 0, time.Time{}, err
	}
	return latest + 1, at, nil
}
