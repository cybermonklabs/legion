package main

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func replayNearlyEqual(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestReplayCoresArithmetic(t *testing.T) {
	if got := replayCoresFullRate(468, 2340, 0.1); !replayNearlyEqual(got, 2) {
		t.Fatalf("cores at full rate %v, want 2", got)
	}
	if got := replayIdleCorrected(468, 0.05, 2340, 0.1); !replayNearlyEqual(got, 1.5) {
		t.Fatalf("idle-corrected %v, want 1.5", got)
	}
}

func TestReplayRecordFromReads(t *testing.T) {
	start := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	rr := &replayRun{
		setup:   &replaySetup{opt: replayOptions{rate: 0.5}, roster: make([]string, 7)},
		writes:  map[string]*replayWriteCount{rkReply: {Planned: 3, Sent: 2, Failed: 1}},
		skipped: map[string]int{rkReply: 1},
		meta:    replayMetaRecord{Inputs: replayInputs{RateFactor: 0.5, GOMAXPROCS: 2}},
		cpu: replayCPU{
			idle:  cpuReading{at: start.Add(-30 * time.Second), ticks: 1000, ok: true},
			start: cpuReading{at: start, ticks: 1300, ok: true},
			end:   cpuReading{at: start.Add(100 * time.Second), ticks: 6300, ok: true},
			drain: cpuReading{at: start.Add(110 * time.Second), ticks: 6500, ok: true},
		},
	}
	rec := rr.record(nil, 99)
	check := func(name string, p *float64, want float64) {
		t.Helper()
		if p == nil || !replayNearlyEqual(*p, want) {
			t.Fatalf("%s %v, want %v", name, p, want)
		}
	}
	if rec.CPUSource != "proc" || !replayNearlyEqual(rec.WindowS, 100) || rec.Roster != 7 {
		t.Fatalf("source %s window %v roster %d", rec.CPUSource, rec.WindowS, rec.Roster)
	}
	check("dispatch_cpu_s", rec.DispatchCPUS, 50)
	check("cores_full_rate", rec.CoresFullRate, 1)
	check("idle_cores_before", rec.IdleCoresBefore, 0.1)
	check("cores_full_rate_idle_corrected", rec.CoresFullRateIdleCorrected, (50-10)/100.0/0.5)
	check("drain_cpu_s", rec.DrainCPUS, 2)
	if rec.Writes[rkReply] != (replayWriteCount{3, 2, 1}) || rec.SkippedMissingDep[rkReply] != 1 || rec.Saturated {
		t.Fatalf("writes %v skipped %v saturated %v", rec.Writes, rec.SkippedMissingDep, rec.Saturated)
	}

	rr.cpu = replayCPU{}
	rec = rr.record(nil, 99)
	if rec.CPUSource != "none" || rec.DispatchCPUS != nil || rec.CoresFullRate != nil || rec.WindowS != 99 {
		t.Fatalf("without /proc: %+v", rec)
	}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{
		"inputs", "window_s", "cpu_source", "dispatch_cpu_s", "cores_full_rate", "idle_cores_before",
		"cores_full_rate_idle_corrected", "drain_cpu_s", "writes", "skipped_missing_dep", "substitutes",
		"edits", "inflight_at_end", "timeouts", "saturated", "saturated_reasons", "saturation_cores",
		"saturation_cores_from", "roster",
	} {
		if _, present := fields[field]; !present {
			t.Errorf("the replay JSON record omits %q", field)
		}
	}
	var got struct {
		Source string   `json:"cpu_source"`
		CPU    *float64 `json:"dispatch_cpu_s"`
		Cores  *float64 `json:"cores_full_rate"`
		Window float64  `json:"window_s"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.Source != "none" || got.CPU != nil || got.Cores != nil || got.Window != 99 {
		t.Errorf("replay record invents measurements without a process: %+v", got)
	}
}

func TestReplaySaturationRules(t *testing.T) {
	cores := func(high, low int) []float64 {
		var out []float64
		for range high {
			out = append(out, 1.8)
		}
		for range low {
			out = append(out, 0.5)
		}
		return out
	}
	for _, c := range []struct {
		name               string
		cores              []float64
		timeouts, inflight int
		want               []string
	}{
		{"idle", cores(0, 20), 0, 0, []string{}},
		{"9% of samples high", cores(9, 91), 0, 0, []string{}},
		{"10% of samples high", cores(10, 90), 0, 0, []string{"dispatch_cpu"}},
		{"a timeout", cores(0, 20), 1, 0, []string{"timeouts"}},
		{"20 in flight", cores(0, 20), 0, 20, []string{}},
		{"21 in flight", cores(0, 20), 0, 21, []string{"inflight_at_end"}},
		{"all three", cores(5, 5), 2, 30, []string{"dispatch_cpu", "timeouts", "inflight_at_end"}},
	} {
		sat, reasons := replaySaturation(c.cores, 2, c.timeouts, c.inflight)
		if sat != (len(c.want) > 0) || !slices.Equal(reasons, c.want) {
			t.Fatalf("%s: saturated %v %v, want %v", c.name, sat, reasons, c.want)
		}
	}
	v2 := func(cpuMax string) *replayCgroupQuota {
		q, ok := parseCgroupCPUMax(cpuMax)
		if !ok {
			return nil
		}
		return &q
	}
	v1 := func(quota, period int64) *replayCgroupQuota {
		return &replayCgroupQuota{Version: 1, QuotaUS: quota, PeriodUS: period}
	}
	for _, c := range []struct {
		name       string
		gomaxprocs int
		nproc      int
		cgroup     *replayCgroupQuota
		wantCores  float64
		wantFrom   string
	}{
		{"GOMAXPROCS 3 on a 2-core box", 3, 2, v2("max 100000"), 2, "nproc"},
		{"no cgroup file", 3, 2, nil, 2, "nproc"},
		{"a 1.5-core quota below both", 3, 2, v2("150000 100000"), 1.5, "cgroup_cpu_max"},
		{"a quota above both", 2, 2, v2("400000 100000"), 2, "gomaxprocs"},
		{"GOMAXPROCS 1 on a 2-core box", 1, 2, v2("200000 100000"), 1, "gomaxprocs"},
		{"a v1 quota above nproc", 2, 2, v1(300000, 100000), 2, "gomaxprocs"},
		{"a v1 quota below nproc", 3, 2, v1(150000, 100000), 1.5, "cgroup_cpu_quota"},
		{"no v1 quota", 3, 2, v1(-1, 100000), 2, "nproc"},
	} {
		cores, from := saturationCores(c.gomaxprocs, c.nproc, c.cgroup)
		if !replayNearlyEqual(cores, c.wantCores) || from != c.wantFrom {
			t.Fatalf("%s: %v cores from %s, want %v from %s", c.name, cores, from, c.wantCores, c.wantFrom)
		}
	}
	satCores, _ := saturationCores(3, 2, v2("max 100000"))
	at19 := func(high, low int) []float64 {
		var out []float64
		for range high {
			out = append(out, 1.9)
		}
		for range low {
			out = append(out, 0.5)
		}
		return out
	}
	if sat, reasons := replaySaturation(at19(10, 90), satCores, 0, 0); !sat || !slices.Equal(reasons, []string{"dispatch_cpu"}) {
		t.Fatalf("1.9 cores in 10%% of samples at nproc 2: %v %v", sat, reasons)
	}
	if sat, _ := replaySaturation(at19(9, 91), satCores, 0, 0); sat {
		t.Fatalf("1.9 cores in 9%% of samples: saturated")
	}
	if sat, _ := replaySaturation(at19(10, 90), 3, 0, 0); sat {
		t.Fatalf("1.9 cores against GOMAXPROCS 3: saturated")
	}
	t0 := time.Unix(1_700_000_000, 0)
	ss := []sample{
		{At: t0, CPUTicks: map[string]float64{"dispatch": 0}},
		{At: t0.Add(5 * time.Second), CPUTicks: map[string]float64{"dispatch": 100}, InWindow: true},
		{At: t0.Add(10 * time.Second), CPUTicks: map[string]float64{"dispatch": 1000}, InWindow: true},
		{At: t0.Add(15 * time.Second), CPUTicks: map[string]float64{"dispatch": 1500}, InWindow: true},
	}
	if got := dispatchCoreSamples(ss); !slices.Equal(got, []float64{1.8, 1}) {
		t.Fatalf("core samples %v", got)
	}
}

func TestCollectReplayMeta(t *testing.T) {
	root := t.TempDir()
	writeReplayAccountingFixture(t, root, "replay/last-reset.json", `{"seed_dump_sha256":"abc","checksum":{"md5":"def"}}`)
	writeReplayAccountingFixture(t, root, "bin/envoy-dispatch.json", `{"dispatch_commit":"fixture-commit","go_version":"go1.27.1"}`)
	t.Setenv("LOADTEST_GOMAXPROCS", "3")
	m := collectReplayMeta(replayInputs{RateFactor: 0.1}, 0, root, 0)
	var reset struct {
		Checksum map[string]string `json:"checksum"`
	}
	if err := json.Unmarshal(m.LastReset, &reset); err != nil {
		t.Fatal(err)
	}
	if m.Inputs.SeedDumpSHA256 != "abc" || m.Inputs.DispatchCommit != "fixture-commit" || m.Inputs.GOMAXPROCS != 3 || m.Inputs.RateFactor != 0.1 || reset.Checksum["md5"] != "def" {
		t.Fatalf("meta %+v", m)
	}
	m = collectReplayMeta(replayInputs{}, 0, t.TempDir(), 0)
	if m.Inputs.SeedDumpSHA256 != "" || m.Inputs.DispatchCommit != "" || m.LastReset != nil {
		t.Fatalf("meta without files %+v", m.Inputs)
	}
}

func writeReplayAccountingFixture(t *testing.T, root, name, contents string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRecipientsParitySeedMaxEventIDInTheReplayRecord(t *testing.T) {
	m := collectReplayMeta(replayInputs{RateFactor: 0.2}, 0, t.TempDir(), 48213)
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		SeedMax *int64 `json:"replay_seed_max_event_id"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.SeedMax == nil || *got.SeedMax != 48213 {
		t.Fatalf("meta.json's replay record %s: want replay_seed_max_event_id 48213", b)
	}
	// A seed with no event writes 0, not nothing, so the comparison takes the record as one that
	// names its bound.
	b, err = json.Marshal(collectReplayMeta(replayInputs{}, 0, t.TempDir(), 0))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"replay_seed_max_event_id":0`) {
		t.Fatalf("meta.json's replay record %s: want replay_seed_max_event_id 0", b)
	}
}

func TestRecipientsParityIDRecord(t *testing.T) {
	done := func(local string, ok bool) *replayFuture {
		f := &replayFuture{done: make(chan struct{}), local: local, ok: ok}
		close(f.done)
		return f
	}
	rr := &replayRun{futures: map[replayRef]*replayFuture{
		{idComment, "log-c2"}:   done("loc-c2", true),
		{idArtifact, "log-d1"}:  done("loc-d1", true),
		{idComment, "log-c1"}:   done("loc-c1", true),
		{idMessage, "log-m1"}:   done("", false),
		{idIssue, "LINUX-2000"}: {done: make(chan struct{})},
	}}
	var buf bytes.Buffer
	if err := encodeReplayIDs(&buf, rr.idRecord()); err != nil {
		t.Fatal(err)
	}
	want := `{"kind":"artifact","logged_id":"log-d1","local_id":"loc-d1"}` + "\n" +
		`{"kind":"comment","logged_id":"log-c1","local_id":"loc-c1"}` + "\n" +
		`{"kind":"comment","logged_id":"log-c2","local_id":"loc-c2"}` + "\n"
	if buf.String() != want {
		t.Fatalf("the id record is\n%s\nwant\n%s", buf.String(), want)
	}
	rows, err := decodeReplayIDs(&buf)
	if err != nil {
		t.Fatal(err)
	}
	wantRows := []replayIDRow{
		{Kind: idArtifact, LoggedID: "log-d1", LocalID: "loc-d1"},
		{Kind: idComment, LoggedID: "log-c1", LocalID: "loc-c1"},
		{Kind: idComment, LoggedID: "log-c2", LocalID: "loc-c2"},
	}
	if !slices.Equal(rows, wantRows) {
		t.Fatalf("read back %+v, want %+v", rows, wantRows)
	}
	if _, err := decodeReplayIDs(strings.NewReader(`{"kind":"comment","logged_id":"x"}` + "\n")); err == nil {
		t.Fatal("a line without a local id was read")
	}
}

func TestReadCgroupCPUQuota(t *testing.T) {
	v2Root := func(t *testing.T, cpuMax string) string {
		root := t.TempDir()
		writeReplayAccountingFixture(t, root, "cpu.max", cpuMax+"\n")
		return root
	}
	v1Root := func(t *testing.T, quota, period string) string {
		root := t.TempDir()
		writeReplayAccountingFixture(t, root, "cpu/cpu.cfs_quota_us", quota+"\n")
		writeReplayAccountingFixture(t, root, "cpu/cpu.cfs_period_us", period+"\n")
		return root
	}
	for _, c := range []struct {
		name       string
		root       string
		wantOK     bool
		wantCPUMax string
		want       replayCgroupQuota
		wantCores  float64
	}{
		{"cgroup v2, a 1.5-core quota", v2Root(t, "150000 100000"), true, "150000 100000",
			replayCgroupQuota{Version: 2, QuotaUS: 150000, PeriodUS: 100000}, 1.5},
		{"cgroup v2, no quota", v2Root(t, "max 100000"), true, "max 100000",
			replayCgroupQuota{Version: 2, QuotaUS: -1, PeriodUS: 100000}, 0},
		{"cgroup v1, a 3-core quota", v1Root(t, "300000", "100000"), true, "",
			replayCgroupQuota{Version: 1, QuotaUS: 300000, PeriodUS: 100000}, 3},
		{"cgroup v1, no quota", v1Root(t, "-1", "100000"), true, "",
			replayCgroupQuota{Version: 1, QuotaUS: -1, PeriodUS: 100000}, 0},
		{"neither hierarchy", t.TempDir(), false, "", replayCgroupQuota{}, 0},
	} {
		q, cpuMax, ok := readCgroupCPUQuota(c.root)
		if ok != c.wantOK || cpuMax != c.wantCPUMax || q != c.want {
			t.Fatalf("%s: %+v %q %v, want %+v %q %v", c.name, q, cpuMax, ok, c.want, c.wantCPUMax, c.wantOK)
		}
		cores, haveQuota := q.cores()
		if haveQuota != (c.wantCores > 0) || (haveQuota && !replayNearlyEqual(cores, c.wantCores)) {
			t.Fatalf("%s: %v cores (quota %v), want %v", c.name, cores, haveQuota, c.wantCores)
		}
	}
	if _, ok := parseCgroupCPUMax("nonsense"); ok {
		t.Fatal("a malformed cpu.max was read as a quota")
	}
}

func TestReplayTable(t *testing.T) {
	cpu, cores, corrected := 468.0, 2.0, 1.5
	steps := []stepData{
		{name: "routes"},
		{name: "replay-f0.1", sum: summary{Replay: &replayRecord{
			Inputs: replayInputs{RateFactor: 0.1, ReadsPerWrite: 1, UploadShare: 0.25}, WindowS: 2340, DispatchCPUS: &cpu, CoresFullRate: &cores,
			CoresFullRateIdleCorrected: &corrected, Saturated: true, SaturatedReasons: []string{"timeouts"},
			Writes:      map[string]replayWriteCount{rkReply: {Planned: 10, Sent: 9, Failed: 1}, rkEdit: {Planned: 5, Sent: 5}},
			Substitutes: replaySubstitutes{Quote: 3, Edit: 2},
		}}},
	}
	_, replay, found := strings.Cut(renderTables(steps), "\n## Replay\n")
	if !found {
		t.Fatal("report does not contain a Replay table")
	}
	replay, _, _ = strings.Cut(replay, "\n## ")
	var headers []string
	var rows [][]string
	for line := range strings.SplitSeq(replay, "\n") {
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cells := runEvidenceCells(line)
		if headers == nil {
			headers = cells
		} else if strings.Trim(cells[0], ":-") != "" {
			rows = append(rows, cells)
		}
	}
	if len(rows) != 1 || len(rows[0]) != len(headers) {
		t.Fatalf("Replay table has headers %v, rows %v, want one complete row", headers, rows)
	}
	got := make(map[string]string, len(headers))
	for i, name := range headers {
		got[name] = rows[0][i]
	}
	for col, want := range map[string]string{
		"step": "replay-f0.1", "F": "0.100", "rho": "1.00", "U": "0.25", "window s": "2,340",
		"Dispatch CPU s": "468.0", "cores at full rate": "2.00", "idle-corrected": "1.50",
		"saturated": "yes (timeouts)", "writes sent / planned": "14 / 15", "failures": "1", "substitutes quote / edit": "3 / 2",
	} {
		if got[col] != want {
			t.Errorf("Replay column %q = %q, want %q", col, got[col], want)
		}
	}
	if strings.Contains(renderTables(steps[:1]), "## Replay") {
		t.Fatal("a Replay table without a replay step")
	}
}
