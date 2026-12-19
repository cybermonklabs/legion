package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"path/filepath"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
)

// listSeedSizes are the sizes of the list seed on the stack, c-limits' corpus of
// dispatch://INFRA-7293: 22,890 roster sessions, a person with 10,000 marks and 10,000 threads to
// ten sessions and one with 10,000 threads to 10,000 sessions, an issue with 10,000 comments and
// 10,000 events and a document with 10,000 comments. They are the page tests' own sizes, so the
// stack measures the routes on the corpus whose rows read those tests bound.
func listSeedSizes() listseed.Sizes { return listseed.TestSizes() }

// expireListRoster makes the roster the list seed stored stale. The seed stores it for ten years,
// so that a test reads it with no listener; on the stack, Dispatch has to ask the listener's
// front for its roster as production asks its listener, once each stored answer is
// routeRosterTTL old, so the first read of every step fetches and stores the front's answer. A
// later answer Dispatch stored over the seed's in the meantime is left alone: it expires by
// itself.
const expireListRoster = `update public.route_roster set expires_at = sent_at where sent_at = $1`

// seedLists writes the list seed of sizes on the database db reaches, which Dispatch serves, and
// makes its stored roster stale.
func seedLists(ctx context.Context, db listseed.DB, sizes listseed.Sizes) (listseed.Corpus, error) {
	corpus, err := listseed.Seed(ctx, db, sizes)
	if err != nil {
		return corpus, err
	}
	if _, err := db.Exec(ctx, expireListRoster, corpus.RosterSentAt); err != nil {
		return corpus, fmt.Errorf("make the list seed's stored roster stale: %w", err)
	}
	return corpus, nil
}

// runSeedLists is `loadgen seed-lists`, which `stack.sh seed --corpus dispatch-seed` runs while
// Dispatch serves the database the seed builds: the list seed (listseed.Seed, the one body the
// page tests seed too) at listSeedSizes, over a direct connection to Postgres, then one personal
// agent token for each of person-0 to person-6, minted through Dispatch's own route as that
// person, so each token is a row of the seed's template and of every clone of it. The tokens are
// kept in $LOADTEST_ROOT/tokens.json, readable by its owner alone, which a route of the token
// identity reads.
func runSeedLists(args []string) error {
	fs := flag.NewFlagSet("seed-lists", flag.ExitOnError)
	var ef endpointFlags
	ef.register(fs)
	tokensOut := fs.String("tokens-out", "", "where the people's agent tokens are written, mode 600 (default $LOADTEST_ROOT/"+tokensFileName+")")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *tokensOut == "" {
		*tokensOut = filepath.Join(loadtestRoot(), tokensFileName)
	}
	ep, err := ef.resolve()
	if err != nil {
		return err
	}
	if ep.pg == "" {
		return errors.New("no Postgres URL: the stack's stack.json names none, and -pg was not given")
	}
	ctx := context.Background()
	if err := checkStack(ctx, ep); err != nil {
		return err
	}
	conn, err := pgx.Connect(ctx, ep.pg)
	if err != nil {
		return fmt.Errorf("connect to Postgres for the list seed: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	sizes := listSeedSizes()
	corpus, err := seedLists(ctx, conn, sizes)
	if err != nil {
		return err
	}
	fmt.Printf("seed-lists: %d roster sessions, %d asks, %s with %d comments and %d events, document %s with %d comments, %d people (person-0 to person-%d)\n",
		len(corpus.Sessions), len(corpus.Asks)+2, listseed.BigIssue, sizes.IssueComments, sizes.IssueEvents,
		corpus.BigDocument, sizes.DocumentComments, len(corpus.People), len(corpus.People)-1)
	tokens, err := mintTokens(ctx, newAPI(ep.dispatch, ep.token, 4))
	if err != nil {
		return err
	}
	if err := writeTokens(*tokensOut, tokens); err != nil {
		return err
	}
	fmt.Printf("seed-lists: %d personal agent tokens in %s\n", len(tokens), *tokensOut)
	return nil
}
