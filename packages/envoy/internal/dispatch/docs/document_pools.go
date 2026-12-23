package docs

import "github.com/sjawhar/envoy/internal/dispatch/store"

// RoomsPoolSize bounds the connections document loads use (RoomsPurpose). Loading takes no lock
// and always finishes, so one is enough for the pool to be deadlock-free; a few let cold rooms load
// concurrently. Measured on the real server, eight cold rooms loading at once are no faster at
// eight connections than at one, so this is small on purpose.
const RoomsPoolSize = 4

// RoomsPurpose is where a document load takes its connection. A load runs while the request that
// triggered it holds an open transaction on the shared pool - it happens when an anchored write
// stamps its mark in a room nobody has opened yet - and it is deliberately not part of that
// transaction, because the loaded room outlives the request and must not roll back with it. A
// second connection from the shared pool is exactly what deadlocks it (poolguard.ErrNestedAcquire), so
// the loads have their own, opened on demand and closed with the store that loads through them
// (documentPools): one per store, not one per caller who wants to read a document. Its connections
// name themselves dispatch-rooms in pg_stat_activity, so a reader of the database's sessions can
// tell a document load from a request. A test process's connection budget keeps it at one
// connection at least, since a load takes no lock and always finishes (store.Purpose.MinSize).
var RoomsPurpose = store.Purpose{Name: "document rooms", Size: RoomsPoolSize, MinSize: 1, ApplicationName: "dispatch-rooms"}

// RoomAppendsPoolSize bounds the connections the document rooms' browser updates are stored on
// (RoomAppendsPurpose). appendRoomTx takes one for each transaction it runs, a room's batch of
// browser updates and the append of its parked bytes among them, and a room's load can open one
// ahead of its first batch (warmRoomAppends). A room's queued browser updates are stored together,
// in one transaction, so a room holds a connection for its batch's few round trips, and a handful
// of connections serve many rooms writing at once. Eight is twice the rooms pool (RoomsPoolSize)
// and about a sixth of the shared one (store.SharedPoolSize): every connection here is one more in the
// server's total against the database's limit, so it is small on purpose, and a room that finds
// all eight held waits until one is given back.
//
// It cannot deadlock. A batch holds its connection and the document's advisory lock and takes no
// other connection (poolguard.HoldsConnection stays on its context, so a read of the shared pool under
// it is refused), and no holder of a document lock ever waits for a connection of this pool:
// settlements, live writes and the other withRoomLock callers take theirs where they always have,
// so every holder of a lock a batch can wait on finishes without one of these connections.
const RoomAppendsPoolSize = 8

// RoomAppendsPurpose is where a document room stores its browser updates: a batch of one room's
// queued updates takes a connection here, holds it and the document's advisory lock for one
// transaction, and gives it back (RoomAppendsPoolSize says why that cannot deadlock). On a pool of
// their own the appends wait for no request and hold no connection a request could use, and a
// request waits for none of them. Its connections name themselves dispatch-room-appends in
// pg_stat_activity. A test process's connection budget keeps it at one connection at least: a
// batch takes no other connection, and no holder of a document's lock waits for one of these
// (store.Purpose.MinSize).
var RoomAppendsPurpose = store.Purpose{Name: "document room appends", Size: RoomAppendsPoolSize, MinSize: 1, ApplicationName: "dispatch-room-appends"}

// CompactionPoolSize bounds the pool a document's compaction reads and writes through
// (CompactionPurpose). A compaction holds one connection at a time - its read transaction, then,
// after a fold that holds none, its write under the document's lock - so one would serve one
// compaction; two let a second compaction (a room closing while another compacts) read while the
// first writes.
const CompactionPoolSize = 2

// CompactionPurpose is where a document's compaction takes its connections: the repeatable-read
// transaction it reads the rows to fold in, and the connection it holds the document's advisory
// lock on while it writes the fold back. Compaction is housekeeping. On the shared pool its write
// would hold a connection every request reads through while it waits for the document's lock, and
// on the rooms pool (RoomsPurpose) its read would queue a room's load behind a log it is folding;
// on a pool of its own it takes neither. Like the rooms pool it is outside the nested-acquire
// guard, because a separate pool cannot close the cycle the guard prevents. Its connections name
// themselves dispatch-compaction in pg_stat_activity, as the room pools' do, so a reader of the
// database's sessions - the load harness's count of the shared pool's share among them - tells a
// compaction from a request. A test process's connection budget keeps it at one connection at
// least, which serves one compaction (store.Purpose.MinSize).
var CompactionPurpose = store.Purpose{Name: "document compaction", Size: CompactionPoolSize, MinSize: 1, ApplicationName: "dispatch-compaction"}

// documentPools are the purpose pools a document store works through beside the shared pool: its
// loads' (RoomsPurpose), its rooms' browser updates' (RoomAppendsPurpose) and its compactions'
// (CompactionPurpose). Each opens at its first use. Whoever builds the store closes them
// (PgVersioned.Close); a Service closes those of the store it builds (Service.ClosePools).
type documentPools struct {
	rooms       *store.PurposePool
	roomAppends *store.PurposePool
	compaction  *store.PurposePool
}

// newDocumentPools declares the document pools beside database's pool, each at the size budget
// gives it, opening none. A store over no database, a test's service that opens no document,
// declares them over none.
func newDocumentPools(database *store.Store, budget store.Budget) documentPools {
	var base *store.Pool
	if database != nil {
		base = database.Pool
	}
	return documentPools{
		rooms:       store.NewPurposePool(base, budget.Of(RoomsPurpose)),
		roomAppends: store.NewPurposePool(base, budget.Of(RoomAppendsPurpose)),
		compaction:  store.NewPurposePool(base, budget.Of(CompactionPurpose)),
	}
}

// close closes the three pools together (store.ClosePurposePools): none takes a load, an append or
// a compaction once the close begins, and it returns once every connection of each in use has come
// back.
func (d documentPools) close() {
	store.ClosePurposePools(d.compaction, d.roomAppends, d.rooms)
}
