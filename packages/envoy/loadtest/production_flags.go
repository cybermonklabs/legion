package main

import (
	"context"
	"time"

	"golang.org/x/oauth2"
)

const productionFlagsFile = "production-flags.json"

type productionFlags struct {
	Instance        string            `json:"instance"`
	ReadAt          time.Time         `json:"read_at"`
	Tier            string            `json:"tier"`
	Edition         string            `json:"edition"`
	DatabaseVersion string            `json:"database_version"`
	Flags           map[string]string `json:"flags"`
}

func runProductionFlags(args []string) error {
	return productionFlagsCommand(context.Background(), args, googleTokenSource, time.Now)
}

func productionFlagsCommand(ctx context.Context, args []string, tokenSource func(context.Context) (oauth2.TokenSource, error), now func() time.Time) error {
	return parseCommandFlags(newCommandFlagSet("production-flags", "", "Not made yet."), nil)
}

func (p productionFlags) changes(before productionFlags) []string { return nil }
