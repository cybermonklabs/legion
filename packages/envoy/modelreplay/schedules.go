package modelreplay

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const scheduleSuffix = "Test"

// ScheduleOptions selects the schedules of the Quint file Main: the named runs whose names end in
// Test, those of the modules that Main's main module imports included, and start as the regular
// expression Prefix says. An empty Prefix selects them all.
type ScheduleOptions struct {
	Main   string
	Prefix string
	Seed   string
}

// Schedules runs each schedule that opts selects once, with `quint test`, and returns its trace
// under the schedule's name. It finds the schedules in the model, so a new one needs no other
// mention. It fails t where a schedule fails or leaves no trace, and where the model declares a
// run that is neither a schedule nor a part of one, such as a schedule whose name lost its Test.
func (q QuintRunner) Schedules(t testing.TB, opts ScheduleOptions) []Trace {
	t.Helper()
	if !filepath.IsLocal(opts.Main) || opts.Seed == "" {
		t.Fatalf("model replay unavailable: invalid Quint schedule options: %+v", opts)
	}
	return q.traces(t, opts)
}

func (opts ScheduleOptions) main() string { return opts.Main }

func (opts ScheduleOptions) inputs() string {
	return fmt.Sprintf("schedules %s\nprefix %s\nseed %s\n", opts.Main, opts.Prefix, opts.Seed)
}

var scheduleFile = regexp.MustCompile(`^` + tracePrefix + `\d+_(.+)` + regexp.QuoteMeta(traceSuffix) + `$`)

func (opts ScheduleOptions) load(t testing.TB, dir string) []Trace {
	t.Helper()
	traces := loadTraces(t, opts.Main, dir, ReadScheduleITF)
	for i, trace := range traces {
		name := scheduleFile.FindStringSubmatch(trace.Name)
		if name == nil {
			t.Fatalf("model replay unavailable: the trace file %s names no schedule", trace.Name)
		}
		traces[i].Name = name[1]
	}
	return traces
}

func (opts ScheduleOptions) export(t testing.TB, q QuintRunner, dir string) []Trace {
	t.Helper()
	report := filepath.Join(dir, "report.json")
	out, err := q.command(t, "test", opts.Main, "--match=^(?:"+opts.Prefix+").*"+scheduleSuffix+"$", "--out="+report,
		"--out-itf="+filepath.Join(dir, tracePrefix+"{seq}_{test}"+traceSuffix), "--seed="+opts.Seed, "--backend=rust", "--verbosity=1")
	data, readErr := os.ReadFile(report)
	var ran scheduleReport
	if readErr == nil {
		readErr = json.Unmarshal(data, &ran)
	}
	if err != nil || readErr != nil {
		t.Fatalf("model replay unavailable: quint test %s: %v\n%s%s", opts.Main, errors.Join(err, readErr), out, ran.failure())
	}
	traces := opts.load(t, dir)
	if err := ran.check(traces); err != nil {
		t.Fatalf("model replay unavailable: quint test %s: %v", opts.Main, err)
	}
	if err := os.Remove(report); err != nil {
		t.Fatalf("model replay unavailable: %v", err)
	}
	return traces
}

type scheduleReport struct {
	Passed, Failed, Ignored []string
	Errors                  []struct{ Explanation string }
	Modules                 []struct {
		Declarations []struct {
			Name, Qualifier string
			Expr            json.RawMessage
		}
	}
}

func (r scheduleReport) failure() string {
	var text strings.Builder
	for _, e := range r.Errors {
		fmt.Fprintln(&text, e.Explanation)
	}
	for _, name := range r.Failed {
		fmt.Fprintf(&text, "%s fails; `quint test --match='^%s$'` says where\n", name, name)
	}
	return text.String()
}

func (r scheduleReport) check(traces []Trace) error {
	traced := map[string]bool{}
	for _, trace := range traces {
		traced[trace.Name] = true
	}
	var faults []error
	for _, name := range slices.Concat(r.Failed, r.Ignored) {
		faults = append(faults, fmt.Errorf("%s did not pass", name))
	}
	for _, name := range r.Passed {
		if !traced[name] {
			faults = append(faults, fmt.Errorf("%s left no trace", name))
		}
	}
	runs, used := map[string]bool{}, map[string]bool{}
	for _, module := range r.Modules {
		for _, d := range module.Declarations {
			if d.Qualifier != "run" {
				continue
			}
			runs[d.Name] = true
			var body any
			if err := json.Unmarshal(d.Expr, &body); err != nil {
				return fmt.Errorf("the body of %s: %w", d.Name, err)
			}
			namesIn(body, used)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(runs)) {
		if !strings.HasSuffix(name, scheduleSuffix) && !used[name] {
			faults = append(faults, fmt.Errorf("the run %s is no part of a schedule, and its name does not end in %s", name, scheduleSuffix))
		}
	}
	return errors.Join(faults...)
}

func namesIn(expr any, names map[string]bool) {
	switch e := expr.(type) {
	case map[string]any:
		for _, key := range []string{"name", "opcode"} {
			if name, ok := e[key].(string); ok {
				names[name] = true
			}
		}
		for _, child := range e {
			namesIn(child, names)
		}
	case []any:
		for _, child := range e {
			namesIn(child, names)
		}
	}
}
