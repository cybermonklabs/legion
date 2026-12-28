package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func (r *parityLatencyScriptRig) failDiscovery(path, directory string) []string {
	r.t.Helper()
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		r.t.Fatal(err)
	}
	if directory != "" {
		directory, err = filepath.EvalSymlinks(directory)
		if err != nil {
			r.t.Fatal(err)
		}
	}
	fixture := filepath.Join(r.harness, "discovery-failure.sh")
	r.write(fixture, []byte(`[[ ${0##*/} == recipients-parity.sh ]] || return 0
unset BASH_ENV
function [ {
  if [[ $# == 4 && $1 == '!' && $3 == "$FAKE_DISCOVERY_PATH" && ( $2 == -e || $2 == -L ) ]]; then
    return 0
  fi
  if [[ $# == 3 && $2 == "$FAKE_DISCOVERY_PATH" && ( $1 == -e || $1 == -L || $1 == -f || $1 == -r ) ]]; then
    return 1
  fi
  builtin '[' "$@"
}
function find {
  for arg in "$@"; do
    if [[ $arg == "$FAKE_DISCOVERY_DIR" ]]; then
      printf 'synthetic directory discovery failure\n' >&2
      return 1
    fi
  done
  command find "$@"
}
`), 0o644)
	return []string{"BASH_ENV=" + fixture, "FAKE_DISCOVERY_PATH=" + path, "FAKE_DISCOVERY_DIR=" + directory}
}

func (r *parityLatencyScriptRig) failSizeLookup(path string) []string {
	r.t.Helper()
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		r.t.Fatal(err)
	}
	fixture := filepath.Join(r.harness, "size-failure.sh")
	r.write(fixture, []byte(`[[ ${0##*/} == recipients-parity.sh ]] || return 0
unset BASH_ENV
function [ {
  if [[ $# == 3 && $1 == -s && $2 == "$FAKE_SIZE_PATH" ]]; then
    return 1
  fi
  if [[ $# == 4 && $1 == '!' && $2 == -s && $3 == "$FAKE_SIZE_PATH" ]]; then
    return 0
  fi
  builtin '[' "$@"
}
function wc {
  if [[ $# == 1 && $1 == -c && /dev/stdin -ef "$FAKE_SIZE_PATH" ]]; then
    printf 'synthetic original byte read failure\n' >&2
    return 1
  fi
  command wc "$@"
}
`), 0o644)
	return []string{"BASH_ENV=" + fixture, "FAKE_SIZE_PATH=" + path}
}

func TestRecipientsParityLatencyScriptOriginalSizeLookupFailureRefuses(t *testing.T) {
	for _, figure := range []string{"writes", "answers"} {
		t.Run(figure, func(t *testing.T) {
			r := newParityLatencyScriptRig(t)
			if output, err := r.latency([]string{"FAKE_RAW=within-pass"}, "1", figure, ""); err != nil {
				t.Fatalf("initial comparative pass: %v\n%s", err, output)
			}
			var original string
			if figure == "writes" {
				r.seedOriginal("1", "writes", "", `{"latency":[{"family":"POST /api/v1/issues","base":null,"head":{"count":10,"p95_ms":501,"p99_ms":600},"verdict":"OVER"}]}`)
				original = filepath.Join(r.identity("1", "writes", ""), "acquisition-2", "parity.json")
			} else {
				within := `{"latency":[{"family":"POST /api/v1/issues","base":null,"head":{"count":10,"p95_ms":20,"p99_ms":30},"verdict":"within"}]}`
				if _, err := r.evidence([]string{"FAKE_PARITY_JSON=" + within, "FAKE_EVIDENCE_POLLS=kill-after"}, "1"); err == nil {
					t.Fatal("expected interruption before original classification")
				}
				original = filepath.Join(r.identity("1", "answers", ""), "acquisition-2", "head-polls-latency.txt")
			}
			table, err := os.ReadFile(original)
			if err != nil {
				t.Fatal(err)
			}
			statePath := filepath.Join(r.identity("1", figure, ""), "state.json")
			stateBefore, err := os.ReadFile(statePath)
			if err != nil {
				t.Fatal(err)
			}
			publicPath := filepath.Join(r.root, "parity", "results", "latency-judgment-"+figure+".json")
			publicBefore, err := os.ReadFile(publicPath)
			if err != nil {
				t.Fatal(err)
			}
			replays, polls := slices.Clone(r.calls("replay-calls")), slices.Clone(r.calls("polls-calls"))
			if output, err := r.latency(r.failSizeLookup(original), "1", figure, ""); err == nil {
				t.Fatalf("failed size lookup did not refuse recovery\n%s", output)
			}
			if after, err := os.ReadFile(original); err != nil || !bytes.Equal(table, after) {
				t.Fatalf("failed size lookup replaced original evidence: %v", err)
			}
			if after, err := os.ReadFile(statePath); err != nil || !bytes.Equal(stateBefore, after) {
				t.Fatalf("failed size lookup replaced saved judgment: %v", err)
			}
			if after, err := os.ReadFile(publicPath); err != nil || !bytes.Equal(publicBefore, after) {
				t.Fatalf("failed size lookup replaced public judgment: %v", err)
			}
			if !bytes.Equal(replays, r.calls("replay-calls")) || !bytes.Equal(polls, r.calls("polls-calls")) {
				t.Fatal("failed size lookup ran another measurement")
			}
			if output, err := r.latency(nil, "1", figure, ""); err == nil {
				t.Fatalf("restored read lost the retained original breach\n%s", output)
			}
			state := parityLatencyTestRead(t, statePath)
			family := "POST /api/v1/issues"
			if figure == "answers" {
				family = "GET /api/v1/agents/{session_id}/answers"
			}
			if state["verdict"] != "OVER" || parityLatencyTestFamily(t, state, family)["trigger"] == nil {
				t.Fatalf("restored read did not recover original breach: %v", state)
			}
			if !bytes.Equal(replays, r.calls("replay-calls")) || !bytes.Equal(polls, r.calls("polls-calls")) {
				t.Fatal("restored read repeated completed measurements")
			}
		})
	}
}

func (r *parityLatencyScriptRig) useRealReplayProducer() {
	r.t.Helper()
	source, err := os.ReadFile("run-step.sh")
	if err != nil {
		r.t.Fatal(err)
	}
	r.write(filepath.Join(r.harness, "run-step.sh"), source, 0o755)
	common := filepath.Join(r.harness, "common.sh")
	source, err = os.ReadFile(common)
	if err != nil {
		r.t.Fatal(err)
	}
	source = append(source, []byte("\ncheck_cpu_pinning() { :; }\n")...)
	r.write(common, source, 0o644)
	stack := filepath.Join(r.harness, "stack.sh")
	source, err = os.ReadFile(stack)
	if err != nil {
		r.t.Fatal(err)
	}
	prefix := `#!/usr/bin/env bash
case $1 in
  build-info) printf '%040d false\n' 2; exit 0 ;;
  stop) exit 0 ;;
  reset)
    mkdir -p "$LOADTEST_ROOT/replay" "$LOADTEST_ROOT/logs"
    printf '{}\n' >"$LOADTEST_ROOT/replay/last-reset.json"
    : >"$LOADTEST_ROOT/logs/listener.out"
    : >"$LOADTEST_ROOT/logs/nats.out"
    : >"${!#}"
    exit 0 ;;
  loadgen)
    case $2 in
      box-busy) printf '0.00\n'; exit 0 ;;
      run)
        shift 2
        while [ $# -gt 0 ]; do
          case $1 in
            -out) dir=$2; shift 2 ;;
            -name) name=$2; shift 2 ;;
            *) shift ;;
          esac
        done
        printf '{"window_start":"2026-12-20T10:00:00Z","window_end":"2026-12-20T10:00:02Z","end":"2026-12-20T10:00:03Z","replay":{"outbox_wait":{"ended":"quiet"}}}\n' >"$dir/meta.json"
        printf '{"replay":{"saturated":false}}\n' >"$dir/summary.json"
        printf '%s\n' "$name" >>"$LOADTEST_ROOT/replay-calls"
        printf '%s\n' "${FAKE_RAW:-fail}" >"$dir/raw-fixture"
        if [ "${FAKE_SIXTH_REPLAY_REFUSAL:-}" = 1 ] && [ "$(wc -l <"$LOADTEST_ROOT/replay-calls")" = 6 ]; then exit 1; fi
        exit "${FAKE_PRODUCER_RC:-0}" ;;
      tables)
        printf 'rendered\n' >"$3/TABLES.md"
        if [ "${FAKE_SIXTH_TABLES_REFUSAL:-}" = 1 ] && [ "$(wc -l <"$LOADTEST_ROOT/replay-calls")" = 6 ]; then exit 1; fi
        exit "${FAKE_TABLES_RC:-0}" ;;
    esac ;;
esac
`
	r.write(stack, append([]byte(prefix), source...), 0o755)
}

func TestRecipientsParityLatencyReplayProducerCompletionBoundary(t *testing.T) {
	for _, tc := range []struct {
		name   string
		env    []string
		pass   bool
		status string
	}{
		{"successful", nil, true, "0\n"},
		{"refused after final files", []string{"FAKE_PRODUCER_RC=1"}, false, "1\n"},
		{"tables failed", []string{"FAKE_TABLES_RC=1"}, false, "0\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newParityLatencyScriptRig(t)
			r.useRealReplayProducer()
			env := append([]string{"LOADTEST_REPLAY_ISSUE=fixture"}, tc.env...)
			output, err := r.runScript(env, "run-step.sh", "producer", "--replay")
			if (err == nil) != tc.pass {
				t.Fatalf("real producer error = %v, want pass %v\n%s", err, tc.pass, output)
			}
			dir := filepath.Join(r.root, "runs", "producer")
			for _, file := range []string{"meta.json", "summary.json", "TABLES.md"} {
				if _, err := os.Stat(filepath.Join(dir, file)); err != nil {
					t.Fatalf("did not exercise final producer files: %s: %v\n%s", file, err, output)
				}
			}
			b, err := os.ReadFile(filepath.Join(dir, "run-exit-status"))
			if err != nil || string(b) != tc.status {
				t.Fatalf("producer exit status = %q, %v; want %q", b, err, tc.status)
			}
		})
	}
}

func TestRecipientsParityLatencyScriptRebuildsBeforeCompletedRecovery(t *testing.T) {
	for _, fault := range []string{"valid", "set aside", "build refusal"} {
		t.Run(fault, func(t *testing.T) {
			r := newParityLatencyScriptRig(t)
			r.seedOriginal("1", "writes", "", `{"latency":[{"family":"POST /api/v1/issues","base":null,"head":{"count":100,"p95_ms":501,"p99_ms":600},"verdict":"OVER"}]}`)
			if _, err := r.latency([]string{"FAKE_AGGREGATE_KILL=before"}, "1", "writes", ""); err == nil {
				t.Fatal("expected interruption after completing six inputs")
			}
			id := r.identity("1", "writes", "")
			acquisition := filepath.Join(id, "acquisition-2")
			journal, err := os.ReadFile(filepath.Join(acquisition, "completed-inputs.txt"))
			if err != nil {
				t.Fatal(err)
			}
			rows := strings.Split(strings.TrimSpace(string(journal)), "\n")
			if len(rows) != 6 {
				t.Fatalf("completed inputs: %q", journal)
			}
			var measurements []string
			for i, ms := range []int64{30, 20, 40, 25, 50, 35} {
				fields := strings.Split(rows[i], "\t")
				if len(fields) != 3 || fields[2] != "complete" {
					t.Fatalf("incomplete input: %q", rows[i])
				}
				step := fields[1]
				summary := `{}`
				if fault == "set aside" && i == 0 {
					summary = `{"set_aside":{"why":"generator oversend"}}`
				}
				r.write(filepath.Join(step, "summary.json"), []byte(summary), 0o644)
				r.write(filepath.Join(step, "meta.json"), []byte(`{"window_start":"2026-12-20T10:00:00Z"}`), 0o644)
				r.write(filepath.Join(step, "dispatch.log"), []byte(parityRequestLines("POST", "/api/v1/issues", 100, ms)), 0o644)
				for _, file := range []string{"summary.json", "meta.json", "dispatch.log"} {
					measurements = append(measurements, filepath.Join(step, file))
				}
			}
			current, err := os.ReadFile(filepath.Join(r.harness, "loadgen"))
			if err != nil {
				t.Fatal(err)
			}
			r.write(filepath.Join(r.harness, "loadgen"), []byte(`#!/usr/bin/env bash
printf '%s\n' "$*" >>"$LOADTEST_ROOT/stale-loadgen-calls"
if [ "$2" = -remeasure ]; then
  printf 'figure writes measured again: the head passes a family where its lowest p95 and p99 are no higher than the base'\''s highest\n'
  printf '  POST /api/v1/issues: base p95 [1 1 1] p99 [1 1 1]; head p95 [1 1 1] p99 [1 1 1]; pass\nPASS\n'
  exit 0
fi
`+strings.TrimPrefix(parityLoadgenClient, "#!/usr/bin/env bash\n")), 0o755)
			if _, err := r.run(nil, "--base", "base", "--rate", "1", "--compare-only"); err == nil {
				t.Fatal("comparison without retained database records succeeded")
			}
			r.write(filepath.Join(r.harness, "loadgen"), current, 0o755)
			preserved := append(measurements,
				filepath.Join(acquisition, "completed-inputs.txt"),
				filepath.Join(id, "acquisition-1", "parity.json"),
				filepath.Join(id, "state.json"),
				filepath.Join(r.root, "parity", "results", "latency-judgment-writes.json"),
			)
			if fault == "build refusal" {
				for _, path := range []string{filepath.Join(id, "raw-report.txt"), filepath.Join(r.root, "parity", "results", "latency-writes.txt")} {
					r.write(path, []byte("previous published report\n"), 0o644)
					preserved = append(preserved, path)
				}
			}
			before := make(map[string][]byte)
			for _, path := range preserved {
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				before[path] = b
			}
			producers := slices.Clone(r.calls("replay-calls"))
			env := []string{"FAKE_REAL_REMEASURE=1"}
			if fault == "build refusal" {
				env = append(env, "FAKE_BUILD_LOADGEN_RC=23")
			}
			output, runErr := r.latency(env, "1", "writes", "")
			if (runErr == nil) != (fault == "valid") {
				t.Fatalf("recovery error = %v, fault %q\n%s", runErr, fault, output)
			}
			if !bytes.Equal(producers, r.calls("replay-calls")) || len(r.calls("polls-calls")) != 0 {
				t.Fatal("recovery repeated completed measurements")
			}
			if calls := r.calls("stale-loadgen-calls"); len(calls) != 0 {
				t.Fatalf("recovery executed another checkout's comparator: %s", calls)
			}
			if fault == "valid" {
				report, err := os.ReadFile(filepath.Join(acquisition, "raw-report.txt"))
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(string(report), "base p95 [30 40 50] p99 [30 40 50]; head p95 [20 25 35] p99 [20 25 35]; pass\nPASS\n") {
					t.Fatalf("recovery did not use this checkout's real reader: %s", report)
				}
				if state := parityLatencyTestRead(t, filepath.Join(id, "state.json")); state["verdict"] != "pass" {
					t.Fatalf("valid recovered comparison did not pass: %v", state)
				}
				return
			}
			if fault == "set aside" && !strings.Contains(output, "set aside") {
				t.Fatalf("recovery did not refuse the recorded invalid measurement\n%s", output)
			}
			if _, err := os.Stat(filepath.Join(acquisition, "raw-report.txt")); !os.IsNotExist(err) {
				t.Fatalf("refused recovery published a raw report: %v", err)
			}
			for path, b := range before {
				after, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(b, after) {
					t.Fatalf("refused recovery changed retained %s: %v", path, err)
				}
			}
		})
	}
}

func TestRecipientsParitySeedProbeRefusesUnknownRule(t *testing.T) {
	for _, tc := range []struct {
		name, reply, status, count string
		prepare, validate          bool
	}{
		{"rule present", "f\n", "0", "0", true, false},
		{"rule absent valid authors", "t\n", "0", "0", true, true},
		{"rule absent invalid authors", "t\n", "0", "2", false, true},
		{"failed query", "", "2", "0", false, false},
		{"failed query with false", "f\n", "2", "0", false, false},
		{"unexpected result", "unknown\n", "0", "0", false, false},
		{"extra rows", "t\nf\n", "0", "0", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newParityLatencyScriptRig(t)
			r.write(filepath.Join(r.harness, "probe-reply"), []byte(tc.reply), 0o644)
			r.write(filepath.Join(r.harness, "probe-status"), []byte(tc.status), 0o644)
			r.write(filepath.Join(r.harness, "authors-count"), []byte(tc.count+"\n"), 0o644)
			r.write(filepath.Join(r.harness, "packages/envoy/internal/dispatch/store/migrations/20261221000100_artifact_versions_authors_shape.up.sql"), []byte("select 1;\n"), 0o644)
			output, runErr := r.evidence([]string{
				"FAKE_PARITY_JSON=" + `{"latency":[{"family":"POST /api/v1/issues","base":null,"head":{"count":100,"p95_ms":20,"p99_ms":30},"verdict":"within"}]}`,
				"FAKE_EVIDENCE_POLLS=pass",
			}, "1")
			if (runErr == nil) != tc.prepare {
				t.Fatalf("seed preflight error = %v, want replay %v\n%s", runErr, tc.prepare, output)
			}
			calls, err := os.ReadFile(filepath.Join(r.harness, "sql-calls"))
			if err != nil {
				t.Fatal(err)
			}
			prepared := len(r.calls("replay-calls")) != 0
			if prepared != tc.prepare {
				t.Fatalf("replay preparation continued = %v, want %v\n%s", prepared, tc.prepare, output)
			}
			validated := strings.Contains(string(calls), "select count(*) from public.artifact_versions")
			if validated != tc.validate {
				t.Fatalf("authors validation ran = %v, want %v\n%s", validated, tc.validate, calls)
			}
			if tc.validate && !strings.Contains(string(calls), "drop database parity_seed_check\n") {
				t.Fatalf("seed copy was not cleaned up\n%s", calls)
			}
			if !tc.prepare && !tc.validate && strings.Contains(output, "stored versions ran: skipped") {
				t.Fatalf("unknown probe claimed a successful preflight\n%s", output)
			}
		})
	}
}

func TestRecipientsParityLatencyScriptCompletedAggregationRecovery(t *testing.T) {
	recoverCompletedAggregation(t, "before", "after", "publication", "completion-publication")
}

func TestRecipientsParityLatencyScriptSixthReplayRecovery(t *testing.T) {
	recoverCompletedAggregation(t, "tables-sixth", "refused-sixth", "legacy-receiptless", "legacy-meta-receiptless")
}

func recoverCompletedAggregation(t *testing.T, kills ...string) {
	t.Helper()
	for _, kill := range kills {
		t.Run(kill, func(t *testing.T) {
			r := newParityLatencyScriptRig(t)
			if kill == "completion-publication" || kill == "tables-sixth" || kill == "refused-sixth" || strings.HasPrefix(kill, "legacy-") {
				r.useRealReplayProducer()
			}
			id := r.identity("1", "writes", "")
			r.seedOriginal("1", "writes", "", `{"latency":[{"family":"POST /api/v1/issues","base":null,"head":{"count":10,"p95_ms":501,"p99_ms":600},"verdict":"OVER"}]}`)
			env := []string{"FAKE_AGGREGATE_KILL=" + kill}
			if kill == "publication" {
				env = []string{"FAKE_REPORT_PUBLISH_KILL=1"}
			}
			if kill == "completion-publication" || strings.HasPrefix(kill, "legacy-") {
				env = []string{"FAKE_COMPLETION_PUBLISH_KILL=1"}
			} else if kill == "refused-sixth" {
				env = []string{"FAKE_SIXTH_REPLAY_REFUSAL=1"}
			} else if kill == "tables-sixth" {
				env = []string{"FAKE_SIXTH_TABLES_REFUSAL=1"}
			}
			if _, err := r.latency(env, "1", "writes", ""); err == nil {
				t.Fatal("expected interruption of offline aggregation/publication")
			}
			completed := r.calls("replay-calls")
			if len(strings.Split(strings.TrimSpace(string(completed)), "\n")) != 6 {
				t.Fatalf("expected six completed inputs, got %q", completed)
			}
			if strings.HasPrefix(kill, "legacy-") {
				journal := filepath.Join(id, "acquisition-2", "completed-inputs.txt")
				b, err := os.ReadFile(journal)
				if err != nil {
					t.Fatal(err)
				}
				lines := strings.Split(strings.TrimSpace(string(b)), "\n")
				step := strings.Split(lines[5], "\t")[1]
				if err := os.Remove(filepath.Join(step, "run-exit-status")); err != nil {
					t.Fatal(err)
				}
				if kill == "legacy-meta-receiptless" {
					if err := os.Remove(filepath.Join(step, "summary.json")); err != nil {
						t.Fatal(err)
					}
				}
				statePath := filepath.Join(id, "state.json")
				before, err := os.ReadFile(statePath)
				if err != nil {
					t.Fatal(err)
				}
				if output, err := r.latency(nil, "1", "writes", ""); err == nil || !strings.Contains(output, "completion is unknown") {
					t.Fatalf("receipt-less finalized evidence did not refuse explicitly: %v\n%s", err, output)
				}
				if _, err := os.Stat(filepath.Join(id, "acquisition-2", "disposition")); !os.IsNotExist(err) {
					t.Fatalf("ambiguous receipt-less acquisition was marked terminal incomplete: %v", err)
				}
				after, err := os.ReadFile(statePath)
				if err != nil || !bytes.Equal(before, after) || !bytes.Equal(completed, r.calls("replay-calls")) ||
					len(r.calls("aggregate-calls")) != 0 {
					t.Fatalf("ambiguous completed evidence changed state or repeated load: %v", err)
				}
				return
			}
			if output, err := r.latency(nil, "1", "writes", ""); err == nil {
				t.Fatalf("saved completed measurements should fail comparatively\n%s", output)
			}
			after := r.calls("replay-calls")
			if kill == "refused-sixth" {
				if len(strings.Split(strings.TrimSpace(string(after)), "\n")) != 12 {
					t.Fatalf("refused sixth replay was not restarted: %q", after)
				}
			} else if !bytes.Equal(completed, after) {
				t.Fatalf("recovery repeated completed replay inputs: before %q, after %q", completed, after)
			}
			state := parityLatencyTestRead(t, filepath.Join(id, "state.json"))
			if state["verdict"] != "fail" {
				t.Fatalf("offline recovery did not preserve judgment: %v", state)
			}
		})
	}
}

func TestRecipientsParityLatencyScriptRetiresIncompleteAcquisitionAcrossWindows(t *testing.T) {
	retireIncompleteAcquisitionAcrossWindows(t, false, false)
}

func TestRecipientsParityLatencyScriptRetiresIncompleteAcquisitionAcrossWindowsWithoutDisposition(t *testing.T) {
	retireIncompleteAcquisitionAcrossWindows(t, true, false)
}

func TestRecipientsParityLatencyScriptRetiresIncompleteAcquisitionAcrossWindowsOnFailedKindRead(t *testing.T) {
	retireIncompleteAcquisitionAcrossWindows(t, true, true)
}

func retireIncompleteAcquisitionAcrossWindows(t *testing.T, legacy, failedKind bool) {
	t.Helper()
	r := newParityLatencyScriptRig(t)
	r.useRealReplayProducer()
	if _, err := r.latency([]string{"FAKE_SIXTH_REPLAY_REFUSAL=1"}, "1", "writes", "5m"); err == nil {
		t.Fatal("expected the sixth replay to refuse")
	}
	if output, err := r.latency(nil, "1", "writes", "5m"); err != nil {
		t.Fatalf("successful retry should pass absolute limits: %v\n%s", err, output)
	}
	id := r.identity("1", "writes", "5m")
	disposition := filepath.Join(id, "acquisition-1", "disposition")
	if b, err := os.ReadFile(disposition); err != nil || string(b) != "incomplete\n" {
		t.Fatalf("refused acquisition disposition = %q, %v; want incomplete", b, err)
	}
	if legacy {
		if err := os.Remove(disposition); err != nil {
			t.Fatal(err)
		}
	}
	statePath := filepath.Join(id, "state.json")
	before, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(r.root, "runs")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(r.root, "runs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if output, err := r.latency([]string{"FAKE_RAW=breach-fail"}, "1", "writes", "10m"); err == nil {
		t.Fatalf("the other window's measured breach should fail\n%s", output)
	}
	replays := slices.Clone(r.calls("replay-calls"))
	aggregations := slices.Clone(r.calls("aggregate-calls"))
	if failedKind {
		publicPath := filepath.Join(r.root, "parity", "results", "latency-judgment-writes.json")
		public, err := os.ReadFile(publicPath)
		if err != nil {
			t.Fatal(err)
		}
		r.write(filepath.Join(r.harness, "cat"), []byte(`#!/usr/bin/env bash
if [ "${!#}" -ef "$FAKE_KIND_READ_PATH" ]; then
  n=0
  if [ -f "$LOADTEST_ROOT/kind-reads" ]; then read -r n <"$LOADTEST_ROOT/kind-reads"; fi
  n=$((n + 1))
  printf '%s\n' "$n" >"$LOADTEST_ROOT/kind-reads"
  if [ "$n" = 2 ]; then exit 1; fi
fi
PATH=${PATH#*:} exec cat "$@"
`), 0o755)
		env := []string{"FAKE_KIND_READ_PATH=" + filepath.Join(id, "acquisition-2", "kind")}
		output, runErr := r.latency(env, "1", "writes", "5m")
		if err := os.Remove(filepath.Join(r.harness, "cat")); err != nil {
			t.Fatal(err)
		}
		if runErr == nil {
			t.Fatalf("failed kind read did not refuse recovery\n%s", output)
		}
		for _, file := range []string{"raw-report.txt", "disposition"} {
			if _, err := os.Stat(filepath.Join(id, "acquisition-1", file)); !os.IsNotExist(err) {
				t.Fatalf("failed kind read published an older acquisition's %s: %v\n%s", file, err, output)
			}
		}
		after, err := os.ReadFile(statePath)
		if err != nil || !bytes.Equal(before, after) || !bytes.Equal(replays, r.calls("replay-calls")) ||
			!bytes.Equal(aggregations, r.calls("aggregate-calls")) {
			t.Fatalf("failed kind read changed judgment or acquired evidence: %v\n%s", err, output)
		}
		if after, err := os.ReadFile(publicPath); err != nil || !bytes.Equal(public, after) {
			t.Fatalf("failed kind read changed public judgment: %v", err)
		}
	}
	if output, err := r.latency(nil, "1", "writes", "5m"); err != nil {
		t.Fatalf("returning to the first window imported reused foreign steps: %v\n%s", err, output)
	}
	wantDisposition := "incomplete\n"
	if legacy {
		wantDisposition = "superseded\n"
	}
	if b, err := os.ReadFile(disposition); err != nil || string(b) != wantDisposition {
		t.Fatalf("superseded acquisition disposition = %q, %v; want %q", b, err, wantDisposition)
	}
	after, err := os.ReadFile(statePath)
	if err != nil || !bytes.Equal(before, after) || !bytes.Equal(replays, r.calls("replay-calls")) ||
		!bytes.Equal(aggregations, r.calls("aggregate-calls")) {
		t.Fatalf("returning to the completed identity changed judgment or acquired evidence: %v", err)
	}
}

func TestRecipientsParityLatencyScriptJournalReadFailureDoesNotRetireCompletedRuns(t *testing.T) {
	for _, failure := range []string{"journal read", "kind discovery"} {
		t.Run(failure, func(t *testing.T) {
			r := newParityLatencyScriptRig(t)
			if _, err := r.latency([]string{"FAKE_AGGREGATE_KILL=before"}, "1", "writes", ""); err == nil {
				t.Fatal("expected interrupted aggregation")
			}
			acquisition := filepath.Join(r.identity("1", "writes", ""), "acquisition-1")
			journal := filepath.Join(acquisition, "completed-inputs.txt")
			original, err := os.ReadFile(journal)
			if err != nil {
				t.Fatal(err)
			}
			statePath := filepath.Join(filepath.Dir(acquisition), "state.json")
			before, err := os.ReadFile(statePath)
			if err != nil {
				t.Fatal(err)
			}
			publicPath := filepath.Join(r.root, "parity", "results", "latency-judgment-writes.json")
			public, err := os.ReadFile(publicPath)
			if err != nil {
				t.Fatal(err)
			}
			replays := slices.Clone(r.calls("replay-calls"))
			aggregations := slices.Clone(r.calls("aggregate-calls"))
			var env []string
			if failure == "journal read" {
				if err := os.Remove(journal); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("/proc/self/mem", journal); err != nil {
					t.Fatal(err)
				}
			} else {
				env = r.failDiscovery(filepath.Join(acquisition, "kind"), acquisition)
			}
			output, runErr := r.latency(env, "1", "writes", "")
			if failure == "journal read" {
				if err := os.Remove(journal); err != nil {
					t.Fatal(err)
				}
				r.write(journal, original, 0o644)
			}
			if runErr == nil {
				t.Errorf("unsuccessful journal read did not refuse recovery\n%s", output)
			}
			if _, err := os.Stat(filepath.Join(acquisition, "disposition")); !os.IsNotExist(err) {
				t.Errorf("unsuccessful journal read retired completed measurements: %v\n%s", err, output)
			}
			if _, err := os.Stat(filepath.Join(acquisition, "raw-report.txt")); !os.IsNotExist(err) {
				t.Errorf("unsuccessful journal read published a raw report: %v", err)
			}
			if after, err := os.ReadFile(statePath); err != nil || !bytes.Equal(before, after) {
				t.Errorf("unsuccessful journal read changed judgment: %v", err)
			}
			if after, err := os.ReadFile(publicPath); err != nil || !bytes.Equal(public, after) {
				t.Errorf("unsuccessful journal read changed public judgment: %v", err)
			}
			if !bytes.Equal(replays, r.calls("replay-calls")) || !bytes.Equal(aggregations, r.calls("aggregate-calls")) {
				t.Fatal("unsuccessful journal read repeated or aggregated completed measurements")
			}
			if output, err := r.latency(nil, "1", "writes", ""); err != nil {
				t.Fatalf("restored journal did not recover offline: %v\n%s", err, output)
			}
			if !bytes.Equal(replays, r.calls("replay-calls")) {
				t.Fatal("restored journal repeated completed measurements")
			}
		})
	}
}

func TestRecipientsParityLatencyScriptRetriesIncompleteJournals(t *testing.T) {
	for _, name := range []string{"empty", "short", "unpublished kind", "empty original"} {
		t.Run(name, func(t *testing.T) {
			r := newParityLatencyScriptRig(t)
			acquisition := r.acquisition("1", "writes", "", "six-run")
			var journal []byte
			if name == "short" {
				step := filepath.Join(r.root, "runs", "interrupted-base")
				if err := os.MkdirAll(step, 0o755); err != nil {
					t.Fatal(err)
				}
				journal = []byte("base\t" + step + "\tcomplete\n")
			}
			path := filepath.Join(acquisition, "completed-inputs.txt")
			r.write(path, journal, 0o644)
			if name == "unpublished kind" {
				if err := os.Remove(filepath.Join(acquisition, "kind")); err != nil {
					t.Fatal(err)
				}
			}
			if name == "empty original" {
				r.write(filepath.Join(acquisition, "kind"), []byte("original\n"), 0o644)
				r.write(filepath.Join(acquisition, "parity.json"), nil, 0o644)
			}
			if output, err := r.latency(nil, "1", "writes", ""); err != nil {
				t.Fatalf("valid %s journal prevented retry: %v\n%s", name, err, output)
			}
			disposition, err := os.ReadFile(filepath.Join(acquisition, "disposition"))
			if name == "unpublished kind" || name == "empty original" {
				if !os.IsNotExist(err) {
					t.Fatalf("unpublished registration was retired: %q, %v", disposition, err)
				}
			} else if err != nil || string(disposition) != "incomplete\n" {
				t.Fatalf("valid %s journal disposition = %q, %v", name, disposition, err)
			}
			if b, err := os.ReadFile(path); err != nil || !bytes.Equal(journal, b) {
				t.Fatalf("retry changed its previous %s journal: %v", name, err)
			}
			if len(strings.Split(strings.TrimSpace(string(r.calls("replay-calls"))), "\n")) != 6 {
				t.Fatalf("valid %s journal did not restart one six-run acquisition", name)
			}
		})
	}
}

func TestRecipientsParityLatencyScriptEvidencePreflightsUnavailableOriginal(t *testing.T) {
	for _, figure := range []string{"writes", "answers"} {
		t.Run(figure, func(t *testing.T) {
			r := newParityLatencyScriptRig(t)
			breach := `{"latency":[{"family":"POST /a","base":null,"head":{"count":10,"p95_ms":501,"p99_ms":600},"verdict":"OVER"}]}` + "\n"
			candidate := `{"latency":[{"family":"POST /a","base":null,"head":{"count":10,"p95_ms":25,"p99_ms":35},"verdict":"within"}]}` + "\n"
			row := "  POST /a: base p95 [10 10 10] p99 [20 20 20]; head p95 [30 30 30] p99 [40 40 40]; FAIL\n"
			env := []string{"FAKE_PARITY_JSON=" + strings.TrimSuffix(candidate, "\n"), "FAKE_EVIDENCE_POLLS=pass"}
			if figure == "answers" {
				breach = "| GET /api/v1/agents/{session_id}/answers | 100 | 1 | 301 | 600 | 700 | 0 | 0 | 0 | 1.0 | 100 | 0 | 100 | 100 | 100 | 0 | FAIL: p95 301 ms > 300 ms |\n"
				candidate = "| GET /api/v1/agents/{session_id}/answers | 100 | 1 | 25 | 35 | 700 | 0 | 0 | 0 | 1.0 | 100 | 0 | 100 | 100 | 100 | 0 | pass |"
				candidate += strings.Repeat(" ", len(breach)-len(candidate)-1) + "\n"
				row = "  GET /api/v1/agents/{session_id}/answers: base p95 [10 10 10] p99 [20 20 20]; head p95 [30 30 30] p99 [40 40 40]; FAIL\n"
				env = []string{"FAKE_PARITY_JSON=" + `{"latency":[{"family":"POST /a","base":null,"head":{"count":10,"p95_ms":25,"p99_ms":35},"verdict":"within"}]}`, "FAKE_ANSWERS_TABLE=" + candidate}
			}
			if len(candidate) != len(breach) {
				t.Fatalf("same-size candidate fixture has %d bytes, breach has %d", len(candidate), len(breach))
			}
			r.seedOriginal("1", figure, "", breach)
			original := filepath.Join(r.identity("1", figure, ""), "acquisition-1")
			comparison := r.acquisition("1", figure, "", "six-run")
			family := "POST /a"
			if figure == "answers" {
				family = "GET /api/v1/agents/{session_id}/answers"
			}
			header := "figure " + figure + " measured again: the head passes a family where its lowest p95 and p99 are no higher than the base's highest\n"
			r.write(filepath.Join(comparison, "raw-report.txt"), []byte(header+row+"FAIL: "+family+"\n"), 0o644)
			if output, err := r.latency(nil, "1", figure, ""); err == nil {
				t.Fatalf("initial conditional failure passed\n%s", output)
			}
			path := filepath.Join(r.identity("1", figure, ""), "state.json")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			publicPath := filepath.Join(r.root, "parity", "results", "latency-judgment-"+figure+".json")
			public, err := os.ReadFile(publicPath)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(original); err != nil {
				t.Fatal(err)
			}
			output, runErr := r.evidence(env, "1")
			if _, err := os.Stat(original); !os.IsNotExist(err) {
				t.Fatalf("classified acquisition path was recreated before reconciliation: %v\n%s", err, output)
			}
			producer := "compare-calls"
			if figure == "answers" {
				producer = "evidence-polls-calls"
			}
			if len(r.calls(producer)) != 0 {
				t.Fatalf("original producer ran before evidence reconciliation\n%s", output)
			}
			if runErr == nil {
				t.Fatalf("unavailable classified acquisition did not refuse\n%s", output)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("unavailable original replaced prior judgment: %v", err)
			}
			after, err = os.ReadFile(publicPath)
			if err != nil || !bytes.Equal(public, after) {
				t.Fatalf("unavailable original replaced public judgment: %v", err)
			}
		})
	}
}

func TestRecipientsParityLatencyScriptExistingReportSurvivesRemovedRunInputs(t *testing.T) {
	for _, figure := range []string{"writes", "answers"} {
		t.Run(figure, func(t *testing.T) {
			r := newParityLatencyScriptRig(t)
			if output, err := r.latency(nil, "1", figure, ""); err != nil {
				t.Fatalf("initial completed comparison: %v\n%s", err, output)
			}
			statePath := filepath.Join(r.identity("1", figure, ""), "state.json")
			state := parityLatencyTestRead(t, statePath)
			acquisition := filepath.Dir(state["report"].(string))
			b, err := os.ReadFile(filepath.Join(acquisition, "completed-inputs.txt"))
			if err != nil {
				t.Fatal(err)
			}
			for line := range strings.SplitSeq(strings.TrimSpace(string(b)), "\n") {
				fields := strings.Split(line, "\t")
				if err := os.RemoveAll(fields[1]); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.ReadFile(statePath)
			if err != nil {
				t.Fatal(err)
			}
			aggregate := slices.Clone(r.calls("aggregate-calls"))
			replays, polls := slices.Clone(r.calls("replay-calls")), slices.Clone(r.calls("polls-calls"))
			if output, err := r.latency(nil, "1", figure, ""); err != nil {
				t.Fatalf("retained classified raw report depended on reusable run directories: %v\n%s", err, output)
			}
			after, err := os.ReadFile(statePath)
			if err != nil || !bytes.Equal(before, after) || !bytes.Equal(aggregate, r.calls("aggregate-calls")) ||
				!bytes.Equal(replays, r.calls("replay-calls")) || !bytes.Equal(polls, r.calls("polls-calls")) {
				t.Fatalf("raw report recovery changed judgment, reaggregated or ran load: %v", err)
			}
		})
	}
}
