package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/sjawhar/envoy/dispatchbody"
	"github.com/sjawhar/envoy/testexec"
)

// commentUnitsCeiling is the most UTF-16 units the comment of a report shaped as a seven-day
// reading's may hold. Dispatch weighed the densest block of that reading's report, its table, at
// 76,870 elements over 216,711 units, 0.355 elements a unit: at that weight 90,000 units weigh
// 31,950 elements, under half of the 65,536 within which Dispatch reads a body as markdown. It
// counted the comment of the real report at 77,789 units and 12,401 elements.
const commentUnitsCeiling = 90000

// dispatchStandIn records each call's arguments, one a line and an empty line after the call,
// answers the listing of the issue's artifacts with DISPATCH_ARTIFACTS and an upload with
// DISPATCH_ANSWER, and keeps the comment's body it reads.
const dispatchStandIn = `#!/bin/sh
printf '%s\n' "$@" >>"$DISPATCH_CALLS"
printf '\n' >>"$DISPATCH_CALLS"
case "$1" in
api) printf '%s\n' "$DISPATCH_ARTIFACTS" ;;
artifact) printf '%s\n' "$DISPATCH_ANSWER" ;;
comment) cat >"$DISPATCH_BODY" ;;
esac
`

const (
	postKey     = "ACME-7798"
	postedName  = "ci-reading-4242.txt"
	postedRef   = "dispatch://ACME-7798/artifact/ci-reading-4242-txt"
	concurrents = 195
)

var (
	listCall    = []string{"api", "--path", "/api/v1/issues/" + postKey + "/artifacts"}
	commentCall = []string{"comment", "--issue", postKey, "--body-file", "-"}
)

// postCase is one run of reading-report --post-issue against the stand-in, over a summary whose
// report is report and an invocation that inventoried it in run 4242.
type postCase struct {
	report []string
	// answer is the stand-in's answer to an upload, uploaded(postedRef) where empty.
	answer string
	// summaryFor is the summary the invocation inventories, where it is not the run's own.
	summaryFor []byte
	// held is the issue's artifacts as `dispatch api` lists them, given the report the run writes;
	// the issue holds none where it is nil.
	held func(report []byte) string
	// written says the output holds the report already, as a run that stopped after writing it
	// left it.
	written bool
}

// postedReading is what a postCase's run did: its exit, the report it writes, as lines and as its
// bytes, the stand-in's calls in order and the comment's body.
type postedReading struct {
	status int
	err    error
	output string
	lines  []string
	report []byte
	calls  [][]string
	body   string
}

func uploaded(ref string) string {
	return fmt.Sprintf("Uploaded %s as version 1, a file (kind file; artifact slug %s; %s)", postedName, strings.TrimPrefix(ref, "dispatch://ACME-7798/artifact/"), ref)
}

// heldAs is the issue's artifacts holding postedName under slug, its latest version text and an
// earlier version of other text.
func heldAs(slug string, text []byte) string {
	raw, _ := json.Marshal([]map[string]any{{"name": "other.txt", "slug": "other-txt", "versions": []map[string]any{{"number": 1, "sha256": "0"}}},
		{"name": postedName, "slug": slug, "versions": []map[string]any{
			{"number": 1, "sha256": fmt.Sprintf("%x", sha256.Sum256([]byte("an earlier text")))},
			{"number": 2, "sha256": fmt.Sprintf("%x", sha256.Sum256(text))}}}})
	return string(raw)
}

func postReport(t *testing.T, c postCase) postedReading {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := testexec.WriteFile(filepath.Join(bin, "dispatch"), []byte(dispatchStandIn), 0o700); err != nil {
		t.Fatal(err)
	}
	calls, body := filepath.Join(dir, "calls"), filepath.Join(dir, "body")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DISPATCH_CALLS", calls)
	t.Setenv("DISPATCH_BODY", body)
	t.Setenv("DISPATCH_ANSWER", cmp.Or(c.answer, uploaded(postedRef)))

	pin := readingPins["ci-reading-v23"]
	summary := readingSummary{Profile: pin.Profile, Reader: pin, State: "complete", Arguments: []string{},
		WindowStart: "2026-12-05T08:40:17Z", WindowEnd: "2026-12-12T08:40:17Z", Report: c.report, Stderr: []string{}}
	var concurrent strings.Builder
	for i := range concurrents {
		n := int64(7000 + i)
		summary.Merges = append(summary.Merges, windowMerge{Number: n, MergedAt: "2026-12-05T08:40:17Z"})
		fmt.Fprintf(&concurrent, "#%d ACME-%d\n", n, 8000+i)
	}
	lines, err := readingReport(summary, []byte(concurrent.String()), nil)
	if err != nil {
		t.Fatal(err)
	}
	p := postedReading{output: filepath.Join(dir, "report.txt"), lines: lines, report: []byte(strings.Join(lines, "\n") + "\n")}
	t.Setenv("DISPATCH_ARTIFACTS", "[]")
	if c.held != nil {
		t.Setenv("DISPATCH_ARTIFACTS", c.held(p.report))
	}
	if c.written {
		if err := os.WriteFile(p.output, p.report, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	inventoried := raw
	if c.summaryFor != nil {
		inventoried = c.summaryFor
	}
	invocation, err := json.Marshal(map[string]any{"schema": 1, "mode": "actions-own-token", "run_id": "4242",
		"files": []fileIdentity{{Kind: "reading-summary", Member: "reading.json", SHA256: fmt.Sprintf("%x", sha256.Sum256(inventoried)), Bytes: int64(len(inventoried))}}})
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{"reading.json": raw, "keys.json": []byte("{}\n"), "concurrent.txt": []byte(concurrent.String()), "invocation.json": invocation}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p.status, p.err = readingReportCommand(t.Context(), []string{"--summary", filepath.Join(dir, "reading.json"), "--keys", filepath.Join(dir, "keys.json"),
		"--concurrent", filepath.Join(dir, "concurrent.txt"), "--output", p.output, "--post-issue", postKey, "--invocation", filepath.Join(dir, "invocation.json")})
	if recorded, err := os.ReadFile(calls); err == nil {
		for _, call := range strings.Split(strings.TrimSuffix(string(recorded), "\n\n"), "\n\n") {
			p.calls = append(p.calls, strings.Split(call, "\n"))
		}
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if posted, err := os.ReadFile(body); err == nil {
		p.body = string(posted)
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return p
}

// postedNothing fails t unless p made no call of the stand-in and wrote no report.
func postedNothing(t *testing.T, p postedReading) {
	t.Helper()
	if p.calls != nil {
		t.Errorf("dispatch was called %q", p.calls)
	}
	if _, err := os.Stat(p.output); !os.IsNotExist(err) {
		t.Errorf("the report was written (%v)", err)
	}
}

// sevenDayReport is a report shaped as the seven-day reading's whose whole report Dispatch refused
// as one comment: the units of its blocks other than its three longest lists and tables, as
// paragraphs, the table of its jobs cancelled on their own (1,670 rows) and its UNKNOWN list (843
// items), each row at least as long as that reading's are on average (129.6 and 105.4 units).
func sevenDayReport() []string {
	report := []string{"# CI and merge-path reading of cybermonklabs/legion, 2026-12-05T08:40:17Z to 2026-12-12T08:40:17Z", ""}
	sentence := "Each point is clamped to be no earlier than the one before it, so the parts add up to last push -> merge. "
	for i := range 16 {
		report = append(report, fmt.Sprintf("## Section %d", i+1), "", strings.Repeat(sentence, 28), "")
	}
	report = append(report, "## Jobs cancelled on their own in merge-group runs", "",
		"1670 jobs in 49 runs ended `cancelled` on their own.", "",
		"| Run | PR | Job | Ended | Run concluded | Why listed | Replacement run | Entry's next removal |",
		"| --- | --- | --- | --- | --- | --- | --- | --- |")
	for i := range 1670 {
		report = append(report, fmt.Sprintf("| %d | none | `daemon-go / daemon-go-race (leg %d)` (%d) | 2026-12-07T00:29:%02dZ | cancelled | (a) | none | none |",
			47721304833+i/34, i%9+1, 146311096145+i, i%60))
	}
	report = append(report, "", "## UNKNOWN", "", "Items that could not be read or measured: 843, each named here.", "")
	for i := range 843 {
		report = append(report, fmt.Sprintf("- UNKNOWN PR %d: merged by the train, left out of the split: the ci-ok of its landing run %d was not read", 2724+i, 48789753125+i))
	}
	return report
}

var commentNote = regexp.MustCompile(`^This (table|list) run shows the first ([0-9]+) of its ([0-9]+) (row|item) lines; the report holds them all: (\S+)\.$`)

// countRows counts the lines of text that open with each of prefixes.
func countRows(text string, prefixes ...string) map[string]int {
	counts := map[string]int{}
	for _, l := range strings.Split(text, "\n") {
		for _, p := range prefixes {
			if strings.HasPrefix(l, p) {
				counts[p]++
			}
		}
	}
	return counts
}

//nolint:paralleltest // t.Setenv puts the dispatch stand-in first on PATH.
func TestReadingReportAttachesTheReportThenPostsACommentThatFits(t *testing.T) {
	p := postReport(t, postCase{report: sevenDayReport()})
	if p.status != 0 || p.err != nil {
		t.Fatalf("status %d, error %v", p.status, p.err)
	}
	want := [][]string{listCall, {"artifact", "--issue", postKey, "--name", postedName, "--path", p.output}, commentCall}
	if fmt.Sprint(p.calls) != fmt.Sprint(want) {
		t.Fatalf("dispatch calls %q, want %q", p.calls, want)
	}
	artifact, err := os.ReadFile(p.output)
	if err != nil {
		t.Fatal(err)
	}

	if err := dispatchbody.Check(p.body); err != nil {
		t.Errorf("Dispatch refuses the comment: %v", err)
	}
	units := 0
	for i, block := range strings.Split(strings.TrimSuffix(p.body, "\n"), "\n\n") {
		n := len(utf16.Encode([]rune(block)))
		units += n
		if n > dispatchbody.BlockUnits {
			t.Errorf("the comment's block %d is %d UTF-16 units, past Dispatch's %d", i+1, n, dispatchbody.BlockUnits)
		}
	}
	if units > commentUnitsCeiling {
		t.Errorf("the comment holds %d UTF-16 units in its blocks, past the ceiling of %d", units, commentUnitsCeiling)
	}

	prefixes := map[string]string{"table": "| 477", "UNKNOWN": "- UNKNOWN PR ", "concurrent": "- #"}
	inArtifact := countRows(string(artifact), prefixes["table"], prefixes["UNKNOWN"], prefixes["concurrent"])
	if inArtifact[prefixes["table"]] != 1670 || inArtifact[prefixes["UNKNOWN"]] != 843 || inArtifact[prefixes["concurrent"]] != concurrents {
		t.Fatalf("the attached report holds %v rows, want the whole report", inArtifact)
	}
	var notes []string
	var kept []string
	for _, l := range strings.Split(strings.TrimSuffix(p.body, "\n"), "\n") {
		if commentNote.MatchString(l) {
			notes = append(notes, l)
		} else {
			kept = append(kept, l)
		}
	}
	if len(kept) == 0 || !strings.HasPrefix(kept[0], "The whole report, as `ci-test-results reading-report` wrote it: "+postedRef+". ") {
		t.Fatalf("the comment opens %q, want the line that links the report", kept[:min(1, len(kept))])
	}
	// Less its first line, the blank line under it, and each note with the blank line before it,
	// the comment is the report's own lines, each as it stands, but the rows past each run's first
	// 100, so no number in it differs and no line moved.
	var rest []string
	lines := strings.Split(strings.TrimSuffix(p.body, "\n"), "\n")[2:]
	for i := 0; i < len(lines); i++ {
		if i+1 < len(lines) && lines[i] == "" && commentNote.MatchString(lines[i+1]) {
			i++
			continue
		}
		rest = append(rest, lines[i])
	}
	var uncut []string
	seen := map[string]int{}
	for _, l := range strings.Split(strings.TrimSuffix(string(artifact), "\n"), "\n") {
		cut := false
		for _, prefix := range prefixes {
			if strings.HasPrefix(l, prefix) {
				seen[prefix]++
				cut = seen[prefix] > commentRows
			}
		}
		if !cut {
			uncut = append(uncut, l)
		}
	}
	if !slices.Equal(rest, uncut) {
		t.Errorf("the comment's own lines are not the report's less its cut rows: %d lines, want %d", len(rest), len(uncut))
	}
	commented := countRows(strings.Join(kept, "\n"), prefixes["table"], prefixes["UNKNOWN"], prefixes["concurrent"])
	order := []string{"table", "UNKNOWN", "concurrent"}
	if len(notes) != len(order) {
		t.Fatalf("the comment holds the notes %q, want one for each of %v", notes, order)
	}
	for i, note := range notes {
		m := commentNote.FindStringSubmatch(note)
		shown, _ := strconv.Atoi(m[2])
		total, _ := strconv.Atoi(m[3])
		prefix := prefixes[order[i]]
		if shown != commentRows || shown != commented[prefix] || total != inArtifact[prefix] || m[5] != postedRef {
			t.Errorf("note %q: the comment holds %d of the %s rows and the report %d, linked at %s", note, commented[prefix], order[i], inArtifact[prefix], postedRef)
		}
	}
}

// The command posts the comment Dispatch takes and refuses, before it writes or uploads anything,
// the one Dispatch refuses, with Dispatch's own refusal: each case is decided by dispatchbody.Check
// over the comment the command builds, and refused says which way Dispatch decides it.
//
//nolint:paralleltest // t.Setenv puts the dispatch stand-in first on PATH.
func TestReadingReportDecidesEachCommentAsDispatchDoes(t *testing.T) {
	paragraphs := make([]string, 0, 2*dispatchbody.ItemBlocks)
	for range dispatchbody.ItemBlocks {
		paragraphs = append(paragraphs, "p", "")
	}
	headings := []string{"```", strings.Repeat("a", 17000), "", strings.Repeat("b", 17000), "```"}
	for range 16400 {
		headings = append(headings, "", "# h")
	}
	fencedItems := []string{"# Report", "", "```"}
	for range commentRows + 1 {
		fencedItems = append(fencedItems, "- x")
	}
	fencedItems = append(fencedItems, "```")
	for _, c := range []struct {
		name    string
		report  []string
		refused bool
	}{
		// A rune count would take 16,001 characters outside the Basic Multilingual Plane, which
		// Dispatch counts as two units each, and a byte count would refuse 32,000 two-byte ones.
		{"32,002 units in 16,001 characters", []string{"# CI and merge-path reading", "", "## Queue at the window's end", "", strings.Repeat("𝄞", 16001)}, true},
		{"32,000 units in 64,000 bytes", []string{"# CI and merge-path reading", "", "## Queue at the window's end", "", strings.Repeat("é", 32000)}, false},
		// Dispatch keeps a fence whole across its empty lines.
		{"a fence of 40,014 units", []string{"# Report", "", "```text", strings.Repeat("a", 20000), "", strings.Repeat("b", 20000), "```"}, true},
		// Dispatch's own block parsers keep a typed block and a footnote definition whole across
		// their empty lines too, where goldmark's stock ones read two paragraphs or code.
		{"a callout of 34,043 units", []string{"# Report", "", `:::callout{kind="note" title="note"}`, strings.Repeat("a", 17000), "", strings.Repeat("b", 17000), ":::"}, true},
		{"a footnote definition of 34,012 units", []string{"# Report", "", "See [^1].", "", "[^1]: " + strings.Repeat("a", 17000), "", "    " + strings.Repeat("b", 17000)}, true},
		// Past 65,536 elements Dispatch reads no markdown and cuts at blank lines, so the fence of
		// 34,010 units stands as two pieces under the bound, and Dispatch takes the comment.
		{"a fence of 34,010 units among 16,400 headings", headings, false},
		{"more blocks than Dispatch takes", paragraphs, true},
		// A job name the printer writes unescaped puts a third cell in a row of two, which Dispatch's
		// parse refuses; Dispatch then stores the comment as text, and takes it.
		{"a job name holding a pipe", []string{"# Report", "", "| Run | Job |", "| --- | --- |", "| 1 | `build | test` |"}, false},
		{"a block of HTML", []string{"# Report", "", "<div>", "x", "</div>"}, false},
		// Item lines in a fence are a run all the same: the cut is the report's lines', and
		// Dispatch decides the comment it makes.
		{"101 item lines in a fence", fencedItems, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := postReport(t, postCase{report: c.report})
			body := buildComment(p.lines, postedRef)
			dispatch := dispatchbody.Check(body)
			if (dispatch != nil) != c.refused {
				t.Fatalf("Dispatch decides the comment with %v, want refused %t", dispatch, c.refused)
			}
			if dispatch == nil {
				if p.status != 0 || p.err != nil || len(p.calls) != 3 || p.body != body {
					t.Fatalf("status %d, error %v, calls %d: the comment Dispatch takes is not posted as built", p.status, p.err, len(p.calls))
				}
				return
			}
			if want := "Dispatch refuses the comment: " + dispatch.Error() + "; nothing is posted"; p.status != 1 || p.err == nil || p.err.Error() != want {
				t.Fatalf("status %d, error %v; want 1 and %q", p.status, p.err, want)
			}
			postedNothing(t, p)
		})
	}
}

// A heading with a paragraph right under it is two blocks to Dispatch, so a comment that holds
// them is taken however long the paragraph is up to the bound, though no blank line parts them.
func TestAcceptCommentTakesWhatDispatchTakes(t *testing.T) {
	t.Parallel()
	body := "The whole report.\n\n# Heading\n" + strings.Repeat("a", 32000) + "\n"
	if dispatch, got := dispatchbody.Check(body), acceptComment(body); dispatch != nil || got != nil {
		t.Fatalf("Dispatch decides %v and the command %v, want both to take the comment", dispatch, got)
	}
}

// The report's own lines decide a run, whatever Dispatch reads in them: a list whose first item is
// empty (`-`) is no item line, so the 150 lines under it are a run of 150, cut to 100, and the 100
// lines under it a run of 100, left whole.
//
//nolint:paralleltest // t.Setenv puts the dispatch stand-in first on PATH.
func TestReadingReportCutsTheLinesUnderAnEmptyFirstItem(t *testing.T) {
	for _, children := range []int{150, 100} {
		t.Run(fmt.Sprintf("%d children", children), func(t *testing.T) {
			report := []string{"# Report", "", "-"}
			for i := range children {
				report = append(report, fmt.Sprintf("  1. child %d", i))
			}
			p := postReport(t, postCase{report: report})
			if p.status != 0 || p.err != nil {
				t.Fatalf("status %d, error %v", p.status, p.err)
			}
			kept := "\n-\n" + strings.Join(report[3:3+min(children, commentRows)], "\n") + "\n"
			if children > commentRows {
				kept += fmt.Sprintf("\nThis list run shows the first %d of its %d item lines; the report holds them all: %s.\n", commentRows, children, postedRef)
			}
			if !strings.Contains(p.body, kept+"\n## Concurrent CI changes\n") {
				t.Errorf("the comment holds %q, want the empty item, its first lines and any note %q", p.body, kept)
			}
		})
	}
}

// A list whose items stand two columns in is a list run, and every item line of it counts, nested
// ones too.
//
//nolint:paralleltest // t.Setenv puts the dispatch stand-in first on PATH.
func TestReadingReportCutsAnIndentedList(t *testing.T) {
	report := []string{"## Runs", "", "  - parent"}
	for i := range 150 {
		report = append(report, fmt.Sprintf("    - child %d", i+1))
	}
	p := postReport(t, postCase{report: report})
	if p.status != 0 || p.err != nil {
		t.Fatalf("status %d, error %v", p.status, p.err)
	}
	note := "This list run shows the first 100 of its 151 item lines; the report holds them all: " + postedRef + "."
	if !strings.Contains(p.body, "\n  - parent\n") || !strings.Contains(p.body, "\n    - child 99\n\n"+note+"\n") || strings.Contains(p.body, "child 100\n") {
		t.Errorf("the comment holds %q, want the parent, its first 99 children and %q", p.body, note)
	}
}

// A table that stands inside a list item is indented, so its lines are no table run and no list
// run: the one item and the table under it stay whole, and no note counts the table's rows as the
// list's.
//
//nolint:paralleltest // t.Setenv puts the dispatch stand-in first on PATH.
func TestReadingReportLeavesATableInAListWhole(t *testing.T) {
	report := []string{"# Report", "", "- parent", "", "  | a | b |", "  | --- | --- |"}
	for i := range 150 {
		report = append(report, fmt.Sprintf("  | %d | x |", i))
	}
	p := postReport(t, postCase{report: report})
	if p.status != 0 || p.err != nil {
		t.Fatalf("status %d, error %v", p.status, p.err)
	}
	if !strings.Contains(p.body, "\n"+strings.Join(report, "\n")+"\n") {
		t.Errorf("the comment does not hold the item and its table whole")
	}
	var notes []string
	for _, l := range strings.Split(p.body, "\n") {
		if commentNote.MatchString(l) {
			notes = append(notes, l)
		}
	}
	if want := fmt.Sprintf("This list run shows the first 100 of its %d item lines; the report holds them all: %s.", concurrents, postedRef); len(notes) != 1 || notes[0] != want {
		t.Errorf("the comment's notes %q, want only the concurrent changes' %q", notes, want)
	}
}

// A run is the report's lines as its file holds them: an entry that holds a line feed is two item
// lines, `- - x` is one, a line indented by a tab ends a run, and a pipe run of two lines has no
// row lines to cut.
func TestBuildCommentCountsTheReportsOwnLines(t *testing.T) {
	t.Parallel()
	report := []string{"## Runs", "", "- - x"}
	for range 49 {
		report = append(report, "- a\n- b")
	}
	report = append(report, "- c", "- d", "\t- tabbed", "", "| a |", "| b |")
	body := buildComment(report, postedRef)
	lines := strings.Split(strings.Join(report, "\n"), "\n")
	want := strings.Join(lines[2:102], "\n") + "\n\nThis list run shows the first 100 of its 101 item lines; the report holds them all: " + postedRef + ".\n\n\t- tabbed\n\n| a |\n| b |\n"
	if !strings.HasSuffix(body, "\n\n## Runs\n\n"+want) {
		t.Errorf("the comment ends %q, want %q", body[max(0, len(body)-len(want)-20):], want)
	}
}

//nolint:paralleltest // t.Setenv puts the dispatch stand-in first on PATH.
func TestReadingReportLinksTheSlugDispatchNames(t *testing.T) {
	taken := postedRef + "-2"
	p := postReport(t, postCase{report: sevenDayReport(), answer: uploaded(taken)})
	if p.status != 0 || p.err != nil {
		t.Fatalf("status %d, error %v", p.status, p.err)
	}
	if strings.Count(p.body, taken+".") != 4 {
		t.Errorf("the comment links %s %d times, want its lead and its three notes", taken, strings.Count(p.body, taken+"."))
	}
	p = postReport(t, postCase{report: sevenDayReport(), answer: "Uploaded, with no reference"})
	if p.status != 1 || p.err == nil || len(p.calls) != 2 || p.body != "" {
		t.Errorf("status %d, error %v, calls %q: an answer that names no reference gets a comment", p.status, p.err, p.calls)
	}
}

// A run again after one that attached the report and wrote it but posted no comment links the file
// the issue holds, under the slug Dispatch gave it, and uploads nothing.
//
//nolint:paralleltest // t.Setenv puts the dispatch stand-in first on PATH.
func TestReadingReportLinksTheReportTheIssueHolds(t *testing.T) {
	slug := "ci-reading-4242-txt-2"
	p := postReport(t, postCase{report: sevenDayReport(), held: func(report []byte) string { return heldAs(slug, report) }, written: true})
	if p.status != 0 || p.err != nil {
		t.Fatalf("status %d, error %v", p.status, p.err)
	}
	if want := [][]string{listCall, commentCall}; fmt.Sprint(p.calls) != fmt.Sprint(want) {
		t.Errorf("dispatch calls %q, want %q", p.calls, want)
	}
	if held := "dispatch://ACME-7798/artifact/" + slug + "."; strings.Count(p.body, held) != 4 {
		t.Errorf("the comment links %s %d times, want its lead and its three notes", held, strings.Count(p.body, held))
	}
}

//nolint:paralleltest // t.Setenv puts the dispatch stand-in first on PATH.
func TestReadingReportRefusesAnotherTextUnderItsName(t *testing.T) {
	other := []byte("another reading's report\n")
	p := postReport(t, postCase{report: sevenDayReport(), held: func([]byte) string { return heldAs("ci-reading-4242-txt", other) }})
	want := fmt.Sprintf("ACME-7798 already holds ci-reading-4242.txt with sha256 %x, not the report's %x; nothing is posted", sha256.Sum256(other), sha256.Sum256(p.report))
	if p.status != 1 || p.err == nil || p.err.Error() != want {
		t.Fatalf("status %d, error %v; want 1 and %q", p.status, p.err, want)
	}
	if fmt.Sprint(p.calls) != fmt.Sprint([][]string{listCall}) {
		t.Errorf("dispatch calls %q, want only the listing", p.calls)
	}
	if _, err := os.Stat(p.output); !os.IsNotExist(err) {
		t.Errorf("the report was written (%v)", err)
	}
}

//nolint:paralleltest // t.Setenv puts the dispatch stand-in first on PATH.
func TestReadingArtifactNameIsTheRunThatInventoriedTheSummary(t *testing.T) {
	summary := []byte(`{"profile":"ci-reading-v23"}`)
	digest := fmt.Sprintf("%x", sha256.Sum256(summary))
	invocation := func(run string, of []byte) []byte {
		raw, _ := json.Marshal(map[string]any{"run_id": run,
			"files": []fileIdentity{{Kind: "reading-summary", Member: "reading.json", SHA256: fmt.Sprintf("%x", sha256.Sum256(of)), Bytes: int64(len(of))}}})
		return raw
	}
	for _, c := range []struct {
		name, run string
		of        []byte
		want      string
	}{
		{"an Actions reading", "4242", summary, "ci-reading-4242.txt"},
		{"a pod qualification", "", summary, "ci-reading-pod-" + digest[:12] + ".txt"},
		{"another summary", "4242", []byte("{}"), ""},
		{"no run", "run", summary, ""},
	} {
		got, err := readingArtifactName(invocation(c.run, c.of), summary)
		if got != c.want || (err == nil) != (c.want != "") {
			t.Errorf("%s: %q, %v; want %q", c.name, got, err, c.want)
		}
	}
	p := postReport(t, postCase{report: []string{"# CI and merge-path reading"}, summaryFor: []byte("{}")})
	if p.status != 1 || p.err == nil || !strings.Contains(p.err.Error(), "inventories no reading.json") {
		t.Errorf("status %d, error %v: an invocation of another summary names the artifact", p.status, p.err)
	}
	postedNothing(t, p)
	if status, err := readingReportCommand(t.Context(), []string{"--summary", "s", "--keys", "k", "--concurrent", "c", "--output", "o", "--post-issue", postKey}); status != 2 || err == nil {
		t.Errorf("--post-issue without --invocation: status %d, error %v", status, err)
	}
}
