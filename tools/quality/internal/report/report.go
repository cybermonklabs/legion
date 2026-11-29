// Package report writes the quality report: report.json, which `quality runs` reads back, and the
// Markdown summary of the lint job and the quality-report check.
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
	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// Schema names the layout of report.json. The JSON keys are the Go field names of Report and of
// the types it holds, so renaming one of those fields is a new schema.
const Schema = "legion-quality-report/v1"

// SummaryLimit is the most bytes GitHub keeps of one step's job summary.
const SummaryLimit = 1_000_000

// censusNames is the most paths with no class, and the most paths of one unknown class value, the
// summary names.
const censusNames = 20

// Report is one run of the report over a pull request.
type Report struct {
	Schema         string // Schema
	Base, Head     string // commit SHAs
	PullRequest    int    // from GITHUB_EVENT_PATH; 0 off CI
	Census         census.Census
	ChangedPins    []string // pin files the change edits
	ChangedConfigs []string // configuration files the change edits
	Unread         []string // changed classes with no tool, each "class: reason"
	Notes          []string // what else the summary says, such as a queue wait the report could not read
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

// ReadJSON reads a report.json that WriteJSON wrote, and refuses one of another schema.
func ReadJSON(path string) (Report, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Report{}, err
	}
	var r Report
	if err := json.Unmarshal(data, &r); err != nil {
		return Report{}, fmt.Errorf("%s: %w", path, err)
	}
	if r.Schema != Schema {
		return Report{}, fmt.Errorf("%s: schema %q is not %s", path, r.Schema, Schema)
	}
	return r, nil
}

// Failed reports whether the check fails: a FAILED row, an unclassified path, a class value the
// table does not hold, or a census that read no path. A new finding never fails it.
func Failed(r Report) bool {
	if r.Census.Tracked == 0 || len(r.Census.Unclassified) > 0 || r.Census.UnknownPaths() > 0 {
		return true
	}
	for _, row := range r.Rows {
		if row.Status == run.StatusFailed {
			return true
		}
	}
	return false
}

// Partial reports whether a row is PARTIAL: a tool ran and read some of the change but not all
// of it. A report that has not failed and is partial is neither clean nor failed, so its check
// is neutral.
func Partial(r Report) bool {
	for _, row := range r.Rows {
		if row.Status == run.StatusPartial {
			return true
		}
	}
	return false
}

// line is one line of the summary.
type line struct {
	text    string
	finding bool // one finding of a list, which the truncation notice counts
	opens   bool // opens a <details> block
	closes  bool // closes it
}

const closeDetails = "</details>"

// Markdown is the summary: what the report read, a row for each tool in the order of
// census.ToolNames, the changed classes no tool reads, and each tool's new and fixed findings.
// No line sums two tools. Past limit bytes, it stops at a whole line, closes an open <details>
// and says how many findings it left out.
func Markdown(r Report, limit int) string {
	lines := summaryLines(r)
	var full strings.Builder
	findings := 0
	for _, l := range lines {
		full.WriteString(l.text + "\n")
		if l.finding {
			findings++
		}
	}
	if full.Len() <= limit {
		return full.String()
	}
	reserve := len(closeDetails) + 2 + len(notice(findings)) + 1
	var b strings.Builder
	open, shown := false, 0
	for _, l := range lines {
		if b.Len()+len(l.text)+1+reserve > limit {
			break
		}
		b.WriteString(l.text + "\n")
		if l.finding {
			shown++
		}
		if l.opens {
			open = true
		}
		if l.closes {
			open = false
		}
	}
	if open {
		b.WriteString(closeDetails + "\n\n")
	}
	b.WriteString(notice(findings-shown) + "\n")
	return b.String()
}

func notice(n int) string {
	return fmt.Sprintf("%d more findings are in the artifact quality-report.", n)
}

func summaryLines(r Report) []line {
	var out []line
	add := func(texts ...string) {
		for _, t := range texts {
			out = append(out, line{text: t})
		}
	}
	add("## Quality report", "",
		"Report only: a new finding does not fail this check.", "",
		fmt.Sprintf("Base %s, head %s.", code(short(r.Base)), code(short(r.Head))), "",
		"Census: "+r.Census.Line()+".", "")
	rows := ordered(r.Rows)
	var notes []string
	// At most censusNames paths of each kind are named, so a census with thousands of paths with
	// no class, as a tree with no .gitattributes has, still leaves room for the table.
	for _, p := range r.Census.Unclassified[:min(len(r.Census.Unclassified), censusNames)] {
		notes = append(notes, "- The path "+code(p)+" has no quality-class.")
	}
	if more := len(r.Census.Unclassified) - censusNames; more > 0 {
		notes = append(notes, fmt.Sprintf("- %d more paths have no quality-class; `quality census` lists them all.", more))
	}
	for _, value := range slices.Sorted(maps.Keys(r.Census.Unknown)) {
		all := r.Census.Unknown[value]
		var paths []string
		for _, p := range all[:min(len(all), censusNames)] {
			paths = append(paths, code(p))
		}
		line := "- The quality-class " + code(value) + ", which no class of the table is, is on " + strings.Join(paths, ", ")
		if more := len(all) - censusNames; more > 0 {
			line += fmt.Sprintf(" and %d more", more)
		}
		notes = append(notes, line+".")
	}
	for _, n := range r.Notes {
		notes = append(notes, "- "+text(n))
	}
	for _, row := range ordered(r.Rows) {
		if row.Status != run.StatusPartial {
			continue
		}
		// At most censusNames are named, as for the census, so the table keeps its room.
		var paths []string
		for _, p := range row.Unread[:min(len(row.Unread), censusNames)] {
			paths = append(paths, code(p))
		}
		line := "- " + text(row.Tool) + " is PARTIAL, not clean: it did not read " + strings.Join(paths, ", ")
		if more := len(row.Unread) - censusNames; more > 0 {
			line += fmt.Sprintf(" and %d more", more)
		}
		notes = append(notes, line+".")
	}
	for _, p := range r.ChangedPins {
		notes = append(notes, "- The change edits the tool pin "+code(p)+": the counts do not include its effect.")
	}
	for _, p := range r.ChangedConfigs {
		if p == ".gitattributes" {
			// Each side's classes come from its own commit, so this edit's effect is in the counts.
			notes = append(notes, "- The change edits the census, "+code(p)+": each side reads its own commit's classes, so a changed file the edit moves out of a tool's class shows that file's base findings as Fixed.")
			continue
		}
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
		add(tableRow(row))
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
