package main

import (
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func runInventory(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("baseline inventory", flag.ContinueOnError)
	recordedFile := flags.String("recorded", "", "a file of `COPY (select version, name, checksum, applied_checksum from schema_migrations order by version) TO STDOUT`'s text (required)")
	migrations := flags.String("migrations", "", "a directory of migrations to judge the rows against, in place of this binary's embedded set")
	label := flags.String("label", "database", "the name of the database, which begins each line")
	if !parseFlags(flags, args, stderr) {
		return exitNoAnswer
	}
	switch {
	case flags.NArg() > 0:
		_, _ = fmt.Fprintf(stderr, "inventory: it takes no argument but its flags, and was given %d\n", flags.NArg())
		return exitNoAnswer
	case *recordedFile == "":
		_, _ = fmt.Fprintln(stderr, "inventory: --recorded is required: the file of the version table's COPY text")
		return exitNoAnswer
	}
	text, err := os.ReadFile(*recordedFile)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "inventory: no answer: %v\n", err)
		return exitNoAnswer
	}
	recorded, err := readRecordedCopy(string(text))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "inventory: no answer: %s: %v\n", *recordedFile, err)
		return exitNoAnswer
	}
	var set []pgmigrate.Migration
	if *migrations != "" {
		set, err = pgmigrate.LoadBuilt(os.DirFS(*migrations), ".")
	} else {
		set, err = store.EmbeddedMigrations()
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "inventory: no answer: the set refused: %v\n", err)
		return exitNoAnswer
	}
	if !writeInventory(stdout, *label, set, recorded) {
		return exitFinding
	}
	return exitDone
}

const copyNull = `\N`

var checksumForm = regexp.MustCompile(`^[0-9a-f]{64}$`)

func readRecordedCopy(text string) ([]pgmigrate.Recorded, error) {
	if text == "" {
		return nil, nil
	}
	var recorded []pgmigrate.Recorded
	for i, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) != 4 {
			return nil, fmt.Errorf("line %d holds %d fields; want 4: version, name, checksum and applied_checksum", i+1, len(fields))
		}
		for j, field := range fields {
			if at := strings.IndexByte(field, '\\'); at >= 0 && field != copyNull {
				escape := field[at:min(at+2, len(field))]
				return nil, fmt.Errorf("line %d, field %d holds the escape %s, which this reader does not take: a version, a name and a checksum hold none", i+1, j+1, escape)
			}
		}
		if fields[0] == copyNull {
			return nil, fmt.Errorf("line %d records a null version", i+1)
		}
		version, err := strconv.Atoi(fields[0])
		if err != nil {
			return nil, fmt.Errorf("line %d records the version %q, which is no number", i+1, fields[0])
		}
		if i > 0 && version <= recorded[i-1].Version {
			return nil, fmt.Errorf("line %d records version %d after version %d, and the query gives the versions in rising order. Rows of more than one database in one file can hide a migration that one of them did not run, so give each database a file of its own", i+1, version, recorded[i-1].Version)
		}
		for j, name := range []string{"checksum", "applied_checksum"} {
			if sum := fields[j+2]; sum != copyNull && !checksumForm.MatchString(sum) {
				return nil, fmt.Errorf("line %d holds the %s %q, which is not 64 hex digits", i+1, name, sum)
			}
		}
		row := pgmigrate.Recorded{Version: version, Unnamed: fields[1] == copyNull}
		if !row.Unnamed {
			row.Identity.Name = fields[1]
		}
		if fields[2] != copyNull {
			row.Identity.Checksum = fields[2]
		}
		if fields[3] != copyNull {
			row.Applied = fields[3]
		}
		recorded = append(recorded, row)
	}
	return recorded, nil
}

func writeInventory(w io.Writer, label string, set []pgmigrate.Migration, recorded []pgmigrate.Recorded) bool {
	line := func(format string, args ...any) {
		_, _ = fmt.Fprintf(w, "inventory %s: %s\n", label, fmt.Sprintf(format, args...))
	}
	check := pgmigrate.CheckRecorded(set, recorded)
	versions, rows := map[int]bool{}, map[int]pgmigrate.Recorded{}
	for _, row := range recorded {
		versions[row.Version] = true
		rows[row.Version] = row
	}
	var baselines []pgmigrate.Migration
	for _, m := range set {
		if m.Baseline != nil {
			baselines = append(baselines, m)
		}
	}
	eligible := len(check.Refusals) == 0
	line("%d rows", len(recorded))
	for _, baseline := range baselines {
		line("baseline %s names %d files", baseline.Name, len(baseline.Baseline.Covers))
		if len(recorded) == 0 {
			continue
		}
		for _, c := range baseline.Baseline.Covers {
			if !versions[c.Version] {
				line("MISSING version %d (%s), which baseline %s names", c.Version, c.Identity.Name, baseline.Name)
				eligible = false
			}
		}
	}
	for _, refusal := range check.Refusals {
		line("REFUSED %v", refusal)
	}
	for _, version := range check.NoFile {
		line("version %d has no file in this set; the next run leaves its row as it is", version)
	}
	newest, _ := pgmigrate.NewestBaseline(set)
	asNamed := 0
	for _, version := range pgmigrate.CoveredWithoutFile(set) {
		row, pinned := rows[version], pinnedIn(newest, version)
		switch {
		case !versions[version]:
		case row.Unnamed || row.Identity == pinned.Identity && (row.Applied == "" || row.Applied == pinned.Applied):
			asNamed++
		default:
			line("version %d is recorded as %s, and baseline %s names %s applied sha256:%s. This set has no file of that version, so this command cannot tell if the file accepted that text. Do not change the row. baseline cut reads the file from Git history and judges the row",
				version, recordedText(row), newest.Name, pinned.Identity, pinned.Applied)
		}
	}
	if asNamed > 0 {
		line("%d rows have no file in this set, and none records another text than baseline %s names", asNamed, newest.Name)
	}
	if len(check.Refusals) > 0 || len(check.Missing) > 0 {
		line("the next run refuses this table, so it applies and records nothing")
	} else {
		writeNextRun(line, set, versions, baselines)
	}
	if eligible {
		line("eligible")
	} else {
		line("NOT ELIGIBLE")
	}
	return eligible
}

func recordedText(row pgmigrate.Recorded) string {
	text := row.Identity.Name
	for _, sum := range []struct{ kind, hex string }{{"", row.Identity.Checksum}, {"applied ", row.Applied}} {
		if sum.hex == "" {
			text += " with no " + sum.kind + "checksum"
		} else {
			text += " " + sum.kind + "sha256:" + sum.hex
		}
	}
	return text
}

func writeNextRun(line func(string, ...any), set []pgmigrate.Migration, versions map[int]bool, baselines []pgmigrate.Migration) {
	plan := pgmigrate.PlanRun(set, versions, pgmigrate.Through(math.MaxInt))
	var applied []string
	records := map[int]bool{}
	for _, step := range plan.Steps {
		if step.Baseline != nil {
			records[step.Version] = true
		} else {
			applied = append(applied, step.Name)
		}
	}
	if plan.Baseline != nil {
		line("the next run runs baseline %s, then applies %s", plan.Baseline.Name, countedFiles(applied))
		return
	}
	line("the next run applies %s", countedFiles(applied))
	if len(baselines) == 0 {
		line("the set holds no baseline")
	}
	for _, baseline := range baselines {
		switch {
		case records[baseline.Version]:
			line("the next run records baseline %s", baseline.Name)
		case versions[baseline.Version]:
			line("baseline %s is recorded already", baseline.Name)
		}
	}
}

func countedFiles(names []string) string {
	switch len(names) {
	case 0:
		return "no file"
	case 1:
		return "1 file: " + names[0]
	}
	return strconv.Itoa(len(names)) + " files: " + strings.Join(names, ", ")
}
