package main

import (
	"context"
	"flag"
	"fmt"
	"path/filepath"
)

// seedTokens mints one personal agent token for each of person-0 to person-6 through Dispatch's
// own route, each sent as that person (mintTokens), and keeps their plaintexts in path, readable
// by its owner alone (writeTokens): the token half of loadgen seed-lists, which loadgen
// seed-tokens runs alone.
func seedTokens(ctx context.Context, ep endpoints, path string) (personTokens, error) {
	tokens, err := mintTokens(ctx, newAPI(ep.dispatch, ep.token, 4))
	if err != nil {
		return nil, err
	}
	if err := writeTokens(path, tokens); err != nil {
		return nil, err
	}
	return tokens, nil
}

// runSeedTokens is `loadgen seed-tokens`, which `stack.sh seed --corpus issue-lists` runs while
// Dispatch serves the database the seed builds, after the stack's own seed: the people's agent
// tokens (seedTokens), each a row of the seed's template and of every clone of it, which a route
// of the token identity and `run-step.sh --probe` read, without the list seed that seed-lists
// writes beside them.
func runSeedTokens(args []string) error {
	fs := flag.NewFlagSet("seed-tokens", flag.ExitOnError)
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
	ctx := context.Background()
	if err := checkStack(ctx, ep); err != nil {
		return err
	}
	tokens, err := seedTokens(ctx, ep, *tokensOut)
	if err != nil {
		return err
	}
	fmt.Printf("seed-tokens: %d personal agent tokens in %s\n", len(tokens), *tokensOut)
	return nil
}
