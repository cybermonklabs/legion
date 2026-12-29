package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type searchPoolFile struct {
	CopySHA256    string
	ProfileSHA256 string
	Terms         [5][]string
	Projects      []searchPoolProjectFile
	Total         int64
	Source        string
	PreparationNS int64
	Bytes         int64
}
type searchPoolProjectFile struct {
	Key   string
	Items int64
	Keys  [5][]searchPoolKeyFile
}
type searchPoolKeyFile struct {
	Text    string
	Class   int
	Lexemes []string
}

func writeSearchPoolFile(path string, pools *searchPools, copySHA, profileSHA string) error {
	out := searchPoolFile{CopySHA256: copySHA, ProfileSHA256: profileSHA, Terms: pools.terms, Total: pools.total, Source: pools.source, PreparationNS: int64(pools.duration), Bytes: pools.bytes}
	for _, project := range pools.projects {
		row := searchPoolProjectFile{Key: project.key, Items: project.items}
		for class, keys := range project.keys {
			for _, key := range keys {
				row.Keys[class] = append(row.Keys[class], searchPoolKeyFile{Text: key.text, Class: key.class, Lexemes: key.lexemes})
			}
		}
		out.Projects = append(out.Projects, row)
	}
	bytes, err := json.Marshal(out)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return os.WriteFile(path, bytes, 0600)
}

func readSearchPoolFile(path, copySHA, profileSHA string) (*searchPools, error) {
	bytes, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var in searchPoolFile
	if err := json.Unmarshal(bytes, &in); err != nil {
		return nil, err
	}
	if in.CopySHA256 != copySHA || in.ProfileSHA256 != profileSHA {
		return nil, fmt.Errorf("private search pool file belongs to another copy record or search profile")
	}
	out := &searchPools{terms: in.Terms, total: in.Total, source: in.Source, duration: time.Duration(in.PreparationNS), bytes: in.Bytes, prepared: true}
	for _, project := range in.Projects {
		row := searchProjectPool{key: project.Key, items: project.Items}
		for class, keys := range project.Keys {
			for _, key := range keys {
				row.keys[class] = append(row.keys[class], searchKey{text: key.Text, class: key.Class, lexemes: key.Lexemes})
			}
		}
		out.projects = append(out.projects, row)
	}
	return out, nil
}

func runSearchPrepare(args []string) error {
	fs := newCommandFlagSet("search-prepare", "-profile FILE -copy FILE -pg-file FILE -out PRIVATE_FILE -plan-dir DIR", "Prepares copy-derived private search pools before neighbour load and warm-up, and writes an aggregate availability plan.")
	profile := fs.String("profile", "", "aggregate search-text profile")
	copyPath := fs.String("copy", "", "copy record")
	pgFile := fs.String("pg-file", "", "file holding the copy's PostgreSQL DSN")
	out := fs.String("out", "", "private pool file outside the public step directory")
	planDir := fs.String("plan-dir", "", "public step directory for search-plan.json")
	replace := fs.Bool("replace-missing", false, "explicit diagnostic replacement of unavailable classes/groups")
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
		raw, err := os.ReadFile(*pgFile)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
		defer cancel()
		conn, err := pgx.Connect(ctx, strings.TrimSpace(string(raw)))
		if err != nil {
			return fmt.Errorf("connect search preparation database: %w", err)
		}
		defer func() { _ = conn.Close(context.Background()) }()
		pools, err = loadSearchPoolsWithProgress(ctx, conn, input.Profile, func(step string) { log.Printf("search preparation: %s", step) })
		if err != nil {
			return err
		}
		if err := writeSearchPoolFile(*out, pools, copySHA, input.SHA256); err != nil {
			return err
		}
		pools.prepared = true
	} else {
		log.Printf("search preparation: reusing this runner's copy/profile-pinned pools")
	}
	prepared, err := (&searchSampler{input: input, pools: pools, replaceMissing: *replace}).writePreparedPlan(*planDir)
	if err != nil {
		return err
	}
	log.Print(searchAvailabilityLine(prepared.Availability))
	return nil
}
