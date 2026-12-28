package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/bus"
)

type jobj = map[string]any

const (
	judgeTestRun     = "judge-run-1"
	judgeTestVersion = "provisional-measure-2026-12-01"
)

var judgeT0 = time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)

func jt(d time.Duration) string { return judgeT0.Add(d).Format(time.RFC3339Nano) }

func jsha(c byte) string { return strings.Repeat(string(c), 64) }

func jlatency(count int) jobj {
	return jobj{"count": count, "p50_ms": 5.0, "p99_ms": 9.0, "max_ms": 12.0}
}

func sendWebhooks(phase jobj, share float64) {
	load := phase["load"].(jobj)
	counts := load["steady"].(jobj)["webhook_deliveries_per_s/github/push"].(jobj)
	planned := counts["planned"].(float64)
	counts["sent"], counts["accepted"], load["not_started"] = planned*share, planned*share, math.Ceil(planned*(1-share))
}

func refuseWebhooks(phase jobj, why string, n int) {
	const axis = "webhook_deliveries_per_s/github/push"
	load := phase["load"].(jobj)
	refused := jobj{"explained": jobj{}, "unexplained": jobj{}, "expected": jobj{}}
	refused[why] = jobj{"503": n}
	load["refused"] = jobj{axis: refused}
	counts := load["steady"].(jobj)[axis].(jobj)
	counts["accepted"] = counts["planned"].(float64) - float64(n)
}

func jlist(items ...string) []any {
	out := make([]any, 0, len(items))
	for _, item := range items {
		out = append(out, item)
	}
	return out
}

var judgeTestRuns = map[string]func() jobj{
	"h-v-job":          once(func() *madeCase { return madeFrom("runs/h-v-job-head.yaml") }),
	"h-v-production":   once(func() *madeCase { return madeFrom("runs/h-v-production.yaml") }),
	"h-v-profiles":     once(func() *madeCase { return madeFrom("runs/h-v-profiles-axes.yaml") }),
	"h-v-memory":       once(func() *madeCase { return madeFrom("runs/h-v-memory.yaml") }),
	"h-v-event-faults": once(madeEvents),
	"h-v-api-audit":    once(madeAudit),
	"h-v-replay":       once(madeReplay),
	"h-v-drive-events": once(func() *madeCase { return madeDrives("runs/h-v-drive-events.yaml") }),
}

func judgeRunOf(check string) jobj {
	if run, committed := judgeTestRuns[check]; committed {
		return run()
	}
	run := judgeTestRuns["h-v-job"]
	if check == "h-v-events" {
		run = judgeTestRuns["h-v-event-faults"]
	}
	return servingChecks(run(), check)
}

func servingChecks(m jobj, checks ...string) jobj {
	editRunFile(m, func(file jobj) { file["checks"] = jlist(checks...) })
	return m
}

func expectingFailures(m jobj, clauses ...string) jobj {
	editRunFile(m, func(file jobj) {
		file["expect_fail"] = jlist(clauses...)
		delete(file, "must_pass")
	})
	return m
}

func runningVariant(m jobj, variant string) jobj {
	editRunFile(m, func(file jobj) { file["variant"] = variant })
	return m
}

func beforeCounters(m jobj) jobj {
	editRunFile(m, func(file jobj) {
		for _, build := range file["builds"].([]any) {
			build.(jobj)["before_counters"] = true
		}
	})
	for _, build := range m["builds"].([]any) {
		build.(jobj)["before_counters"] = true
	}
	for _, row := range m["programs"].([]any) {
		row := row.(jobj)
		program := RunProgram{Program: row["program"].(string), Edge: row["edge"].(bool)}
		_, version, _ := strings.Cut(row["connection_names"].([]any)[0].(string), clientVersion)
		names := []any{}
		for _, name := range openedClientNames(program, RunGeneration{InstanceID: row["instance_id"].(string)}, true) {
			names = append(names, name+clientVersion+version)
		}
		row["connection_names"] = names
	}
	files, name := m[judgeTestRunFilesKey].(fstest.MapFS), m["run"].(jobj)["file"].(string)
	run := made(statedRun(files, RunMeta{File: name, Effective: map[string]any{"results_folder": "made"}}, m["harness"].(jobj)["commit"].(string))).run
	for i, step := range owedSteps(run) {
		families := phaseOf(m, i)["load"].(jobj)["stored_by_family"].(jobj)
		for family, planned := range step.scheduledFamilies(run.Run.Seed, true) {
			families[family].(jobj)["profile"], families[family].(jobj)["excused"] = planned.Profile, planned.Excused
		}
	}
	return m
}

func repeatDriveReads(m jobj) {
	drives, _ := m["drives"].(jobj)
	for _, records := range drives {
		records, _ := records.([]any)
		for _, record := range records {
			record := record.(jobj)
			reads, _ := record["reads"].([]any)
			for _, read := range reads {
				record[read.(jobj)["name"].(string)] = read.(jobj)["value"]
			}
		}
	}
}

func judgeRecordJSON(m jobj) []byte {
	repeatDriveReads(m)
	m = maps.Clone(m)
	delete(m, judgeTestStoreKey)
	delete(m, judgeTestRunFilesKey)
	return workloadRaw(m)
}

func judgeInputs(m jobj, opts JudgeOptions) (*EndRecord, JudgeOptions, error) {
	if files, edited := m[judgeTestRunFilesKey].(fstest.MapFS); edited {
		opts.RunFiles = files
	}
	if store, stored := m[judgeTestStoreKey].(judgeTestStore); stored && opts.Attempt == nil {
		opts.Attempt = store
	}
	repeatDriveReads(m)
	record, err := ReadEndRecord(judgeRecordJSON(m))
	if store, own := opts.Attempt.(judgeTestStore); err == nil && own {
		opts.Attempt = repeatStoredRows(record, store)
	}
	return record, opts, err
}

func repeatStoredRows(record *EndRecord, store judgeTestStore) judgeTestStore {
	var held ObservationParts
	if record.LoadSections == nil || json.Unmarshal(record.StoredRows, &held) != nil {
		return store
	}
	at := slices.IndexFunc(record.EventParts, func(ref ObjectRef) bool { return slices.Contains(held.Parts, ref.Object) })
	shown, errShown := madeEventRows(record.LoadSections)
	rows, errRows := madeStoredRows(record.LoadSections)
	if at < 1 || errors.Join(errShown, errRows) != nil {
		return store
	}
	store = maps.Clone(store)
	for i, lines := range [][]workloadEventLine{shown, rows} {
		var data []byte
		for _, row := range lines {
			data = append(append(data, workloadRaw(row)...), '\n')
		}
		ref := &record.EventParts[at-1+i]
		store[ref.Object], ref.Bytes, ref.SHA256 = data, uint64(len(data)), sha256Hex(data)
	}
	record.StoredRows = workloadRaw(ObservationParts{Parts: []string{record.EventParts[at].Object}, Count: len(rows)})
	return store
}

func judgeRecordOf(t *testing.T, m jobj) *EndRecord {
	t.Helper()
	record, _, err := judgeInputs(m, JudgeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func sideAJudges() *judgeRegistry {
	r := newJudgeRegistry()
	registerSideAJudges(r)
	return r
}

func passingJudge(m CheckManifest, side, skip string, status ClauseStatus) CheckJudgeFunc {
	return func(_ context.Context, in *JudgeInput) ([]ClauseVerdict, error) {
		var out []ClauseVerdict
		for _, id := range in.Required {
			if c, _ := m.Clause(id); c.Side == side && id != skip {
				out = append(out, ClauseVerdict{ID: id, Status: status, Detail: "test verdict"})
			}
		}
		return out, nil
	}
}

func judgeOK(t *testing.T, reg *judgeRegistry, check string, m jobj, opts JudgeOptions) JudgeReport {
	t.Helper()
	record, opts, err := judgeInputs(m, opts)
	if err != nil {
		return JudgeReport{Status: judgeTestRefused, Error: err.Error()}
	}
	report, err := reg.judge(context.Background(), check, record, opts)
	if err != nil {
		t.Fatalf("judge %s: %v", check, err)
	}
	return report
}

func judgeRefusal(t *testing.T, reg *judgeRegistry, check string, m jobj, opts JudgeOptions) error {
	t.Helper()
	record, opts, err := judgeInputs(m, opts)
	if err != nil {
		t.Fatal(err)
	}
	report, err := reg.judge(context.Background(), check, record, opts)
	if report.Passed {
		t.Errorf("%s passes", check)
	}
	return err
}

func verdictText(r JudgeReport) string {
	var b strings.Builder
	for _, v := range r.Clauses {
		fmt.Fprintf(&b, "  %s %s: %s %v\n", v.Status, v.ID, v.Detail, v.BlockedBy)
	}
	return b.String()
}

func reportIDs(r JudgeReport) []string {
	var ids []string
	for _, v := range r.Clauses {
		ids = append(ids, v.ID)
	}
	return ids
}

func holdsEachRequiredClause(r JudgeReport) bool {
	m, _ := CheckClauseManifest(r.Check)
	required, err := m.RequiredClauses(r.Variant)
	return err == nil && slices.Equal(reportIDs(r), required)
}

func statusOf(r JudgeReport, id string) ClauseStatus {
	for _, v := range r.Clauses {
		if v.ID == id {
			return v.Status
		}
	}
	return ""
}

func phaseOf(m jobj, i int) jobj { return m["phases"].([]any)[i].(jobj) }

func scheduleEvents(m jobj, events ...string) {
	editRunFile(m, func(file jobj) {
		phase := first(file["phases"])
		for _, name := range events {
			phase["events"] = append(phase["events"].([]any), jobj{"event": name, "at": "1m"})
		}
	})
}

func withoutProcess(m jobj, name string) {
	m["processes"] = slices.DeleteFunc(m["processes"].([]any), func(p any) bool { return p.(jobj)["name"] == name })
}

func withoutEvent(p jobj, event string) {
	p["events"] = slices.DeleteFunc(p["events"].([]any), func(e any) bool { return e == event })
}

func storeMore(m jobj, family, subject string, n float64) {
	p := phaseOf(m, 0)
	families := p["load"].(jobj)["stored_by_family"].(jobj)
	if families[family] == nil {
		families[family] = jobj{"profile": 0.0, "stored": 0.0, "excused": 0.0}
	}
	from, to := made(time.Parse(time.RFC3339Nano, p["ramp_end_at"].(string))), made(time.Parse(time.RFC3339Nano, p["ended_at"].(string)))
	for _, at := range []struct {
		counts jobj
		key    string
		more   float64
	}{
		{p["offered"].(jobj)["stored_per_s_by_family"].(jobj), family, n / to.Sub(from).Seconds()},
		{families[family].(jobj), "stored", n},
		{p["counts"].(jobj), "stored", n},
		{p["unfollowed_stored"].(jobj), subject, n},
		{p["service_consumers"].(jobj), "stored", n},
	} {
		was, _ := at.counts[at.key].(float64)
		at.counts[at.key] = was + at.more
	}
	for _, consumer := range p["service_consumers"].(jobj)["consumers"].([]any) {
		c := consumer.(jobj)
		c["eligible"] = c["eligible"].(float64) + n
	}
}

type judgeRow struct {
	name   string
	want   map[string]ClauseStatus
	mutate func(m jobj)
}

func fails(ids ...string) map[string]ClauseStatus {
	want := map[string]ClauseStatus{}
	for _, id := range ids {
		want[id] = ClauseFail
	}
	return want
}

const judgeTestRefused = "refused"

func refused() map[string]ClauseStatus {
	return map[string]ClauseStatus{judgeTestRefused: ClauseFail}
}

func restate(m, ref jobj, answer []byte) {
	store := maps.Clone(m[judgeTestStoreKey].(judgeTestStore))
	store[ref["object"].(string)] = answer
	m[judgeTestStoreKey] = store
	ref["bytes"], ref["sha256"] = len(answer), sha256Hex(answer)
}

func checkJudgeRows(t *testing.T, reg *judgeRegistry, check string, base func() jobj, opts JudgeOptions, rows []judgeRow, selected ...[]string) {
	t.Helper()
	manifest, _ := CheckClauseManifest(check)
	required, err := manifest.RequiredClauses(VariantNormal)
	if err != nil {
		t.Fatal(err)
	}
	if len(selected) > 0 {
		required = selected[0]
	}
	report := judgeOK(t, reg, check, base(), opts)
	if ids := reportIDs(report); !report.Passed || report.Status != ReportPass || !slices.Equal(ids, required) {
		t.Fatalf("%s: the passing record reads %s (%s), clauses %v, want %v\n%s", check, report.Status, report.Error, ids, required, verdictText(report))
	}
	expected := fails(report.ExpectFail...)
	for _, row := range rows {
		m := base()
		row.mutate(m)
		r := judgeOK(t, reg, check, m, opts)
		if _, want := row.want[judgeTestRefused]; want || r.Status == judgeTestRefused {
			if !want || r.Status != judgeTestRefused {
				t.Errorf("%s %s: the changed record reads %s (%s), want it refused by its schema: %t", check, row.name, r.Status, r.Error, want)
			}
			continue
		}
		if r.Passed != (len(row.want) == 0) {
			t.Errorf("%s %s: the changed record passes %t, want %t (%s)", check, row.name, r.Passed, len(row.want) == 0, r.Error)
		}
		if ids := reportIDs(r); !slices.Equal(ids, required) {
			t.Errorf("%s %s: report clauses %v, want %v", check, row.name, ids, required)
		}
		for _, v := range r.Clauses {
			want := ClausePass
			if status, changed := row.want[v.ID]; changed {
				want = status
			} else if status, declared := expected[v.ID]; declared {
				want = status
			}
			if v.Status != want {
				t.Errorf("%s %s: %s reads %s (%s), want %s", check, row.name, v.ID, v.Status, v.Detail, want)
			}
		}
	}
}

// The members that an events run owes come from the run itself: the processes from its run file, its
// servers and the generations it started, the streams and the buckets from what its servers list. The
// clause of a record that lacks one fails and names it.
func TestTheEventsCheckNamesEachMissingMember(t *testing.T) {
	t.Parallel()
	process := func(m jobj, name string) jobj {
		processes := m["processes"].([]any)
		return processes[slices.IndexFunc(processes, func(p any) bool { return p.(jobj)["name"] == name })].(jobj)
	}
	streams := func(m jobj) jobj { return m["consumer_reads"].(jobj)["streams"].(jobj) }
	verdict := func(m jobj, id string) ClauseVerdict {
		clauses := judgeOK(t, sideAJudges(), "h-v-event-faults", m, JudgeOptions{}).Clauses
		return clauses[slices.IndexFunc(clauses, func(v ClauseVerdict) bool { return v.ID == id })]
	}
	for _, clause := range []string{"events.resources", "events.consumer-reads", "events.kv-rate"} {
		if v := verdict(judgeRunOf("h-v-event-faults"), clause); v.Status != ClausePass {
			t.Fatalf("%s of a whole record reads %s (%s)", clause, v.Status, v.Detail)
		}
	}
	for _, row := range []struct {
		name, clause, missing string
		mutate                func(m jobj)
	}{
		{"no Postgres", "events.resources", "postgres", func(m jobj) { withoutProcess(m, "postgres") }},
		{"Postgres's postmaster without its backends", "events.resources", "postgres", func(m jobj) { process(m, "postgres")["tree_processes"] = 1 }},
		{"no Prometheus", "events.resources", "prometheus", func(m jobj) { withoutProcess(m, "prometheus") }},
		{"a listener of the run file", "events.resources", "machine-0-a", func(m jobj) {
			withoutProcess(m, "machine-0-a")
			m["programs"] = []any{}
		}},
		{"a generation that an event started", "events.resources", "machine-0-b", func(m jobj) { withoutProcess(m, "machine-0-b") }},
		{"one server of three", "events.resources", "nats-2", func(m jobj) { withoutProcess(m, "nats-2") }},
		{"a process with no peak CPU", "events.resources", "prometheus", func(m jobj) { process(m, "prometheus")["peak_cpu_cores"] = nil }},
		{"a stream whose consumers no sample read", "events.consumer-reads", "KV_envoy_sessions", func(m jobj) { delete(streams(m), "KV_envoy_sessions") }},
		{"a stream that half of the samples left out", "events.consumer-reads", "KV_envoy_sessions", func(m jobj) { streams(m)["KV_envoy_sessions"].(jobj)["reads"] = 30 }},
		{"a bucket with no rate", "events.kv-rate", "envoy_sessions", func(m jobj) { phaseOf(m, 0)["kv_writes_per_s"] = jobj{"envoy_roles": 1.0} }},
	} {
		m := judgeRunOf("h-v-event-faults")
		row.mutate(m)
		if v := verdict(m, row.clause); v.Status != ClauseFail || !strings.Contains(v.Detail, row.missing) {
			t.Errorf("%s: %s reads %s (%s), want it to fail and name %s", row.name, row.clause, v.Status, v.Detail, row.missing)
		}
	}
	late := judgeRunOf("h-v-event-faults")
	first := made(time.Parse(time.RFC3339Nano, late["consumer_reads"].(jobj)["first_at"].(string)))
	streams(late)["KV_envoy_sessions"] = jobj{"reads": streams(late)["KV_envoy_sessions"].(jobj)["reads"].(float64) - 1, "first_at": first.Add(10 * time.Second), "most_consumers": 2}
	if v := verdict(late, "events.consumer-reads"); v.Status != ClausePass {
		t.Errorf("a stream made after the first sample and in each one since reads %s (%s)", v.Status, v.Detail)
	}
}

// A build's buckets are those it creates: 9c715778 creates no envoy_merge_state, so its record owes no
// rate of it, and the head's record does.
func TestARunOwesTheRatesOfTheBucketsThatItsOwnBuildsCreate(t *testing.T) {
	t.Parallel()
	baseline := []string{"envoy_ci_state", "envoy_dpop_proofs", "envoy_interests", "envoy_known_sessions", "envoy_roles", "envoy_sessions", "legion_agents"}
	for _, row := range []struct {
		build   string
		buckets []string
		want    ClauseStatus
	}{
		{"9c715778", baseline, ClausePass},
		{"the head", append(slices.Clone(baseline), "envoy_merge_state"), ClauseFail},
	} {
		m := judgeRunOf("h-v-event-faults")
		rates, listed := jobj{}, []any{}
		for _, bucket := range baseline {
			rates[bucket] = 1.0
		}
		for _, bucket := range row.buckets {
			for _, server := range jobServers {
				listed = append(listed, streamReplicas{Name: "KV_" + bucket, Server: server, Replicas: 3, Read: madeRead("reads/000100-_jsz", judgeT0)})
			}
		}
		phaseOf(m, 0)["kv_writes_per_s"], m["cluster"].(jobj)["streams"] = rates, listed
		clauses := judgeOK(t, sideAJudges(), "h-v-event-faults", m, JudgeOptions{}).Clauses
		v := clauses[slices.IndexFunc(clauses, func(v ClauseVerdict) bool { return v.ID == "events.kv-rate" })]
		if v.Status != row.want || strings.Contains(v.Detail, "envoy_merge_state") != (row.want == ClauseFail) {
			t.Errorf("%s with the rates of %v reads %s (%s), want %s", row.build, baseline, v.Status, v.Detail, row.want)
		}
	}
}

func TestTheJudgeReadsEachCheckFromItsRecord(t *testing.T) {
	t.Parallel()

	t.Run("the manifest", func(t *testing.T) {
		t.Parallel()
		sides := map[string]string{}
		for _, m := range AllCheckManifests() {
			sides[m.Check] = m.Side
		}
		want := map[string]string{
			"h-v-job": SideA, "h-v-profiles": SideA, "h-v-event-faults": SideA, "h-v-events": SideAB, "h-v-memory": SideA, "h-v-api-audit": SideA,
			"h-v-replay": SideA, "h-v-drive-events": SideA, "h-v-counters": SideB, "h-v-recipients": SideB,
			"h-v-api-accounting": SideB, "h-v-traffic": SideB, "h-v-probe": SideB, "hb-v-production": SideB, "h-v-production": SideA,
		}
		if !maps.Equal(sides, want) {
			t.Fatalf("the manifest's checks and sides are %v, want %v", sides, want)
		}
		job, _ := CheckClauseManifest("h-v-job")
		if ids, err := job.RequiredClauses(VariantInvalidBuild); err != nil || !slices.Equal(ids, []string{"job.invalid-build"}) {
			t.Errorf("invalid_build requires %v (%v), want job.invalid-build alone", ids, err)
		}
		normal, _ := job.RequiredClauses(VariantNormal)
		if ids, _ := job.RequiredClauses(VariantPreCounterBaseline); !slices.Equal(ids, normal) || slices.Contains(normal, "job.invalid-build") {
			t.Errorf("pre_counter_baseline requires %v, normal %v: want every clause but job.invalid-build", ids, normal)
		}
		events, _ := CheckClauseManifest("h-v-events")
		if c, _ := events.Clause("events.receipts"); c.Side != SideB || !c.BaselineNotAvailable {
			t.Errorf("events.receipts is %+v, want side B's and not_available on a baseline", c)
		}
		memory, _ := CheckClauseManifest("h-v-memory")
		for _, variant := range []string{VariantInvalidBuild, VariantUnrelayedPlant, "no_such_variant"} {
			if _, err := memory.RequiredClauses(variant); err == nil {
				t.Errorf("h-v-memory has the variant %s", variant)
			}
		}
		for _, tc := range []struct {
			check  string
			leaves []string
			want   []string
		}{
			{"h-v-traffic", []string{"traffic.api-coherent"}, []string{"traffic.api-coherent", "traffic.api-cumulative", "traffic.api-interval", "traffic.series"}},
			{"h-v-traffic", []string{"traffic.api-attribution"}, []string{"traffic.api-cumulative", "traffic.api-attribution", "traffic.series"}},
			{"h-v-traffic", []string{"traffic.cardinality"}, []string{"traffic.cardinality"}},
			{"h-v-counters", []string{"counters.nak"}, []string{"counters.nak", "counters.series"}},
			{"h-v-api-audit", []string{"audit.whole-total", "audit.step-total"}, []string{"audit.step-total", "audit.whole-total"}},
		} {
			got, err := ExpandExpectedFailures(tc.check, tc.leaves)
			if err != nil || !slices.Equal(got, tc.want) {
				t.Errorf("ExpandExpectedFailures(%s, %v) = %v (%v), want %v", tc.check, tc.leaves, got, err, tc.want)
			}
		}
		if _, err := ExpandExpectedFailures("h-v-traffic", []string{"traffic.api-errors"}); err == nil {
			t.Error("ExpandExpectedFailures takes a clause the manifest lacks")
		}
	})

	t.Run("h-v-job", func(t *testing.T) {
		t.Parallel()
		reg := sideAJudges()
		base := func() jobj { return judgeRunOf("h-v-job") }
		rules := func(m jobj) []any { return m["evaluator"].(jobj)["rules"].([]any) }
		ofTheProbe := func(rule any) bool { return rule.(jobj)["program"] == programProbe }
		probes := func(m jobj) jobj { return rules(m)[slices.IndexFunc(rules(m), ofTheProbe)].(jobj) }
		streams := func(m jobj) []any { return m["cluster"].(jobj)["streams"].([]any) }
		chart := func(m jobj) jobj { return m["cluster"].(jobj)["chart_archive"].(jobj) }
		unread := map[string]ClauseStatus{"job.not-served": ClauseIncomplete}
		checkJudgeRows(t, reg, "h-v-job", base, JudgeOptions{}, []judgeRow{
			{"two servers", fails("job.cluster", "job.durable-results"), func(m jobj) {
				c := m["cluster"].(jobj)
				c["servers"] = c["servers"].([]any)[:2]
			}},
			{"one replica", fails("job.replicas", "job.durable-results"), func(m jobj) { streams(m)[0].(jobj)["replicas"] = 1 }},
			{"a stream that one server's /jsz does not list", fails("job.replicas", "job.durable-results"), func(m jobj) {
				m["cluster"].(jobj)["streams"] = streams(m)[1:]
			}},
			{"a /jsz read that did not complete", fails("job.replicas", "job.durable-results"), func(m jobj) {
				streams(m)[3].(jobj)["read"].(jobj)["completed_at"] = nil
			}},
			{"no Go version", refused(), func(m jobj) { m["harness"].(jobj)["go_version"] = "" }},
			{"a harness that ran with another control", fails("job.harness-identity"), func(m jobj) {
				m["harness"].(jobj)["controls"] = []any{jobj{"path": "controls/other.patch", "sha256": jsha('c')}}
			}},
			{"the build is the harness", fails("job.target-identity"), func(m jobj) {
				m["builds"].([]any)[0].(jobj)["binary_sha256"] = m["harness"].(jobj)["loadgen_sha256"]
			}},
			{"a listener rule not_run in a run that starts the listener", unread, func(m jobj) {
				rules(m)[0].(jobj)["status"], rules(m)[0].(jobj)["program"] = ruleNotRun, programListener
			}},
			{"a not_run rule naming another program than its series'", unread, func(m jobj) { probes(m)["program"] = programDispatch }},
			{"a rule that was run and names a program it lacked", unread, func(m jobj) { rules(m)[0].(jobj)["program"] = programListener }},
			{"a rule that lacks a series it does not read", unread, func(m jobj) {
				rules(m)[0].(jobj)["status"], rules(m)[0].(jobj)["missing_series"] = ruleNotServed, jlist("envoy_delivered_total")
			}},
			{"no rules", unread, func(m jobj) { m["evaluator"].(jobj)["rules"] = []any{} }},
			{"no rule of the probe's", unread, func(m jobj) {
				m["evaluator"].(jobj)["rules"] = slices.DeleteFunc(rules(m), ofTheProbe)
			}},
			{"the probe's rule served in a run with no probe", unread, func(m jobj) {
				rule := probes(m)
				rule["status"] = ruleServed
				delete(rule, "program")
			}},
			{"a rule with no status", refused(), func(m jobj) { rules(m)[0].(jobj)["status"] = "" }},
			{"a rule that names no series", unread, func(m jobj) { rules(m)[0].(jobj)["series"] = []any{} }},
			{"no /metrics answer of a listener that serves its rules", unread, func(m jobj) { m["evaluator"].(jobj)["metrics_at_start"] = []any{} }},
			{"a finalization past its bound", fails("job.durable-results"), func(m jobj) { m["finalization"].(jobj)["timed_out"] = true }},
			{"no seed", fails("job.profile"), func(m jobj) { phaseOf(m, 0)["profile"].(jobj)["seed"] = 0 }},
			{"another chart", fails("job.chart-once"), func(m jobj) { chart(m)["path"] = "infra/chart.tgz" }},
			{"an archive the harness does not render", fails("job.chart-once"), func(m jobj) {
				chart(m)["path"], chart(m)["sha256"] = "x/nats-0.0.1.tgz", jsha('0')
			}},
			{"the archive's name at another path", fails("job.chart-once"), func(m jobj) { chart(m)["path"] = "x/nats-2.15.1.tgz" }},
			{"other bytes at the archive's path", fails("job.chart-once"), func(m jobj) { chart(m)["sha256"] = jsha('0') }},
			{"no evaluator", unread, func(m jobj) { m["evaluator"] = nil }},
		})

		notServed := func() jobj { return madeWithoutSeries("runs/h-v-job-head.yaml").jobj() }
		if r := judgeOK(t, reg, "h-v-job", beforeCounters(notServed()), JudgeOptions{}); !r.Passed || statusOf(r, "job.not-served") != ClausePass {
			t.Errorf("a before_counters build's not-served rule reads %s (%s)\n%s", r.Status, r.Error, verdictText(r))
		}
		oldDispatch := notServed()
		editRunFile(oldDispatch, func(file jobj) { file["builds"].([]any)[1].(jobj)["before_counters"] = true })
		oldDispatch["builds"].([]any)[1].(jobj)["before_counters"] = true
		if r := judgeOK(t, reg, "h-v-job", oldDispatch, JudgeOptions{}); r.Passed || statusOf(r, "job.not-served") != ClauseFail {
			t.Errorf("a head listener's not-served rule beside an old Dispatch reads %s, job.not-served %s", r.Status, statusOf(r, "job.not-served"))
		}
		r := judgeOK(t, reg, "h-v-job", madeMissingDigest().jobj(), JudgeOptions{})
		if !r.Passed || len(r.Clauses) != 1 || statusOf(r, "job.invalid-build") != ClauseFail {
			t.Errorf("the invalid-build control reads %s (%s)\n%s", r.Status, r.Error, verdictText(r))
		}
		if r := judgeOK(t, reg, "h-v-job", expectingFailures(madeMissingDigest().jobj()), JudgeOptions{}); r.Passed {
			t.Error("an invalid build with no expect_fail passes")
		}
		unsaid := madeMissingDigest().jobj()
		for _, build := range unsaid["builds"].([]any) {
			build.(jobj)["error"] = nil
		}
		if r := judgeOK(t, reg, "h-v-job", unsaid, JudgeOptions{}); r.Passed || statusOf(r, "job.invalid-build") != ClauseIncomplete {
			t.Errorf("a failed.json with no build error reads %s, job.invalid-build %s", r.Status, statusOf(r, "job.invalid-build"))
		}
		if r := judgeOK(t, reg, "h-v-job", madeFrom("runs/controls/h-v-job-no-such-digest.yaml").jobj(), JudgeOptions{}); r.Passed || statusOf(r, "job.invalid-build") != ClausePass {
			t.Errorf("an invalid-build control whose build was fetched reads %s, job.invalid-build %s", r.Status, statusOf(r, "job.invalid-build"))
		}

		if r := judgeOK(t, reg, "h-v-job", runningVariant(beforeCounters(base()), VariantPreCounterBaseline), JudgeOptions{}); r.Passed || r.Status != ReportNotAvailable || !holdsEachRequiredClause(r) {
			t.Errorf("a pre_counter_baseline record reads %s passed=%v with the clauses %v (%s)", r.Status, r.Passed, reportIDs(r), r.Error)
		}

		mustPass := base()
		editRunFile(mustPass, func(file jobj) { file["must_pass"] = true })
		if r := judgeOK(t, reg, "h-v-job", mustPass, JudgeOptions{}); !r.Passed || !r.MustPass {
			t.Errorf("a must_pass record whose clauses pass reads %s (%s)", r.Status, r.Error)
		}
		c := mustPass["cluster"].(jobj)
		c["servers"] = c["servers"].([]any)[:2]
		if r := judgeOK(t, reg, "h-v-job", mustPass, JudgeOptions{}); r.Passed || r.Status != ReportFail || !strings.Contains(r.Error, "job.cluster") {
			t.Errorf("a must_pass record that fails job.cluster reads %s (%s)", r.Status, r.Error)
		}

		if err := judgeRefusal(t, reg, "h-v-memory", base(), JudgeOptions{}); err == nil {
			t.Error("the judge reads h-v-memory from a run that serves only h-v-job")
		}
		cut := base()
		cut["status"], cut["failures"] = StatusCutShort, []any{jobj{"kind": "deadline", "detail": "the attempt's reserve"}}
		if r := judgeOK(t, reg, "h-v-job", cut, JudgeOptions{}); r.Passed || r.Status != ReportIncomplete {
			t.Errorf("a cut_short attempt reads %s", r.Status)
		}
	})

	t.Run("h-v-profiles", func(t *testing.T) {
		t.Parallel()
		reg := sideAJudges()
		base := func() jobj { return judgeRunOf("h-v-profiles") }
		checkJudgeRows(t, reg, "h-v-profiles", base, JudgeOptions{}, []judgeRow{
			{"an axis left out", refused(), func(m jobj) { delete(phaseOf(m, 0)["offered"].(jobj), "roles_held") }},
			{"two axes coupled", fails("profiles.independent-offer"), func(m jobj) {
				offered := phaseOf(m, 0)["offered"].(jobj)
				offered["roles_held"] = offered["roles_held"].(float64) * 2
			}},
			{"no burst offered", fails("profiles.burst", "profiles.independent-offer"), func(m jobj) { phaseOf(m, 1)["offered"].(jobj)["burst"] = 0.0 }},
			{"no question-map requests", fails("profiles.question-map", "profiles.independent-offer"), func(m jobj) {
				phaseOf(m, 1)["offered"].(jobj)["question_map_per_s"] = 0.0
			}},
			{"GitHub arrival minute absent", fails("profiles.independent-offer"), func(m jobj) {
				delete(phaseOf(m, 0)["offered"].(jobj), "github_busiest_minute")
			}},
			{"GitHub arrival minute replaced by stored burst", fails("profiles.independent-offer"), func(m jobj) {
				offered := phaseOf(m, 0)["offered"].(jobj)
				offered["github_busiest_minute"] = offered["burst"]
			}},
			{"independent service mean missed", fails("profiles.independent-offer"), func(m jobj) {
				phaseOf(m, 0)["offered"].(jobj)["recipients_per_message_by_kind"].(jobj)[RecipientServiceDurable] = 3.5
			}},
		})
		for _, tc := range []struct {
			name   string
			want   map[string]ClauseStatus
			change func(pf *ProfilesFile)
		}{
			{"ten times by five", fails("profiles.ten-times"), func(pf *ProfilesFile) { pf.Rules.TenTimes.Multiplier = 5 }},
			{"recipients not kept", fails("profiles.recipient-distribution"), func(pf *ProfilesFile) { pf.Rules.TenTimes.Keep = []string{"topics_per_session"} }},
			{"topics not kept", fails("profiles.topic-distribution"), func(pf *ProfilesFile) { pf.Rules.TenTimes.Keep = []string{"recipients_per_message_by_kind"} }},
			{"fanout on another axis", fails("profiles.stress-fanout"), func(pf *ProfilesFile) {
				pf.Rules.Stress["fanout"] = StressRule{Axis: "live_sessions", Multiplier: 2}
			}},
			{"topics on another axis", fails("profiles.stress-topics"), func(pf *ProfilesFile) {
				pf.Rules.Stress["topics"] = StressRule{Axis: "live_sessions", Multiplier: 2}
			}},
			{"independent service target changed", fails("profiles.compare", "profiles.independent-offer"), func(pf *ProfilesFile) {
				for i := range pf.Versions {
					pf.Versions[i].Axes.RecipientsPerMessageByKind.ServiceMean.Value *= 2
				}
			}},
			{"GitHub arrival minute target changed", fails("profiles.compare", "profiles.independent-offer"), func(pf *ProfilesFile) {
				for i := range pf.Versions {
					pf.Versions[i].Axes.WebhookDeliveriesPerS.GitHubBusiestMinute.Value *= 2
				}
			}},
		} {
			changed, err := CommittedProfiles()
			if err != nil {
				t.Fatal(err)
			}
			tc.change(changed)
			r := judgeOK(t, reg, "h-v-profiles", base(), JudgeOptions{Profiles: changed})
			if r.Passed {
				t.Errorf("h-v-profiles %s: passes", tc.name)
			}
			for _, v := range r.Clauses {
				want, ok := tc.want[v.ID]
				if !ok {
					want = ClausePass
				}
				if v.Status != want {
					t.Errorf("h-v-profiles %s: %s reads %s (%s), want %s", tc.name, v.ID, v.Status, v.Detail, want)
				}
			}
		}
	})

	t.Run("h-v-events", func(t *testing.T) {
		t.Parallel()
		base := func() jobj { return judgeRunOf("h-v-events") }
		record := func(m jobj, event string) jobj { return first(m["events"].(jobj)[event]) }
		events, _ := CheckClauseManifest("h-v-events")
		r := judgeOK(t, sideAJudges(), "h-v-events", base(), JudgeOptions{})
		if r.Passed || r.Status != ReportIncomplete || !holdsEachRequiredClause(r) {
			t.Fatalf("side A alone reads %s passed=%v (%s) with the clauses %v", r.Status, r.Passed, r.Error, reportIDs(r))
		}
		for _, v := range r.Clauses {
			c, _ := events.Clause(v.ID)
			switch {
			case c.Side == SideA && v.Status != ClausePass:
				t.Errorf("side A's %s reads %s (%s)", v.ID, v.Status, v.Detail)
			case c.Side == SideB && (v.Status != ClauseIncomplete || !strings.Contains(v.Detail, "side B")):
				t.Errorf("side B's %s reads %s (%s) with no side B judge", v.ID, v.Status, v.Detail)
			}
		}

		withB := func(status ClauseStatus) *judgeRegistry {
			reg := sideAJudges()
			reg.addCheck("h-v-events", SideB, passingJudge(events, SideB, "", status))
			return reg
		}
		incomplete := func(id string) map[string]ClauseStatus { return map[string]ClauseStatus{id: ClauseIncomplete} }
		checkJudgeRows(t, withB(ClausePass), "h-v-events", base, JudgeOptions{}, []judgeRow{
			{"nothing stored", fails("events.counts"), func(m jobj) { countsOf(m)["stored"] = 0 }},
			{"the listener's own wakes of the sessions that the events took away", nil, func(m jobj) {
				storeMore(m, "legion", bus.LegionWakeTopic, phaseOf(m, 0)["load"].(jobj)["stored_by_family"].(jobj)["legion"].(jobj)["stored"].(float64))
			}},
			{"a family that the profile does not hold", nil, func(m jobj) {
				storeMore(m, "envoy_takeover", bus.TakeoverSubject("made-role", "made-holder", "1"), 2)
			}},
			{"a family offered at a rate that its stored messages do not show", fails("events.counts"), func(m jobj) {
				families := phaseOf(m, 0)["offered"].(jobj)["stored_per_s_by_family"].(jobj)
				families["legion"] = families["legion"].(float64) * 1.1
			}},
			{"a stored message counted in another family than its subject's", fails("events.counts"), func(m jobj) {
				families := phaseOf(m, 0)["load"].(jobj)["stored_by_family"].(jobj)
				for family, more := range map[string]float64{"legion": 1, "github": -1} {
					stores := families[family].(jobj)
					stores["stored"] = stores["stored"].(float64) + more
				}
			}},
			{"one webhook refused that no event explains", fails("events.refusals"), func(m jobj) { refuseWebhooks(phaseOf(m, 0), "unexplained", 1) }},
			{"a quarter of the webhooks refused with an event to explain it", fails("events.counts"), func(m jobj) { refuseWebhooks(phaseOf(m, 0), "explained", 301) }},
			{"a missed consumer sample", fails("events.consumer-reads", "events.refusals"), func(m jobj) { m["consumer_reads"].(jobj)["missed"] = 1 }},
			{"three quarters of the webhooks sent", fails("events.counts"), func(m jobj) { sendWebhooks(phaseOf(m, 0), 0.75) }},
			{"no time the stream accepts again", fails("events.timings"), func(m jobj) { record(m, "kill_nats_server")["stream_accepts_again_ms"] = nil }},
			{"no time the killed server serves again", fails("events.timings"), func(m jobj) { record(m, "kill_nats_server")["server_serves_again_ms"] = nil }},
			{"a revoked session with a later message than its last one", fails("events.timings"), func(m jobj) {
				last := first(record(m, "revoke_credential")["sessions"])["last_message_by_path"].(jobj)
				last["topic"] = madeJSON[time.Time](last["topic"]).Add(-time.Second)
			}},
			{"a stored message the harness could not read", fails("events.counts"), func(m jobj) { phaseOf(m, 0)["unreadable_messages"] = 1 }},
			{"a named event with no record", fails("events.timings"), func(m jobj) { delete(m["events"].(jobj), "reconnect_all") }},
			{"consumers read each 30 seconds", fails("events.consumer-reads"), func(m jobj) { m["consumer_reads"].(jobj)["interval_s"] = 30 }},
			{"consumers read 13 seconds apart", fails("events.consumer-reads"), func(m jobj) { m["consumer_reads"].(jobj)["max_gap_s"] = 13 }},
			{"consumers read 11 seconds apart", nil, func(m jobj) { m["consumer_reads"].(jobj)["max_gap_s"] = 11 }},
			{"no time between consumer reads", refused(), func(m jobj) { delete(m["consumer_reads"].(jobj), "max_gap_s") }},
			{"consumer reads that began after the phase", fails("events.consumer-reads"), func(m jobj) {
				m["consumer_reads"].(jobj)["first_at"] = phaseOf(m, 0)["ramp_end_at"]
			}},
			{"a scheduled event that its phase and its records lost", fails("events.counts", "events.timings"), func(m jobj) { withoutEvidenceOf(m, "kill_nats_server") }},
			{"an event scheduled twice and made once", fails("events.counts", "events.timings"), func(m jobj) { scheduleEvents(m, "clean_stop") }},
			{"an event recorded in another phase than its own", fails("events.timings"), func(m jobj) { record(m, "kill_nats_server")["phase"] = "another" }},
			{"no stream bytes", fails("events.stream-bytes"), func(m jobj) { phaseOf(m, 0)["stream_bytes_per_delivered"] = nil }},
			{"stream bytes that are not what the consumers read", fails("events.stream-bytes"), func(m jobj) { phaseOf(m, 0)["stream_bytes_read"] = 12345 }},
			{"stream bytes from reads that end before the phase", fails("events.stream-bytes"), func(m jobj) {
				phaseOf(m, 0)["stream_reads_through_at"] = phaseOf(m, 0)["ramp_end_at"]
			}},
			{"no key-value rate", fails("events.kv-rate"), func(m jobj) { phaseOf(m, 0)["kv_writes_per_s"] = jobj{} }},
			{"the harness unmeasured", fails("events.resources"), func(m jobj) { withoutProcess(m, "harness") }},
			{"a loss with no fault", fails("events.no-loss"), func(m jobj) { unreceived(m, "lost_deliveries", "lost") }},
			{"a loss that the record counts and does not name", fails("events.counts", "events.no-loss"), func(m jobj) {
				countsOf(m)["lost"] = 1
				oneFewerDelivered(m)
			}},
			{"a delivery no outcome holds", fails("events.counts", "events.no-loss"), func(m jobj) { oneFewerDelivered(m) }},
			{"a delivery stored while its session's follow changed", nil, func(m jobj) { maps.Copy(m, servingChecks(madeUndecided().jobj(), "h-v-events")) }},
			{"an undecided delivery that nothing shows undecided", map[string]ClauseStatus{"events.counts": ClauseFail, "events.no-loss": ClauseIncomplete}, func(m jobj) {
				unreceived(m, "undecided_deliveries", "undecided")
			}},
			{"an owed count with no settle", incomplete("events.no-loss"), func(m jobj) {
				unreceived(m, "lost_deliveries", "lost")
				phaseOf(m, 0)["settled_at"] = nil
			}},
			{"no loss with no settle", incomplete("events.no-loss"), func(m jobj) { phaseOf(m, 0)["settled_at"] = nil }},
		})

		dropped := func() jobj { return madeDrop(1545, 16).jobj() }
		fault := func(m jobj) jobj { return first(m["faults"].(jobj)["drop_after_storage"]) }
		checkJudgeRows(t, sideAJudges(), "h-v-event-faults", dropped, JudgeOptions{}, []judgeRow{
			{"collateral loss inside the count and the band", nil, func(m jobj) {
				maps.Copy(m, madeDropBeside(1545, 16, 1).jobj())
			}},
			{"a log-only drop", map[string]ClauseStatus{"events.drop": ClauseIncomplete, "events.counts": ClauseFail}, func(m jobj) {
				phaseOf(m, 0)["lost_deliveries"], countsOf(m)["lost"] = []any{}, 0
			}},
			{"a drop without injector records", incomplete("events.drop"), func(m jobj) { fault(m)["discard_records"] = []any{} }},
			{"a drop without a successful ack send", incomplete("events.drop"), func(m jobj) {
				discard := first(fault(m)["discard_records"])
				discard["ack_sent"], discard["error"] = false, "ack failed"
			}},
			{"a drop of each fiftieth delivery", incomplete("events.drop"), func(m jobj) { fault(m)["every"] = 50 }},
			{"a planted drop that shows no loss", map[string]ClauseStatus{"events.drop": ClausePass}, func(m jobj) {
				c := madeDrop(1545, 16)
				c.phases[0].LostDeliveries = []LostDelivery{}
				c.phases[0].count(len(c.phases[0].Frames))
				maps.Copy(m, c.jobj())
				fault(m)["discard_records"] = []any{}
			}},
		})
		if r := judgeOK(t, sideAJudges(), "h-v-event-faults", dropped(), JudgeOptions{}); !slices.Equal(r.ExpectFail, []string{"events.drop"}) || statusOf(r, "events.drop") != ClauseFail {
			t.Errorf("the drop control reads %s (%s), expect_fail %v", r.Status, r.Error, r.ExpectFail)
		}

		if r := judgeOK(t, sideAJudges(), "h-v-event-faults", madeCountAtSend(2).jobj(), JudgeOptions{}); !r.Passed || !r.MustPass || statusOf(r, "events.count-at-send") != ClausePass {
			t.Errorf("the count_at_send run reads %s (%s)\n%s", r.Status, r.Error, verdictText(r))
		}
		failingB := sideAJudges()
		failingB.addCheck("h-v-events", SideB, func(_ context.Context, in *JudgeInput) ([]ClauseVerdict, error) {
			var out []ClauseVerdict
			for _, id := range in.Required {
				if c, _ := events.Clause(id); c.Side == SideB {
					status := ClausePass
					if id == "events.receipts" || id == "events.excess" {
						status = ClauseFail
					}
					out = append(out, ClauseVerdict{ID: id, Status: status, Detail: "test verdict", issues: []string{"test verdict"}})
				}
			}
			return out, nil
		})
		failingB.faults = map[string]map[string]controlFault{"runs/h-v-events-count-at-send.yaml": {"events.receipts": shows("^test verdict$"), "events.excess": shows("^test verdict$")}}
		countAtSend := expectingFailures(servingChecks(madeCountAtSend(2).jobj(), "h-v-events"), "events.receipts", "events.excess")
		if r := judgeOK(t, failingB, "h-v-events", countAtSend, JudgeOptions{}); !r.Passed || statusOf(r, "events.count-at-send") != ClausePass {
			t.Errorf("the count-at-send control reads %s (%s)\n%s", r.Status, r.Error, verdictText(r))
		}

		if r := judgeOK(t, withB(ClausePass), "h-v-events", expectingFailures(base(), "events.drop"), JudgeOptions{}); r.Passed || !strings.Contains(r.Error, "expected failure did not fail: events.drop") {
			t.Errorf("a run that expects a drop it does not plant reads %s (%s)", r.Status, r.Error)
		}
		other := dropped()
		countsOf(other)["stored"] = 0
		if r := judgeOK(t, sideAJudges(), "h-v-event-faults", other, JudgeOptions{}); r.Passed || !strings.Contains(r.Error, "unexpected failure: events.counts") {
			t.Errorf("a drop control with another failure reads %s (%s)", r.Status, r.Error)
		}
		shared := func(expect ...string) jobj {
			return expectingFailures(servingChecks(dropped(), "h-v-events", "h-v-job"), expect...)
		}
		if r := judgeOK(t, sideAJudges(), "h-v-job", shared("events.drop"), JudgeOptions{}); !r.Passed || len(r.ExpectFail) != 0 {
			t.Errorf("h-v-job of a run that expects h-v-events' events.drop reads %s (%s), expect_fail %v\n%s", r.Status, r.Error, r.ExpectFail, verdictText(r))
		}
		if r := judgeOK(t, withB(ClausePass), "h-v-events", shared("events.drop"), JudgeOptions{}); !r.Passed || !slices.Equal(r.ExpectFail, []string{"events.drop"}) {
			t.Errorf("h-v-events of a run that serves h-v-job too reads %s (%s), expect_fail %v", r.Status, r.Error, r.ExpectFail)
		}

		if r := judgeOK(t, withB(ClauseNotAvailable), "h-v-events", base(), JudgeOptions{}); r.Passed || r.Status != ReportFail {
			t.Errorf("not_available in a normal run reads %s (%s)", r.Status, r.Error)
		}
		baseline := runningVariant(beforeCounters(base()), VariantPreCounterBaseline)
		if r := judgeOK(t, withB(ClauseNotAvailable), "h-v-events", baseline, JudgeOptions{}); r.Passed || r.Status != ReportNotAvailable {
			t.Errorf("a pre_counter_baseline record reads %s passed=%v (%s)", r.Status, r.Passed, r.Error)
		}
		if r := judgeOK(t, withB(ClausePass), "h-v-events", baseline, JudgeOptions{}); r.Passed || statusOf(r, "events.receipts") != ClauseFail {
			t.Errorf("a pre_counter_baseline record whose receipts pass reads %s, events.receipts %s", r.Status, statusOf(r, "events.receipts"))
		}

		if r := judgeOK(t, sideAJudges(), "h-v-event-faults", madeEvents().jobj(), JudgeOptions{}); !r.Passed || r.Status != ReportPass || !holdsEachRequiredClause(r) {
			t.Errorf("h-v-event-faults from side A alone reads %s passed=%v with the clauses %v (%s)\n%s", r.Status, r.Passed, reportIDs(r), r.Error, verdictText(r))
		}
		explained := madeEvents().jobj()
		refuseWebhooks(phaseOf(explained, 0), "explained", 1)
		if r := judgeOK(t, sideAJudges(), "h-v-event-faults", explained, JudgeOptions{}); !r.Passed {
			t.Errorf("a run with one refusal that an event explains reads %s (%s)\n%s", r.Status, r.Error, verdictText(r))
		}
	})

	t.Run("h-v-memory", func(t *testing.T) {
		t.Parallel()
		server := func(m jobj, step, i int) jobj {
			return m["steps"].([]any)[step].(jobj)["servers"].([]any)[i].(jobj)
		}
		debug1 := func(m jobj, step, i int) jobj { return server(m, step, i)["heap_debug1"].(jobj) }
		groups := func(m jobj, n int) {
			read := server(m, 5, 2)["raftz_accounts"].([]any)[0].(jobj)
			restate(m, read["read"].(jobj)["object"].(jobj), made(madeServer{groups: n}.answer("/raftz?acc="+AccountENVOY)))
			read["groups"] = n
		}
		raw := capturedBytes(t, "nats/heap-debug1.txt")
		cut, _, _ := bytes.Cut(raw, []byte("# runtime.MemStats"))
		gcsys := bytes.Replace(raw, []byte("# GCSys = "), []byte("# GCSys = 1"), 1)
		base := func() jobj {
			m := judgeRunOf("h-v-memory")
			store := maps.Clone(m[judgeTestStoreKey].(judgeTestStore))
			store["cut.txt"], store["gcsys.txt"] = cut, gcsys
			m[judgeTestStoreKey] = store
			return m
		}
		few := base()
		refuseWebhooks(phaseOf(few, 4), "unexplained", 20)
		refuseWebhooks(phaseOf(few, 5), "unexplained", 20)
		if r := judgeOK(t, sideAJudges(), "h-v-memory", few, JudgeOptions{}); !r.Passed {
			t.Errorf("a stepped run with a few refusals in two steps reads %s (%s)\n%s", r.Status, r.Error, verdictText(r))
		}
		unstored := base()
		delete(unstored, judgeTestStoreKey)
		if r := judgeOK(t, sideAJudges(), "h-v-memory", unstored, JudgeOptions{}); statusOf(r, "memory.memstats") != ClauseFail {
			t.Errorf("a record judged with no storage to read its debug=1 files from reads memory.memstats %s\n%s", statusOf(r, "memory.memstats"), verdictText(r))
		}
		checkJudgeRows(t, sideAJudges(), "h-v-memory", base, JudgeOptions{}, []judgeRow{
			{"four load points", fails("memory.points", "memory.complete"), func(m jobj) { m["steps"] = m["steps"].([]any)[:4] }},
			{"two of six steps sent three quarters of their webhooks", fails("memory.points"), func(m jobj) {
				sendWebhooks(phaseOf(m, 4), 0.75)
				sendWebhooks(phaseOf(m, 5), 0.75)
			}},
			{"two of six steps with a quarter of their webhooks refused", fails("memory.points"), func(m jobj) {
				refuseWebhooks(phaseOf(m, 4), "unexplained", 301)
				refuseWebhooks(phaseOf(m, 5), "unexplained", 301)
			}},
			{"two of six steps with no planned load", fails("memory.points"), func(m jobj) {
				phaseOf(m, 4)["load"].(jobj)["steady"], phaseOf(m, 5)["load"].(jobj)["steady"] = jobj{}, jobj{}
			}},
			{"the one-times step sent three quarters of its webhooks", fails("memory.points"), func(m jobj) { sendWebhooks(phaseOf(m, 0), 0.75) }},
			{"the ten-times step sent three quarters of its webhooks", fails("memory.points"), func(m jobj) { sendWebhooks(phaseOf(m, 5), 0.75) }},
			{"a middle step sent three quarters of its webhooks", nil, func(m jobj) { sendWebhooks(phaseOf(m, 2), 0.75) }},
			{"a ten-times step whose load leaves out one axis", fails("memory.points"), func(m jobj) {
				delete(phaseOf(m, 5)["load"].(jobj)["steady"].(jobj), "webhook_deliveries_per_s/github/push")
			}},
			{"a ten-times step whose load holds no family", fails("memory.points"), func(m jobj) { phaseOf(m, 5)["load"].(jobj)["stored_by_family"] = jobj{} }},
			{"a ten-times step that offered half of its webhooks", fails("memory.points"), func(m jobj) {
				pushes := phaseOf(m, 5)["offered"].(jobj)["webhook_deliveries_per_s"].(jobj)["github"].(jobj)
				pushes["push"] = pushes["push"].(float64) / 2
			}},
			{"a middle step whose load leaves out one axis", nil, func(m jobj) {
				delete(phaseOf(m, 2)["load"].(jobj)["steady"].(jobj), "webhook_deliveries_per_s/github/push")
			}},
			{"no memory.current value", fails("memory.complete"), func(m jobj) { server(m, 0, 0)["memory_current_bytes"] = nil }},
			{"a start six seconds late", fails("memory.window"), func(m jobj) {
				sv := server(m, 2, 1)
				for _, name := range []string{"heap_profile", "heap_debug1", "varz", "raftz", "memory_current", "memory_stat"} {
					read := sv[name].(jobj)
					read["started_at"], read["completed_at"] = stepReadAt(m, 2, 6*time.Second), stepReadAt(m, 2, 7*time.Second)
				}
				sv["jsz_pages"] = []any{madeRead("jsz-page-0.json", stepReadAt(m, 2, 6*time.Second))}
			}},
			{"reads 5.001 seconds apart that the run marks within 5", fails("memory.window"), func(m jobj) {
				server(m, 2, 1)["raftz"] = madeRead("raftz", stepReadAt(m, 2, 4*time.Second+time.Millisecond))
			}},
			{"reads 5 seconds apart", nil, func(m jobj) {
				read, at := server(m, 2, 1)["raftz"].(jobj), stepReadAt(m, 2, 5*time.Second)
				step := m["steps"].([]any)[2].(jobj)
				spans := step["collection"].(jobj)
				read["completed_at"], step["ended_at"], spans["latest_completion"], spans["span_s"] = at, at, at, 5
			}},
			{"the default heap profile is the debug=1 one", fails("memory.heap-default"), func(m jobj) {
				sv := server(m, 0, 2)
				sv["heap_profile"] = sv["heap_debug1"]
			}},
			{"Raft groups of the system account alone", fails("memory.raft-groups"), func(m jobj) { server(m, 0, 0)["raftz_accounts"] = []any{} }},
			{"no Raft group of the streams' account", fails("memory.raft-groups"), func(m jobj) {
				server(m, 5, 2)["raftz_accounts"].([]any)[0].(jobj)["groups"] = 0
			}},
			{"a fortieth of the Raft groups not listed", fails("memory.raft-groups"), func(m jobj) {
				groups(m, 487)
			}},
			{"a few Raft groups that came between the two reads", nil, func(m jobj) {
				groups(m, 505)
			}},
			{"an account's Raft read six seconds late", fails("memory.window"), func(m jobj) {
				server(m, 2, 1)["raftz_accounts"].([]any)[0].(jobj)["read"] = madeRead("raftz-ENVOY.json", stepReadAt(m, 2, 6*time.Second))
			}},
			{"no MemStats in the record", fails("memory.memstats"), func(m jobj) {
				sv := server(m, 3, 0)
				sv["memstats"], sv["memstats_sum_holds"] = nil, nil
			}},
			{"GCSys changed in the record", fails("memory.memstats"), func(m jobj) {
				sv := server(m, 4, 1)
				stats := sv["memstats"].(jobj)
				stats["gc_sys"] = stats["gc_sys"].(float64) + 1
				sv["memstats_sum_holds"] = false
			}},
			{"GCSys and Sys changed alike in the record", fails("memory.memstats"), func(m jobj) {
				sv := server(m, 4, 1)
				stats := sv["memstats"].(jobj)
				stats["gc_sys"], stats["sys"] = stats["gc_sys"].(float64)+1, stats["sys"].(float64)+1
			}},
			{"the section cut from the stored debug=1 file", fails("memory.memstats"), func(m jobj) { debug1(m, 3, 0)["object"] = judgeStored("cut.txt", cut) }},
			{"GCSys changed in the stored debug=1 file", fails("memory.memstats"), func(m jobj) { debug1(m, 4, 1)["object"] = judgeStored("gcsys.txt", gcsys) }},
			{"no stored debug=1 file", fails("memory.memstats"), func(m jobj) { debug1(m, 0, 2)["object"].(jobj)["object"] = "lost.txt" }},
			{"a stored debug=1 file of other bytes", fails("memory.memstats"), func(m jobj) { debug1(m, 5, 0)["object"].(jobj)["sha256"] = jsha('e') }},
			{"an advisory subscriber", fails("memory.no-audit"), func(m jobj) {
				server(m, 1, 0)["advisory_subscribers"].([]any)[0].(jobj)["subscriptions"] = 1
			}},
			{"reads marked as the audit run's", fails("memory.no-audit"), func(m jobj) {
				m["steps"].([]any)[5].(jobj)["including_audit_advisories"] = true
			}},
			{"no fetch latency", fails("memory.latencies"), func(m jobj) { m["steps"].([]any)[0].(jobj)["fetch"] = jlatency(0) }},
		})
	})

	t.Run("h-v-api-audit", func(t *testing.T) {
		t.Parallel()
		reg := sideAJudges()
		base := func() jobj { return judgeRunOf("h-v-api-audit") }
		audit := func(m jobj) jobj { return m["audit"].(jobj) }
		step := func(m jobj, i int) jobj { return audit(m)["steps"].([]any)[i].(jobj) }
		tallies := func(s jobj, servers []int) {
			sum := 0
			byServer := jobj{}
			for j, n := range servers {
				sum += n
				s["servers"].([]any)[j].(jobj)["advisories"], byServer[jobServers[j]] = n, n
			}
			tally := s["tally"].(jobj)
			clients, programs, rest := jobj{}, tally["by_program"].(jobj), sum
			for i, instance := range slices.Sorted(maps.Keys(programs)) {
				for client := range programs[instance].(jobj) {
					calls := rest / (len(programs) - i)
					clients[client], programs[instance], rest = calls, jobj{client: calls}, rest-calls
				}
			}
			s["advisories"], tally["by_server"], tally["by_client"], tally["by_operation"], tally["by_account"] = sum, byServer, clients, jobj{"STREAM.INFO": sum}, jobj{AccountENVOY: sum}
		}
		// compared works out again what the audit says of its totals.
		compared := func(m jobj) {
			for i := range audit(m)["steps"].([]any) {
				s := madeJSON[AuditStepRecord](step(m, i))
				s.Failures = []FailureRecord{}
				s.checkTotals()
				audit(m)["steps"].([]any)[i] = madeJSON[jobj](s)
			}
			w, failures := madeJSON[AuditWholeRun](audit(m)["whole_run"]), []FailureRecord{}
			w.DifferenceRatio = auditRatio(w.Advisories, w.APITotalDelta)
			if w.WithinTolerance = *w.DifferenceRatio <= auditWholeRunTolerance; !w.WithinTolerance {
				failures = append(failures, w.failure())
			}
			audit(m)["whole_run"], audit(m)["failures"] = madeJSON[jobj](w), madeJSON[[]any](failures)
			rewriteObject(m, audit(m)["subjects"].(jobj), map[string]int64{"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS": w.Advisories})
		}
		holds := func(m jobj, i int, advisories, calls [3]int) {
			s := step(m, i)
			called := 0
			for j, server := range s["servers"].([]any) {
				sv := server.(jobj)
				sv["api_total_delta"] = calls[j]
				total := sv["first"].(jobj)["api_total"].(float64) + float64(calls[j])
				sv["second"].(jobj)["api_total"] = total
				varz := sv["second"].(jobj)["read"].(jobj)["object"].(jobj)
				answer := madeJSON[VarzSnapshot](json.RawMessage(m[judgeTestStoreKey].(judgeTestStore)[varz["object"].(string)]))
				answer.JetStream.Stats.API.Total = uint64(total)
				restate(m, varz, workloadRaw(answer))
				called += calls[j]
			}
			s["api_total_delta"] = called
			tallies(s, advisories[:])
		}
		runs := func(m jobj, advisories int) {
			for i := range 2 {
				tallies(step(m, i), []int{1000, 1000, 900})
			}
			audit(m)["whole_run"].(jobj)["advisories"] = advisories
		}
		program := func(m jobj) jobj { return m["programs"].([]any)[0].(jobj) }
		checkJudgeRows(t, reg, "h-v-api-audit", base, JudgeOptions{}, []judgeRow{
			{"a step that sent three quarters of its webhooks", fails("audit.same-schedule"), func(m jobj) { sendWebhooks(phaseOf(m, 5), 0.75) }},
			{"a step not tallied", fails("audit.same-schedule"), func(m jobj) { audit(m)["steps"] = audit(m)["steps"].([]any)[:5] }},
			{"varz before subsz lists the connection", fails("audit.readiness"), func(m jobj) {
				audit(m)["readiness"].([]any)[2].(jobj)["listed"] = false
			}},
			{"a connection moved", fails("audit.pinned"), func(m jobj) { audit(m)["connections"].([]any)[2].(jobj)["server_id"] = "NOTHER" }},
			{"a busy first read", fails("audit.quiet"), func(m jobj) { audit(m)["quiet_point"].([]any)[1].(jobj)["api_inflight"] = 3 }},
			{"the harness's own consumer started before a first read", fails("audit.quiet"), func(m jobj) { audit(m)["stream_consumer_started_at"] = madeAt(5 * time.Second) }},
			{"no start of the harness's own consumer", fails("audit.quiet"), func(m jobj) { audit(m)["stream_consumer_started_at"] = nil }},
			{"drain reads three seconds apart", fails("audit.drain"), func(m jobj) {
				reads := audit(m)["drain"].([]any)[0].(jobj)["equal_reads"].([]any)
				reads[1].(jobj)["now"] = made(time.Parse(time.RFC3339Nano, reads[0].(jobj)["now"].(string))).Add(3 * time.Second)
			}},
			{"no marker", fails("audit.marker"), func(m jobj) { audit(m)["drain"].([]any)[1].(jobj)["marker"].(jobj)["received_at"] = nil }},
			{"no accounts without JetStream apart", refused(), func(m jobj) { delete(step(m, 0)["tally"].(jobj), "no_jetstream_accounts") }},
			{"an unknown client", fails("audit.programs"), func(m jobj) {
				tally := step(m, 1)["tally"].(jobj)
				clients := tally["by_client"].(jobj)
				client := slices.Min(slices.Collect(maps.Keys(clients)))
				clients["mystery"] = clients[client]
				delete(clients, client)
			}},
			{"calls under a name no server lists for their program", fails("audit.programs"), func(m jobj) { program(m)["connection_names"] = jlist("envoy-role-lane") }},
			{"a program no server lists a connection of", fails("audit.programs"), func(m jobj) { program(m)["connection_names"] = []any{} }},
			{"calls of a program the record lacks", fails("audit.quiet", "audit.programs"), func(m jobj) { program(m)["instance_id"] = "machine-9-a" }},
			{"a program whose calls no step tallies", fails("audit.programs"), func(m jobj) {
				for i := range 6 {
					step(m, i)["tally"].(jobj)["by_program"] = jobj{}
				}
			}},
			{"a step with no tally by program", refused(), func(m jobj) { delete(step(m, 3)["tally"].(jobj), "by_program") }},
			{"a NEXT pull", fails("audit.no-next"), func(m jobj) { step(m, 2)["tally"].(jobj)["next_pulls"] = 5 }},
			{"1,999 advisories that the run marks as its minimum", fails("audit.step-volume"), func(m jobj) {
				holds(m, 3, [3]int{1000, 999, 0}, [3]int{1000, 999, 0})
			}},
			{"2,000 advisories", nil, func(m jobj) { holds(m, 3, [3]int{1000, 1000, 0}, [3]int{1000, 1000, 0}) }},
			{"the busiest server counted twice", fails("audit.step-total"), func(m jobj) {
				s := step(m, 4)
				sv := s["servers"].([]any)[0].(jobj)
				sv["second"].(jobj)["api_total"], sv["api_total_delta"] = 4*1000+2000, 2000
				s["api_total_delta"] = 4000
			}},
			{"a step 5.03% apart that the run marks within its tolerance", fails("audit.step-total"), func(m jobj) {
				holds(m, 4, [3]int{950, 950, 949}, [3]int{1000, 1000, 1000})
			}},
			{"a step 5% apart", nil, func(m jobj) {
				holds(m, 4, [3]int{950, 950, 950}, [3]int{1000, 1000, 1000})
				compared(m)
			}},
			{"a whole run 1.006% apart that the run marks within its tolerance", fails("audit.whole-total"), func(m jobj) { runs(m, 17819) }},
			{"a whole run 1% apart", nil, func(m jobj) {
				runs(m, 17820)
				compared(m)
			}},
			{"a whole run of fewer advisories than its steps", fails("audit.whole-total"), func(m jobj) { audit(m)["whole_run"].(jobj)["advisories"] = 17900 }},
			{"a dropped advisory", fails("audit.no-drop"), func(m jobj) { audit(m)["connections"].([]any)[0].(jobj)["dropped"] = 3 }},
			{"every advisory dropped, as the pending limit's control", fails("audit.step-volume", "audit.step-total", "audit.whole-total", "audit.no-drop"), func(m jobj) {
				for i := range 6 {
					s := step(m, i)
					tallies(s, []int{0, 0, 0})
					s["failures"] = []any{jobj{"kind": auditFailVolume, "detail": "planted"}, jobj{"kind": auditFailTotal, "detail": "planted"}, jobj{"kind": auditFailDropped, "detail": "planted"}}
					for _, by := range []string{"by_operation", "by_client", "by_program", "by_account"} {
						s["tally"].(jobj)[by] = jobj{}
					}
				}
				audit(m)["connections"].([]any)[0].(jobj)["dropped"] = 18000
				audit(m)["whole_run"].(jobj)["advisories"] = 0
			}},
			{"reads not marked as the audit run's", fails("audit.cost-reads"), func(m jobj) {
				m["steps"].([]any)[0].(jobj)["including_audit_advisories"] = false
			}},
		})
		var failures []judgeRow
		kinds := map[string]string{
			auditFailReadiness: "audit.readiness", auditFailQuiet: "audit.quiet", auditFailRead: "audit.step-total", auditFailVolume: "audit.step-volume",
			auditFailTotal: "audit.step-total", auditFailNextPull: "audit.no-next", auditFailUnknownClient: "audit.programs",
			auditFailUnknownSubject: "audit.dimensions", auditFailUnparsed: "audit.no-drop", auditFailDropped: "audit.no-drop",
			auditFailDisconnected: "audit.pinned", auditFailSubscriptions: "audit.pinned", auditFailConnection: "audit.pinned",
			auditFailShutdown: "audit.drain", auditFailDrain: "audit.drain", auditFailSystemVarz: "audit.drain",
			auditFailMarker: "audit.marker", auditFailWholeRun: "audit.whole-total", "audit-kind-the-judge-lacks": "audit.no-drop",
		}
		for _, kind := range slices.Sorted(maps.Keys(kinds)) {
			planted := []any{jobj{"kind": kind, "detail": "planted"}}
			failures = append(failures,
				judgeRow{"the tally failed by " + kind, fails(kinds[kind]), func(m jobj) { audit(m)["failures"] = planted }},
				judgeRow{"a step failed by " + kind, fails(kinds[kind]), func(m jobj) { step(m, 2)["failures"] = planted }})
		}
		checkJudgeRows(t, reg, "h-v-api-audit", base, JudgeOptions{}, append(failures,
			judgeRow{"no list of the tally's failures", refused(), func(m jobj) { delete(audit(m), "failures") }},
			judgeRow{"no list of a step's failures", refused(), func(m jobj) { delete(step(m, 4), "failures") }},
			judgeRow{"a message that does not read", fails("audit.no-drop"), func(m jobj) { audit(m)["connections"].([]any)[1].(jobj)["unparsed"] = 1 }}))

		tenth := expectingFailures(base(), "audit.step-total", "audit.whole-total")
		for i := range 6 {
			tallies(step(tenth, i), []int{900, 900, 900})
		}
		audit(tenth)["whole_run"].(jobj)["advisories"] = 16200
		compared(tenth)
		control := sideAJudges()
		control.faults = map[string]map[string]controlFault{"runs/h-v-api-audit.yaml": controlFaults["runs/controls/audit-tenth-left-out.yaml"]}
		if r := judgeOK(t, control, "h-v-api-audit", tenth, JudgeOptions{}); !r.Passed {
			t.Errorf("the tenth-left-out control reads %s (%s)\n%s", r.Status, r.Error, verdictText(r))
		}
	})

	t.Run("h-v-replay", func(t *testing.T) {
		t.Parallel()
		reg := sideAJudges()
		base := func() jobj { return judgeRunOf("h-v-replay") }
		replay := func(m jobj) jobj { return m["replay"].(jobj) }
		answer := func(m jobj, foreign bool, status any, outcome string) {
			by := replay(m)["answers"].(jobj)["by_status"].(jobj)
			answered := false
			rewriteDeliveries(m, func(row jobj) bool {
				if row["foreign_secret"] != foreign || answered {
					return true
				}
				answered = true
				was, _ := row["status"].(float64)
				from, to := fmt.Sprint(was), outcome
				if status != nil {
					to = fmt.Sprint(status)
				}
				before, _ := by[from].(float64)
				after, _ := by[to].(float64)
				by[from], by[to] = before-1, after+1
				if before == 1 {
					delete(by, from)
				}
				row["status"], row["outcome"] = status, outcome
				return true
			})
		}
		checkJudgeRows(t, reg, "h-v-replay", base, JudgeOptions{}, []judgeRow{
			{"a staged file unchecked", fails("replay.corpus"), func(m jobj) { replay(m)["corpus"].(jobj)["files_verified"] = false }},
			{"a replay of another corpus than the run file's", fails("replay.corpus", "replay.public-input"), func(m jobj) {
				replay(m)["corpus"].(jobj)["name"], replay(m)["corpus"].(jobj)["manifest_sha256"] = "fixtures-other", jsha('3')
			}},
			{"a delivery with no row", fails("replay.answers", "replay.corpus"), func(m jobj) {
				rewriteDeliveries(m, func(row jobj) bool { return row["index"] != 7.0 })
			}},
			{"one delivery answered 503", fails("replay.refusals"), func(m jobj) { answer(m, false, 503, "refused") }},
			{"one delivery with no answer", fails("replay.answers", "replay.refusals"), func(m jobj) { answer(m, false, nil, "transport_error") }},
			{"the run's own signature refused", map[string]ClauseStatus{"replay.signature": ClauseIncomplete, "replay.refusals": ClauseFail}, func(m jobj) { answer(m, false, 401, "refused") }},
			{"the foreign secret answered 503", map[string]ClauseStatus{"replay.signature": ClausePass, "replay.refusals": ClauseFail}, func(m jobj) {
				answer(m, true, 503, "refused")
				replay(m)["foreign_secret"].(jobj)["refused"] = 0
			}},
			{"the foreign secret accepted", map[string]ClauseStatus{"replay.signature": ClausePass}, func(m jobj) {
				answer(m, true, 200, "accepted")
				replay(m)["foreign_secret"].(jobj)["refused"] = 0
			}},
			{"one delivery fewer than the committed corpus holds", fails("replay.corpus"), func(m jobj) { replay(m)["corpus"].(jobj)["deliveries"] = 37 }},
			{"no foreign secret sent", map[string]ClauseStatus{"replay.signature": ClauseIncomplete}, func(m jobj) {
				answer(m, true, 200, "accepted")
				rewriteDeliveries(m, func(row jobj) bool {
					row["foreign_secret"] = false
					return true
				})
				replay(m)["foreign_secret"] = jobj{"sent": 0, "refused": 0}
			}},
			{"every delivery a push", fails("replay.corpus"), func(m jobj) {
				rewriteDeliveries(m, func(row jobj) bool {
					row["route"], row["event"] = "/webhook/github", "push"
					return true
				})
				offered := phaseOf(m, 0)["offered"].(jobj)
				offered["webhook_deliveries_per_s"], offered["github_busiest_minute"] = jobj{"github": jobj{"push": 30}}, 1800
			}},
			{"two deliveries of different kinds exchanged", fails("replay.corpus"), func(m jobj) {
				var from, to jobj
				rewriteDeliveries(m, func(row jobj) bool {
					if row["index"] == 0.0 {
						from = maps.Clone(row)
					}
					if to == nil && from != nil && row["route"] == from["route"] && row["event"] != from["event"] {
						to = maps.Clone(row)
					}
					return true
				})
				rewriteDeliveries(m, func(row jobj) bool {
					switch row["index"] {
					case from["index"]:
						row["event"] = to["event"]
					case to["index"]:
						row["event"] = from["event"]
					}
					return true
				})
			}},
			{"offered 20% under", fails("replay.rate"), func(m jobj) {
				rewriteDeliveries(m, func(row jobj) bool {
					sent := made(time.Parse(time.RFC3339Nano, row["started_at"].(string)))
					from := made(time.Parse(time.RFC3339Nano, phaseOf(m, 0)["ramp_end_at"].(string)))
					row["started_at"] = from.Add(sent.Sub(from) * 5 / 4)
					row["scheduled_at"] = from.Add(sent.Sub(from)*5/4 - time.Millisecond)
					return true
				})
			}},
		})
		generated := base()
		const corpus = "webhook-corpus-e0391df271d58b2e9cc165e7dbb9ee528a22b3dcd17c76e2f0d7f689a940d7d6"
		editRunFile(generated, func(file jobj) {
			file["corpus"] = jobj{"name": corpus, "manifest_sha256": committedCorpora[corpus].manifestSHA256}
		})
		generated = madeReplayOf(generated[judgeTestRunFilesKey].(fstest.MapFS)).jobj()
		if r := judgeOK(t, reg, "h-v-replay", generated, JudgeOptions{}); !r.Passed {
			t.Errorf("a replay of the committed generator corpus reads %s (%s)\n%s", r.Status, r.Error, verdictText(r))
		}
	})

	t.Run("h-v-drive-events", func(t *testing.T) {
		t.Parallel()
		base := func() jobj { return judgeRunOf("h-v-drive-events") }
		read, record := driveReadOf, driveRecord
		interest := func(m jobj, name string) jobj { return read(m, "interest_registration", name) }
		moment := func(m jobj, step string) jobj {
			order := read(m, "held_first_delivery_mention", "order")["value"].([]any)
			return order[slices.IndexFunc(order, func(o any) bool { return o.(jobj)["step"] == step })].(jobj)
		}
		historical := func() jobj { return madeDrives("runs/h-v-drive-22a9041a.yaml").jobj() }
		t.Run("the historical run requires its complete selected drive", func(t *testing.T) {
			checkJudgeRows(t, sideAJudges(), "h-v-drive-events", historical, JudgeOptions{}, []judgeRow{
				{"the selected drive is absent", fails("drives.registration", "drives.event-exists"), func(m jobj) {
					delete(m["drives"].(jobj), "interest_registration")
				}},
				{"the selected drive is not made", fails("drives.registration"), func(m jobj) {
					record(m, "interest_registration")["outcome"] = "failed"
				}},
				{"the selected drive lacks a read", fails("drives.registration"), func(m jobj) {
					d := record(m, "interest_registration")
					d["reads"] = slices.DeleteFunc(d["reads"].([]any), func(r any) bool { return r.(jobj)["name"] == "second_listener" })
				}},
				{"the selected drive has an incomplete read", fails("drives.registration"), func(m jobj) {
					interest(m, "second_listener")["value"].(jobj)["missing"] = 1
				}},
				{"the selected drive is absent from both schedule and record", fails("drives.registration", "drives.event-exists"), func(m jobj) {
					delete(m["drives"].(jobj), "interest_registration")
					withoutEvent(phaseOf(m, 0), "interest_registration")
				}},
				{"another recorded drive has incomplete evidence", fails("drives.event-exists"), func(m jobj) {
					other := base()["drives"].(jobj)["role_holder_kill"]
					m["drives"].(jobj)["role_holder_kill"] = other
					read(m, "role_holder_kill", "log")["value"].(jobj)["lines"] = jobj{}
				}},
			}, []string{"drives.registration", "drives.event-exists", "drives.no-loss", "drives.not-served", "drives.refusals"})
			m := historical()
			m["drives"].(jobj)["role_holder_kill"] = base()["drives"].(jobj)["role_holder_kill"]
			r := judgeOK(t, sideAJudges(), "h-v-drive-events", m, JudgeOptions{})
			if r.Passed || !strings.Contains(r.Error, "the drive role_holder_kill, which its run file does not schedule") || statusOf(r, "drives.role-kill") != "" {
				t.Fatalf("a complete extra record reads %s (%s)\n%s", r.Status, r.Error, verdictText(r))
			}
		})
		t.Run("a run file that declares no coverage requires every drive", func(t *testing.T) {
			expected := []struct {
				drive   string
				clauses []string
			}{
				{"interest_registration", []string{"drives.registration"}},
				{"held_first_delivery_mention", []string{"drives.first-delivery"}},
				{"role_holder_kill", []string{"drives.role-kill"}},
				{"takeover_stalled_handback", []string{"drives.handback"}},
				{"role_lane_refused_revoked", []string{"drives.refused-role", "drives.revoked-role"}},
				{"two_failed_requests", []string{"drives.failed-requests"}},
				{"resend_in_process", []string{"drives.resends"}},
				{"webhook_replay_in_process", []string{"drives.replay-inflight"}},
				{"undecodable_role_envelope", []string{"drives.bad-envelope"}},
				{"unreadable_role_frame_kept", []string{"drives.unreadable-role"}},
			}
			var rows []judgeRow
			for _, entry := range expected {
				rows = append(rows, judgeRow{entry.drive, fails(append(entry.clauses, "drives.event-exists")...), func(m jobj) {
					delete(m["drives"].(jobj), entry.drive)
				}})
			}
			checkJudgeRows(t, sideAJudges(), "h-v-drive-events", base, JudgeOptions{}, rows)
		})
		t.Run("one selected drive can require two evidence clauses", func(t *testing.T) {
			selected := func() jobj {
				m := base()
				editRunFile(m, func(file jobj) {
					file["drive_coverage"] = jlist("role_lane_refused_revoked")
					first(file["phases"])["events"] = []any{jobj{"event": "role_lane_refused_revoked", "at": "14m"}}
				})
				files := m[judgeTestRunFilesKey].(fstest.MapFS)
				c := madeFromFiles(files, "runs/h-v-drive-events.yaml")
				c.files = files
				return madeDrivesFrom(c, madeBuild{}).jobj()
			}
			checkJudgeRows(t, sideAJudges(), "h-v-drive-events", selected, JudgeOptions{}, []judgeRow{
				{"no refused-role evidence", fails("drives.refused-role"), func(m jobj) {
					read(m, "role_lane_refused_revoked", "lane_refused")["value"] = []any{}
				}},
				{"no revoked-role evidence", fails("drives.revoked-role"), func(m jobj) {
					read(m, "role_lane_refused_revoked", "lane_revoked")["value"] = []any{}
				}},
			}, []string{"drives.refused-role", "drives.revoked-role", "drives.event-exists", "drives.no-loss", "drives.not-served", "drives.refusals"})
		})
		t.Run("the judge takes no coverage that the run file does not state", func(t *testing.T) {
			for _, coverage := range []any{[]any{}, jlist("no_such_drive"), jlist("register"), jlist("interest_registration", "interest_registration"), "interest_registration", jlist("interest_registration")} {
				m := base()
				m["run"].(jobj)["effective"].(jobj)["drive_coverage"] = coverage
				if r := judgeOK(t, sideAJudges(), "h-v-drive-events", m, JudgeOptions{}); r.Passed || !strings.Contains(r.Error, "drive_coverage") {
					t.Errorf("coverage %v reads %s (%s)", coverage, r.Status, r.Error)
				}
			}
		})
		t.Run("the reading proxy still matches only its expected failure", func(t *testing.T) {
			m := madeDrives("runs/controls/h-v-drive-events-reading-proxy.yaml").jobj()
			r := judgeOK(t, sideAJudges(), "h-v-drive-events", m, JudgeOptions{})
			if !r.Passed || !slices.Equal(r.ExpectFail, []string{"drives.handback"}) || statusOf(r, "drives.handback") != ClauseFail {
				t.Fatalf("the reading proxy control reads %s (%s)\n%s", r.Status, r.Error, verdictText(r))
			}
			delete(m["drives"].(jobj), "takeover_stalled_handback")
			if r := judgeOK(t, sideAJudges(), "h-v-drive-events", m, JudgeOptions{}); r.Passed || statusOf(r, "drives.event-exists") != ClauseFail {
				t.Fatalf("the reading proxy control forgives its missing drive\n%s", verdictText(r))
			}
		})
		t.Run("the two failed requests tell the fix's listener from its first parent's", func(t *testing.T) {
			for _, row := range []struct {
				file     string
				requests func(begun time.Time) []FailedRequest
				passed   bool
				clause   ClauseStatus
			}{
				{"runs/h-v-drive-98b60ceb.yaml", failedTestRequestsAt, true, ClausePass},
				{"runs/h-v-drive-98b60ceb.yaml", parentTestRequestsAt, false, ClauseFail},
				{"runs/h-v-drive-1fe4920b.yaml", parentTestRequestsAt, true, ClauseFail},
				{"runs/h-v-drive-1fe4920b.yaml", failedTestRequestsAt, false, ClausePass},
			} {
				r := judgeOK(t, sideAJudges(), "h-v-drive-events", madeDrivesAt(row.file, madeBuild{requests: row.requests}).jobj(), JudgeOptions{})
				if r.Passed != row.passed || statusOf(r, "drives.failed-requests") != row.clause {
					t.Errorf("%s with a refused read that names %q reads %s (%s), want passed %t and the clause %s\n%s",
						row.file, row.requests(judgeT0)[1].Names, r.Status, r.Error, row.passed, row.clause, verdictText(r))
				}
			}
		})
		t.Run("an empty session row left behind after deregistration passes", func(t *testing.T) {
			m := base()
			interest(m, "interest_keys_after_deregister")["value"] = jlist("load-drive-interest")
			interest(m, interestRowRead)["value"] = jobj{"found": true, "topics": 0}
			if r := judgeOK(t, sideAJudges(), "h-v-drive-events", m, JudgeOptions{}); !r.Passed || statusOf(r, "drives.registration") != ClausePass {
				t.Fatalf("an empty session row left behind reads %s (%s)\n%s", r.Status, r.Error, verdictText(r))
			}
		})
		checkJudgeRows(t, sideAJudges(), "h-v-drive-events", base, JudgeOptions{}, []judgeRow{
			{"no interest key", fails("drives.registration"), func(m jobj) { interest(m, "interest_keys_after_register")["value"] = []any{} }},
			{"a chunk the registration did not store", fails("drives.registration"), func(m jobj) {
				interest(m, "interest_keys_after_register")["value"] = jlist("=chunk.G.0", "load-drive-interest")
			}},
			{"a record stored whole", fails("drives.registration"), func(m jobj) { interest(m, "interest_record")["value"].(jobj)["chunks"] = 0 }},
			{"a registration of another size", fails("drives.registration"), func(m jobj) { interest(m, "interest_record")["value"].(jobj)["topics_bytes"] = 1000 }},
			{"a refused registration", fails("drives.registration"), func(m jobj) {
				interest(m, "answers")["value"].([]any)[0].(jobj)["status"] = 413
			}},
			{"a heartbeat to try again", fails("drives.registration"), func(m jobj) {
				interest(m, "answers")["value"].([]any)[1].(jobj)["retry_after"] = "1"
			}},
			{"a claim the heartbeat did not renew", fails("drives.registration"), func(m jobj) {
				interest(m, "claim_revisions")["value"].(jobj)["after_heartbeat"] = 4
			}},
			{"a second listener that lacks a topic", fails("drives.registration"), func(m jobj) {
				interest(m, "second_listener")["value"] = jobj{"listener": "l1", "topics": 301, "missing": 1}
			}},
			{"a chunk key left behind", fails("drives.registration"), func(m jobj) {
				interest(m, "interest_keys_after_deregister")["value"] = jlist("=chunk.G.1")
			}},
			{"a row left behind with one topic", fails("drives.registration"), func(m jobj) {
				interest(m, "interest_keys_after_deregister")["value"] = jlist("load-drive-interest")
				interest(m, interestRowRead)["value"] = jobj{"found": true, "topics": 1}
			}},
			{"a chunk key left behind alongside an empty row", fails("drives.registration"), func(m jobj) {
				interest(m, "interest_keys_after_deregister")["value"] = jlist("=chunk.G.1", "load-drive-interest")
				interest(m, interestRowRead)["value"] = jobj{"found": true, "topics": 0}
			}},
			{"a left session key whose record was not found", fails("drives.registration"), func(m jobj) {
				interest(m, "interest_keys_after_deregister")["value"] = jlist("load-drive-interest")
			}},
			{"no stored mention", fails("drives.first-delivery"), func(m jobj) { read(m, "held_first_delivery_mention", "stored_mention")["value"] = []any{} }},
			{"two copies of the mention", fails("drives.first-delivery"), func(m jobj) {
				read(m, "held_first_delivery_mention", "stored_mention")["value"] = []any{jobj{"event_id": "m1"}, jobj{"event_id": "m1"}}
			}},
			{"the mention's copy before the event", fails("drives.first-delivery"), func(m jobj) { moment(m, "mention_received")["at"] = driveTime(m, mentionDrive, 119*time.Second) }},
			{"the mention stored before the event was held", fails("drives.first-delivery"), func(m jobj) { moment(m, "mention_stored")["at"] = driveTime(m, mentionDrive, time.Second) }},
			{"a mention that did not wait", fails("drives.first-delivery"), func(m jobj) {
				order := read(m, "held_first_delivery_mention", "order")
				order["value"] = slices.DeleteFunc(order["value"].([]any), func(o any) bool { return o.(jobj)["step"] == "mention_waiting" })
			}},
			{"an event held for less than a minute", fails("drives.first-delivery"), func(m jobj) {
				moment(m, "mention_waiting")["at"], moment(m, "event_delivery_released")["at"] = driveTime(m, mentionDrive, 20*time.Second), driveTime(m, mentionDrive, 21*time.Second)
			}},
			{"the kill's log shows no pass read", fails("drives.role-kill"), func(m jobj) {
				read(m, "role_holder_kill", "log")["value"] = jobj{"shown": false, "missing": jlist("next holder delivery")}
			}},
			{"an owed message the next holder never received", fails("drives.role-kill"), func(m jobj) {
				read(m, "role_holder_kill", "deliveries_to_next_holder")["value"].(jobj)["owed"] = jlist("e1", "e2")
			}},
			{"no owed message", fails("drives.role-kill"), func(m jobj) {
				read(m, "role_holder_kill", "deliveries_to_next_holder")["value"].(jobj)["owed"] = []any{}
			}},
			{"an owed message that went to the killed holder", fails("drives.role-kill"), func(m jobj) {
				read(m, "role_holder_kill", "deliveries_to_next_holder")["value"].(jobj)["received"] = []any{jobj{"event_id": "e1", "receiver": "load-drive-killed-holder-00000001"}}
			}},
			{"no kept copy of the message to a role that nobody held", fails("drives.role-kill"), func(m jobj) {
				read(m, "role_holder_kill", "kept_role_message")["value"].(jobj)["stored"] = []any{}
			}},
			{"a message to a role that nobody held on a session's own subject", fails("drives.role-kill"), func(m jobj) {
				kept := read(m, "role_holder_kill", "kept_role_message")["value"].(jobj)
				kept["stored"] = append(kept["stored"].([]any), jobj{"stream_seq": 41, "subject": "notifications.agent.next", "at": jt(time.Minute)})
			}},
			{"a kept message whose forward the next holder never received", fails("drives.role-kill"), func(m jobj) {
				read(m, "role_holder_kill", "kept_role_message")["value"].(jobj)["received"] = []any{}
			}},
			{"a kept message that went to the killed holder", fails("drives.role-kill"), func(m jobj) {
				first(read(m, "role_holder_kill", "kept_role_message")["value"].(jobj)["received"])["receiver"] = "load-drive-killed-holder-00000001"
			}},
			{"a kill with no message to a role that nobody held", fails("drives.role-kill"), func(m jobj) {
				d := record(m, "role_holder_kill")
				d["reads"] = slices.DeleteFunc(d["reads"].([]any), func(r any) bool { return r.(jobj)["name"] == "kept_role_message" })
			}},
			{"the hand-back held by a reading proxy", fails("drives.handback"), func(m jobj) {
				d := record(m, "takeover_stalled_handback")
				d["handback_proxy"], d["bytes_held_in_client_send_queue"] = "reading", false
			}},
			{"no delivery of the messages handed back", fails("drives.handback"), func(m jobj) { read(m, "takeover_stalled_handback", "deliveries")["value"] = []any{} }},
			{"a revocation that ended no live subscription", fails("drives.revoked-role"), func(m jobj) { read(m, "role_lane_refused_revoked", "lane_revoked")["value"] = []any{} }},
			{"a refusal that belongs to the revocation", fails("drives.refused-role"), func(m jobj) {
				refused := read(m, "role_lane_refused_revoked", "lane_refused")["value"].([]any)
				first(refused)["line"] = first(read(m, "role_lane_refused_revoked", "rebind")["value"])["line"].(float64) - 1
			}},
			{"the end of the live subscription in place of a refusal", fails("drives.refused-role"), func(m jobj) {
				first(read(m, "role_lane_refused_revoked", "lane_refused")["value"])["attrs"].(jobj)["error"] = laneRevokedText
			}},
			{"one failed probe while the lane is refused", fails("drives.refused-role"), func(m jobj) {
				probes := read(m, "role_lane_refused_revoked", "self_health_probe")
				probes["value"] = probes["value"].([]any)[:2]
			}},
			{"a lane that never came back from its revocation", fails("drives.revoked-role"), func(m jobj) {
				rebind := read(m, "role_lane_refused_revoked", "rebind")
				rebind["value"] = rebind["value"].([]any)[1:]
			}},
			{"a lane that never came back from its refusal", fails("drives.refused-role"), func(m jobj) {
				rebind := read(m, "role_lane_refused_revoked", "rebind")
				rebind["value"] = rebind["value"].([]any)[:1]
			}},
			{"one change of the grant", fails("drives.refused-role"), func(m jobj) {
				changes := read(m, "role_lane_refused_revoked", "grant_changes")
				changes["value"] = changes["value"].([]any)[:2]
			}},
			{"two answers with no error", refused(), func(m jobj) {
				read(m, "two_failed_requests", "requests")["value"] = []any{jobj{"subject": "s1", "status": 200}, jobj{"subject": "s2", "status": 200}}
			}},
			{"a refused request that names no refusal", fails("drives.failed-requests"), func(m jobj) {
				read(m, "two_failed_requests", "requests")["value"] = madeJSON[[]any](parentTestRequestsAt(madeJSON[time.Time](record(m, "two_failed_requests")["started_at"])))
			}},
			{"a resend made after its first was answered", fails("drives.resends"), func(m jobj) {
				read(m, "resend_in_process", "answers")["value"].([]any)[2].(jobj)["sent_at"] = driveTime(m, "resend_in_process", 4*time.Second)
			}},
			{"a resend answered that its publish is still in process", fails("drives.resends"), func(m jobj) {
				a := read(m, "resend_in_process", "answers")["value"].([]any)[2].(jobj)
				a["status"], a["error"] = 503, "the message bus did not answer: a publish under the same message id is still in process"
			}},
			{"a resend stored as a second copy", fails("drives.resends"), func(m jobj) {
				read(m, "resend_in_process", "answers")["value"].([]any)[2].(jobj)["stored"] = false
			}},
			{"a resend answered with another message", fails("drives.resends"), func(m jobj) {
				read(m, "resend_in_process", "answers")["value"].([]any)[2].(jobj)["event_id"] = "e9"
			}},
			{"no captured resend", fails("drives.resends"), func(m jobj) {
				answers := read(m, "resend_in_process", "answers")
				answers["value"] = answers["value"].([]any)[:3]
			}},
			{"a first publish not seen at NATS", fails("drives.resends"), func(m jobj) {
				delete(read(m, "resend_in_process", "in_process")["value"].([]any)[0].(jobj), "seen_at")
			}},
			{"a first publish seen after its resend", fails("drives.resends"), func(m jobj) {
				read(m, "resend_in_process", "in_process")["value"].([]any)[0].(jobj)["seen_at"] = driveTime(m, "resend_in_process", 310*time.Millisecond)
			}},
			{"a resend the stream did not refuse", fails("drives.resends"), func(m jobj) {
				delete(read(m, "resend_in_process", "in_process")["value"].([]any)[1].(jobj), "refused_at")
			}},
			{"no replay in process", fails("drives.replay-inflight"), func(m jobj) { read(m, "webhook_replay_in_process", "in_process_lines")["value"] = []any{} }},
			{"a delivery exception the stream lacks", fails("drives.replay-inflight"), func(m jobj) {
				read(m, "webhook_replay_in_process", "answers")["value"].([]any)[2].(jobj)["stored"] = false
			}},
			{"no kept-lane copy", fails("drives.bad-envelope"), func(m jobj) { read(m, "undecodable_role_envelope", "kept_lane_copy")["value"] = []any{} }},
			{"a second copy at the role's holder", fails("drives.bad-envelope"), func(m jobj) {
				copies := read(m, "undecodable_role_envelope", "kept_lane_copy")
				copies["value"] = append(copies["value"].([]any), jobj{"receiver": "holder", "path": "forwarded", "stream_seq": 7})
			}},
			{"a copy at the holder that did not come from the kept lane", fails("drives.bad-envelope"), func(m jobj) {
				read(m, "undecodable_role_envelope", "kept_lane_copy")["value"] = []any{jobj{"receiver": "holder", "path": "original", "stream_seq": 5}}
			}},
			{"a frame with no copy stored on the kept lane", fails("drives.bad-envelope"), func(m jobj) {
				read(m, "undecodable_role_envelope", "stored_frames")["value"].(jobj)["kept"] = []any{}
			}},
			{"a copy to the session that does not hold the role", fails("drives.bad-envelope"), func(m jobj) {
				read(m, "undecodable_role_envelope", "session_copies")["value"] = []any{jobj{"receiver": "s", "path": "original", "stream_seq": 5}}
			}},
			{"no kept-lane ERROR line", fails("drives.unreadable-role"), func(m jobj) {
				read(m, "unreadable_role_frame_kept", "kept_lane_error_line")["value"] = []any{}
			}},
			{"another line in place of the kept-lane ERROR line", fails("drives.unreadable-role"), func(m jobj) {
				read(m, "unreadable_role_frame_kept", "kept_lane_error_line")["value"] = []any{jobj{"msg": "another line"}}
			}},
			{"a kept-lane ERROR line that names no error", fails("drives.unreadable-role"), func(m jobj) {
				delete(read(m, "unreadable_role_frame_kept", "kept_lane_error_line")["value"].([]any)[0].(jobj)["attrs"].(jobj), "error")
			}},
			{"the kept-lane line logged as a warning", fails("drives.unreadable-role"), func(m jobj) {
				read(m, "unreadable_role_frame_kept", "kept_lane_error_line")["value"].([]any)[0].(jobj)["level"] = "WARN"
			}},
			{"an event the catalogue lacks", fails("drives.event-exists"), func(m jobj) {
				p := phaseOf(m, 0)
				p["events"] = append(p["events"].([]any), "no_such_drive")
			}},
			{"a scheduled event the catalogue lacks and the record lost", fails("drives.event-exists"), func(m jobj) { scheduleEvents(m, "no_such_drive") }},
			{"a scheduled event that is no drive and the record lost", fails("drives.event-exists"), func(m jobj) { scheduleEvents(m, "reconnect_all") }},
			{"a scheduled drive that its phase and its records lost", fails("drives.role-kill", "drives.event-exists"), func(m jobj) {
				withoutEvent(phaseOf(m, 0), "role_holder_kill")
				delete(m["drives"].(jobj), "role_holder_kill")
			}},
			{"a scheduled drive that its phase's list lost", fails("drives.event-exists"), func(m jobj) { withoutEvent(phaseOf(m, 0), "role_holder_kill") }},
			{"a drive scheduled twice and made once", fails("drives.event-exists"), func(m jobj) { scheduleEvents(m, "role_holder_kill") }},
			{"a drive recorded in another phase than its own", fails("drives.event-exists"), func(m jobj) { record(m, "role_holder_kill")["phase"] = "another" }},
		})
	})

	t.Run("h-v-production", func(t *testing.T) {
		t.Parallel()
		base := func() jobj { return judgeRunOf("h-v-production") }
		merged := JudgeOptions{MergeCommit: testHarnessCommit}
		branch := jsha('7')[:40]
		apart := base()
		apart["harness"].(jobj)["commit"] = branch
		apart["run"].(jobj)["effective"].(jobj)["harness"].(jobj)["commit"] = branch
		if r := judgeOK(t, sideAJudges(), "h-v-production", apart, merged); !r.Passed {
			t.Errorf("builds of the merge commit under a harness of another commit do not pass: %s\n%s", r.Error, verdictText(r))
		}
		checkJudgeRows(t, sideAJudges(), "h-v-production", base, merged, []judgeRow{
			{"a build identity left out", fails("production.merge-build"), func(m jobj) { m["builds"].([]any)[1].(jobj)["binary_sha256"] = nil }},
			{"a build of another commit", fails("production.merge-build"), func(m jobj) {
				b := m["builds"].([]any)[0].(jobj)
				b["commit"], b["requested"] = branch, jobj{"kind": "commit", "value": branch}
			}},
			{"a run from a commit without the merge", fails("production.merge-build"), func(m jobj) {
				m["harness"].(jobj)["commit"] = branch
				for _, build := range m["builds"].([]any) {
					b := build.(jobj)
					b["commit"], b["requested"] = branch, jobj{"kind": "commit", "value": branch}
				}
			}},
			{"builds of the harness's own commit", fails("production.merge-build"), func(m jobj) {
				m["harness"].(jobj)["commit"] = branch
				b := m["builds"].([]any)[1].(jobj)
				b["commit"], b["requested"] = branch, jobj{"kind": "commit", "value": branch}
			}},
			{"one replica", fails("production.cluster", "production.durable-results"), func(m jobj) { m["cluster"].(jobj)["streams"].([]any)[0].(jobj)["replicas"] = 1 }},
			{"no Wait result", fails("production.durable-results"), func(m jobj) { m["process_output"].([]any)[0].(jobj)["wait_result"] = nil }},
			{"no storage-to-receipt time", fails("production.durable-results", "production.counts"), func(m jobj) { phaseOf(m, 0)["counts"].(jobj)["storage_to_receipt"] = jlatency(0) }},
			{"an unknown profile version", fails("production.profile"), func(m jobj) { phaseOf(m, 0)["profile"].(jobj)["version"] = "no-such-version" }},
		})
		for _, commit := range []string{"", testHarnessCommit[:12], "main"} {
			if err := judgeRefusal(t, sideAJudges(), "h-v-production", base(), JudgeOptions{MergeCommit: commit}); err == nil {
				t.Errorf("h-v-production is judged against the merge commit %q", commit)
			}
		}
		if err := judgeRefusal(t, sideAJudges(), "h-v-job", judgeRunOf("h-v-job"), merged); err == nil {
			t.Error("h-v-job takes a merge commit, which no clause of it reads")
		}
	})

	t.Run("missing verdicts", func(t *testing.T) {
		t.Parallel()
		for _, m := range AllCheckManifests() {
			if m.Side == SideB {
				continue
			}
			hasB := slices.ContainsFunc(m.Clauses, func(c ManifestClause) bool { return c.Side == SideB })
			required, _ := m.RequiredClauses(VariantNormal)
			for _, drop := range required {
				if c, _ := m.Clause(drop); c.Side != SideA || c.Shared {
					continue
				}
				reg := newJudgeRegistry()
				reg.addCheck(m.Check, SideA, passingJudge(m, SideA, drop, ClausePass))
				if hasB {
					reg.addCheck(m.Check, SideB, passingJudge(m, SideB, "", ClausePass))
				}
				opts := JudgeOptions{}
				if m.Check == "h-v-production" {
					opts.MergeCommit = testHarnessCommit
				}
				r := judgeOK(t, reg, m.Check, judgeRunOf(m.Check), opts)
				if r.Passed || r.Status != ReportIncomplete || statusOf(r, drop) != ClauseIncomplete {
					t.Errorf("%s with no verdict for %s reads %s passed=%v, the clause %s", m.Check, drop, r.Status, r.Passed, statusOf(r, drop))
				}
			}
		}
	})

	t.Run("aggregates", func(t *testing.T) {
		t.Parallel()
		traffic, _ := CheckClauseManifest("h-v-traffic")
		reg := newJudgeRegistry()
		reg.addCheck("h-v-traffic", "", func(_ context.Context, in *JudgeInput) ([]ClauseVerdict, error) {
			var out []ClauseVerdict
			for _, id := range in.Required {
				status := ClausePass
				if id == "traffic.api-coherent" {
					status = ClauseFail
				}
				out = append(out, ClauseVerdict{ID: id, Status: status, Detail: "test verdict", issues: []string{"test verdict"}})
			}
			return out, nil
		})
		m := expectingFailures(judgeRunOf("h-v-traffic"), "traffic.api-coherent")
		if r := judgeOK(t, reg, "h-v-traffic", m, JudgeOptions{}); r.Passed || !strings.Contains(verdictText(r), "the judge knows no fault of that run file") {
			t.Errorf("a control whose fault the judge does not know reads %s\n%s", r.Status, verdictText(r))
		}
		reg.faults = map[string]map[string]controlFault{"runs/h-v-job-head.yaml": {"traffic.api-coherent": shows("^test verdict$")}}
		r := judgeOK(t, reg, "h-v-traffic", m, JudgeOptions{})
		want, _ := ExpandExpectedFailures("h-v-traffic", []string{"traffic.api-coherent"})
		if !r.Passed || !slices.Equal(r.ExpectFail, want) {
			t.Errorf("the coherent-cut control reads %s (%s), expect_fail %v\n%s", r.Status, r.Error, r.ExpectFail, verdictText(r))
		}
		for _, v := range r.Clauses {
			if dep := traffic.AggregateDeps[v.ID]; slices.Contains(dep, "traffic.api-coherent") && (v.Status != ClauseFail || !slices.Contains(v.BlockedBy, "traffic.api-coherent")) {
				t.Errorf("%s reads %s, blocked by %v: an aggregate of a failing clause never passes", v.ID, v.Status, v.BlockedBy)
			}
		}
	})

	t.Run("refusals", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		rec := judgeRecordOf(t, judgeRunOf("h-v-job"))
		if _, err := sideAJudges().judge(ctx, "h-v-no-such-check", rec, JudgeOptions{}); err == nil {
			t.Error("the judge reads a check the manifest lacks")
		}
		r, err := newJudgeRegistry().judge(ctx, "h-v-job", rec, JudgeOptions{})
		if err == nil || r.Passed || !holdsEachRequiredClause(r) {
			t.Errorf("a check no side registered reads %s with the clauses %v (%v)", r.Status, reportIDs(r), err)
		}
		for _, v := range r.Clauses {
			if v.Status != ClauseIncomplete {
				t.Errorf("%s of an unregistered check reads %s", v.ID, v.Status)
			}
		}
		if _, err := sideAJudges().judge(ctx, "h-v-job", rec, JudgeOptions{CopyKind: "no-such-copy"}); err == nil {
			t.Error("the judge reads a copy kind no side registered")
		}
		if _, err := JudgeRecord(ctx, "h-v-job", rec, JudgeOptions{CopyKind: "no-such-copy"}); err == nil {
			t.Error("JudgeRecord reads a copy kind no side registered")
		}

		reg := sideAJudges()
		reg.addCopy("one-server-less", func(rec *EndRecord) (*EndRecord, error) {
			var cluster jobj
			if err := json.Unmarshal(rec.Cluster, &cluster); err != nil {
				return nil, err
			}
			cluster["servers"] = cluster["servers"].([]any)[:2]
			data, err := json.Marshal(cluster)
			if err != nil {
				return nil, err
			}
			rec.Cluster = data
			rec.Run.ExpectFail = []string{"job.cluster", "job.durable-results"}
			return rec, nil
		})
		rec, copied, err := judgeInputs(judgeRunOf("h-v-job"), JudgeOptions{CopyKind: "one-server-less"})
		if err != nil {
			t.Fatal(err)
		}
		if r, err := reg.judge(ctx, "h-v-job", rec, copied); err != nil || !r.Passed || r.CopyKind != "one-server-less" {
			t.Errorf("the registered copy reads %s (%s, %v)", r.Status, r.Error, err)
		}
		if len(rec.Run.ExpectFail) != 0 {
			t.Error("a copy changed its original")
		}
		failed := judgeRunOf("h-v-job")
		failed["cluster"].(jobj)["streams"].([]any)[0].(jobj)["replicas"] = 1
		if r, err := reg.judge(ctx, "h-v-job", judgeRecordOf(t, failed), JudgeOptions{CopyKind: "one-server-less"}); err != nil || r.Passed || !strings.Contains(r.Error, "no failed original") {
			t.Errorf("a copy of a failing original reads %s (%s, %v)", r.Status, r.Error, err)
		}

		accounting, _ := CheckClauseManifest("h-v-api-accounting")
		ext := newJudgeRegistry()
		ext.addCheck("h-v-api-accounting", "", passingJudge(accounting, SideB, "", ClausePass))
		external := func() jobj {
			m := judgeRunOf("h-v-job")
			editRunFile(m, func(file jobj) {
				file["checks"], file["knobs"] = jlist("h-v-api-accounting"), jobj{runTestRuleKnob: true}
			})
			m["execution"] = judgeExternal(0, jlist("native-proof.json"), jobj{"schema": 1})
			return m
		}
		good := external()
		if r := judgeOK(t, ext, "h-v-api-accounting", good, JudgeOptions{}); !r.Passed {
			t.Errorf("an external test with its artifacts reads %s (%s)", r.Status, r.Error)
		}
		missing := external()
		x := missing["execution"].(jobj)
		x["artifacts"], x["missing_artifacts"] = []any{}, jlist("native-proof.json")
		if r := judgeOK(t, ext, "h-v-api-accounting", missing, JudgeOptions{}); r.Passed || !strings.Contains(r.Error, "exited 0") {
			t.Errorf("an external test that exits 0 with a missing artifact reads %s (%s)", r.Status, r.Error)
		}
	})
}

// A case variant requires only the clauses that name it, side B's lists among them, and the
// addition variants the normal clauses and one of their own. A variant that a check's
// manifest names no clause of is refused.
func TestEachVariantRequiresTheClausesOfItsKind(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		check, variant string
		want           []string
	}{
		{"h-v-job", VariantInvalidBuild, []string{"job.invalid-build"}},
		{"h-v-counters", VariantRepairWindow, []string{"counters.repair-window"}},
		{"h-v-traffic", VariantGaugeTwoProcess, []string{"traffic.binding-gauges"}},
		{"h-v-traffic", VariantGaugeBindingExpiry, []string{"traffic.binding-freshness"}},
	} {
		m, _ := CheckClauseManifest(row.check)
		if ids, err := m.RequiredClauses(row.variant); err != nil || !slices.Equal(ids, row.want) || variantKinds[row.variant] != caseVariant {
			t.Errorf("a run of variant %s for %s requires %v (%v), kind %d; want the case clauses %v alone", row.variant, row.check, ids, err, variantKinds[row.variant], row.want)
		}
	}

	for _, row := range []struct{ check, variant, clause string }{
		{"h-v-events", VariantUnrelayedPlant, "events.unrelayed-population"},
		{"h-v-api-audit", VariantHoldEachAdvisory, "audit.hold-each"},
		{"h-v-api-audit", VariantHoldLastAdvisories, "audit.hold-last"},
	} {
		m, _ := CheckClauseManifest(row.check)
		normal, _ := m.RequiredClauses(VariantNormal)
		if ids, err := m.RequiredClauses(row.variant); err != nil || !slices.Equal(ids, append(slices.Clone(normal), row.clause)) || variantKinds[row.variant] != additionVariant {
			t.Errorf("a run of variant %s for %s requires %v (%v); want the normal clauses %v and %s", row.variant, row.check, ids, err, normal, row.clause)
		}
	}

	for _, row := range []struct{ check, variant string }{
		{"h-v-traffic", VariantRepairWindow},
		{"h-v-recipients", VariantGaugeTwoProcess},
		{"h-v-counters", VariantGaugeBindingExpiry},
		{"h-v-recipients", VariantUnrelayedPlant},
		{"h-v-memory", VariantRepairWindow},
	} {
		m, _ := CheckClauseManifest(row.check)
		if ids, err := m.RequiredClauses(row.variant); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("check %s has no variant %q", row.check, row.variant)) {
			t.Errorf("a run of variant %s for %s requires %v (%v), want a refusal", row.variant, row.check, ids, err)
		}
	}
}

// A normal or pre_counter_baseline run of a split check requires every clause of its manifest but
// the case clauses. The judge reads each record by its own variant: a judge that fails one normal
// clause of h-v-counters fails a normal record and passes a repair_window record, which requires
// only its one clause.
func TestANormalRunOfASplitCheckRequiresNoCaseClause(t *testing.T) {
	t.Parallel()
	for check, caseClauses := range map[string][]string{
		"h-v-counters": {"counters.repair-window"},
		"h-v-traffic":  {"traffic.binding-gauges", "traffic.binding-freshness"},
	} {
		m, _ := CheckClauseManifest(check)
		var want []string
		for _, c := range m.Clauses {
			if !slices.Contains(caseClauses, c.ID) {
				want = append(want, c.ID)
			}
		}
		for _, variant := range []string{VariantNormal, VariantPreCounterBaseline} {
			if ids, err := m.RequiredClauses(variant); err != nil || !slices.Equal(ids, want) {
				t.Errorf("a %s run of %s requires %v (%v), want %v: every clause but the case clauses %v", variant, check, ids, err, want, caseClauses)
			}
		}
	}

	counters, _ := CheckClauseManifest("h-v-counters")
	reg := newJudgeRegistry()
	reg.addCheck("h-v-counters", SideB, func(context.Context, *JudgeInput) ([]ClauseVerdict, error) {
		out := make([]ClauseVerdict, 0, len(counters.Clauses))
		for _, c := range counters.Clauses {
			status := ClausePass
			if c.ID == "counters.no-move" {
				status = ClauseFail
			}
			out = append(out, ClauseVerdict{ID: c.ID, Status: status, Detail: "test verdict"})
		}
		return out, nil
	})
	if r := judgeOK(t, reg, "h-v-counters", judgeRunOf("h-v-counters"), JudgeOptions{}); r.Passed || !holdsEachRequiredClause(r) || statusOf(r, "counters.no-move") != ClauseFail {
		t.Errorf("a normal record whose counters.no-move fails reads %s passed=%v (%s)\n%s", r.Status, r.Passed, r.Error, verdictText(r))
	}
	record := runningVariant(judgeRunOf("h-v-counters"), VariantRepairWindow)
	r := judgeOK(t, reg, "h-v-counters", record, JudgeOptions{})
	if ids := reportIDs(r); !r.Passed || r.Variant != VariantRepairWindow || !slices.Equal(ids, []string{"counters.repair-window"}) {
		t.Errorf("a repair_window record reads %s passed=%v (%s), clauses %v; want a pass of its one clause\n%s", r.Status, r.Passed, r.Error, ids, verdictText(r))
	}
}

// The package refuses to load where the variant table and the clause manifest disagree
// (checkVariantKinds, which init runs): a variant a clause names that the table lacks, one the
// table holds that no clause names, one of no kind, and normal in the table are each refused.
func TestTheVariantTableAndTheManifestMustAgree(t *testing.T) {
	t.Parallel()
	manifests := []CheckManifest{{Check: "h-v-test", Side: SideA, Clauses: []ManifestClause{
		{ID: "test.normal", Side: SideA},
		{ID: "test.case", Side: SideA, Only: []string{"test_case"}},
	}}}
	if err := checkVariantKinds(manifests, map[string]variantKind{"test_case": caseVariant}); err != nil {
		t.Errorf("a table that gives the one named variant its kind: %v", err)
	}
	for _, row := range []struct {
		name  string
		kinds map[string]variantKind
		want  string
	}{
		{"a named variant the table lacks", map[string]variantKind{}, `clause test.case of check h-v-test names the variant "test_case", which the variant table lacks`},
		{"a variant no clause names", map[string]variantKind{"test_case": caseVariant, "test_orphan": additionVariant}, `the variant table holds "test_orphan", which no clause names`},
		{"a variant of no kind", map[string]variantKind{"test_case": 0}, `the variant table gives "test_case" no kind`},
		{"normal in the table", map[string]variantKind{"test_case": caseVariant, VariantNormal: caseVariant}, `the variant table holds "normal", which every check has`},
	} {
		if err := checkVariantKinds(manifests, row.kinds); err == nil || !strings.Contains(err.Error(), row.want) {
			t.Errorf("%s: %v, want a refusal naming %q", row.name, err, row.want)
		}
	}
}

func stepReadAt(m jobj, step int, after time.Duration) time.Time {
	return made(time.Parse(time.RFC3339Nano, m["steps"].([]any)[step].(jobj)["started_at"].(string))).Add(after)
}

func judgeExternal(code int, artifacts []any, extension jobj) jobj {
	var refs []any
	for _, a := range artifacts {
		ref := madeJSON[jobj](madeObject("artifacts/" + a.(string)))
		ref["path"] = a
		refs = append(refs, ref)
	}
	return jobj{
		"executor": ExecutorExternalTest,
		"external_test": jobj{"source_commit": testHarnessCommit, "argv": jlist("go", "test", "-count=1", "-run", "^TestNativeProof$", "./cmd/dispatch/"), "env": jobj{},
			"max_duration_s": 600.0, "expected_artifacts": artifacts, "mode": "normal"},
		"instance_id":       "external-test",
		"exit":              jobj{"code": code, "signal": nil, "timed_out": false, "started_at": jt(time.Minute), "ended_at": jt(2 * time.Minute)},
		"artifacts":         refs,
		"missing_artifacts": []any{},
		"binaries":          []any{},
		"extension":         extension,
	}
}

func judgeStored(object string, raw []byte) jobj {
	return jobj{"object": object, "bytes": len(raw), "sha256": sha256Hex(raw), "object_generation": "7"}
}

type judgeTestStore map[string][]byte

func (s judgeTestStore) ReadObject(_ context.Context, object, _ string) ([]byte, error) {
	data, ok := s[object]
	if !ok {
		return nil, ErrNotFound
	}
	return data, nil
}

func (s judgeTestStore) ListObjects(_ context.Context, prefix string) ([]ObjectInfo, error) {
	var out []ObjectInfo
	for _, name := range slices.Sorted(maps.Keys(s)) {
		if strings.HasPrefix(name, prefix) {
			out = append(out, ObjectInfo{Object: name, Generation: "1", Created: judgeT0})
		}
	}
	return out, nil
}

func TestTheJudgeCommandRefusesItsInputsBeforeItReadsTheRecord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	absent := filepath.Join(t.TempDir(), "results.json")
	for _, row := range []struct {
		name  string
		args  []string
		reads bool
	}{
		{"h-v-production with no merge commit", []string{"-check", "h-v-production", "-record", absent}, false},
		{"h-v-production with a short merge commit", []string{"-check", "h-v-production", "-record", absent, "-merge-commit", testHarnessCommit[:12]}, false},
		{"h-v-production with its merge commit", []string{"-check", "h-v-production", "-record", absent, "-merge-commit", testHarnessCommit}, true},
		{"another check with a merge commit", []string{"-check", "h-v-job", "-record", absent, "-merge-commit", testHarnessCommit}, false},
		{"another check's made copy", []string{"-check", "h-v-job", "-record", absent, "-copy-of", absent}, false},
		{"a made copy that is a registered copy too", []string{"-check", "h-v-api-audit", "-record", absent, "-copy-of", absent, "-copy", "kind"}, false},
		{"a made copy with a Job record", []string{"-check", "h-v-api-audit", "-record", absent, "-copy-of", absent, "-job-record", absent}, false},
		{"a made copy", []string{"-check", "h-v-api-audit", "-record", absent, "-copy-of", absent}, true},
		{"other run files with nothing kept", []string{"-check", "h-v-job", "-bucket", "results", "-results-folder", "made", "-run", judgeTestRun, "-job-record", absent, "-run-files", "."}, false},
		{"a kept record that is no run's in storage", []string{"-check", "h-v-job", "-record", absent, "-keep", absent, "-run-files", "."}, false},
	} {
		if err := runJudgeCommand(ctx, nil, row.args, io.Discard); err == nil || errors.Is(err, fs.ErrNotExist) != row.reads {
			t.Errorf("%s ends in %v, want it to reach the record: %t", row.name, err, row.reads)
		}
	}
	made := []string{"-check", "h-v-api-audit", "-record", filepath.Join("testdata", "api-audit-control-record-last-20-out.json")}
	if err := runJudgeCommand(ctx, nil, append(slices.Clone(made), "-copy-of", filepath.Join("testdata", "api-audit-control-record.json")), io.Discard); err != nil {
		t.Errorf("the made copy beside its record: %v", err)
	}
	if err := runJudgeCommand(ctx, nil, made, io.Discard); err == nil {
		t.Error("the made copy passes with no record it was changed from")
	}
}

func TestTheJudgeReadsEndedManagerJobRecords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	read := func(name string) ManagerJobRecord {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("testdata", "captured", "manager", name))
		if err != nil {
			t.Fatal(err)
		}
		job, err := ParseManagerJobRecord(data)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return job
	}
	const run, failRun = "spike-20261209-234456", "spike-fail-20261209-234456"

	active := read("active.json")
	if active.RunID != run || active.Active != 1 || active.Complete || active.Failed || active.Ended() {
		t.Fatalf("active.json reads %+v", active)
	}
	if err := VerifyManagerJobRecord(active, run, nil); err == nil || !strings.Contains(err.Error(), "still active") {
		t.Errorf("an active Job record is accepted (%v)", err)
	}
	complete := read("complete.json")
	if complete.RunID != run || !complete.Complete || complete.Failed || !complete.Ended() || complete.CompletionTime == nil ||
		complete.Name != "envoy-spike-spike-20261209-234456-fzbcm" || complete.UID != "e5bcbdae-5f9e-4332-b4b0-554013ab67b2" || complete.Namespace != "builds" {
		t.Fatalf("complete.json reads %+v", complete)
	}
	failed := read("failed.json")
	if failed.RunID != failRun || !failed.Failed || failed.Complete || !failed.Ended() || failed.FailedCount != 2 {
		t.Fatalf("failed.json reads %+v", failed)
	}
	for _, tc := range []struct {
		job ManagerJobRecord
		run string
	}{{complete, run}, {failed, failRun}} {
		if err := VerifyManagerJobRecord(tc.job, tc.run, nil); err != nil {
			t.Errorf("the ended Job %s of run %s is refused: %v", tc.job.Name, tc.run, err)
		}
	}
	if err := VerifyManagerJobRecord(failed, run, nil); err == nil {
		t.Error("the Job record of run " + failRun + " is accepted for run " + run)
	}

	endOf := func(runID string, job ManagerJobRecord) *EndRecord {
		m := judgeRunOf("h-v-job")
		m["run_id"] = runID
		m["job"] = jobj{"namespace": job.Namespace, "name": job.Name, "uid": job.UID, "pod_name": job.Name + "-zd5xm"}
		return judgeRecordOf(t, m)
	}
	if err := VerifyManagerJobRecord(complete, run, endOf(run, complete)); err != nil {
		t.Errorf("the end record of the Job's own run is refused: %v", err)
	}
	workerEnd := endOf(run, complete)
	workerEnd.Job.UID = "worker-cluster-uid-1"
	if err := VerifyManagerJobRecord(complete, run, workerEnd); err != nil {
		t.Errorf("an end record with a distinct worker-cluster Job UID is refused: %v", err)
	}
	emptyUIDEnd := endOf(run, complete)
	emptyUIDEnd.Job.UID = ""
	if err := VerifyManagerJobRecord(complete, run, emptyUIDEnd); err == nil {
		t.Error("an end record with an empty Job UID is accepted")
	}
	if err := VerifyManagerJobRecord(complete, "", endOf("another-run-1", complete)); err == nil {
		t.Error("a final record of another run is accepted")
	}
	if _, err := JudgeRecord(ctx, "h-v-job", endOf("another-run-1", complete), JudgeOptions{JobRecord: &complete}); err == nil {
		t.Error("the judge reads a final record of another run")
	}
	if err := VerifyManagerJobRecord(complete, run, endOf(run, failed)); err == nil {
		t.Error("a final record naming another Job is accepted")
	}
	if _, err := JudgeRecord(ctx, "h-v-job", endOf(run, complete), JudgeOptions{RunID: run, JobRecord: &active}); err == nil {
		t.Error("the judge reads a run whose Job record is still active")
	}

	started, err := json.Marshal(StartedRecord{Schema: ResultsSchema, RunID: run, Status: StatusStarted, StartedAt: judgeT0,
		Attempt: StartedAttempt{PodUID: "pod-1", DeadlineAt: judgeT0.Add(time.Hour)},
		Job:     JobRecord{Namespace: complete.Namespace, Name: complete.Name, UID: complete.UID},
		Run:     RunMeta{File: "runs/h-v-job-9c715778.yaml", Checks: []string{"h-v-job"}, Variant: VariantNormal}})
	if err != nil {
		t.Fatal(err)
	}
	store := judgeTestStore{RunPrefix("folder", run) + "pod-1/" + startedObject: started}
	if state, err := ReadAttemptState(ctx, store, RunPrefix("folder", run), active.Ended()); err != nil || state.Newest.State != StatusStarted {
		t.Errorf("under an active Job the attempt reads %+v (%v)", state.Newest, err)
	}
	state, err := ReadAttemptState(ctx, store, RunPrefix("folder", run), complete.Ended())
	if err != nil || state.Newest.Row != "A5" || state.Newest.End != nil {
		t.Fatalf("once the Job ended the attempt reads %+v (%v)", state.Newest, err)
	}
	report, err := JudgeRecord(ctx, "h-v-job", state.Newest.End, JudgeOptions{RunID: run, JobRecord: &complete, State: &state})
	if err != nil {
		t.Fatal(err)
	}
	if report.Passed || report.Status != ReportKilled || !report.JobEnded || !holdsEachRequiredClause(report) || len(report.Attempts) != 1 {
		t.Errorf("the killed attempt reads %+v", report)
	}
	for _, v := range report.Clauses {
		if v.Status != ClauseFail || !strings.Contains(v.Detail, "A5") {
			t.Errorf("%s of the killed attempt reads %s (%s)", v.ID, v.Status, v.Detail)
		}
	}
	if _, err := JudgeRecord(ctx, "h-v-job", nil, JudgeOptions{RunID: run}); err == nil {
		t.Error("the judge reads a missing end object with no ended Job record as killed")
	}
}

const timingTestFile = "runs/timings.yaml"

func timingTestRunFiles(phases ...string) fstest.MapFS {
	var file jobj
	if err := yaml.Unmarshal(made(committedRunFiles.ReadFile("runs/h-v-events.yaml")), &file); err != nil {
		panic(err)
	}
	var stated []any
	for _, name := range phases {
		stated = append(stated, jobj{"name": name, "profile": judgeTestVersion, "scale": "1", "ramp": "1m", "duration": "10m"})
	}
	file["phases"] = stated
	return fstest.MapFS{timingTestFile: {Data: workloadRaw(file)}}
}

func timingTestRunFile(w *loadWorkload, phases ...string) {
	w.oc.Recorder.Run = made(statedRun(timingTestRunFiles(phases...), RunMeta{File: timingTestFile, Effective: map[string]any{"results_folder": "made"}}, w.oc.Recorder.Harness.Commit)).meta
}

func timingTestVerdict(t *testing.T, record *EndRecord, reader ObjectReader) ClauseVerdict {
	t.Helper()
	var phases []string
	for _, phase := range madeJSON[[]RunPhase](record.Run.Effective["phases"]) {
		phases = append(phases, phase.Name)
	}
	report, err := sideAJudges().judge(context.Background(), "h-v-event-faults", record, JudgeOptions{Attempt: reader, RunFiles: timingTestRunFiles(phases...)})
	if err != nil {
		t.Fatal(err)
	}
	for _, verdict := range report.Clauses {
		if verdict.ID == "events.timings" {
			return verdict
		}
	}
	t.Fatal("the real event judge gave no timing verdict")
	return ClauseVerdict{}
}

func TestTimingVerdictsRequireIndividualObservations(t *testing.T) {
	t.Parallel()
	w, store := timingTestWorkload(t)
	phase := timingTestPhase(t, w, "one-times", 0)
	timingTestRecoveries(t, w, phase)
	w.phases = append(w.phases, phaseRecordOf(t, phase))
	timingTestRunFile(w, "one-times")
	sections := w.sections(nil)
	_, endRef, err := w.oc.Recorder.FinalizeAndPublish(context.Background(), FinalizeConfig{LoadOffered: true, Load: &sections})
	if err != nil {
		t.Fatal(err)
	}
	read := func() *EndRecord {
		end := storedEnd(t, store, endRef.Object)
		return &end
	}
	judge := func(record *EndRecord, reader ObjectReader) ClauseVerdict {
		return timingTestVerdict(t, record, reader)
	}
	if verdict := judge(read(), store); verdict.Status != ClausePass {
		t.Fatalf("real collector and RunEvent observations did not establish timing coverage: %+v", verdict)
	}
	t.Run("a record alone is not the individual evidence", func(t *testing.T) {
		if verdict := judge(read(), nil); verdict.Status == ClausePass {
			t.Fatalf("summary-only evidence passed: %+v", verdict)
		}
	})
	t.Run("old captured summaries remain readable but cannot prove each timing", func(t *testing.T) {
		end := read()
		var phases []map[string]any
		if err := json.Unmarshal(end.Phases, &phases); err != nil {
			t.Fatal(err)
		}
		delete(phases[0], "request_answers")
		end.Phases = workloadRaw(phases)
		summary, err := SummarizeR3(*end)
		if err != nil || len(summary.Phases) != 1 || summary.Phases[0].Answers.SendDirect.Count != 1 {
			t.Fatalf("an old aggregate reader stopped working: %+v %v", summary, err)
		}
		if verdict := judge(end, store); verdict.Status == ClausePass {
			t.Fatalf("an old summary without request observations passed: %+v", verdict)
		}
	})
	t.Run("an aggregate inconsistent with actual answers fails", func(t *testing.T) {
		end := read()
		var phases []map[string]any
		_ = json.Unmarshal(end.Phases, &phases)
		phases[0]["answers"].(map[string]any)["send_direct"].(map[string]any)["max_ms"] = 123456
		end.Phases = workloadRaw(phases)
		if verdict := judge(end, store); verdict.Status != ClauseFail || !strings.Contains(verdict.Detail, "aggregate differs") {
			t.Fatalf("an inconsistent answer aggregate passed: %+v", verdict)
		}
	})
	for _, control := range []string{"drop one recipient", "use storage as the kill origin"} {
		t.Run(control, func(t *testing.T) {
			end := read()
			changed := newMemoryStore()
			dropped := false
			var replacementSamples []float64
			for i, ref := range end.EventParts {
				lines := timingTestLines(t, store, []string{ref.Object})
				var data strings.Builder
				for _, line := range lines {
					if line.Kind == "next_delivery" {
						var observation SessionTiming
						if err := json.Unmarshal(line.Value, &observation); err != nil {
							t.Fatal(err)
						}
						if control == "drop one recipient" && !dropped {
							dropped = true
							continue
						}
						if control == "use storage as the kill origin" && observation.ObservedAt != nil {
							observation.OriginAt = observation.StoredAt
							observation.MS = new(float64(observation.ObservedAt.Sub(*observation.StoredAt)) / float64(time.Millisecond))
							replacementSamples = append(replacementSamples, *observation.MS)
							line.Value = workloadRaw(observation)
						}
					}
					data.Write(workloadRaw(line))
					data.WriteByte('\n')
				}
				replacement, err := changed.InsertOnce(context.Background(), ref.Object, "application/x-ndjson", []byte(data.String()))
				if err != nil {
					t.Fatal(err)
				}
				end.EventParts[i] = replacement
			}
			if control == "use storage as the kill origin" {
				var events map[string][]map[string]any
				if err := json.Unmarshal(end.Events, &events); err != nil {
					t.Fatal(err)
				}
				events["kill_delivering_replica"][0]["next_delivery"] = latencySummary(replacementSamples)
				end.Events = workloadRaw(events)
			}
			verdict := judge(end, changed)
			if verdict.Status != ClauseFail {
				t.Fatalf("%s was not rejected: %+v", control, verdict)
			}
			if control == "drop one recipient" && (!dropped || !strings.Contains(verdict.Detail, "individual sessions")) {
				t.Fatalf("the missing-recipient control did not exercise coverage: %+v", verdict)
			}
			if control == "use storage as the kill origin" && !strings.Contains(verdict.Detail, "different origin") {
				t.Fatalf("the storage-origin control did not exercise the actual kill origin: %+v", verdict)
			}
		})
	}
	for _, field := range []string{"registration_transcripts", "recipient_transcripts", "session_stops"} {
		t.Run("unreadable "+field+" cannot prove timing", func(t *testing.T) {
			end := read()
			var phases []map[string]any
			if err := json.Unmarshal(end.Phases, &phases); err != nil {
				t.Fatal(err)
			}
			phases[0][field] = map[string]any{"not": "a transcript array"}
			end.Phases = workloadRaw(phases)
			if verdict := judge(end, store); verdict.Status != ClauseFail || !strings.Contains(verdict.Detail, field+" timing evidence") {
				t.Fatalf("unreadable transcript evidence established timing coverage: %+v", verdict)
			}
		})
	}
}

// A profile's recipients make no HTTP topic publish, so its publish timings are its native
// publishes'. The verdict takes them, keeps each transport's outcome its own, and refuses a row
// with another transport's outcome even where the aggregate agrees with the row.
func TestTimingVerdictsKeepHTTPAndNativeOutcomesDistinct(t *testing.T) {
	t.Parallel()
	w, store := timingTestWorkload(t)
	phase := nativeTimingTestPhase(t, w, "native-times", 0)
	timingTestRecoveries(t, w, phase)
	w.phases = append(w.phases, phaseRecordOf(t, phase))
	timingTestRunFile(w, "native-times")
	sections := w.sections(nil)
	_, endRef, err := w.oc.Recorder.FinalizeAndPublish(context.Background(), FinalizeConfig{LoadOffered: true, Load: &sections})
	if err != nil {
		t.Fatal(err)
	}
	read := func() *EndRecord {
		end := storedEnd(t, store, endRef.Object)
		return &end
	}
	answers := phase["answers"].(R3Answers)
	if !maps.Equal(answers.Publish.ByStatus, map[string]int{answerPubAck: 1, answerPublishError: 2, answerFlushed: 1}) ||
		!maps.Equal(answers.SendDirect.ByStatus, map[string]int{"200": 1}) || !maps.Equal(answers.SendRole.ByStatus, map[string]int{"200": 1}) {
		t.Fatalf("the aggregates do not keep each transport's own outcome: %+v", answers)
	}
	if verdict := timingTestVerdict(t, read(), store); verdict.Status != ClausePass {
		t.Fatalf("the native publishes a profile makes did not establish its publish timings: %+v", verdict)
	}
	schema := resultsSchema(t, "#/$defs/event_part_line")
	requests := 0
	for _, line := range timingTestLines(t, store, phase["request_answers"].(ObservationParts).Parts) {
		if line.Kind == "request_answer" {
			requests++
			if err := eventPartLineSchemaError(schema, line); err != nil {
				t.Fatalf("a written request answer violates event_part_line: %v", err)
			}
		}
	}
	if requests != 9 {
		t.Fatalf("the phase wrote %d request answers, want its 3 HTTP requests and 6 native publishes", requests)
	}
	rewrite := func(t *testing.T, change func(row jobj) bool) (*EndRecord, ObjectReader, []timingTestLine) {
		t.Helper()
		end := read()
		changed := newMemoryStore()
		samples := map[string][]float64{}
		statuses := map[string]map[string]int{"send_direct": {}, "send_role": {}, "publish": {}, "webhook": {}}
		count := 0
		var lines []timingTestLine
		for i, ref := range end.EventParts {
			var data strings.Builder
			for _, line := range timingTestLines(t, store, []string{ref.Object}) {
				if line.Kind == "request_answer" {
					var row jobj
					if err := json.Unmarshal(line.Value, &row); err != nil {
						t.Fatal(err)
					}
					if !change(row) {
						continue
					}
					line.Value = workloadRaw(row)
					lines = append(lines, line)
					if row["phase"] == "native-times" {
						count++
						if row["window"] == "steady" && row["control"] != true {
							kind := row["request_kind"].(string)
							samples[kind] = append(samples[kind], row["answer_ms"].(float64))
							statuses[kind][row["status"].(string)]++
						}
					}
				}
				data.Write(workloadRaw(line))
				data.WriteByte('\n')
			}
			replacement, err := changed.InsertOnce(context.Background(), ref.Object, "application/x-ndjson", []byte(data.String()))
			if err != nil {
				t.Fatal(err)
			}
			end.EventParts[i] = replacement
		}
		var phases []map[string]any
		if err := json.Unmarshal(end.Phases, &phases); err != nil {
			t.Fatal(err)
		}
		summary := func(kind string) AnswerSummary {
			return AnswerSummary{LatencySummary: latencySummary(samples[kind]), ByStatus: statuses[kind]}
		}
		phases[0]["answers"] = R3Answers{SendDirect: summary("send_direct"), SendRole: summary("send_role"), Publish: summary("publish"), Webhook: summary("webhook")}
		phases[0]["request_answers"].(map[string]any)["count"] = count
		end.Phases = workloadRaw(phases)
		return end, changed, lines
	}
	nativeRow := func(transport, status string) func(jobj) bool {
		return func(row jobj) bool { return row["transport"] == transport && row["status"] == status }
	}
	httpRow := func(kind string) func(jobj) bool {
		return func(row jobj) bool { return row["transport"] == answerHTTP && row["request_kind"] == kind }
	}
	for _, control := range []struct {
		name string
		row  func(jobj) bool
		edit func(jobj)
	}{
		{"a PubAck read as HTTP 200", nativeRow(answerJetStream, answerPubAck), func(row jobj) { row["status"] = "200"; delete(row, "stream_seq") }},
		{"a PubAck with no stream sequence", nativeRow(answerJetStream, answerPubAck), func(row jobj) { delete(row, "stream_seq") }},
		{"a refused publish read as an HTTP transport error", nativeRow(answerJetStream, answerPublishError), func(row jobj) { row["status"] = "transport_error" }},
		{"a refused JetStream publish read as a core flush", nativeRow(answerJetStream, answerPublishError), func(row jobj) { row["status"] = answerFlushed }},
		{"a core flush read as a PubAck", nativeRow(answerCore, answerFlushed), func(row jobj) { row["status"], row["stream_seq"] = answerPubAck, 1 }},
		{"a native publish under an unknown transport", nativeRow(answerCore, answerFlushed), func(row jobj) { row["transport"] = "smtp" }},
		{"a native publish with an HTTP target", nativeRow(answerJetStream, answerPubAck), func(row jobj) { row["route"] = "/v1/messages/publish" }},
		{"an HTTP answer read as a PubAck", httpRow("send_direct"), func(row jobj) { row["status"] = answerPubAck }},
		{"an HTTP status abc", httpRow("send_direct"), func(row jobj) { row["status"] = "abc" }},
		{"an HTTP status +200", httpRow("send_direct"), func(row jobj) { row["status"] = "+200" }},
		{"an HTTP status 0200", httpRow("send_direct"), func(row jobj) { row["status"] = "0200" }},
		{"an HTTP answer that names a native subject", httpRow("send_role"), func(row jobj) { row["subject"] = "notifications.role.holder" }},
		{"an HTTP answer claimed by a native transport", httpRow("webhook"), func(row jobj) { row["transport"] = answerJetStream }},
	} {
		t.Run(control.name, func(t *testing.T) {
			edited := 0
			end, reader, lines := rewrite(t, func(row jobj) bool {
				if edited == 0 && control.row(row) {
					control.edit(row)
					edited++
				}
				return true
			})
			if edited != 1 {
				t.Fatal("the control found no row to edit")
			}
			verdict := timingTestVerdict(t, end, reader)
			if verdict.Status != ClauseFail || !strings.Contains(verdict.Detail, "invalid answer time or status") || strings.Contains(verdict.Detail, "aggregate differs") {
				t.Fatalf("a row with another transport's outcome was not refused on its own: %+v", verdict)
			}
			refused := 0
			for _, line := range lines {
				if eventPartLineSchemaError(schema, line) != nil {
					refused++
				}
			}
			if refused != 1 {
				t.Fatalf("event_part_line refused %d request answers, want the edited one", refused)
			}
		})
	}
	t.Run("captured HTTP rows that name no transport are still HTTP answers", func(t *testing.T) {
		stripped := 0
		end, reader, lines := rewrite(t, func(row jobj) bool {
			if row["transport"] == answerHTTP {
				delete(row, "transport")
				stripped++
			}
			return true
		})
		if verdict := timingTestVerdict(t, end, reader); stripped != 3 || verdict.Status != ClausePass {
			t.Fatalf("captured HTTP rows stopped reading as HTTP answers: %d stripped, %+v", stripped, verdict)
		}
		for _, line := range lines {
			if err := eventPartLineSchemaError(schema, line); err != nil {
				t.Fatalf("a captured HTTP row violates event_part_line: %v", err)
			}
		}
	})
	t.Run("without its native publishes the phase has no publish answer times", func(t *testing.T) {
		dropped := 0
		end, reader, _ := rewrite(t, func(row jobj) bool {
			if row["transport"] == answerHTTP {
				return true
			}
			dropped++
			return false
		})
		verdict := timingTestVerdict(t, end, reader)
		if dropped != 6 || verdict.Status != ClauseFail || !strings.Contains(verdict.Detail, "has no publish answer times") ||
			strings.Contains(verdict.Detail, "aggregate differs") || strings.Contains(verdict.Detail, "individual request answers") {
			t.Fatalf("the missing native publishes were not the failure: %d dropped, %+v", dropped, verdict)
		}
	})
}

func TestTimingVerdictsRejectAnotherSessionsRecord(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		w, store := timingTestWorkload(t)
		previous := timingTestPhase(t, w, "previous", 0)
		e, s, _ := newEventTestContext(t, 6)
		clock := &eventTestClock{at: previous["started_at"].(time.Time).Add(time.Millisecond)}
		e.Now, e.Sleep, s.sent = clock.Now, clock.Sleep, clock.Now
		s.now = func() time.Time {
			if err := clock.Sleep(ctx, time.Nanosecond); err != nil {
				t.Fatal(err)
			}
			return clock.Now()
		}
		for i := range s.registrations {
			s.registrations[i].At = clock.Now()
		}
		previous["registration_transcripts"] = s.Registrations()
		previous["recipient_transcripts"] = []FrameTranscript{}
		previous["session_stops"] = []StopTranscript{}
		time.Sleep(2 * time.Second)
		current := timingTestPhase(t, w, "current", 1)
		if err := clock.Sleep(ctx, current["started_at"].(time.Time).Sub(clock.Now())); err != nil {
			t.Fatal(err)
		}
		s.registrations = nil
		s.answer(s.specs["s0"], time.Time{})
		if _, err := RunEvent(ctx, e, ScheduledEvent{Name: "clean_stop", Phase: "current", Params: map[string]any{"sessions": 1}}); err != nil {
			t.Fatal(err)
		}
		timingTestRecoveryEvents(t, w, current, e, s)
		if _, err := e.StoreMessages(ctx, []string{s.specs["s1"].Listener}, []string{"s1"}, 1); err != nil {
			t.Fatal(err)
		}
		if err := clock.Sleep(ctx, current["ended_at"].(time.Time).Add(-100*time.Nanosecond).Sub(clock.Now())); err != nil {
			t.Fatal(err)
		}
		if err := s.StartSession(ctx, SessionSpec{ID: "later", Listener: "r1"}); err != nil {
			t.Fatal(err)
		}
		current["registration_transcripts"], current["recipient_transcripts"] = s.Registrations(), s.Transcripts()
		current["session_stops"] = append([]StopTranscript{}, s.stops...)
		w.phases = append(w.phases, phaseRecordOf(t, previous), phaseRecordOf(t, current))
		timingTestRunFile(w, "previous", "current")
		sections := w.sections(nil)
		_, ref, err := w.oc.Recorder.FinalizeAndPublish(ctx, FinalizeConfig{LoadOffered: true, Load: &sections})
		if err != nil {
			t.Fatal(err)
		}
		end := storedEnd(t, store, ref.Object)
		if verdict := timingTestVerdict(t, &end, store); verdict.Status != ClausePass {
			t.Fatalf("carried sessions, the successful stop and the later registration have the wrong boundaries: %+v", verdict)
		}
		for _, control := range []struct {
			kind, replacement string
		}{
			{"next_delivery", "s1"},
			{"next_delivery", "s0"},
			{"next_delivery", "later"},
			{"current_again", "s0"},
			{"current_again", "later"},
		} {
			func() {
				changedEnd := storedEnd(t, store, ref.Object)
				changedStore := newMemoryStore()
				replaced, count, missing := false, 0, 0
				var samples []float64
				for i, part := range changedEnd.EventParts {
					var data strings.Builder
					for _, line := range timingTestLines(t, store, []string{part.Object}) {
						if line.Kind == control.kind {
							var observation SessionTiming
							if err := json.Unmarshal(line.Value, &observation); err != nil {
								t.Fatal(err)
							}
							count++
							if !replaced {
								replaced = true
								observation.SessionID = control.replacement
								observation.ListenerInstance = "r1"
								observation.ObservedAt, observation.MS = nil, nil
								observation.StreamSeq, observation.StoredAt = nil, nil
								if control.kind == "next_delivery" {
									var first *FrameTranscript
									for j := range s.frames {
										frame := &s.frames[j]
										if frame.SessionID == control.replacement && !frame.ReceivedAt.Before(*observation.OriginAt) &&
											!frame.ReceivedAt.After(observation.ThroughAt) && (first == nil || frame.ReceivedAt.Before(first.ReceivedAt)) {
											first = frame
										}
									}
									if first != nil {
										observation.ListenerInstance = first.ListenerInstance
										observation.ObservedAt = new(first.ReceivedAt)
										observation.MS = new(float64(first.ReceivedAt.Sub(*observation.OriginAt)) / float64(time.Millisecond))
										observation.StreamSeq, observation.StoredAt = new(first.StreamSeq), new(first.StoredAt)
									}
								}
								line.Value = workloadRaw(observation)
							}
							if observation.MS == nil {
								missing++
							} else {
								samples = append(samples, *observation.MS)
							}
						}
						data.Write(workloadRaw(line))
						data.WriteByte('\n')
					}
					replacement, err := changedStore.InsertOnce(ctx, part.Object, "application/x-ndjson", []byte(data.String()))
					if err != nil {
						t.Fatal(err)
					}
					changedEnd.EventParts[i] = replacement
				}
				eventName, summaryName, missingName := "reconnect_all", "current_again", "not_current"
				if control.kind == "next_delivery" {
					eventName, summaryName, missingName = "kill_delivering_replica", "next_delivery", "no_delivery"
				}
				var events map[string][]map[string]any
				if err := json.Unmarshal(changedEnd.Events, &events); err != nil {
					t.Fatal(err)
				}
				event := events[eventName][0]
				cited := int(event["timing_observations"].(map[string]any)["count"].(float64))
				if !replaced || count != cited || len(samples)+missing != cited {
					t.Fatalf("the control did not retain the exact original count: replaced=%t rows=%d cited=%d", replaced, count, cited)
				}
				event[summaryName], event[missingName] = latencySummary(samples), missing
				changedEnd.Events = workloadRaw(events)
				verdict := timingTestVerdict(t, &changedEnd, changedStore)
				if verdict.Status != ClauseFail || !strings.Contains(verdict.Detail, "unexpected session") ||
					!strings.Contains(verdict.Detail, control.replacement) {
					t.Fatalf("a same-count wrong-recipient substitution passed: %+v", verdict)
				}
			}()
		}
	})
}

func TestTheJudgeAcceptsOnlyRegisteredControlExits(t *testing.T) {
	t.Parallel()
	const check, target = "h-v-job", "job.profile"
	m, _ := CheckClauseManifest(check)
	required, err := m.RequiredClauses("normal")
	if err != nil || !slices.Contains(required, target) {
		t.Fatalf("normal clauses %v (%v) lack %s", required, err, target)
	}
	want, err := ExpandExpectedFailures(check, []string{target})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name     string
		executor string
		matched  bool
		clause   ClauseStatus
		change   func(*EndRecord)
		passed   bool
		called   bool
		clean    bool
	}{
		{"matched control", ExecutorExternalTest, true, ClauseFail, nil, true, true, false},
		{"no registered callback", "", true, ClauseFail, nil, false, false, false},
		{"another executor's callback", "another-executor", true, ClauseFail, nil, false, false, false},
		{"unmatched control", ExecutorExternalTest, false, ClauseFail, nil, false, true, false},
		{"incomplete evidence", ExecutorExternalTest, true, ClauseIncomplete, nil, false, false, false},
		{"unexpected failed clause", ExecutorExternalTest, true, ClauseFail, nil, false, false, true},
		{"no expected failure", ExecutorExternalTest, true, ClausePass, nil, false, false, true},
		{"incomplete attempt", ExecutorExternalTest, true, ClauseFail, func(e *EndRecord) {
			e.Status = StatusIncomplete
		}, false, false, false},
		{"failed attempt", ExecutorExternalTest, true, ClauseFail, func(e *EndRecord) {
			e.Status = StatusFailed
		}, false, false, false},
		{"execution failure", ExecutorExternalTest, true, ClauseFail, func(e *EndRecord) {
			e.Failures = append(e.Failures, FailureRecord{Kind: "execution", Detail: "capture failed"})
		}, false, false, false},
		{"missing artifact", ExecutorExternalTest, true, ClauseFail, func(e *EndRecord) {
			e.Execution.Artifacts = nil
		}, false, false, false},
		{"timed-out child", ExecutorExternalTest, true, ClauseFail, func(e *EndRecord) {
			e.Execution.Exit.TimedOut = true
		}, false, false, false},
		{"signalled child", ExecutorExternalTest, true, ClauseFail, func(e *EndRecord) {
			e.Execution.Exit.Signal = new("SIGTERM")
		}, false, false, false},
		{"failed finalizer beside exit zero", ExecutorExternalTest, true, ClauseFail, func(e *EndRecord) {
			e.Execution.Exit.Code = new(0)
			e.Finalizers = append(e.Finalizers, FinalizerResult{Name: "control", Observer: "core", Verdict: VerdictFail})
		}, false, false, false},
		{"failed finalizer beside nonzero exit", ExecutorExternalTest, true, ClauseFail, func(e *EndRecord) {
			e.Finalizers = append(e.Finalizers, FinalizerResult{Name: "control", Observer: "core", Verdict: VerdictFail})
		}, false, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			reg := newJudgeRegistry()
			reg.addCheck(check, "", func(_ context.Context, in *JudgeInput) ([]ClauseVerdict, error) {
				out := make([]ClauseVerdict, 0, len(in.Required))
				for _, id := range in.Required {
					status := ClausePass
					if slices.Contains(want, id) {
						status = row.clause
					}
					out = append(out, ClauseVerdict{ID: id, Status: status, Detail: "test verdict"})
				}
				return out, nil
			})
			called := false
			if row.executor != "" {
				reg.addControlExit(row.executor, func(e *EndRecord, expected []string) bool {
					called = true
					return e.Execution.Extension["matched"] == true && slices.Equal(expected, want)
				})
			}
			base := judgeRunOf(check)
			if !row.clean {
				base = expectingFailures(base, target)
			}
			base["execution"] = judgeExternal(1, jlist("control.json"), jobj{"schema": 1, "matched": row.matched})
			end, opts, err := judgeInputs(base, JudgeOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if row.change != nil {
				row.change(end)
			}
			report, err := reg.judge(context.Background(), check, end, opts)
			if err != nil {
				t.Fatal(err)
			}
			if report.Passed != row.passed || called != row.called {
				t.Fatalf("passed %t, callback called %t, want %t/%t: %s", report.Passed, called, row.passed, row.called, report.Error)
			}
			if end.Succeeded() {
				t.Fatal("the control's execution was relabelled a success")
			}
		})
	}
}

func TestProfileComparisonChecksEachComponentAtTwentyPercent(t *testing.T) {
	t.Parallel()
	profile := ProfileAxes{
		RecipientsPerMessageByKind: RecipientsAxis{
			Value: map[string][]RecipientBucket{
				RecipientSession:        {{Recipients: 0, Share: 0.75}, {Recipients: 2, Share: 0.25}},
				RecipientRole:           {{Recipients: 0, Share: 0.75}, {Recipients: 1, Share: 0.25}},
				RecipientServiceDurable: {{Recipients: 2, Share: 1}},
			},
			ServiceMean: ScalarAxis{Value: 5},
		},
		WebhookDeliveriesPerS: WebhooksAxis{
			Value:               map[string]map[string]float64{"github": {"push": 1, "check_run": 3}, "slack": {"event_callback": 2}},
			GitHubBusiestMinute: ScalarAxis{Value: 100},
		},
	}
	want := profileComponents(profile)
	for _, row := range []struct {
		name        string
		axis        string
		change      func(*OfferedMeasures)
		differences int
	}{
		{"baseline", "webhook_deliveries_per_s", func(*OfferedMeasures) {}, 0},
		{"service at lower bound", "recipients_per_message_by_kind", func(m *OfferedMeasures) { m.RecipientsPerMessageByKind[RecipientServiceDurable] = 4 }, 0},
		{"service at upper bound", "recipients_per_message_by_kind", func(m *OfferedMeasures) { m.RecipientsPerMessageByKind[RecipientServiceDurable] = 6 }, 0},
		{"service below lower bound", "recipients_per_message_by_kind", func(m *OfferedMeasures) { m.RecipientsPerMessageByKind[RecipientServiceDurable] = 3.99 }, 1},
		{"service above upper bound", "recipients_per_message_by_kind", func(m *OfferedMeasures) { m.RecipientsPerMessageByKind[RecipientServiceDurable] = 6.01 }, 1},
		{"physical service mean is not the target", "recipients_per_message_by_kind", func(m *OfferedMeasures) { m.RecipientsPerMessageByKind[RecipientServiceDurable] = 2 }, 1},
		{"session histogram mean still checked", "recipients_per_message_by_kind", func(m *OfferedMeasures) { m.RecipientsPerMessageByKind[RecipientSession] = 0.75 }, 1},
		{"role histogram mean still checked", "recipients_per_message_by_kind", func(m *OfferedMeasures) { m.RecipientsPerMessageByKind[RecipientRole] = 0.5 }, 1},
		{"GitHub minute at lower bound", "webhook_deliveries_per_s", func(m *OfferedMeasures) { m.GitHubBusiestMinute = 80 }, 0},
		{"GitHub minute at upper bound", "webhook_deliveries_per_s", func(m *OfferedMeasures) { m.GitHubBusiestMinute = 120 }, 0},
		{"GitHub minute below lower bound", "webhook_deliveries_per_s", func(m *OfferedMeasures) { m.GitHubBusiestMinute = 79 }, 1},
		{"GitHub minute above upper bound", "webhook_deliveries_per_s", func(m *OfferedMeasures) { m.GitHubBusiestMinute = 121 }, 1},
		{"GitHub minute absent", "webhook_deliveries_per_s", func(m *OfferedMeasures) { m.GitHubBusiestMinute = 0 }, 1},
		{"event rates cannot cancel", "webhook_deliveries_per_s", func(m *OfferedMeasures) {
			m.WebhookDeliveriesPerS["github"]["push"] = 1.25
			m.WebhookDeliveriesPerS["github"]["check_run"] = 2.75
		}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			offered := OfferedMeasures{
				RecipientsPerMessageByKind: map[string]float64{RecipientSession: 0.5, RecipientRole: 0.25, RecipientServiceDurable: 5},
				WebhookDeliveriesPerS:      map[string]map[string]float64{"github": {"push": 1, "check_run": 3}, "slack": {"event_callback": 2}},
				GitHubBusiestMinute:        100,
			}
			row.change(&offered)
			if got := axisDiffers(offeredComponents(offered), want, row.axis, 1, 0.20, 0); len(got) != row.differences {
				t.Errorf("%s comparison = %v, want %d differences", row.axis, got, row.differences)
			}
		})
	}
}

func TestLegacyProfileComparisonKeepsDeclaredTargets(t *testing.T) {
	t.Parallel()
	profile := ProfileAxes{
		RecipientsPerMessageByKind: RecipientsAxis{
			Value: map[string][]RecipientBucket{
				RecipientSession:        {{Recipients: 0, Share: 0.75}, {Recipients: 2, Share: 0.25}},
				RecipientRole:           {{Recipients: 0, Share: 0.75}, {Recipients: 1, Share: 0.25}},
				RecipientServiceDurable: {{Recipients: 2, Share: 1}},
			},
		},
		WebhookDeliveriesPerS: WebhooksAxis{Value: map[string]map[string]float64{"github": {"push": 1}}},
	}
	want := profileComponents(profile)
	for _, row := range []struct {
		name        string
		axis        string
		serviceMean float64
		minute      float64
		push        float64
		slack       float64
		differences int
	}{
		{"declared histogram and observed GitHub minute", "recipients_per_message_by_kind", 2, 10, 1, 0, 0},
		{"declared service mean is still enforced", "recipients_per_message_by_kind", 3, 10, 1, 0, 1},
		{"unrequested GitHub minute has no target", "webhook_deliveries_per_s", 2, 100, 1, 0, 0},
		{"absent GitHub minute has no target", "webhook_deliveries_per_s", 2, 0, 1, 0, 0},
		{"declared webhook rate is still enforced", "webhook_deliveries_per_s", 2, 10, 2, 0, 1},
		{"undeclared webhook event is still refused", "webhook_deliveries_per_s", 2, 10, 1, 1, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			offered := OfferedMeasures{
				RecipientsPerMessageByKind: map[string]float64{RecipientSession: 0.5, RecipientRole: 0.25, RecipientServiceDurable: row.serviceMean},
				WebhookDeliveriesPerS:      map[string]map[string]float64{"github": {"push": row.push}},
				GitHubBusiestMinute:        row.minute,
			}
			if row.slack > 0 {
				offered.WebhookDeliveriesPerS["slack"] = map[string]float64{"event_callback": row.slack}
			}
			if got := axisDiffers(offeredComponents(offered), want, row.axis, 1, 0.20, 0); len(got) != row.differences {
				t.Errorf("%s comparison = %v, want %d differences", row.axis, got, row.differences)
			}
		})
	}
}

func TestAStoredFamilyMayMissOneMessageOfAShortPhase(t *testing.T) {
	t.Parallel()
	const axis = "stored_per_s_by_family"
	for _, row := range []struct {
		name            string
		axis            string
		steady          time.Duration
		stored, profile float64
		differs         bool
	}{
		{"one message fewer in five minutes", axis, 5 * time.Minute, 3, 3.76, false},
		{"two messages fewer in five minutes", axis, 5 * time.Minute, 2, 3.76, true},
		{"beyond a fifth fewer in twenty minutes", axis, 20 * time.Minute, 11, 15, true},
		{"another axis", "webhook_deliveries_per_s", 5 * time.Minute, 3, 3.76, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			rates := func(n float64) map[string]map[string]float64 {
				return map[string]map[string]float64{row.axis: {"slack": n / row.steady.Seconds()}}
			}
			got := axisDiffers(rates(row.stored), rates(row.profile), row.axis, 1, offeredTolerance, offeredSlack(row.axis, row.steady))
			if (len(got) > 0) != row.differs {
				t.Errorf("%g messages of the %g its profile asks for differ: %v, want %t", row.stored, row.profile, got, row.differs)
			}
		})
	}
}

func TestAPlantedFaultIsKnownByTheWordsOfARealRecord(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		file, clause string
		issues       []string
	}{
		{"runs/controls/audit-nojs-counted.yaml", "audit.step-total", []string{
			"step stepped/0: 13805 advisories against 12556 calls differ by 9.95%, beyond 5%",
			"the steps of phase stepped tally 0 advisories of the account NOJS apart, which sent 1249",
			"step stepped/0: 13805 advisories against 12556 calls of api.total, beyond 5%",
		}},
		{"runs/controls/h-v-profiles-coupled.yaml", "profiles.independent-offer", []string{
			"phase live-sessions/0 planned 12660 of registrations_per_s, and its profile asks for 6375",
			"phase live-sessions/0 planned 38169 of topics_per_session, and its profile asks for 19119.121715076075",
			"phase live-sessions/0 offered registrations_per_s[] 42.57, not 21.25, beyond 20%",
			"phase live-sessions (live_sessions ×2): offered registrations_per_s[] 42.57, not 21.25, beyond 20%",
		}},
	} {
		if why := controlFaults[row.file][row.clause].unshown(row.issues, nil); why != "" {
			t.Errorf("%s, %s: %s", row.file, row.clause, why)
		}
	}
}

func countsOf(m jobj) jobj { return phaseOf(m, 0)["counts"].(jobj) }

func oneFewerDelivered(m jobj) {
	p, c := phaseOf(m, 0), countsOf(m)
	c["delivered"] = c["delivered"].(float64) - 1
	p["stream_bytes_per_delivered"] = p["stream_bytes_read"].(float64) / c["delivered"].(float64)
}

func unreceived(m jobj, list, count string) {
	p := phaseOf(m, 0)
	frames := p["recipient_transcripts"].([]any)
	control := map[any]bool{}
	for _, message := range p["stored_messages"].([]any) {
		control[message.(jobj)["StreamSeq"]] = message.(jobj)["Control"] == true
	}
	i := slices.IndexFunc(frames, func(frame any) bool { return !control[frame.(jobj)["StreamSeq"]] })
	frame := frames[i].(jobj)
	p["recipient_transcripts"] = slices.Delete(frames, i, i+1)
	p[list] = []any{jobj{"session_id": frame["SessionID"], "stream_seq": frame["StreamSeq"], "subject": frame["Subject"], "stored_at": frame["StoredAt"]}}
	c := countsOf(m)
	c[count] = 1
	oneFewerDelivered(m)
	timed := c["storage_to_receipt"].(jobj)
	timed["count"] = timed["count"].(float64) - 1
}
