package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/poolguard"
)

func (s *server) storeDisplayTrees(ctx context.Context, subject string, texts ...string) {
	s.storeDisplayTreesIn(ctx, pmdoc.DisplayLatest, subject, texts...)
}

func (s *server) storeBodyDisplayTrees(ctx context.Context, subject string, bodies ...string) {
	s.storeDisplayTreesIn(ctx, pmdoc.DisplayBody, subject, bodies...)
}

func (s *server) storeDisplayTreesIn(ctx context.Context, mode pmdoc.DisplayMode, subject string, texts ...string) {
	if len(texts) == 0 {
		return
	}
	s.storeTreesDetached(ctx, func(ctx context.Context, table texttrees.Table) error {
		return table.Store(ctx, mode, texts...)
	}, "subject", subject, "mode", int(mode))
}

type textVisit func(tree *displaymodel.DisplayTree, text string)

func visitTreeText(visit textVisit, tree *displaymodel.DisplayTree, text string) {
	if text != "" {
		visit(tree, text)
	}
}

func visitTreeTextOf(visit textVisit, tree *displaymodel.DisplayTree, text *string) {
	if text != nil {
		visitTreeText(visit, tree, *text)
	}
}

func walkedTexts(walk func(textVisit)) []string {
	var texts []string
	walk(func(_ *displaymodel.DisplayTree, text string) { texts = append(texts, text) })
	return texts
}

type displayTreeReader struct {
	server     *server
	ctx        context.Context
	mode       pmdoc.DisplayMode
	texts      []readDisplayText
	at         map[texttrees.Key]int
	read       map[texttrees.Key]json.RawMessage
	primed     bool
	schema     pmdoc.Schema
	readSchema pmdoc.Schema
	err        error
	reads      store.Queryer
}

func (r *displayTreeReader) readingOn(q store.Queryer) *displayTreeReader {
	if r != nil {
		r.reads = q
	}
	return r
}

func (r *displayTreeReader) primeDisplayTrees(schema pmdoc.Schema, stored map[texttrees.Key]json.RawMessage) {
	if r == nil {
		return
	}
	r.read, r.primed, r.readSchema = stored, true, schema
}

type readDisplayText struct {
	text      string
	key       texttrees.Key
	tree      json.RawMessage
	fields    []*displaymodel.DisplayTree
	into      []func(json.RawMessage)
	exact     []**bool
	projected []displayProjection
	verdict   bool
}

type displayProjection struct {
	field *displaymodel.DisplayTree
	build func(pmdoc.Schema, json.RawMessage) json.RawMessage
	tree  json.RawMessage
}

func (s *server) readDisplayTrees(ctx context.Context, trees bool) *displayTreeReader {
	return s.readDisplayTreesIn(ctx, pmdoc.DisplayLatest, trees)
}

func (s *server) readVersionDisplayTrees(ctx context.Context, trees bool) *displayTreeReader {
	return s.readDisplayTreesIn(ctx, pmdoc.DisplayVersion, trees)
}

func (s *server) readDisplayTreesIn(ctx context.Context, mode pmdoc.DisplayMode, trees bool) *displayTreeReader {
	if !trees {
		return nil
	}
	return &displayTreeReader{server: s, ctx: ctx, mode: mode}
}

func builtDisplayTrees(ctx context.Context, trees bool) *displayTreeReader {
	if !trees {
		return nil
	}
	return &displayTreeReader{ctx: ctx, mode: pmdoc.DisplayLatest}
}

func (r *displayTreeReader) text(field *displaymodel.DisplayTree, markdown string) {
	if r == nil {
		return
	}
	r.textIn(r.mode, field, markdown)
}

func (r *displayTreeReader) body(field *displaymodel.DisplayTree, markdown string) {
	r.textIn(pmdoc.DisplayBody, field, markdown)
}

func (r *displayTreeReader) textIn(mode pmdoc.DisplayMode, field *displaymodel.DisplayTree, markdown string) {
	if r == nil || markdown == "" {
		return
	}
	slot := r.slotOf(markdown, mode)
	slot.fields = append(slot.fields, field)
}

func (r *displayTreeReader) firstLineIn(mode pmdoc.DisplayMode, field *displaymodel.DisplayTree, line string, piece bool) {
	if r == nil {
		return
	}
	if piece {
		line = pmdoc.PieceMarkdown(line)
	}
	r.textIn(mode, field, line)
}

func (r *displayTreeReader) textOf(field *displaymodel.DisplayTree, markdown *string) {
	if markdown == nil {
		return
	}
	r.text(field, *markdown)
}

func (r *displayTreeReader) textExact(field *displaymodel.DisplayTree, exact **bool, markdown string) {
	if r == nil || markdown == "" {
		return
	}
	slot := r.slotOf(markdown, r.mode)
	slot.fields = append(slot.fields, field)
	slot.exact = append(slot.exact, exact)
}

func (r *displayTreeReader) textInto(assign func(json.RawMessage), markdown string) {
	if r == nil {
		return
	}
	r.into(r.mode, assign, markdown)
}

func (r *displayTreeReader) into(mode pmdoc.DisplayMode, assign func(json.RawMessage), markdown string) {
	if r == nil || markdown == "" {
		return
	}
	slot := r.slotOf(markdown, mode)
	slot.into = append(slot.into, assign)
}

func (r *displayTreeReader) project(mode pmdoc.DisplayMode, field *displaymodel.DisplayTree, markdown string, build func(pmdoc.Schema, json.RawMessage) json.RawMessage) {
	slot := r.slotOf(markdown, mode)
	slot.projected = append(slot.projected, displayProjection{field: field, build: build})
}

func (r *displayTreeReader) slotOf(markdown string, mode pmdoc.DisplayMode) *readDisplayText {
	key := texttrees.Key{Sum: pmdoc.TextSum(markdown), Mode: mode}
	if index, held := r.at[key]; held {
		return &r.texts[index]
	}
	if r.at == nil {
		r.at = make(map[texttrees.Key]int, 8)
	}
	r.at[key] = len(r.texts)
	r.texts = append(r.texts, readDisplayText{text: markdown, key: key})
	return &r.texts[len(r.texts)-1]
}

func (r *displayTreeReader) resolve() {
	if r == nil || len(r.texts) == 0 {
		return
	}
	ctx := r.ctx
	_, _, err := prepareDisplayResponse(ctx, func(ctx context.Context, schema pmdoc.Schema) (struct{}, error) {
		r.schema, r.ctx = schema, ctx
		for index := range r.texts {
			r.texts[index].tree = nil
		}
		missing := r.resolveUnder(schema)
		for index := range r.texts {
			slot := &r.texts[index]
			for at := range slot.projected {
				projected := &slot.projected[at]
				projected.tree = projected.build(schema, slot.tree)
			}
		}
		keepDisplayAnswer(ctx, func() {
			for index := range r.texts {
				slot := &r.texts[index]
				pmdoc.PutStoredDisplayTreeUnder(schema, slot.key.Sum, slot.key.Mode, slot.tree)
				if len(slot.exact) > 0 {
					pmdoc.PutDisplayExactUnder(schema, slot.key.Sum, slot.verdict)
				}
			}
		})
		r.storeOf(missing)
		return struct{}{}, nil
	})
	r.ctx = ctx
	if err != nil {
		r.err = err
		displayFailure(r.ctx, err)
		return
	}
	for index := range r.texts {
		slot := &r.texts[index]
		if slot.tree == nil {
			continue
		}
		for _, field := range slot.fields {
			*field = displaymodel.DisplayTree(slot.tree)
		}
		for _, assign := range slot.into {
			assign(slot.tree)
		}
		for _, exact := range slot.exact {
			*exact = &slot.verdict
		}
		for _, projected := range slot.projected {
			*projected.field = displaymodel.DisplayTree(projected.tree)
		}
	}
}

func (r *displayTreeReader) resolveUnder(schema pmdoc.Schema) []int {
	var ask []texttrees.Key
	for index := range r.texts {
		slot := &r.texts[index]
		if tree, held := pmdoc.HeldDisplayTreeUnder(schema, slot.key.Sum, slot.key.Mode); held {
			slot.tree = tree
			continue
		}
		if ask == nil {
			ask = make([]texttrees.Key, 0, len(r.texts)-index)
		}
		ask = append(ask, slot.key)
	}
	missing := make([]int, 0, len(ask))
	if len(ask) > 0 {
		stored := r.storedTrees(ask)
		for index := range r.texts {
			slot := &r.texts[index]
			if slot.tree != nil {
				continue
			}
			if tree, held := stored[slot.key]; held {
				slot.tree = tree
				continue
			}
			missing = append(missing, index)
		}
	}
	buildDisplayTrees(len(missing), func(at int) {
		slot := &r.texts[missing[at]]
		slot.tree = builtDisplayTreeUnder(schema, slot.key.Sum, slot.text, slot.key.Mode)
	})
	var judged []int
	for index := range r.texts {
		slot := &r.texts[index]
		if len(slot.exact) == 0 || slot.tree == nil {
			continue
		}
		if exact, held := pmdoc.HeldDisplayExactUnder(schema, slot.key.Sum); held {
			slot.verdict = exact
			continue
		}
		judged = append(judged, index)
	}
	buildDisplayTrees(len(judged), func(at int) {
		slot := &r.texts[judged[at]]
		slot.verdict = judgedDisplayExactUnder(schema, slot.key.Sum, slot.text)
	})
	return missing
}

func (r *displayTreeReader) storedTrees(keys []texttrees.Key) map[texttrees.Key]json.RawMessage {
	if r.primed && r.readSchema == r.schema {
		return r.read
	}
	if r.server == nil || len(keys) == 0 || poolguard.HoldsPooledConnection(r.ctx) {
		return nil
	}
	read := texttrees.For(r.server.deps.Store).ReadKeysUnder
	if r.reads != nil {
		read = func(ctx context.Context, schema pmdoc.Schema, keys []texttrees.Key) (map[texttrees.Key]json.RawMessage, error) {
			return texttrees.ReadKeysOn(ctx, r.reads, schema, keys)
		}
	}
	stored, err := read(r.ctx, r.schema, keys)
	if err != nil {
		slog.Warn("dispatch: read display trees failed", "texts", len(keys), "error", err)
		return nil
	}
	return stored
}

func (r *displayTreeReader) storeOf(missing []int) {
	if r.server == nil || len(missing) == 0 || !treesStorable(r.ctx) {
		return
	}
	built := make([]texttrees.ModeTree, 0, len(missing))
	for _, index := range missing {
		slot := &r.texts[index]
		if slot.tree == nil {
			continue
		}
		built = append(built, texttrees.ModeTree{Key: slot.key, Schema: r.schema, Tree: slot.tree})
	}
	if len(built) == 0 {
		return
	}
	r.server.storeTreesDetached(r.ctx, func(ctx context.Context, table texttrees.Table) error {
		return table.StoreModeTrees(ctx, built)
	}, "texts", len(built))
}

func treesStorable(ctx context.Context) bool {
	if poolguard.HoldsPooledConnection(ctx) {
		return false
	}
	_, atCut := asof.CutFrom(ctx)
	return !atCut
}

func (s *server) storeTreesDetached(ctx context.Context, write func(context.Context, texttrees.Table) error, attrs ...any) {
	if !treesStorable(ctx) {
		return
	}
	storing := poolguard.ForConcurrentWorker(detachedFrom(ctx))
	table, hold := texttrees.For(s.deps.Store), s.beforeTreeStore
	keepDisplayAnswer(ctx, func() {
		s.detached.Go(func() {
			if hold != nil {
				hold()
			}
			ctx, cancel := context.WithTimeout(storing, storeTreesTimeout)
			defer cancel()
			if err := write(ctx, table); err != nil {
				s.log().Warn("dispatch: store display trees failed", append(slices.Clip(attrs), "error", err)...)
			}
		})
	})
}

const storeTreesTimeout = 30 * time.Second

func (s *server) storeEventDisplayTrees(ctx context.Context, events []model.Event) {
	var texts []texttrees.ModeText
	var subject string
	for _, event := range events {
		texts = eventDisplayTexts(texts, event)
		if subject == "" && len(texts) > 0 {
			subject = event.Type + " " + strconv.FormatInt(event.ID, 10)
		}
	}
	if len(texts) == 0 {
		return
	}
	s.storeTreesDetached(ctx, func(ctx context.Context, table texttrees.Table) error {
		return table.StoreModes(ctx, texts)
	}, "subject", subject)
}

func eventDisplayTexts(texts []texttrees.ModeText, events ...model.Event) []texttrees.ModeText {
	for _, event := range events {
		eventPayloadTexts(event, func(_, text string, mode pmdoc.DisplayMode) {
			texts = append(texts, texttrees.ModeText{Mode: mode, Text: text})
		})
	}
	return texts
}
