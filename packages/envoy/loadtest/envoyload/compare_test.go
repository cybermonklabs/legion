package envoyload

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/sjawhar/envoy/internal/bus"
)

// servedSeriesFiles are the served-series files each program of the head commits, by the program
// whose series they list: every # TYPE line its /metrics answers.
var servedSeriesFiles = []struct{ program, path string }{
	{cmdListener, "../../cmd/listener/testdata/served-series.txt"},
	{cmdProbe, "../../cmd/envoy-probe/testdata/served-series.txt"},
	{cmdNatstail, "../../cmd/natstail/testdata/served-series.txt"},
	{cmdMCP, "../../cmd/mcp/testdata/served-series.txt"},
	{cmdDispatch, "../../cmd/dispatch/testdata/redeliver-webhooks-served-series.txt"},
}

// compareTypeLines is each metric a file's # TYPE lines declare, with its type.
func compareTypeLines(t *testing.T, path string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	types := map[string]string{}
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) == 4 && fields[0] == "#" && fields[1] == "TYPE" {
			types[fields[2]] = fields[3]
		}
	}
	if len(types) == 0 {
		t.Fatalf("%s declares no metric", path)
	}
	return types
}

// catalogueSeries is one row of docs/architecture.md's "Delivery and traffic series" table: its
// type and the programs that serve it.
type catalogueSeries struct {
	typ      string
	programs []string
}

// catalogueProgram is the program a cell of the table's Program column names. envoy-infra's
// topology and buckets commands serve the API bank too, but no run of the harness starts them, so
// their cells name no program the comparison reads.
var catalogueProgram = map[string]string{
	"listener":                             cmdListener,
	"Dispatch":                             cmdDispatch,
	"Dispatch's `redeliver-webhooks` mode": cmdDispatch,
	"envoy-mcp":                            cmdMCP,
	"natstail":                             cmdNatstail,
	"probe":                                cmdProbe,
	"`envoy-infra topology`":               "",
	"`envoy-infra buckets`":                "",
}

// deliveryAndTrafficCatalogue reads the table of docs/architecture.md's "Delivery and traffic
// series": each series it lists, with its type and programs.
func deliveryAndTrafficCatalogue(t *testing.T) map[string]catalogueSeries {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "architecture.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(data), "\n## Delivery and traffic series\n")
	if !ok {
		t.Fatal(`docs/architecture.md has no section "Delivery and traffic series"`)
	}
	section, _, _ = strings.Cut(section, "\n### ")
	out := map[string]catalogueSeries{}
	for line := range strings.Lines(section) {
		if !strings.HasPrefix(line, "| `envoy_") {
			continue
		}
		cells := strings.Split(line, " | ")
		if len(cells) < 4 {
			t.Fatalf("a row of the catalogue has %d cells: %s", len(cells), line)
		}
		name := strings.Trim(strings.TrimPrefix(cells[0], "| "), "`")
		var programs []string
		for _, cell := range strings.Split(cells[1], ", ") {
			program, known := catalogueProgram[cell]
			if !known {
				t.Fatalf("the catalogue's row of %s names the program %q", name, cell)
			}
			if program != "" && !slices.Contains(programs, program) {
				programs = append(programs, program)
			}
		}
		out[name] = catalogueSeries{typ: cells[2], programs: programs}
	}
	if len(out) == 0 {
		t.Fatal("the catalogue lists no series")
	}
	return out
}

// lifecycleCounts are the three counts of the statement envoy-lifecycle-traffic-counters, which
// the comparison takes though the baseline serves them.
var lifecycleCounts = []string{"envoy_sends_unresponsive_total", "envoy_fanout_unresponsive_skipped_total", "envoy_sessions_reaped_total"}

// inventoryRowsOf is every inventory row of program's series.
func inventoryRowsOf(program, series string) []ComparatorRow {
	var out []ComparatorRow
	for _, r := range SeriesInventory() {
		if r.Series == series && slices.Contains(r.Programs, program) {
			out = append(out, r)
		}
	}
	return out
}

// Every series a program of the head serves that is of the two changes has a comparator row with
// its source outside the program and its class: each series of the committed Delivery and traffic
// catalogue for each program the catalogue names, each series the head's served-series files list
// that the baseline listener of 9c715778 does not serve, and the three lifecycle counts; and each
// sample of the head listener's committed /metrics capture of such a series, by its labels. A
// series the head serves from main has an exemption with its reason instead, and no exemption hides
// a series of the catalogue. Only the restart reasons have no outside count.
func TestEverySeriesTheHeadServesHasAComparatorRow(t *testing.T) {
	t.Parallel()
	if err := ValidateComparatorRows(SeriesInventory()); err != nil {
		t.Fatalf("the inventory is refused: %v", err)
	}
	catalogue := deliveryAndTrafficCatalogue(t)
	baseline := compareTypeLines(t, "testdata/captured/9c715778/listener.prom")
	compared := func(program, series string) bool {
		_, inCatalogue := catalogue[series]
		_, servedAtBaseline := baseline[series]
		return inCatalogue || slices.Contains(lifecycleCounts, series) || !(program == cmdListener && servedAtBaseline)
	}
	requireRow := func(program, series, typ, why string) {
		t.Helper()
		rows := inventoryRowsOf(program, series)
		if len(rows) == 0 {
			t.Errorf("%s of %s (%s) has no comparator row", series, program, why)
			return
		}
		for _, r := range rows {
			if r.Type != typ {
				t.Errorf("the row of %s of %s has the type %s, not %s (%s)", series, program, r.Type, typ, why)
			}
			if r.Source == "" || !knownClass(r.Class) {
				t.Errorf("the row of %s of %s names no source or no class", series, program)
			}
		}
	}
	for name, row := range catalogue {
		if _, exempt := ServedSeriesExemptions[name]; exempt {
			t.Errorf("%s is a series of the catalogue and is exempt", name)
		}
		for _, program := range row.programs {
			requireRow(program, name, row.typ, "the catalogue lists it")
		}
	}
	served := map[string]map[string]string{}
	for _, f := range servedSeriesFiles {
		served[f.program] = compareTypeLines(t, f.path)
		for name, typ := range served[f.program] {
			if reason, exempt := ServedSeriesExemptions[name]; exempt {
				if reason == "" || slices.Contains(lifecycleCounts, name) {
					t.Errorf("the exemption of %s names no reason, or exempts a lifecycle count", name)
				}
				continue
			}
			if compared(f.program, name) {
				requireRow(f.program, name, typ, "the head serves it and the baseline does not")
			}
		}
	}
	for _, name := range lifecycleCounts {
		requireRow(cmdListener, name, "counter", "a lifecycle count")
	}
	if len(inventoryRowsOf(cmdListener, "envoy_role_kept_sweep_passes_total")) == 0 && ServedSeriesExemptions["envoy_role_kept_sweep_passes_total"] == "" {
		t.Error("envoy_role_kept_sweep_passes_total, which the head serves from main, has neither a row nor an exemption with its reason")
	}
	// Dispatch's server mode has no committed served-series file (cmd/dispatch's is its
	// redeliver-webhooks mode's), so its one exempt series is not read back from a capture.
	dispatchServerExemptions := []string{"envoy_dispatch_nats_stream_missing"}
	for name := range ServedSeriesExemptions {
		if _, ok := served[cmdListener][name]; !ok && !slices.Contains(dispatchServerExemptions, name) {
			t.Errorf("the exempt %s is no series the head listener serves", name)
		}
	}
	for _, r := range SeriesInventory() {
		for _, program := range r.Programs {
			_, listed := catalogue[r.Series]
			if _, ok := served[program][r.Series]; !ok && !(listed && slices.Contains(catalogue[r.Series].programs, program)) {
				t.Errorf("the row of %s of %s is of a series that program neither serves nor the catalogue lists", r.Series, program)
			}
		}
		if r.Class == ClassNoOutsideCount && r.Series != restartSeries {
			t.Errorf("the row of %s has no outside count", r.Series)
		}
	}

	data, err := os.ReadFile("testdata/captured/evaluator-head.metrics")
	if err != nil {
		t.Fatal(err)
	}
	exp, err := parseExposition(data)
	if err != nil {
		t.Fatal(err)
	}
	samples := 0
	for _, s := range exp.samples {
		family := histogramFamily(s.name, "histogram")
		if _, typed := exp.types[s.name]; typed {
			family = s.name
		}
		if _, exempt := ServedSeriesExemptions[family]; exempt || !compared(cmdListener, family) {
			continue
		}
		samples++
		r, ok := LookupComparatorRow(cmdListener, s.name, s.labels, "")
		switch {
		case !ok:
			t.Errorf("the captured sample %s has no comparator row", seriesName(s.name, s.labels))
		case exp.types[family] != r.Type:
			t.Errorf("the captured sample %s is of a %s, its row of a %s", seriesName(s.name, s.labels), exp.types[family], r.Type)
		}
	}
	if samples == 0 {
		t.Fatal("the head listener's capture holds no sample of a compared series")
	}
}

func TestCompareSeriesUsesBaselineFamiliesWithoutHidingComparedSeries(t *testing.T) {
	t.Parallel()
	received := ServedSample{Program: cmdListener, InstanceID: "machine-0-a", Series: "envoy_messages_received_total", Type: "counter",
		Labels: map[string]string{"source": "agent", "topic_prefix": "notifications.agent"}, Value: 10}
	lifecycle := ServedSample{Program: cmdListener, InstanceID: "machine-0-a", Series: "envoy_sends_unresponsive_total", Type: "counter", Value: 11}
	for _, tc := range []struct {
		name     string
		sample   ServedSample
		baseline map[string][]string
		harness  []HarnessValue
		verdict  RowVerdict
		refused  bool
	}{
		{name: "head-only listener uses the captured baseline family", sample: received},
		{name: "another program's baseline does not displace the listener capture", sample: received,
			baseline: map[string][]string{cmdDispatch: {}}},
		{name: "head-only Dispatch uses its own captured baseline", sample: ServedSample{Program: cmdDispatch, InstanceID: "dispatch-a",
			Series: "envoy_dispatch_question_blocks_cache_entries", Type: "gauge", Value: 10}},
		{name: "baseline histogram parts use their family", sample: ServedSample{Program: cmdListener, InstanceID: "machine-0-a",
			Series: "envoy_delivery_duration_seconds_bucket", Type: "histogram", Labels: map[string]string{"delivery_status": "delivered", "le": "1"}, Value: 10}},
		{name: "the source-proved GitHub-only listener family is the baseline's", sample: ServedSample{Program: cmdListener, InstanceID: "machine-0-a",
			Series: "envoy_ci_legacy_records_held", Type: "gauge", Value: 10}},
		{name: "a supplied baseline without the GitHub-only family keeps it refused", sample: ServedSample{Program: cmdListener, InstanceID: "machine-0-a",
			Series: "envoy_ci_legacy_records_held", Type: "gauge", Value: 10}, baseline: map[string][]string{cmdListener: {"envoy_active_sessions"}}, refused: true},
		{name: "the GitHub-only declaration is the listener's alone", sample: ServedSample{Program: cmdDispatch, InstanceID: "dispatch-a",
			Series: "envoy_ci_legacy_records_held", Type: "gauge", Value: 10}, refused: true},
		{name: "an unprovenanced family beside the declared one is refused", sample: ServedSample{Program: cmdListener, InstanceID: "machine-0-a",
			Series: "envoy_ci_legacy_records_held_total", Type: "counter", Value: 10}, refused: true},
		{name: "supplied baseline is authoritative", sample: received,
			baseline: map[string][]string{cmdListener: {"envoy_active_sessions"}}, refused: true},
		{name: "supplied empty baseline is authoritative", sample: received,
			baseline: map[string][]string{cmdListener: {}}, refused: true},
		{name: "supplied baseline can exclude a family absent from the capture",
			sample:   ServedSample{Program: cmdListener, InstanceID: "machine-0-a", Series: "envoy_baseline_only_total", Type: "counter", Value: 10},
			baseline: map[string][]string{cmdListener: {"envoy_baseline_only_total"}}},
		{name: "listener baseline does not exempt a Dispatch series",
			sample: ServedSample{Program: cmdDispatch, InstanceID: "dispatch-a", Series: received.Series, Type: "counter", Labels: received.Labels, Value: 10}, refused: true},
		{name: "unknown served family remains an error",
			sample: ServedSample{Program: cmdListener, InstanceID: "machine-0-a", Series: "envoy_uninventoried_total", Type: "counter", Value: 10}, refused: true},
		{name: "inventory wins over the captured baseline", sample: lifecycle,
			harness: []HarnessValue{{Program: cmdListener, Series: lifecycle.Series, Value: f64(10)}}, verdict: RowFail},
		{name: "inventory wins over the supplied baseline", sample: lifecycle,
			baseline: map[string][]string{cmdListener: {lifecycle.Series}},
			harness:  []HarnessValue{{Program: cmdListener, Series: lifecycle.Series, Value: f64(10)}}, verdict: RowFail},
		{name: "baseline membership cannot replace missing harness evidence", sample: lifecycle, verdict: RowIncomplete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rows, err := CompareSeries([]ServedSample{tc.sample}, tc.baseline, tc.harness)
			if tc.refused {
				if err == nil || !strings.Contains(err.Error(), seriesName(tc.sample.Series, tc.sample.Labels)) || !strings.Contains(err.Error(), "has no comparator row") {
					t.Fatalf("the unknown sample reads %v, want its missing-row error", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.verdict == "" {
				if len(rows) != 0 {
					t.Fatalf("a baseline-only family has comparison rows: %+v", rows)
				}
				return
			}
			if len(rows) != 1 || rows[0].Verdict != tc.verdict {
				t.Fatalf("the compared sample reads %+v, want one %s row", rows, tc.verdict)
			}
			if rows[0].Source == "" || rows[0].Class != ClassOrdinaryCounter || rows[0].ProgramValue == nil || *rows[0].ProgramValue != 11 {
				t.Fatalf("the comparison lost its source, class or measured value: %+v", rows[0])
			}
		})
	}
}

func f64(v float64) *float64 { return new(v) }

// Each class holds a row to its bound: at the bound it passes and beyond it fails, a missing value
// or read is incomplete, and each class an H10A, H10B or H10C file owns reads incomplete, naming
// that file, until the file registers its rule.
func TestTheComparatorJudgesEachClassOfItsTolerance(t *testing.T) {
	t.Parallel()
	observed := time.Date(2026, 12, 12, 7, 0, 0, 0, time.UTC)
	read := func(after time.Duration, value float64) *ScriptedMaximumRead {
		return &ScriptedMaximumRead{Value: f64(value), ObservedAt: observed, ReadAt: observed.Add(after), ProfileStartAt: observed.Add(time.Minute)}
	}
	sample := func(id string, v *float64) ListenerSample { return ListenerSample{InstanceID: id, Value: v} }
	rows := []struct {
		name string
		ev   SeriesEvidence
		want RowVerdict
	}{
		{"counter at 1% over", SeriesEvidence{Class: ClassOrdinaryCounter, Program: f64(1010), Harness: f64(1000)}, RowPass},
		{"counter beyond 1% over", SeriesEvidence{Class: ClassOrdinaryCounter, Program: f64(1011), Harness: f64(1000)}, RowFail},
		{"counter at 1% under", SeriesEvidence{Class: ClassOrdinaryCounter, Program: f64(990), Harness: f64(1000)}, RowPass},
		{"counter beyond 1% under", SeriesEvidence{Class: ClassOrdinaryCounter, Program: f64(989), Harness: f64(1000)}, RowFail},
		{"counter zero against zero", SeriesEvidence{Class: ClassOrdinaryCounter, Program: f64(0), Harness: f64(0)}, RowPass},
		{"counter one against zero", SeriesEvidence{Class: ClassOrdinaryCounter, Program: f64(1), Harness: f64(0)}, RowFail},
		{"counter with no served sample", SeriesEvidence{Class: ClassOrdinaryCounter, Harness: f64(0)}, RowIncomplete},
		{"counter with no harness value", SeriesEvidence{Class: ClassOrdinaryCounter, Program: f64(0)}, RowIncomplete},
		{"receipt end at the lower bound less 1%", SeriesEvidence{Class: ClassReceiptEndBound, Program: f64(99), Lower: f64(100), Upper: f64(200)}, RowPass},
		{"receipt end below the lower bound less 1%", SeriesEvidence{Class: ClassReceiptEndBound, Program: f64(98.9), Lower: f64(100), Upper: f64(200)}, RowFail},
		{"receipt end at the upper bound and 1%", SeriesEvidence{Class: ClassReceiptEndBound, Program: f64(202), Lower: f64(100), Upper: f64(200)}, RowPass},
		{"receipt end above the upper bound and 1%", SeriesEvidence{Class: ClassReceiptEndBound, Program: f64(202.1), Lower: f64(100), Upper: f64(200)}, RowFail},
		{"receipt end with no upper bound", SeriesEvidence{Class: ClassReceiptEndBound, Program: f64(150), Lower: f64(100)}, RowIncomplete},
		{"open gauge inside its range", SeriesEvidence{Class: ClassOpenGaugeBound, Program: f64(0), Lower: f64(0), Upper: f64(3)}, RowPass},
		{"open gauge above its range", SeriesEvidence{Class: ClassOpenGaugeBound, Program: f64(4), Lower: f64(0), Upper: f64(3)}, RowFail},
		{"open gauge above an empty range", SeriesEvidence{Class: ClassOpenGaugeBound, Program: f64(1), Lower: f64(0), Upper: f64(0)}, RowFail},
		{"time gauge 2 s late", SeriesEvidence{Class: ClassTimeGauge, Program: f64(1_797_000_002), Harness: f64(1_797_000_000)}, RowPass},
		{"time gauge past 2 s late", SeriesEvidence{Class: ClassTimeGauge, Program: f64(1_797_000_002.5), Harness: f64(1_797_000_000)}, RowFail},
		{"time gauge 2 s early", SeriesEvidence{Class: ClassTimeGauge, Program: f64(1_796_999_998), Harness: f64(1_797_000_000)}, RowPass},
		{"count gauge at 1%", SeriesEvidence{Class: ClassCountGauge, Program: f64(505), Harness: f64(500)}, RowPass},
		{"count gauge beyond 1%", SeriesEvidence{Class: ClassCountGauge, Program: f64(506), Harness: f64(500)}, RowFail},
		{"ack floor at the consumer-info floor", SeriesEvidence{Class: ClassAckFloorPosition, Program: f64(42), Harness: f64(42)}, RowPass},
		{"ack floor one above", SeriesEvidence{Class: ClassAckFloorPosition, Program: f64(43), Harness: f64(42)}, RowFail},
		{"ack floor one below", SeriesEvidence{Class: ClassAckFloorPosition, Program: f64(41), Harness: f64(42)}, RowFail},
		{"maximum read 30 s after its observation", SeriesEvidence{Class: ClassScriptedMaximum, Harness: f64(7), Maximum: read(30*time.Second, 7)}, RowPass},
		{"maximum read past 30 s after its observation", SeriesEvidence{Class: ClassScriptedMaximum, Harness: f64(7), Maximum: read(30*time.Second+time.Millisecond, 7)}, RowFail},
		{"maximum read off the scripted maximum", SeriesEvidence{Class: ClassScriptedMaximum, Harness: f64(7), Maximum: read(5*time.Second, 6)}, RowFail},
		{"maximum read after the profile started", SeriesEvidence{Class: ClassScriptedMaximum, Harness: f64(7),
			Maximum: &ScriptedMaximumRead{Value: f64(7), ObservedAt: observed, ReadAt: observed.Add(10 * time.Second), ProfileStartAt: observed.Add(5 * time.Second)}}, RowFail},
		{"maximum read past a shorter window", SeriesEvidence{Class: ClassScriptedMaximum, Harness: f64(7),
			Maximum: &ScriptedMaximumRead{Value: f64(7), ObservedAt: observed, ReadAt: observed.Add(25 * time.Second), ProfileStartAt: observed.Add(time.Minute), Window: 20 * time.Second}}, RowFail},
		{"maximum with no read after its observation", SeriesEvidence{Class: ClassScriptedMaximum, Program: f64(7), Harness: f64(7)}, RowIncomplete},
		{"histogram count at 1%", SeriesEvidence{Class: ClassHistogramCountSum, Program: f64(101), Harness: f64(100)}, RowPass},
		{"histogram sum beyond 1%", SeriesEvidence{Class: ClassHistogramCountSum, Program: f64(1012), Harness: f64(1000)}, RowFail},
		{"bucket one observation over", SeriesEvidence{Class: ClassHistogramBucket, Program: f64(51), Harness: f64(50)}, RowPass},
		{"bucket two observations over", SeriesEvidence{Class: ClassHistogramBucket, Program: f64(52), Harness: f64(50)}, RowFail},
		{"bucket one observation under", SeriesEvidence{Class: ClassHistogramBucket, Program: f64(49), Harness: f64(50)}, RowPass},
		{"committed total, the largest listener sample", SeriesEvidence{Class: ClassCommittedMaximum, Harness: f64(10),
			Listeners: []ListenerSample{sample("m0a", f64(10)), sample("m1a", f64(4)), sample("m2a", nil)}}, RowPass},
		{"committed total, a listener beyond 1%", SeriesEvidence{Class: ClassCommittedMaximum, Harness: f64(10),
			Listeners: []ListenerSample{sample("m0a", f64(10.2)), sample("m1a", f64(10))}}, RowFail},
		{"committed total, no listener sample", SeriesEvidence{Class: ClassCommittedMaximum, Harness: f64(10),
			Listeners: []ListenerSample{sample("m0a", nil)}}, RowIncomplete},
		{"a restart reason with no outside count", SeriesEvidence{Class: ClassNoOutsideCount, Program: f64(3)}, RowNoOutsideCount},
	}
	for class, owner := range classOwners {
		rows = append(rows, struct {
			name string
			ev   SeriesEvidence
			want RowVerdict
		}{fmt.Sprintf("%s, judged by %s", class, owner), SeriesEvidence{Class: class, Program: f64(1), Harness: f64(1)}, RowIncomplete})
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := JudgeSeries(row.ev)
			if got.Verdict != row.want {
				t.Fatalf("reads %s (%s), want %s", got.Verdict, got.Reason, row.want)
			}
			if owner, owned := classOwners[row.ev.Class]; owned && !strings.Contains(got.Reason, owner) {
				t.Errorf("the reason %q does not name %s", got.Reason, owner)
			}
			if want := classTolerance(row.ev.Class); got.Tolerance.Kind != want.Kind || deref64(got.Tolerance.Value) != deref64(want.Value) {
				t.Errorf("held to %s %v, not its class's %s %v", got.Tolerance.Kind, deref64(got.Tolerance.Value), want.Kind, deref64(want.Value))
			}
		})
	}
	if got := JudgeSeries(SeriesEvidence{Class: ClassCommittedMaximum, Harness: f64(10), Listeners: []ListenerSample{sample("m0a", f64(10)), sample("m1a", f64(4))}}); got.ProgramValue == nil || *got.ProgramValue != 10 {
		t.Errorf("a committed total's program value is %v, want the largest sample 10, never the sum", got.ProgramValue)
	}
	if got := JudgeSeries(SeriesEvidence{Class: ClassScriptedMaximum, Program: f64(1), Harness: f64(7), Maximum: read(time.Second, 7)}); got.ProgramValue == nil || *got.ProgramValue != 7 {
		t.Errorf("a scripted maximum compares %v, want its read 7, never the final scrape", got.ProgramValue)
	}
}

// restartCreated is a CREATED advisory of consumer on the notification stream.
func restartCreated(consumer string) AdvisoryObservation {
	return AdvisoryObservation{Event: AdvisoryCreated, Subject: consumerAdvisoryRoot + ".CREATED." + bus.Stream + "." + consumer,
		ConsumerAdvisory: ConsumerAdvisory{Stream: bus.Stream, Consumer: consumer, Action: AdvisoryCreated}}
}

func restartDeleted(consumer string) AdvisoryObservation {
	a := restartCreated(consumer)
	a.Event, a.Action = AdvisoryDeleted, AdvisoryDeleted
	return a
}

// restartRows compares the restart counter's samples of two listeners against ev.
func restartRows(t *testing.T, ev RestartEvidence, m0, m1 map[string]float64) map[string]SeriesRow {
	t.Helper()
	values, err := ConsumerRestartValues(ev)
	if err != nil {
		t.Fatal(err)
	}
	var served []ServedSample
	for instance, byReason := range map[string]map[string]float64{"m0a": m0, "m1a": m1} {
		for reason, v := range byReason {
			served = append(served, ServedSample{Program: cmdListener, InstanceID: instance, Series: restartSeries, Type: "counter",
				Labels: map[string]string{restartReasonLabel: reason}, Value: v, Baseline: f64(0)})
		}
	}
	rows, err := CompareSeries(served, nil, values)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if err := comparisonSchemaError(t, "#/$defs/series_row", r); err != nil {
			t.Errorf("the row %s violates comparison-v1: %v", r.name(), err)
		}
	}
	out := map[string]SeriesRow{}
	for _, r := range rows {
		key := "reason=" + r.Labels[restartReasonLabel]
		if len(r.Labels) == 0 {
			key = "sum"
		}
		if r.Window != nil {
			key = "window=" + *r.Window
		}
		out[key] = r
	}
	return out
}

// The restarts summed over every reason compare with each session consumer's creations after its
// first from the consumer advisories, within 1%; lost and repair compare alone only in a window the
// harness alone made, by the restarts its maker made there; every reason's value over the whole run
// is listed with no outside count and its reason; a window another event contaminates, or a sum
// whose tap is incomplete, is incomplete; and a window of redeliver is refused.
func TestConsumerRestartsUseSumAndIsolatedReasons(t *testing.T) {
	t.Parallel()
	advisories := []AdvisoryObservation{
		restartCreated("s-a"), restartDeleted("s-a"), restartCreated("s-a"),
		restartCreated("s-b"), restartCreated("s-b"), restartCreated("s-b"),
		restartCreated("s-c"),
		restartCreated("listener-machine-0"), restartCreated("listener-machine-0"),
		restartCreated(bus.CensusDurable), restartCreated(bus.CensusDurable),
	}
	lost := RestartWindow{Reason: "lost", Made: 1, ServedFrom: f64(0), ServedTo: f64(1)}
	repair := RestartWindow{Reason: "repair", Made: 1, ServedFrom: f64(0), ServedTo: f64(1)}
	base := func() RestartEvidence {
		return RestartEvidence{Advisories: advisories, Served: map[string]float64{"redeliver": 1, "lost": 1, "repair": 1, "other": 0},
			Baseline: map[string]float64{}, Windows: []RestartWindow{lost, repair}}
	}
	t.Run("the sum, each isolated window and the reasons with no outside count", func(t *testing.T) {
		t.Parallel()
		rows := restartRows(t, base(), map[string]float64{"redeliver": 1, "lost": 0, "repair": 1, "other": 0}, map[string]float64{"redeliver": 0, "lost": 1, "repair": 0, "other": 0})
		if r := rows["sum"]; r.Verdict != RowPass || *r.HarnessValue != 3 || *r.ProgramValue != 3 || r.Class != ClassOrdinaryCounter {
			t.Errorf("the sum reads %s, %v against %v (%s)", r.Verdict, deref64(r.ProgramValue), deref64(r.HarnessValue), deref(r.Reason))
		}
		for _, w := range []string{"window=lost", "window=repair"} {
			if r := rows[w]; r.Verdict != RowPass || *r.HarnessValue != 1 || *r.ProgramValue != 1 {
				t.Errorf("%s reads %s (%s)", w, r.Verdict, deref(r.Reason))
			}
		}
		for _, reason := range []string{"reason=redeliver", "reason=lost", "reason=repair", "reason=other"} {
			r := rows[reason]
			if r.Class != ClassNoOutsideCount || r.Verdict != RowNoOutsideCount || deref(r.Reason) == "" || r.ProgramValue == nil {
				t.Errorf("%s over the run is %s %s with value %v and reason %q, want no outside count with its measured value and reason", reason, r.Class, r.Verdict, r.ProgramValue, deref(r.Reason))
			}
		}
	})
	t.Run("a build that counts no redeliver restart fails the sum", func(t *testing.T) {
		t.Parallel()
		ev := base()
		ev.Served["redeliver"] = 0
		rows := restartRows(t, ev, map[string]float64{"redeliver": 0, "lost": 1, "repair": 1, "other": 0}, nil)
		if r := rows["sum"]; r.Verdict != RowFail {
			t.Errorf("the sum reads %s (%s)", r.Verdict, deref(r.Reason))
		}
	})
	t.Run("a build that counts a redeliver restart as lost fails the lost window", func(t *testing.T) {
		t.Parallel()
		ev := base()
		ev.Windows[0].ServedTo = f64(2)
		rows := restartRows(t, ev, map[string]float64{"redeliver": 0, "lost": 2, "repair": 1, "other": 0}, nil)
		if r := rows["window=lost"]; r.Verdict != RowFail {
			t.Errorf("the lost window reads %s (%s)", r.Verdict, deref(r.Reason))
		}
		if r := rows["sum"]; r.Verdict != RowPass {
			t.Errorf("the sum reads %s (%s); a redeliver counted as lost moves no sum", r.Verdict, deref(r.Reason))
		}
	})
	t.Run("a contaminated window and an incomplete tap are incomplete", func(t *testing.T) {
		t.Parallel()
		ev := base()
		ev.Windows[0].Contaminants = []string{"kill_nats_server at 4m"}
		ev.TapErr = errors.New("the reply tap's subscription dropped 3 messages")
		rows := restartRows(t, ev, map[string]float64{"redeliver": 1, "lost": 1, "repair": 1, "other": 0}, nil)
		if r := rows["window=lost"]; r.Verdict != RowIncomplete || !strings.Contains(deref(r.Reason), "kill_nats_server") {
			t.Errorf("the contaminated lost window reads %s (%s)", r.Verdict, deref(r.Reason))
		}
		// The sum's reason names the tap's incompleteness and what the tap said of it.
		if r := rows["sum"]; r.Verdict != RowIncomplete || !strings.Contains(deref(r.Reason), "tap is incomplete") || !strings.Contains(deref(r.Reason), ev.TapErr.Error()) {
			t.Errorf("the sum with an incomplete tap reads %s (%s)", r.Verdict, deref(r.Reason))
		}
	})
	t.Run("a fresh-named session consumer's creation names no session", func(t *testing.T) {
		t.Parallel()
		ev := base()
		ev.Advisories = append(slices.Clone(advisories), restartCreated("session~ABCDEF"))
		rows := restartRows(t, ev, map[string]float64{"redeliver": 1, "lost": 1, "repair": 1, "other": 0}, nil)
		if r := rows["sum"]; r.Verdict != RowIncomplete {
			t.Errorf("the sum reads %s (%s)", r.Verdict, deref(r.Reason))
		}
	})
	for _, reason := range []string{"redeliver", "other"} {
		ev := base()
		ev.Windows = append(ev.Windows, RestartWindow{Reason: reason, Made: 1, ServedFrom: f64(0), ServedTo: f64(1)})
		if _, err := ConsumerRestartValues(ev); err == nil {
			t.Errorf("a window of %s, which no maker alone makes, is taken", reason)
		}
	}
}

func deref64(v *float64) any {
	if v == nil {
		return nil
	}
	return *v
}

// comparisonSchemas are comparison-v1.schema.json compiled at each fragment a test asked for.
var comparisonSchemas sync.Map

// comparisonSchemaAt is comparison-v1.schema.json compiled at fragment, with the two schemas it
// refers to, compiled once for each fragment.
func comparisonSchemaAt(t *testing.T, fragment string) *jsonschema.Schema {
	t.Helper()
	if schema, ok := comparisonSchemas.Load(fragment); ok {
		return schema.(*jsonschema.Schema)
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	for _, s := range []struct{ file, id string }{
		{"testdata/comparison-v1.schema.json", "urn:envoyload:comparison-v1"},
		{"testdata/api-catalogue-v1.schema.json", "urn:envoyload:api-catalogue-v1"},
		{"testdata/api-proof-v1.schema.json", "urn:envoyload:api-proof-v1"},
	} {
		data, err := os.ReadFile(s.file)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if err := compiler.AddResource(s.id, doc); err != nil {
			t.Fatal(err)
		}
	}
	schema, err := compiler.Compile("urn:envoyload:comparison-v1" + fragment)
	if err != nil {
		t.Fatal(err)
	}
	comparisonSchemas.Store(fragment, schema)
	return schema
}

// comparisonSchemaError is the schema's refusal of v at fragment, nil where it takes it.
func comparisonSchemaError(t *testing.T, fragment string, v any) error {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return comparisonSchemaAt(t, fragment).Validate(value)
}

// The one owned exemption: only the consumer restart reasons may have no outside count, each with
// its reason. The inventory refuses a row of the census backlog or of the stored messages with no
// outside count, and a restart reason's with no reason; the comparison record's reader refuses such
// a row as the schema does; and the restart reason's row with its reason is taken by both.
func TestOnlyRestartReasonsMayHaveNoOutsideCount(t *testing.T) {
	t.Parallel()
	exempt := func(series, reason string) ComparatorRow {
		return ComparatorRow{Programs: []string{cmdListener}, Series: series, Type: "gauge", Class: ClassNoOutsideCount, Fleet: FleetMaximum,
			Source: "none", Reason: reason}
	}
	for _, row := range []ComparatorRow{
		exempt("envoy_stream_census_pending", "the backlog has no outside count"),
		exempt("envoy_stream_messages_stored_total", "the stored messages have no outside count"),
		exempt(restartSeries, ""),
	} {
		err := ValidateComparatorRows(append(SeriesInventory(), row))
		if !errors.Is(err, ErrOutsideCountExemption) {
			t.Errorf("the inventory takes a row of %s with no outside count and the reason %q: %v", row.Series, row.Reason, err)
		}
	}
	if err := ValidateComparatorRows(SeriesInventory()); err != nil {
		t.Fatalf("the inventory with its restart reasons is refused: %v", err)
	}

	recordRow := func(series string, labels map[string]string, reason *string) SeriesRow {
		return SeriesRow{Program: cmdListener, Series: series, Labels: labels, Type: "counter", Class: ClassNoOutsideCount, Source: "the relay's reason",
			ProgramValue: f64(3), Exercised: true, Tolerance: classTolerance(ClassNoOutsideCount), Verdict: RowNoOutsideCount, Reason: reason, BlockedBy: []string{}}
	}
	rows := []struct {
		name  string
		row   SeriesRow
		taken bool
	}{
		{"the census backlog", recordRow("envoy_stream_census_pending", map[string]string{}, new("no outside count")), false},
		{"the stored messages", recordRow("envoy_stream_messages_stored_total", map[string]string{"family": "agent"}, new("no outside count")), false},
		{"a restart reason with no reason", recordRow(restartSeries, map[string]string{restartReasonLabel: "redeliver"}, nil), false},
		{"a restart reason with its reason", recordRow(restartSeries, map[string]string{restartReasonLabel: "redeliver"}, new(restartNoOutsideCount)), true},
	}
	for _, row := range rows {
		rec := NewComparisonRecord([]string{"h-v-events"}, []string{"core", "counters"}, false)
		rec.Series = append(rec.Series, row.row)
		ext, err := rec.Extension()
		if err != nil {
			t.Fatal(err)
		}
		_, readErr := ParseComparison(ext)
		schemaErr := comparisonSchemaError(t, "", ext)
		if row.taken && (readErr != nil || schemaErr != nil) {
			t.Errorf("%s is refused: reader %v, schema %v", row.name, readErr, schemaErr)
		}
		if !row.taken && (!errors.Is(readErr, ErrOutsideCountExemption) || schemaErr == nil) {
			t.Errorf("%s with no outside count is taken: reader %v, schema %v", row.name, readErr, schemaErr)
		}
	}
}

// The census backlog compares the largest backlog a listener serves with the census durable's
// pending and acknowledgement-pending messages from the harness's own consumer-info read, within
// 1%: a listener's served backlog is never summed, a scrape that served none is no zero, and a read
// of another consumer, or none, leaves the row incomplete.
func TestTheCensusBacklogMatchesConsumerInfo(t *testing.T) {
	t.Parallel()
	sentAt := time.Date(2026, 12, 12, 7, 10, 30, 0, time.UTC)
	info := func(consumer string, pending, ackPending int) []byte {
		return fmt.Appendf(nil, `{"stream_name":%q,"name":%q,"config":{"durable_name":%q,"ack_policy":"explicit","max_ack_pending":256},
			"created":"2026-12-12T07:10:15.299626148Z","delivered":{"consumer_seq":300,"stream_seq":300},
			"ack_floor":{"consumer_seq":200,"stream_seq":200},"num_ack_pending":%d,"num_redelivered":0,"num_waiting":3,"num_pending":%d}`,
			bus.Stream, consumer, consumer, ackPending, pending)
	}
	backlog := func(listeners map[string]float64, consumer string, pending, ackPending int) SeriesRow {
		t.Helper()
		parsed, err := ParseConsumerInfo(info(consumer, pending, ackPending), sentAt, sentAt.Add(3*time.Millisecond))
		if err != nil {
			t.Fatal(err)
		}
		var served []ServedSample
		for instance, v := range listeners {
			served = append(served, ServedSample{Program: cmdListener, InstanceID: instance, Series: "envoy_stream_census_pending", Type: "gauge", Value: v})
		}
		rows, err := CompareSeries(served, nil, []HarnessValue{CensusBacklogValue(&parsed)})
		if err != nil || len(rows) != 1 {
			t.Fatalf("%d rows: %v", len(rows), err)
		}
		return rows[0]
	}
	rows := []struct {
		name      string
		listeners map[string]float64
		consumer  string
		pending   int
		ack       int
		want      RowVerdict
		program   float64
	}{
		{"pending and acknowledgement pending", map[string]float64{"m0a": 300, "c0a": 120}, bus.CensusDurable, 290, 10, RowPass, 300},
		{"at 1%", map[string]float64{"m0a": 303}, bus.CensusDurable, 300, 0, RowPass, 303},
		{"beyond 1%", map[string]float64{"m0a": 304}, bus.CensusDurable, 300, 0, RowFail, 304},
		{"the sum of the listeners is no backlog", map[string]float64{"m0a": 150, "m2a": 150}, bus.CensusDurable, 300, 0, RowFail, 150},
		{"the backlog takes the acknowledgement-pending messages with the pending", map[string]float64{"m0a": 300}, bus.CensusDurable, 290, 10, RowPass, 300},
		{"a read of another consumer", map[string]float64{"m0a": 300}, "listener-machine-0", 300, 0, RowIncomplete, 300},
	}
	for _, row := range rows {
		got := backlog(row.listeners, row.consumer, row.pending, row.ack)
		if got.Verdict != row.want || got.ProgramValue == nil || *got.ProgramValue != row.program {
			t.Errorf("%s: reads %s with program value %v (%s), want %s with %v", row.name, got.Verdict, deref64(got.ProgramValue), deref(got.Reason), row.want, row.program)
		}
	}
	none, err := CompareSeries(nil, nil, []HarnessValue{CensusBacklogValue(&ConsumerInfoRead{Consumer: bus.CensusDurable, NumPending: 5})})
	if err != nil || len(none) != 1 || none[0].Verdict != RowNotServed || none[0].ProgramValue != nil {
		t.Errorf("a backlog no listener served reads %+v (%v), want not_served with no program value", none, err)
	}
	unread, err := CompareSeries([]ServedSample{{Program: cmdListener, InstanceID: "m0a", Series: "envoy_stream_census_pending", Type: "gauge", Value: 0}}, nil,
		[]HarnessValue{CensusBacklogValue(nil)})
	if err != nil || len(unread) != 1 || unread[0].Verdict != RowIncomplete {
		t.Errorf("a backlog with no consumer-info read reads %+v (%v), want incomplete", unread, err)
	}
	if _, err := ParseConsumerInfo([]byte(`{"type":"io.nats.jetstream.api.v1.consumer_info_response","error":{"code":404,"err_code":10014,"description":"consumer not found"}}`), sentAt, sentAt); err == nil {
		t.Error("an error answer reads as a consumer's info")
	}
}

// The scripted set stores at least one message in each family of bus at the head, other included:
// each message's subject is of its family, the stream this build makes captures every subject but
// the other family's, which the subject the harness adds to the stream captures; and a scripted
// set's stored messages that leave a family out are refused, naming it.
func TestTheScriptedSetStoresAMessageInEveryFamily(t *testing.T) {
	t.Parallel()
	families := map[string]bool{}
	for _, m := range ScriptedSet {
		if got := bus.SubjectFamily(m.Subject); got != m.Family {
			t.Errorf("the scripted subject %s is of the family %s, not %s", m.Subject, got, m.Family)
		}
		families[m.Family] = true
		otherSubject := subjectMatches(ScriptedOtherStreamSubject, m.Subject)
		switch {
		case m.Family == "other" && (bus.StreamCaptures(m.Subject) || !otherSubject):
			t.Errorf("the other family's subject %s is captured by the stream or not by %s", m.Subject, ScriptedOtherStreamSubject)
		case m.Family != "other" && (!bus.StreamCaptures(m.Subject) || otherSubject):
			t.Errorf("the scripted subject %s of %s is not one the stream stores", m.Subject, m.Family)
		}
		if m.Producer == "" {
			t.Errorf("the scripted subject %s names no producer", m.Subject)
		}
	}
	for _, family := range bus.SubjectFamilies() {
		if !families[family] {
			t.Errorf("the scripted set stores no message in the family %s", family)
		}
	}
	var stored []StoredMessage
	for i, m := range ScriptedSet {
		stored = append(stored, StoredMessage{StreamSeq: uint64(i + 1), Subject: m.Subject})
	}
	if err := ScriptedFamilyCoverage(stored); err != nil {
		t.Errorf("the scripted set's stored messages are refused: %v", err)
	}
	withoutOther := slices.DeleteFunc(slices.Clone(stored), func(m StoredMessage) bool { return bus.SubjectFamily(m.Subject) == "other" })
	if err := ScriptedFamilyCoverage(withoutOther); err == nil || !strings.Contains(err.Error(), "other") {
		t.Errorf("stored messages with no message of the other family read %v", err)
	}
}

// recordFieldsT0 is the start of the minute windows of the record-field tests.
var recordFieldsT0 = time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)

// roleSendTestLine is a role-send line of instance m0a at offset, as ParseRoleSendLog reads one.
func roleSendTestLine(offset int64, path, class, caller string) RoleSendLine {
	return RoleSendLine{Time: recordFieldsT0.Add(time.Duration(offset) * time.Millisecond), MachineID: "machine-0", Instance: "m0a", Path: path, CallerClass: class, Caller: caller, Offset: offset}
}

// cardinalitySamples are the samples of one phase: n series of a metric labelled by session, and the
// fixed delivery outcomes.
func cardinalitySamples(sessionLabelled int) []ServedSample {
	var out []ServedSample
	for _, outcome := range []string{"sent", "received", "done"} {
		out = append(out, ServedSample{Program: cmdListener, InstanceID: "m0a", Series: "envoy_session_delivery_outcomes_total", Type: "counter",
			Labels: map[string]string{"outcome": outcome}, Value: 1})
	}
	for i := range sessionLabelled {
		out = append(out, ServedSample{Program: cmdListener, InstanceID: "m0a", Series: "envoy_relay_replies_total", Type: "counter",
			Labels: map[string]string{"word": "received", "session": fmt.Sprint(i)}, Value: 1})
	}
	return out
}

// recordWithFields is a comparison record with a minute window, a role-send log and the series
// counts at two cardinalities.
func recordWithFields(t *testing.T) ExtensionObject {
	t.Helper()
	rec := NewComparisonRecord([]string{"h-v-events"}, []string{"core", "counters"}, false)
	rec.Minutes = []MinuteReading{
		NewMinuteReading("stored", recordFieldsT0, recordFieldsT0.Add(time.Minute), map[string]string{"family": "agent"}, f64(120), f64(120)),
		NewMinuteReading("again", recordFieldsT0, recordFieldsT0.Add(time.Minute), nil, f64(4), nil),
	}
	log := RoleSendLogRecord(
		[]RoleSend{{At: recordFieldsT0, Instance: "m0a", Path: "publish", CallerClass: "shared_token", Caller: "cap-role-sender"}},
		[]RoleSendLine{roleSendTestLine(10, "publish", "shared_token", "cap-role-sender"), roleSendTestLine(20, "publish", "session", "stray")}, true)
	rec.RoleSends = &log
	card := CardinalityRecord(CardinalityRun{Phase: "one-times", LiveSessions: f64(400)}, cardinalitySamples(2),
		CardinalityRun{Phase: "ten-times", LiveSessions: f64(4000)}, cardinalitySamples(20))
	rec.Cardinality = &card
	ext, err := rec.Extension()
	if err != nil {
		t.Fatal(err)
	}
	return ext
}

// changedRecord is a deep copy of ext with change made to its JSON form.
func changedRecord(t *testing.T, ext ExtensionObject, change func(m map[string]any)) map[string]any {
	t.Helper()
	data, err := json.Marshal(ext)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	change(m)
	return m
}

// The comparison record holds the per-minute readings, the role-send log comparison and the series
// counts at two session cardinalities, each null where a run makes no such comparison: a record
// with each validates against comparison-v1 and reads back whole; a record that leaves one out, or
// gives one of its fields another type, does not validate.
func TestTheComparisonRecordHoldsTheMinuteRoleSendAndCardinalityFields(t *testing.T) {
	t.Parallel()
	ext := recordWithFields(t)
	if err := comparisonSchemaError(t, "", ext); err != nil {
		t.Fatalf("the record with its fields violates comparison-v1: %v", err)
	}
	empty, err := NewComparisonRecord([]string{"h-v-events"}, []string{"core", "counters"}, false).Extension()
	if err != nil {
		t.Fatal(err)
	}
	if err := comparisonSchemaError(t, "", empty); err != nil {
		t.Fatalf("a record with no such comparison violates comparison-v1: %v", err)
	}
	for _, field := range []string{"minutes", "role_sends", "cardinality"} {
		if v, ok := empty[field]; !ok || v != nil {
			t.Errorf("a record with no such comparison writes %s as %v, not null", field, v)
		}
	}
	rec, err := ParseComparison(ext)
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Minutes) != 2 || rec.RoleSends == nil || len(rec.RoleSends.Sends) != 1 || rec.RoleSends.Sends[0].Line == nil ||
		len(rec.RoleSends.UnmatchedLines) != 1 || rec.Cardinality == nil || len(rec.Cardinality.Metrics) != 2 {
		t.Errorf("the record reads back as %+v", rec)
	}
	for _, row := range []struct {
		name   string
		change func(m map[string]any)
	}{
		{"no minutes", func(m map[string]any) { delete(m, "minutes") }},
		{"no role-send log", func(m map[string]any) { delete(m, "role_sends") }},
		{"no cardinality", func(m map[string]any) { delete(m, "cardinality") }},
		{"a minute's served value as a string", func(m map[string]any) {
			m["minutes"].([]any)[0].(map[string]any)["program_value"] = "120"
		}},
		{"a minute window of no reading", func(m map[string]any) { m["minutes"].([]any)[0].(map[string]any)["reading"] = "copied" }},
		{"a minute window with no end", func(m map[string]any) { delete(m["minutes"].([]any)[0].(map[string]any), "to") }},
		{"a send's line as a string", func(m map[string]any) {
			m["role_sends"].(map[string]any)["sends"].([]any)[0].(map[string]any)["line"] = "listener role send caller"
		}},
		{"a line with no caller class", func(m map[string]any) {
			delete(m["role_sends"].(map[string]any)["unmatched_lines"].([]any)[0].(map[string]any), "caller_class")
		}},
		{"a role-send log with no completeness", func(m map[string]any) { delete(m["role_sends"].(map[string]any), "log_complete") }},
		{"a fractional series count", func(m map[string]any) {
			m["cardinality"].(map[string]any)["metrics"].([]any)[0].(map[string]any)["high_series"] = 1.5
		}},
		{"a run of no session count", func(m map[string]any) {
			delete(m["cardinality"].(map[string]any)["high"].(map[string]any), "live_sessions")
		}},
	} {
		if err := comparisonSchemaError(t, "", changedRecord(t, ext, row.change)); err == nil {
			t.Errorf("a record with %s validates", row.name)
		}
	}
}

// The presence backlog is exactly 0 while the harness's stream read shows no deleted message;
// otherwise it is at most the owed messages at or above the stream's first sequence, since up to
// 256 wait for each cycle's reads. A missing stream read is incomplete.
func TestThePresenceBacklogIsZeroWithoutDeletesAndBoundedByTheOwedMessages(t *testing.T) {
	t.Parallel()
	owed := []uint64{3, 8, 9, 10, 10, 12}
	at := recordFieldsT0
	rows := []struct {
		name   string
		read   *PresenceStreamRead
		served float64
		want   RowVerdict
	}{
		{"no deleted message, none waiting", &PresenceStreamRead{At: at, FirstSeq: 5, NumDeleted: 0}, 0, RowPass},
		{"no deleted message, one served waiting", &PresenceStreamRead{At: at, FirstSeq: 5, NumDeleted: 0}, 1, RowFail},
		{"deleted messages, every owed message above the first waiting", &PresenceStreamRead{At: at, FirstSeq: 5, NumDeleted: 2}, 5, RowPass},
		{"deleted messages, more waiting than are owed above the first", &PresenceStreamRead{At: at, FirstSeq: 5, NumDeleted: 2}, 6, RowFail},
		{"deleted messages, none waiting", &PresenceStreamRead{At: at, FirstSeq: 5, NumDeleted: 2}, 0, RowPass},
		{"deleted messages, the owed below the first not waiting", &PresenceStreamRead{At: at, FirstSeq: 10, NumDeleted: 2}, 4, RowFail},
		{"no stream read", nil, 0, RowIncomplete},
	}
	for _, row := range rows {
		got, err := CompareSeries([]ServedSample{
			{Program: cmdListener, InstanceID: "m0a", Series: "envoy_session_delivery_presence_backlog", Type: "gauge", Value: row.served},
		}, nil, []HarnessValue{PresenceBacklogValue(row.read, owed)})
		if err != nil || len(got) != 1 {
			t.Fatalf("%s: %d rows (%v)", row.name, len(got), err)
		}
		r := got[0]
		if r.Class != ClassPresenceBacklogBound || r.Verdict != row.want {
			t.Errorf("%s: reads %s %s (%s), want %s", row.name, r.Class, r.Verdict, deref(r.Reason), row.want)
		}
		if row.read != nil {
			if v, reason := r.rejudge(); v != row.want {
				t.Errorf("%s: the judge reads the row again as %s (%s)", row.name, v, reason)
			}
			if err := comparisonSchemaError(t, "#/$defs/series_row", r); err != nil {
				t.Errorf("%s: the row violates comparison-v1: %v", row.name, err)
			}
		}
	}
}

// withoutOther is values with other left out, sorted.
func withoutOther(values []string) []string {
	return slices.Sorted(slices.Values(slices.DeleteFunc(slices.Clone(values), func(v string) bool { return v == "other" })))
}

// The cardinality rule declares each label's values as the pinned catalogue, docs/architecture.md
// and the code do: each JetStream API series' labels with exactly the catalogue's values; each
// other metric of the Delivery and traffic series with exactly the labels its row names, each label
// the row or the table of "Labels kept whole" keeps whole kept whole, each list the row writes out
// the same values, and the delivery statuses of the table above it; and every series a program's
// served-series file lists, the table's or not, with a declaration.
func TestTheCardinalityRuleTakesTheDocsAndCatalogueDeclarations(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", "internal", "bus", "testdata", "jetstream-api-catalogue.json"))
	if err != nil {
		t.Fatal(err)
	}
	var catalogue struct {
		Series map[string]struct {
			Labels      []string            `json:"labels"`
			LabelValues map[string][]string `json:"label_values"`
		} `json:"series"`
	}
	if err := json.Unmarshal(data, &catalogue); err != nil {
		t.Fatal(err)
	}
	for series, entry := range catalogue.Series {
		decls, ok := declaredLabels[series]
		if !ok || len(decls) != len(entry.Labels) {
			t.Errorf("%s declares %v, the catalogue the labels %v", series, slices.Sorted(maps.Keys(decls)), entry.Labels)
			continue
		}
		for _, label := range entry.Labels {
			if got, want := slices.Sorted(slices.Values(decls[label].values)), slices.Sorted(slices.Values(entry.LabelValues[label])); !slices.Equal(got, want) {
				t.Errorf("%s's %s declares %d values, the catalogue %d: %v against %v", series, label, len(got), len(want), got, want)
			}
		}
	}

	docs, err := os.ReadFile(filepath.Join("..", "..", "docs", "architecture.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, statuses, _ := strings.Cut(string(docs), "\n| `delivery_status` | Outcome it counts |\n| --- | --- |\n")
	statuses, _, _ = strings.Cut(statuses, "\n\n")
	var statusValues []string
	for line := range strings.Lines(statuses) {
		statusValues = append(statusValues, backtickedTokens(line)[0])
	}
	if got := withoutOther(declaredLabels["envoy_listener_durable_outcomes_total"]["delivery_status"].values); !slices.Equal(got, withoutOther(statusValues)) {
		t.Errorf("delivery_status declares %v, docs/architecture.md lists %v", got, statusValues)
	}
	_, keptWhole, _ := strings.Cut(string(docs), "\n### Labels kept whole\n")
	_, keptWhole, _ = strings.Cut(keptWhole, "\n| Label | Its values | Expected count |\n| --- | --- | --- |\n")
	keptWhole, _, _ = strings.Cut(keptWhole, "\n\n")
	wholeLabels := map[string]bool{}
	for line := range strings.Lines(keptWhole) {
		wholeLabels[backtickedTokens(line)[0]] = true
	}
	if len(wholeLabels) == 0 {
		t.Fatal(`docs/architecture.md holds no table of "Labels kept whole"`)
	}
	_, section, _ := strings.Cut(string(docs), "\n## Delivery and traffic series\n")
	section, _, _ = strings.Cut(section, "\n### ")
	inTable := map[string]bool{}
	for line := range strings.Lines(section) {
		if !strings.HasPrefix(line, "| `envoy_") {
			continue
		}
		cells := strings.Split(line, " | ")
		metric, cell := strings.Trim(strings.TrimPrefix(cells[0], "| "), "`"), cells[3]
		inTable[metric] = true
		decls, ok := declaredLabels[metric]
		if !ok {
			t.Errorf("%s of docs/architecture.md declares no labels", metric)
			continue
		}
		named, whole, inline := map[string]bool{}, map[string]bool{}, map[string][]string{}
		if cell != "none" {
			for _, segment := range strings.Split(cell, "; ") {
				head, values, listed := strings.Cut(segment, ": ")
				labels := backtickedTokens(head)
				for _, label := range labels {
					named[label] = true
					if wholeLabels[label] || strings.Contains(segment, "kept whole") {
						whole[label] = true
					}
				}
				if listed && len(labels) == 1 && strings.Trim(backticked.ReplaceAllString(values, ""), ", and") == "" {
					inline[labels[0]] = backtickedTokens(values)
				}
			}
		}
		for label, values := range inline {
			if got := withoutOther(decls[label].values); !whole[label] && !slices.Equal(got, withoutOther(values)) {
				t.Errorf("%s's %s declares %v, docs/architecture.md lists %v", metric, label, got, values)
			}
		}
		for label := range named {
			decl, declared := decls[label]
			switch {
			case !declared:
				t.Errorf("%s's label %s, which docs/architecture.md names, is not declared", metric, label)
			case decl.keptWhole != whole[label]:
				t.Errorf("%s's label %s is kept whole: %v, docs/architecture.md says %v", metric, label, decl.keptWhole, whole[label])
			case !decl.keptWhole && len(decl.values) == 0:
				t.Errorf("%s's label %s declares no value", metric, label)
			}
		}
		for label := range decls {
			if !named[label] {
				t.Errorf("%s declares the label %s, which docs/architecture.md does not name", metric, label)
			}
		}
	}
	served := map[string]bool{}
	for _, f := range servedSeriesFiles {
		for name := range compareTypeLines(t, f.path) {
			served[name] = true
			if _, ok := declaredLabels[name]; !ok {
				t.Errorf("%s, which %s lists, has no label declaration", name, f.path)
			}
		}
	}
	answered := map[string]bool{}
	for _, exp := range headCaptureAnswers(t) {
		for name := range exp.types {
			answered[name] = true
		}
	}
	for name := range declaredLabels {
		if !served[name] && !inTable[name] && !answered[name] {
			t.Errorf("%s is declared, but no served-series file lists it, docs/architecture.md's table does not name it and no head capture answers it", name)
		}
	}
}

// backtickedTokens is each token written in backticks in text, in order.
func backtickedTokens(text string) []string {
	var out []string
	for _, m := range backticked.FindAllStringSubmatch(text, -1) {
		out = append(out, m[1])
	}
	return out
}

// capturedUnzipped reads one committed file under testdata/captured, gunzipped where its name ends
// in .gz.
func capturedUnzipped(t *testing.T, rel string) []byte {
	t.Helper()
	data := capturedBytes(t, rel)
	if !strings.HasSuffix(rel, ".gz") {
		return data
	}
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("%s: %v", rel, err)
	}
	out, err := io.ReadAll(gz)
	if err != nil {
		t.Fatalf("%s: %v", rel, err)
	}
	return out
}

// headCaptureAnswers is every /metrics answer the head captures under testdata/captured/head-*
// hold, by its path under testdata/captured.
func headCaptureAnswers(t *testing.T) map[string]exposition {
	t.Helper()
	root := filepath.Join("testdata", "captured")
	heads, err := filepath.Glob(filepath.Join(root, "head-*"))
	if err != nil || len(heads) == 0 {
		t.Fatalf("no head capture under %s (%v)", root, err)
	}
	answers := map[string]exposition{}
	for _, head := range heads {
		err := filepath.WalkDir(head, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !(strings.HasSuffix(path, ".prom") || strings.HasSuffix(path, ".prom.gz")) {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			exp, err := parseExposition(capturedUnzipped(t, filepath.ToSlash(rel)))
			if err != nil {
				return fmt.Errorf("%s: %w", rel, err)
			}
			answers[filepath.ToSlash(rel)] = exp
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(answers) == 0 {
		t.Fatalf("the head captures %v hold no /metrics answer", heads)
	}
	return answers
}

// Every sample of every /metrics answer the head captures hold has a declaration of its metric, and
// each label value of it passes the declaration: a value of its fixed or listed label's list, any
// value of a label kept whole, or a histogram bucket's bound.
func TestEveryLabelTheHeadCaptureServesIsDeclared(t *testing.T) {
	t.Parallel()
	for rel, exp := range headCaptureAnswers(t) {
		for _, s := range exp.samples {
			if !strings.HasPrefix(s.name, "envoy_") {
				continue
			}
			metric := s.name
			if _, typed := exp.types[metric]; !typed {
				for _, part := range []string{histogramBucketPart, "_count", "_sum"} {
					metric = strings.TrimSuffix(metric, part)
				}
			}
			decls, ok := declaredLabels[metric]
			if !ok {
				t.Errorf("%s serves %s, which has no label declaration", rel, s.name)
				continue
			}
			for label, value := range s.labels {
				decl, declared := decls[label]
				switch {
				case label == "le" && strings.HasSuffix(s.name, histogramBucketPart):
				case !declared:
					t.Errorf("%s serves %s with the label %s, which its declaration lacks", rel, s.name, label)
				case !decl.keptWhole && !slices.Contains(decl.values, value):
					t.Errorf("%s serves %s with %s=%q, outside the declared %v", rel, s.name, label, value, decl.values)
				}
			}
		}
	}
}
