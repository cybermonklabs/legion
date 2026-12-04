package api

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"log/slog"
	"maps"
	"sort"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// A text-keyed slot can fill several documents' trees. Each has its own live sources and only
// those sources, never the display cache, decide which IDs and marks go on the answer.
type currentTextField struct {
	field      *model.CurrentTextTree
	artifactID string
	live       docs.TextSources
}

func (r *displayTreeReader) currentText(field *model.CurrentTextTree, artifactID, markdown string, live docs.TextSources) {
	if r == nil || markdown == "" {
		return
	}
	if _, atCut := asof.CutFrom(r.ctx); atCut || live.WrittenIDsOnly {
		// At a cut the tree is historical. The unloadable-history fallback already logged the
		// absence of proof and can keep only the IDs the Markdown itself writes.
		r.textInto(func(tree json.RawMessage) { *field = model.CurrentTextTree(tree) }, markdown)
		return
	}
	slot := r.slotOf(markdown, r.mode)
	slot.current = append(slot.current, currentTextField{field, artifactID, live})
	r.hasCurrent = true
}

type displayWithSources struct {
	tree    json.RawMessage
	sources pmdoc.DisplaySources
}

var currentDisplayBuilds singleflight.Group

func buildCurrentDisplay(slot *readDisplayText) displayWithSources {
	built, _, _ := currentDisplayBuilds.Do(string(slot.key.Sum[:]), func() (any, error) {
		tree, sources := pmdoc.DisplayJSONWithSourcesOf(slot.key.Sum, slot.text, slot.key.Mode)
		return displayWithSources{tree, sources}, nil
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
	canUseTable := !store.HoldsPooledConnection(r.ctx)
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
			encoded, ok := pmdoc.HeldDisplaySources(slot.key.Sum, slot.key.Mode)
			if !ok {
				encoded = pmdoc.AppendDisplaySources(nil, built.sources)
			}
			backfill[at] = texttrees.ModeSources{Key: slot.key, Sources: encoded}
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
		ctx, cancel := context.WithTimeout(store.ForConcurrentWorker(detachedFrom(r.ctx)), storeTreesTimeout)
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

// These wire types match pmdoc's node and mark layouts. Streaming conversion keeps the display
// shape (including omitted defaults) without copying each node into a second tree or applying
// live-document validation to a display fallback. Only the stamped answer uses this codec.
type currentDisplayNode struct {
	Type     string        `json:"type"`
	Attrs    pmdoc.Attrs   `json:"attrs,omitempty"`
	Text     string        `json:"text,omitempty"`
	Marks    []pmdoc.Mark  `json:"marks,omitempty"`
	Children []*pmdoc.Node `json:"content,omitempty"`
}

type currentDisplayMark struct {
	Type  string      `json:"type"`
	Attrs pmdoc.Attrs `json:"attrs,omitempty"`
}

var currentDisplayMarshalers = jsonv2.WithMarshalers(jsonv2.JoinMarshalers(
	jsonv2.MarshalToFunc(func(out *jsontext.Encoder, node *pmdoc.Node) error {
		return jsonv2.MarshalEncode(out, (*currentDisplayNode)(node))
	}),
	jsonv2.MarshalToFunc(func(out *jsontext.Encoder, mark *pmdoc.Mark) error {
		return jsonv2.MarshalEncode(out, (*currentDisplayMark)(mark))
	}),
))

var currentDisplayUnmarshalers = jsonv2.WithUnmarshalers(jsonv2.JoinUnmarshalers(
	jsonv2.UnmarshalFromFunc(func(in *jsontext.Decoder, node *pmdoc.Node) error {
		return jsonv2.UnmarshalDecode(in, (*currentDisplayNode)(node))
	}),
	jsonv2.UnmarshalFromFunc(func(in *jsontext.Decoder, mark *pmdoc.Mark) error {
		return jsonv2.UnmarshalDecode(in, (*currentDisplayMark)(mark))
	}),
))

func (c currentTextField) stamp(tree json.RawMessage, sources pmdoc.DisplaySources, marks map[textAnchorKey]textAnchorRecord) model.CurrentTextTree {
	var served pmdoc.Node
	if err := jsonv2.Unmarshal(tree, &served, currentDisplayUnmarshalers); err != nil {
		slog.Warn("dispatch: decode current display tree failed", "artifact", c.artifactID, "error", err)
		return model.CurrentTextTree(tree)
	}
	warn := func(message string, args ...any) {
		slog.Warn("dispatch: "+message, append(args, "artifact", c.artifactID)...)
	}
	pmdoc.StampTopLevelBlockIDs(&served, sources, c.live.TopLevel, warn)
	var anchors []pmdoc.AnchorMarkSegment
	for _, segment := range c.live.Anchors {
		id, _ := segment.Mark.Attrs["id"].(string)
		kind := docs.MarkKind(segment.Mark.Type)
		state, visible := marks[textAnchorKey{c.artifactID, id, kind}]
		if !visible {
			continue
		}
		anchor := segment.AnchorMarkSegment
		anchor.Mark.Attrs = maps.Clone(anchor.Mark.Attrs)
		if segment.CreatedAt != nil {
			anchor.Mark.Attrs["createdAt"] = *segment.CreatedAt
		}
		switch kind {
		case docs.MarkComment:
			anchor.Mark.Attrs["resolved"] = state.resolved
		case docs.MarkSuggestion:
			status := "pending"
			if state.suggestion.Accepted != nil {
				status = "rejected"
				if *state.suggestion.Accepted {
					status = "accepted"
				}
			} else if kind := anchor.Mark.Attrs["kind"]; kind == "insert" || kind == "replace" {
				anchor.Mark.Attrs["content"] = state.suggestion.ReplaceWith
			}
			anchor.Mark.Attrs["status"] = status
		}
		anchors = append(anchors, anchor)
	}
	pmdoc.StampAnchorMarks(&served, sources, anchors, func(message string, args ...any) {
		for i := 0; i < len(args); i += 2 {
			if args[i] != "offset" {
				continue
			}
			offset, _ := args[i+1].(int)
			blocks := c.live.TopLevel
			at := sort.Search(len(blocks), func(i int) bool { return blocks[i].To > offset })
			if at < len(blocks) && blocks[at].From <= offset && blocks[at].ID != "" {
				args = append(args, "block_id", blocks[at].ID)
			}
			break
		}
		warn(message, args...)
	})
	encoded, err := jsonv2.Marshal(&served, currentDisplayMarshalers, jsonv2.Deterministic(true))
	if err != nil {
		slog.Warn("dispatch: encode current display tree failed", "artifact", c.artifactID, "error", err)
		return model.CurrentTextTree(tree)
	}
	return model.CurrentTextTree(encoded)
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
				id, _ := segment.Mark.Attrs["id"].(string)
				if id == "" {
					continue
				}
				batch := &comments
				if segment.Mark.Type == string(docs.MarkAsk) {
					batch = &asks
				}
				// The two comment kinds use the same row lookup. A split mark needs only one.
				key := textAnchorKey{artifactID: current.artifactID, id: id}
				if batch == &asks {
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

const currentAnchorPairs = `, anchor->>'mark_id') in (select * from unnest($1::uuid[], $2::text[]))`

var currentCommentMarksQuery = readableCommentRows(currentAnchorColumns+`, resolved, suggestion`,
	`anchor is not null and ((anchor->>'artifact_id')::uuid`+currentAnchorPairs) + ` order by created_at, id`

var currentAskMarksQuery = `select ` + currentAnchorColumns + ` from asks where anchor is not null and (` +
	store.CanonicalUUID(`anchor->>'artifact_id'`) + currentAnchorPairs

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
