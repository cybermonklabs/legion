// Package report renders a model run as verdict lines, Go test events, and a Markdown summary.
package report

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

const Pipeline = "pipeline schema 1"

type Row struct {
	Model, Property, Stage string
	Verdict                verdict.Verdict
	AwaitingTLC            bool
	Backend, Bounds, Seed  string
	Elapsed                *time.Duration
	Go                     *GoTime
	Fault, Family          string
	Shard, Shards          int
}

// GoTime splits a go test command's time: compiling and linking the test binary, then running it.
type GoTime struct{ Build, Run time.Duration }

func (r Row) Line() string {
	subject := r.Model
	if r.Property != "" {
		subject += " " + r.Property
	}
	if r.Fault != "" {
		subject += " fault " + r.Fault
	}
	if r.Family != "" {
		subject += fmt.Sprintf(" family %s shard %d/%d", r.Family, r.Shard, r.Shards)
	}
	completed := "no"
	if r.Verdict.Status == verdict.Pass || r.Verdict.Status == verdict.Fail || r.Verdict.Searched {
		completed = "yes"
	}
	timing := r.measurements()
	bounds, seed := r.Bounds, r.Seed
	if bounds == "" {
		bounds = "none"
	}
	if seed == "" {
		seed = "none"
	}
	return fmt.Sprintf("%s %s %s: %s [backend=%s; bounds=%s; seed=%s; completed=%s%s]", r.Verdict.Status, subject, r.Stage, r.Verdict.Detail, r.Backend, bounds, seed, completed, timing)
}

func (r Row) measurements() string {
	text := ""
	if explored := r.Verdict.Exploration.Label(); explored != "" {
		text = "; " + explored
	}
	if r.Elapsed != nil {
		text += fmt.Sprintf("; time=%.1fs", r.Elapsed.Seconds())
	}
	if r.Go != nil {
		text += fmt.Sprintf("; build=%.1fs; run=%.1fs", r.Go.Build.Seconds(), r.Go.Run.Seconds())
	}
	return text
}

// Span is when a stage or a check ran on the wall clock. A zero span was not measured.
type Span struct{ Start, End time.Time }

// Usage is what one check used beside its checker time: when it ran; the CPU time of the checker
// processes it started (user and system, each process with the children it waited for); the part
// of its time an exhaustive check spent transpiling its entry to TLA+; and for a go test its build
// and test run. A nil field was not measured.
type Usage struct {
	At             Span
	CPU, Transpile *time.Duration
	Go             *GoTime
}

// Timing is one check's checker time and what it used.
type Timing struct {
	Label   string
	Elapsed time.Duration
	Usage
}

// Stage is when one of a model's stages ran, from its start to its end.
type Stage struct {
	Name string
	At   Span
}

// WallTime measures the checks against their model's limit, without tool installation.
type WallTime struct {
	Elapsed      time.Duration
	Depth, Limit string
	OverLimit    bool
}

type Run struct {
	Models    []selection.Model
	Rows      []Row
	Timings   map[string][]Timing
	WallTimes map[string]WallTime
	// When each model's checks began, and when each of its stages ran: the summary gives each
	// stage's and each check's start and end from the model's beginning.
	Began       map[string]time.Time
	Stages      map[string][]Stage
	GoEvents    []string
	Interrupted bool
}

func (r Row) consoleTrace() string {
	if (r.Stage == "go-tests" || r.Stage == "fuzz") && r.Verdict.Status == verdict.Pass {
		return ""
	}
	return r.Verdict.Trace
}

func (r *Run) Record(stdout io.Writer, row Row) {
	fmt.Fprintln(stdout, row.Line())
	trace := row.consoleTrace()
	if trace != "" && (len(r.Rows) == 0 || r.Rows[len(r.Rows)-1].Model != row.Model || r.Rows[len(r.Rows)-1].consoleTrace() != trace) {
		fmt.Fprintln(stdout, strings.TrimRightFunc(trace, unicode.IsSpace))
	}
	r.Rows = append(r.Rows, row)
}

// Time records a check that ran a checker; a check with no elapsed time ran none.
func (r *Run) Time(model, stage, bounds string, elapsed *time.Duration, used Usage) {
	if elapsed == nil {
		return
	}
	if bounds != "" {
		stage += " (" + bounds + ")"
	}
	if r.Timings == nil {
		r.Timings = map[string][]Timing{}
	}
	r.Timings[model] = append(r.Timings[model], Timing{stage, *elapsed, used})
}

func decided(rows []Row, prop manifest.Property) bool {
	stages := prop.DecidingStages()
	return slices.ContainsFunc(rows, func(row Row) bool {
		return row.Fault == "" && (row.Verdict.Status == verdict.Fail ||
			(row.Verdict.Status == verdict.Pass && !row.AwaitingTLC && slices.Contains(stages, row.Stage)))
	})
}

func (r Run) ExitCode() int {
	status := 0
	for _, row := range r.Rows {
		switch row.Verdict.Status {
		case verdict.NoResult, verdict.Fail:
			return 1
		case verdict.NotRun:
			status = 3
		}
	}
	return status
}

type subject struct{ model, property string }

func (r Run) group() map[subject][]Row {
	grouped := map[subject][]Row{}
	for _, row := range r.Rows {
		key := subject{row.Model, row.Property}
		grouped[key] = append(grouped[key], row)
	}
	return grouped
}

type event struct {
	Package, Action string
	Test            string   `json:",omitempty"`
	OutputType      string   `json:",omitempty"`
	Output          string   `json:",omitempty"`
	Elapsed         *float64 `json:",omitempty"`
}

func (e event) output(text string, frame bool) event {
	e.Action, e.Output = "output", text
	if frame {
		e.OutputType = "frame"
	}
	return e
}

func (e event) end(action, seconds string) event {
	elapsed, _ := strconv.ParseFloat(seconds, 64)
	e.Action, e.Elapsed = action, &elapsed
	return e
}

func rowEvents(base event, row Row, yield func(event) bool) bool {
	return yield(base.output(row.Line()+"\n", false)) && (row.Verdict.Trace == "" || yield(base.output(row.Verdict.Trace, false)))
}

func (r Run) events(yield func(event) bool) {
	grouped := r.group()
	for _, model := range r.Models {
		pkg := event{Package: "models:" + model.ID, Action: "start"}
		modelRows := grouped[subject{model: model.ID}]
		if !yield(pkg) {
			return
		}
		var interrupted Row
		for _, row := range modelRows {
			if row.Stage == "selection" && row.Verdict.Status == verdict.NoResult && row.Verdict.Detail == "interrupted" {
				interrupted = row
				continue
			}
			if !rowEvents(pkg, row, yield) {
				return
			}
		}
		bad := slices.ContainsFunc(modelRows, func(row Row) bool { return row.Verdict.Status != verdict.Pass })
		var faults []Row
		for _, row := range r.Rows {
			if row.Model == model.ID && row.Fault != "" {
				faults = append(faults, row)
			}
		}
		var endings []event
		var started map[string]bool
		if len(faults) != 0 {
			started = make(map[string]bool)
		}
		for _, prop := range model.Properties {
			test := event{Package: pkg.Package, Test: prop.Name, Action: "run"}
			testRows := grouped[subject{model.ID, prop.Name}]
			if !model.Leg.Decides(prop) {
				for _, row := range testRows {
					bad = bad || row.Verdict.Status != verdict.Pass
					if row.Fault == "" && !rowEvents(pkg, row, yield) {
						return
					}
				}
				continue
			}
			if !yield(test) || !yield(test.output("=== RUN   "+prop.Name+"\n", true)) {
				return
			}
			if started != nil {
				started[prop.Name] = true
			}
			allPass, failed := true, false
			hasPass := false
			var elapsed time.Duration
			var calls []*time.Duration
			for _, row := range testRows {
				// Fault rows are printed later, but still count toward this property's end.
				if row.Fault == "" && !rowEvents(test, row, yield) {
					return
				}
				status := row.Verdict.Status
				if status != verdict.Deferred {
					allPass = allPass && status == verdict.Pass
					hasPass = hasPass || status == verdict.Pass
					failed = failed || status == verdict.Fail
				}
				// The rows of one checker call share its time, as the faults of one fault module call
				// do, so the property's end counts the call once rather than once per row.
				if row.Elapsed != nil && !slices.Contains(calls, row.Elapsed) {
					calls = append(calls, row.Elapsed)
					elapsed += *row.Elapsed
				}
			}
			bad = bad || !allPass
			action := "pass"
			if failed {
				action = "fail"
			} else if !allPass || !hasPass || !decided(testRows, prop) {
				continue
			}
			seconds := fmt.Sprintf("%.2f", elapsed.Seconds())
			frame := fmt.Sprintf("--- %s: %s (%ss)\n", strings.ToUpper(action), prop.Name, seconds)
			terminal := test.end(action, seconds)
			if len(faults) != 0 {
				endings = append(endings, test.output(frame, true), terminal)
			} else if !yield(test.output(frame, true)) || !yield(terminal) {
				return
			}
		}
		for _, row := range faults {
			base := event{Package: pkg.Package}
			if started[row.Property] {
				base.Test = row.Property
			}
			if !rowEvents(base, row, yield) {
				return
			}
		}
		for _, e := range endings {
			if !yield(e) {
				return
			}
		}
		if interrupted.Stage != "" && !rowEvents(pkg, interrupted, yield) {
			return
		}
		label, action := "ok  ", "pass"
		if bad {
			label, action = "FAIL", "fail"
		}
		elapsed, _, _ := r.total(model.ID)
		seconds := fmt.Sprintf("%.3f", elapsed.Seconds())
		if !yield(pkg.output(fmt.Sprintf("%s\t%s\t%ss\n", label, pkg.Package, seconds), bad)) || !yield(pkg.end(action, seconds)) {
			return
		}
	}
}

func (r Run) Write(path string) (err error) {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
	}()
	buf := bufio.NewWriter(file)
	encoder := json.NewEncoder(buf)
	encoder.SetEscapeHTML(false)
	for e := range r.events {
		if err := encoder.Encode(e); err != nil {
			return err
		}
	}
	for _, e := range r.GoEvents {
		if _, err := fmt.Fprintln(buf, e); err != nil {
			return err
		}
	}
	return buf.Flush()
}

func (r Run) total(model string) (elapsed, cpu time.Duration, measured bool) {
	for _, check := range r.Timings[model] {
		elapsed += check.Elapsed
		if check.CPU != nil {
			cpu, measured = cpu+*check.CPU, true
		}
	}
	return elapsed, cpu, measured
}

// usage gives a check's CPU, transpile and go test times, or nothing when none was measured.
func usage(check Timing) string {
	var parts []string
	if check.CPU != nil {
		parts = append(parts, fmt.Sprintf("cpu %.1fs", check.CPU.Seconds()))
	}
	if check.Transpile != nil {
		parts = append(parts, fmt.Sprintf("transpile %.1fs", check.Transpile.Seconds()))
	}
	if check.Go != nil {
		parts = append(parts, fmt.Sprintf("build %.1fs, run %.1fs", check.Go.Build.Seconds(), check.Go.Run.Seconds()))
	}
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, "; ") + ")"
}

// when gives a span from the model's beginning, or nothing when either was not measured.
func (r Run) when(model string, at Span) string {
	began, ok := r.Began[model]
	if !ok || at.Start.IsZero() {
		return ""
	}
	return fmt.Sprintf(", +%.1fs to +%.1fs (%.1fs wall)", at.Start.Sub(began).Seconds(), at.End.Sub(began).Seconds(), at.End.Sub(at.Start).Seconds())
}

func (r Run) Summary() string {
	var out strings.Builder
	out.WriteString("## Formal models\n\n")
	props := map[subject]string{}
	for _, model := range r.Models {
		checks, wall := r.Timings[model.ID], r.WallTimes[model.ID]
		if len(checks) > 0 || wall.Limit != "" {
			elapsed, cpu, measured := r.total(model.ID)
			fmt.Fprintf(&out, "- `%s`: %.1fs total checker time", model.ID, elapsed.Seconds())
			if measured {
				fmt.Fprintf(&out, ", %.1fs checker CPU", cpu.Seconds())
			}
			if wall.Limit != "" {
				fmt.Fprintf(&out, " (%.1fs wall time, %s limit %s", wall.Elapsed.Seconds(), wall.Depth, wall.Limit)
				if wall.OverLimit {
					fmt.Fprintf(&out, ", over the %s limit", wall.Depth)
				}
				out.WriteByte(')')
			}
			out.WriteString(".\n")
			for _, stage := range r.Stages[model.ID] {
				fmt.Fprintf(&out, "  - stage %s%s\n", stage.Name, r.when(model.ID, stage.At))
			}
			for _, check := range checks {
				fmt.Fprintf(&out, "  - %s: %.1fs%s%s\n", check.Label, check.Elapsed.Seconds(), usage(check), r.when(model.ID, check.At))
			}
		}
		for _, prop := range model.Properties {
			name := "`" + prop.Name + "`"
			if prop.Kind == "witness" {
				name = "witness " + name
			}
			props[subject{model.ID, prop.Name}] = name
		}
	}
	allPass := true
	for _, row := range r.Rows {
		if row.Verdict.Unit == "" && (row.Verdict.Status == verdict.Deferred || row.Verdict.Status == verdict.Pass && row.Family == "") {
			continue
		}
		allPass = allPass && (row.Verdict.Status == verdict.Pass || row.Verdict.Status == verdict.Deferred)
		name := "`" + row.Model + "`"
		if row.Property != "" {
			name += " / " + props[subject{row.Model, row.Property}]
		}
		if row.Fault != "" {
			name += " / fault `" + row.Fault + "`"
		}
		if row.Family != "" {
			name += fmt.Sprintf(" / family `%s` shard %d/%d", row.Family, row.Shard, row.Shards)
		}
		fmt.Fprintf(&out, "- %s (%s): **%s** — %s%s\n", name, row.Stage, row.Verdict.Status, row.Verdict.Detail, row.measurements())
	}
	grouped := r.group()
	for _, model := range r.Models {
		for _, prop := range model.Properties {
			key := subject{model.ID, prop.Name}
			if model.Leg.Decides(prop) && !decided(grouped[key], prop) {
				allPass = false
				fmt.Fprintf(&out, "- `%s` / %s: not decided by this run.\n", model.ID, props[key])
			}
		}
	}
	if r.Interrupted {
		out.WriteString("Run interrupted.\n")
	} else if len(r.Models) == 0 {
		out.WriteString("No models selected.\n")
	} else if allPass {
		out.WriteString("All selected checks passed.\n")
	}
	return out.String()
}

func (r Run) WriteSummary(stdout io.Writer, path string) error {
	summary := r.Summary()
	if _, err := io.WriteString(stdout, summary); err != nil {
		return err
	}
	if path == "" {
		return nil
	}
	return os.WriteFile(path, []byte(summary), 0o666)
}
