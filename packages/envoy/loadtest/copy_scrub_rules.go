package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/scanner"
	"go/token"
	"io/fs"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
)

const copyStepScrubRules = "scrub-rules"

// copyScrubSources is the code that decides which rows a scrub takes as private and what stands in
// their place. The digest also holds copyServerVocabulary, the words that the scrub keeps whatever the
// database holds. It holds neither the role names and the schema's check and enum words, which the scrub
// reads from the database and keeps too, nor what the scrub calls in Dispatch's own packages, nor the
// triggers that the multiply pauses.
//
//go:embed copy_checkpoint.go copy_code_owners.go copy_empty_columns.go copy_owed_marks.go copy_private_ids.go copy_private_paths.go
//go:embed copy_private_text.go copy_references.go copy_rename.go copy_rules.go copy_scrub.go
//go:embed copy_typed_json.go copy_version_chain.go copy_version_forms.go copy_version_text.go copy_vocabulary.go copy_workflow.go
var copyScrubSources embed.FS

var copyScrubRules = sync.OnceValues(digestScrubRules)

func digestScrubRules() (string, error) { return digestSources(copyScrubSources, copyServerVocabulary) }

// digestSources digests the Go files of sources by their tokens, and words: another comment leaves a
// copy usable, and any other change needs no number that somebody must remember to raise.
func digestSources(sources fs.FS, words map[string]bool) (string, error) {
	files, err := fs.ReadDir(sources, ".")
	if err != nil {
		return "", err
	}
	digest := sha256.New()
	for _, file := range files {
		text, err := fs.ReadFile(sources, file.Name())
		if err != nil {
			return "", err
		}
		fmt.Fprintf(digest, "%s\n", file.Name())
		var tokens scanner.Scanner
		tokens.Init(token.NewFileSet().AddFile(file.Name(), -1, len(text)), text, nil, 0)
		for {
			_, tok, literal := tokens.Scan()
			if tok == token.EOF {
				break
			}
			if tok == token.SEMICOLON {
				literal = ""
			}
			fmt.Fprintf(digest, "%s %s\n", tok, literal)
		}
	}
	for _, word := range slices.Sorted(maps.Keys(words)) {
		fmt.Fprintf(digest, "%s\n", word)
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

// copyScrubIdentity is what decides a scrub's outcome over one source. The copy holds it from before
// the scrub's first write, as digests: a scrubbed copy holds no private project's key, and its seed
// would tell which made-up word stands for which guess.
type copyScrubIdentity struct {
	Rules           string `json:"rules"`
	Seed            string `json:"seed"`
	PrivateProjects string `json:"private_projects"`
}

func (o copyOptions) scrubSeed() uint64 {
	return cmp.Or(o.ScrubSeed, copyDefaultScrubSeed)
}

func (o copyOptions) scrubIdentity() (copyScrubIdentity, error) {
	rules, err := copyScrubRules()
	if err != nil {
		return copyScrubIdentity{}, fmt.Errorf("digest the scrub's rules: %w", err)
	}
	digest := func(text string) string {
		sum := sha256.Sum256([]byte(text))
		return hex.EncodeToString(sum[:])
	}
	seed := strconv.FormatUint(o.scrubSeed(), 10)
	projects := slices.Sorted(slices.Values(o.PrivateProjects))
	return copyScrubIdentity{
		Rules:           rules,
		Seed:            digest(seed),
		PrivateProjects: digest(seed + " " + strings.Join(slices.Compact(projects), ",")),
	}, nil
}

// requireScrubIdentity refuses a database that another scrub than opts's has written: its names are
// replaced, and no rule can tell again which of them were private. A restore that no scrub has
// written passes, whatever it holds and however old it is. -check-complete may leave out which
// projects were private, and then compares the rules and the seed alone.
func (p copyProgress) requireScrubIdentity(ctx context.Context, opts copyOptions) error {
	var scrubbed, foreign bool
	if err := p.pool.QueryRow(ctx, `select coalesce(bool_or(copy_id = $1), false), coalesce(bool_or(copy_id <> $1), false)
		from public.loadtest_copy_progress where step = any($2::text[])`,
		p.copyID, []string{copyStepScrub, copyStepScrubIDs, copyStepScrubStage}).Scan(&scrubbed, &foreign); err != nil {
		return fmt.Errorf("read whether a scrub has written the database: %w", err)
	}
	const restore = "names that a scrub replaced cannot be classified again: restore the dump afresh and copy it under a new copy id"
	if foreign {
		return fmt.Errorf("copy %q: the scrub of another copy id has written this database; %s", p.copyID, restore)
	}
	if !scrubbed {
		return nil
	}
	want, err := opts.scrubIdentity()
	if err != nil {
		return err
	}
	want.Rules = cmp.Or(opts.AcceptScrubRules, want.Rules)
	var raw []byte
	err = p.pool.QueryRow(ctx, `select record from public.loadtest_copy_progress
		where copy_id = $1 and step = $2 and table_name = '' and replica = 0`, p.copyID, copyStepScrubRules).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("copy %q does not say which privacy rules scrubbed it; %s", p.copyID, restore)
	}
	if err != nil {
		return fmt.Errorf("read the privacy rules of copy %q: %w", p.copyID, err)
	}
	var held copyScrubIdentity
	if err := json.Unmarshal(raw, &held); err != nil {
		return fmt.Errorf("decode the privacy rules of copy %q: %w", p.copyID, err)
	}
	var others []string
	remedy := restore
	if held.Rules != want.Rules {
		others = append(others, "privacy rules")
	}
	if held.Seed != want.Seed {
		others = append(others, "-scrub-seed")
	} else if (opts.PrivateProjects != nil || !opts.CheckComplete) && held.PrivateProjects != want.PrivateProjects {
		others = append(others, "-private-projects")
		remedy = "names that a scrub replaced cannot be classified again, and the same dump still calls the project public: " + closedProjectsRemedy + ", which is copied under a new copy id"
	}
	if len(others) > 0 {
		return fmt.Errorf("copy %q was scrubbed with other %s; %s", p.copyID, strings.Join(others, " and other "), remedy)
	}
	return nil
}

func (p copyProgress) saveScrubIdentity(ctx context.Context, opts copyOptions) error {
	identity, err := opts.scrubIdentity()
	if err != nil {
		return err
	}
	raw, err := json.Marshal(identity)
	if err != nil {
		return err
	}
	return p.markRaw(ctx, p.pool, copyStepScrubRules, "", 0, raw)
}
