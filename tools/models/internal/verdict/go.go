package verdict

import (
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
)

type goEvent struct{ Action, Package, Test, Output, OutputType string }

var (
	unclean   = regexp.MustCompile(`model replay unavailable:|start lean model |write to model:|read from model:|model could not parse case |fatal error:`)
	fuzzPanic = regexp.MustCompile(`(?m)^[ \t]*(?:testing\.go:[0-9]+: )?panic:`)
)

// Go reads completed frame and end pairs. Text printed by the test is not a frame.
func Go(out checker.Output, expected []string, importPath string, fuzz, keepEvents bool) (Verdict, []string) {
	var raw []string
	var events []goEvent
	malformed := false
	for line := range manifest.Lines(out.Text) {
		var fields map[string]json.RawMessage
		if json.Unmarshal([]byte(line), &fields) != nil {
			malformed = true
			continue
		}
		var event goEvent
		valid := true
		for key, field := range map[string]*string{"Action": &event.Action, "Package": &event.Package, "Test": &event.Test, "Output": &event.Output, "OutputType": &event.OutputType} {
			if value, ok := fields[key]; ok && (value[0] != '"' || json.Unmarshal(value, field) != nil) {
				valid = false
			}
		}
		if !valid || event.Action == "" {
			malformed = true
			continue
		}
		if keepEvents {
			raw = append(raw, line)
		}
		if event.Package == importPath {
			events = append(events, event)
		}
	}
	return goVerdict(out, expected, events, malformed, fuzz), raw
}

func ended(action string) bool { return action == "pass" || action == "fail" || action == "skip" }

func goVerdict(out checker.Output, expected []string, events []goEvent, malformed, fuzz bool) Verdict {
	if out.Incomplete() || malformed {
		return Unavailable(out, "Go did not complete a readable test run")
	}
	if len(expected) == 0 {
		return Unavailable(out, "the run pattern names no tests")
	}
	if len(events) == 0 || events[0].Action != "start" || !ended(events[len(events)-1].Action) || events[len(events)-1].Test != "" {
		return Unavailable(out, "Go did not report a complete package run (build or test process failed)")
	}
	ordered := slices.Clone(expected)
	slices.Sort(ordered)
	ordered = slices.Compact(ordered)
	var failed []string
	for _, name := range ordered {
		var first, last, action string
		var frames strings.Builder
		ends := 0
		for _, event := range events {
			if event.Test != name {
				continue
			}
			if first == "" {
				first = event.Action
			}
			last = event.Action
			if ended(event.Action) {
				ends++
				action = event.Action
			}
			if event.OutputType == "frame" && ends == 0 {
				frames.WriteString(event.Output)
			}
		}
		if first != "run" || ends != 1 || action == "skip" {
			return Unavailable(out, name+" skipped, did not run or did not complete")
		}
		frame := "--- " + strings.ToUpper(action) + ": " + name + " ("
		if last != action || !hasFrame(frames.String(), frame) {
			return Unavailable(out, name+" has no completed Go test frame")
		}
		if action == "fail" {
			failed = append(failed, name)
		}
	}
	packageEnd := events[len(events)-1].Action
	var trace strings.Builder
	switch {
	case len(failed) > 0 && packageEnd == "fail":
		var children = map[string]bool{}
		targetPanic := false
		for _, event := range events {
			trace.WriteString(event.Output)
			parent, _, child := strings.Cut(event.Test, "/")
			if child && event.Action == "fail" && slices.Contains(failed, parent) {
				children[event.Test] = true
			}
			if fuzz && slices.Contains(failed, event.Test) && fuzzPanic.MatchString(manifest.NormalizeLines(event.Output)) {
				targetPanic = true
			}
		}
		trace.WriteString(out.Stderr)
		text := trace.String()
		if unclean.MatchString(text) || (strings.Contains(text, "panic:") && !targetPanic) {
			return Verdict{Status: NoResult, Detail: "the comparison did not complete cleanly", Trace: text}
		}
		if len(children) != 0 {
			failed = slices.Sorted(maps.Keys(children))
		}
		return Verdict{Status: Fail, Detail: "Go tests failed: " + strings.Join(failed, ", "), Trace: text, Counterexample: true}
	case len(failed) == 0 && packageEnd == "pass":
		for _, event := range events {
			name, _, _ := strings.Cut(event.Test, "/")
			if slices.Contains(ordered, name) {
				trace.WriteString(event.Output)
			}
		}
		return Verdict{Status: Pass, Detail: "Go tests passed: " + strings.Join(ordered, ", "), Trace: trace.String()}
	default:
		return Unavailable(out, "package failed without a failure of a selected test")
	}
}

func hasFrame(text, prefix string) bool {
	for line := range manifest.Lines(text) {
		if strings.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
}
