package report

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/run"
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

// TestCheckSummaryCountsTheFailedRowItLeavesOut: a FAILED row's reason can be one line longer
// than the check run's budget, in a report with no finding. The check summary stops before that
// row, within its budget and in whole characters, and after a blank line, out of the table, says
// so and counts that row and the one after it; the job summary keeps the row whole.
func TestCheckSummaryCountsTheFailedRowItLeavesOut(t *testing.T) {
	reason := strings.Repeat("解析できない。", CheckSummaryLimit/7)
	r := Report{Census: cleanCensus(), Rows: []run.Row{
		ranRow(census.ShellCheck, 0, 0, 0),
		{Tool: census.Sqruff, Version: "0.44.0", Status: run.StatusFailed, Reason: reason},
		ranRow(census.Ryl, 0, 0, 0),
	}}
	step, check := Summaries(r)
	if !strings.Contains(lineHolding(step, "| sqruff |"), reason) {
		t.Fatal("the job summary does not hold the FAILED row's whole reason")
	}
	if len(check) > CheckSummaryLimit || !utf8.ValidString(check) {
		t.Fatalf("the check summary is %d bytes, valid UTF-8 %v; want valid text within %d bytes", len(check), utf8.ValidString(check), CheckSummaryLimit)
	}
	if lineHolding(check, "| sqruff |") != "" {
		t.Fatal("the check summary holds the FAILED row, which is longer than its budget")
	}
	shown := 0
	for _, row := range r.Rows {
		if lineHolding(check, "| "+row.Tool+" |") != "" {
			shown++
		}
	}
	rowsLeftOut := regexp.MustCompile(`(\d+) more rows of the tool table`)
	lines := strings.Split(strings.TrimSuffix(check, "\n"), "\n")
	at := slices.IndexFunc(lines, rowsLeftOut.MatchString)
	if at < 1 || lines[at-1] != "" {
		t.Fatalf("the check summary has no count of the rows it left out after a blank line:\n%s", check)
	}
	left, err := strconv.Atoi(rowsLeftOut.FindStringSubmatch(lines[at])[1])
	if err != nil || shown+left != len(r.Rows) {
		t.Fatalf("the check summary shows %d rows and counts %d left out (%v), want a sum of %d", shown, left, err, len(r.Rows))
	}
	var more int
	if _, err := fmt.Sscanf(lines[len(lines)-1], "%d more findings are in the artifact quality-report.", &more); err != nil || more != 0 {
		t.Fatalf("the last line is %q (%v), want the count of findings left out, none", lines[len(lines)-1], err)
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

// TestPartialRowKeepsItsCountsAndNamesTheUnreadFiles: a PARTIAL row shows what it read and names
// each file it did not. A new finding in what it read fails the check; with none, the row makes
// the check neutral, never success.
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
	if !Failed(r) || Conclusion(r) != ConclusionFailure {
		t.Errorf("Failed = %v, Conclusion = %q; want a PARTIAL row with a new finding failed, and failure", Failed(r), Conclusion(r))
	}
	r.Rows[0].Delta.New = nil
	if Failed(r) || Conclusion(r) != ConclusionNeutral {
		t.Errorf("Failed = %v, Conclusion = %q; want a PARTIAL row with no new finding not failed, and neutral", Failed(r), Conclusion(r))
	}
	r.Rows = append(r.Rows, run.Row{Tool: census.Ryl, Status: run.StatusFailed, Reason: "x"})
	if !Failed(r) || Conclusion(r) != ConclusionFailure {
		t.Errorf("Failed = %v, Conclusion = %q; want a FAILED row beside a PARTIAL one failed, and failure", Failed(r), Conclusion(r))
	}
}

// TestConclusionIsFailureForAFailedRowTheCensusAndANewFinding: a tool that could not read its
// input, a path with no class, a class value the table does not hold and a finding the head adds
// each fail the check; findings the base already has, fixed or unchanged, do not.
func TestConclusionIsFailureForAFailedRowTheCensusAndANewFinding(t *testing.T) {
	clean := Report{Census: cleanCensus(), Rows: []run.Row{ranRow(census.Ryl, 0, 2, 3)}}
	if got := Conclusion(clean); got != ConclusionSuccess || Failed(clean) {
		t.Errorf("a report with fixed and unchanged findings alone: Conclusion %q, Failed %v; want success, not failed", got, Failed(clean))
	}
	added := Report{Census: cleanCensus(), Rows: []run.Row{ranRow(census.Ryl, 0, 2, 3), ranRow(census.Golangci, 1, 0, 0)}}
	if got := Conclusion(added); got != ConclusionFailure || !Failed(added) {
		t.Errorf("a new finding: Conclusion %q, Failed %v; want failure, and failed", got, Failed(added))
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

// TestSummarySaysTheVerdictAndWhy: the summary's verdict line says whether the head adds findings,
// a tool gave no result or the census fails, or that the check passed or is neutral.
func TestSummarySaysTheVerdictAndWhy(t *testing.T) {
	partial := ranRow(census.Tsc, 0, 0, 1)
	partial.Status = run.StatusPartial
	failedCensus := cleanCensus()
	failedCensus.Unclassified = []string{"a.qrk"}
	for _, c := range []struct {
		name string
		r    Report
		want string
	}{
		{"clean", Report{Census: cleanCensus(), Rows: []run.Row{ranRow(census.Ryl, 0, 1, 1)}}, "**Success**: no new finding."},
		{"partial", Report{Census: cleanCensus(), Rows: []run.Row{partial}}, "**Neutral**: no new finding in what the tools read, and a PARTIAL row did not read all of the change."},
		{"new", Report{Census: cleanCensus(), Rows: []run.Row{ranRow(census.Ryl, 1, 0, 0)}}, "**Failure**: the head adds findings its base does not have (each tool's New column, and its list below)."},
		{"new, failed and census", Report{Census: failedCensus, Rows: []run.Row{
			ranRow(census.Ryl, 2, 0, 0), {Tool: census.Sqruff, Status: run.StatusFailed},
		}}, "**Failure**: the head adds findings its base does not have (each tool's New column, and its list below); a tool gave no result (its FAILED row says why); the census fails (the notes below name the paths)."},
	} {
		if lineHolding(Markdown(c.r, SummaryLimit), c.want) == "" {
			t.Errorf("%s: the summary has no line %q:\n%s", c.name, c.want, Markdown(c.r, SummaryLimit))
		}
	}
}

func TestSummaryPrintsTheReportsNotes(t *testing.T) {
	r := Report{Census: cleanCensus(), Notes: []string{"job record unknown: GET x: 500 Internal Server Error"}}
	if lineHolding(Markdown(r, SummaryLimit), "job record unknown: GET x: 500 Internal Server Error") == "" {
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
	r := Report{Census: cleanCensus(), Rows: []run.Row{ranRow(census.Ryl, 0, 3, 3)}}
	if Failed(r) {
		t.Fatal("Failed is true for a clean census and a row that ran with no new finding")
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
		"a new finding":              func(r *Report) { r.Rows[1] = ranRow(census.Sqruff, 1, 0, 0) },
	} {
		r := Report{Census: cleanCensus(), Rows: []run.Row{ranRow(census.Ryl, 0, 0, 0), ranRow(census.Sqruff, 0, 0, 0)}}
		change(&r)
		if !Failed(r) {
			t.Errorf("Failed is false for %s", name)
		}
	}
	notApplicable := Report{Census: cleanCensus(), Rows: []run.Row{{Tool: census.Tsc, Status: run.StatusNotApplicable}}}
	if Failed(notApplicable) {
		t.Error("Failed is true for a not applicable row")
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
