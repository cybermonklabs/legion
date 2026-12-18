package api

import (
	"context"
	"encoding/json"
	"log/slog"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/poolguard"
)

// A text-keyed slot can fill several documents' trees. Each has its own live sources and only
// those sources, never the display cache, decide which IDs and marks go on the answer.
type currentTextField struct {
	field      *displaymodel.CurrentTextTree
	artifactID string
	live       docs.TextSources
}

// currentText registers field as the tree of a document's current text, read with the live sources
// of artifactID. The tree carries anchor marks only where marks, which is a request that sent
// `Dispatch-Marks: 1` (wantsAnchorMarks); every other tree takes only the top-level IDs, which the
// JSON stamp writes into the tree's bytes (currentTextField.stamp).
func (r *displayTreeReader) currentText(field *displaymodel.CurrentTextTree, artifactID, markdown string, live docs.TextSources, marks bool) {
	if r == nil || markdown == "" {
		return
	}
	if _, atCut := asof.CutFrom(r.ctx); atCut || live.WrittenIDsOnly {
		// At a cut the tree is historical. The unloadable-history fallback already logged the
		// absence of proof and can keep only the IDs the Markdown itself writes.
		r.textInto(func(tree json.RawMessage) { *field = displaymodel.CurrentTextTree(tree) }, markdown)
		return
	}
	if !marks {
		// With no anchor segment the field asks for no mark row and serves none.
		live.Anchors = nil
	}
	slot := r.slotOf(markdown, r.mode)
	slot.current = append(slot.current, currentTextField{field, artifactID, live})
	r.hasCurrent = true
}

type displayWithSources struct {
	tree    json.RawMessage
	sources pmdoc.DisplaySources
	// encoded is sources as its row stores it (pmdoc.AppendDisplaySources).
	encoded []byte
}

// currentDisplayBuilds makes one reading with sources of one text in one mode at a time, keyed by
// the text's SHA-256 and the mode, the key the display caches keep that reading under.
var currentDisplayBuilds singleflight.Group

func buildCurrentDisplay(slot *readDisplayText) displayWithSources {
	var key [len(slot.key.Sum) + 1]byte
	copy(key[:], slot.key.Sum[:])
	key[len(slot.key.Sum)] = byte(slot.key.Mode)
	built, _, _ := currentDisplayBuilds.Do(string(key[:]), func() (any, error) {
		tree, sources, encoded := pmdoc.DisplayJSONWithSourcesOf(slot.key.Sum, slot.text, slot.key.Mode)
		return displayWithSources{tree, sources, encoded}, nil
	})
	return built.(displayWithSources)
}

// resolveCurrentTextSources reads the request's missing source rows together. A missing tree or
// source row takes one display parse; the parsed sources and any missing tree are stored before
// returning so another process can use the rows as soon as this response arrives.
func (r *displayTreeReader) resolveCurrentTextSources() {
	type reading struct {
		slot    *readDisplayText
		sources pmdoc.DisplaySources
		held    bool
	}
	var reads []reading
	var keys []texttrees.Key
	for i := range r.texts {
		slot := &r.texts[i]
		if len(slot.current) == 0 {
			continue
		}
		encoded, _ := pmdoc.HeldDisplaySources(slot.key.Sum, slot.key.Mode)
		sources, held := pmdoc.ReadDisplaySources(encoded)
		if !held {
			keys = append(keys, slot.key)
		}
		reads = append(reads, reading{slot, sources, held})
	}
	canUseTable := !poolguard.HoldsPooledConnection(r.ctx)
	table := texttrees.For(r.server.deps.Store)
	if canUseTable && len(keys) > 0 {
		stored, err := table.ReadSourceKeys(r.ctx, keys)
		if err != nil {
			slog.Warn("dispatch: read current display sources failed", "texts", len(keys), "error", err)
		}
		for i := range reads {
			read := &reads[i]
			if read.held {
				continue
			}
			key := read.slot.key
			encoded := stored[key]
			if sources, ok := pmdoc.ReadDisplaySources(encoded); ok {
				read.sources, read.held = sources, true
				pmdoc.PutStoredDisplaySources(key.Sum, key.Mode, encoded)
			}
		}
	}
	var missing []int
	for i, read := range reads {
		if !read.held || read.slot.tree == nil {
			missing = append(missing, i)
		}
	}
	var backfill []texttrees.ModeSources
	if canUseTable && len(missing) > 0 {
		backfill = make([]texttrees.ModeSources, len(missing))
	}
	buildDisplayTrees(len(missing), func(at int) {
		read := &reads[missing[at]]
		slot := read.slot
		built := buildCurrentDisplay(slot)
		if len(built.tree) == 0 {
			return
		}
		if canUseTable {
			backfill[at] = texttrees.ModeSources{Key: slot.key, Sources: built.encoded}
			if slot.tree == nil {
				backfill[at].Tree = built.tree
			}
		}
		if slot.tree == nil {
			slot.tree = built.tree
		}
		read.sources = built.sources
	})
	if len(backfill) > 0 {
		ctx, cancel := context.WithTimeout(poolguard.ForConcurrentWorker(detachedFrom(r.ctx)), storeTreesTimeout)
		err := table.StoreModeSources(ctx, backfill)
		cancel()
		if err != nil {
			slog.Warn("dispatch: store current display sources failed", "texts", len(backfill), "error", err)
		}
	}
	marks := r.readCurrentTextMarks()
	for _, read := range reads {
		slot := read.slot
		if slot.tree == nil {
			continue
		}
		tree, sources := slot.tree, read.sources
		if hook := r.server.currentTextDisplayForTest; hook != nil {
			tree, sources = hook(slot.text, tree, sources)
		}
		for _, current := range slot.current {
			*current.field = current.stamp(tree, sources, marks)
		}
	}
}

func (c currentTextField) stamp(tree json.RawMessage, sources pmdoc.DisplaySources, marks map[textAnchorKey]textAnchorRecord) displaymodel.CurrentTextTree {
	warn := func(message string, args ...any) {
		slog.Warn("dispatch: "+message, append(args, "artifact", c.artifactID)...)
	}
	var anchors []pmdoc.AnchorMarkSegment
	for _, segment := range c.live.Anchors {
		id := segment.Mark.Attrs.ID().Value()
		kind := docs.MarkKind(segment.Mark.Type)
		state, visible := marks[textAnchorKey{c.artifactID, id, kind}]
		if !visible {
			continue
		}
		anchor := segment.AnchorMarkSegment
		if segment.CreatedAt != nil {
			anchor.Mark = anchor.Mark.WithAttr("createdAt", *segment.CreatedAt)
		}
		switch kind {
		case docs.MarkComment:
			anchor.Mark = anchor.Mark.WithAttr("resolved", state.resolved)
		case docs.MarkSuggestion:
			if state.suggestion.Accepted == nil {
				if suggestion, _ := anchor.Mark.Attrs.Core.(pmdoc.SuggestionMarkAttrs); suggestion.Kind.Value() == "insert" || suggestion.Kind.Value() == "replace" {
					anchor.Mark = anchor.Mark.WithAttr("content", state.suggestion.ReplaceWith)
				}
			}
			anchor.Mark = anchor.Mark.WithAttr("status", suggestionStatus(state.suggestion))
		}
		anchors = append(anchors, anchor)
	}
	if len(anchors) == 0 {
		// With no mark to draw, only top-level IDs change, and the JSON stamp writes them into
		// the tree's bytes without decoding the tree. It declines a tree it cannot copy exactly.
		if stamped, ok := pmdoc.StampTopLevelBlockIDsJSON(tree, sources, c.live.TopLevel, warn); ok {
			return displaymodel.CurrentTextTree(stamped)
		}
	}
	var served pmdoc.Node
	if err := pmdoc.UnmarshalServedTree(tree, &served); err != nil {
		slog.Warn("dispatch: decode current display tree failed", "artifact", c.artifactID, "error", err)
		return displaymodel.CurrentTextTree(tree)
	}
	pmdoc.StampTopLevelBlockIDs(&served, sources, c.live.TopLevel, warn)
	pmdoc.StampAnchorMarks(&served, sources, c.live.TopLevel, anchors, warn)
	encoded, err := pmdoc.MarshalServedTree(&served)
	if err != nil {
		slog.Warn("dispatch: encode current display tree failed", "artifact", c.artifactID, "error", err)
		return displaymodel.CurrentTextTree(tree)
	}
	return displaymodel.CurrentTextTree(encoded)
}

type textAnchorKey struct {
	artifactID string
	id         string
	kind       docs.MarkKind
}

type textAnchorRecord struct {
	resolved   bool
	suggestion *model.Suggestion
}

type textAnchorRows struct {
	artifacts []string
	marks     []string
}

func (r *displayTreeReader) readCurrentTextMarks() map[textAnchorKey]textAnchorRecord {
	var asks, comments textAnchorRows
	var seen map[textAnchorKey]bool
	for _, slot := range r.texts {
		for _, current := range slot.current {
			for _, segment := range current.live.Anchors {
				id := segment.Mark.Attrs.ID().Value()
				if id == "" {
					continue
				}
				// The two comment kinds use the same row lookup. A split mark needs only one.
				key := textAnchorKey{artifactID: current.artifactID, id: id}
				batch := &comments
				if segment.Mark.Type == string(docs.MarkAsk) {
					batch = &asks
					key.kind = docs.MarkAsk
				}
				if seen[key] {
					continue
				}
				if seen == nil {
					seen = make(map[textAnchorKey]bool)
				}
				seen[key] = true
				batch.artifacts = append(batch.artifacts, current.artifactID)
				batch.marks = append(batch.marks, id)
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	pool := r.server.deps.Store.Pool
	result := make(map[textAnchorKey]textAnchorRecord, len(seen))
	if len(comments.marks) > 0 {
		if err := readCurrentCommentMarks(r.ctx, pool, comments, result); err != nil {
			slog.Warn("dispatch: read current comment marks failed", "error", err)
		}
	}
	if len(asks.marks) > 0 {
		if err := readCurrentAskMarks(r.ctx, pool, asks, result); err != nil {
			slog.Warn("dispatch: read current ask marks failed", "error", err)
		}
	}
	return result
}

const currentAnchorColumns = `anchor->>'artifact_id', anchor->>'mark_id'`

const currentCommentMarksQuery = `select ` + currentAnchorColumns + `, resolved, suggestion` + readableCommentRows +
	`anchor is not null and ((anchor->>'artifact_id')::uuid, anchor->>'mark_id') in (select * from unnest($1::uuid[], $2::text[])) order by created_at, id`

var currentAskMarksQuery = `select ` + currentAnchorColumns + ` from asks where anchor is not null and (` +
	store.CanonicalUUID(`anchor->>'artifact_id'`) + `, anchor->>'mark_id') in (select * from unnest($1::uuid[], $2::text[]))`

func readCurrentCommentMarks(ctx context.Context, q queryer, keys textAnchorRows, result map[textAnchorKey]textAnchorRecord) error {
	rows, err := q.Query(ctx, currentCommentMarksQuery, keys.artifacts, keys.marks)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		key := textAnchorKey{kind: docs.MarkComment}
		var record textAnchorRecord
		if err := rows.Scan(&key.artifactID, &key.id, &record.resolved, &record.suggestion); err != nil {
			return err
		}
		if record.suggestion != nil {
			key.kind = docs.MarkSuggestion
		}
		result[key] = record
	}
	return rows.Err()
}

func readCurrentAskMarks(ctx context.Context, q queryer, keys textAnchorRows, result map[textAnchorKey]textAnchorRecord) error {
	rows, err := q.Query(ctx, currentAskMarksQuery, keys.artifacts, keys.marks)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		key := textAnchorKey{kind: docs.MarkAsk}
		if err := rows.Scan(&key.artifactID, &key.id); err != nil {
			return err
		}
		result[key] = textAnchorRecord{}
	}
	return rows.Err()
}
