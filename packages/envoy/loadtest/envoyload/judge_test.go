package envoyload

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type jobj = map[string]any

const (
	judgeTestRun     = "judge-run-1"
	judgeTestVersion = "provisional-measure-2026-12-01"
)

var judgeT0 = time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)

func jt(d time.Duration) string { return judgeT0.Add(d).Format(time.RFC3339Nano) }

func jsha(c byte) string { return strings.Repeat(string(c), 64) }

func jref(name string) jobj {
	return jobj{"object": name, "bytes": 10, "sha256": jsha('e'), "object_generation": "7"}
}

func jread(name string, at time.Duration) jobj {
	return jobj{"started_at": jt(at), "completed_at": jt(at + time.Second), "object": jref(name), "error": nil}
}

func jlatency(count int) jobj {
	return jobj{"count": count, "p50_ms": 5.0, "p99_ms": 9.0, "max_ms": 12.0}
}

func janswers(count int, byStatus jobj) jobj {
	a := jlatency(count)
	a["by_status"] = byStatus
	return a
}

func jlist(items ...string) []any {
	out := make([]any, 0, len(items))
	for _, item := range items {
		out = append(out, item)
	}
	return out
}

func judgeBase(checks ...string) jobj {
	build := func(program string) jobj {
		return jobj{"program": program, "requested": jobj{"kind": "commit", "value": testHarnessCommit}, "commit": testHarnessCommit,
			"digest": nil, "tags": []any{}, "ldflags": []any{}, "flags": jobj{}, "controls": []any{}, "settings": jobj{},
			"before_counters": false, "relay_log_setting": "ENVOY_RELAY_LOG", "binary_sha256": jsha('b'), "error": nil}
	}
	stream := func(name string) jobj {
		return jobj{"stream": name, "parts": []any{}, "bytes": 0, "eof": true, "flushed": true, "errors": []any{}}
	}
	return jobj{
		"schema": 1, "run_id": judgeTestRun, "status": "complete", "failures": []any{},
		"attempt": jobj{"pod_uid": "pod-1", "started_at": jt(0), "ended_at": jt(4 * time.Hour), "deadline_at": jt(5 * time.Hour)},
		"job":     jobj{"namespace": "builds", "name": "envoy-harness-" + judgeTestRun + "-abcde", "uid": "job-uid-1", "pod_name": "envoy-harness-" + judgeTestRun + "-abcde-xyz"},
		"run": jobj{"file": "runs/judge.yaml", "file_sha256": jsha('f'), "checks": jlist(checks...), "variant": "normal", "effective": jobj{},
			"observers": jlist("core"), "observers_override": nil, "expect_fail": []any{}, "must_pass": false, "knobs": jobj{}},
		"harness":      jobj{"commit": testHarnessCommit, "controls": []any{}, "loadgen_sha256": jsha('a'), "go_version": "go1.26.0"},
		"builds":       []any{build("listener"), build("dispatch")},
		"execution":    jobj{"executor": "load"},
		"load_offered": true,
		"event_parts":  []any{jref("events-0.jsonl")},
		"process_output": []any{jobj{"program": "listener", "instance_id": "machine-0-a", "pid": 41, "started_at": jt(time.Minute),
			"streams": []any{stream("stdout"), stream("stderr")}, "wait_result": jobj{"at": jt(50 * time.Minute), "exit_code": 0, "signal": nil, "error": nil}}},
		"finalization": jobj{"workload_cut_at": jt(50 * time.Minute), "stop_started_at": jt(50 * time.Minute), "bound_s": 120,
			"completed_at": jt(51 * time.Minute), "timed_out": false, "order": []any{}},
		"finalizers": []any{jobj{"name": "core.evidence", "observer": "core", "verdict": "pass", "record": jobj{}}},
	}
}

func judgeCluster() jobj {
	var servers []any
	for i := range 3 {
		servers = append(servers, jobj{"name": fmt.Sprintf("nats-%d", i), "server_id": fmt.Sprintf("NSERVER%d", i),
			"client_port": 4222 + i, "monitor_port": 8222 + i, "prof_port": 6060 + i})
	}
	return jobj{
		"nats_server_version": "v2.15.3",
		"chart_archive":       jobj{"path": "infra/internal/natschart/nats-2.15.1.tgz", "sha256": jsha('c')},
		"config_sha256":       jsha('d'),
		"servers":             servers,
		"accounts":            []any{jobj{"name": "ENVOY", "jetstream": true}, jobj{"name": "NOJS", "jetstream": false}},
		"streams":             []any{jobj{"name": "ENVOY_NOTIFICATIONS", "replicas": 3, "read": jread("jsz-page-0.json", 0)}},
	}
}

func judgeOffered() jobj {
	return jobj{
		"live_sessions": 400.0, "session_starts_and_ends_per_min": jobj{"starts": 5.0, "ends": 5.0},
		"stored_per_s_by_family": jobj{"direct": 10.0}, "recipients_per_message_by_kind": jobj{"direct": 1.0},
		"registrations_per_s": 2.0, "topics_per_session": 3.0, "roles_held": 20.0, "role_sends_per_s": 1.0,
		"webhook_deliveries_per_s": jobj{"/webhook/github": jobj{"push": 0.5}}, "burst": 900.0, "question_map_per_s": 85.0,
	}
}

func judgeStepLoad(share float64) jobj {
	return jobj{"load_point": share >= 0.8, "short": []any{}, "lag": jobj{"webhook": jlatency(1200)}, "waited": jobj{"bound": 0, "turn": 0}, "not_started": 0, "refused": jobj{},
		"steady": jobj{"live_sessions": jobj{"planned": 400.0, "sent": 400.0, "accepted": 400.0}, "webhook_deliveries_per_s/github/push": jobj{"planned": 1200.0, "sent": 1200 * share, "accepted": 1200 * share}}}
}

func refuseWebhooks(phase jobj, why string, n int) {
	load := phase["load"].(jobj)
	refused := jobj{"explained": jobj{}, "unexplained": jobj{}}
	refused[why] = jobj{"503": n}
	load["refused"] = jobj{"webhook_deliveries_per_s/github/push": refused}
	load["steady"].(jobj)["webhook_deliveries_per_s/github/push"].(jobj)["accepted"] = 1200.0 - float64(n)
}

func judgePhase(name string) jobj {
	return jobj{
		"name":       name,
		"profile":    jobj{"version": judgeTestVersion, "provisional": true, "scale": "1", "steps": nil, "axes": jobj{}, "seed": 20261201},
		"started_at": jt(0), "ramp_end_at": jt(time.Minute), "ended_at": jt(11 * time.Minute),
		"offered": judgeOffered(), "load": judgeStepLoad(1),
		"counts": jobj{"stored": 1000, "eligible": 2000, "delivered": 2000, "delivered_twice": 0, "lost": 0, "absent": 0, "gaps": 0,
			"storage_to_receipt": jlatency(2000)},
		"lost_deliveries": []any{}, "settled_at": jt(11*time.Minute + 10*time.Second), "comparison_cut_at": jt(11*time.Minute + 11*time.Second),
		"answers": jobj{"send_direct": janswers(10, jobj{"200": 10}), "send_role": janswers(10, jobj{"200": 10}),
			"publish": janswers(10, jobj{"200": 10}), "webhook": janswers(10, jobj{"200": 10})},
		"kv_writes_per_s":   jobj{"envoy_sessions": 3.5},
		"stream_bytes_read": 123456, "stream_bytes_per_delivered": 61.7,
		"events": []any{}, "fault": nil,
	}
}

func judgeProcess(name, kind string) jobj {
	return jobj{"name": name, "kind": kind, "instance_id": name, "memory_source": "rss", "peak_memory_bytes": 1000,
		"end_memory_bytes": 900, "peak_cpu_cores": 0.5, "end_cpu_cores": 0.1, "cpu_seconds": 12.0}
}

func judgeLoad(checks ...string) jobj {
	m := judgeBase(checks...)
	m["cluster"] = judgeCluster()
	m["programs"] = []any{jobj{"program": "listener", "mode": nil, "measured": true, "instance_id": "machine-0-a", "machine_id": "machine-0",
		"address": "127.0.0.1:18080", "inbox_prefix": "_INBOX.machine-0-a", "nats_user": "listener-machine-0-a", "account": "ENVOY",
		"connection_names": jlist("envoy-listener"), "pid": 41, "started_at": jt(time.Minute), "ended_at": jt(50 * time.Minute),
		"build": "listener", "r7_process_id": nil}}
	m["phases"] = []any{judgePhase("one-times")}
	m["consumer_reads"] = jobj{"interval_s": 10, "reads": 60, "missed": 0, "first_at": jt(time.Minute), "last_at": jt(11 * time.Minute), "max_gap_s": 10.2}
	m["processes"] = []any{judgeProcess("listener", "program"), judgeProcess("nats-0", "nats_server"), judgeProcess("loadgen", "harness")}
	m["evaluator"] = jobj{"prometheus_version": "v3.16.0", "rules_source": "alerts/delivery.rules.yaml", "rules_rendered": "delivery.rules.rendered.yaml",
		"intervals":      jobj{"probe_scrape_s": 10, "listener_scrape_s": 60, "dispatch_scrape_s": 60, "evaluation_s": 30, "alert_read_s": 5},
		"rule_overrides": []any{},
		"rules":          []any{jobj{"group": "envoy", "alert": "EnvoyDeliveryStalled", "status": "served", "missing_series": []any{}, "transitions": []any{}}}}
	m["events"] = jobj{}
	return m
}

func judgeRecordOf(t *testing.T, m jobj) *EndRecord {
	t.Helper()
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var rec EndRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatal(err)
	}
	return &rec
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
	report, err := reg.judge(context.Background(), check, judgeRecordOf(t, m), opts)
	if err != nil {
		t.Fatalf("judge %s: %v", check, err)
	}
	return report
}

func verdictText(r JudgeReport) string {
	var b strings.Builder
	for _, v := range r.Clauses {
		fmt.Fprintf(&b, "  %s %s: %s %v\n", v.Status, v.ID, v.Detail, v.BlockedBy)
	}
	return b.String()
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
	var ids []string
	for _, v := range report.Clauses {
		ids = append(ids, v.ID)
	}
	if !report.Passed || report.Status != ReportPass || !slices.Equal(ids, required) {
		t.Fatalf("%s: the passing record reads %s (%s), clauses %v, want %v\n%s", check, report.Status, report.Error, ids, required, verdictText(report))
	}
	for _, row := range rows {
		m := base()
		row.mutate(m)
		r := judgeOK(t, reg, check, m, opts)
		if r.Passed {
			t.Errorf("%s %s: the changed record passes", check, row.name)
		}
		ids = ids[:0]
		for _, v := range r.Clauses {
			ids = append(ids, v.ID)
		}
		if !slices.Equal(ids, required) {
			t.Errorf("%s %s: report clauses %v, want %v", check, row.name, ids, required)
		}
		for _, v := range r.Clauses {
			want, changed := row.want[v.ID]
			if !changed {
				want = ClausePass
			}
			if v.Status != want {
				t.Errorf("%s %s: %s reads %s (%s), want %s", check, row.name, v.ID, v.Status, v.Detail, want)
			}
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
		counts := map[string]int{"h-v-job": 9, "h-v-profiles": 11, "h-v-event-faults": 11, "h-v-events": 19, "h-v-memory": 7, "h-v-api-audit": 14, "h-v-replay": 6,
			"h-v-drive-events": 13, "h-v-counters": 30, "h-v-recipients": 9, "h-v-api-accounting": 6, "h-v-traffic": 29, "h-v-probe": 19,
			"hb-v-production": 8, "h-v-production": 6}
		for check, n := range counts {
			m, _ := CheckClauseManifest(check)
			ids, err := m.RequiredClauses(VariantNormal)
			if err != nil || len(ids) != n {
				t.Errorf("%s requires %d clauses in a normal run (%v), want %d", check, len(ids), err, n)
			}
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
		if ids, _ := events.RequiredClauses(VariantUnrelayedPlant); len(ids) != 20 || ids[19] != "events.unrelayed-population" {
			t.Errorf("unrelayed_plant requires %v, want the 19 clauses and events.unrelayed-population", ids)
		}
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
		base := func() jobj { return judgeLoad("h-v-job") }
		checkJudgeRows(t, reg, "h-v-job", base, JudgeOptions{}, []judgeRow{
			{"two servers", fails("job.cluster"), func(m jobj) {
				c := m["cluster"].(jobj)
				c["servers"] = c["servers"].([]any)[:2]
			}},
			{"one replica", fails("job.replicas"), func(m jobj) {
				m["cluster"].(jobj)["streams"].([]any)[0].(jobj)["replicas"] = 1
			}},
			{"no Go version", fails("job.harness-identity"), func(m jobj) { m["harness"].(jobj)["go_version"] = "" }},
			{"the build is the harness", fails("job.target-identity"), func(m jobj) {
				m["builds"].([]any)[0].(jobj)["binary_sha256"] = jsha('a')
			}},
			{"a rule not served by a head build", fails("job.not-served"), func(m jobj) {
				rule := m["evaluator"].(jobj)["rules"].([]any)[0].(jobj)
				rule["status"], rule["missing_series"] = "not_served", jlist("envoy_delivered_total")
			}},
			{"a listener rule whose series the head lacks", fails("job.not-served"), func(m jobj) {
				rule := m["evaluator"].(jobj)["rules"].([]any)[0].(jobj)
				rule["alert"], rule["series"] = "envoy_session_without_consumer", jlist("envoy_sessions_without_consumer")
				rule["status"], rule["missing_series"] = "not_served", jlist("envoy_sessions_without_consumer")
			}},
			{"a listener rule not_run in a run that starts the listener", fails("job.not-served"), func(m jobj) {
				m["run"].(jobj)["effective"] = jobj{"programs": []any{jobj{"program": "listener"}}}
				rule := m["evaluator"].(jobj)["rules"].([]any)[0].(jobj)
				rule["alert"], rule["series"] = "envoy_session_without_consumer", jlist("envoy_sessions_without_consumer")
				rule["status"], rule["program"] = "not_run", "listener"
			}},
			{"a probe rule not_run in a run that starts the probe", fails("job.not-served"), func(m jobj) {
				m["run"].(jobj)["effective"] = jobj{"programs": []any{jobj{"program": "listener"}, jobj{"program": "probe"}}}
				rule := m["evaluator"].(jobj)["rules"].([]any)[0].(jobj)
				rule["alert"], rule["series"] = "envoy_probe_stopped", jlist("envoy_probe_last_send_timestamp_seconds")
				rule["status"], rule["program"] = "not_run", "probe"
			}},
			{"a not_run rule naming another program than its series'", fails("job.not-served"), func(m jobj) {
				m["run"].(jobj)["effective"] = jobj{"programs": []any{jobj{"program": "dispatch"}}}
				rule := m["evaluator"].(jobj)["rules"].([]any)[0].(jobj)
				rule["alert"], rule["series"] = "envoy_session_without_consumer", jlist("envoy_sessions_without_consumer")
				rule["status"], rule["program"] = "not_run", "probe"
			}},
			{"a not_run rule in a record whose run file names no programs", fails("job.not-served"), func(m jobj) {
				rule := m["evaluator"].(jobj)["rules"].([]any)[0].(jobj)
				rule["alert"], rule["series"] = "envoy_probe_stopped", jlist("envoy_probe_last_send_timestamp_seconds")
				rule["status"], rule["program"] = "not_run", "probe"
			}},
			{"a finalization past its bound", fails("job.durable-results"), func(m jobj) { m["finalization"].(jobj)["timed_out"] = true }},
			{"no seed", fails("job.profile"), func(m jobj) { phaseOf(m, 0)["profile"].(jobj)["seed"] = 0 }},
			{"another chart", fails("job.chart-once"), func(m jobj) { m["cluster"].(jobj)["chart_archive"].(jobj)["path"] = "infra/chart.tgz" }},
			{"no evaluator", map[string]ClauseStatus{"job.not-served": ClauseIncomplete}, func(m jobj) { delete(m, "evaluator") }},
		})

		m := base()
		for _, b := range m["builds"].([]any) {
			b.(jobj)["before_counters"] = true
		}
		rule := m["evaluator"].(jobj)["rules"].([]any)[0].(jobj)
		rule["status"], rule["missing_series"] = "not_served", jlist("envoy_delivered_total")
		if r := judgeOK(t, reg, "h-v-job", m, JudgeOptions{}); !r.Passed || statusOf(r, "job.not-served") != ClausePass {
			t.Errorf("a before_counters build's not-served rule reads %s (%s)\n%s", r.Status, r.Error, verdictText(r))
		}

		m = base()
		m["run"].(jobj)["expect_fail"] = jlist("job.not-served")
		rule = m["evaluator"].(jobj)["rules"].([]any)[0].(jobj)
		rule["alert"], rule["series"] = "envoy_session_without_consumer", jlist("envoy_sessions_without_consumer")
		rule["status"], rule["missing_series"] = "not_served", jlist("envoy_sessions_without_consumer")
		if r := judgeOK(t, reg, "h-v-job", m, JudgeOptions{}); !r.Passed || statusOf(r, "job.not-served") != ClauseFail {
			t.Errorf("the dropped-listener-series control reads %s (%s)\n%s", r.Status, r.Error, verdictText(r))
		}

		m = base()
		m["run"].(jobj)["effective"] = jobj{"programs": []any{jobj{"program": "listener"}, jobj{"program": "dispatch"}}, "dispatch": DispatchOn}
		evaluator := m["evaluator"].(jobj)
		evaluator["rules"] = append(evaluator["rules"].([]any), jobj{"group": "envoy_delivery", "alert": "envoy_probe_stopped",
			"series": jlist("envoy_probe_last_send_timestamp_seconds"), "status": "not_run", "program": "probe", "missing_series": []any{}, "transitions": []any{}})
		if r := judgeOK(t, reg, "h-v-job", m, JudgeOptions{}); !r.Passed || statusOf(r, "job.not-served") != ClausePass || !strings.Contains(verdictText(r), "envoy_delivery/envoy_probe_stopped (probe)") {
			t.Errorf("a not_run probe rule in a run with no probe reads %s (%s)\n%s", r.Status, r.Error, verdictText(r))
		}

		invalid := func(expect ...string) jobj {
			m := judgeBase("h-v-job")
			m["status"], m["load_offered"] = "failed", false
			m["failures"] = []any{jobj{"kind": "build", "detail": "listener: MANIFEST_UNKNOWN"}}
			b := m["builds"].([]any)[0].(jobj)
			b["requested"], b["commit"], b["digest"] = jobj{"kind": "digest", "value": "ghcr.io/example/envoy@sha256:" + jsha('9')}, nil, "ghcr.io/example/envoy@sha256:"+jsha('9')
			b["binary_sha256"], b["error"] = nil, "crane export: MANIFEST_UNKNOWN: manifest unknown"
			run := m["run"].(jobj)
			run["variant"], run["expect_fail"] = VariantInvalidBuild, jlist(expect...)
			return m
		}
		r := judgeOK(t, reg, "h-v-job", invalid("job.invalid-build"), JudgeOptions{})
		if !r.Passed || len(r.Clauses) != 1 || statusOf(r, "job.invalid-build") != ClauseFail {
			t.Errorf("the invalid-build control reads %s (%s)\n%s", r.Status, r.Error, verdictText(r))
		}
		if r := judgeOK(t, reg, "h-v-job", invalid(), JudgeOptions{}); r.Passed {
			t.Error("an invalid build with no expect_fail passes")
		}
		valid := judgeBase("h-v-job")
		valid["run"].(jobj)["variant"], valid["run"].(jobj)["expect_fail"] = VariantInvalidBuild, jlist("job.invalid-build")
		if r := judgeOK(t, reg, "h-v-job", valid, JudgeOptions{}); r.Passed || statusOf(r, "job.invalid-build") != ClausePass {
			t.Errorf("an invalid-build control whose build was fetched reads %s, job.invalid-build %s", r.Status, statusOf(r, "job.invalid-build"))
		}
		other := invalid("job.invalid-build")
		other["builds"].([]any)[0].(jobj)["error"] = nil
		if r := judgeOK(t, reg, "h-v-job", other, JudgeOptions{}); r.Passed || statusOf(r, "job.invalid-build") != ClauseIncomplete {
			t.Errorf("a failed.json with no build error reads %s, job.invalid-build %s", r.Status, statusOf(r, "job.invalid-build"))
		}

		baseline := base()
		baseline["run"].(jobj)["variant"] = VariantPreCounterBaseline
		if r := judgeOK(t, reg, "h-v-job", baseline, JudgeOptions{}); r.Passed || r.Status != ReportNotAvailable || len(r.Clauses) != 9 {
			t.Errorf("a pre_counter_baseline record reads %s passed=%v with %d clauses", r.Status, r.Passed, len(r.Clauses))
		}

		mustPass := base()
		mustPass["run"].(jobj)["must_pass"] = true
		if r := judgeOK(t, reg, "h-v-job", mustPass, JudgeOptions{}); !r.Passed || !r.MustPass {
			t.Errorf("a must_pass record whose clauses pass reads %s (%s)", r.Status, r.Error)
		}
		c := mustPass["cluster"].(jobj)
		c["servers"] = c["servers"].([]any)[:2]
		if r := judgeOK(t, reg, "h-v-job", mustPass, JudgeOptions{}); r.Passed || r.Status != ReportFail || !strings.Contains(r.Error, "job.cluster") {
			t.Errorf("a must_pass record that fails job.cluster reads %s (%s)", r.Status, r.Error)
		}

		if _, err := reg.judge(context.Background(), "h-v-memory", judgeRecordOf(t, base()), JudgeOptions{}); err == nil {
			t.Error("the judge reads h-v-memory from a run that serves only h-v-job")
		}
		cut := base()
		cut["status"] = StatusCutShort
		if r := judgeOK(t, reg, "h-v-job", cut, JudgeOptions{}); r.Passed || r.Status != ReportIncomplete {
			t.Errorf("a cut_short attempt reads %s", r.Status)
		}
	})

	t.Run("h-v-profiles", func(t *testing.T) {
		t.Parallel()
		reg := sideAJudges()
		pf, err := CommittedProfiles()
		if err != nil {
			t.Fatal(err)
		}
		profileOffered := func(axes ProfileAxes) jobj {
			c := profileComponents(axes)
			webhooks := jobj{}
			for route, events := range axes.WebhookDeliveriesPerS.Value {
				byEvent := jobj{}
				for event, rate := range events {
					byEvent[event] = rate
				}
				webhooks[route] = byEvent
			}
			return jobj{
				"live_sessions":                   c["live_sessions"][""],
				"session_starts_and_ends_per_min": jobj{"starts": c["session_starts_and_ends_per_min"]["starts"], "ends": c["session_starts_and_ends_per_min"]["ends"]},
				"stored_per_s_by_family":          c["stored_per_s_by_family"],
				"recipients_per_message_by_kind":  c["recipients_per_message_by_kind"],
				"registrations_per_s":             c["registrations_per_s"][""],
				"topics_per_session":              c["topics_per_session"][""],
				"roles_held":                      c["roles_held"][""],
				"role_sends_per_s":                c["role_sends_per_s"][""],
				"webhook_deliveries_per_s":        webhooks,
				"github_busiest_minute":           axes.WebhookDeliveriesPerS.GitHubBusiestMinute.Value,
				"burst":                           c["burst"][""],
				"question_map_per_s":              c["question_map_per_s"][""],
			}
		}
		base := func() jobj {
			m := judgeBase("h-v-profiles")
			var phases []any
			for _, axis := range profileAxisNames {
				resolved, err := ResolveProfile(pf, judgeTestVersion, "1", map[string]float64{axis: 2})
				if err != nil {
					t.Fatal(err)
				}
				p := judgePhase("axis-" + axis)
				p["profile"].(jobj)["axes"] = jobj{axis: 2.0}
				p["offered"] = profileOffered(resolved.Axes)
				phases = append(phases, p)
			}
			m["phases"] = phases
			return m
		}
		checkJudgeRows(t, reg, "h-v-profiles", base, JudgeOptions{}, []judgeRow{
			{"an axis left out", fails("profiles.axes"), func(m jobj) { delete(phaseOf(m, 0)["offered"].(jobj), "roles_held") }},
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
				phaseOf(m, 0)["offered"].(jobj)["recipients_per_message_by_kind"].(map[string]float64)[RecipientServiceDurable] = 3.5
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
			{"independent service target changed", fails("profiles.independent-offer"), func(pf *ProfilesFile) {
				for i := range pf.Versions {
					pf.Versions[i].Axes.RecipientsPerMessageByKind.ServiceMean.Value *= 2
				}
			}},
			{"GitHub arrival minute target changed", fails("profiles.independent-offer"), func(pf *ProfilesFile) {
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
		timingWork, timingStore := timingTestWorkload(t)
		primaryTiming := timingTestPhase(t, timingWork, "one-times", 0)
		timingTestRecoveries(t, timingWork, primaryTiming)
		timingPhases := map[string]map[string]any{"one-times": primaryTiming}
		timingOptions := JudgeOptions{Attempt: timingStore}
		event := func(fields jobj) jobj {
			e := jobj{"phase": "one-times", "at_s": 600.0, "started_at": jt(10 * time.Minute), "ended_at": jt(11 * time.Minute), "params": jobj{},
				"outcome": "made", "not_run_route": nil, "error": nil, "evidence": []any{}}
			maps.Copy(e, fields)
			return e
		}
		base := func() jobj {
			m := judgeLoad("h-v-events")
			maps.Copy(phaseOf(m, 0), primaryTiming)
			m["event_parts"] = slices.Clone(timingWork.oc.Recorder.eventParts)
			phaseOf(m, 0)["events"] = jlist("reconnect_all", "kill_delivering_replica", "kill_nats_server", "revoke_credential")
			m["events"] = jobj{
				"reconnect_all": []any{event(jobj{"sessions": 400, "current_again": jlatency(400), "not_current": 0})},
				"kill_delivering_replica": []any{event(jobj{"machine_id": "machine-1", "instance_id": "machine-1-a", "killed_at": jt(20 * time.Minute),
					"moved_sessions": 200, "messages_after_move": 200, "next_delivery": jlatency(200), "no_delivery": 0})},
				"kill_nats_server": []any{event(jobj{"server": "nats-2", "killed_at": jt(25 * time.Minute), "restarted_at": jt(26 * time.Minute), "stream_accepts_again_ms": 850.0})},
				"revoke_credential": []any{event(jobj{"sessions": []any{jobj{"session_id": "s-1", "revoked_at": jt(28 * time.Minute),
					"last_message_by_path": jobj{"direct": jt(28 * time.Minute), "role": jt(28 * time.Minute), "topic": jt(28 * time.Minute)}}}})},
			}
			var produced map[string]any
			if err := json.Unmarshal(workloadRaw(timingWork.events), &produced); err != nil {
				t.Fatal(err)
			}
			m["events"].(jobj)["reconnect_all"] = produced["reconnect_all"]
			m["events"].(jobj)["kill_delivering_replica"] = produced["kill_delivering_replica"]
			return m
		}
		withFault := func(m jobj, phase, fault string, record jobj) {
			p := judgePhase(phase)
			if timingPhases[phase] == nil {
				timingPhases[phase] = timingTestPhase(t, timingWork, phase, 0)
			}
			maps.Copy(p, timingPhases[phase])
			m["event_parts"] = slices.Clone(timingWork.oc.Recorder.eventParts)
			p["fault"] = fault
			m["phases"] = append(m["phases"].([]any), p)
			faults, _ := m["faults"].(jobj)
			if faults == nil {
				faults = jobj{}
				m["faults"] = faults
			}
			faults[fault] = []any{event(record)}
		}
		drop := func(m jobj) {
			withFault(m, "drop", "drop_after_storage", jobj{"phase": "drop", "every": 100, "dropped": 20, "discarded_attempts": 20, "matched_lost": 20, "lost": 20, "lost_share": 0.01, "fault_seen": true})
			p := phaseOf(m, 1)
			p["counts"].(jobj)["lost"], p["counts"].(jobj)["delivered"] = 20, 1980
			start := p["ramp_end_at"].(time.Time)
			end := p["ended_at"].(time.Time)
			settled := end.Add(time.Second)
			p["settled_at"] = settled
			cutAt := settled.Add(time.Second)
			p["comparison_cut_at"] = cutAt
			cut := faultCut{StreamID: "stream-a", MeasuredFrom: start, WorkloadStoppedAt: end, SettledAt: settled, ComparisonCutAt: cutAt,
				Counts: StorageToReceiptSummary{Stored: 1000, Eligible: 2000, Delivered: 1980, Lost: 20}, Lost: []LostDelivery{}}
			discards := []StoredDiscard{}
			for i := range 1000 {
				stored := StoredMessage{StreamSeq: uint64(i + 1), Subject: "notifications.team.load", StoredAt: start}
				cut.Stored = append(cut.Stored, stored)
				for _, session := range []string{"s0", "s1"} {
					d := LostDelivery{SessionID: session, StreamSeq: stored.StreamSeq, Subject: stored.Subject, StoredAt: stored.StoredAt}
					cut.Eligible = append(cut.Eligible, d)
					if i < 10 {
						cut.Lost = append(cut.Lost, d)
						discards = append(discards, StoredDiscard{InstanceID: "r0", MachineID: "machine-0", ProcessID: "41", SessionID: session, StreamID: cut.StreamID,
							StreamSeq: d.StreamSeq, Subject: d.Subject, StoredAt: d.StoredAt, At: d.StoredAt.Add(time.Millisecond), Delivered: 1, AckSent: true})
					} else {
						cut.Frames = append(cut.Frames, FrameTranscript{SessionID: session, StreamID: cut.StreamID, StreamSeq: d.StreamSeq, Subject: d.Subject, StoredAt: d.StoredAt, ReceivedAt: d.StoredAt.Add(time.Millisecond)})
					}
				}
			}
			p["lost_deliveries"], p["recipient_transcripts"] = cut.Lost, cut.Frames
			record := m["faults"].(jobj)["drop_after_storage"].([]any)[0].(jobj)
			record["discard_records"] = discards
			record["boundaries"] = faultBoundaries{ArmedAt: new(start.Add(-time.Second)), MeasuredFrom: &start, WorkloadStoppedAt: &end,
				SettledAt: &settled, ComparisonCutAt: &cutAt, RemovedAt: new(cutAt.Add(time.Second))}
			evidence := []EventEvidence{}
			for _, value := range []struct {
				kind  string
				value any
			}{
				{"stored_messages", cut.Stored}, {"eligible_deliveries", cut.Eligible}, {"lost_deliveries", cut.Lost}, {"stream_id", cut.StreamID}, {"window_counts", cut.Counts},
			} {
				evidence = append(evidence, EventEvidence{Kind: value.kind, At: cutAt, Detail: string(workloadRaw(value.value))})
			}
			record["evidence"] = evidence
		}
		side := func(source string) jobj { return jobj{"source": source, "value": "x", "at": jt(time.Minute)} }

		events, _ := CheckClauseManifest("h-v-events")
		r := judgeOK(t, sideAJudges(), "h-v-events", base(), timingOptions)
		if r.Passed || r.Status != ReportIncomplete || len(r.Clauses) != 19 {
			t.Fatalf("side A alone reads %s passed=%v with %d clauses", r.Status, r.Passed, len(r.Clauses))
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
		checkJudgeRows(t, withB(ClausePass), "h-v-events", base, timingOptions, []judgeRow{
			{"nothing stored", fails("events.counts"), func(m jobj) { phaseOf(m, 0)["counts"].(jobj)["stored"] = 0 }},
			{"one webhook refused that no event explains", fails("events.refusals"), func(m jobj) { refuseWebhooks(phaseOf(m, 0), "unexplained", 1) }},
			{"a quarter of the webhooks refused with an event to explain it", fails("events.counts"), func(m jobj) { refuseWebhooks(phaseOf(m, 0), "explained", 301) }},
			{"a missed consumer sample", fails("events.consumer-reads", "events.refusals"), func(m jobj) { m["consumer_reads"].(jobj)["missed"] = 1 }},
			{"three quarters of the webhooks sent", fails("events.counts"), func(m jobj) { phaseOf(m, 0)["load"] = judgeStepLoad(0.75) }},
			{"no time the stream accepts again", fails("events.timings"), func(m jobj) {
				m["events"].(jobj)["kill_nats_server"].([]any)[0].(jobj)["stream_accepts_again_ms"] = nil
			}},
			{"a named event with no record", fails("events.timings"), func(m jobj) { delete(m["events"].(jobj), "reconnect_all") }},
			{"consumers read each 30 seconds", fails("events.consumer-reads"), func(m jobj) { m["consumer_reads"].(jobj)["interval_s"] = 30 }},
			{"consumers read 13 seconds apart", fails("events.consumer-reads"), func(m jobj) { m["consumer_reads"].(jobj)["max_gap_s"] = 13 }},
			{"no time between consumer reads", map[string]ClauseStatus{"events.consumer-reads": ClauseIncomplete}, func(m jobj) {
				delete(m["consumer_reads"].(jobj), "max_gap_s")
			}},
			{"no stream bytes", fails("events.stream-bytes"), func(m jobj) { phaseOf(m, 0)["stream_bytes_per_delivered"] = nil }},
			{"no key-value rate", fails("events.kv-rate"), func(m jobj) { phaseOf(m, 0)["kv_writes_per_s"] = jobj{} }},
			{"the harness unmeasured", fails("events.resources"), func(m jobj) { m["processes"] = m["processes"].([]any)[:2] }},
			{"a loss with no fault", fails("events.no-loss"), func(m jobj) { phaseOf(m, 0)["counts"].(jobj)["lost"] = 5 }},
			{"an owed count with no settle", map[string]ClauseStatus{"events.no-loss": ClauseIncomplete}, func(m jobj) {
				phaseOf(m, 0)["settled_at"] = nil
				phaseOf(m, 0)["counts"].(jobj)["lost"] = 5
			}},
			{"no loss with no settle", map[string]ClauseStatus{"events.no-loss": ClauseIncomplete}, func(m jobj) { phaseOf(m, 0)["settled_at"] = nil }},
			{"the planted drop", fails("events.drop"), drop},
			{"the drop far from 1%", map[string]ClauseStatus{"events.drop": ClauseIncomplete}, func(m jobj) {
				drop(m)
				m["faults"].(jobj)["drop_after_storage"].([]any)[0].(jobj)["lost_share"] = 0.3
			}},
			{"collateral loss remains inside the unchanged band", fails("events.drop"), func(m jobj) {
				drop(m)
				p := phaseOf(m, 1)
				frames := p["recipient_transcripts"].([]FrameTranscript)
				lost := p["lost_deliveries"].([]LostDelivery)
				for _, frame := range frames[:2] {
					lost = append(lost, LostDelivery{SessionID: frame.SessionID, StreamSeq: frame.StreamSeq, Subject: frame.Subject, StoredAt: frame.StoredAt})
				}
				p["recipient_transcripts"], p["lost_deliveries"] = frames[2:], lost
				p["counts"].(jobj)["lost"], p["counts"].(jobj)["delivered"] = 22, 1978
				record := m["faults"].(jobj)["drop_after_storage"].([]any)[0].(jobj)
				record["lost"], record["lost_share"] = 22, 0.011
			}},
			{"a log-only drop", map[string]ClauseStatus{"events.drop": ClauseIncomplete}, func(m jobj) {
				drop(m)
				p := phaseOf(m, 1)
				p["lost_deliveries"] = []LostDelivery{}
				p["counts"].(jobj)["lost"] = 0
			}},
			{"a drop without injector records", map[string]ClauseStatus{"events.drop": ClauseIncomplete}, func(m jobj) {
				drop(m)
				delete(m["faults"].(jobj)["drop_after_storage"].([]any)[0].(jobj), "discard_records")
			}},
			{"a drop without a successful ack send", map[string]ClauseStatus{"events.drop": ClauseIncomplete}, func(m jobj) {
				drop(m)
				records := m["faults"].(jobj)["drop_after_storage"].([]any)[0].(jobj)["discard_records"].([]StoredDiscard)
				records[0].AckSent, records[0].Error = false, "ack failed"
			}},
			{"a drop whose selected tuple reached a recipient late", map[string]ClauseStatus{"events.drop": ClauseIncomplete}, func(m jobj) {
				drop(m)
				p := phaseOf(m, 1)
				p["recipient_transcripts"] = append(p["recipient_transcripts"].([]FrameTranscript), FrameTranscript{SessionID: "s0", StreamID: "stream-a", StreamSeq: 1, ReceivedAt: p["ended_at"].(time.Time).Add(time.Millisecond)})
			}},
			{"a count at the send with no excess", fails("events.count-at-send"), func(m jobj) {
				withFault(m, "count-at-send", "count_at_send", jobj{"absent_share": 0.1, "delivered_counter": jobj{"before": 0.0, "after": 1000.0, "delta": 1000.0},
					"distinct_receipts": 1000, "excess": 0.0, "snapshots": []any{jref("metrics/machine-0-a-0.prom")}})
			}},
			{"a store fault shown", fails("events.drive-faults"), func(m jobj) {
				withFault(m, "lost-answer", "lost_publish_answer", jobj{"sender_status": side("sender"), "recipient_transcript": side("transcripts"),
					"committed_effect": side("stream"), "agree": false, "detected": true})
			}},
		})

		countAtSend := func() jobj {
			m := base()
			withFault(m, "count-at-send", "count_at_send", jobj{"absent_share": 0.1, "delivered_counter": jobj{"before": 0.0, "after": 1100.0, "delta": 1100.0},
				"distinct_receipts": 1000, "excess": 100.0, "snapshots": []any{jref("metrics/machine-0-a-0.prom")}})
			m["run"].(jobj)["expect_fail"] = jlist("events.receipts", "events.excess")
			return m
		}
		failingB := newJudgeRegistry()
		registerSideAJudges(failingB)
		failingB.addCheck("h-v-events", SideB, func(_ context.Context, in *JudgeInput) ([]ClauseVerdict, error) {
			var out []ClauseVerdict
			for _, id := range in.Required {
				if c, _ := events.Clause(id); c.Side == SideB {
					status := ClausePass
					if id == "events.receipts" || id == "events.excess" {
						status = ClauseFail
					}
					out = append(out, ClauseVerdict{ID: id, Status: status, Detail: "test verdict"})
				}
			}
			return out, nil
		})
		if r := judgeOK(t, failingB, "h-v-events", countAtSend(), timingOptions); !r.Passed || statusOf(r, "events.count-at-send") != ClausePass {
			t.Errorf("the count-at-send control reads %s (%s)\n%s", r.Status, r.Error, verdictText(r))
		}

		control := func(change func(m jobj)) JudgeReport {
			m := base()
			drop(m)
			m["run"].(jobj)["expect_fail"] = jlist("events.drop")
			change(m)
			return judgeOK(t, withB(ClausePass), "h-v-events", m, timingOptions)
		}
		if r := control(func(jobj) {}); !r.Passed || !slices.Equal(r.ExpectFail, []string{"events.drop"}) {
			t.Errorf("the drop control reads %s (%s), expect_fail %v", r.Status, r.Error, r.ExpectFail)
		}
		if r := control(func(m jobj) {
			rec := m["faults"].(jobj)["drop_after_storage"].([]any)[0].(jobj)
			rec["dropped"], rec["lost"] = 0, 0
		}); r.Passed || !strings.Contains(r.Error, "expected failure did not fail: events.drop") {
			t.Errorf("a drop control whose drop shows no loss reads %s (%s)", r.Status, r.Error)
		}
		if r := control(func(m jobj) { phaseOf(m, 0)["counts"].(jobj)["lost"] = 3 }); r.Passed || !strings.Contains(r.Error, "unexpected failure: events.no-loss") {
			t.Errorf("a drop control with another loss reads %s (%s)", r.Status, r.Error)
		}
		unknown := base()
		unknown["run"].(jobj)["expect_fail"] = jlist("counters.delivered")
		if _, err := withB(ClausePass).judge(context.Background(), "h-v-events", judgeRecordOf(t, unknown), timingOptions); err == nil {
			t.Error("the judge takes an expect_fail clause of a check the run does not serve")
		}
		shared := func(expect ...string) jobj {
			m := base()
			drop(m)
			run := m["run"].(jobj)
			run["checks"], run["expect_fail"] = jlist("h-v-events", "h-v-job"), jlist(expect...)
			return m
		}
		if r := judgeOK(t, sideAJudges(), "h-v-job", shared("events.drop"), timingOptions); !r.Passed || len(r.ExpectFail) != 0 {
			t.Errorf("h-v-job of a run that expects h-v-events' events.drop reads %s (%s), expect_fail %v\n%s", r.Status, r.Error, r.ExpectFail, verdictText(r))
		}
		if r := judgeOK(t, withB(ClausePass), "h-v-events", shared("events.drop"), timingOptions); !r.Passed || !slices.Equal(r.ExpectFail, []string{"events.drop"}) {
			t.Errorf("h-v-events of a run that serves h-v-job too reads %s (%s), expect_fail %v", r.Status, r.Error, r.ExpectFail)
		}
		if _, err := sideAJudges().judge(context.Background(), "h-v-job", judgeRecordOf(t, shared("events.drop", "counters.delivered")), timingOptions); err == nil || !strings.Contains(err.Error(), `"counters.delivered"`) {
			t.Errorf("h-v-job of a run that serves h-v-events and h-v-job takes an expect_fail of h-v-counters, which the run does not serve: %v", err)
		}

		if r := judgeOK(t, withB(ClauseNotAvailable), "h-v-events", base(), timingOptions); r.Passed || r.Status != ReportFail {
			t.Errorf("not_available in a normal run reads %s (%s)", r.Status, r.Error)
		}
		baseline := base()
		baseline["run"].(jobj)["variant"] = VariantPreCounterBaseline
		if r := judgeOK(t, withB(ClauseNotAvailable), "h-v-events", baseline, timingOptions); r.Passed || r.Status != ReportNotAvailable {
			t.Errorf("a pre_counter_baseline record reads %s passed=%v (%s)", r.Status, r.Passed, r.Error)
		}
		if r := judgeOK(t, withB(ClausePass), "h-v-events", baseline, timingOptions); r.Passed || statusOf(r, "events.receipts") != ClauseFail {
			t.Errorf("a pre_counter_baseline record whose receipts pass reads %s, events.receipts %s", r.Status, statusOf(r, "events.receipts"))
		}

		faults := func() jobj {
			m := base()
			m["run"].(jobj)["checks"] = jlist("h-v-event-faults")
			return m
		}
		if r := judgeOK(t, sideAJudges(), "h-v-event-faults", faults(), timingOptions); !r.Passed || r.Status != ReportPass || len(r.Clauses) != 11 {
			t.Errorf("h-v-event-faults from side A alone reads %s passed=%v with %d clauses (%s)\n%s", r.Status, r.Passed, len(r.Clauses), r.Error, verdictText(r))
		}
		explained := faults()
		refuseWebhooks(phaseOf(explained, 0), "explained", 1)
		if r := judgeOK(t, sideAJudges(), "h-v-event-faults", explained, timingOptions); !r.Passed {
			t.Errorf("a run with one refusal that an event explains reads %s (%s)\n%s", r.Status, r.Error, verdictText(r))
		}
		mustPassCount := func(excess float64) JudgeReport {
			m := faults()
			withFault(m, "count-at-send", "count_at_send", jobj{"absent_share": 0.1, "delivered_counter": jobj{"before": 0.0, "after": 1000.0 + excess, "delta": 1000.0 + excess},
				"distinct_receipts": 1000, "excess": excess, "snapshots": []any{jref("metrics/machine-0-a-0.prom")}})
			m["run"].(jobj)["must_pass"] = true
			return judgeOK(t, sideAJudges(), "h-v-event-faults", m, timingOptions)
		}
		if r := mustPassCount(100); !r.Passed || statusOf(r, "events.count-at-send") != ClausePass {
			t.Errorf("the count_at_send run with an excess of 100 reads %s (%s)\n%s", r.Status, r.Error, verdictText(r))
		}
		if r := mustPassCount(0); r.Passed || statusOf(r, "events.count-at-send") != ClauseFail {
			t.Errorf("the count_at_send run with no excess reads %s passed=%v, events.count-at-send %s", r.Status, r.Passed, statusOf(r, "events.count-at-send"))
		}
		dropControl := faults()
		drop(dropControl)
		dropControl["run"].(jobj)["expect_fail"] = jlist("events.drop")
		if r := judgeOK(t, sideAJudges(), "h-v-event-faults", dropControl, timingOptions); !r.Passed || !slices.Equal(r.ExpectFail, []string{"events.drop"}) {
			t.Errorf("the drop control of h-v-event-faults reads %s (%s), expect_fail %v", r.Status, r.Error, r.ExpectFail)
		}
		receipts := faults()
		receipts["run"].(jobj)["expect_fail"] = jlist("events.receipts")
		if _, err := sideAJudges().judge(context.Background(), "h-v-event-faults", judgeRecordOf(t, receipts), timingOptions); err == nil {
			t.Error("h-v-event-faults takes an expect_fail of side B's events.receipts, which it does not hold")
		}
		slack := faults()
		slack["consumer_reads"].(jobj)["max_gap_s"] = 11.0
		if r := judgeOK(t, sideAJudges(), "h-v-event-faults", slack, timingOptions); !r.Passed || statusOf(r, "events.consumer-reads") != ClausePass {
			t.Errorf("consumer reads 11 seconds apart read %s (%s), events.consumer-reads %s\n%s", r.Status, r.Error, statusOf(r, "events.consumer-reads"), verdictText(r))
		}
	})

	t.Run("h-v-memory", func(t *testing.T) {
		t.Parallel()
		base := func() jobj { return judgeStepped("h-v-memory", false) }
		server := func(m jobj, step, i int) jobj {
			return m["steps"].([]any)[step].(jobj)["servers"].([]any)[i].(jobj)
		}
		few := base()
		refuseWebhooks(phaseOf(few, 4), "unexplained", 20)
		refuseWebhooks(phaseOf(few, 5), "unexplained", 20)
		if r := judgeOK(t, sideAJudges(), "h-v-memory", few, JudgeOptions{}); !r.Passed {
			t.Errorf("a stepped run with a few refusals in two steps reads %s (%s)\n%s", r.Status, r.Error, verdictText(r))
		}
		checkJudgeRows(t, sideAJudges(), "h-v-memory", base, JudgeOptions{}, []judgeRow{
			{"four load points", fails("memory.points"), func(m jobj) { m["steps"] = m["steps"].([]any)[:4] }},
			{"two of six steps sent three quarters of their webhooks", fails("memory.points"), func(m jobj) {
				phaseOf(m, 4)["load"], phaseOf(m, 5)["load"] = judgeStepLoad(0.75), judgeStepLoad(0.75)
			}},
			{"two of six steps with a quarter of their webhooks refused", fails("memory.points"), func(m jobj) {
				refuseWebhooks(phaseOf(m, 4), "unexplained", 301)
				refuseWebhooks(phaseOf(m, 5), "unexplained", 301)
			}},
			{"two of six steps with no planned load", fails("memory.points"), func(m jobj) {
				delete(phaseOf(m, 4), "load")
				delete(phaseOf(m, 5), "load")
			}},
			{"no memory.current value", fails("memory.complete"), func(m jobj) { server(m, 0, 0)["memory_current_bytes"] = nil }},
			{"a start six seconds late", fails("memory.window"), func(m jobj) {
				sv := server(m, 2, 1)
				for _, name := range []string{"heap_profile", "heap_debug1", "varz", "raftz", "memory_current", "memory_stat"} {
					sv[name] = jread(name, judgeStepAt(2)+6*time.Second)
				}
				sv["jsz_pages"] = []any{jread("jsz-page-0.json", judgeStepAt(2)+6*time.Second)}
				c := m["steps"].([]any)[2].(jobj)["collection"].(jobj)
				c["span_s"], c["within_5s"] = 7.0, false
			}},
			{"the default heap profile is the debug=1 one", fails("memory.heap-default"), func(m jobj) {
				sv := server(m, 0, 2)
				sv["heap_profile"] = sv["heap_debug1"]
			}},
			{"MemStats cut", fails("memory.memstats"), func(m jobj) {
				sv := server(m, 3, 0)
				sv["memstats"], sv["memstats_sum_holds"] = nil, nil
			}},
			{"GCSys changed", fails("memory.memstats"), func(m jobj) {
				sv := server(m, 4, 1)
				sv["memstats"].(jobj)["gc_sys"] = 51
				sv["memstats_sum_holds"] = false
			}},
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
		base := func() jobj { return judgeStepped("h-v-api-audit", true) }
		audit := func(m jobj) jobj { return m["audit"].(jobj) }
		step := func(m jobj, i int) jobj { return audit(m)["steps"].([]any)[i].(jobj) }
		checkJudgeRows(t, reg, "h-v-api-audit", base, JudgeOptions{}, []judgeRow{
			{"a step that sent three quarters of its webhooks", fails("audit.same-schedule"), func(m jobj) { phaseOf(m, 5)["load"] = judgeStepLoad(0.75) }},
			{"a step not tallied", fails("audit.same-schedule"), func(m jobj) { audit(m)["steps"] = audit(m)["steps"].([]any)[:5] }},
			{"varz before subsz lists the connection", fails("audit.readiness"), func(m jobj) {
				audit(m)["readiness"].([]any)[2].(jobj)["listed"] = false
			}},
			{"a connection moved", fails("audit.pinned"), func(m jobj) { audit(m)["connections"].([]any)[2].(jobj)["server_id"] = "NOTHER" }},
			{"a busy first read", fails("audit.quiet"), func(m jobj) { audit(m)["quiet_point"].([]any)[1].(jobj)["api_inflight"] = 3 }},
			{"drain reads three seconds apart", fails("audit.drain"), func(m jobj) {
				audit(m)["drain"].([]any)[0].(jobj)["equal_reads"].([]any)[1].(jobj)["now"] = jt(3*time.Hour + 3*time.Second)
			}},
			{"no marker", fails("audit.marker"), func(m jobj) { audit(m)["drain"].([]any)[1].(jobj)["marker"].(jobj)["received_at"] = nil }},
			{"no accounts without JetStream apart", fails("audit.dimensions"), func(m jobj) { delete(step(m, 0)["tally"].(jobj), "no_jetstream_accounts") }},
			{"an unknown client", fails("audit.programs"), func(m jobj) { step(m, 1)["tally"].(jobj)["unknown_clients"] = jlist("mystery") }},
			{"a NEXT pull", fails("audit.no-next"), func(m jobj) { step(m, 2)["tally"].(jobj)["next_pulls"] = 5 }},
			{"under 2,000 advisories", fails("audit.step-volume"), func(m jobj) { step(m, 3)["minimum_met"] = false }},
			{"the busiest server counted twice", fails("audit.step-total"), func(m jobj) {
				s := step(m, 4)
				sv := s["servers"].([]any)[0].(jobj)
				sv["second"].(jobj)["api_total"], sv["api_total_delta"] = 4*1000+2000, 2000
				s["api_total_delta"], s["within_tolerance"] = 4000, false
			}},
			{"the whole run beyond 1%", fails("audit.whole-total"), func(m jobj) {
				w := audit(m)["whole_run"].(jobj)
				w["advisories"], w["within_tolerance"] = 17500, false
			}},
			{"a dropped advisory", fails("audit.no-drop"), func(m jobj) { audit(m)["connections"].([]any)[0].(jobj)["dropped"] = 3 }},
			{"reads not marked as the audit run's", fails("audit.cost-reads"), func(m jobj) {
				m["steps"].([]any)[0].(jobj)["including_audit_advisories"] = false
			}},
		})

		tenth := base()
		tenth["run"].(jobj)["expect_fail"] = jlist("audit.step-total", "audit.whole-total")
		for i := range 6 {
			s := step(tenth, i)
			s["advisories"], s["within_tolerance"] = 2700, false
			for _, sv := range s["servers"].([]any) {
				sv.(jobj)["advisories"] = 900
			}
		}
		w := audit(tenth)["whole_run"].(jobj)
		w["advisories"], w["within_tolerance"] = 16200, false
		if r := judgeOK(t, reg, "h-v-api-audit", tenth, JudgeOptions{}); !r.Passed {
			t.Errorf("the tenth-left-out control reads %s (%s)\n%s", r.Status, r.Error, verdictText(r))
		}
	})

	t.Run("h-v-replay", func(t *testing.T) {
		t.Parallel()
		reg := sideAJudges()
		corpus := "fixtures-" + jsha('1')
		base := func() jobj {
			m := judgeBase("h-v-replay")
			m["phases"] = []any{judgePhase("replay")}
			m["run"].(jobj)["effective"] = jobj{"corpus": jobj{"name": corpus, "manifest_sha256": jsha('2')}}
			m["replay"] = jobj{
				"corpus": jobj{"name": corpus, "source": "fixtures", "manifest_object": "in/folder/envoy-harness/corpus/" + corpus + "/manifest.json",
					"manifest_sha256": jsha('2'), "manifest_object_generation": "12", "deliveries": 40, "files_verified": true},
				"rate_per_s": 5.0, "offered_per_s": 4.9, "sent": 3000, "answers": janswers(3000, jobj{"202": 3000}),
				"foreign_secret": jobj{"sent": 0, "refused": 0},
			}
			return m
		}
		replay := func(m jobj) jobj { return m["replay"].(jobj) }
		foreign := func(m jobj) {
			replay(m)["foreign_secret"] = jobj{"sent": 1, "refused": 1}
			replay(m)["answers"] = janswers(3000, jobj{"202": 2999, "401": 1})
		}
		checkJudgeRows(t, reg, "h-v-replay", base, JudgeOptions{}, []judgeRow{
			{"a staged file unchecked", fails("replay.corpus"), func(m jobj) { replay(m)["corpus"].(jobj)["files_verified"] = false }},
			{"the run names another corpus", fails("replay.corpus"), func(m jobj) {
				m["run"].(jobj)["effective"] = jobj{"corpus": jobj{"name": "fixtures-other", "manifest_sha256": jsha('3')}}
			}},
			{"a delivery with no outcome", fails("replay.answers"), func(m jobj) { replay(m)["answers"] = janswers(3000, jobj{"202": 2990}) }},
			{"offered 20% under", fails("replay.rate"), func(m jobj) { replay(m)["offered_per_s"] = 4.0 }},
			{"the generator's corpus", map[string]ClauseStatus{"replay.public-input": ClauseIncomplete}, func(m jobj) { replay(m)["corpus"].(jobj)["source"] = "webhook-corpus" }},
			{"the foreign secret refused", fails("replay.signature"), foreign},
		})
		run := base()
		foreign(run)
		run["run"].(jobj)["expect_fail"] = jlist("replay.signature")
		if r := judgeOK(t, reg, "h-v-replay", run, JudgeOptions{}); !r.Passed {
			t.Errorf("the replay run with its foreign_secret delivery reads %s (%s)", r.Status, r.Error)
		}
		replay(run)["foreign_secret"] = jobj{"sent": 1, "refused": 0}
		replay(run)["answers"] = janswers(3000, jobj{"202": 3000})
		if r := judgeOK(t, reg, "h-v-replay", run, JudgeOptions{}); r.Passed {
			t.Error("a replay whose foreign-secret delivery was accepted passes")
		}
	})

	t.Run("h-v-drive-events", func(t *testing.T) {
		t.Parallel()
		log := jobj{"drive": "d", "lines": jobj{}, "refused": []any{}, "missing": []any{}, "shown": true}
		drive := func(reads jobj, extra jobj) []any {
			var rs []any
			for _, name := range slices.Sorted(maps.Keys(reads)) {
				rs = append(rs, jobj{"name": name, "at": jt(time.Minute), "value": reads[name], "object": nil})
			}
			d := jobj{"phase": "drives", "at_s": 60.0, "started_at": jt(time.Minute), "ended_at": jt(2 * time.Minute), "params": jobj{},
				"outcome": "made", "not_run_route": nil, "error": nil, "evidence": []any{}, "build": testHarnessCommit, "reads": rs}
			maps.Copy(d, extra)
			return []any{d}
		}
		answers := []any{jobj{"request": "team_publish", "subject": "s1"}, jobj{"request": "captured_publish", "subject": "s2"}}
		base := func() jobj {
			m := judgeBase("h-v-drive-events")
			p := judgePhase("drives")
			var names []string
			for _, c := range driveClauses {
				if !slices.Contains(names, c.drive) {
					names = append(names, c.drive)
				}
			}
			p["events"] = jlist(names...)
			m["phases"] = []any{p}
			m["drives"] = jobj{
				"interest_registration": drive(jobj{
					"answers":                        []any{jobj{"request": "register", "status": 200}, jobj{"request": "heartbeat", "status": 200}, jobj{"request": "remove_interest", "status": 200}},
					"interest_record":                jobj{"topics": 302, "topics_bytes": 1048000, "record_bytes": 1048300, "generation": "G", "chunks": 2},
					"interest_keys_after_register":   jlist("=chunk.G.0", "=chunk.G.1", "load-drive-interest"),
					"interest_keys_after_heartbeat":  jlist("=chunk.H.0", "=chunk.H.1", "load-drive-interest"),
					"interest_keys_after_deregister": []any{},
					"claim_revisions":                jobj{"before_heartbeat": 4, "after_heartbeat": 5},
					"second_listener":                jobj{"listener": "l1", "topics": 302, "missing": 0},
					"log":                            log,
				}, jobj{"params": jobj{"topics": 302, "total_bytes": 1048000}}),
				"held_first_delivery_mention": drive(jobj{
					"order": []any{
						jobj{"step": "event_stored", "at": jt(1 * time.Second)}, jobj{"step": "event_delivery_held", "at": jt(2 * time.Second)},
						jobj{"step": "mention_stored", "at": jt(3 * time.Second)}, jobj{"step": "mention_waiting", "at": jt(78 * time.Second)},
						jobj{"step": "event_delivery_released", "at": jt(79 * time.Second)}, jobj{"step": "event_received", "at": jt(120 * time.Second)},
						jobj{"step": "mention_received", "at": jt(121 * time.Second)},
					},
					"held_delivery": []any{jobj{"event_id": "dispatch-41"}}, "stored_mention": []any{jobj{"event_id": "m1"}}, "log": log,
				}, nil),
				"role_holder_kill": drive(jobj{"deliveries_to_next_holder": jobj{"owed": jlist("e1"), "received": []any{jobj{"event_id": "e1"}}}, "log": log}, nil),
				"takeover_stalled_handback": drive(jobj{"client_send_queue": 512, "deliveries": []any{}, "naks": []any{}},
					jobj{"handback_proxy": "stalling", "bytes_held_in_client_send_queue": true, "client_send_queue": 512}),
				"role_lane_refused_revoked": drive(jobj{"self_health_probe": jlist("p1", "p2"), "rebind": jlist("r1"), "log": log}, nil),
				"two_failed_requests":       drive(jobj{"answers": answers}, nil),
				"resend_in_process": drive(jobj{"answers": []any{
					jobj{"request": "team_publish", "status": 200, "event_id": "e1", "stored": true, "sent_at": jt(0), "at": jt(3 * time.Second)},
					jobj{"request": "captured_publish", "status": 503, "code": "maybe_stored", "retry_after": "1", "sent_at": jt(0), "at": jt(3 * time.Second)},
					jobj{"request": "team_publish_resend", "status": 200, "event_id": "e1", "duplicate": true, "stored": true, "sent_at": jt(time.Second), "at": jt(3 * time.Second)},
					jobj{"request": "captured_publish_resend", "status": 503, "code": "maybe_stored", "retry_after": "1", "sent_at": jt(time.Second), "at": jt(4 * time.Second)},
				}}, nil),
				"webhook_replay_in_process": drive(jobj{"answers": []any{jobj{"request": "webhook_replay", "status": 503}, jobj{"request": "delivery_exception", "stored": true}},
					"in_process_lines": jlist("l1"), "log": log}, nil),
				"undecodable_role_envelope":  drive(jobj{"session_copies": []any{}, "kept_lane_copy": jlist("c1"), "log": log}, nil),
				"unreadable_role_frame_kept": drive(jobj{"kept_lane_error_line": jlist("e1"), "log": log}, nil),
			}
			return m
		}
		read := func(m jobj, drive, name string) jobj {
			for _, r := range m["drives"].(jobj)[drive].([]any)[0].(jobj)["reads"].([]any) {
				if r.(jobj)["name"] == name {
					return r.(jobj)
				}
			}
			t.Fatalf("no read %s of %s", name, drive)
			return nil
		}
		record := func(m jobj, drive string) jobj { return m["drives"].(jobj)[drive].([]any)[0].(jobj) }
		interest := func(m jobj, name string) jobj { return read(m, "interest_registration", name) }
		moment := func(m jobj, step string) jobj {
			for _, o := range read(m, "held_first_delivery_mention", "order")["value"].([]any) {
				if o.(jobj)["step"] == step {
					return o.(jobj)
				}
			}
			t.Fatalf("no moment %s of the held mention", step)
			return nil
		}
		fromRunFile := func(file string) jobj {
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			eff, err := planCommittedRun(data)
			if err != nil {
				t.Fatal(err)
			}
			meta, err := eff.Meta(file, data)
			if err != nil {
				t.Fatal(err)
			}
			m := base()
			m["run"] = meta
			phaseOf(m, 0)["events"] = jlist(runEventNames(&eff.Run)...)
			return m
		}
		historical := func() jobj {
			m := fromRunFile("runs/h-v-drive-22a9041a.yaml")
			drives := m["drives"].(jobj)
			for name := range drives {
				if name != "interest_registration" {
					delete(drives, name)
				}
			}
			interest(m, "interest_record")["value"].(jobj)["topics_bytes"] = 1182682
			record(m, "interest_registration")["params"].(jobj)["total_bytes"] = 1182682
			return m
		}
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
					phaseOf(m, 0)["events"] = []any{}
				}},
				{"another recorded drive has incomplete evidence", fails("drives.event-exists"), func(m jobj) {
					other := base()["drives"].(jobj)["role_holder_kill"]
					m["drives"].(jobj)["role_holder_kill"] = other
					read(m, "role_holder_kill", "log")["value"] = jobj{"shown": false}
				}},
			}, []string{"drives.registration", "drives.event-exists", "drives.refusals"})
			m := historical()
			m["drives"].(jobj)["role_holder_kill"] = base()["drives"].(jobj)["role_holder_kill"]
			r := judgeOK(t, sideAJudges(), "h-v-drive-events", m, JudgeOptions{})
			if !r.Passed || statusOf(r, "drives.role-kill") != "" {
				t.Fatalf("a complete extra record changes the selected clauses\n%s", verdictText(r))
			}
		})
		t.Run("the head run and an omitted declaration require every drive", func(t *testing.T) {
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
			for _, file := range []string{"", "runs/h-v-drive-events.yaml"} {
				t.Run(file, func(t *testing.T) {
					source := base
					if file != "" {
						source = func() jobj { return fromRunFile(file) }
					}
					checkJudgeRows(t, sideAJudges(), "h-v-drive-events", source, JudgeOptions{}, rows)
				})
			}
		})
		t.Run("one selected drive can require two evidence clauses", func(t *testing.T) {
			selected := func() jobj {
				m := base()
				m["run"].(jobj)["effective"].(jobj)["drive_coverage"] = jlist("role_lane_refused_revoked")
				m["drives"] = jobj{"role_lane_refused_revoked": m["drives"].(jobj)["role_lane_refused_revoked"]}
				phaseOf(m, 0)["events"] = jlist("role_lane_refused_revoked")
				return m
			}
			checkJudgeRows(t, sideAJudges(), "h-v-drive-events", selected, JudgeOptions{}, []judgeRow{
				{"no refused-role evidence", fails("drives.refused-role"), func(m jobj) {
					read(m, "role_lane_refused_revoked", "self_health_probe")["value"] = jlist("p1")
				}},
				{"no revoked-role evidence", fails("drives.revoked-role"), func(m jobj) {
					read(m, "role_lane_refused_revoked", "rebind")["value"] = []any{}
				}},
			}, []string{"drives.refused-role", "drives.revoked-role", "drives.event-exists", "drives.refusals"})
		})
		t.Run("the judge refuses invalid recorded coverage", func(t *testing.T) {
			for _, coverage := range []any{[]any{}, jlist("no_such_drive"), jlist("register"), jlist("interest_registration", "interest_registration"), "interest_registration", nil} {
				m := base()
				m["run"].(jobj)["effective"].(jobj)["drive_coverage"] = coverage
				r, err := sideAJudges().judge(context.Background(), "h-v-drive-events", judgeRecordOf(t, m), JudgeOptions{})
				if err == nil || !strings.Contains(err.Error(), "drive_coverage") || r.Passed {
					t.Errorf("coverage %v reads %s, error %v", coverage, r.Status, err)
				}
			}
		})
		t.Run("the reading proxy still matches only its expected failure", func(t *testing.T) {
			m := fromRunFile("runs/controls/h-v-drive-events-reading-proxy.yaml")
			d := record(m, "takeover_stalled_handback")
			d["outcome"], d["error"], d["handback_proxy"], d["bytes_held_in_client_send_queue"] = "failed", "the hand-back's bytes left the client's send queue", "reading", false
			r := judgeOK(t, sideAJudges(), "h-v-drive-events", m, JudgeOptions{})
			if !r.Passed || !slices.Equal(r.ExpectFail, []string{"drives.handback"}) || statusOf(r, "drives.handback") != ClauseFail {
				t.Fatalf("the reading proxy control reads %s (%s)\n%s", r.Status, r.Error, verdictText(r))
			}
			delete(m["drives"].(jobj), "takeover_stalled_handback")
			if r := judgeOK(t, sideAJudges(), "h-v-drive-events", m, JudgeOptions{}); r.Passed || statusOf(r, "drives.event-exists") != ClauseFail {
				t.Fatalf("the reading proxy control forgives its missing drive\n%s", verdictText(r))
			}
		})
		t.Run("an empty session row left behind after deregistration passes", func(t *testing.T) {
			m := base()
			interest(m, "interest_keys_after_deregister")["value"] = jlist("load-drive-interest")
			record(m, "interest_registration")["reads"] = append(record(m, "interest_registration")["reads"].([]any),
				jobj{"name": "interest_record_after_deregister", "at": jt(time.Minute), "value": jobj{"found": true, "topics": 0}, "object": nil})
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
				record(m, "interest_registration")["reads"] = append(record(m, "interest_registration")["reads"].([]any),
					jobj{"name": "interest_record_after_deregister", "at": jt(time.Minute), "value": jobj{"found": true, "topics": 1}, "object": nil})
			}},
			{"a chunk key left behind alongside an empty row", fails("drives.registration"), func(m jobj) {
				interest(m, "interest_keys_after_deregister")["value"] = jlist("=chunk.G.1", "load-drive-interest")
				record(m, "interest_registration")["reads"] = append(record(m, "interest_registration")["reads"].([]any),
					jobj{"name": "interest_record_after_deregister", "at": jt(time.Minute), "value": jobj{"found": true, "topics": 0}, "object": nil})
			}},
			{"a left session key with no record read", fails("drives.registration"), func(m jobj) {
				interest(m, "interest_keys_after_deregister")["value"] = jlist("load-drive-interest")
			}},
			{"no stored mention", fails("drives.first-delivery"), func(m jobj) { read(m, "held_first_delivery_mention", "stored_mention")["value"] = []any{} }},
			{"two copies of the mention", fails("drives.first-delivery"), func(m jobj) {
				read(m, "held_first_delivery_mention", "stored_mention")["value"] = []any{jobj{"event_id": "m1"}, jobj{"event_id": "m1"}}
			}},
			{"the mention's copy before the event", fails("drives.first-delivery"), func(m jobj) { moment(m, "mention_received")["at"] = jt(119 * time.Second) }},
			{"the mention stored before the event was held", fails("drives.first-delivery"), func(m jobj) { moment(m, "mention_stored")["at"] = jt(1 * time.Second) }},
			{"a mention that did not wait", fails("drives.first-delivery"), func(m jobj) {
				order := read(m, "held_first_delivery_mention", "order")
				order["value"] = slices.DeleteFunc(order["value"].([]any), func(o any) bool { return o.(jobj)["step"] == "mention_waiting" })
			}},
			{"an event held for less than a minute", fails("drives.first-delivery"), func(m jobj) {
				moment(m, "mention_waiting")["at"], moment(m, "event_delivery_released")["at"] = jt(20*time.Second), jt(21*time.Second)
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
			{"the hand-back held by a reading proxy", fails("drives.handback"), func(m jobj) {
				d := record(m, "takeover_stalled_handback")
				d["outcome"], d["error"], d["handback_proxy"], d["bytes_held_in_client_send_queue"] = "failed", "the hand-back's bytes left the client's send queue", "reading", false
			}},
			{"one failed probe", fails("drives.refused-role"), func(m jobj) { read(m, "role_lane_refused_revoked", "self_health_probe")["value"] = jlist("p1") }},
			{"no rebind", fails("drives.revoked-role"), func(m jobj) { read(m, "role_lane_refused_revoked", "rebind")["value"] = []any{} }},
			{"one subject", fails("drives.failed-requests"), func(m jobj) {
				read(m, "two_failed_requests", "answers")["value"] = []any{jobj{"subject": "s1"}, jobj{"subject": "s1"}}
			}},
			{"a resend made after its first was answered", fails("drives.resends"), func(m jobj) {
				read(m, "resend_in_process", "answers")["value"].([]any)[2].(jobj)["sent_at"] = jt(4 * time.Second)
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
			{"no replay in process", fails("drives.replay-inflight"), func(m jobj) { read(m, "webhook_replay_in_process", "in_process_lines")["value"] = []any{} }},
			{"a delivery exception the stream lacks", fails("drives.replay-inflight"), func(m jobj) {
				read(m, "webhook_replay_in_process", "answers")["value"].([]any)[1].(jobj)["stored"] = false
			}},
			{"no kept-lane copy", fails("drives.bad-envelope"), func(m jobj) { read(m, "undecodable_role_envelope", "kept_lane_copy")["value"] = []any{} }},
			{"two kept-lane copies", fails("drives.bad-envelope"), func(m jobj) { read(m, "undecodable_role_envelope", "kept_lane_copy")["value"] = jlist("c1", "c2") }},
			{"a copy to the session that does not hold the role", fails("drives.bad-envelope"), func(m jobj) {
				read(m, "undecodable_role_envelope", "session_copies")["value"] = jlist("c1")
			}},
			{"no kept-lane ERROR line", fails("drives.unreadable-role"), func(m jobj) {
				read(m, "unreadable_role_frame_kept", "kept_lane_error_line")["value"] = []any{}
			}},
			{"an event the catalogue lacks", fails("drives.event-exists"), func(m jobj) {
				p := phaseOf(m, 0)
				p["events"] = append(p["events"].([]any), "no_such_drive")
			}},
		})
	})

	t.Run("h-v-production", func(t *testing.T) {
		t.Parallel()
		base := func() jobj { return judgeLoad("h-v-production") }
		checkJudgeRows(t, sideAJudges(), "h-v-production", base, JudgeOptions{}, []judgeRow{
			{"a build identity left out", fails("production.merge-build"), func(m jobj) { m["builds"].([]any)[1].(jobj)["binary_sha256"] = nil }},
			{"a build of another commit", fails("production.merge-build"), func(m jobj) {
				b := m["builds"].([]any)[0].(jobj)
				b["commit"], b["requested"] = jsha('7')[:40], jobj{"kind": "commit", "value": jsha('7')[:40]}
			}},
			{"one replica", fails("production.cluster"), func(m jobj) { m["cluster"].(jobj)["streams"].([]any)[0].(jobj)["replicas"] = 1 }},
			{"no Wait result", fails("production.durable-results"), func(m jobj) { m["process_output"].([]any)[0].(jobj)["wait_result"] = nil }},
			{"no storage-to-receipt time", fails("production.counts"), func(m jobj) { phaseOf(m, 0)["counts"].(jobj)["storage_to_receipt"] = jlatency(0) }},
			{"an unknown profile version", fails("production.profile"), func(m jobj) { phaseOf(m, 0)["profile"].(jobj)["version"] = "no-such-version" }},
		})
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
				if c, _ := m.Clause(drop); c.Side != SideA {
					continue
				}
				reg := newJudgeRegistry()
				reg.addCheck(m.Check, SideA, passingJudge(m, SideA, drop, ClausePass))
				if hasB {
					reg.addCheck(m.Check, SideB, passingJudge(m, SideB, "", ClausePass))
				}
				r := judgeOK(t, reg, m.Check, judgeBase(m.Check), JudgeOptions{})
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
				out = append(out, ClauseVerdict{ID: id, Status: status, Detail: "test verdict"})
			}
			return out, nil
		})
		m := judgeBase("h-v-traffic")
		m["phases"] = []any{judgePhase("traffic")}
		m["run"].(jobj)["expect_fail"] = jlist("traffic.api-coherent")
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
		rec := judgeRecordOf(t, judgeLoad("h-v-job"))
		if _, err := sideAJudges().judge(ctx, "h-v-no-such-check", rec, JudgeOptions{}); err == nil {
			t.Error("the judge reads a check the manifest lacks")
		}
		r, err := newJudgeRegistry().judge(ctx, "h-v-job", rec, JudgeOptions{})
		if err == nil || r.Passed || len(r.Clauses) != 9 {
			t.Errorf("a check no side registered reads %s with %d clauses (%v)", r.Status, len(r.Clauses), err)
		}
		for _, v := range r.Clauses {
			if v.Status != ClauseIncomplete {
				t.Errorf("%s of an unregistered check reads %s", v.ID, v.Status)
			}
		}
		if _, err := sideAJudges().judge(ctx, "h-v-job", rec, JudgeOptions{CopyKind: "no-such-copy"}); err == nil {
			t.Error("the judge reads a copy kind no side registered")
		}
		if _, ok := LookupCopyKind("no-such-copy"); ok {
			t.Error("LookupCopyKind finds a copy kind no side registered")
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
			rec.Run.ExpectFail = []string{"job.cluster"}
			return rec, nil
		})
		if r, err := reg.judge(ctx, "h-v-job", rec, JudgeOptions{CopyKind: "one-server-less"}); err != nil || !r.Passed || r.CopyKind != "one-server-less" {
			t.Errorf("the registered copy reads %s (%s, %v)", r.Status, r.Error, err)
		}
		if len(rec.Run.ExpectFail) != 0 {
			t.Error("a copy changed its original")
		}
		failed := judgeLoad("h-v-job")
		failed["cluster"].(jobj)["streams"].([]any)[0].(jobj)["replicas"] = 1
		if r, err := reg.judge(ctx, "h-v-job", judgeRecordOf(t, failed), JudgeOptions{CopyKind: "one-server-less"}); err != nil || r.Passed || !strings.Contains(r.Error, "no failed original") {
			t.Errorf("a copy of a failing original reads %s (%s, %v)", r.Status, r.Error, err)
		}

		accounting, _ := CheckClauseManifest("h-v-api-accounting")
		ext := newJudgeRegistry()
		ext.addCheck("h-v-api-accounting", "", passingJudge(accounting, SideB, "", ClausePass))
		good := judgeBase("h-v-api-accounting")
		good["execution"] = judgeExternal(0, jlist("native-proof.json"), jobj{"schema": 1})
		if r := judgeOK(t, ext, "h-v-api-accounting", good, JudgeOptions{}); !r.Passed {
			t.Errorf("an external test with its artifacts reads %s (%s)", r.Status, r.Error)
		}
		missing := judgeBase("h-v-api-accounting")
		missing["execution"] = judgeExternal(0, jlist("native-proof.json"), jobj{"schema": 1})
		x := missing["execution"].(jobj)
		x["artifacts"], x["missing_artifacts"] = []any{}, jlist("native-proof.json")
		if r := judgeOK(t, ext, "h-v-api-accounting", missing, JudgeOptions{}); r.Passed || !strings.Contains(r.Error, "exited 0") {
			t.Errorf("an external test that exits 0 with a missing artifact reads %s (%s)", r.Status, r.Error)
		}
	})
}

// A case variant requires only the clauses that name it, side B's lists among them, and the
// addition variant unrelayed_plant the normal clauses and its own. A variant that a check's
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

	events, _ := CheckClauseManifest("h-v-events")
	normal, _ := events.RequiredClauses(VariantNormal)
	if ids, err := events.RequiredClauses(VariantUnrelayedPlant); err != nil || !slices.Equal(ids, append(slices.Clone(normal), "events.unrelayed-population")) || variantKinds[VariantUnrelayedPlant] != additionVariant {
		t.Errorf("an unrelayed_plant run requires %v (%v); want the normal clauses %v and events.unrelayed-population", ids, err, normal)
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
	normal, _ := counters.RequiredClauses(VariantNormal)
	if r := judgeOK(t, reg, "h-v-counters", judgeBase("h-v-counters"), JudgeOptions{}); r.Passed || len(r.Clauses) != len(normal) || statusOf(r, "counters.no-move") != ClauseFail {
		t.Errorf("a normal record whose counters.no-move fails reads %s passed=%v (%s)\n%s", r.Status, r.Passed, r.Error, verdictText(r))
	}
	record := judgeBase("h-v-counters")
	record["run"].(jobj)["variant"] = VariantRepairWindow
	r := judgeOK(t, reg, "h-v-counters", record, JudgeOptions{})
	var ids []string
	for _, v := range r.Clauses {
		ids = append(ids, v.ID)
	}
	if !r.Passed || r.Variant != VariantRepairWindow || !slices.Equal(ids, []string{"counters.repair-window"}) {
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

func judgeExternal(code int, artifacts []any, extension jobj) jobj {
	var refs []any
	for _, a := range artifacts {
		ref := jref("artifacts/" + a.(string))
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

func judgeStepAt(index int) time.Duration { return time.Duration(index+1)*10*time.Minute - time.Minute }

func judgeStepped(check string, audit bool) jobj {
	m := judgeBase(check)
	m["cluster"] = judgeCluster()
	m["programs"] = []any{jobj{"program": "listener", "instance_id": "machine-0-a", "connection_names": jlist("envoy-listener"), "started_at": jt(time.Minute)}}
	var phases []any
	memstats := jobj{"sys": 700, "heap_sys": 400, "stack_sys": 100, "mspan_sys": 50, "mcache_sys": 50, "buck_hash_sys": 25, "gc_sys": 50, "other_sys": 25}
	var steps []any
	for i, factor := range []float64{1, 2, 4, 6, 8, 10} {
		p := judgePhase("stepped")
		p["step"], p["profile"].(jobj)["scale"], p["profile"].(jobj)["steps"] = i, fmt.Sprint(factor), []any{1.0, 2.0, 4.0, 6.0, 8.0, 10.0}
		phases = append(phases, p)
		at := judgeStepAt(i)
		var servers []any
		for s := range 3 {
			name := fmt.Sprintf("nats-%d", s)
			r := func(object string) jobj { return jread(fmt.Sprintf("steps/stepped/%d/%s/%s", i, name, object), at) }
			sv := jobj{"server": name, "heap_profile": r("heap.pb.gz"), "heap_debug1": r("heap-debug1.txt"), "varz": r("varz.json"),
				"jsz_pages": []any{r("jsz-page-0.json")}, "raftz": r("raftz.json"), "memory_current": r("memory.current"), "memory_stat": r("memory.stat"),
				"memory_current_bytes": 1 << 20, "memory_stat_values": jobj{"anon": 1000}, "memstats": maps.Clone(memstats), "memstats_sum_holds": true}
			if !audit {
				sv["advisory_subscribers"] = []any{jobj{"account": "ENVOY", "subscriptions": 0, "read": r("subsz-ENVOY.json")}}
			}
			servers = append(servers, sv)
		}
		steps = append(steps, jobj{"phase": "stepped", "index": i, "load_factor": factor, "started_at": jt(at - 9*time.Minute), "ended_at": jt(at),
			"collection": jobj{"earliest_start": jt(at), "latest_completion": jt(at + time.Second), "span_s": 1.0, "within_5s": true},
			"servers":    servers, "publish_ack": jlatency(100), "fetch": jlatency(100), "including_audit_advisories": audit, "failures": []any{}})
	}
	m["phases"], m["steps"] = phases, steps
	if audit {
		m["audit"] = judgeAudit()
	}
	return m
}

func judgeAudit() jobj {
	var connections, readiness, quiet, steps, drain []any
	for s := range 3 {
		name, id := fmt.Sprintf("nats-%d", s), fmt.Sprintf("NSERVER%d", s)
		connections = append(connections, jobj{"server": name, "server_id": id, "connected_at": jt(0), "disconnected_at": nil,
			"subscriptions": jlist(">"), "pending_limits": jobj{"msgs": 1000000, "bytes": 1 << 30}, "dropped": 0, "slow_consumer_events": 0})
		for _, account := range []string{"ENVOY", "NOJS"} {
			readiness = append(readiness, jobj{"server": name, "account": account, "listed": true, "read": jread("audit/"+name+"/subsz-"+account+".json", 5*time.Second)})
		}
		quiet = append(quiet, jobj{"server": name, "now": jt(10 * time.Second), "api_total": 100, "api_inflight": nil, "read": jread("audit/"+name+"/quiet.json", 10*time.Second)})
		drain = append(drain, jobj{"server": name,
			"equal_reads": []any{jobj{"now": jt(3 * time.Hour), "api_total": 6100}, jobj{"now": jt(3*time.Hour + 10*time.Second), "api_total": 6100}},
			"system_varz": jobj{"requested_at": jt(3*time.Hour + 11*time.Second), "answered_at": jt(3*time.Hour + 12*time.Second), "now": jt(3*time.Hour + 12*time.Second), "api_total": 6100},
			"marker":      jobj{"published_at": jt(3*time.Hour + 13*time.Second), "received_at": jt(3*time.Hour + 14*time.Second)},
			"timed_out":   false})
	}
	for i := range 6 {
		var servers []any
		byServer := jobj{}
		for s := range 3 {
			id := fmt.Sprintf("NSERVER%d", s)
			servers = append(servers, jobj{"server": fmt.Sprintf("nats-%d", s),
				"first":           jobj{"now": jt(judgeStepAt(i) - 9*time.Minute), "api_total": i * 1000},
				"second":          jobj{"now": jt(judgeStepAt(i)), "api_total": i*1000 + 1000},
				"api_total_delta": 1000, "advisories": 1000})
			byServer[id] = 1000
		}
		steps = append(steps, jobj{"phase": "stepped", "index": i, "servers": servers, "advisories": 3000, "api_total_delta": 3000,
			"difference_ratio": 0.0, "minimum_met": true, "within_tolerance": true, "failures": []any{},
			"tally": jobj{"by_operation": jobj{"STREAM.INFO": 3000}, "by_client": jobj{"envoy-listener": 3000}, "by_server": byServer,
				"by_account": jobj{"ENVOY": 3000}, "no_client": 0, "no_jetstream_accounts": jobj{}, "next_pulls": 0, "unknown_clients": []any{}}})
	}
	return jobj{"connections": connections, "readiness": readiness, "quiet_point": quiet, "steps": steps, "drain": drain,
		"whole_run": jobj{"advisories": 18000, "api_total_delta": 18000, "difference_ratio": 0.0, "within_tolerance": true},
		"subjects":  jref("audit-subjects.json")}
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
	if failed.RunID != failRun || !failed.Failed || failed.Complete || !failed.Ended() || failed.FailedCount != 2 ||
		!slices.ContainsFunc(failed.Conditions, func(c ManagerJobCondition) bool { return c.Type == "Failed" && c.Reason == "BackoffLimitExceeded" }) {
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
		m := judgeLoad("h-v-job")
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
	if report.Passed || report.Status != ReportKilled || !report.JobEnded || len(report.Clauses) != 9 || len(report.Attempts) != 1 {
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

func timingTestVerdict(t *testing.T, record *EndRecord, reader ObjectReader) ClauseVerdict {
	t.Helper()
	report, err := sideAJudges().judge(context.Background(), "h-v-event-faults", record, JudgeOptions{Attempt: reader})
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
	w.phases = append(w.phases, phase)
	w.oc.Recorder.Run.Checks = []string{"h-v-event-faults"}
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
	w.phases = append(w.phases, phase)
	w.oc.Recorder.Run.Checks = []string{"h-v-event-faults"}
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
	if !maps.Equal(answers.Publish.ByStatus, map[string]int{answerPubAck: 2, answerPublishError: 3, answerFlushed: 1}) ||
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
						if row["window"] == "steady" {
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

func TestUnrelatedJudgesIgnoreTimingTranscriptShapes(t *testing.T) {
	t.Parallel()
	for _, check := range []string{"h-v-job", "h-v-memory", "h-v-profiles"} {
		t.Run(check, func(t *testing.T) {
			t.Parallel()
			record := judgeLoad(check)
			if check == "h-v-memory" {
				record = judgeStepped(check, false)
			}
			before := judgeOK(t, sideAJudges(), check, record, JudgeOptions{})
			for _, raw := range record["phases"].([]any) {
				phase := raw.(jobj)
				phase["registration_transcripts"] = jobj{"not": "a registration array"}
				phase["recipient_transcripts"] = "not a frame array"
				phase["session_stops"] = 42
			}
			report := judgeOK(t, sideAJudges(), check, record, JudgeOptions{})
			if report.Passed != before.Passed || report.Status != before.Status || len(report.Clauses) != len(before.Clauses) {
				t.Fatalf("irrelevant timing transcripts changed %s:\n%s", check, verdictText(report))
			}
			for _, verdict := range before.Clauses {
				if got := statusOf(report, verdict.ID); got != verdict.Status {
					t.Errorf("irrelevant timing transcripts changed %s from %s to %s:\n%s", verdict.ID, verdict.Status, got, verdictText(report))
				}
			}
		})
	}
}

func TestTimingVerdictsRejectAnotherSessionsRecord(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		w, store := timingTestWorkload(t)
		previous := timingTestPhase(t, w, "previous", 0)
		e, s, _ := newEventTestContext(t, 6)
		clock := &eventTestClock{at: previous["started_at"].(time.Time).Add(time.Millisecond)}
		e.Now, e.Sleep = clock.Now, clock.Sleep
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
		s.answer(s.specs["s0"])
		if _, err := RunEvent(ctx, e, ScheduledEvent{Name: "clean_stop", Phase: "current", Params: map[string]any{"sessions": 1}}); err != nil {
			t.Fatal(err)
		}
		timingTestRecoveryEvents(t, w, current, e, s)
		if _, err := e.StoreMessages(ctx, []string{"s1"}, 1); err != nil {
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
		w.phases = append(w.phases, previous, current)
		w.oc.Recorder.Run.Checks = []string{"h-v-event-faults"}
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
	const check, target = "h-v-job", "job.not-served"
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
	}{
		{"matched control", ExecutorExternalTest, true, ClauseFail, nil, true, true},
		{"no registered callback", "", true, ClauseFail, nil, false, false},
		{"another executor's callback", "another-executor", true, ClauseFail, nil, false, false},
		{"unmatched control", ExecutorExternalTest, false, ClauseFail, nil, false, true},
		{"incomplete evidence", ExecutorExternalTest, true, ClauseIncomplete, nil, false, false},
		{"unexpected failed clause", ExecutorExternalTest, true, ClauseFail, func(e *EndRecord) {
			e.Run.ExpectFail = nil
		}, false, false},
		{"no expected failure", ExecutorExternalTest, true, ClausePass, func(e *EndRecord) {
			e.Run.ExpectFail = nil
		}, false, false},
		{"incomplete attempt", ExecutorExternalTest, true, ClauseFail, func(e *EndRecord) {
			e.Status = StatusIncomplete
		}, false, false},
		{"failed attempt", ExecutorExternalTest, true, ClauseFail, func(e *EndRecord) {
			e.Status = StatusFailed
		}, false, false},
		{"execution failure", ExecutorExternalTest, true, ClauseFail, func(e *EndRecord) {
			e.Failures = append(e.Failures, FailureRecord{Kind: "execution", Detail: "capture failed"})
		}, false, false},
		{"missing artifact", ExecutorExternalTest, true, ClauseFail, func(e *EndRecord) {
			e.Execution.Artifacts = nil
		}, false, false},
		{"timed-out child", ExecutorExternalTest, true, ClauseFail, func(e *EndRecord) {
			e.Execution.Exit.TimedOut = true
		}, false, false},
		{"signalled child", ExecutorExternalTest, true, ClauseFail, func(e *EndRecord) {
			e.Execution.Exit.Signal = new("SIGTERM")
		}, false, false},
		{"failed finalizer beside exit zero", ExecutorExternalTest, true, ClauseFail, func(e *EndRecord) {
			e.Execution.Exit.Code = new(0)
			e.Finalizers = append(e.Finalizers, FinalizerResult{Name: "control", Observer: "core", Verdict: VerdictFail})
		}, false, false},
		{"failed finalizer beside nonzero exit", ExecutorExternalTest, true, ClauseFail, func(e *EndRecord) {
			e.Finalizers = append(e.Finalizers, FinalizerResult{Name: "control", Observer: "core", Verdict: VerdictFail})
		}, false, false},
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
			base := judgeBase(check)
			base["run"].(jobj)["expect_fail"] = jlist(target)
			base["execution"] = judgeExternal(1, jlist("control.json"), jobj{"schema": 1, "matched": row.matched})
			end := judgeRecordOf(t, base)
			if row.change != nil {
				row.change(end)
			}
			report, err := reg.judge(context.Background(), check, end, JudgeOptions{})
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
			if got := axisDiffers(offeredComponents(offered), want, row.axis, 1, 0.20); len(got) != row.differences {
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
			if got := axisDiffers(offeredComponents(offered), want, row.axis, 1, 0.20); len(got) != row.differences {
				t.Errorf("%s comparison = %v, want %d differences", row.axis, got, row.differences)
			}
		})
	}
}
