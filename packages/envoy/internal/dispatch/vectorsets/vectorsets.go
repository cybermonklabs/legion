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
// State), which Reload reads again from the catalog; a search reads one Snapshot of it, the set
// it reads with that set's embedder and floor.
package vectorsets

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync/atomic"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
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

// MaxDimension is the most dimensions a vector set holds: pgvector indexes a vector of at most
// 2,000, and embedding_sets.dimension is checked against the same bound (migration
// 20261130135509). Register keeps it, and cmd/dispatch refuses a configured size past it.
const MaxDimension = 2000

// DefaultFloor is the floor of a set whose embedder is configured with none (Key.Floor): main's,
// the lowest cosine similarity a meaning row may score to be ranked at all. Below it a row is noise,
// not a weak match, and letting it through would put a row the query means nothing to on the page,
// where every row is read as an answer. It was chosen from Cohere Embed v4 pairs on Dispatch's
// corpus: true paraphrase matches scored 0.45-0.50, same-domain-different-issue near-misses
// 0.34-0.40, and unrelated content topped out at 0.18 (one query, eight unrelated documents), so
// 0.25 sits with a wide margin on both sides of that gap. Each model spreads its similarities
// differently, so a set of another model or text takes the floor fitted for it (RC7 of
// dispatch://INFRA-5538), and search reads each set at its own (Snapshot).
const DefaultFloor = 0.25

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

// Key is one configured embedder: its identity, the text version it embeds and its size, which
// registration reads; the client that embeds a search's query, the deployment that client sends
// a query to and the floor of its set, which a search of its set reads with (Snapshot); and the
// tokens a minute its service is configured with.
type Key struct {
	Identity    string
	TextVersion itemblocks.TextVersion
	Dimension   int
	// QueryDeployment is the deployment Embedder sends a query to, where the embedder serves
	// queries from a deployment of its own (embed.AzureConfig.QueryDeployment); "" where a query
	// goes to the deployment the passages go to. It is a setting search reads, so a search's
	// pipeline version names it (api's searchPipelineInputs); nothing of the catalog reads it,
	// since the two deployments serve one model's space and so one set.
	QueryDeployment string
	// TokensPerMinute is the quota the embedder's model service is configured with, as its
	// setting gives it (DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE, DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE);
	// 0 for a place that takes no such row. It paces the set's background pass through the
	// client's own limits, two thirds of it (embed.Limits.BackgroundTokensPerMinute), and the
	// setting itself is what a search's pipeline version names for the next embedder (api's
	// searchPipelineInputs): the two thirds are rounded, so they name no one quota.
	TokensPerMinute int
	// Embedder embeds the query of a search that reads the key's set, under Identity. Nil where
	// nothing searches the set with the key: search then answers by keywords alone.
	Embedder embed.Embedder
	// Floor is the lowest cosine similarity a meaning row of the key's set may score to be ranked:
	// DefaultFloor, or the floor fitted for the set's model and text.
	Floor float64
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

// Snapshot is what one search reads with, taken from one load of a process's state (Sets.Snapshot):
// the set search reads (State.Read), the embedder configured for that set, which embeds the query,
// and the set's floor. A search and a related-item check each take one before they embed their
// query, so the query's vector, the statement, the floor and every other read of the request name
// one set, never a mix of two (RC4 of dispatch://INFRA-5538).
type Snapshot struct {
	// Set is the set search reads; the zero Set, the embeddings store's, with no current set.
	Set Set
	// Embedder embeds the query for Set; nil with no embedder configured for it, where search
	// answers by keywords alone.
	Embedder embed.Embedder
	// Floor is Set's floor (Key.Floor).
	Floor float64
}

// Sets is a process's registered sets: the State behind an atomic pointer, which Reload replaces.
type Sets struct {
	database          *store.Store
	currentID, nextID int64
	// current and next are the embedders the process registered its current and its next set for,
	// the zero Key for none: their identities (the embeddings store's catalog row names none), and
	// the clients and the floors search reads each set with (Snapshot).
	current, next Key
	state         atomic.Pointer[State]
}

// State is the state the last Register or Reload read.
func (s *Sets) State() *State { return s.state.Load() }

// Snapshot is what a search reads with now, from one load of the state: the set search reads, the
// embedder of that set's key and the key's floor. Before a move it is the current set's, and from
// the moment a Reload reads the move from the current set to the next one, the next set's.
func (s *Sets) Snapshot() Snapshot {
	state := s.state.Load()
	if state == nil || state.Current == nil {
		return Snapshot{}
	}
	read, key := state.Read(), s.current
	if read != state.Current {
		key = s.next
	}
	return Snapshot{Set: *read, Embedder: key.Embedder, Floor: key.Floor}
}

// CurrentIdentity is the identity of the current embedder the process registered, "" with none:
// the identity its current set's vectors are of, the embeddings store's set's among them.
func (s *Sets) CurrentIdentity() string { return s.current.Identity }

// Keys is the embedders the process registered (Register): the current embedder's key and the
// next one's, each nil where it registered none. They are copies, so a reader changes nothing a
// search reads. A search's pipeline version is taken from them (api's searchPipelineInputs):
// they hold every setting of either embedder that the version names, its identity, its query
// deployment, its size, its text version, its floor and its tokens a minute.
func (s *Sets) Keys() Setup {
	var setup Setup
	if s.currentID != 0 {
		current := s.current
		setup.Current = &current
	}
	if s.nextID != 0 {
		next := s.next
		setup.Next = &next
	}
	return setup
}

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
// to its next one is recorded, and publishes what it read for State to answer (publish).
func (s *Sets) Reload(ctx context.Context) error {
	state, err := loadState(ctx, s.database.Pool, s.currentID, s.nextID)
	if err != nil {
		return err
	}
	s.publish(state)
	return nil
}

// publish stores state unless the state published is a later read of the process's two sets: a
// reload that read no move leaves a published move as it stands. Two reloads run at once - the
// listener's on a move's notification (Follow) and the counts loop's after each fold - and
// either may publish after the other read, so without this the older read would overwrite the
// newer and search would move back to the current set until the next reload. A set's identity,
// text version and size never change and a move is recorded once and never deleted, so Moved is
// the one field of a State that moves, and it moves one way.
func (s *Sets) publish(state *State) {
	for {
		published := s.state.Load()
		if published != nil && published.Moved && !state.Moved {
			return
		}
		if s.state.CompareAndSwap(published, state) {
			return
		}
	}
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

// IssuesFilled reads whether set is recorded as holding a row for every issue
// (RecordIssuesFilled). embedqueue's recheck reads it to leave out the step that would build
// every issue's text again (repairsStaleIssues).
func IssuesFilled(ctx context.Context, database *store.Store, set Set) (bool, error) {
	var filled bool
	if err := database.Pool.QueryRow(ctx,
		`select issues_filled_at is not null from public.embedding_sets where id = $1`, set.ID).Scan(&filled); err != nil {
		return false, fmt.Errorf("read whether %s holds every issue: %w", set, err)
	}
	return filled, nil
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
		if dimension := configured.key.Dimension; dimension < 1 || dimension > MaxDimension {
			return nil, fmt.Errorf("register the %s embedder %s's vector set: %d dimensions, where a set holds 1 to %d",
				configured.role, configured.key.Identity, dimension, MaxDimension)
		}
		if client := configured.key.Embedder; client != nil && client.Identity() != configured.key.Identity {
			return nil, fmt.Errorf("register the %s embedder %s's vector set: its client embeds under the identity %s",
				configured.role, configured.key.Identity, client.Identity())
		}
	}
	sets := &Sets{database: database}
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, registrationLock); err != nil {
			return fmt.Errorf("take the vector set registration lock: %w", err)
		}
		var err error
		if setup.Current != nil {
			sets.current = *setup.Current
			if sets.currentID, err = registerKey(ctx, tx, "current", *setup.Current, true); err != nil {
				return err
			}
		}
		if setup.Next != nil {
			sets.next = *setup.Next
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

// movedSetRead is the set of the new store the newest move of search went to, while its catalog
// row is not dropped: the row of embedding_set_moves with the newest moment, and for two moves
// recorded in one moment the one to the greater id.
const movedSetRead = selectSets + ` s
	join public.embedding_set_moves m on m.to_set_id = s.id
	where s.dropped_at is null and s.store = 'embedding_set_rows'
	order by m.moved_at desc, m.to_set_id desc
	limit 1`

// MovedSet is the set a server of this database reads once its setup names that set
// (movedSetRead): the set of the new store the newest move of search went to. ok is false where
// no such move is recorded, and search reads the embeddings store's set, the one set main reads.
// A measurement of a seeded database reads it to know which set it is measuring.
func MovedSet(ctx context.Context, database *store.Store) (set Set, ok bool, err error) {
	rows, err := database.Pool.Query(ctx, movedSetRead)
	if err != nil {
		return Set{}, false, fmt.Errorf("read the vector set search moved to: %w", err)
	}
	set, err = pgx.CollectExactlyOneRow(rows, scanSet)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Set{}, false, nil
	case err != nil:
		return Set{}, false, fmt.Errorf("read the vector set search moved to: %w", err)
	}
	return set, true, nil
}
