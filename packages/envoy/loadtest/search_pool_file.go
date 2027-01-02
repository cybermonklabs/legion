package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/jackc/pgx/v5"
)

type searchPoolFile struct {
	CopySHA256    string
	ProfileSHA256 string
	Pools         *searchPools
}

func writeSearchPoolFile(path string, pools *searchPools, copySHA, profileSHA string) error {
	b, err := json.Marshal(searchPoolFile{CopySHA256: copySHA, ProfileSHA256: profileSHA, Pools: pools})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

func readSearchPoolFile(path, copySHA, profileSHA string) (*searchPools, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var in searchPoolFile
	if err := json.Unmarshal(b, &in); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if in.Pools == nil || in.CopySHA256 != copySHA || in.ProfileSHA256 != profileSHA {
		return nil, fmt.Errorf("%s holds no search pools of this copy record and search profile", path)
	}
	in.Pools.prepared = true
	return in.Pools, nil
}

func runSearchPrepare(args []string) error {
	fs := newCommandFlagSet("search-prepare", "-profile FILE -copy FILE -pg-file FILE -out FILE -plan-dir DIR", "Picks the words, phrases and issue keys of a copy that a replay's searches draw from, before any load, and writes the\n"+
		"share of the profile's searches that the copy cannot supply to search-plan.json. A file of this copy and profile is used again.")
	profile := fs.String("profile", "", "the search profile, as -search-profile of loadgen run (required)")
	copyPath := fs.String("copy", "", "the copy record, copy.json of loadgen copy (required)")
	pgFile := fs.String("pg-file", "", "file holding the copy's Postgres URL, so no password reaches the command line (required)")
	out := fs.String("out", "", "file for the picked words and keys, which are the copy's text: keep it out of the step's directory (required)")
	planDir := fs.String("plan-dir", "", "directory for search-plan.json, which holds counts and shares alone (required)")
	replace := fs.Bool("replace-missing", false, "as -search-replace-missing of loadgen run")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if *profile == "" || *copyPath == "" || *pgFile == "" || *out == "" || *planDir == "" {
		return fmt.Errorf("-profile, -copy, -pg-file, -out and -plan-dir are required")
	}
	input, err := readSearchProfile(*profile)
	if err != nil {
		return err
	}
	_, copySHA, err := readCopyRecordPath(*copyPath)
	if err != nil {
		return err
	}
	pools, err := readSearchPoolFile(*out, copySHA, input.SHA256)
	if err != nil {
		log.Printf("search preparation: reading the copy, since %v", err)
		if pools, err = readCopySearchPools(*pgFile, input.Profile); err != nil {
			return err
		}
		if err := writeSearchPoolFile(*out, pools, copySHA, input.SHA256); err != nil {
			return err
		}
		pools.prepared = true
	}
	prepared, err := (&searchSampler{input: input, pools: pools, replaceMissing: *replace}).writePreparedPlan(*planDir)
	if err != nil {
		return err
	}
	log.Print(searchAvailabilityLine(prepared.Availability))
	if prepared.Quotes != nil {
		log.Printf("search text before any load: %s", prepared.Quotes.Largest)
	}
	return nil
}

func readCopySearchPools(pgFile string, profile searchProfile) (*searchPools, error) {
	dsn, err := os.ReadFile(pgFile)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), searchPrepareBound)
	defer cancel()
	conn, err := pgx.Connect(ctx, strings.TrimSpace(string(dsn)))
	if err != nil {
		return nil, fmt.Errorf("connect to the copy: %w", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	return loadSearchPools(ctx, conn, profile, func(step string) { log.Printf("search preparation: %s", step) })
}
