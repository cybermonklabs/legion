package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func writeCgroupReportSummary(t *testing.T, dir, step string, sum summary) {
	t.Helper()
	sum.Config.Step = step
	b, err := json.Marshal(sum)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "summary.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func cgroupReportStep(t *testing.T, name string, sum summary, series ...[]string) stepData {
	t.Helper()
	var lines []string
	for _, s := range series {
		lines = append(lines, s...)
	}
	dir, samples := cgStepDir(t, lines)
	writeCgroupReportSummary(t, dir, name, sum)
	if err := runCgroupMerge([]string{dir, samples}); err != nil {
		t.Fatal(err)
	}
	st, err := readStep(dir)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func cgroupReportSection(t *testing.T, md, title string) (string, [][]string) {
	t.Helper()
	_, body, ok := strings.Cut(md, "\n## "+title+"\n")
	if !ok {
		t.Fatalf("no %q table", title)
	}
	body, _, _ = strings.Cut(body, "\n## ")
	var rows [][]string
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		if strings.Trim(cells[0], "-:") == "" {
			continue
		}
		if len(rows) != 0 && len(cells) != len(rows[0]) {
			t.Fatalf("%q row %q has %d cells for %d columns", title, cells[0], len(cells), len(rows[0]))
		}
		rows = append(rows, cells)
	}
	if len(rows) == 0 {
		t.Fatalf("%q has no table header", title)
	}
	return body, rows
}

func cgroupReportRow(t *testing.T, rows [][]string, step string) (string, map[string]string) {
	t.Helper()
	for _, cells := range rows[1:] {
		if cells[0] != step && !strings.HasPrefix(cells[0], step+" (") {
			continue
		}
		values := make(map[string]string, len(rows[0])-1)
		for i, name := range rows[0][1:] {
			values[name] = cells[i+1]
		}
		return cells[0], values
	}
	t.Fatalf("no row for %q", step)
	return "", nil
}

func TestCgroupResourcesUseMeasuredRoles(t *testing.T) {
	late := defaultSeries("runner", 1)
	late.from = curveCGStart.Add(4 * time.Second)
	sum := summary{Resources: &resourcesSummary{}, Events: eventsSummary{Committed: 100}, Requests: requestsSummary{Sent: 1100}}
	good := cgroupReportStep(t, "c-1x", sum,
		defaultSeries("dispatch", 2).lines(nil, nil), defaultSeries("postgres", 1.5).lines(nil, nil), defaultSeries("listener", 0.25).lines(nil, nil), defaultSeries("dispatch-listener", 0.5).lines(nil, nil),
		defaultSeries("nats-0", 0.1).lines(nil, nil), defaultSeries("nats-1", 0.2).lines(nil, nil), defaultSeries("nats-2", 0.3).lines(nil, nil), late.lines(nil, nil))
	gap := func(at time.Time) bool {
		return at.After(curveCGStart.Add(100*time.Second)) && at.Before(curveCGStart.Add(200*time.Second))
	}
	failed := cgroupReportStep(t, "c-gap", sum, defaultSeries("dispatch", 2).lines(gap, nil), defaultSeries("postgres", 1.5).lines(nil, nil))
	sum.Events.CommitsError = "the fixture's event commits could not be read"
	unread := cgroupReportStep(t, "c-unread", sum, defaultSeries("dispatch", 2).lines(nil, nil))

	md := renderTables([]stepData{good, failed, unread})
	body, rows := cgroupReportSection(t, md, "Resources")
	label, got := cgroupReportRow(t, rows, "c-1x")
	const dispatch = "Dispatch cores mean / peak 5 s"
	const perOp = "Dispatch CPU-s per operation"
	const workingSet = "Dispatch working set max MiB"
	for _, cell := range []struct {
		heading, format string
		want            []float64
	}{
		{dispatch, "%f / %f", []float64{2, 2}},
		{"Postgres cores", "%f", []float64{1.5}},
		{"listener cores", "%f", []float64{0.25}},
		{"dispatch-listener cores", "%f", []float64{0.5}},
		{"NATS cores", "%f", []float64{0.6}},
		{workingSet, "%f", []float64{2048}},
		{perOp, "%f", []float64{1}},
	} {
		values := make([]float64, len(cell.want))
		args := make([]any, len(values))
		for i := range values {
			args[i] = &values[i]
		}
		if n, err := fmt.Sscanf(strings.ReplaceAll(got[cell.heading], ",", ""), cell.format, args...); err != nil || n != len(values) || !slices.Equal(values, cell.want) {
			t.Errorf("%s = %q, want the values %v", cell.heading, got[cell.heading], cell.want)
		}
	}
	if got["loadgen cores"] != "-" || !strings.Contains(label, "runner") {
		t.Errorf("unmeasured runner: row %q, loadgen cores %q, want the runner marked and no invented cores", label, got["loadgen cores"])
	}
	label, got = cgroupReportRow(t, rows, "c-gap")
	if !strings.Contains(label, "sampler_gap") {
		t.Errorf("failed row %q omits the sampler gap", label)
	}
	for _, col := range []string{dispatch, "Postgres cores", "listener cores", "dispatch-listener cores", "NATS cores", "loadgen cores", workingSet, perOp} {
		if got[col] != "-" {
			t.Errorf("failed row %s = %q, want no measured value", col, got[col])
		}
	}
	_, got = cgroupReportRow(t, rows, "c-unread")
	var mean, peak float64
	if n, err := fmt.Sscanf(got[dispatch], "%f / %f", &mean, &peak); err != nil || n != 2 || mean != 2 || peak != 2 || got[perOp] != "-" {
		t.Errorf("unread commits: cores %q, per operation %q; want measured cores and no per-operation figure", got[dispatch], got[perOp])
	}
	for _, mark := range []string{"(cgroup failed)", "(no cgroup cores: <roles>)"} {
		if !strings.Contains(body, mark+":") {
			t.Errorf("report does not define %s", mark)
		}
	}
	if !strings.Contains(md, "(failed: <kinds>):") {
		t.Error("report does not define how a failed step is marked")
	}
}

func TestCgroupResourcesKeepProcReadingsWithoutCgroup(t *testing.T) {
	dir := t.TempDir()
	writeCgroupReportSummary(t, dir, "local", summary{Resources: &resourcesSummary{
		CPUCoresMean: map[string]float64{"dispatch": 1.5}, CPUCoresPeak5s: map[string]float64{"dispatch": 1.9},
	}})
	st, err := readStep(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, rows := cgroupReportSection(t, renderTables([]stepData{st}), "Resources")
	label, cells := cgroupReportRow(t, rows, "local")
	var mean, peak float64
	if n, err := fmt.Sscanf(cells["Dispatch cores mean / peak 5 s"], "%f / %f", &mean, &peak); err != nil || n != 2 || mean != 1.5 || peak != 1.9 {
		t.Errorf("Dispatch proc cores = %q, want 1.50 / 1.90", cells["Dispatch cores mean / peak 5 s"])
	}
	if _, found := cells["Dispatch working set max MiB"]; found || label != "local" || st.failed || st.cgroup != nil {
		t.Errorf("local row %q: has cgroup working set %v, failed %v; want proc readings only", label, found, st.failed)
	}
}

func TestCgroupFailureAppearsInEveryStepReport(t *testing.T) {
	dir := t.TempDir()
	writeCgroupReportSummary(t, dir, "killed", summary{Requests: requestsSummary{Routes: map[string]routeSummary{"GET /x": {Count: 1}}}})
	reasons := `{"reasons":[{"kind":"restart","container":"envoy-dispatch"},{"kind":"sampler_gap","role":"postgres"},{"kind":"restart","container":"nats"}]}`
	if err := os.WriteFile(filepath.Join(dir, "step-failed.json"), []byte(reasons), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := readStep(dir)
	if err != nil {
		t.Fatal(err)
	}
	md := renderTables([]stepData{st})
	const label = "killed (failed: restart, sampler_gap)"
	for _, name := range []string{"Events, delivery and requests", "Write latency by kind", "Resources", "Commit-order lock", "Delivery from sending, and live socket frames", "Ungranted locks", "Transaction ids"} {
		_, rows := cgroupReportSection(t, md, name)
		if got, _ := cgroupReportRow(t, rows, "killed"); got != label {
			t.Errorf("%s row = %q, want %q", name, got, label)
		}
	}
	_, routes := cgroupReportSection(t, md, "Requests by route")
	if !slices.Contains(routes[0], label) {
		t.Errorf("route report has headers %q, want an annotated failed step", routes[0])
	}
}
