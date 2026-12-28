package store

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// Ranker names the read that finds and orders the keyword candidates of a search of the present.
type Ranker int

const (
	// RankerUndecided is the ranker of the zero SearchRanking.
	RankerUndecided Ranker = iota
	// RankerBM25 ranks with the bm25 indexes of the extension pg_textsearch.
	RankerBM25
	// RankerBuiltin ranks with PostgreSQL's built-in text search.
	RankerBuiltin
	// RankerMoving ranks with the built-in read until every search index is built, then with BM25.
	RankerMoving
)

const (
	textsearchNotOffered = "the server does not offer pg_textsearch"
	textsearchNotLoaded  = "the server offers pg_textsearch and does not load it. To rank with BM25, add pg_textsearch to shared_preload_libraries (on Cloud SQL, set the database flag cloudsql.enable_pg_textsearch to on). Below version 1.6.0, also set pg_textsearch.compress_segments to off. Restart the server, then restart Dispatch"
	textsearchNotAllowed = "the server loads pg_textsearch and Dispatch's login may not create it. To rank with BM25, run CREATE EXTENSION pg_textsearch in this database as an administrator, then restart Dispatch"
	textsearchRefused    = "the server loads pg_textsearch and refused to create it: "
	textsearchNotCreated = "the server loads pg_textsearch, and this database does not hold the extension"
	searchIndexesPending = "the BM25 indexes are being built, and this process ranks with BM25 once they are built"
)

// SearchRanking is how keyword search ranks on a database. Only the store makes one.
type SearchRanking struct {
	ranker  Ranker
	version string
	reason  string
}

func ranksWithBM25(version string) SearchRanking {
	return SearchRanking{ranker: RankerBM25, version: version}
}

func ranksBuiltin(reason string) SearchRanking {
	return SearchRanking{ranker: RankerBuiltin, reason: reason}
}

func movesToBM25(version string) SearchRanking {
	return SearchRanking{ranker: RankerMoving, version: version, reason: searchIndexesPending}
}

func (r SearchRanking) Ranker() Ranker { return r.ranker }

// Version is the version of pg_textsearch that the database holds, empty with RankerBuiltin.
func (r SearchRanking) Version() string { return r.version }

// Reason says why the built-in read answers now, empty with RankerBM25.
func (r SearchRanking) Reason() string { return r.reason }

func (r SearchRanking) needs(indexes []SearchIndex) []SearchIndex {
	if r.ranker != RankerBuiltin {
		return indexes
	}
	return slices.DeleteFunc(slices.Clone(indexes), SearchIndex.bm25)
}

// TextsearchNotLoadedError refuses a database that holds the extension pg_textsearch on a server
// that does not load the extension's library.
type TextsearchNotLoadedError struct{ Version string }

func (e *TextsearchNotLoadedError) Error() string {
	return "dispatch: refusing to start: this database holds the extension pg_textsearch " + e.Version + ", and its server does not load the extension's library, so every read and write of the search table would fail. Add pg_textsearch to shared_preload_libraries (on Cloud SQL, set the database flag cloudsql.enable_pg_textsearch to on). Below version 1.6.0, also set pg_textsearch.compress_segments to off. Then restart the server. To stop using BM25 instead: stop Dispatch, load the library, run DROP EXTENSION pg_textsearch CASCADE, unload the library, restart the server, then start Dispatch."
}

type textsearchState struct {
	installed string
	offered   bool
	loaded    bool
}

func readTextsearchState(ctx context.Context, q Queryer) (state textsearchState, err error) {
	if err := q.QueryRow(ctx, `select coalesce((select extversion from pg_extension where extname = 'pg_textsearch'), ''),
		exists (select from pg_available_extensions where name = 'pg_textsearch'),
		coalesce(current_setting('pg_textsearch.library_version', true), '') <> ''`).
		Scan(&state.installed, &state.offered, &state.loaded); err != nil {
		return textsearchState{}, fmt.Errorf("read whether the database can rank with BM25: %w", err)
	}
	return state, nil
}

func (state textsearchState) ranking(refusal error) (SearchRanking, error) {
	switch {
	case state.installed != "" && state.loaded:
		return ranksWithBM25(state.installed), nil
	case state.installed != "":
		return SearchRanking{}, &TextsearchNotLoadedError{Version: state.installed}
	case !state.offered:
		return ranksBuiltin(textsearchNotOffered), nil
	case !state.loaded:
		return ranksBuiltin(textsearchNotLoaded), nil
	case refusal == nil:
		return ranksBuiltin(textsearchNotCreated), nil
	}
	answered := ReadSQLState(refusal)
	switch {
	case answered.Is(pgerrcode.InsufficientPrivilege):
		return ranksBuiltin(textsearchNotAllowed), nil
	case answered.PgError() != nil:
		return ranksBuiltin(textsearchRefused + answered.PgError().Error()), nil
	}
	return ranksBuiltin(textsearchRefused + refusal.Error()), nil
}

func readSearchRanking(ctx context.Context, q Queryer, refusal error) (SearchRanking, error) {
	state, err := readTextsearchState(ctx, q)
	if err != nil {
		return SearchRanking{}, err
	}
	return state.ranking(refusal)
}

func createTextsearchWhereLoaded(ctx context.Context, tx pgx.Tx) (SearchRanking, error) {
	state, err := readTextsearchState(ctx, tx)
	if err != nil {
		return SearchRanking{}, err
	}
	if state.installed != "" || !state.offered || !state.loaded {
		return state.ranking(nil)
	}
	refusal := pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error {
		_, err := savepoint.Exec(ctx, `create extension if not exists pg_textsearch with schema public`)
		return err
	})
	if ReadSQLState(refusal).Is(pgerrcode.LockNotAvailable) {
		return SearchRanking{}, refusal
	}
	return readSearchRanking(ctx, tx, refusal)
}

type transaction func(ctx context.Context, fn func(context.Context, pgx.Tx) error) error

func (s *Store) decideSearchRanking(ctx context.Context, in transaction) (SearchRanking, error) {
	var ranking SearchRanking
	attempt := func(ctx context.Context, decide func(context.Context, pgx.Tx) (SearchRanking, error)) error {
		return in(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
			if err := s.locking.Pin(ctx, tx); err != nil {
				return fmt.Errorf("pin the runner's settings: %w", err)
			}
			ranking, err = decide(ctx, tx)
			return err
		})
	}
	err := s.locking.RetryTableLockTimeouts(ctx, "the creation of pg_textsearch", "pg_extension", func(ctx context.Context) error {
		return attempt(ctx, createTextsearchWhereLoaded)
	})
	if refusal := err; ReadSQLState(refusal).Is(pgerrcode.LockNotAvailable) {
		err = attempt(ctx, func(ctx context.Context, tx pgx.Tx) (SearchRanking, error) {
			return readSearchRanking(ctx, tx, refusal)
		})
	}
	if err != nil {
		return SearchRanking{}, err
	}
	s.decidedRanking().Store(&ranking)
	return ranking, nil
}

// DecideSearchRanking decides how keyword search ranks for a serving process whose migrations a
// separate run applied, and creates the extension pg_textsearch where the server loads its
// library. It waits for no migration key, which the next release's migrate run can hold for a
// whole index build while this server restarts.
func (s *Store) DecideSearchRanking(ctx context.Context) (SearchRanking, error) {
	return s.decideSearchRanking(ctx, func(ctx context.Context, fn func(context.Context, pgx.Tx) error) error {
		return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error { return fn(ctx, tx) })
	})
}

func (s *Store) searchRanking(ctx context.Context, q Queryer) (SearchRanking, error) {
	if decided := s.decidedRanking().Load(); decided != nil {
		return *decided, nil
	}
	return readSearchRanking(ctx, q, nil)
}

// SettleSearchRanking is the boot's last step on the ranking, once the migrations are done. It
// records a built-in boot in the database, and only that record makes a later boot with BM25 and a
// missing search index a move, which answers from the built-in read until the indexes are built.
func (s *Store) SettleSearchRanking(ctx context.Context) (SearchRanking, error) {
	ranking, err := s.searchRanking(ctx, s.Pool)
	if err != nil {
		return SearchRanking{}, err
	}
	switch ranking.ranker {
	case RankerBuiltin:
		if _, err := s.Pool.Exec(ctx, `insert into search_builtin_ranking (singleton)
			select true where not exists (select from pg_extension where extname = 'pg_textsearch')
			on conflict do nothing`); err != nil {
			return SearchRanking{}, fmt.Errorf("record that keyword search ranks with the built-in text search: %w", err)
		}
	case RankerBM25:
		var recorded bool
		if err := s.Pool.QueryRow(ctx, `select exists (select from search_builtin_ranking)`).Scan(&recorded); err != nil {
			return SearchRanking{}, fmt.Errorf("read whether an earlier boot ranked with the built-in text search: %w", err)
		}
		if !recorded {
			break
		}
		missing, err := missingSearchIndexes(ctx, s.Pool, ranking)
		if err != nil {
			return SearchRanking{}, err
		}
		if missing != 0 {
			ranking = movesToBM25(ranking.version)
		} else if err := s.forgetBuiltinRanking(ctx); err != nil {
			return SearchRanking{}, err
		}
	}
	s.decidedRanking().Store(&ranking)
	return ranking, nil
}

func (s *Store) forgetBuiltinRanking(ctx context.Context) error {
	if _, err := s.Pool.Exec(ctx, `delete from search_builtin_ranking`); err != nil {
		return fmt.Errorf("remove the record of the built-in text search: %w", err)
	}
	return nil
}

// EndSearchMove ends this process's move to BM25 once every search index is built, and answers
// ended the one time it does. A failed removal of the record changes nothing: searches rank with
// BM25 all the same, and the next boot ends the move.
func (s *Store) EndSearchMove(ctx context.Context) (ranking SearchRanking, ended bool, err error) {
	moving := s.decidedRanking().Load()
	if moving == nil {
		return SearchRanking{}, false, nil
	}
	if moving.ranker != RankerMoving {
		return *moving, false, nil
	}
	missing, err := missingSearchIndexes(ctx, s.Pool, *moving)
	if err != nil || missing != 0 {
		return *moving, false, err
	}
	if err := s.forgetBuiltinRanking(ctx); err != nil {
		return *moving, false, err
	}
	ranked := ranksWithBM25(moving.version)
	if !s.decidedRanking().CompareAndSwap(moving, &ranked) {
		return *s.decidedRanking().Load(), false, nil
	}
	return ranked, true, nil
}

// SearchRead is how a search of the present finds its keyword candidates now.
type SearchRead struct {
	Builtin bool           // the built-in read answers, not the BM25 read
	Missing SearchIndexSet // the indexes of the ranking that are not built yet
}

// SearchRead reads how a search finds its keyword candidates now. On a Store where nothing decided
// it reads the database's state on each call, and creates nothing.
func (s *Store) SearchRead(ctx context.Context, q Queryer) (SearchRead, error) {
	ranking, err := s.searchRanking(ctx, q)
	if err != nil {
		return SearchRead{}, err
	}
	missing, err := missingSearchIndexes(ctx, q, ranking)
	if err != nil {
		return SearchRead{}, err
	}
	return SearchRead{Builtin: ranking.ranker == RankerBuiltin || ranking.ranker == RankerMoving && missing != 0, Missing: missing}, nil
}

var textsearchCreations = []string{
	"\ncreate extension if not exists pg_textsearch;\n",
	"\nCREATE EXTENSION IF NOT EXISTS pg_textsearch WITH SCHEMA public;\n",
}

func createsTextsearch(migration pgmigrate.Migration) bool {
	return slices.ContainsFunc(textsearchCreations, func(statement string) bool {
		return strings.Contains(migration.SQL, statement)
	})
}

func withoutTextsearchCreation(migrations []pgmigrate.Migration) []pgmigrate.Migration {
	stripped := slices.Clone(migrations)
	for i := range stripped {
		for _, statement := range textsearchCreations {
			stripped[i].SQL = strings.ReplaceAll(stripped[i].SQL, statement, "\n")
		}
	}
	return stripped
}
