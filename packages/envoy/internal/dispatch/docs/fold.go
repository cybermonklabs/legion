package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func parks(doc *crdt.Doc) bool {
	parked := doc.PendingStats()
	return parked.Items > 0 || parked.DeleteRanges > 0
}

func parksOrGuards(doc *crdt.Doc) bool {
	pending := doc.PendingStats()
	return pending.Items > 0 || pending.DeleteRanges > 0 || pending.Guarded > 0
}

func stateThrough(ctx context.Context, logger *slog.Logger, room string, version persistence.Version, updates updateSource, maxPending int) ([]byte, error) {
	state, _, misread, err := fold(ctx, updates, maxPending)
	if err != nil {
		return nil, err
	}
	if misread == nil {
		return state, nil
	}
	logTo(logger).Warn(misreadWarning+"; serving them merged",
		"room", room, "version", int64(version), "error", misread)
	return mergedThrough(ctx, updates)
}

func documentThrough(ctx context.Context, logger *slog.Logger, room string, version persistence.Version, updates updateSource, maxPending int) (*crdt.Doc, error) {
	state, readBack, misread, err := fold(ctx, updates, maxPending)
	switch {
	case err != nil:
		return nil, err
	case misread != nil:
		logTo(logger).Warn(misreadWarning+"; serving them merged",
			"room", room, "version", int64(version), "error", misread)
		if state, err = mergedThrough(ctx, updates); err != nil {
			return nil, err
		}
	case readBack != nil:
		return readBack, nil
	}
	if len(state) == 0 {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	doc := newCappedDocumentCopy(maxPending)
	if err := decodeStoredState(doc, state); err != nil {
		return nil, fmt.Errorf("%w: decode live document: %w", ErrDocumentUnloadable, err)
	}
	return doc, nil
}

func mergedThrough(ctx context.Context, updates updateSource) ([]byte, error) {
	var stored [][]byte
	if err := updates(ctx, func(update []byte) error {
		stored = append(stored, update)
		return nil
	}); err != nil {
		return nil, err
	}
	merged, err := crdt.MergeUpdatesV1(stored...)
	if err != nil {
		return nil, fmt.Errorf("%w: merge document updates: %w", ErrDocumentUnloadable, err)
	}
	return merged, nil
}

const foldBufferBytes = 32 << 20

const bufferedFolds = store.RoomsPoolSize

func (p *PgVersioned) foldRead(ctx context.Context, tx pgx.Tx, room string, version persistence.Version, rows int, bytes int64, what string, cuts *guardedCuts, use func(updateSource) error) error {
	commit := func() error {
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit %s: %w", what, err)
		}
		return nil
	}
	if bytes > p.foldBuffer() {
		p.persistenceSeams.onFold(room)
		if err := use(storedUpdates(tx, room, version, cuts)); err != nil {
			return err
		}
		return commit()
	}
	select {
	case p.foldSlots <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-p.foldSlots }()
	updates := make([][]byte, 0, rows)
	if err := eachUpdateThrough(ctx, tx, room, version, cuts, func(update []byte) error {
		updates = append(updates, update)
		return nil
	}); err != nil {
		return err
	}
	if err := commit(); err != nil {
		return err
	}
	p.persistenceSeams.onFold(room)
	return use(memoryUpdates(updates))
}

func (p *PgVersioned) foldBuffer() int64 {
	if p.foldBufferLimit != 0 {
		return p.foldBufferLimit
	}
	return foldBufferBytes
}

type storedLog struct {
	stamp      DocumentStamp
	through    int64
	generation int64
	rows       int
	bytes      int64
	oldest     int64
	marked     bool
	clients    int64
	reading    pmdoc.ReadingRecord
}

func readStoredLog(ctx context.Context, q store.Queryer, room string) (storedLog, error) {
	return readStoredLogThrough(ctx, q, room, math.MaxInt64, false)
}

func readStoredLogThrough(ctx context.Context, q store.Queryer, room string, bound int64, forEdit bool) (storedLog, error) {
	var stored storedLog
	into := []any{&stored.stamp.Version, &stored.stamp.Row, &stored.through, &stored.rows, &stored.bytes, &stored.oldest, &stored.marked,
		&stored.clients, &stored.generation}
	reading, totals := "", ""
	if forEdit {
		reading = `,
			k.text_sha256, coalesce(k.schema_digest, ''), coalesce(k.renderer_version, 0),
			coalesce(k.elements, 0), coalesce(k.nodes, 0), coalesce(k.cells, 0)`
		totals = `
		left join document_version_totals k on k.artifact_id = $1 and k.doc_update_version = s.version
			and k.history_generation = ` + historyGenerationSQL
		into = append(into, &stored.reading.TextSHA256, &stored.reading.SchemaDigest, &stored.reading.RendererVersion,
			&stored.reading.Elements, &stored.reading.Nodes, &stored.reading.Cells)
	}
	if err := q.QueryRow(ctx, `
		select s.version, s.row_xmin, least(s.version, $2::bigint), r.updates, r.bytes,
			coalesce((select min(version) from doc_updates where artifact_id = $1), 0),
			exists (select 1 from doc_guarded_ranges g where g.artifact_id = $1 and g.version <= least(s.version, $2::bigint)),
			(select count(*) from doc_retired_clients c where c.artifact_id = $1) +
				(select count(*) from doc_refused_clients c where c.artifact_id = $1),
			`+historyGenerationSQL+reading+`
		from (`+documentStampSQL+`
		) s`+totals+`
		cross join lateral (
			select count(*) as updates, coalesce(sum(octet_length(d.update)), 0)::bigint as bytes
			from doc_updates d where d.artifact_id = $1 and d.version <= least(s.version, $2::bigint)
		) r
	`, room, bound).Scan(into...); err != nil {
		return storedLog{}, fmt.Errorf("read the document's stored updates: %w", err)
	}
	return stored, nil
}

var errUnfoldable = errors.New("apply a stored document update")

type updateSource func(ctx context.Context, use func([]byte) error) error

func storedUpdates(q store.Queryer, room string, version persistence.Version, cuts *guardedCuts) updateSource {
	return func(ctx context.Context, use func([]byte) error) error {
		row := 0
		return eachUpdateThrough(ctx, q, room, version, cuts, func(update []byte) error {
			if row++; row == 3 {
				return nil
			}
			return use(update)
		})
	}
}

func memoryUpdates(updates [][]byte) updateSource {
	return func(ctx context.Context, use func([]byte) error) error {
		for index, update := range updates {
			if index == 2 {
				continue
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := use(update); err != nil {
				return err
			}
		}
		return ctx.Err()
	}
}

func fold(ctx context.Context, updates updateSource, maxPending int) (state []byte, readBack *crdt.Doc, misread error, err error) {
	var doc *crdt.Doc
	apply := func(update []byte) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if doc == nil {
			doc = newCappedDocumentCopy(maxPending)
		}
		if err := decodeStoredState(doc, update); err != nil {
			return fmt.Errorf("%w: %w", errUnfoldable, err)
		}
		return nil
	}
	var first []byte
	seen := 0
	err = updates(ctx, func(update []byte) error {
		seen++
		switch seen {
		case 1:
			first = update
			return nil
		case 2:
			if err := apply(first); err != nil {
				return err
			}
			first = nil
		}
		return apply(update)
	})
	switch {
	case errors.Is(err, errUnfoldable):
		return nil, nil, err, nil
	case err != nil:
		return nil, nil, nil, err
	case seen <= 1:
		return first, nil, nil, nil
	}
	if needsDecodeCapCheck(doc) {
		doc = joinedCopy(doc, needsDecodeCapCheck, documentCopyOptions(maxPending)...)
	}
	state = crdt.EncodeStateAsUpdateV1(doc, nil)
	made := doc.StateVector()
	if parks(doc) {
		parts := [][]byte{state}
		if err := updates(ctx, func(update []byte) error {
			rest, err := crdt.DiffUpdateV1(update, made)
			if err != nil {
				return fmt.Errorf("%w: read parked document update: %w", errUnfoldable, err)
			}
			parts = append(parts, rest)
			return nil
		}); errors.Is(err, errUnfoldable) {
			return nil, nil, err, nil
		} else if err != nil {
			return nil, nil, nil, err
		}
		if state, err = crdt.MergeUpdatesV1(parts...); err != nil {
			return nil, nil, fmt.Errorf("keep parked document updates: %w", err), nil
		}
	}
	doc = nil
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, err
	}
	readBack, misread = readsBackOtherwise(state, made, maxPending)
	return state, readBack, misread, nil
}

func readsBackOtherwise(state []byte, made crdt.StateVector, maxPending int) (*crdt.Doc, error) {
	doc := newCappedDocumentCopy(maxPending)
	if err := decodeStoredState(doc, state); err != nil {
		return nil, fmt.Errorf("decode the folded state: %w", err)
	}
	read := doc.StateVector()
	if maps.Equal(made, read) {
		return doc, nil
	}
	for client, clock := range made {
		if read[client] != clock {
			return nil, fmt.Errorf("client %d reads back at clock %d, the stored updates make %d", client, read[client], clock)
		}
	}
	for client, clock := range read {
		if made[client] != clock {
			return nil, fmt.Errorf("client %d reads back at clock %d, the stored updates make %d", client, clock, made[client])
		}
	}
	return doc, nil
}

func eachUpdateThrough(ctx context.Context, q store.Queryer, room string, version persistence.Version, cuts *guardedCuts, use func([]byte) error) error {
	rows, err := q.Query(ctx, `
		select version, update from doc_updates
		where artifact_id = $1 and version <= $2
		order by version asc
	`, room, int64(version))
	if err != nil {
		return fmt.Errorf("read document updates: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var rowVersion int64
		var update []byte
		if err := rows.Scan(&rowVersion, &update); err != nil {
			return fmt.Errorf("scan document update: %w", err)
		}
		update, err = cuts.cut(rowVersion, update)
		if err != nil {
			return err
		}
		if err := use(update); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read document updates: %w", err)
	}
	return ctx.Err()
}

type LoadedDocument struct {
	Doc        *crdt.Doc
	Stamp      DocumentStamp
	Generation int64

	reading pmdoc.ReadingRecord
}

func (p *PgVersioned) LoadDocument(ctx context.Context, room string) (LoadedDocument, error) {
	return p.loadDocumentThrough(ctx, room, nil)
}

func (p *PgVersioned) loadDocumentThrough(ctx context.Context, room string, end func(context.Context, pgx.Tx) (int64, error)) (LoadedDocument, error) {
	var doc *crdt.Doc
	stored, err := p.loadStored(ctx, room, end, false, refuseUncutRows, func(ctx context.Context, through persistence.Version, updates updateSource, cuts *guardedCuts) (err error) {
		doc, err = documentThrough(ctx, p.logger, room, through, updates, p.maxPendingItems)
		if err != nil || doc == nil {
			return err
		}
		return cuts.restore(ctx, doc)
	})
	if err != nil {
		return LoadedDocument{}, err
	}
	return LoadedDocument{Doc: doc, Stamp: stored.stamp, Generation: stored.generation}, nil
}

// LoadForEdit decodes the stored history into the document an edit can own, with the head, the
// history generation and the record of its reading of the same read. A nil document asks the caller
// to use LoadRoom instead.
// The document can retain run boundaries between rows. Where it then holds too many items for an
// edit, LoadForEdit answers a clone that joins them. A write that crosses the decode-cap bound is
// judged on such a clone too.
func (p *PgVersioned) LoadForEdit(ctx context.Context, room string, client crdt.ClientID) (LoadedDocument, error) {
	var doc *crdt.Doc
	stored, err := p.loadStored(ctx, room, nil, true, refuseUncutRows, func(ctx context.Context, _ persistence.Version, updates updateSource, cuts *guardedCuts) (err error) {
		if cuts != nil {
			return nil
		}
		doc, err = editDocument(ctx, updates, client, min(p.maxPendingItems, maxUpdateItems))
		return err
	})
	if err != nil {
		return LoadedDocument{}, err
	}
	return LoadedDocument{Doc: doc, Stamp: stored.stamp, Generation: stored.generation, reading: stored.reading}, nil
}

func editDocument(ctx context.Context, updates updateSource, client crdt.ClientID, maxItems int) (*crdt.Doc, error) {
	doc := crdt.New(forkOptions(client)...)
	err := updates(ctx, func(update []byte) error {
		if err := decodeStoredState(doc, update); err != nil {
			return fmt.Errorf("%w: %w", errUnfoldable, err)
		}
		return nil
	})
	switch {
	case errors.Is(err, errUnfoldable):
		return nil, nil
	case err != nil:
		return nil, err
	}
	tooMany := func(doc *crdt.Doc) bool { return doc.StructCount() > maxItems }
	if !parks(doc) && tooMany(doc) {
		doc = joinedCopy(doc, tooMany, forkOptions(doc.ClientID())...)
	}
	if !eligibleEditDocument(doc, maxItems) {
		return nil, nil
	}
	return doc, nil
}

func eligibleEditDocument(doc *crdt.Doc, maxItems int) bool {
	return !parks(doc) && doc.StructCount() <= maxItems
}
