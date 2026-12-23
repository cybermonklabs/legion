//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
)

// WriteSearchSplit writes the split's psql scripts into directory. The first call writes the
// subject queries alone. Once subjects.json exists, it uses the disposable fixture database
// to prepare the actual texts and render split.sql, split.json and split-read/.
// For each word, form and statement it takes runs on each side, alternating the baseline
// and current statement, each side's run followed by its rank-free run. Each run is
// `explain (analyze, buffers, verbose, format json) execute` of the prepared statement
// with its literals, in a read-only transaction
// that is rolled back, under `plan_cache_mode = force_custom_plan`, as production's first runs of a
// statement plan it, and searchMeaningScan's settings, not the bound beginSearchScan sets ahead of
// them (TestStatementTimings says why a measurement leaves it out). Each run carries no statement
// bound of its own. The seeded database bounds nothing. On production the read-only login holds
// every statement to 30 s and refuses a `SET` of `statement_timeout`. psql writes each plan under
// plans/ by the name split.json gives it.
//
// Beside split.sql it writes the production form, split-read/ (writeSearchSplitRead): the same
// runs in the same order, one file each, every file `set local search_path = public`, the same
// settings and `explain (analyze, buffers, verbose, format json)` of the statement with its values
// written in (searchSplitWrittenIn), and list.tsv, which names each file, the plan file it writes
// (the one split.sql writes for that run) and its part (searchSplitPlanKind). After the split's
// runs come the joined statement's plans (searchSplitJoinedFile, searchSplitJoinedRuns): where the
// one-project form runs another meaning statement, the same number of runs a side of the joined
// one, alternating; for each word and side its custom plan explained without ANALYZE; and for each
// side its generic plan, `explain (generic_plan, verbose, format json)` of the text with its
// parameters under searchMeaningScan's settings. split.sql runs none of them. Every text a file
// writes values into is prepared again on the migrated database, which must find no parameter
// left, and every generic plan is explained there, so that a text Postgres cannot type fails here
// rather than on production.
//
// When databaseURL is provided, the subjects must also agree with benchtime's direct reads.
func WriteSearchSplit(ctx context.Context, output io.Writer, directory, fixtureURL, databaseURL, passOver string, runs int) (result error) {
	if directory == "" {
		return errors.New("--corpus is required")
	}
	if runs < 3 || runs%2 == 0 {
		return fmt.Errorf("--runs=%d; want an odd number of runs, 3 or more, so each side has a middle run and a spread", runs)
	}
	out, err := filepath.Abs(directory)
	if err != nil {
		return fmt.Errorf("resolve --corpus: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(out, "plans"), 0o755); err != nil {
		return fmt.Errorf("make the plans directory: %w", err)
	}
	if err := writeSearchSplitFile(filepath.Join(out, "subjects.sql"), searchSplitSubjectsSQL); err != nil {
		return err
	}
	if err := writeSearchSplitFile(filepath.Join(out, "subjects-read.sql"), searchSplitSubjectsRead(passOver)); err != nil {
		return err
	}
	raw, err := os.ReadFile(filepath.Join(out, "subjects.json"))
	if os.IsNotExist(err) {
		_, err := fmt.Fprintf(output, "wrote %s; run it against the database measured, then run search-split-script again:\n  psql \"$URL\" -X -q -At -v ON_ERROR_STOP=1 -f %s -o %s\n"+
			"or, through the read login's command, its production form %s, which passes over the words --pass-over lists:\n  psql -X -q -w -v ON_ERROR_STOP=1 -A -t --single-transaction -c 'SET TRANSACTION READ ONLY' -f - \"$CONNINFO\" < %s > %s\n",
			filepath.Join(out, "subjects.sql"), filepath.Join(out, "subjects.sql"), filepath.Join(out, "subjects.json"),
			filepath.Join(out, "subjects-read.sql"), filepath.Join(out, "subjects-read.sql"), filepath.Join(out, "subjects.json"))
		return err
	}
	if err != nil {
		return fmt.Errorf("read subjects.json: %w", err)
	}
	if fixtureURL == "" {
		return errors.New("--fixture-database-url is required once subjects.json exists")
	}
	var subjects searchSplitSubjects
	if err := json.Unmarshal(raw, &subjects); err != nil {
		return fmt.Errorf("decode subjects.json: %w\n%s", err, raw)
	}
	for name, value := range map[string]string{
		"project": subjects.Project, "issue": subjects.Issue, "model": subjects.Model,
		"query_vector": subjects.QueryVector, "rare": subjects.Rare, "medium": subjects.Medium, "common": subjects.Common,
	} {
		if value == "" {
			return fmt.Errorf("subjects.json names no %s, so the database measured holds no such subject:\n%s", name, raw)
		}
	}
	if databaseURL != "" {
		runner, err := benchtime.Connect(ctx, databaseURL, output)
		if err != nil {
			return err
		}
		if err := errors.Join(requireBenchtimeSubjects(ctx, runner, subjects), runner.Close()); err != nil {
			return err
		}
	}
	settings := append([]string{"set local plan_cache_mode = force_custom_plan"}, searchMeaningScan...)

	statements, err := searchSplitStatements()
	if err != nil {
		return err
	}
	split, err := searchSplitRuns(ctx, subjects, runs, settings, statements)
	if err != nil {
		return err
	}
	joined, err := searchSplitJoinedRuns(ctx, subjects, runs, settings, statements)
	if err != nil {
		return err
	}
	list := slices.Concat(split, joined)
	manifest := searchSplitManifest{Subjects: subjects, Runs: runs, Settings: settings}
	texts := map[string]string{}
	for _, run := range list {
		if run.kind == searchSplitPlanSplit {
			manifest.Plans = append(manifest.Plans, run.planFile())
		}
		if run.inJoined() {
			manifest.Joined = append(manifest.Joined, run.joinedFile())
		}
		texts[run.name] = run.sql
	}

	database, cleanup, err := openMeasurementDatabase(ctx, fixtureURL)
	if err != nil {
		return fmt.Errorf("prepare a database on --fixture-database-url: %w", err)
	}
	defer func() { result = errors.Join(result, cleanup()) }()
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire a connection to prepare the statements on: %w", err)
	}
	defer connection.Release()
	types := map[string][]string{}
	for _, name := range slices.Sorted(maps.Keys(texts)) {
		types[name], err = searchSplitStatementTypes(ctx, connection.Conn(), texts[name])
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	if err := writeSearchSplitFile(filepath.Join(out, "split.sql"), searchSplitScript(out, runs, subjects, list, types)); err != nil {
		return err
	}
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return fmt.Errorf("encode split.json: %w", err)
	}
	if err := writeSearchSplitFile(filepath.Join(out, "split.json"), string(encoded)+"\n"); err != nil {
		return err
	}
	if err := writeSearchSplitRead(ctx, connection.Conn(), out, list, types); err != nil {
		return err
	}
	credential, err := searchSplitLiteral(searchQueryArguments(ctx, searchParameters{})[searchSeenParam-1], subjects.QueryVector)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(output, "subjects: project=%s issue=%s model=%s words=%s/%s/%s filled=%t\n"+
		"the acting credential ($%d of the keyword statement, $%d of the meaning statement) binds %s: refs.VisibilityArg of a reader who proves no author\n"+
		"wrote %s (%d plans); run it against the database measured:\n  psql \"$URL\" -X -q -v ON_ERROR_STOP=1 -f %s\n"+
		"or, on production, its production form %s: %d files, the split's %d runs and then %d plans of the joined statement beside the split, each file one run of the read login's command in the order %s names them\n",
		subjects.Project, subjects.Issue, subjects.Model, subjects.Rare, subjects.Medium, subjects.Common, subjects.Filled,
		searchSeenParam, searchMeaningSeenParam, credential,
		filepath.Join(out, "split.sql"), len(manifest.Plans), filepath.Join(out, "split.sql"),
		filepath.Join(out, searchSplitReadDir), len(list), len(manifest.Plans), len(joined), filepath.Join(out, searchSplitReadDir, "list.tsv"))
	return err
}

// requireBenchtimeSubjects fails the script when subjects.json names other subjects than
// benchtime.Subjects reads from the same seeded database: subjects.sql is that test's rules as a
// psql script, so the two differing is the script reading other rows than the rules choose.
func requireBenchtimeSubjects(ctx context.Context, runner *benchtime.Measurement, subjects searchSplitSubjects) error {
	bound := runner.Subjects()
	var filled bool
	if err := runner.Conn().QueryRow(ctx, embeddingProjectKeysFilledQuery).Scan(&filled); err != nil {
		return fmt.Errorf("read whether the embeddings project_key fill is done: %w", err)
	}
	var mismatches []error
	for _, pair := range []struct{ what, script, rules string }{
		{"project", subjects.Project, bound.Project},
		{"issue", subjects.Issue, bound.Issue},
		{"model", subjects.Model, bound.EmbeddingModel},
		{"query vector", subjects.QueryVector, bound.QueryVector},
		{"rare word", subjects.Rare, bound.RareWord},
		{"medium word", subjects.Medium, bound.MediumWord},
		{"common word", subjects.Common, bound.CommonWord},
		{"filled", strconv.FormatBool(subjects.Filled), strconv.FormatBool(filled)},
	} {
		if pair.script != pair.rules {
			mismatches = append(mismatches, fmt.Errorf("subjects.json names the %s %.80q; benchtime's rules read %.80q", pair.what, pair.script, pair.rules))
		}
	}
	return errors.Join(mismatches...)
}
