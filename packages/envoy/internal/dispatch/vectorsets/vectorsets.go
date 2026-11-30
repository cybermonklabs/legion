// Package vectorsets is Dispatch's catalog of vector sets (dispatch://INFRA-5538, RC4; migration
// 20261130135509_embedding_sets): which set each configured embedder fills and which set search
// reads, each set's own indexes, and its counts after a load that fired no trigger.
//
// A vector set is one embedder identity's vectors of one text version at one size. Two stores hold
// them. The embeddings table holds the one set main reads, text version 1 at 1,536 dimensions,
// whose identity is embedder_active's, and its statements, its indexes and its counts are main's.
// embedding_set_rows holds every other set, each named in embedding_sets by its identity and its
// text version, each with indexes of its own that this package builds at run time
// (IndexStatements, BuildIndexes), since a set's size is known only once a process names it.
//
// A process registers at boot (Register): each configured embedder becomes a key (its identity,
// its text version, its size), and each key a catalog row. It keeps what it registered, and
// whether search has moved from its current set to its next one, behind an atomic pointer (Sets,
// State), which Reload reads again from the catalog.
package vectorsets

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync/atomic"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Store is where a set's rows live. The zero value is the embeddings store, the set main reads.
type Store uint8

const (
	// EmbeddingsStore is the embeddings table, which holds one set: text version 1 at 1,536
	// dimensions, under the identity embedder_active names (embedqueue, active.go).
	EmbeddingsStore Store = iota
	// SetRowsStore is embedding_set_rows, which holds every other set, each named by its identity
	// and its text version.
	SetRowsStore
)

// String is the store as embedding_sets.store writes it: the name of its table.
func (s Store) String() string {
	if s == SetRowsStore {
		return "embedding_set_rows"
	}
	return "embeddings"
}

// storeNamed is the Store embedding_sets.store names.
func storeNamed(name string) (Store, error) {
	switch name {
	case EmbeddingsStore.String():
		return EmbeddingsStore, nil
	case SetRowsStore.String():
		return SetRowsStore, nil
	}
	return 0, fmt.Errorf("embedding_sets names a store this build does not know: %q", name)
}

// The embeddings store's one shape: main's text at the size of its vector(1536) column.
const (
	embeddingsTextVersion = 1
	embeddingsDimension   = 1536
)

// Set is one row of the catalog, embedding_sets.
type Set struct {
	// ID is the set's id, which every statement over embedding_set_rows names as a literal.
	ID int64
	// Store is where its rows live.
	Store Store
	// Identity is the embedder identity its vectors are of (embed.Embedder.Identity); "" for the
	// embeddings store's set, whose identity is embedder_active's.
	Identity string
	// TextVersion is the text it embeds for each passage and issue.
	TextVersion itemblocks.TextVersion
	// Dimension is the size of its vectors.
	Dimension int
}

// String names the set as a log line or an error names it.
func (s Set) String() string {
	identity := s.Identity
	if s.Store == EmbeddingsStore {
		identity = "embedder_active's identity"
	}
	return fmt.Sprintf("vector set %d (%s, %s at text version %d and %d dimensions)", s.ID, s.Store, identity, s.TextVersion.Number(), s.Dimension)
}

// Key is one configured embedder as registration reads it: its identity, the text version it
// embeds and its size.
type Key struct {
	Identity    string
	TextVersion itemblocks.TextVersion
	Dimension   int
}

// Setup is the embedders a process is configured with: the current embedder, whose set search
// reads until a move, and a next embedder beside it, whose set fills meanwhile. Each is nil when
// the process has none.
type Setup struct {
	Current, Next *Key
}

// State is what a process registered and whether search has moved: its current set and its next
// set, each nil when it has none, and whether a move from the current set to the next one is
// recorded (embedding_set_moves). A State is never changed once a Sets holds it.
type State struct {
	Current, Next *Set
	Moved         bool
}

// Read is the set search reads: the next set once a move from the current set to it is recorded,
// and the current set before; nil with no current set.
func (s *State) Read() *Set {
	if s.Moved && s.Next != nil {
		return s.Next
	}
	return s.Current
}

// Sets is a process's registered sets: the State behind an atomic pointer, which Reload replaces.
type Sets struct {
	database          *store.Store
	currentID, nextID int64
	// identity is the current embedder's identity: the identity of the current set's vectors, which
	// the embeddings store's catalog row does not name.
	identity string
	state    atomic.Pointer[State]
}

// State is the state the last Register or Reload read.
func (s *Sets) State() *State { return s.state.Load() }

// CurrentIdentity is the identity of the current embedder the process registered, "" with none:
// the identity its current set's vectors are of, the embeddings store's set's among them.
func (s *Sets) CurrentIdentity() string { return s.identity }

// IDs is the ids of the sets the process names, the current set's first, as
// server_processes.vector_set_ids records them (processes.Instance.VectorSetIDs): empty, never
// nil, for a process with no embedder, which names no set.
func (s *Sets) IDs() []int64 {
	ids := []int64{}
	for _, id := range []int64{s.currentID, s.nextID} {
		if id != 0 {
			ids = append(ids, id)
		}
	}
	return ids
}

// Reload reads the process's sets from the catalog again, and whether a move from its current set
// to its next one is recorded, and stores what it read for State to answer.
func (s *Sets) Reload(ctx context.Context) error {
	state, err := loadState(ctx, s.database.Pool, s.currentID, s.nextID)
	if err != nil {
		return err
	}
	s.state.Store(state)
	return nil
}

// RecordIssuesFilled records that set, a set of the new store, holds a row for every issue at its
// text version (embedding_sets.issues_filled_at): its counts count its own rows alone, so an issue
// with no row would lack from nothing. embedqueue's coverage pass and its recheck record it after
// the first run of their steps that build the issue rows that adds and repairs no row. The first
// record stands.
func RecordIssuesFilled(ctx context.Context, database *store.Store, set Set) error {
	if _, err := database.Pool.Exec(ctx,
		`update public.embedding_sets set issues_filled_at = now() where id = $1 and issues_filled_at is null`, set.ID); err != nil {
		return fmt.Errorf("record that %s holds every issue: %w", set, err)
	}
	return nil
}

// registrationLock is the transaction advisory lock Register takes before it reads the catalog, so
// two processes registering at once are serialised and the second reads the first's row. It is a
// single 64-bit key ("DVSETREG"), out of the range of every hashtext key the server takes, as
// processes' registryLock is.
const registrationLock int64 = 0x4456534554524547

// Register turns each embedder of setup into a catalog row, under registrationLock, in one
// transaction, and answers the sets it registered. Each row it takes or makes records the moment
// (embedding_sets.named_at), which the drop reads (Drop): the process names its sets in
// server_processes only when the registry admits it, later in its boot.
//
// A key (identity, text version, size) whose identity and text version a live row of the new
// store holds takes that row; a row of another size is refused, naming both sizes, since a set's
// size is fixed. With no such row, the current embedder at text version 1 and 1,536 dimensions
// lives in the embeddings store while that store is not retired: it takes the embeddings store's
// row, made the first time any process registers such an embedder, unless that row is dropped.
// Every other key gets a new row of the new store, and a next embedder always does, so no next set
// is ever the embeddings store's: once its row is dropped, no set is put in embeddings again.
func Register(ctx context.Context, database *store.Store, setup Setup) (*Sets, error) {
	if setup.Current == nil && setup.Next != nil {
		return nil, errors.New("register the vector sets: a next embedder is configured with no current one")
	}
	for _, configured := range []struct {
		role string
		key  *Key
	}{{"current", setup.Current}, {"next", setup.Next}} {
		if configured.key == nil {
			continue
		}
		if configured.key.Identity == "" {
			return nil, fmt.Errorf("register the %s embedder's vector set: it names no identity", configured.role)
		}
		if dimension := configured.key.Dimension; dimension < 1 || dimension > 2000 {
			return nil, fmt.Errorf("register the %s embedder %s's vector set: %d dimensions, where a set holds 1 to 2,000",
				configured.role, configured.key.Identity, dimension)
		}
	}
	sets := &Sets{database: database}
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, registrationLock); err != nil {
			return fmt.Errorf("take the vector set registration lock: %w", err)
		}
		var err error
		if setup.Current != nil {
			sets.identity = setup.Current.Identity
			if sets.currentID, err = registerKey(ctx, tx, "current", *setup.Current, true); err != nil {
				return err
			}
		}
		if setup.Next != nil {
			if sets.nextID, err = registerKey(ctx, tx, "next", *setup.Next, false); err != nil {
				return err
			}
			if sets.nextID == sets.currentID {
				return fmt.Errorf("register the next embedder %s at text version %d: it names vector set %d, the current embedder's own", setup.Next.Identity, setup.Next.TextVersion.Number(), sets.nextID)
			}
		}
		if _, err := tx.Exec(ctx, `update public.embedding_sets set named_at = now() where id = any($1)`, sets.IDs()); err != nil {
			return fmt.Errorf("record the moment the process named its vector sets: %w", err)
		}
		state, err := loadState(ctx, tx, sets.currentID, sets.nextID)
		if err != nil {
			return err
		}
		sets.state.Store(state)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return sets, nil
}

// registerKey is Register's rule for one key, in its transaction: the id of the row the key takes,
// made where it has none. current says the key is the current embedder's, which alone may take the
// embeddings store's row.
func registerKey(ctx context.Context, tx pgx.Tx, role string, key Key, current bool) (int64, error) {
	var id int64
	var dimension int
	err := tx.QueryRow(ctx, `
		select id, dimension from public.embedding_sets
		where store = 'embedding_set_rows' and dropped_at is null and identity = $1 and text_version = $2`,
		key.Identity, key.TextVersion.Number()).Scan(&id, &dimension)
	switch {
	case err == nil:
		if dimension != key.Dimension {
			return 0, fmt.Errorf("register the %s embedder %s at text version %d and %d dimensions: vector set %d of the catalog holds that identity and text version at %d dimensions, and a set's size is fixed; configure %d dimensions, or another text version, which is another set",
				role, key.Identity, key.TextVersion.Number(), key.Dimension, id, dimension, dimension)
		}
		return id, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return 0, fmt.Errorf("read the %s embedder's vector set: %w", role, err)
	}
	if current && key.TextVersion.Number() == embeddingsTextVersion && key.Dimension == embeddingsDimension {
		var dropped bool
		err := tx.QueryRow(ctx, `select id, dropped_at is not null from public.embedding_sets where store = 'embeddings'`).Scan(&id, &dropped)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			if err := tx.QueryRow(ctx, `
				insert into public.embedding_sets (store, text_version, dimension) values ('embeddings', $1, $2) returning id`,
				embeddingsTextVersion, embeddingsDimension).Scan(&id); err != nil {
				return 0, fmt.Errorf("record the embeddings store's vector set: %w", err)
			}
			return id, nil
		case err != nil:
			return 0, fmt.Errorf("read the embeddings store's vector set: %w", err)
		case !dropped:
			return id, nil
		}
	}
	if err := tx.QueryRow(ctx, `
		insert into public.embedding_sets (store, identity, text_version, dimension) values ('embedding_set_rows', $1, $2, $3) returning id`,
		key.Identity, key.TextVersion.Number(), key.Dimension).Scan(&id); err != nil {
		return 0, fmt.Errorf("record the %s embedder's vector set: %w", role, err)
	}
	return id, nil
}

// querier is what the catalog reads take: the pool, or Register's transaction.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// selectSets reads catalog rows as Set scans them (scanSet).
const selectSets = `select id, store, coalesce(identity, ''), text_version, dimension from public.embedding_sets`

// scanSet reads one row of selectSets.
func scanSet(row pgx.CollectableRow) (Set, error) {
	var set Set
	var storeName string
	var version int16
	if err := row.Scan(&set.ID, &storeName, &set.Identity, &version, &set.Dimension); err != nil {
		return Set{}, err
	}
	var err error
	if set.Store, err = storeNamed(storeName); err != nil {
		return Set{}, err
	}
	if set.TextVersion, err = itemblocks.TextVersionOf(int(version)); err != nil {
		return Set{}, fmt.Errorf("vector set %d: %w", set.ID, err)
	}
	return set, nil
}

// loadState reads the sets currentID and nextID name (0 for none) and whether a move from the one
// to the other is recorded.
func loadState(ctx context.Context, q querier, currentID, nextID int64) (*State, error) {
	state := &State{}
	if currentID == 0 {
		return state, nil
	}
	rows, err := q.Query(ctx, selectSets+` where id = any($1)`, []int64{currentID, nextID})
	if err != nil {
		return nil, fmt.Errorf("read the process's vector sets: %w", err)
	}
	read, err := pgx.CollectRows(rows, scanSet)
	if err != nil {
		return nil, fmt.Errorf("read the process's vector sets: %w", err)
	}
	for i := range read {
		switch read[i].ID {
		case currentID:
			state.Current = &read[i]
		case nextID:
			state.Next = &read[i]
		}
	}
	if state.Current == nil || (nextID != 0 && state.Next == nil) {
		return nil, fmt.Errorf("read the process's vector sets: the catalog holds no row of set %s", missingID(state, currentID, nextID))
	}
	if state.Next != nil {
		if err := q.QueryRow(ctx, `select exists (select 1 from public.embedding_set_moves where from_set_id = $1 and to_set_id = $2)`,
			currentID, nextID).Scan(&state.Moved); err != nil {
			return nil, fmt.Errorf("read whether search moved from %s to %s: %w", state.Current, state.Next, err)
		}
	}
	return state, nil
}

// missingID names the id of the set loadState found no row of.
func missingID(state *State, currentID, nextID int64) string {
	if state.Current == nil {
		return strconv.FormatInt(currentID, 10)
	}
	return strconv.FormatInt(nextID, 10)
}
