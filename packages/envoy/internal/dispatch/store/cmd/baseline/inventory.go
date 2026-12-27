package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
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
	if err == nil {
		err = pgmigrate.CheckDeferredSupersedes(set, store.DeferredIndexVersion)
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

// copyNull is how COPY's text writes a null field.
const copyNull = `\N`

// readRecordedCopy reads the rows of a version table from text, COPY's text of its version, name,
// checksum and applied_checksum: a line to a row, its fields apart by tabs, copyNull for a null.
// It refuses a line of another number of fields, a version that is no number, and any other
// backslash escape, which no version, name or checksum the runners write holds.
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

// writeInventory writes what the runner's next boot does with recorded, the rows of a version
// table, against set, each line beginning `inventory <label>:`, and answers whether the database
// is eligible: its runner refuses no row, and, where it records any version, it records every
// version each baseline of set covers, so the baseline is recorded and never run there. A table
// that records nothing is eligible: its next boot runs the newest baseline.
func writeInventory(w io.Writer, label string, set []pgmigrate.Migration, recorded []pgmigrate.Recorded) bool {
	line := func(format string, args ...any) {
		_, _ = fmt.Fprintf(w, "inventory %s: %s\n", label, fmt.Sprintf(format, args...))
	}
	check := pgmigrate.CheckRecorded(set, recorded)
	versions := map[int]bool{}
	for _, row := range recorded {
		versions[row.Version] = true
	}
	refused := map[int]bool{}
	for _, err := range check.Refusals {
		var refusal *pgmigrate.Refusal
		if errors.As(err, &refusal) {
			refused[refusal.Recorded.Version] = true
		}
	}
	names := map[int]string{}
	var baselines, ordinary []pgmigrate.Migration
	for _, m := range set {
		names[m.Version] = m.Name
		if m.Baseline != nil {
			baselines = append(baselines, m)
		} else {
			ordinary = append(ordinary, m)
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
				line("MISSING version %d (%s), which baseline %s names", c.Version, names[c.Version], baseline.Name)
				eligible = false
			}
		}
	}
	for _, refusal := range check.Refusals {
		line("REFUSED %v", refusal)
	}
	for _, version := range check.NoFile {
		line("version %d has no file in this set; the next boot leaves its row as it is", version)
	}
	if len(check.Refusals) > 0 {
		line("the next boot refuses this table, so it applies and records nothing")
	} else {
		writeNextBoot(line, set, versions, baselines)
	}
	writeHighestCut(line, ordinary, versions, refused, len(recorded) == 0)
	if eligible {
		line("eligible")
	} else {
		line("NOT ELIGIBLE")
	}
	return eligible
}

func writeNextBoot(line func(string, ...any), set []pgmigrate.Migration, versions map[int]bool, baselines []pgmigrate.Migration) {
	plan := pgmigrate.PlanRun(set, versions, pgmigrate.Through(math.MaxInt), pgmigrate.NormalRun)
	var applied []string
	for _, step := range plan.Steps {
		if versions[step.Version] && step.Supersedes != nil {
			line("the next boot repairs the missing skip record of %s from %s without executing either file", step.Supersedes.Name, step.Name)
		} else if step.Baseline == nil {
			applied = append(applied, step.Name)
		}
	}
	if plan.Baseline != nil {
		line("the next boot runs baseline %s, then applies %s", plan.Baseline.Name, countedFiles(applied))
		return
	}
	line("the next boot applies %s", countedFiles(applied))
	if len(baselines) == 0 {
		line("the set holds no baseline")
	}
	for _, baseline := range baselines {
		if versions[baseline.Version] {
			line("baseline %s is recorded already", baseline.Name)
		} else {
			line("the next boot records baseline %s", baseline.Name)
		}
	}
}

func writeHighestCut(line func(string, ...any), ordinary []pgmigrate.Migration, versions, refused map[int]bool, empty bool) {
	if empty {
		line("no row bounds a cut")
		return
	}
	var last, blocking *pgmigrate.Migration
	var pairEnd int
	var held []string
	for i := range ordinary {
		if m := &ordinary[i]; versions[m.Version] && !refused[m.Version] {
			if next, ok := pgmigrate.SupersededBy(ordinary, *m); ok {
				pairEnd = max(pairEnd, next.Version)
				held = append(held, fmt.Sprintf("%s (superseded by %s)", m.Name, next.Name))
			}
			if m.Version >= pairEnd {
				last = m
				held = nil
			}
			continue
		}
		blocking = &ordinary[i]
		break
	}
	note := ""
	if len(held) > 0 {
		note = "; cut held below " + strings.Join(held, ", ")
	}
	switch {
	case blocking == nil && last == nil:
		line("the set holds no ordinary file, so no cut is eligible")
	case blocking == nil:
		line("every ordinary file qualifies, through version %d", last.Version)
	case last == nil:
		line("no cut is eligible: version %d is the first ordinary file this table lacks or refuses%s", blocking.Version, note)
	default:
		line("the highest eligible cut is version %d; version %d is the first ordinary file this table lacks or refuses%s", last.Version, blocking.Version, note)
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
