package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/sjawhar/envoy/testexec"
)

// commentUnitsCeiling is the most UTF-16 units the comment of a report shaped as a seven-day
// reading's may hold. Dispatch weighed the densest block of that reading's report, its table, at
// 76,870 elements over 216,711 units, 0.355 elements a unit: at that weight 90,000 units weigh
// 31,950 elements, under half of the 65,536 within which Dispatch reads a body as markdown. It
// counted the comment of the real report at 77,411 units and 12,390 elements.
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

// postedReading is what a postCase's run did: its exit, the report it writes, the stand-in's calls
// in order and the comment's body.
type postedReading struct {
	status int
	err    error
	output string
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
	p := postedReading{output: filepath.Join(dir, "report.txt"), report: []byte(strings.Join(lines, "\n") + "\n")}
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

var commentNote = regexp.MustCompile(`^This (table|list) shows the first ([0-9]+) of its ([0-9]+) (rows|items); the report holds them all: (\S+)\.$`)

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

// The comment is held to Dispatch's bounds as Dispatch cuts a body: at the starts of the blocks
// its markdown parse reads, so a fence or a list holding empty lines, an indented list and an
// indented code block are one block each, and a heading and the paragraph right under it are two;
// and, for a body it cannot parse, at every line of only blanks.
func TestCommentBlocksAreTheBlocksDispatchCuts(t *testing.T) {
	t.Parallel()
	body := "# Heading\nLead paragraph.\n\n```text\na\n\nb\n```\n\n  - parent\n    - child\n\n  - sibling\n\nThen.\n\n    code\n\n    more code\n\n" +
		"| a | b |\n| --- | --- |\n| 1 | 2 |\n"
	texts := func(blocks []markdownBlock) []string {
		var got []string
		for _, b := range blocks {
			got = append(got, body[b.from:b.to])
		}
		return got
	}
	blocks, parsed := blockStarts(body)
	want := []string{"# Heading", "Lead paragraph.", "```text\na\n\nb\n```", "  - parent\n    - child\n\n  - sibling", "Then.", "    code\n\n    more code", "| a | b |\n| --- | --- |\n| 1 | 2 |"}
	if got := texts(blocks); !parsed || fmt.Sprintf("%q", got) != fmt.Sprintf("%q", want) {
		t.Errorf("blocks at their starts %q (%t), want %q", got, parsed, want)
	}
	body = "a\r\n \t\r\nb\n\n\nc"
	if got, want := texts(blankLineBlocks(body)), []string{"a", "b", "c"}; fmt.Sprintf("%q", got) != fmt.Sprintf("%q", want) {
		t.Errorf("blocks at blank lines %q, want %q", got, want)
	}
}

func TestReadingReportAttachesTheReportThenPostsACommentThatFits(t *testing.T) {
	// Not parallel: t.Setenv puts the dispatch stand-in first on PATH.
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

	units := 0
	for i, block := range strings.Split(strings.TrimSuffix(p.body, "\n"), "\n\n") {
		n := len(utf16.Encode([]rune(block)))
		units += n
		if n > commentBlockUnits {
			t.Errorf("the comment's block %d is %d UTF-16 units, past Dispatch's %d", i+1, n, commentBlockUnits)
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
	if len(kept) == 0 || kept[0] != "The whole report, as `ci-test-results reading-report` wrote it: "+postedRef+". Each table and list cut below says how many rows the report holds." {
		t.Fatalf("the comment opens %q, want the line that links the report", kept[:min(1, len(kept))])
	}
	// The comment is the report's own lines, less the rows it cuts, so no number in it differs.
	rest := strings.Split(string(artifact), "\n")
	for _, l := range kept[1:] {
		if l == "" {
			continue
		}
		for len(rest) > 0 && rest[0] != l {
			rest = rest[1:]
		}
		if len(rest) == 0 {
			t.Fatalf("the comment's line %q is not the report's next", l)
		}
		rest = rest[1:]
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

func TestReadingReportRefusesABlockPastTheBoundAndPostsNothing(t *testing.T) {
	// Not parallel: t.Setenv puts the dispatch stand-in first on PATH.
	for _, c := range []struct {
		name   string
		report []string
		want   string
	}{
		// A rune count would take 16,001 characters outside the Basic Multilingual Plane, which
		// Dispatch counts as two units each, and a byte count would refuse 32,000 two-byte ones.
		{"32,002 units in 16,001 characters", []string{"# CI and merge-path reading", "", "## Queue at the window's end", "", strings.Repeat("𝄞", 16001)},
			`the comment's block 4, cut at its block starts, under "## Queue at the window's end", opening "` + strings.Repeat("𝄞", 60) + `…", is 32002 UTF-16 units, past Dispatch's 32000-unit block bound; nothing is posted`},
		{"32,000 units in 64,000 bytes", []string{"# CI and merge-path reading", "", "## Queue at the window's end", "", strings.Repeat("é", 32000)}, ""},
		// Dispatch keeps a fence whole across its empty lines: "body block 3 (code_block) is
		// 8014 characters over the 32000-character block limit (40014/32000)".
		{"a fence of 40,014 units", []string{"# Report", "", "```text", strings.Repeat("a", 20000), "", strings.Repeat("b", 20000), "```"},
			"the comment's block 3, cut at its block starts, under \"# Report\", opening \"```text\", is 40014 UTF-16 units, past Dispatch's 32000-unit block bound; nothing is posted"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := postReport(t, postCase{report: c.report})
			if c.want == "" {
				if p.status != 0 || p.err != nil || len(p.calls) != 3 || !strings.Contains(p.body, c.report[len(c.report)-1]) {
					t.Fatalf("status %d, error %v, calls %q: a block at the bound is not posted whole", p.status, p.err, p.calls)
				}
				return
			}
			if p.status != 1 || p.err == nil || p.err.Error() != c.want {
				t.Fatalf("status %d, error %v; want 1 and %q", p.status, p.err, c.want)
			}
			postedNothing(t, p)
		})
	}
}

func TestReadingReportRefusesMoreBlocksThanDispatchTakes(t *testing.T) {
	// Not parallel: t.Setenv puts the dispatch stand-in first on PATH.
	report := make([]string, 0, 2*commentBlocks)
	for range commentBlocks {
		report = append(report, "p", "")
	}
	p := postReport(t, postCase{report: report})
	if p.status != 1 || p.err == nil || !strings.HasPrefix(p.err.Error(), "the comment cut at its block starts is ") ||
		!strings.HasSuffix(p.err.Error(), " blocks, past Dispatch's 32768-block bound; nothing is posted") {
		t.Fatalf("status %d, error %v; want 1 and the block count refused", p.status, p.err)
	}
	postedNothing(t, p)
}

// A list whose items stand two columns in is a list, and the cap counts its items at every depth.
func TestReadingReportCutsAnIndentedList(t *testing.T) {
	// Not parallel: t.Setenv puts the dispatch stand-in first on PATH.
	report := []string{"## Runs", "", "  - parent"}
	for i := range 150 {
		report = append(report, fmt.Sprintf("    - child %d", i+1))
	}
	p := postReport(t, postCase{report: report})
	if p.status != 0 || p.err != nil {
		t.Fatalf("status %d, error %v", p.status, p.err)
	}
	note := "This list shows the first 100 of its 151 items; the report holds them all: " + postedRef + "."
	if !strings.Contains(p.body, "\n  - parent\n") || !strings.Contains(p.body, "\n    - child 99\n\n"+note+"\n") || strings.Contains(p.body, "child 100\n") {
		t.Errorf("the comment holds %q, want the parent, its first 99 children and %q", p.body, note)
	}
}

func TestReadingReportLinksTheSlugDispatchNames(t *testing.T) {
	// Not parallel: t.Setenv puts the dispatch stand-in first on PATH.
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
func TestReadingReportLinksTheReportTheIssueHolds(t *testing.T) {
	// Not parallel: t.Setenv puts the dispatch stand-in first on PATH.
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

func TestReadingReportRefusesAnotherTextUnderItsName(t *testing.T) {
	// Not parallel: t.Setenv puts the dispatch stand-in first on PATH.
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

func TestReadingArtifactNameIsTheRunThatInventoriedTheSummary(t *testing.T) {
	// Not parallel: t.Setenv puts the dispatch stand-in first on PATH.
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
