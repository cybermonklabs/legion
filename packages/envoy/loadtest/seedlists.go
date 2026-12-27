package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
)

func listSeedSizes() listseed.Sizes { return listseed.TestSizes() }

const expireListRoster = `update public.route_roster set expires_at = sent_at where sent_at = $1`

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

func runSeedLists(args []string) error {
	fs := newCommandFlagSet("seed-lists", "[flags]", `the list seed of dispatch://INFRA-7293 (listseed.Seed: 22,890 roster sessions, people
with 10,000 marks and threads, an issue and a document with 10,000 comments) by SQL,
then one personal agent token for each of person-0 to person-6 through Dispatch;
writes tokens.json (mode 600)`)
	var ef endpointFlags
	ef.register(fs)
	tokensOut := fs.String("tokens-out", "", "where the people's agent tokens are written, mode 600 (default $LOADTEST_ROOT/"+tokensFileName+")")
	if err := parseCommandFlags(fs, args); err != nil {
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
	tokens, err := seedTokens(ctx, ep, *tokensOut)
	if err != nil {
		return err
	}
	fmt.Printf("seed-lists: %d personal agent tokens in %s\n", len(tokens), *tokensOut)
	return nil
}
