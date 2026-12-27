package main

import (
	"context"
	"fmt"
	"path/filepath"
)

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

func runSeedTokens(args []string) error {
	fs := newCommandFlagSet("seed-tokens", "[flags]", `one personal agent token for each of person-0 to person-6 through Dispatch, the
token half of seed-lists; writes tokens.json (mode 600)`)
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
