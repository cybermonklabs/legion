// Package texttrees is the stored display tree of a stored text: the text_trees table, written by
// every path that stores a text but a document version's write, whose tree its first display read
// stores, and read by every path that answers one (migration 20261105121325).
//
// A row is keyed by the text's sum, the display mode it was read in and the display parser
// version. The migration names the two modes there were when it shipped, 0 for pmdoc.DisplayLatest
// and 1 for pmdoc.DisplayVersion, and is never edited; mode 2 is pmdoc.DisplayBody, the reading of
// a comment's, a message's, a broadcast's or a reply's body, which drops the HTML comments the
// latest mode keeps for a document. The column is a smallint with no check on its value, so the
// third mode needed no migration: a body's row is simply a row of mode 2.
//
// It is a package of its own, depending on store, pmdoc and model and on nothing else of the
// server, because api is not the only package that writes the table: the architecture importer,
// which api imports, and the background fill (texttreefill) write it too. Everything each of them
// needs is here, so each reaches the table the same way, and the one walk of an ask's stored texts
// that every path touching one must agree with lives here too (VisitAskTexts).
package texttrees

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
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

// ModeTree is one text's display tree ready to store: its key - the sum the row is keyed by
// (pmdoc.TextSum) and the display mode it was read in - and the bytes of the reading. A caller
// that has just read a text for display holds all three already - a read fills its answer's
// fields from them - so it stores them as they stand (Table.StoreModeTrees) rather than handing
// the text back to be hashed and looked up again.
type ModeTree struct {
	Key
	Tree json.RawMessage
}

// ModeText is a text paired with the display mode it is read and stored in (Table.StoreModes).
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

// StoreFor stores the display trees of texts read in mode through st's pool, under the policy
// every eager stored-text writer keeps (architecture's storeComponentTrees, and api's writes,
// which run their Store on a goroutine of the server's background work): the store stands behind
// that write's own commit, never inside its transaction, and what it answers is logged by its
// caller under a subject of that caller's and changes no answer, because a tree that cannot be
// stored costs a later reader a markdown read and nothing more. A document version's tree is
// stored by the first display read that misses it, not by its write.
//
// It stores nothing and answers nil in the two cases that are no failure. There is no text to
// store; or the caller still holds a pooled connection, where taking a second one is the
// deadlock poolguard.ErrNestedAcquire refuses, and work this optional asks rather than being
// refused, which would log the refusal's stack in a path that is working as intended.
//
// A nil store - one a test builds with no database - answers errNoPool, as a nil pool does.
func StoreFor(ctx context.Context, st *store.Store, mode pmdoc.DisplayMode, texts ...string) error {
	if len(texts) == 0 || poolguard.HoldsPooledConnection(ctx) {
		return nil
	}
	return For(st).Store(ctx, mode, texts...)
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
//
// text_trees is partitioned by version, and a row no partition covers is refused, so the insert
// runs through store.InsertTextTrees, which makes the version's partition before the pool's first
// store at it - in production envoy-dispatch migrate or a step-off boot has made it, so that is one
// catalog read per database - and makes it again and inserts once more where retention dropped it
// since. Where making it would wait for a lock another session holds, the store is skipped
// (store.ErrTextTreeStoreSkipped).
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
	version := pmdoc.DisplayTreeVersionNow()
	if err := store.InsertTextTrees(ctx, t.pool, version, func(ctx context.Context) error {
		return t.storeTrees(ctx, version, sums, modes, encoded)
	}); err != nil {
		return fmt.Errorf("store %d display trees: %w", len(sums), err)
	}
	return nil
}

// storeTrees runs storeTreesQuery on t's pool: the one statement StoreModeTrees stores trees with,
// a named method so keyedwrite's Allowed list names the write itself.
func (t Table) storeTrees(ctx context.Context, version int, sums [][]byte, modes []int16, encoded [][]byte) error {
	_, err := t.pool.Exec(ctx, storeTreesQuery, version, sums, modes, encoded)
	return err
}

// storeTreesQuery inserts the trees $2, $3 and $4 hold at version $1, in the order of their keys,
// keeping a row already stored. The version is bound, as ReadStatement's is: an INSERT ... ON
// CONFLICT DO NOTHING locks only the partition it routes to, whether the version is bound or
// written out.
const storeTreesQuery = `
	insert into text_trees (sum, mode, version, tree)
	select stored.sum, stored.mode, $1, stored.tree
	from unnest($2::bytea[], $3::smallint[], $4::bytea[]) as stored (sum, mode, tree)
	order by stored.sum, stored.mode
	on conflict do nothing`

// ReadStatement reads the trees of the keys $2 and $3 name at version $1. ReadKeys sends it,
// and the Inbox splices it in over the texts of its page. The version is bound, not written out:
// text_trees is partitioned by version (store.EnsureTextTreePartition), and a generic plan of
// this statement, cached by a pooled connection, locks every attached partition and prunes to
// $1's at run time. Once a retention's detach of a partition has taken its first step, the same
// cached plan locks only the attached partitions, so no read waits on the partition being dropped
// (TestAGenericReadLocksOnlyAttachedPartitionsOnceADetachsFirstStepCommits).
//
// OFFSET 0 keeps the scalar-array scan separate from the exact pair match, so PostgreSQL can use a
// bitmap scan rather than probing the table once per requested key.
const ReadStatement = `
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
	)`

// ReadKeys reads the stored trees for the exact keys, each distinct (sum, mode) pair at the current
// display parser version, in statements of at most readKeysSlice keys (readSlice). A key with no
// matching row is absent from the result, so the caller reads that text for display itself. A
// statement that fails ends the read with its error, and the caller reads every text itself.
func (t Table) ReadKeys(ctx context.Context, keys []Key) (map[Key]json.RawMessage, error) {
	if t.pool == nil {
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
	stored := make(map[Key]json.RawMessage, len(seen))
	for start := 0; start < len(sums); start += readKeysSlice {
		end := min(start+readKeysSlice, len(sums))
		if err := t.readSlice(ctx, sums[start:end], modes[start:end], stored); err != nil {
			return nil, fmt.Errorf("read %d display trees: %w", len(keys), err)
		}
	}
	return stored, nil
}

// readKeysSlice is the most keys one statement of ReadKeys looks up. Each key is a probe of the
// primary key's index and a fetch of its row, and of the row's TOAST chunks where its tree has any,
// each on a page of its own wherever the text was stored, so a statement's cost on a cold cache
// follows its keys, not the table's size: about two pages a key. A comment list's warm-up read the
// 2,481 trees of one issue in one statement, which ran 5.5 s cold until the 5 s transaction rule
// ended it. On the recipe's fixture with the shared buffers emptied, one statement over the 2,114
// comments of its largest issue read 3,940 pages, 2.7 s at the 0.687 ms Cloud SQL took in
// production for each page read, and a statement of 1,000 of them 1,963 to 2,028 pages, 1.4 s.
const readKeysSlice = 1000

// The bound of each statement of ReadKeys (readSlice), a transaction of its own under the 5 s
// rule: readKeysBound is its statement_timeout, which PostgreSQL ends it at (SQLSTATE 57014), and
// readKeysDeadline the client's deadline, past it, so PostgreSQL's answer comes first.
const (
	readKeysBound    = 4 * time.Second
	readKeysDeadline = readKeysBound + 500*time.Millisecond
)

// readKeysBegin begins prepareSlice's transaction (pgx.TxOptions.BeginQuery) with its bound, in
// the one message pgx sends for a statement with no argument, so the bound is in force before
// PostgreSQL parses the statements prepareSlice prepares: the parse of ReadStatement waits for
// text_trees' lock.
var readKeysBegin = "begin isolation level read committed read only; " + store.StatementTimeoutSetting(readKeysBound)

// readKeysBoundSetting is the first statement of readSlice's batch: the statement's
// statement_timeout, local to the batch's transaction, which has run before the statement binds.
const readKeysBoundSetting = `select set_config('statement_timeout', $1, true)`

// readKeysStatement and readKeysBoundStatement are the names prepareSliceNames prepares
// ReadStatement and readKeysBoundSetting under (readKeysPrepared), which its connection keeps for as
// long as it lives, and which readSlice's batch sends them by: pgx sends a name its connection has
// prepared as the statement it names, with no parse.
const (
	readKeysStatement      = "texttrees_read_slice"
	readKeysBoundStatement = "texttrees_read_slice_bound"
)

// readKeysPrepared is each statement prepareSliceNames prepares, under the name readSlice's batch
// sends it by, the read first.
var readKeysPrepared = [...]struct{ name, sql string }{
	{readKeysStatement, ReadStatement},
	{readKeysBoundStatement, readKeysBoundSetting},
}

// sliceNamesKey is the key of a connection's mark (pgconn.PgConn.CustomData, a map that lives and
// dies with the connection): sliceNamesPrepared once prepareSliceNames has prepared both names on
// it, sliceNamesStale where a batch found a name gone since, and no value where neither happened,
// or where a reset of the connection's session dropped the names and the mark with them
// (store.SessionMarkPrefix).
const sliceNamesKey = store.SessionMarkPrefix + "texttrees.sliceNames"

// sliceNames is a value of a connection's mark (sliceNamesKey).
type sliceNames string

const (
	sliceNamesPrepared sliceNames = "prepared"
	// sliceNamesStale is the mark of a connection whose batch PostgreSQL answered that a name does
	// not exist (26000), or whose pgx forgot one (42601), since prepareSliceNames prepared them:
	// pgx's own list may still name a statement the server dropped, which pgx would answer a
	// prepare of from that list without a message, so the next prepare deallocates both first.
	sliceNamesStale sliceNames = "stale"
)

// errSliceNamesUnprepared is sliceConn's refusal of a batch on a connection that has not prepared
// the names, before pgx sends anything.
var errSliceNamesUnprepared = errors.New("texttrees: the connection has not prepared the read's statements")

// sliceConn is the pgx.QueryRewriter readSlice's batch queues its first statement with: pgx calls
// it with the connection about to send the batch before it writes anything (pgx.Conn's sendBatch),
// so the check of the connection's mark and the batch are on one connection. It keeps that
// connection, which the batch holds until its results close.
type sliceConn struct {
	conn *pgx.Conn
}

func (s *sliceConn) RewriteQuery(_ context.Context, conn *pgx.Conn, sql string, args []any) (string, []any, error) {
	s.conn = conn
	if conn.PgConn().CustomData()[sliceNamesKey] != sliceNamesPrepared {
		return "", nil, errSliceNamesUnprepared
	}
	return sql, args, nil
}

// readSlice reads the trees of the pairs sums[i] with modes[i] into stored, in one statement under
// its bound (readKeysBound). At the present, on a connection marked prepared (sliceNamesKey), it
// sends the bound and the statement by name in one batch, one round trip, their own implicit
// transaction; on any other it sends nothing and reads in prepareSlice's transaction instead, which
// prepares the names and marks the connection. So does a batch PostgreSQL answers that a name is
// gone, once, and a batch a failover cut: the pool sends a batch again only where nothing of it
// was sent, since a name is no statement it can read as a read (asof.Reads), and prepareSlice's
// transaction runs again on a new connection (store.Pool.RunReadOnly). At a cut it sends
// readKeysBoundSetting and ReadStatement themselves in the batch, which the pool sends one statement
// at a time in a read-only transaction of its own, so the bound has run before the statement is
// parsed; under a cut the pool refuses a begin query.
func (t Table) readSlice(ctx context.Context, sums [][]byte, modes []int16, stored map[Key]json.RawMessage) error {
	ctx, cancel := context.WithTimeout(ctx, readKeysDeadline)
	defer cancel()
	if _, atCut := asof.CutFrom(ctx); atCut {
		return t.sendSlice(ctx, nil, readKeysBoundSetting, ReadStatement, sums, modes, stored)
	}
	err := t.sendSlice(ctx, &sliceConn{}, readKeysBoundStatement, readKeysStatement, sums, modes, stored)
	if _, cut := store.FailoverCut(err); cut || errors.Is(err, errSliceNamesUnprepared) || namesGone(err) {
		return t.prepareSlice(ctx, sums, modes, stored)
	}
	return err
}

// sendSlice sends bound with readKeysBound and then read in one batch, and reads read's rows into
// stored. Where names is not nil, the batch's first statement carries it, and a batch that finds a
// name gone marks its connection stale before it gives the connection back.
func (t Table) sendSlice(ctx context.Context, names *sliceConn, bound, read string, sums [][]byte, modes []int16, stored map[Key]json.RawMessage) error {
	boundArgs := []any{strconv.FormatInt(store.StatementTimeout(readKeysBound).Milliseconds(), 10)}
	if names != nil {
		boundArgs = append([]any{names}, boundArgs...)
	}
	batch := &pgx.Batch{}
	batch.Queue(bound, boundArgs...)
	batch.Queue(read, pmdoc.DisplayTreeVersionNow(), sums, modes)
	results := t.pool.SendBatch(ctx, batch)
	_, err := results.Exec()
	if err == nil {
		var rows pgx.Rows
		if rows, err = results.Query(); err == nil {
			err = scanTrees(rows, stored)
		}
	}
	if names != nil && names.conn != nil && namesGone(err) {
		names.conn.PgConn().CustomData()[sliceNamesKey] = sliceNamesStale
	}
	if closed := results.Close(); err == nil {
		err = closed
	}
	return err
}

// namesGone answers whether err is a batch of readSlice's refused for a name its connection was
// marked as holding: PostgreSQL holds no statement of that name (26000), or pgx no longer names it
// and sent the name as a statement's text, which PostgreSQL cannot parse (42601).
func namesGone(err error) bool {
	state := store.ReadSQLState(err)
	if state.Is(pgerrcode.InvalidSQLStatementName) {
		return true
	}
	var preprocessing pgx.ErrPreprocessingBatch
	return state.Is(pgerrcode.SyntaxError) && errors.As(err, &preprocessing) &&
		(preprocessing.SQL() == readKeysStatement || preprocessing.SQL() == readKeysBoundStatement)
}

// prepareSlice reads as readSlice does, in a read-only transaction whose BEGIN carries the bound
// (readKeysBegin): on a connection not marked prepared it prepares the names there first
// (prepareSliceNames), so PostgreSQL parses ReadStatement under the bound, and it reads by name.
// The connection keeps the names once the transaction ends, so its next read is readSlice's one
// batch.
func (t Table) prepareSlice(ctx context.Context, sums [][]byte, modes []int16, stored map[Key]json.RawMessage) error {
	return t.pool.RunReadOnly(ctx, pgx.TxOptions{BeginQuery: readKeysBegin}, func(tx pgx.Tx) error {
		if conn := tx.Conn(); conn.PgConn().CustomData()[sliceNamesKey] != sliceNamesPrepared {
			if err := prepareSliceNames(ctx, conn); err != nil {
				return err
			}
		}
		rows, err := tx.Query(ctx, readKeysStatement, pmdoc.DisplayTreeVersionNow(), sums, modes)
		if err != nil {
			return err
		}
		return scanTrees(rows, stored)
	})
}

// prepareSliceNames prepares readKeysPrepared on conn and marks conn prepared (sliceNamesKey). On a
// connection marked stale it deallocates each name first, which also drops it from pgx's list.
func prepareSliceNames(ctx context.Context, conn *pgx.Conn) error {
	stale := conn.PgConn().CustomData()[sliceNamesKey] == sliceNamesStale
	for _, statement := range readKeysPrepared {
		if stale {
			if err := conn.Deallocate(ctx, statement.name); err != nil {
				return err
			}
		}
		if _, err := conn.Prepare(ctx, statement.name, statement.sql); err != nil {
			return err
		}
	}
	conn.PgConn().CustomData()[sliceNamesKey] = sliceNamesPrepared
	return nil
}

// scanTrees reads the rows of ReadStatement into stored, and closes them.
func scanTrees(rows pgx.Rows, stored map[Key]json.RawMessage) error {
	defer rows.Close()
	for rows.Next() {
		var sum pgtype.DriverBytes
		var mode int16
		// The tree is scanned as the driver's own bytes, which are good only until the next row,
		// and copied by append: an append's array is as long as the allocation the runtime rounds
		// it up to, where the scan into a []byte would make one exactly the tree's length. The
		// display cache charges a tree its array's capacity (pmdoc.PutStoredDisplayTree), so this
		// is the copy whose capacity is what the tree holds, at the same one allocation a row.
		var tree pgtype.DriverBytes
		if err := rows.Scan(&sum, &mode, &tree); err != nil {
			return fmt.Errorf("read a stored display tree: %w", err)
		}
		// The match guarantees that the stored sum equals a 32-byte input sum.
		key := Key{Sum: [32]byte(sum), Mode: pmdoc.DisplayMode(mode)}
		stored[key] = append(json.RawMessage(nil), tree...)
	}
	return rows.Err()
}
