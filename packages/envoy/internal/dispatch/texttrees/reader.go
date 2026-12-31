package texttrees

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"runtime"
	"sync"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/connwait"
	"github.com/sjawhar/envoy/poolguard"
)

const Header = "Dispatch-Trees"

func Wanted(r *http.Request) bool {
	return r.Header.Get(Header) == "1"
}

var latestBuilds singleflight.Group

var bodyBuilds singleflight.Group

func Build(sum [32]byte, markdown string, mode pmdoc.DisplayMode) json.RawMessage {
	var builds *singleflight.Group
	switch mode {
	case pmdoc.DisplayLatest:
		builds = &latestBuilds
	case pmdoc.DisplayBody:
		builds = &bodyBuilds
	default:
		return pmdoc.DisplayJSONOf(sum, markdown, mode)
	}
	built, _, _ := builds.Do(markdown, func() (any, error) {
		return pmdoc.DisplayJSONOf(sum, markdown, mode), nil
	})
	tree, _ := built.(json.RawMessage)
	return tree
}

var exactJudgements singleflight.Group

func judgedExact(sum [32]byte, markdown string) bool {
	judged, _, _ := exactJudgements.Do(string(sum[:]), func() (any, error) {
		return pmdoc.DisplayExact(sum, markdown), nil
	})
	exact, _ := judged.(bool)
	return exact
}

func buildEach(count int, build func(index int)) {
	workers := runtime.GOMAXPROCS(0)
	if count < 2 || workers < 2 {
		for index := range count {
			build(index)
		}
		return
	}
	if workers > count {
		workers = count
	}
	var wait sync.WaitGroup
	texts := make(chan int)
	for range workers {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for index := range texts {
				build(index)
			}
		}()
	}
	for index := range count {
		texts <- index
	}
	close(texts)
	wait.Wait()
}

func ShapeBuilt(trees bool, shape func(reader *Reader)) {
	reader := Built(trees)
	shape(reader)
	reader.Resolve()
}

type Later func(ctx context.Context, write func(context.Context, Table) error, attrs ...any)

type Reader struct {
	store  *store.Store
	later  Later
	ctx    context.Context
	mode   pmdoc.DisplayMode
	Texts  []readText
	at     map[Key]int
	read   map[Key]json.RawMessage
	primed bool
	reads  store.Queryer
}

// ReadingOn makes r read the stored trees through q, such as a snapshot that a page reads in.
func (r *Reader) ReadingOn(q store.Queryer) *Reader {
	if r != nil {
		r.reads = q
	}
	return r
}

func (r *Reader) Prime(stored map[Key]json.RawMessage) {
	if r == nil {
		return
	}
	r.read, r.primed = stored, true
}

type readText struct {
	text    string
	key     Key
	tree    json.RawMessage
	fields  []*displaymodel.DisplayTree
	into    []func(json.RawMessage)
	exact   []**bool
	verdict bool
}

func NewReader(ctx context.Context, mode pmdoc.DisplayMode, trees bool, st *store.Store, later Later) *Reader {
	if !trees {
		return nil
	}
	return &Reader{store: st, later: later, ctx: ctx, mode: mode}
}

func Built(trees bool) *Reader {
	if !trees {
		return nil
	}
	return &Reader{mode: pmdoc.DisplayLatest}
}

func (r *Reader) Text(field *displaymodel.DisplayTree, markdown string) {
	if r == nil {
		return
	}
	r.TextIn(r.mode, field, markdown)
}

func (r *Reader) Body(field *displaymodel.DisplayTree, markdown string) {
	r.TextIn(pmdoc.DisplayBody, field, markdown)
}

func (r *Reader) TextIn(mode pmdoc.DisplayMode, field *displaymodel.DisplayTree, markdown string) {
	if r == nil || markdown == "" {
		return
	}
	slot := r.slotOf(markdown, mode)
	slot.fields = append(slot.fields, field)
}

func (r *Reader) FirstLineIn(mode pmdoc.DisplayMode, field *displaymodel.DisplayTree, line string, piece bool) {
	if r == nil {
		return
	}
	if piece {
		line = pmdoc.PieceMarkdown(line)
	}
	r.TextIn(mode, field, line)
}

func (r *Reader) TextOf(field *displaymodel.DisplayTree, markdown *string) {
	if markdown == nil {
		return
	}
	r.Text(field, *markdown)
}

func (r *Reader) TextExact(field *displaymodel.DisplayTree, exact **bool, markdown string) {
	if r == nil || markdown == "" {
		return
	}
	slot := r.slotOf(markdown, r.mode)
	slot.fields = append(slot.fields, field)
	slot.exact = append(slot.exact, exact)
}

func (r *Reader) TextInto(assign func(json.RawMessage), markdown string) {
	if r == nil {
		return
	}
	r.Into(r.mode, assign, markdown)
}

func (r *Reader) Into(mode pmdoc.DisplayMode, assign func(json.RawMessage), markdown string) {
	if r == nil || markdown == "" {
		return
	}
	slot := r.slotOf(markdown, mode)
	slot.into = append(slot.into, assign)
}

func (r *Reader) slotOf(markdown string, mode pmdoc.DisplayMode) *readText {
	key := Key{Sum: pmdoc.TextSum(markdown), Mode: mode}
	if index, held := r.at[key]; held {
		return &r.Texts[index]
	}
	if r.at == nil {
		r.at = make(map[Key]int, 8)
	}
	r.at[key] = len(r.Texts)
	r.Texts = append(r.Texts, readText{text: markdown, key: key})
	return &r.Texts[len(r.Texts)-1]
}

func (r *Reader) Resolve() {
	r.resolve(r.storedTrees)
}

// ResolveInSnapshot reads the registered keys on the caller's connection. The savepoint keeps a
// failed cache lookup from ending the snapshot used by the rest of the response.
func (r *Reader) ResolveInSnapshot(tx pgx.Tx) {
	r.resolve(func(keys []Key) map[Key]json.RawMessage {
		var stored map[Key]json.RawMessage
		err := pgx.BeginFunc(r.ctx, tx, func(cache pgx.Tx) error {
			var err error
			stored, err = ReadKeysOn(r.ctx, cache, keys)
			return err
		})
		if err != nil {
			r.warnUnread("dispatch: read display trees in the caller's snapshot failed", len(keys), err)
			return nil
		}
		return stored
	})
}

func (r *Reader) resolve(readStored func([]Key) map[Key]json.RawMessage) {
	if r == nil || len(r.Texts) == 0 {
		return
	}
	var ask []Key
	for index := range r.Texts {
		slot := &r.Texts[index]
		if tree, held := pmdoc.HeldDisplayTree(slot.key.Sum, slot.key.Mode); held {
			slot.tree = tree
			continue
		}
		if ask == nil {
			ask = make([]Key, 0, len(r.Texts)-index)
		}
		ask = append(ask, slot.key)
	}
	missing := make([]int, 0, len(ask))
	if len(ask) > 0 {
		stored := readStored(ask)
		for index := range r.Texts {
			slot := &r.Texts[index]
			if slot.tree != nil {
				continue
			}
			if tree, held := stored[slot.key]; held {
				slot.tree = tree
				pmdoc.PutStoredDisplayTree(slot.key.Sum, slot.key.Mode, tree)
				continue
			}
			missing = append(missing, index)
		}
	}
	buildEach(len(missing), func(at int) {
		slot := &r.Texts[missing[at]]
		slot.tree = Build(slot.key.Sum, slot.text, slot.key.Mode)
	})
	var judged []int
	for index := range r.Texts {
		slot := &r.Texts[index]
		if len(slot.exact) == 0 || slot.tree == nil {
			continue
		}
		if exact, held := pmdoc.HeldDisplayExact(slot.key.Sum); held {
			slot.verdict = exact
			continue
		}
		judged = append(judged, index)
	}
	buildEach(len(judged), func(at int) {
		slot := &r.Texts[judged[at]]
		slot.verdict = judgedExact(slot.key.Sum, slot.text)
	})
	for index := range r.Texts {
		slot := &r.Texts[index]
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
	}
	r.storeOf(missing)
}

func (r *Reader) storedTrees(keys []Key) map[Key]json.RawMessage {
	if r.primed {
		return r.read
	}
	if r.later == nil || len(keys) == 0 || poolguard.HoldsPooledConnection(r.ctx) {
		return nil
	}
	read := For(r.store).ReadKeys
	if r.reads != nil {
		read = func(ctx context.Context, keys []Key) (map[Key]json.RawMessage, error) {
			return ReadKeysOn(ctx, r.reads, keys)
		}
	}
	stored, err := read(connwait.Apart(r.ctx), keys)
	if err != nil {
		r.warnUnread("dispatch: read display trees failed", len(keys), err)
		return nil
	}
	return stored
}

func (r *Reader) warnUnread(message string, texts int, err error) {
	if !accesslog.ClientEnded(r.ctx) {
		slog.Warn(message, "texts", texts, "error", err)
	}
}

func (r *Reader) storeOf(missing []int) {
	if r.later == nil || len(missing) == 0 || !Storable(r.ctx) {
		return
	}
	built := make([]ModeTree, 0, len(missing))
	for _, index := range missing {
		slot := &r.Texts[index]
		if slot.tree == nil {
			continue
		}
		built = append(built, ModeTree{Key: slot.key, Tree: slot.tree})
	}
	if len(built) == 0 {
		return
	}
	r.later(r.ctx, func(ctx context.Context, table Table) error {
		return table.StoreModeTrees(ctx, built)
	}, "texts", len(built))
}

func Storable(ctx context.Context) bool {
	if poolguard.HoldsPooledConnection(ctx) {
		return false
	}
	_, atCut := asof.CutFrom(ctx)
	return !atCut
}
