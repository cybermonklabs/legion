package speedcorpus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// CensusTable holds, for each corpus a database holds, what its write wrote and measured, keyed
// by the corpus's template Key. It is in a schema of its own, so no table of the product's public
// schema changes and a database cloned from a template carries it: a test reads the corpus it was
// given from the database, whether a Fill wrote it in this test binary or a Bazel action wrote it
// into the archive the test's server was restored from.
const CensusTable = "speed_corpus.census"

// keepCensus writes corpus, as JSON, as key's row of CensusTable, after every write of the corpus
// and every measure of it, so the row is in no measure.
func keepCensus(ctx context.Context, database *store.Store, key string, corpus any) error {
	body, err := json.Marshal(corpus)
	if err != nil {
		return fmt.Errorf("encode the census of %q: %w", key, err)
	}
	for _, statement := range []string{
		`create schema if not exists speed_corpus`,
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
