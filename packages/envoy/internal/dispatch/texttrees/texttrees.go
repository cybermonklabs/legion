// Package texttrees stores the display tree of a stored text in text_trees. For document texts
// it also stores the tree's source ranges in text_tree_sources. The two tables use the same key.
//
// A row is keyed by the text's sum, the display mode it was read in and the display parser
// version. The migration names the two modes there were when it shipped, 0 for pmdoc.DisplayLatest
// and 1 for pmdoc.DisplayVersion, and is never edited; mode 2 is pmdoc.DisplayBody, the reading of
// a comment's, a message's, a broadcast's or a reply's body, which drops the HTML comments the
// latest mode keeps for a document. The column is a smallint with no check on its value, so the
// third mode needed no migration: a body's row is simply a row of mode 2.
//
// It is a package of its own, depending on store, pmdoc and model and on nothing else of the
// server, because neither of the two packages that write stored texts can own it: api and docs
// both write them, and docs cannot import api. Everything either of them needs is here, so a
// third writer - the architecture importer is one - reaches the table the same way, and the one
// walk of an ask's stored texts that every path touching one must agree with lives here too
// (VisitAskTexts).
package texttrees

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Table reads and writes the stored display trees and sources over one connection pool. It is a
// value, not a pointer: a caller holds a pool already and builds one of these where it needs it.
type Table struct {
	pool *store.Pool
}

// New is the table over pool. A nil pool - a server built with no database, which every route
// refuses anyway - answers errNoPool from every method rather than panicking: storing a tree is
// never allowed to fail the write it belongs to.
func New(pool *store.Pool) Table { return Table{pool: pool} }

// For is the table over the pool of st, the store a server or a service was built with, and over
// no pool at all where that store is nil - a test builds one, and every route of it refuses
// anyway - so a caller unwraps no pool of its own and a nil store costs a refusal rather than a
// panic.
func For(st *store.Store) Table {
	if st == nil {
		return Table{}
	}
	return New(st.Pool)
}

// errNoPool is every method's answer on a table with no pool behind it.
var errNoPool = errors.New("texttrees: no database pool")

// Key is a row's key at this build's parser version: the text's sum and the display mode it was
// read in.
type Key struct {
	Sum  [32]byte
	Mode pmdoc.DisplayMode
}

// ModeTree is one text's display tree ready to store: its key - the sum the row is keyed by
// (pmdoc.TextSum) and the display mode it was read in - and the bytes of the reading. A caller
// that has just read a text for display holds all three already - a read fills its answer's
// fields from them - so it stores them as they stand (Table.StoreModeTrees) rather than handing
// the text back to be hashed and looked up again.
type ModeTree struct {
	Key
	Tree json.RawMessage
}

// ModeSources is one text's encoded display sources. A caller that also built a tree may pass
// it in Tree to store both in the same statement.
type ModeSources struct {
	Key
	Sources []byte
	Tree    json.RawMessage
}

// ModeText is a text paired with the display mode it is read and stored in (Table.StoreModes,
// StoreModesFor).
type ModeText struct {
	Mode pmdoc.DisplayMode
	Text string
}

// ModeOfKind is the display mode the stored text of a row of kind is read in, and so the mode its
// tree is stored in; a cut of such a text - a search hit's snippet, a first line - is read in the
// mode of the text it was cut from. kind is the row's kind as the server names it: "comment" (an
// ask's reply among them), "message", "broadcast", "ask" and the rest.
//
// A comment's, a message's and a broadcast's body is read in the body mode (pmdoc.DisplayBody),
// which draws an HTML comment as nothing - the `<!-- legion: … -->` footer an agent appends to
// what it posts among them - as the browser draws one in a body it parses itself. Every other kind
// keeps the latest mode (pmdoc.DisplayLatest), which keeps the comment as a document holds it.
func ModeOfKind(kind string) pmdoc.DisplayMode {
	switch kind {
	case "comment", "message", "broadcast":
		return pmdoc.DisplayBody
	}
	return pmdoc.DisplayLatest
}

// StoreFor stores the display trees of texts read in mode through st's pool, under the one policy
// every path that writes a stored text keeps (api's storeDisplayTrees and storeBodyDisplayTrees,
// docs' storeVersionTrees, architecture's storeComponentTrees): the store stands behind that
// write's own commit, never inside its transaction, and what it answers is logged by its caller
// under a subject of that caller's and changes no answer, because a tree that cannot be stored
// costs a later reader a markdown read and nothing more.
//
// It stores nothing and answers nil in the two cases that are no failure. There is no text to
// store; or the caller still holds a pooled connection, where taking a second one is the
// deadlock store.ErrNestedAcquire refuses, and work this optional asks rather than being
// refused, which would log the refusal's stack in a path that is working as intended.
//
// A nil store - one a test builds with no database - answers errNoPool, as a nil pool does.
func StoreFor(ctx context.Context, st *store.Store, mode pmdoc.DisplayMode, texts ...string) error {
	if len(texts) == 0 || store.HoldsPooledConnection(ctx) {
		return nil
	}
	return For(st).Store(ctx, mode, texts...)
}

// StoreModesFor is StoreFor for a batch whose texts span more than one display mode, storing
// every row in one statement (Table.StoreModes).
func StoreModesFor(ctx context.Context, st *store.Store, texts []ModeText) error {
	if len(texts) == 0 || store.HoldsPooledConnection(ctx) {
		return nil
	}
	return For(st).StoreModes(ctx, texts)
}

// Store reads each of texts for display in mode and stores the trees (StoreModeTrees).
//
// An empty text has no tree (pmdoc.DisplayJSON) and no row, and neither has one whose encoding
// failed: a reader shown no tree falls back to the markdown beside it, exactly as it does for a
// text no row holds yet.
func (t Table) Store(ctx context.Context, mode pmdoc.DisplayMode, texts ...string) error {
	if t.pool == nil {
		return errNoPool
	}
	trees := make([]ModeTree, 0, len(texts))
	for _, text := range texts {
		trees = appendStoredTree(trees, text, mode)
	}
	return t.StoreModeTrees(ctx, trees)
}

// StoreDocumentTexts stores the latest-mode display tree and its sources for each document text.
// It takes both from the display caches where they hold them, and otherwise reads the text once,
// without adding to the caches or counting a build (pmdoc.DisplayTreeWithSourcesToStore). Empty
// texts and duplicate keys need no reading.
func (t Table) StoreDocumentTexts(ctx context.Context, texts ...string) error {
	if t.pool == nil {
		return errNoPool
	}
	const mode = pmdoc.DisplayLatest
	batch := newSourceWriteBatch(len(texts))
	seen := make(map[[32]byte]struct{}, len(texts))
	for _, text := range texts {
		if text == "" {
			continue
		}
		sum := pmdoc.TextSum(text)
		if _, repeated := seen[sum]; repeated {
			continue
		}
		seen[sum] = struct{}{}

		tree, _, encoded := pmdoc.DisplayTreeWithSourcesToStore(sum, text, mode)
		if len(tree) == 0 {
			continue
		}
		batch.add(Key{Sum: sum, Mode: mode}, encoded, tree)
	}
	return t.storeSourceBatch(ctx, batch)
}

// StoreModes reads each of texts in its own mode and stores the trees in one statement
// (StoreModeTrees).
func (t Table) StoreModes(ctx context.Context, texts []ModeText) error {
	if t.pool == nil {
		return errNoPool
	}
	trees := make([]ModeTree, 0, len(texts))
	for _, text := range texts {
		trees = appendStoredTree(trees, text.Text, text.Mode)
	}
	return t.StoreModeTrees(ctx, trees)
}

func appendStoredTree(trees []ModeTree, text string, mode pmdoc.DisplayMode) []ModeTree {
	tree := pmdoc.DisplayTreeToStore(text, mode)
	if tree == nil {
		return trees
	}
	return append(trees, ModeTree{Key: Key{Sum: pmdoc.TextSum(text), Mode: mode}, Tree: tree})
}

// StoreModeTrees stores each of trees, keyed by its sum, the mode it was read in and the display
// parser version this process runs at (pmdoc.DisplayTreeVersionNow). A text whose tree is
// already stored keeps the stored one: the key is the reading, so two rows for one key would
// hold the same bytes.
//
// The whole batch is one statement, whatever modes it spans. A request that writes several
// texts - an ask's question and every option's label and description - stores them in one round
// trip, and a tree repeated among them is sent once. A tree with no bytes is no reading and is
// left out.
//
// The statement inserts its rows in the order of their keys, the sum and then the mode, which is
// the primary key's order, whatever order trees holds. Two stores of overlapping texts run at once
// wherever two callers store them - a read's store of what it read (api's
// displayTreeReader.storeOf) beside a write's store of what it committed, two reads of one page,
// the background fill beside either - and an insert that meets a key the other has inserted and
// not yet committed waits for that one to end. Taken in two orders, each could hold a key the
// other waits for, which Postgres ends by killing one of them (40P01); in one order, a store
// waiting at a key holds only lower ones, and the store it waits for, already past that key, waits
// only at higher ones, so neither waits on the other in a cycle
// (TestOverlappingStoresInOppositeOrdersBothLand).
func (t Table) StoreModeTrees(ctx context.Context, trees []ModeTree) error {
	if t.pool == nil {
		return errNoPool
	}
	batch := newModeWriteBatch(len(trees))
	seen := make(map[Key]struct{}, len(trees))
	for _, tree := range trees {
		if len(tree.Tree) == 0 {
			continue
		}
		if _, repeated := seen[tree.Key]; repeated {
			continue
		}
		seen[tree.Key] = struct{}{}
		batch.add(tree.Key, tree.Tree)
	}
	if len(batch.encoded) == 0 {
		return nil
	}
	if _, err := t.pool.Exec(ctx, `
		insert into text_trees (sum, mode, version, tree)
		select stored.sum, stored.mode, $1, stored.tree
		from unnest($2::bytea[], $3::smallint[], $4::bytea[]) as stored (sum, mode, tree)
		order by stored.sum, stored.mode
		on conflict do nothing
	`, pmdoc.DisplayTreeVersionNow(), batch.sums, batch.modes, batch.encoded); err != nil {
		return fmt.Errorf("store %d display trees: %w", len(batch.encoded), err)
	}
	return nil
}

// StoreModeSources stores the encoded sources in one statement, keeping any row already stored
// for the same key. Empty source encodings are ignored. If a row also carries a display tree,
// the same statement stores it. Both inserts take rows in key order, as StoreModeTrees does.
func (t Table) StoreModeSources(ctx context.Context, sources []ModeSources) error {
	if t.pool == nil {
		return errNoPool
	}
	batch := newSourceWriteBatch(len(sources))
	seen := make(map[Key]struct{}, len(sources))
	for _, row := range sources {
		if len(row.Sources) == 0 {
			continue
		}
		if _, repeated := seen[row.Key]; repeated {
			continue
		}
		seen[row.Key] = struct{}{}
		batch.add(row.Key, row.Sources, row.Tree)
	}
	return t.storeSourceBatch(ctx, batch)
}

type batchKeys struct {
	sums  [][]byte
	modes []int16
}

func newBatchKeys(size int) batchKeys {
	return batchKeys{
		sums:  make([][]byte, 0, size),
		modes: make([]int16, 0, size),
	}
}

func (k *batchKeys) addKey(key Key) {
	k.sums = append(k.sums, key.Sum[:])
	k.modes = append(k.modes, int16(key.Mode))
}

type modeWriteBatch struct {
	batchKeys
	encoded [][]byte
}

func newModeWriteBatch(size int) modeWriteBatch {
	return modeWriteBatch{
		batchKeys: newBatchKeys(size),
		encoded:   make([][]byte, 0, size),
	}
}

func (b *modeWriteBatch) add(key Key, encoded []byte) {
	b.addKey(key)
	b.encoded = append(b.encoded, encoded)
}

// sourceWriteBatch is a batch of source rows (storeSourceBatch): each row's key, its encoded
// sources and the display tree stored beside them, nil where the row stores none. The statement
// unnests the four arrays side by side, and Postgres pads a shorter array with nulls, so a row is
// only ever added whole (add).
type sourceWriteBatch struct {
	batchKeys
	sources [][]byte
	trees   [][]byte
}

func newSourceWriteBatch(size int) sourceWriteBatch {
	return sourceWriteBatch{
		batchKeys: newBatchKeys(size),
		sources:   make([][]byte, 0, size),
		trees:     make([][]byte, 0, size),
	}
}

func (b *sourceWriteBatch) add(key Key, sources, tree []byte) {
	if len(tree) == 0 {
		tree = nil // a tree of no bytes is no tree, which the statement leaves unstored
	}
	b.addKey(key)
	b.sources = append(b.sources, sources)
	b.trees = append(b.trees, tree)
}

// storeTreesAndSources stores each source row of a batch, and the tree beside it in text_trees
// where the row carries one.
const storeTreesAndSources = `
	with stored as (
		select * from unnest($2::bytea[], $3::smallint[], $4::bytea[], $5::bytea[])
			as rows (sum, mode, sources, tree)
	), trees as (
		insert into text_trees (sum, mode, version, tree)
		select stored.sum, stored.mode, $1, stored.tree
		from stored where stored.tree is not null
		order by stored.sum, stored.mode
		on conflict do nothing
	)
	insert into text_tree_sources (sum, mode, version, sources)
	select stored.sum, stored.mode, $1, stored.sources
	from stored
	order by stored.sum, stored.mode
	on conflict do nothing
`

func (t Table) storeSourceBatch(ctx context.Context, batch sourceWriteBatch) error {
	if len(batch.sources) == 0 {
		return nil
	}
	if _, err := t.pool.Exec(ctx, storeTreesAndSources, pmdoc.DisplayTreeVersionNow(), batch.sums, batch.modes, batch.sources, batch.trees); err != nil {
		return fmt.Errorf("store %d display sources: %w", len(batch.sources), err)
	}
	return nil
}

// ReadKeys reads the stored trees for the exact keys in one statement. It looks up each
// distinct (sum, mode) pair at the current display parser version. A key with no matching
// row is absent from the result, so the caller reads that text for display itself.
func (t Table) ReadKeys(ctx context.Context, keys []Key) (map[Key]json.RawMessage, error) {
	return readModeKeys[json.RawMessage](ctx, t.pool, keys, `
		select candidate.sum, candidate.mode, candidate.tree
		from (
			select sum, mode, tree
			from text_trees
			where version = $1 and mode = any($3::smallint[]) and sum = any($2::bytea[])
			offset 0
		) as candidate
		where exists (
			select 1
			from unnest($2::bytea[], $3::smallint[]) as requested (sum, mode)
			where requested.sum = candidate.sum and requested.mode = candidate.mode
		)
	`, "display tree")
}

// ReadSourceKeys reads the encoded display sources for the given keys at this build's parser
// version. Like ReadKeys it reads all modes in one query and omits missing keys.
func (t Table) ReadSourceKeys(ctx context.Context, keys []Key) (map[Key][]byte, error) {
	return readModeKeys[[]byte](ctx, t.pool, keys, `
		select candidate.sum, candidate.mode, candidate.sources
		from (
			select sum, mode, sources
			from text_tree_sources
			where version = $1 and mode = any($3::smallint[]) and sum = any($2::bytea[])
			offset 0
		) as candidate
		where exists (
			select 1
			from unnest($2::bytea[], $3::smallint[]) as requested (sum, mode)
			where requested.sum = candidate.sum and requested.mode = candidate.mode
		)
	`, "display source")
}

func readModeKeys[T ~[]byte](ctx context.Context, pool *store.Pool, keys []Key, query, value string) (map[Key]T, error) {
	if pool == nil {
		return nil, errNoPool
	}
	if len(keys) == 0 {
		return nil, nil
	}
	sums := make([][]byte, 0, len(keys))
	modes := make([]int16, 0, len(keys))
	seen := make(map[Key]struct{}, len(keys))
	for index := range keys {
		key := &keys[index]
		mode := int16(key.Mode)
		// A mode outside the column's range has no row. Do not look up its truncated value.
		if pmdoc.DisplayMode(mode) != key.Mode {
			continue
		}
		if _, repeated := seen[*key]; repeated {
			continue
		}
		seen[*key] = struct{}{}
		sums = append(sums, key.Sum[:])
		modes = append(modes, mode)
	}
	// OFFSET 0 keeps each scalar-array scan separate from the exact pair match, so PostgreSQL
	// can use a bitmap scan rather than probing the table once per requested key.
	rows, err := pool.Query(ctx, query, pmdoc.DisplayTreeVersionNow(), sums, modes)
	if err != nil {
		return nil, fmt.Errorf("read %d %ss: %w", len(keys), value, err)
	}
	defer rows.Close()
	stored := make(map[Key]T, len(seen))
	for rows.Next() {
		var sum pgtype.DriverBytes
		var mode int16
		// The driver's bytes last only until the next row. Copy by append so the slice's
		// capacity, which the display caches charge, includes the runtime's rounding.
		var encoded pgtype.DriverBytes
		if err := rows.Scan(&sum, &mode, &encoded); err != nil {
			return nil, fmt.Errorf("read a stored %s: %w", value, err)
		}
		// The match guarantees that the stored sum equals a 32-byte input sum.
		key := Key{Sum: [32]byte(sum), Mode: pmdoc.DisplayMode(mode)}
		stored[key] = append(T(nil), encoded...)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read %d %ss: %w", len(keys), value, err)
	}
	return stored, nil
}
