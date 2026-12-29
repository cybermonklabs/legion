// Package searchcorpus writes the corpora of the search-at-a-cut cases through Dispatch's API. A
// Bazel action writes each one once (cmd/buildsearchcorpus, //bazel/postgres:search_corpus_snapshot),
// so a case on the server restored from its archive clones the corpus; a test anywhere else writes
// it through its own server.
package searchcorpus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// CensusTable holds, for each corpus a database holds, what its write wrote and measured, keyed by
// the corpus's template Key. It is in a schema of its own, so no table of the product's schema
// changes and a database cloned from the template carries it.
const CensusTable = "search_corpus.census"

// keepCensus writes corpus, as JSON, as key's row of CensusTable, after every write and measure of
// the corpus, so the row is in no measure.
func keepCensus(ctx context.Context, database *store.Store, key string, corpus any) error {
	body, err := json.Marshal(corpus)
	if err != nil {
		return fmt.Errorf("encode the census of %q: %w", key, err)
	}
	for _, statement := range []string{
		`create schema if not exists search_corpus`,
		`create table if not exists ` + CensusTable + ` (key text primary key, corpus jsonb not null)`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			return fmt.Errorf("make %s: %w", CensusTable, err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `insert into `+CensusTable+` (key, corpus) values ($1, $2)`, key, body); err != nil {
		return fmt.Errorf("keep the census of %q: %w", key, err)
	}
	return nil
}

// readCensus decodes key's row of CensusTable into corpus.
func readCensus(ctx context.Context, database *store.Store, key string, corpus any) error {
	var body []byte
	err := database.Pool.QueryRow(ctx, `select corpus from `+CensusTable+` where key = $1`, key).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%s holds no census of %q: no write of that corpus made this database", CensusTable, key)
	}
	if err != nil {
		return fmt.Errorf("read the census of %q from %s: %w", key, CensusTable, err)
	}
	if err := json.Unmarshal(body, corpus); err != nil {
		return fmt.Errorf("decode the census of %q: %w", key, err)
	}
	return nil
}
