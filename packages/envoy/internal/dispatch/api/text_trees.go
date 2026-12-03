package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// storeDisplayTrees stores the display tree of every text a committed write stored, so a read of
// that text copies the stored bytes instead of reading the markdown again (texttrees). Every call
// stands right after the write's own commit, in the request that made it and before its response:
// never inside the transaction, because a tree that cannot be stored must never fail the write,
// and the read makes it then exactly as it does for a text whose row is not written yet.
//
// A failure is logged under subject - the issue, or the id of the row the texts were written for -
// and changes no answer. Nothing else is reported: the answer a reader is given is the same either
// way.
//
// It stores the latest mode, which is what a reader of an ask, a priority's description, a review's
// reason, a result's observed text or a document's head is shown. A comment's, a message's, a
// broadcast's or a reply's body is read in the body mode, which drops the HTML comments the latest
// mode keeps for a document (pmdoc.DisplayBody), so its writer stores that mode instead
// (storeBodyDisplayTrees): a body's row in the latest mode is a row no reader asks for. A past
// version is read in the version mode, which no write produces, so its tree is stored by the first
// read of it (getArtifactVersion) and by nothing else.
//
// The store itself is texttrees.StoreFor, the one policy every path that writes a stored text
// keeps, which is also why a caller still holding a pooled connection stores nothing. It runs on
// the store ctx names (workStore): a request's own pool, or the background pool for background
// work that runs through this server.
func (s *server) storeDisplayTrees(ctx context.Context, subject string, texts ...string) {
	s.storeDisplayTreesIn(ctx, pmdoc.DisplayLatest, subject, texts...)
}

// storeBodyDisplayTrees is storeDisplayTrees for the bodies a committed write stored - a comment's,
// a reply's, a message's or a broadcast's - each stored in the body mode a reader of it is shown
// (pmdoc.DisplayBody, displayTreeReader.body).
func (s *server) storeBodyDisplayTrees(ctx context.Context, subject string, bodies ...string) {
	s.storeDisplayTreesIn(ctx, pmdoc.DisplayBody, subject, bodies...)
}

// storeDisplayTreesIn is the store both of those make, of texts read in mode. The mode is logged
// beside the subject, since one write can store two modes' rows and only one of them fail.
func (s *server) storeDisplayTreesIn(ctx context.Context, mode pmdoc.DisplayMode, subject string, texts ...string) {
	if err := texttrees.StoreFor(ctx, s.workStore(ctx), mode, texts...); err != nil {
		slog.Warn("dispatch: store display trees failed", "subject", subject, "mode", int(mode), "error", err)
	}
}

// displayTreeReader is one request's reading of the display trees its answer carries: every
// route that shows a stored text's tree has one, and no route reads a text for display on its
// own account.
//
// A request's shaping registers each tree field it is about to fill beside the text that fills
// it (text, textOf, textInto, and body or textIn for a text read in a mode of its own), hashing
// that text once; resolve then runs one query for all of the (mode, sum) pairs the process does
// not already hold, fills every registered field - from the stored bytes where the table had them
// and from a reading of the markdown where it did not - and starts the store of what was read:
//
//	reader := s.readDisplayTrees(r.Context(), trees)
//	rows := shapedComments(comments, reader)
//	reader.resolve()
//	WriteJSON(w, http.StatusOK, rows)
//
// resolve fills every field where it stands, so every line after it reads a filled tree. The
// store it starts is no part of the request's own work: it runs on a goroutine of the server's
// background work, beside the rest of the request, so no reader ever waits for an INSERT of a
// tree that is the next reader's saving and not its own (storeOf). A store that fails has
// changed no answer.
//
// A caller that asked for no tree has no reader at all: every method below answers at once on a
// nil receiver, so a route shapes its rows the one way whether or not the header was sent, and
// neither reads the table nor writes to it when it was not.
//
// Only a stored text is registered. A cut or a piece of one - the snippet a search hit carries,
// an edge's excerpt, an Inbox row's subject, an ambiguous id's candidate first line, a string
// inside a handoff's body - is a part of a longer stored text, which nothing stores a row for:
// it is read where it stands, the snippet by pmdoc.DisplaySnippetJSON and the rest through a
// reader that reads no row and stores none (builtDisplayTrees), since registering it here would
// ask the table for a text no writer stores and store a row no reader takes.
//
// Each text is registered in the mode its reader is shown it in, and one request can hold two: a
// reply's body is read in the body mode (body) and the excerpt of the ask's part it replies to in
// the latest one (textIn, newReplyBlockRead). A slot is a text in one mode, since one text's two
// readings are two trees and two rows.
type displayTreeReader struct {
	// server is the server whose table the trees are read from and stored to, and nil for a
	// reader that reads every text for display itself: a write's own response, which answers the
	// text it has just stored the tree of, a live frame, which has no request behind it, and the
	// cuts and pieces of a stored text a read answers (builtDisplayTrees).
	server *server
	ctx    context.Context
	// mode is the reading a text registered with text, textOf, textExact or textInto is read in:
	// the latest one, or a past version's (readVersionDisplayTrees). A text registered with body,
	// textIn or into is read in the mode that names instead, whatever this is.
	mode pmdoc.DisplayMode
	// texts and at are the request's registrations. A request registers its texts on one
	// goroutine - the one that shapes its answer, which is also the one that resolves them -
	// so a shaper that fans out gathers its parts before it registers them or calls resolve.
	texts []readDisplayText
	at    map[texttrees.Key]int
}

// readDisplayText is one distinct text of a request in one mode, the fields its tree fills, and
// that tree once resolve has it. A text registered twice in one mode - one body quoted in two rows
// - is one of these, so it is asked for once and read once.
type readDisplayText struct {
	text   string
	key    texttrees.Key
	tree   json.RawMessage
	fields []*model.DisplayTree
	into   []func(json.RawMessage)
	// exact are the fields told whether Parse takes text whole (textExact), and verdict is that
	// answer once resolve has it.
	exact   []**bool
	verdict bool
}

// readDisplayTrees is the reader of a request that answers stored texts in the latest mode - an
// ask's texts, a document's head, a review's reason and every other stored text but a body - and
// each body it registers (body) in the body mode, which is the mode every write stores each of
// those in. trees is what the caller asked for (wantsDisplayTrees), a false answering no reader
// at all.
func (s *server) readDisplayTrees(ctx context.Context, trees bool) *displayTreeReader {
	return s.readDisplayTreesIn(ctx, pmdoc.DisplayLatest, trees)
}

// readVersionDisplayTrees is readDisplayTrees for a past version's text, which is read in the
// version mode because the attributes the server wrote into that text are part of what the
// version said. No write stores that mode, so the first read of a version stores its tree and
// every later read of it copies those bytes - the one place a read, rather than a write, is
// where a tree first reaches the table.
func (s *server) readVersionDisplayTrees(ctx context.Context, trees bool) *displayTreeReader {
	return s.readDisplayTreesIn(ctx, pmdoc.DisplayVersion, trees)
}

// readDisplayTreesIn is the reader of a request that registers its texts in mode and its bodies in
// the body mode, or no reader at all where trees is false.
func (s *server) readDisplayTreesIn(ctx context.Context, mode pmdoc.DisplayMode, trees bool) *displayTreeReader {
	if !trees {
		return nil
	}
	return &displayTreeReader{server: s, ctx: ctx, mode: mode}
}

// builtDisplayTrees is the reader of an answer whose texts are read where they stand: a write's
// own response, which carries the text the request has just written and stored the tree of, a
// live frame, which is no request, and the cuts and pieces of a stored text a read answers (an
// edge's excerpt, an Inbox row's subject, a candidate's first line, a handoff's fields), which no
// writer stores. It reads no row and stores none - for a write, the write beside it does both -
// and is the same reader otherwise, so one shaping serves a read and a write alike: a write of a
// body answers the body mode's tree the write stored, a write of any other text the latest mode's.
func builtDisplayTrees(trees bool) *displayTreeReader {
	if !trees {
		return nil
	}
	return &displayTreeReader{mode: pmdoc.DisplayLatest}
}

// text registers field as the tree of markdown in the reader's mode, to be filled by resolve. An
// empty text has no tree and no row (pmdoc.DisplayJSON), so it is neither asked for nor read: its
// field stays nil, which is the field left out of the answer.
//
// field must stand where it will still stand when resolve runs - a row of a slice the shaping no
// longer appends to, or a value on the heap - because what is filled is the field this points
// at and not a copy of it.
func (r *displayTreeReader) text(field *model.DisplayTree, markdown string) {
	if r == nil {
		return
	}
	r.textIn(r.mode, field, markdown)
}

// body is text for a comment's, a message's, a broadcast's or a reply's body, which is read in
// the body mode (pmdoc.DisplayBody): the HTML comments a document keeps - the `<!-- legion: … -->`
// footer an agent appends among them - draw as nothing in a body, as the browser draws them when
// it parses one itself. Every writer of a body stores that mode's tree (storeBodyDisplayTrees),
// so this is the row a read of it finds.
func (r *displayTreeReader) body(field *model.DisplayTree, markdown string) {
	r.textIn(pmdoc.DisplayBody, field, markdown)
}

// textIn is text in mode rather than the reader's own, for a text read in the mode of the row it
// was cut from (texttrees.ModeOfKind): one list can hold the head of a comment's body beside the
// head of an ask's question.
func (r *displayTreeReader) textIn(mode pmdoc.DisplayMode, field *model.DisplayTree, markdown string) {
	if r == nil || markdown == "" {
		return
	}
	slot := r.slotOf(markdown, mode)
	slot.fields = append(slot.fields, field)
}

// textOf is text for a text a row may not hold at all.
func (r *displayTreeReader) textOf(field *model.DisplayTree, markdown *string) {
	if markdown == nil {
		return
	}
	r.text(field, *markdown)
}

// textExact is text for a text a reader may edit, whose answer also says whether Parse takes it
// whole (pmdoc.DisplayExact): resolve points exact at that verdict where it fills field, and
// leaves it nil - out of the answer - where the text has no tree. The verdict is what tells the
// dashboard whether a writer's editor may be filled from the markdown or must show the tree
// read-only: a tree Parse did not take whole, written back, writes its reading over the text.
// It says nothing more of the tree, which resets the attributes the server owns either way.
// exact must stand where field does, for the reason text gives.
func (r *displayTreeReader) textExact(field *model.DisplayTree, exact **bool, markdown string) {
	if r == nil || markdown == "" {
		return
	}
	slot := r.slotOf(markdown, r.mode)
	slot.fields = append(slot.fields, field)
	slot.exact = append(slot.exact, exact)
}

// textInto registers assign to be given the tree of markdown in the reader's mode, for a tree
// that stands somewhere no field can be pointed at: an event's trees are a map keyed by the
// payload path, whose values have no address. assign is called once, by resolve, and never for a
// text with no tree.
func (r *displayTreeReader) textInto(assign func(json.RawMessage), markdown string) {
	if r == nil {
		return
	}
	r.into(r.mode, assign, markdown)
}

// into is textInto in mode rather than the reader's own: it registers nothing on a nil reader or
// for an empty text, which has no tree, and otherwise passes the tree read in mode to assign once,
// when resolve runs.
func (r *displayTreeReader) into(mode pmdoc.DisplayMode, assign func(json.RawMessage), markdown string) {
	if r == nil || markdown == "" {
		return
	}
	slot := r.slotOf(markdown, mode)
	slot.into = append(slot.into, assign)
}

// slotOf is markdown's own slot in mode, made on its first registration in that mode. The pointer
// is used before the next registration can move the slice.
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

// resolve fills every registered field and starts the store of the texts the table held no tree
// for, which runs on a goroutine of its own, beside the rest of the request (storeOf).
//
// It is three steps over the texts registered, each of them once over the whole request:
//
//   - The trees this process already holds are taken from its display cache, by the sum the text
//     was registered under and the mode it was registered in (pmdoc.HeldDisplayTree). One new
//     comment moves both lists' validators, so the read after a write is this case and not the
//     restart: 199 of the 200 bodies of a feed are where the comment list left them. Such a text
//     is neither asked for nor stored, which costs this read learning whether the table holds its
//     row - a tree this process built and failed to store waits for the fill pass (texttreefill)
//     or a restart - and saves it the only query it would otherwise make.
//   - The rest are one query, however many texts or modes the answer carries: a comment list of
//     two hundred bodies after a restart is one round trip, and a list of comments that reply to
//     document blocks is one round trip too, bodies and excerpts together. What the table answers
//     is put in the display cache as well as into the fields, so the next request for the same
//     text asks nothing.
//   - What the table did not hold is read for display in its own mode, on as many processors as
//     the process may use, exactly as every read did before there was a table, and stored
//     afterwards in that mode on a connection of its own and outside any transaction of the
//     caller's.
//
// A text registered with textExact is then judged, where it has a tree: whether Parse takes it
// whole (pmdoc.DisplayExact). A verdict this process holds already is taken here, by the sum the
// text was registered under (pmdoc.HeldDisplayExact), as a held tree is; the rest are judged on as
// many processors as the builds, each text once however many requests ask for it at the same
// moment (judgedDisplayExact). The verdict is kept by the text's sum, however its tree reached
// this read, so a text is parsed to judge it only while this process holds no verdict of it, and
// a list read again parses nothing.
//
// A caller still holding a pooled connection reads nothing from the table and stores nothing: a
// document load and a compaction shape their answers inside read-only transactions
// (docs/persistence.go, docs/compaction.go), and a second connection taken while one is held is
// the deadlock store.ErrNestedAcquire refuses. The reader then builds every tree, which is the
// one thing it is always allowed to fall back to. A failed query costs the same and no answer.
func (r *displayTreeReader) resolve() {
	if r == nil || len(r.texts) == 0 {
		return
	}
	// ask holds the (sum, mode) keys this process does not already hold, so every mode the request
	// missed is read from text_trees in one query.
	var ask []texttrees.Key
	for index := range r.texts {
		slot := &r.texts[index]
		if tree, held := pmdoc.HeldDisplayTree(slot.key.Sum, slot.key.Mode); held {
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
				pmdoc.PutStoredDisplayTree(slot.key.Sum, slot.key.Mode, tree)
				continue
			}
			missing = append(missing, index)
		}
	}
	buildDisplayTrees(len(missing), func(at int) {
		slot := &r.texts[missing[at]]
		slot.tree = builtDisplayTree(slot.key.Sum, slot.text, slot.key.Mode)
	})
	var judged []int
	for index := range r.texts {
		slot := &r.texts[index]
		if len(slot.exact) == 0 || slot.tree == nil {
			continue
		}
		if exact, held := pmdoc.HeldDisplayExact(slot.key.Sum); held {
			slot.verdict = exact
			continue
		}
		judged = append(judged, index)
	}
	buildDisplayTrees(len(judged), func(at int) {
		slot := &r.texts[judged[at]]
		slot.verdict = judgedDisplayExact(slot.key.Sum, slot.text)
	})
	for index := range r.texts {
		slot := &r.texts[index]
		if slot.tree == nil {
			continue
		}
		for _, field := range slot.fields {
			*field = model.DisplayTree(slot.tree)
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

// storedTrees is the table's tree of each (sum, mode) key in keys, and nothing at all where there
// is no table to ask, where a connection of the caller's is already held, or where the query
// failed - each of which leaves every text to be read for display, as it was before there was a
// table.
func (r *displayTreeReader) storedTrees(keys []texttrees.Key) map[texttrees.Key]json.RawMessage {
	if r.server == nil || len(keys) == 0 || store.HoldsPooledConnection(r.ctx) {
		return nil
	}
	stored, err := texttrees.For(r.server.deps.Store).ReadKeys(r.ctx, keys)
	if err != nil {
		slog.Warn("dispatch: read display trees failed", "texts", len(keys), "error", err)
		return nil
	}
	return stored
}

// storeOf is the store of the trees the request read for itself, each in the mode it was read in
// and all of them in one statement (texttrees.Table.StoreModeTrees), and nothing at all for a
// reader that reads no table, that missed on nothing, or that holds a pooled connection of its
// own. The trees are stored as they were read: the texts are neither hashed nor read a second
// time.
//
// The store is never the request's own work: it is a goroutine of the server's background work
// (backgroundWork.goDetached), which runs beside the rest of the request and which shutdown
// waits for as it waits for a broadcast's delivery. Run on the request's own goroutine it would
// be an INSERT a cold reader with misses waits out, after its answer is built and before it has
// every byte of it.
//
// It runs on the background pool and not the request pool (store.Pool.Background): it runs beside
// the request that started it, a request that still holds its own connection of the request pool
// or is about to take one again, so on the request pool one request would hold two. On the
// background pool it holds none of theirs, as every other piece of work a request leaves running
// behind it does (mentionSenderPool). A server with no background pool - one whose store cannot
// open it - stores nothing, which costs the next reader of these texts a reading and nothing else.
//
// Nothing waits for a store, so without a bound on how many run, each read that found trees
// missing would start one more goroutine, each waiting for one of the background pool's six
// connections ahead of the delivery sweep's resume workers, which are sized to hold half that
// pool (resumeWorkers), and of the mention sender's claims. A server runs at most half the
// background pool's connections of them at once (treeStores), and the store of a read that finds
// that many running is skipped: a skipped store costs the next reader of those texts a reading. A
// read of the texts a store is already storing starts none.
//
// It runs on the request's context detached from its cancellation and its line (detachedFrom), since
// a reader who goes away must not leave the saving to the next one, and bounded by
// storeTreesTimeout, which is what bounds it once cancellation no longer does. The hold mark is
// the goroutine's own (store.ForConcurrentWorker), as the fill's connections are marked and as
// every other detached run of this server is: the request's mark is still in use when the
// handler returns - keyedWrites settles the Idempotency-Key on it - and the pool refuses a
// second connection under a mark that already holds one (store.ErrNestedAcquire).
//
// A caller still holding a pooled connection stores nothing, which is decided here, while that
// connection is still held: a document load and a compaction shape their answers inside
// read-only transactions (docs/persistence.go, docs/compaction.go), and the fresh mark the
// goroutine takes cannot see the connection those hold. A read at a cut stores nothing either:
// the store refuses each write under a cut (asof.Bind), and the present read stores the same
// trees, which are keyed by their text alone.
func (r *displayTreeReader) storeOf(missing []int) {
	if r.server == nil || len(missing) == 0 || store.HoldsPooledConnection(r.ctx) {
		return
	}
	if _, atCut := asof.CutFrom(r.ctx); atCut {
		return
	}
	built := make([]texttrees.ModeTree, 0, len(missing))
	for _, index := range missing {
		slot := &r.texts[index]
		if slot.tree == nil {
			continue
		}
		built = append(built, texttrees.ModeTree{Key: slot.key, Tree: slot.tree})
	}
	if len(built) == 0 {
		return
	}
	background, err := r.server.treeStorePool()
	if err != nil {
		slog.Warn("dispatch: store display trees failed", "mode", int(r.mode), "texts", len(built), "error", err)
		return
	}
	key := treeStoreKeyOf(built)
	if !r.server.treeStores.begin(key, background) {
		return
	}
	storing := store.ForConcurrentWorker(detachedFrom(r.ctx))
	r.server.detached.goDetached(func() {
		defer r.server.treeStores.end(key)
		ctx, cancel := context.WithTimeout(storing, storeTreesTimeout)
		defer cancel()
		if err := texttrees.New(background).StoreModeTrees(ctx, built); err != nil {
			// Nothing the request carried is named here. The subject a route had at hand was
			// the caller's own address on one of them (listMyAnswers), and a person's address
			// is not something a server log should hold; the count of texts and the error say
			// which store failed and why.
			slog.Warn("dispatch: store display trees failed", "texts", len(built), "error", err)
		}
	})
}

// treeStores is a server's bound on the stores of display trees its reads leave running behind
// them (storeOf), all of which go to its one store's background pool.
//
// At most limit run at once: half the background pool's connections, three of its six
// (store.Pool.Background), read off the pool itself as the delivery sweep's resume workers read
// theirs (halfThePool). Each store holds one connection at a time, so the stores together hold at
// most that half. The cap is the stores' own and keeps no share for anyone else: the sweep's
// workers, the record retries, the mention sender's claims and the background loops draw on the
// same pool, together they can want more connections than it has, and a store that finds it busy
// waits for one. A store that finds limit running is skipped rather than queued: the tree it would
// store is a saving for the next reader, who reads the text again where it is missing, and a queue
// of them would be an unbounded wait for that pool.
//
// One store runs for each set of texts at a time, keyed by the mode they were read in and the
// sorted sums of the texts (treeStoreKeyOf): readers of the same answer at once - a list a page
// and its neighbours read together after a restart - each find the same trees missing, and only
// the first stores them; the others store nothing and are not counted as skipped, since their
// trees are being stored. The zero value is ready to use.
type treeStores struct {
	mu sync.Mutex
	// limit is half the background pool's connections (halfThePool), read off the pool on the first
	// store.
	limit    int
	running  int
	inFlight map[treeStoreKey]struct{}
	// skipped is how many stores begin turned away because limit of them ran already.
	skipped int
}

// treeStoreKey names one store's set of trees (treeStoreKeyOf).
type treeStoreKey struct {
	// keys is the trees' keys, each its display mode and its sum, sorted and laid end to end.
	keys string
}

// treeStoreKeyOf is the key of a store of trees: each tree's key (texttrees.Key, the display mode
// it was read in and its sum), sorted, so two readers that found the same texts missing in any
// order name one store. It sorts trees, the store's own list, by key, which the store does not
// mind.
func treeStoreKeyOf(trees []texttrees.ModeTree) treeStoreKey {
	slices.SortFunc(trees, func(a, b texttrees.ModeTree) int {
		if order := cmp.Compare(a.Mode, b.Mode); order != 0 {
			return order
		}
		return bytes.Compare(a.Sum[:], b.Sum[:])
	})
	keys := make([]byte, 0, len(trees)*(8+len(texttrees.Key{}.Sum)))
	for _, tree := range trees {
		keys = binary.BigEndian.AppendUint64(keys, uint64(tree.Mode))
		keys = append(keys, tree.Sum[:]...)
	}
	return treeStoreKey{keys: string(keys)}
}

// begin answers whether the store keyed by key may start now, and counts it running where it may:
// false where a store of the same texts runs already, and false, counting it skipped, where half
// background's connections' worth of stores run already. A store that began ends with end.
func (t *treeStores) begin(key treeStoreKey, background *store.Pool) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, storing := t.inFlight[key]; storing {
		return false
	}
	if t.limit == 0 {
		t.limit = halfThePool(background)
	}
	if t.running >= t.limit {
		t.skipped++
		return false
	}
	if t.inFlight == nil {
		t.inFlight = make(map[treeStoreKey]struct{})
	}
	t.inFlight[key] = struct{}{}
	t.running++
	return true
}

// end is the end of a store that began (begin), whatever it answered.
func (t *treeStores) end(key treeStoreKey) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.inFlight, key)
	t.running--
}

// treeStorePool is the pool a read's own store of the trees it built runs on: the background
// pool, as every piece of work a request leaves behind it runs on (mentionSenderPool). A server
// built with no database has none, and its reads store nothing, as every route of it refuses
// anyway.
func (s *server) treeStorePool() (*store.Pool, error) {
	if s.deps.Store == nil || s.deps.Store.Pool == nil {
		return nil, errNoStoreForTrees
	}
	background, err := s.deps.Store.Pool.Background()
	if err != nil {
		return nil, fmt.Errorf("open the display trees' pool: %w", err)
	}
	return background, nil
}

// errNoStoreForTrees is a server with no database asked where to store the trees it read.
var errNoStoreForTrees = errors.New("no database pool for the display trees")

// storeTreesTimeout bounds the store of a read's own trees, which runs detached from the request
// that read them and so from every cancellation that would otherwise end it. It is generous
// because the work is one INSERT of a page's trees and the only cost of losing it is the next
// reader's reading, and it is bounded at all because shutdown waits for this goroutine.
const storeTreesTimeout = 30 * time.Second

// storeEventDisplayTrees stores the display trees of every stored text the published events carry
// in their payloads, keyed as every other tree is by the text and the mode it is read in: a
// comment's or a message's body in the body mode, every other text in the latest one. The event
// log and a live frame answer those trees by path (eventDisplayTrees), and an event carries texts
// no write of a stored text would ever store: an ask edit's payload holds the question and option
// labels it replaced, which no row holds any more, and those are read on every reading of the
// ask's history.
//
// The texts are found by the reader the event lists use (eventPayloadTexts), so what is stored is
// exactly what a read of those events answers, field for field and mode for mode.
//
// It runs after the broker has the events: a live socket's frame is a reader waiting, and it is
// not held for a write whose only effect is to save that reader's next read a markdown parse.
func (s *server) storeEventDisplayTrees(ctx context.Context, events []model.Event) {
	var texts []texttrees.ModeText
	var subject string
	for _, event := range events {
		texts = eventDisplayTexts(texts, event)
		if subject == "" && len(texts) > 0 {
			subject = event.Type + " " + strconv.FormatInt(event.ID, 10)
		}
	}
	if err := texttrees.StoreModesFor(ctx, s.deps.Store, texts); err != nil {
		slog.Warn("dispatch: store display trees failed", "subject", subject, "error", err)
	}
}

// eventDisplayTexts appends every stored text the events carry a tree for, found by the reader
// the shaping uses (eventPayloadTexts), so what the publish path stores is exactly what a read
// of those events answers, each text in the mode that reader names for it.
func eventDisplayTexts(texts []texttrees.ModeText, events ...model.Event) []texttrees.ModeText {
	for _, event := range events {
		eventPayloadTexts(event, func(_, text string, mode pmdoc.DisplayMode) {
			texts = append(texts, texttrees.ModeText{Mode: mode, Text: text})
		})
	}
	return texts
}
