package report

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
	"github.com/sjawhar/legion/tools/quality/internal/tools"
)

// findings makes n findings of one tool and rule, on lines from 101 up, so no line number reads
// as a small count.
func findings(tool, rule string, n int) []diag.Finding {
	var out []diag.Finding
	for i := 1; i <= n; i++ {
		out = append(out, diag.Finding{Tool: tool, Rule: rule, Path: fmt.Sprintf("dir/f%d", i), Line: 100 + i, Message: "a message", Anchor: fmt.Sprintf("line %d", i)})
	}
	return out
}

func cleanCensus() census.Census {
	return census.Census{Tracked: 100, Counts: map[string]int{"shell": 60, "yaml": 40}, Unknown: map[string][]string{}}
}

func ranRow(tool string, newN, fixedN, unchangedN int) run.Row {
	return run.Row{
		Tool: tool, Version: "1.0.0", Status: run.StatusRan, Inputs: [2]int{1, 1},
		Delta: diag.Delta{New: findings(tool, "N", newN), Fixed: findings(tool, "F", fixedN), Unchanged: findings(tool, "U", unchangedN)},
	}
}

// TestUnreadClassifiesEachSideInOneBatch: a change against the empty tree adds every tracked
// path, so classing them one git process each took minutes; each side is one batch.
func TestUnreadClassifiesEachSideInOneBatch(t *testing.T) {
	var batches []string
	env := run.Env{
		Classes: func(side string, paths []string) (map[string]string, error) {
			batches = append(batches, side)
			out := map[string]string{}
			for _, p := range paths {
				out[p] = "text"
			}
			return out, nil
		},
	}
	changes := []gitx.Change{{Status: 'A', Path: "a.txt"}, {Status: 'M', Path: "b.txt"}, {Status: 'D', Path: "c.txt"}, {Status: 'A', Path: "d.txt"}}
	got, err := Unread(env, changes)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"text: Plain text that tests or people read. No linter applies."}) {
		t.Fatalf("Unread = %q", got)
	}
	if !slices.Equal(batches, []string{"base", "head"}) {
		t.Fatalf("Unread asked the batches %v, want one per side: [base head]", batches)
	}
}

func TestSummaryHoldsNoTotalAcrossTools(t *testing.T) {
	r := Report{Census: cleanCensus(), Rows: []run.Row{ranRow(census.ShellCheck, 2, 3, 10), ranRow(census.Ryl, 4, 20, 40)}}
	summary := Markdown(r, SummaryLimit)
	// The sums of the two rows' counts (6 new, 23 fixed, 50 unchanged) appear nowhere.
	if sums := regexp.MustCompile(`\b(6|23|50)\b`).FindAllString(summary, -1); len(sums) > 0 {
		t.Fatalf("the summary holds %q, a sum of two tools' counts:\n%s", sums, summary)
	}
	for _, line := range strings.Split(summary, "\n") {
		if strings.Contains(line, census.ShellCheck) && strings.Contains(line, census.Ryl) {
			t.Errorf("one line names both tools: %q", line)
		}
		if strings.Contains(strings.ToLower(line), "total") || strings.Contains(strings.ToLower(line), "score") {
			t.Errorf("a line holds a total or a score: %q", line)
		}
	}
	// Each tool's own counts are in its row.
	if !strings.Contains(summary, "| shellcheck | 1.0.0 | ran | 1 → 1 | 2 | 3 | 10 | 0 |") {
		t.Errorf("the summary has no row with shellcheck's own counts:\n%s", summary)
	}
}

func TestSummaryTruncatesAtTheLimitAndSaysHowMany(t *testing.T) {
	r := Report{Census: cleanCensus(), Rows: []run.Row{ranRow(census.ShellCheck, 1000, 0, 0)}}
	full := Markdown(r, SummaryLimit)
	if len(full) < 20000 {
		t.Fatalf("the full summary is %d bytes, too few to test a limit of 5000", len(full))
	}
	const limit = 5000
	cut := Markdown(r, limit)
	if len(cut) > limit {
		t.Fatalf("the summary is %d bytes, over its limit of %d", len(cut), limit)
	}
	lines := strings.Split(strings.TrimSuffix(cut, "\n"), "\n")
	notice := lines[len(lines)-1]
	var more int
	if _, err := fmt.Sscanf(notice, "%d more findings are in the artifact quality-report.", &more); err != nil {
		t.Fatalf("the last line is %q, want the count of findings left out: %v", notice, err)
	}
	shown := strings.Count(cut, "\n- `dir/f")
	if shown == 0 || shown+more != 1000 {
		t.Fatalf("%d findings shown and %d said left out, want a sum of 1000", shown, more)
	}
	// It stops at a whole line of the full text, and closes the open <details> before the notice.
	kept := cut[:strings.LastIndex(cut, "</details>")]
	if !strings.HasPrefix(full, kept) || !strings.HasSuffix(kept, "\n") {
		t.Fatalf("the truncated text is not a whole-line prefix of the full text:\n%s", kept[len(kept)-200:])
	}
	if strings.Count(cut, "<details>") != strings.Count(cut, "</details>") {
		t.Fatalf("the truncated summary leaves a <details> open")
	}
	if Markdown(r, len(full)) != full {
		t.Fatal("a limit the full text fits in changed the text")
	}
}

func TestChangedPinIsNamed(t *testing.T) {
	r := Report{Census: cleanCensus(), ChangedPins: []string{"tools/quality/npm/bun.lock"}, Rows: []run.Row{ranRow(census.Ryl, 0, 0, 1)}}
	line := lineHolding(Markdown(r, SummaryLimit), "`tools/quality/npm/bun.lock`")
	if !strings.Contains(line, "pin") || !strings.Contains(line, "the counts do not include its effect") {
		t.Fatalf("the line naming the pin is %q, want it to say the counts do not include its effect", line)
	}
}

func TestChangedConfigurationIsNamed(t *testing.T) {
	r := Report{Census: cleanCensus(), ChangedConfigs: []string{".ryl.toml"}, Rows: []run.Row{ranRow(census.Ryl, 1, 0, 0)}}
	line := lineHolding(Markdown(r, SummaryLimit), "`.ryl.toml`")
	if !strings.Contains(line, "configuration") || !strings.Contains(line, "the counts do not include its effect") {
		t.Fatalf("the line naming the configuration is %q, want it to say the counts do not include its effect", line)
	}
}

func TestConfigurationNewInTheHeadIsNamedInTheSummary(t *testing.T) {
	row := ranRow(census.Ryl, 0, 0, 1)
	row.ConfigNew = []string{".ryl.toml"}
	line := lineHolding(Markdown(Report{Census: cleanCensus(), Rows: []run.Row{row}}, SummaryLimit), "`.ryl.toml`")
	if !strings.Contains(line, "ryl") || !strings.Contains(line, "head") {
		t.Fatalf("the line naming the head's configuration is %q, want it to name ryl and the head", line)
	}
}

func TestSummaryRowThatDidNotRunShowsItsReasonAndNoCounts(t *testing.T) {
	r := Report{Census: cleanCensus(), Rows: []run.Row{
		{Tool: census.Golangci, Status: run.StatusNotApplicable, Reason: "no changed file of the classes go, go-module"},
		{Tool: census.Sqruff, Version: "0.44.0", Status: run.StatusFailed, Reason: "head: Unparsable section in planted/unparsable.sql:1 | more\nsecond line <x>"},
	}}
	summary := Markdown(r, SummaryLimit)
	for _, want := range []string{
		"| golangci-lint | — | not applicable: no changed file of the classes go, go-module | — | — | — | — | — |",
		"| sqruff | 0.44.0 | FAILED: head: Unparsable section in planted/unparsable.sql:1 \\| more<br>second line &lt;x&gt; | — | — | — | — | — |",
	} {
		if !strings.Contains(summary, want) {
			t.Errorf("the summary has no row %q:\n%s", want, summary)
		}
	}
}

func TestSummaryListsToolsInTheCensusOrder(t *testing.T) {
	var rows []run.Row
	for i := len(census.ToolNames) - 1; i >= 0; i-- {
		rows = append(rows, ranRow(census.ToolNames[i], 0, 0, 0))
	}
	summary := Markdown(Report{Census: cleanCensus(), Rows: rows}, SummaryLimit)
	last := -1
	for _, name := range census.ToolNames {
		at := strings.Index(summary, "| "+name+" |")
		if at < 0 || at < last {
			t.Fatalf("the row of %s is at %d, after the previous row at %d:\n%s", name, at, last, summary)
		}
		last = at
	}
}

func TestSummaryNamesTheUnreadClasses(t *testing.T) {
	r := Report{Census: cleanCensus(), Unread: []string{"json: Biome checks it in the lint job, at zero findings."}}
	if lineHolding(Markdown(r, SummaryLimit), "json: Biome checks it in the lint job, at zero findings.") == "" {
		t.Fatal("the summary does not name the changed class that no tool reads")
	}
}

// TestSummarySaysWhatACensusEditDoes: each side's classes come from its own commit, so a census
// edit's effect is in the counts, unlike a tool configuration file's, which both sides read from
// the base.
func TestSummarySaysWhatACensusEditDoes(t *testing.T) {
	summary := Markdown(Report{Census: cleanCensus(), CensusChanged: true, ChangedConfigs: []string{".ryl.toml"}}, SummaryLimit)
	census := lineHolding(summary, "`.gitattributes`")
	if census == "" || strings.Contains(census, "do not include its effect") || !strings.Contains(census, "Fixed") {
		t.Errorf("the census line is %q; want it to say a file moved out of a tool's class shows its base findings as Fixed", census)
	}
	if line := lineHolding(summary, "`.ryl.toml`"); !strings.Contains(line, "do not include its effect") {
		t.Errorf("the configuration line is %q; want it to say the counts do not include its effect", line)
	}
	if lineHolding(Markdown(Report{Census: cleanCensus()}, SummaryLimit), "`.gitattributes`") != "" {
		t.Error("the summary of a change that leaves the census names it")
	}
}

// TestPartialRowKeepsItsCountsAndNamesTheUnreadFiles: a PARTIAL row shows what it read, names
// each file it did not, and makes the check neutral, never success and never failure.
func TestPartialRowKeepsItsCountsAndNamesTheUnreadFiles(t *testing.T) {
	row := ranRow(census.Tsc, 1, 0, 0)
	row.Status = run.StatusPartial
	row.Unread = []string{"scripts/loose.ts"}
	r := Report{Census: cleanCensus(), Rows: []run.Row{row}}
	summary := Markdown(r, SummaryLimit)
	line := lineHolding(summary, "| tsc |")
	if !strings.Contains(line, "PARTIAL") || !strings.Contains(line, "| 1 |") {
		t.Errorf("the tsc row is %q; want PARTIAL with its 1 new finding", line)
	}
	if lineHolding(summary, "`scripts/loose.ts`") == "" {
		t.Error("the summary does not name the file tsc did not read")
	}
	if Failed(r) || Conclusion(r) != ConclusionNeutral {
		t.Errorf("Failed = %v, Conclusion = %q; want a PARTIAL row not failed and neutral", Failed(r), Conclusion(r))
	}
	r.Rows = append(r.Rows, run.Row{Tool: census.Ryl, Status: run.StatusFailed, Reason: "x"})
	if !Failed(r) || Conclusion(r) != ConclusionFailure {
		t.Errorf("Failed = %v, Conclusion = %q; want a FAILED row beside a PARTIAL one failed, and failure", Failed(r), Conclusion(r))
	}
}

// TestConclusionIsFailureForAFailedRowAndTheCensus: a tool that could not read its input, a path
// with no class and a class value the table does not hold each fail the check; a new finding never
// does.
func TestConclusionIsFailureForAFailedRowAndTheCensus(t *testing.T) {
	clean := Report{Census: cleanCensus(), Rows: []run.Row{ranRow(census.Ryl, 3, 0, 0)}}
	if got := Conclusion(clean); got != ConclusionSuccess {
		t.Errorf("Conclusion of a clean report with new findings = %q, want success", got)
	}
	failedRow := Report{Census: cleanCensus(), Rows: []run.Row{{Tool: census.Sqruff, Status: run.StatusFailed, Reason: "sqruff could not read: a.sql:1 Unparsable section"}}}
	if got := Conclusion(failedRow); got != ConclusionFailure || !Failed(failedRow) {
		t.Errorf("a FAILED row: Conclusion %q, Failed %v; want failure, and failed", got, Failed(failedRow))
	}
	for name, c := range map[string]census.Census{
		"an unclassified path":       {Tracked: 1, Unclassified: []string{"a.qrk"}},
		"an unknown class value":     {Tracked: 1, Unknown: map[string][]string{"qrk": {"a.qrk"}}},
		"a census that read no path": {},
	} {
		if got := Conclusion(Report{Census: c, Rows: []run.Row{ranRow(census.Ryl, 0, 0, 0)}}); got != ConclusionFailure {
			t.Errorf("%s: Conclusion = %q, want failure", name, got)
		}
	}
}

func TestSummaryPrintsTheReportsNotes(t *testing.T) {
	r := Report{Census: cleanCensus(), Notes: []string{"queue wait unknown: GET x: 500 Internal Server Error"}}
	if lineHolding(Markdown(r, SummaryLimit), "queue wait unknown: GET x: 500 Internal Server Error") == "" {
		t.Fatal("the summary does not print the report's note")
	}
}

func TestSummaryNamesEachUnknownClassValueAndUnclassifiedPath(t *testing.T) {
	c := cleanCensus()
	c.Unknown = map[string][]string{"shel": {"a.sh", "b.sh"}}
	c.Unclassified = []string{"planted/unclassified.qrk"}
	summary := Markdown(Report{Census: c}, SummaryLimit)
	if line := lineHolding(summary, "`shel`"); !strings.Contains(line, "`a.sh`") || !strings.Contains(line, "`b.sh`") {
		t.Fatalf("the summary's line for the unknown value shel is %q, want it to name a.sh and b.sh", line)
	}
	if lineHolding(summary, "`planted/unclassified.qrk`") == "" {
		t.Fatal("the summary does not name the path with no class")
	}
}

func TestSummaryCapsTheCensusNamesSoTheTableStays(t *testing.T) {
	c := cleanCensus()
	for i := range 30000 {
		c.Unclassified = append(c.Unclassified, fmt.Sprintf("dir/unclassified-%05d.txt", i))
	}
	c.Unknown = map[string][]string{"shel": {}}
	for i := range 500 {
		c.Unknown["shel"] = append(c.Unknown["shel"], fmt.Sprintf("s%03d.sh", i))
	}
	summary := Markdown(Report{Census: c, Rows: []run.Row{ranRow(census.Ryl, 1, 0, 0)}}, SummaryLimit)
	if lineHolding(summary, "| ryl |") == "" {
		t.Fatal("the tool table is missing from the summary of a census with 30,000 paths with no class")
	}
	if !strings.Contains(summary, "`dir/unclassified-00019.txt`") || strings.Contains(summary, "`dir/unclassified-00020.txt`") {
		t.Fatal("the summary does not name exactly the first 20 paths with no class")
	}
	if line := lineHolding(summary, "`dir/unclassified-00000.txt`"); !strings.Contains(line, "and 29980 more") {
		t.Fatal("the summary does not say how many more paths have no class")
	}
	if line := lineHolding(summary, "`shel`"); !strings.Contains(line, "`s019.sh`") || strings.Contains(line, "`s020.sh`") || !strings.Contains(line, "and 480 more") {
		t.Fatalf("the unknown value's line %q does not name 20 paths and the count of the rest", line)
	}
}

func TestFailedIsTrueForAnUnknownClassValue(t *testing.T) {
	r := Report{Census: cleanCensus(), Rows: []run.Row{ranRow(census.Ryl, 3, 0, 0)}}
	if Failed(r) {
		t.Fatal("Failed is true for a clean census and a row that ran with new findings")
	}
	r.Census.Unknown = map[string][]string{"qrk": {"planted/a.qrk"}}
	if !Failed(r) {
		t.Fatal("Failed is false for a path whose class value the table does not hold")
	}
}

func TestFailedReadsTheRowsAndTheCensus(t *testing.T) {
	for name, change := range map[string]func(*Report){
		"a FAILED row":               func(r *Report) { r.Rows[1].Status = run.StatusFailed },
		"an unclassified path":       func(r *Report) { r.Census.Unclassified = []string{"planted/unclassified.qrk"} },
		"a census that read no path": func(r *Report) { r.Census = census.Census{} },
	} {
		r := Report{Census: cleanCensus(), Rows: []run.Row{ranRow(census.Ryl, 0, 0, 0), ranRow(census.Sqruff, 0, 0, 0)}}
		change(&r)
		if !Failed(r) {
			t.Errorf("Failed is false for %s", name)
		}
	}
	skipped := Report{Census: cleanCensus(), Rows: []run.Row{{Tool: census.Golangci, Status: run.StatusSkipped, Reason: "lint waited 7m12s for a runner, above the 5m limit"}, {Tool: census.Tsc, Status: run.StatusNotApplicable}}}
	if Failed(skipped) {
		t.Error("Failed is true for a skipped row and a not applicable row")
	}
}

func TestJSONRoundTrips(t *testing.T) {
	row := ranRow(census.ShellCheck, 2, 1, 3)
	row.Dropped = 4
	row.ConfigNew = []string{".ryl.toml"}
	row.Deleted = []string{"dir/f1"}
	row.Elapsed = 2*time.Minute + 27*time.Second
	r := Report{
		Schema: Schema, Base: "0123456789abcdef0123456789abcdef01234567", Head: "fedcba9876543210fedcba9876543210fedcba98",
		PullRequest:   4978,
		Census:        census.Census{Tracked: 3, Counts: map[string]int{"shell": 1}, Unclassified: []string{"a.qrk"}, Unknown: map[string][]string{"qrk": {"b.qrk"}}},
		CensusChanged: true, ChangedPins: []string{"tools/quality/npm/bun.lock"}, ChangedConfigs: []string{".ryl.toml"},
		Unread: []string{"json: Biome checks it in the lint job, at zero findings."},
		Rows:   []run.Row{row, {Tool: census.Golangci, Status: run.StatusNotApplicable, Reason: "no changed file of the classes go, go-module"}},
	}
	path := filepath.Join(t.TempDir(), "out", "report.json")
	if err := WriteJSON(path, r); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseJSON(data)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, r) {
		t.Fatalf("read back %+v, want %+v", got, r)
	}
}

func TestDeadlineDetailRendersInOneRow(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"output", "empty"} {
		t.Run(mode, func(t *testing.T) {
			repo := testgit.Init(t, map[string]string{
				".gitattributes": "*.go quality-class=go\ngo.mod quality-class=go-module\n",
				".golangci.yml":  "version: 2\n",
				"go.mod":         "module example.com/root\n\ngo 1.27.3\n",
				"x.go":           "package root\n",
				"lib/go.mod":     "module example.com/lib\n\ngo 1.27.3\n",
				"lib/y.go":       "package lib\n",
			})
			repo, err := filepath.EvalSymlinks(repo)
			if err != nil {
				t.Fatal(err)
			}
			rev := testgit.Git(t, repo, "rev-parse", "HEAD")
			env, err := run.NewEnv(context.Background(), repo, rev, rev, t.TempDir(), t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			env.BaseRoot = repo
			env.Deadline = time.Second
			programs := t.TempDir()
			// No real Go build or linter install is needed: the second module's real child
			// runs through golangciUnread, command, within, Execute and both report writers.
			program := `#!/bin/sh
if [ "$1" != list ]; then exit 2; fi
if [ "${PWD##*/}" != lib ]; then exit 0; fi
QUALITY_REPORT_CANCELLATION_CHILD=1 exec "$QUALITY_REPORT_TEST_BINARY" -test.run=^TestReportDeadlineChild$
`
			if err := testexec.WriteFile(filepath.Join(programs, "go"), []byte(program), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", programs+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("QUALITY_REPORT_TEST_BINARY", bin)
			t.Setenv("QUALITY_REPORT_CANCELLATION_MODE", mode)
			row := run.Execute(context.Background(), tools.NewGolangci(), env, []gitx.Change{{Status: 'M', Path: "x.go"}, {Status: 'M', Path: "lib/y.go"}})
			if row.Status != run.StatusFailed || !strings.HasPrefix(row.Reason, "base: did not end within 1s (") {
				t.Fatalf("row = %+v, want a FAILED deadline row", row)
			}
			parts := []string{"did not end within 1s", "golangciUnread 2/2", `"go" "list"`, filepath.Join(repo, "lib")}
			if mode == "empty" {
				parts = append(parts, "no output")
			} else {
				parts = append(parts, "stdout-tail", "stderr-tail", "one|two", "second <line>")
			}
			for _, part := range parts {
				if !strings.Contains(row.Reason, part) {
					t.Errorf("reason %q lost %q", row.Reason, part)
				}
			}
			if len(row.Reason) > 14*1024 || !utf8.ValidString(row.Reason) || strings.ContainsAny(row.Reason, "\r\n\t\x00\x1b") || strings.Contains(row.Reason, "discard-this-prefix") {
				t.Fatalf("unbounded, unsanitized or non-tail reason: %q", row.Reason)
			}
			r := Report{Census: cleanCensus(), Rows: []run.Row{row}}
			if !Failed(r) || Conclusion(r) != ConclusionFailure {
				t.Fatalf("deadline report: Failed %v, Conclusion %q", Failed(r), Conclusion(r))
			}
			path := filepath.Join(t.TempDir(), "report.json")
			if err := WriteJSON(path, r); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := ParseJSON(data)
			if err != nil {
				t.Fatal(err)
			}
			if decoded.Schema != "legion-quality-report/v1" || len(decoded.Rows) != 1 || decoded.Rows[0].Status != run.StatusFailed || decoded.Rows[0].Reason != row.Reason {
				t.Fatalf("JSON changed the deadline row: %+v", decoded)
			}
			summary := Markdown(decoded, SummaryLimit)
			line := lineHolding(summary, "| golangci-lint |")
			if strings.Count(summary, "\n| golangci-lint |") != 1 || strings.Count(strings.ReplaceAll(line, `\|`, ""), "|") != 10 {
				t.Fatalf("deadline detail changed the table shape:\n%s", summary)
			}
			for _, part := range parts {
				if !strings.Contains(line, cell(part)) {
					t.Errorf("Markdown row %q lost escaped detail %q", line, cell(part))
				}
			}
			if mode == "output" && (!strings.Contains(line, `one\|two`) || !strings.Contains(line, "second &lt;line&gt;")) {
				t.Fatalf("deadline output was not escaped for one Markdown cell: %q", line)
			}
			if !strings.Contains(line, "FAILED: base: did not end within") || strings.Contains(line, `one\\|two`) || strings.Contains(line, "&amp;lt;") {
				t.Fatalf("deadline status lost or detail escaped twice: %q", line)
			}
		})
	}
}

func TestReportDeadlineChild(t *testing.T) {
	if os.Getenv("QUALITY_REPORT_CANCELLATION_CHILD") != "1" {
		return
	}
	if os.Getenv("QUALITY_REPORT_CANCELLATION_MODE") == "output" {
		for i, f := range []*os.File{os.Stdout, os.Stderr} {
			if _, err := fmt.Fprint(f, "discard-this-prefix\n"+strings.Repeat("old|line\n", 2000)); err != nil {
				t.Fatal(err)
			}
			stream := []string{"stdout", "stderr"}[i]
			if _, err := fmt.Fprintf(f, "%s-tail one|two\nsecond <line>\r\n\t\x00\x1b\xff\n", stream); err != nil {
				t.Fatal(err)
			}
		}
	}
	timer := time.NewTimer(time.Minute)
	defer timer.Stop()
	<-timer.C
}

func TestJSONReadsAVersionOneDocument(t *testing.T) {
	// A report.json as `quality report` writes it: `quality runs` reads thirty days of these.
	got, err := ParseJSON([]byte(`{
  "Schema": "legion-quality-report/v1",
  "Base": "b", "Head": "h", "PullRequest": 12,
  "Census": {"Tracked": 2, "Counts": {"shell": 2}, "Unclassified": null, "Unknown": {}},
  "ChangedPins": null, "ChangedConfigs": [".sqruff"], "Unread": null,
  "Rows": [{"Tool": "sqruff", "Version": "0.44.0", "Status": "ran", "Reason": "", "Inputs": [1, 2],
    "Delta": {"New": [{"Tool": "sqruff", "Rule": "AM09", "Path": "a.sql", "Line": 1, "Message": "m", "Anchor": "select 1"}], "Fixed": null, "Unchanged": null},
    "Dropped": 0, "ConfigNew": null, "Deleted": null, "Elapsed": 1500000000}]
}`))
	if err != nil {
		t.Fatal(err)
	}
	row := got.Rows[0]
	if got.PullRequest != 12 || got.ChangedConfigs[0] != ".sqruff" || row.Inputs != [2]int{1, 2} || row.Delta.New[0].Anchor != "select 1" || row.Elapsed != 1500*time.Millisecond {
		t.Fatalf("read %+v", got)
	}
	if _, err := ParseJSON([]byte(`{"Schema": "legion-quality-report/v2"}`)); err == nil {
		t.Fatal("ParseJSON read a document of another schema")
	}
}

func lineHolding(text, part string) string {
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, part) {
			return line
		}
	}
	return ""
}
