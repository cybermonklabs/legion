// Package report writes the quality report: report.json, which `quality runs` reads back, and the
// Markdown summary of ci.yaml's quality job and the quality-report check.
package report

import (
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// Schema names the layout of report.json. The JSON keys are the Go field names of Report and of
// the types it holds, so renaming one of those fields is a new schema.
const Schema = "legion-quality-report/v1"

// SummaryLimit is the most bytes the summary takes: GitHub keeps 1 MiB of one step's job
// summary, and this leaves a margin below it.
const SummaryLimit = 1_000_000

// CheckSummaryLimit is the most bytes the check run's summary takes. GitHub refuses a check run's
// summary longer than 65,535 characters, and no character is shorter than one byte.
const CheckSummaryLimit = 65_000

// censusNames is the most paths with no class, and the most paths of one unknown class value, the
// summary names.
const censusNames = 20

// Report is one run of the report over a pull request.
type Report struct {
	Schema         string
	Base, Head     string // commit SHAs
	PullRequest    int    // from GITHUB_EVENT_PATH; 0 off CI
	Census         census.Census
	CensusChanged  bool     // the change edits the census, the root .gitattributes
	ChangedPins    []string // pin files the change edits
	ChangedConfigs []string
	Unread         []string
	Notes          []string
	Rows           []run.Row
}

// WriteJSON writes r to path as indented JSON, through a temporary file in the same directory,
// so a reader never finds half a report. An empty Schema is written as Schema; another is refused.
func WriteJSON(path string, r Report) (err error) {
	if r.Schema == "" {
		r.Schema = Schema
	}
	if r.Schema != Schema {
		return fmt.Errorf("report schema %q is not %s", r.Schema, Schema)
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".report-*.json")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			if removeErr := os.Remove(tmp.Name()); removeErr != nil {
				log.Printf("quality: remove temporary report %s: %v", tmp.Name(), removeErr)
			}
		}
	}()
	_, err = tmp.Write(append(data, '\n'))
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// ParseJSON reads the bytes of a report.json that WriteJSON wrote, and refuses one of another
// schema.
func ParseJSON(data []byte) (Report, error) {
	var r Report
	if err := json.Unmarshal(data, &r); err != nil {
		return Report{}, err
	}
	if r.Schema != Schema {
		return Report{}, fmt.Errorf("schema %q is not %s", r.Schema, Schema)
	}
	return r, nil
}

// Failed reports whether the report failed, which its exit status says: a FAILED row, a census
// that fails (census.Census.Failed), or a finding the head adds that the base does not have (a New
// finding of a row that ran, a PARTIAL row's among them). A finding the base already has never
// fails it.
func Failed(r Report) bool {
	return r.Census.Failed() || hasStatus(r, run.StatusFailed) || addsFindings(r)
}

// addsFindings reports whether any tool's row holds a finding the head adds that the base does
// not have.
func addsFindings(r Report) bool {
	return slices.ContainsFunc(r.Rows, func(row run.Row) bool { return len(row.Delta.New) > 0 })
}

// The conclusions of the quality-report check run.
const (
	ConclusionSuccess = "success"
	ConclusionNeutral = "neutral"
	ConclusionFailure = "failure"
)

// Conclusion is the quality-report check's conclusion. It is failure when the report failed
// (Failed): a FAILED row, whose tool could not read its input, ran past its deadline, was not at
// its pin or could not run, a census that fails, or a new finding. It is neutral when a row is
// PARTIAL and the report did not fail: a tool ran and read some of the change but not all of it,
// and found nothing new in what it read. Otherwise it is success.
func Conclusion(r Report) string {
	switch {
	case Failed(r):
		return ConclusionFailure
	case hasStatus(r, run.StatusPartial):
		return ConclusionNeutral
	}
	return ConclusionSuccess
}

func hasStatus(r Report, status string) bool {
	return slices.ContainsFunc(r.Rows, func(row run.Row) bool { return row.Status == status })
}

// Unread lists each class of a changed path that no tool reads, as "class: reason". Each side's
// paths are classed in one batch: a change against the empty tree adds every tracked path.
func Unread(env run.Env, changes []gitx.Change) ([]string, error) {
	paths := map[string][]string{}
	for _, ch := range changes {
		side := "head"
		if ch.Status == 'D' {
			side = "base"
		}
		paths[side] = append(paths[side], ch.Path)
	}
	var out []string
	for _, side := range []string{"base", "head"} {
		if len(paths[side]) == 0 {
			continue
		}
		classes, err := env.Classes(side, paths[side])
		if err != nil {
			return nil, err
		}
		for _, p := range paths[side] {
			class, ok := census.Lookup(classes[p])
			if !ok || len(class.Tools) > 0 {
				continue
			}
			if line := class.Name + ": " + class.Reason; !slices.Contains(out, line) {
				out = append(out, line)
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

// line is one line of the summary.
type line struct {
	text    string
	row     bool // a row of the tool table
	finding bool
	opens   bool
	closes  bool
}

const closeDetails = "</details>"

// Markdown is the summary: what the report read, a row for each tool in the order of
// census.ToolNames, the changed classes no tool reads, and each tool's new and fixed findings.
// No line sums two tools. Past limit bytes, it stops at a whole line, closes an open <details>,
// and after a blank line, so no table or list takes it in, says that it stops there and how many
// rows of the tool table and findings it left out.
func Markdown(r Report, limit int) string {
	return measure(summaryLines(r)).render(limit)
}

// Summaries is Markdown at SummaryLimit, for the job summary, and at CheckSummaryLimit, for the
// check run, from one build of the summary's lines; a summary that fits CheckSummaryLimit is the
// one string twice.
func Summaries(r Report) (step, check string) {
	m := measure(summaryLines(r))
	step = m.render(SummaryLimit)
	if m.size <= CheckSummaryLimit {
		return step, step
	}
	return step, m.render(CheckSummaryLimit)
}

// measured is the summary's lines with the bytes of the whole text, each line with its newline,
// and the counts of tool rows and of findings among them.
type measured struct {
	lines                []line
	size, rows, findings int
}

func measure(lines []line) measured {
	m := measured{lines: lines}
	for _, l := range lines {
		m.size += len(l.text) + 1
		if l.row {
			m.rows++
		}
		if l.finding {
			m.findings++
		}
	}
	return m
}

// render is the summary within limit bytes, as Markdown says.
func (m measured) render(limit int) string {
	var b strings.Builder
	if m.size <= limit {
		b.Grow(m.size)
		for _, l := range m.lines {
			b.WriteString(l.text)
			b.WriteByte('\n')
		}
		return b.String()
	}
	// The reserve holds the closing </details>, the blank line before the notice, and the notice
	// at the totals: a smaller count left out has no more digits.
	reserve := len(closeDetails) + 2 + len(notice(m.rows, m.findings)) + 1
	open, blank, rows, findings := false, true, 0, 0
	for _, l := range m.lines {
		if b.Len()+len(l.text)+1+reserve > limit {
			break
		}
		b.WriteString(l.text)
		b.WriteByte('\n')
		blank = l.text == ""
		if l.row {
			rows++
		}
		if l.finding {
			findings++
		}
		if l.opens {
			open = true
		}
		if l.closes {
			open = false
		}
	}
	if open {
		b.WriteString(closeDetails + "\n")
		blank = false
	}
	if !blank {
		b.WriteByte('\n')
	}
	b.WriteString(notice(m.rows-rows, m.findings-findings) + "\n")
	return b.String()
}

// notice says that the summary stops, and counts the rows of the tool table and the findings it
// left out, which report.json in the artifact holds; its last line is the count of findings.
func notice(rows, findings int) string {
	return fmt.Sprintf("The summary stops here, at its limit: %d more rows of the tool table are in the artifact quality-report.\n"+
		"%d more findings are in the artifact quality-report.", rows, findings)
}

func summaryLines(r Report) []line {
	var out []line
	add := func(texts ...string) {
		for _, t := range texts {
			out = append(out, line{text: t})
		}
	}
	add("## Quality report", "",
		"A finding the head adds that its base does not have fails this check; a finding the base already has never does.", "",
		verdict(r), "",
		fmt.Sprintf("Base %s, head %s.", code(short(r.Base)), code(short(r.Head))), "",
		"Census: "+r.Census.Line()+".", "")
	rows := ordered(r.Rows)
	var notes []string
	// Each list of paths names at most censusNames (someOf), so a census with thousands of paths
	// with no class, as a tree with no .gitattributes has, still leaves room for the table.
	if len(r.Census.Unclassified) > 0 {
		notes = append(notes, "- No quality-class on "+someOf(r.Census.Unclassified)+"; `quality census` lists every such path.")
	}
	for _, value := range slices.Sorted(maps.Keys(r.Census.Unknown)) {
		notes = append(notes, "- The quality-class "+code(value)+", which no class of the table is, is on "+someOf(r.Census.Unknown[value])+".")
	}
	for _, n := range r.Notes {
		notes = append(notes, "- "+text(n))
	}
	for _, row := range rows {
		if row.Status == run.StatusPartial {
			notes = append(notes, "- "+text(row.Tool)+" is PARTIAL, not clean: it did not read "+someOf(row.Unread)+".")
		}
	}
	for _, p := range r.ChangedPins {
		notes = append(notes, "- The change edits the tool pin "+code(p)+": the counts do not include its effect.")
	}
	if r.CensusChanged {
		// Each side's classes come from its own commit, so this edit's effect is in the counts.
		notes = append(notes, "- The change edits the census, "+code(".gitattributes")+": each side reads its own commit's classes, so a changed file the edit moves out of a tool's class shows that file's base findings as Fixed.")
	}
	for _, p := range r.ChangedConfigs {
		notes = append(notes, "- The change edits the configuration file "+code(p)+": the counts do not include its effect.")
	}
	for _, row := range rows {
		for _, p := range row.ConfigNew {
			notes = append(notes, fmt.Sprintf("- %s read %s from the head on both sides: the base holds none.", text(row.Tool), code(p)))
		}
	}
	if len(notes) > 0 {
		add(notes...)
		add("")
	}
	add("| Tool | Version | Status | Inputs (base → head) | New | Fixed | Unchanged | Dropped | Time |",
		"| --- | --- | --- | --- | ---: | ---: | ---: | ---: | ---: |")
	for _, row := range rows {
		out = append(out, line{text: tableRow(row), row: true})
	}
	add("")
	if len(r.Unread) > 0 {
		add("Changed files of classes no tool reads:", "")
		for _, u := range r.Unread {
			add("- " + text(u))
		}
		add("")
	}
	for _, row := range rows {
		if (row.Status != run.StatusRan && row.Status != run.StatusPartial) || len(row.Delta.New)+len(row.Delta.Fixed) == 0 {
			continue
		}
		out = append(out, line{text: fmt.Sprintf("<details><summary>%s: %d new, %d fixed</summary>", text(row.Tool), len(row.Delta.New), len(row.Delta.Fixed)), opens: true})
		add("")
		for _, list := range []struct {
			name     string
			findings []diag.Finding
		}{{"New", row.Delta.New}, {"Fixed", row.Delta.Fixed}} {
			if len(list.findings) == 0 {
				continue
			}
			add(list.name+":", "")
			for _, f := range list.findings {
				item := "- " + findingText(f)
				if list.name == "Fixed" && slices.Contains(row.Deleted, f.Path) {
					item += " (file deleted)"
				}
				out = append(out, line{text: item, finding: true})
			}
			add("")
		}
		out = append(out, line{text: closeDetails, closes: true})
		add("")
	}
	return out
}

// verdict is the summary's line that says what the check concluded and why. Like every line of the
// summary, it names no tool beside another and sums no counts: each tool's row holds its own.
func verdict(r Report) string {
	var why []string
	if addsFindings(r) {
		why = append(why, "the head adds findings its base does not have (each tool's New column, and its list below)")
	}
	if hasStatus(r, run.StatusFailed) {
		why = append(why, "a tool gave no result (its FAILED row says why)")
	}
	if r.Census.Failed() {
		why = append(why, "the census fails (the notes below name the paths)")
	}
	switch {
	case len(why) > 0:
		return "**Failure**: " + strings.Join(why, "; ") + "."
	case hasStatus(r, run.StatusPartial):
		return "**Neutral**: no new finding in what the tools read, and a PARTIAL row did not read all of the change."
	}
	return "**Success**: no new finding."
}

// ordered is the rows in the order of census.ToolNames, then any other tool in its given order.
func ordered(rows []run.Row) []run.Row {
	place := func(tool string) int {
		if i := slices.Index(census.ToolNames, tool); i >= 0 {
			return i
		}
		return len(census.ToolNames)
	}
	out := slices.Clone(rows)
	slices.SortStableFunc(out, func(a, b run.Row) int { return place(a.Tool) - place(b.Tool) })
	return out
}

// someOf names the first censusNames of paths, each as a code span, and the count of the rest:
// "`a`, `b` and 3 more".
func someOf(paths []string) string {
	shown := make([]string, 0, min(len(paths), censusNames))
	for _, p := range paths[:min(len(paths), censusNames)] {
		shown = append(shown, code(p))
	}
	s := strings.Join(shown, ", ")
	if more := len(paths) - censusNames; more > 0 {
		s += fmt.Sprintf(" and %d more", more)
	}
	return s
}

func tableRow(row run.Row) string {
	status := row.Status
	if row.Reason != "" {
		status += ": " + row.Reason
	}
	if row.Status == run.StatusPartial {
		status += fmt.Sprintf(": did not read %d changed files", len(row.Unread))
	}
	cells := []string{cell(row.Tool), orDash(cell(row.Version)), cell(status)}
	if row.Status == run.StatusRan || row.Status == run.StatusPartial {
		cells = append(cells,
			fmt.Sprintf("%d → %d", row.Inputs[0], row.Inputs[1]),
			fmt.Sprint(len(row.Delta.New)), fmt.Sprint(len(row.Delta.Fixed)), fmt.Sprint(len(row.Delta.Unchanged)), fmt.Sprint(row.Dropped))
	} else {
		// A tool that did not run read nothing: no count of its reads as clean.
		cells = append(cells, "—", "—", "—", "—", "—")
	}
	cells = append(cells, duration(row.Elapsed))
	return "| " + strings.Join(cells, " | ") + " |"
}

// findingText is "path:line rule message", with the anchor of a finding that names no line when
// it says more than the message (a cycle).
func findingText(f diag.Finding) string {
	where := f.Path
	if f.Line > 0 {
		where = fmt.Sprintf("%s:%d", f.Path, f.Line)
	}
	s := code(where) + " " + text(f.Rule) + " " + text(f.Message)
	if f.Line == 0 && f.Anchor != "" && f.Anchor != f.Message {
		s += " (" + text(f.Anchor) + ")"
	}
	return s
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func duration(d time.Duration) string {
	if d >= time.Second {
		return d.Round(100 * time.Millisecond).String()
	}
	return d.Round(time.Millisecond).String()
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

var htmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// cell is s as the text of one table cell: HTML and the column separator escaped, each line break
// a <br>.
func cell(s string) string {
	s = htmlEscaper.Replace(strings.TrimRight(s, "\n"))
	return strings.NewReplacer("|", `\|`, "\r\n", "<br>", "\n", "<br>").Replace(s)
}

var markdownEscaper = strings.NewReplacer(
	"&", "&amp;", "<", "&lt;", ">", "&gt;",
	`\`, `\\`, "`", "\\`", "*", `\*`, "_", `\_`, "[", `\[`, "]", `\]`, "|", `\|`, "~", `\~`,
	"\r\n", " ", "\n", " ",
)

// text is s as literal Markdown text on one line.
func text(s string) string { return markdownEscaper.Replace(s) }

// code is s as one Markdown code span, whatever backticks it holds; "" is a dash.
func code(s string) string {
	if s == "" {
		return "—"
	}
	s = strings.NewReplacer("\r\n", " ", "\n", " ").Replace(s)
	longest, streak := 0, 0
	for _, c := range s {
		if c == '`' {
			streak++
			longest = max(longest, streak)
		} else {
			streak = 0
		}
	}
	fence := strings.Repeat("`", longest+1)
	if strings.HasPrefix(s, "`") || strings.HasSuffix(s, "`") {
		s = " " + s + " "
	}
	return fence + s + fence
}
