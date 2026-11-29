// Package texttrees is the stored display tree of a stored text: the text_trees table, written by
// every path that stores a text and read by every path that answers one (migration
// 20261105121325).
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
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Table is the text_trees table over one connection pool. It is a value, not a pointer: a caller
// holds a pool already and builds one of these where it needs it, so no server has a field for it
// and no test has one to wire.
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

// Key is one row's key in text_trees at this build's parser version: the text's sum and the
// display mode it was read in.
type Key struct {
	Sum  [32]byte
	Mode pmdoc.DisplayMode
}

// Tree is one text's display tree ready to store: the sum the row is keyed by (pmdoc.TextSum)
// and the bytes of the reading. A caller that has just read a text for display holds both
// already - a read fills its answer's fields from them - so it stores them as they stand
// (Table.StoreTrees) rather than handing the text back to be hashed and looked up again.
type Tree struct {
	Sum  [32]byte
	Tree json.RawMessage
}

// ModeTree is Tree carrying its own display mode, so a caller whose batch spans more than one
// mode - a publish of events holding both latest-mode texts and body-mode bodies - stores every
// row in one statement (Table.StoreModeTrees).
type ModeTree struct {
	Key
	Tree json.RawMessage
}

// ModeText is a text paired with the display mode it is read and stored in (Table.StoreModes,
// StoreModesFor).
type ModeText struct {
	Mode pmdoc.DisplayMode
	Text string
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

// Store reads each of texts for display in mode and stores the trees (StoreTrees).
//
// An empty text has no tree (pmdoc.DisplayJSON) and no row, and neither has one whose encoding
// failed: a reader shown no tree falls back to the markdown beside it, exactly as it does for a
// text no row holds yet.
func (t Table) Store(ctx context.Context, mode pmdoc.DisplayMode, texts ...string) error {
	if t.pool == nil {
		return errNoPool
	}
	trees := make([]Tree, 0, len(texts))
	for _, text := range texts {
		tree := pmdoc.DisplayTreeToStore(text, mode)
		if tree == nil {
			continue
		}
		trees = append(trees, Tree{Sum: pmdoc.TextSum(text), Tree: tree})
	}
	return t.StoreTrees(ctx, mode, trees)
}

// StoreModes reads each of texts in its own mode and stores the trees in one statement
// (StoreModeTrees).
func (t Table) StoreModes(ctx context.Context, texts []ModeText) error {
	if t.pool == nil {
		return errNoPool
	}
	trees := make([]ModeTree, 0, len(texts))
	for _, text := range texts {
		tree := pmdoc.DisplayTreeToStore(text.Text, text.Mode)
		if tree == nil {
			continue
		}
		trees = append(trees, ModeTree{
			Key:  Key{Sum: pmdoc.TextSum(text.Text), Mode: text.Mode},
			Tree: tree,
		})
	}
	return t.StoreModeTrees(ctx, trees)
}

// StoreTrees stores each of trees, keyed by its sum, the mode it was read in and the display
// parser version this process runs at (pmdoc.DisplayTreeVersionNow). A text whose tree is
// already stored keeps the stored one: the key is the reading, so two rows for one key would
// hold the same bytes.
//
// The whole batch is one statement. A request that writes several texts - an ask's question and
// every option's label and description - stores them in one round trip, and a tree repeated
// among them is sent once. A tree with no bytes is no reading and is left out.
//
// The statement inserts its rows in the order of their sums, whatever order trees holds. Two
// stores of overlapping texts run at once wherever two callers store them - a read's store of
// what it read (api's displayTreeReader.storeOf) beside a write's store of what it committed,
// two reads of one page, the background fill beside either - and an insert that meets a sum
// the other has inserted and not yet committed waits for that one to end. Taken in two orders,
// each could hold a sum the other waits for, which Postgres ends by killing one of them
// (40P01); in one order, a store waiting at a sum holds only lower ones, and the store it waits
// for, already past that sum, waits only at higher ones, so neither waits on the other in a cycle
// (TestOverlappingStoresInOppositeOrdersBothLand).
func (t Table) StoreTrees(ctx context.Context, mode pmdoc.DisplayMode, trees []Tree) error {
	if t.pool == nil {
		return errNoPool
	}
	modeTrees := make([]ModeTree, len(trees))
	for index, tree := range trees {
		modeTrees[index] = ModeTree{
			Key:  Key{Sum: tree.Sum, Mode: mode},
			Tree: tree.Tree,
		}
	}
	return t.StoreModeTrees(ctx, modeTrees)
}

// StoreModeTrees is StoreTrees where each row carries its own display mode, so a batch that spans
// more than one mode is still one statement. It inserts its rows in the order of their keys, the
// sum and then the mode, which is the primary key's order, so two stores of overlapping texts
// never wait on each other in a cycle (StoreTrees says why).
func (t Table) StoreModeTrees(ctx context.Context, trees []ModeTree) error {
	if t.pool == nil {
		return errNoPool
	}
	sums := make([][]byte, 0, len(trees))
	modes := make([]int16, 0, len(trees))
	encoded := make([][]byte, 0, len(trees))
	seen := make(map[Key]struct{}, len(trees))
	for _, tree := range trees {
		if len(tree.Tree) == 0 {
			continue
		}
		if _, repeated := seen[tree.Key]; repeated {
			continue
		}
		seen[tree.Key] = struct{}{}
		sum := tree.Sum
		sums = append(sums, sum[:])
		modes = append(modes, int16(tree.Mode))
		encoded = append(encoded, tree.Tree)
	}
	if len(sums) == 0 {
		return nil
	}
	if _, err := t.pool.Exec(ctx, `
		insert into text_trees (sum, mode, version, tree)
		select stored.sum, stored.mode, $1, stored.tree
		from unnest($2::bytea[], $3::smallint[], $4::bytea[]) as stored (sum, mode, tree)
		order by stored.sum, stored.mode
		on conflict do nothing
	`, pmdoc.DisplayTreeVersionNow(), sums, modes, encoded); err != nil {
		return fmt.Errorf("store %d display trees: %w", len(sums), err)
	}
	return nil
}

// Read is the stored tree of each of sums read in mode, by the sum it is stored under, holding
// only the sums the table answered for: a sum with no row, or whose row was stored at another
// display parser version, is simply absent, and its caller reads that text for display itself.
func (t Table) Read(ctx context.Context, mode pmdoc.DisplayMode, sums [][32]byte) (map[[32]byte]json.RawMessage, error) {
	if t.pool == nil {
		return nil, errNoPool
	}
	if len(sums) == 0 {
		return nil, nil
	}
	keys := make([][]byte, len(sums))
	for index := range sums {
		keys[index] = sums[index][:]
	}
	rows, err := t.pool.Query(ctx, `
		select sum, tree from text_trees where version = $1 and mode = $2 and sum = any($3)
	`, pmdoc.DisplayTreeVersionNow(), int16(mode), keys)
	if err != nil {
		return nil, fmt.Errorf("read %d display trees: %w", len(sums), err)
	}
	defer rows.Close()
	stored := make(map[[32]byte]json.RawMessage, len(sums))
	for rows.Next() {
		var sum []byte
		// The tree is scanned as the driver's own bytes, which are good only until the next row,
		// and copied by append: an append's array is as long as the allocation the runtime rounds
		// it up to, where the scan into a []byte would make one exactly the tree's length. The
		// display cache charges a tree its array's capacity (pmdoc.PutStoredDisplayTree), so this
		// is the copy whose capacity is what the tree holds, at the same one allocation a row.
		var tree pgtype.DriverBytes
		if err := rows.Scan(&sum, &tree); err != nil {
			return nil, fmt.Errorf("read a stored display tree: %w", err)
		}
		// A row's sum is a key's own 32 bytes, so a row of any other width is a row this package
		// did not write and no caller can look up.
		if len(sum) != sha256.Size {
			continue
		}
		stored[[32]byte(sum)] = append(json.RawMessage(nil), tree...)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read %d display trees: %w", len(sums), err)
	}
	return stored, nil
}

// ReadKeys is Read for a set of (sum, mode) keys that may span more than one display mode, in one
// query. Only keys present in keys are returned: the query asks for the union of the modes and the
// sums, and filters the rows back to the exact pairs asked.
func (t Table) ReadKeys(ctx context.Context, keys []Key) (map[Key]json.RawMessage, error) {
	if t.pool == nil {
		return nil, errNoPool
	}
	if len(keys) == 0 {
		return nil, nil
	}
	wanted := make(map[Key]struct{}, len(keys))
	modes := make([]int16, 0, 2)
	sums := make([][]byte, 0, len(keys))
	seenSums := make(map[[32]byte]struct{}, len(keys))
	for index := range keys {
		key := keys[index]
		wanted[key] = struct{}{}
		if mode := int16(key.Mode); !slices.Contains(modes, mode) {
			modes = append(modes, mode)
		}
		if _, held := seenSums[key.Sum]; !held {
			seenSums[key.Sum] = struct{}{}
			sums = append(sums, keys[index].Sum[:])
		}
	}
	rows, err := t.pool.Query(ctx, `
		select sum, mode, tree from text_trees where version = $1 and mode = any($2) and sum = any($3)
	`, pmdoc.DisplayTreeVersionNow(), modes, sums)
	if err != nil {
		return nil, fmt.Errorf("read %d display trees: %w", len(keys), err)
	}
	defer rows.Close()
	stored := make(map[Key]json.RawMessage, len(wanted))
	for rows.Next() {
		var sum []byte
		var mode int16
		var tree pgtype.DriverBytes
		if err := rows.Scan(&sum, &mode, &tree); err != nil {
			return nil, fmt.Errorf("read a stored display tree: %w", err)
		}
		if len(sum) != sha256.Size {
			continue
		}
		key := Key{Sum: [32]byte(sum), Mode: pmdoc.DisplayMode(mode)}
		if _, ask := wanted[key]; !ask {
			continue
		}
		stored[key] = append(json.RawMessage(nil), tree...)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read %d display trees: %w", len(keys), err)
	}
	return stored, nil
}
