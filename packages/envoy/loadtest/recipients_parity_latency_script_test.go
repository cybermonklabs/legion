package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func (r *parityLatencyScriptRig) acquisition(rate, figure, window, kind string) string {
	r.t.Helper()
	for n := 1; ; n++ {
		path := filepath.Join(r.identity(rate, figure, window), fmt.Sprintf("acquisition-%d", n))
		if _, err := os.Stat(path); os.IsNotExist(err) {
			r.write(filepath.Join(path, "kind"), []byte(kind+"\n"), 0o644)
			return path
		} else if err != nil {
			r.t.Fatal(err)
		}
	}
}

func TestRecipientsParityLatencyScriptUnconfirmedComparisonReplacement(t *testing.T) {
	for _, footer := range []string{"", "FAIL: POST /a\n"} {
		t.Run(strings.TrimSpace(footer), func(t *testing.T) {
			r := newParityLatencyScriptRig(t)
			r.seedOriginal("1", "writes", "", `{"latency":[{"family":"POST /a","base":null,"head":{"count":10,"p95_ms":501,"p99_ms":600},"verdict":"OVER"}]}`)
			header := "figure writes measured again: the head passes a family where its lowest p95 and p99 are no higher than the base's highest\n"
			row := "  POST /a: base p95 [40 40 40] p99 [50 50 50]; head p95 [20 20 20] p99 [30 30 30]; pass\n"
			acquisition := r.acquisition("1", "writes", "", "six-run")
			r.write(filepath.Join(acquisition, "raw-report.txt"), []byte(header+row+footer), 0o644)
			r.seedOriginal("1", "writes", "", `{"latency":[{"family":"POST /a","base":null,"head":{"count":10,"p95_ms":25,"p99_ms":35},"verdict":"within"}]}`)
			if output, err := r.latency(nil, "1", "writes", ""); err == nil {
				t.Fatalf("original replacement certified an unconfirmed comparison\n%s", output)
			}
			state := parityLatencyTestRead(t, filepath.Join(r.identity("1", "writes", ""), "state.json"))
			family := parityLatencyTestFamily(t, state, "POST /a")
			if state["verdict"] != "OVER" || family["trigger"] == nil || family["samples"] != nil {
				t.Fatalf("ordered reconstruction accepted unconfirmed samples: %v", state)
			}
			confirmed := r.acquisition("1", "writes", "", "six-run")
			r.write(filepath.Join(confirmed, "raw-report.txt"), []byte(header+row+"PASS\n"), 0o644)
			if output, err := r.latency(nil, "1", "writes", ""); err != nil {
				t.Fatalf("confirmed replacement: %v\n%s", err, output)
			}
			if len(r.calls("replay-calls")) != 0 {
				t.Fatal("reconstruction repeated load")
			}
		})
	}
}

func TestRecipientsParityLatencyScriptSixthPollCompletesBeforeAuxiliaryWrites(t *testing.T) {
	for _, stop := range []string{"auxiliary", "before-verdict"} {
		t.Run(stop, func(t *testing.T) {
			r := newParityLatencyScriptRig(t)
			r.seedOriginal("1", "answers", "", "| GET /api/v1/agents/{session_id}/answers | 100 | 1 | 301 | 600 | 700 | 0 | 0 | 0 | 1.0 | 100 | 0 | 100 | 100 | 100 | 0 | FAIL: p95 301 ms > 300 ms |\n")
			if _, err := r.latency([]string{"FAKE_SIXTH_POLLS_KILL=" + stop}, "1", "answers", ""); err == nil {
				t.Fatal("expected interruption of sixth polls child")
			}
			before := slices.Clone(r.calls("polls-calls"))
			if string(before) != "base\nhead\nbase\nhead\nbase\nhead\n" {
				t.Fatalf("did not reach sixth poll: %q", before)
			}
			if stop == "auxiliary" && len(r.calls("auxiliary-writes")) == 0 {
				t.Fatal("did not reach auxiliary writes after sixth poll verdict")
			}
			if output, err := r.latency(nil, "1", "answers", ""); err == nil {
				t.Fatalf("retained original breach should fail comparison\n%s", output)
			}
			want := string(before)
			if stop == "before-verdict" {
				want += "base\nhead\nbase\nhead\nbase\nhead\n"
			}
			if got := string(r.calls("polls-calls")); got != want {
				t.Fatalf("recovery polls calls = %q, want %q", got, want)
			}
			state := parityLatencyTestRead(t, filepath.Join(r.identity("1", "answers", ""), "state.json"))
			if state["verdict"] != "fail" || len(r.calls("aggregate-calls")) == 0 {
				t.Fatalf("completed polls were not aggregated offline: %v", state)
			}
		})
	}
}

func TestRecipientsParityLatencyScriptRecoversEmptyOriginalRendering(t *testing.T) {
	for _, tc := range []struct {
		name, stop   string
		completed    bool
		markerLookup bool
	}{
		{"kill-empty", "kill-empty", true, false},
		{"kill-before-render", "kill-before-render", true, false},
		{"marker lookup failure", "kill-before-render", true, true},
		{"kill-failed-step", "kill-failed-step", false, false},
		{"empty verdict file", "kill-empty-verdict", false, false},
		{"no completion marker", "kill-no-marker", false, false},
		{"kill-set-aside", "kill-set-aside", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newParityLatencyScriptRig(t)
			within := `{"latency":[{"family":"POST /a","base":null,"head":{"count":10,"p95_ms":20,"p99_ms":30},"verdict":"within"}]}`
			if _, err := r.evidence([]string{"FAKE_PARITY_JSON=" + within, "FAKE_EVIDENCE_POLLS=" + tc.stop}, "1"); err == nil {
				t.Fatal("expected interruption between completed poll and rendered table")
			}
			before := slices.Clone(r.calls("evidence-polls-calls"))
			if tc.markerLookup {
				verdicts := filepath.Join(r.identity("1", "answers", ""), "acquisition-1", "verdicts.txt")
				if output, err := r.latency(r.failDiscovery(verdicts, ""), "1", "answers", ""); err == nil {
					t.Fatalf("failed completion-marker lookup did not refuse recovery\n%s", output)
				}
				if !bytes.Equal(before, r.calls("evidence-polls-calls")) || len(r.calls("polls-calls")) != 0 {
					t.Fatal("failed completion-marker lookup repeated completed load")
				}
			}
			if output, err := r.latency(nil, "1", "answers", ""); err != nil {
				t.Fatalf("offline renderer recovery: %v\n%s", err, output)
			}
			state := parityLatencyTestRead(t, filepath.Join(r.identity("1", "answers", ""), "state.json"))
			family := parityLatencyTestFamily(t, state, "GET /api/v1/agents/{session_id}/answers")
			if !tc.completed {
				if len(r.calls("polls-calls")) == 0 || family["initial_head"] != nil {
					t.Fatalf("unfinished producer was imported from its completed-looking summary: %v", state)
				}
				return
			}
			if !bytes.Equal(before, r.calls("evidence-polls-calls")) || len(r.calls("polls-calls")) != 0 {
				t.Fatal("offline rendering recovery repeated completed load")
			}
			if state["verdict"] != "pass" || family["initial_head"] == nil {
				t.Fatalf("completed poll was not imported from regenerated table: %v", state)
			}
		})
	}
}

func TestRecipientsParityLatencyScriptRefusesUnavailableCompletedOriginal(t *testing.T) {
	for _, corruption := range []string{"absent", "truncated", "unreadable", "directory", "kind", "kind unreadable", "reference"} {
		t.Run(corruption, func(t *testing.T) {
			r := newParityLatencyScriptRig(t)
			r.seedOriginal("1", "writes", "", `{"latency":[{"family":"POST /api/v1/issues","base":null,"head":{"count":10,"p95_ms":501,"p99_ms":600},"verdict":"OVER"}]}`)
			if output, err := r.latency(nil, "1", "writes", ""); err == nil {
				t.Fatalf("initial comparative failure passed\n%s", output)
			}
			statePath := filepath.Join(r.identity("1", "writes", ""), "state.json")
			state := parityLatencyTestRead(t, statePath)
			original := state["original_evidence"].([]any)[0].(string)
			r.seedOriginal("1", "writes", "", `{"latency":[{"family":"POST /api/v1/issues","base":null,"head":{"count":10,"p95_ms":25,"p99_ms":35},"verdict":"within"}]}`)
			env := []string{}
			switch corruption {
			case "absent":
				if err := os.Remove(original); err != nil {
					t.Fatal(err)
				}
			case "truncated":
				r.write(original, []byte(`{"latency":[`), 0o644)
			case "unreadable":
				r.write(filepath.Join(r.harness, "jq"), []byte("#!/usr/bin/env bash\nfor arg in \"$@\"; do if [ \"$arg\" = \"$FAKE_UNREADABLE_ORIGINAL\" ]; then exit 2; fi; done\nPATH=${PATH#*:} exec jq \"$@\"\n"), 0o755)
				env = append(env, "FAKE_UNREADABLE_ORIGINAL="+original)
			case "directory":
				if err := os.RemoveAll(filepath.Dir(original)); err != nil {
					t.Fatal(err)
				}
			case "kind":
				if err := os.Remove(filepath.Join(filepath.Dir(original), "kind")); err != nil {
					t.Fatal(err)
				}
			case "kind unreadable":
				kind := filepath.Join(filepath.Dir(original), "kind")
				if err := os.Remove(kind); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(kind, 0o755); err != nil {
					t.Fatal(err)
				}
			case "reference":
				state["original_evidence"] = append(state["original_evidence"].([]any), filepath.Join(r.identity("1", "writes", ""), "missing-original.json"))
				b, err := json.Marshal(state)
				if err != nil {
					t.Fatal(err)
				}
				r.write(statePath, b, 0o644)
			}
			before, err := os.ReadFile(statePath)
			if err != nil {
				t.Fatal(err)
			}
			publicPath := filepath.Join(r.root, "parity", "results", "latency-judgment-writes.json")
			public, err := os.ReadFile(publicPath)
			if err != nil {
				t.Fatal(err)
			}
			calls := slices.Clone(r.calls("replay-calls"))
			if output, err := r.latency(env, "1", "writes", ""); err == nil {
				t.Fatalf("unavailable completed evidence was silently omitted\n%s", output)
			}
			after, err := os.ReadFile(statePath)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("unavailable evidence replaced prior judgment: %v", err)
			}
			afterPublic, err := os.ReadFile(publicPath)
			if err != nil || !bytes.Equal(public, afterPublic) || !bytes.Equal(calls, r.calls("replay-calls")) {
				t.Fatalf("refusal changed public judgment or ran load: %v", err)
			}
		})
	}
}

func TestRecipientsParityLatencyScriptRegistrationRefusalPrecedesProducer(t *testing.T) {
	for _, failure := range []string{"digest", "identity directory", "acquisition directory", "kind allocation", "kind write", "kind publication"} {
		t.Run(failure, func(t *testing.T) {
			r := newParityLatencyScriptRig(t)
			command, body := "", ""
			switch failure {
			case "digest":
				command, body = "sha256sum", "exit 1\n"
			case "identity directory":
				command, body = "mkdir", "for arg in \"$@\"; do [[ $arg == */parity/latency/* ]] && exit 1; done\n"
			case "acquisition directory":
				command, body = "mkdir", "for arg in \"$@\"; do [[ $arg == */acquisition-* ]] && exit 1; done\n"
			case "kind allocation":
				command, body = "mktemp", "[[ $* == */kind.* ]] && exit 1\n"
			case "kind write":
				command, body = "mktemp", "if [[ $* == */kind.* ]]; then export PATH=${PATH#*:}; file=$(mktemp \"$@\") || exit 1; rm -f -- \"$file\"; mkdir -- \"$file\"; printf '%s\\n' \"$file\"; exit 0; fi\n"
			case "kind publication":
				command, body = "mv", "last=${!#}\n[[ $last == */kind ]] && exit 1\n"
			}
			r.write(filepath.Join(r.harness, command), []byte("#!/usr/bin/env bash\n"+body+"PATH=${PATH#*:} exec "+command+" \"$@\"\n"), 0o755)
			within := `{"latency":[{"family":"POST /a","base":null,"head":{"count":10,"p95_ms":20,"p99_ms":30},"verdict":"within"}]}`
			if output, err := r.evidence([]string{"FAKE_PARITY_JSON=" + within}, "1"); err == nil {
				t.Fatalf("registration failure was ignored\n%s", output)
			}
			if calls := r.calls("compare-calls"); len(calls) != 0 {
				t.Fatalf("producer ran despite registration failure in compare's || context: %q", calls)
			}
		})
	}
}

func TestRecipientsParityLatencyScriptIdentitySwitchRemovesStaleRawView(t *testing.T) {
	r := newParityLatencyScriptRig(t)
	if output, err := r.latency(nil, "1", "answers", ""); err != nil {
		t.Fatalf("initial measured identity: %v\n%s", err, output)
	}
	public := filepath.Join(r.root, "parity", "results", "latency-answers.txt")
	if _, err := os.Stat(public); err != nil {
		t.Fatal(err)
	}
	before := slices.Clone(r.calls("polls-calls"))
	r.seedOriginal("0.5", "answers", "", "| GET /api/v1/agents/{session_id}/answers | 100 | 1 | 20 | 30 | 40 | 0 | 0 | 0 | 1.0 | 100 | 0 | 100 | 100 | 100 | 0 | pass |\n")
	if output, err := r.latency(nil, "0.5", "answers", ""); err != nil {
		t.Fatalf("absolute-pass identity: %v\n%s", err, output)
	}
	if _, err := os.Stat(public); !os.IsNotExist(err) {
		t.Fatalf("new identity retained another identity's public raw report: %v", err)
	}
	if !bytes.Equal(before, r.calls("polls-calls")) {
		t.Fatal("absolute-pass identity ran load")
	}
}

func TestRecipientsParityLatencyScriptCommand(t *testing.T) {
	if os.Getenv("PARITY_LATENCY_TEST_CHILD") != "1" {
		return
	}
	at := slices.Index(os.Args, "--")
	if at < 0 {
		os.Exit(2)
	}
	var err error
	if os.Args[at+1] == "server-latency" {
		err = serverLatency(os.Args[at+2:], os.Stdout, os.Stderr)
	} else {
		err = runRecipientsParity(os.Args[at+1:])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

type parityLatencyScriptRig struct {
	t                         *testing.T
	root, harness, executable string
}

func newParityLatencyScriptRig(t *testing.T) *parityLatencyScriptRig {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r := &parityLatencyScriptRig{t: t, root: t.TempDir(), harness: t.TempDir(), executable: executable}
	for _, file := range []string{"recipients-parity.sh", "common.sh"} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		r.write(filepath.Join(r.harness, file), b, 0o755)
	}
	r.write(filepath.Join(r.harness, "replay-2026-10-26.json"), []byte(`{"seed":{"dump_sha256":"default-seed"}}`), 0o644)
	r.write(filepath.Join(r.harness, "git"), []byte("#!/bin/sh\ncase \"$*\" in *HEAD*) printf '%040d\\n' 2 ;; *) printf '%040d\\n' 1 ;; esac\n"), 0o755)
	r.write(filepath.Join(r.harness, "stack.sh"), []byte(`#!/usr/bin/env bash
case $1 in
  build-loadgen)
    [ "${FAKE_BUILD_LOADGEN_RC:-0}" = 0 ] || exit "$FAKE_BUILD_LOADGEN_RC"
    mkdir -p "$LOADTEST_ROOT/bin"
    cp -- "${BASH_SOURCE[0]%/*}/loadgen" "$LOADTEST_ROOT/bin/loadgen"
    exit 0 ;;
  setup)
    mkdir -p "$LOADTEST_ROOT/bin"
    printf '{"dispatch_binary_sha256":"0123456789abcdef0123456789abcdef"}\n' >"$LOADTEST_ROOT/bin/envoy-dispatch.json"
    exit 0 ;;
  replay-get) printf '%s\n' "$*" >>"$LOADTEST_ROOT/manifest-args"; exit 0 ;;
  start | replay-prepare) exit 0 ;;
  loadgen)
    if [ "$2" = server-latency ]; then
      shift 2
      exec "$PARITY_LATENCY_TEST_EXECUTABLE" -test.run '^TestRecipientsParityLatencyScriptCommand$' -- server-latency "$@"
    fi
    shift 2
    if [ "$1" = -remeasure ]; then
      printf '%s\n' "$*" >>"$LOADTEST_ROOT/aggregate-calls"
      if [ "${FAKE_AGGREGATE_KILL:-}" = before ]; then kill -KILL "$PPID"; exit 1; fi
      if [ "${FAKE_REAL_REMEASURE:-}" = 1 ]; then exec "$LOADTEST_ROOT/bin/loadgen" recipients-parity "$@"; fi
      for ((at=1; at<=$#; at++)); do
        if [ "${!at}" = -remeasure-head ]; then
          at=$((at + 1))
          first=${!at}
          first=${first%%,*}
          if [ -f "$first/raw-fixture" ]; then FAKE_RAW=$(cat "$first/raw-fixture"); fi
          break
        fi
      done
      figure=$2
      if [ "$figure" = writes ]; then
        families=('PATCH /api/v1/issues/{key}' 'POST /api/v1/issues')
      else
        families=('GET /api/v1/agents/{session_id}/answers')
      fi
      printf 'figure %s measured again: the head passes a family where its lowest p95 and p99 are no higher than the base'\''s highest\n' "$figure"
      failed=()
      for family in "${families[@]}"; do
        if [ "${FAKE_RAW:-fail}" = pass ]; then
          printf '  %s: base p95 [700 700 700] p99 [2100 2100 2100]; head p95 [501 501 501] p99 [2001 2001 2001]; pass\n' "$family"
        elif [ "${FAKE_RAW:-fail}" = within-pass ]; then
          printf '  %s: base p95 [40 40 40] p99 [50 50 50]; head p95 [20 20 20] p99 [30 30 30]; pass\n' "$family"
        elif [ "${FAKE_RAW:-fail}" = breach-fail ]; then
          printf '  %s: base p95 [100 100 100] p99 [200 200 200]; head p95 [501 501 501] p99 [600 600 600]; FAIL\n' "$family"
          failed+=("$family")
        else
          printf '  %s: base p95 [13 12 12] p99 [183 22 26]; head p95 [20 20 21] p99 [43 35 256]; FAIL\n' "$family"
          failed+=("$family")
        fi
      done
      if [ "${#failed[@]}" = 0 ]; then printf 'PASS\n'; else
        printf 'FAIL: %s' "${failed[0]}"
        for family in "${failed[@]:1}"; do printf ', %s' "$family"; done
        printf '\n'
      fi
      if [ "${FAKE_AGGREGATE_KILL:-}" = after ]; then kill -KILL "$PPID"; exit 1; fi
      [ "${#failed[@]}" = 0 ]
      exit $?
    fi
    if [ "$1" = -judge-latency ]; then
      exec "$LOADTEST_ROOT/bin/loadgen" recipients-parity "$@"
    fi
    outf=""
    while [ $# -gt 0 ]; do
      if [ "$1" = -out ]; then outf=$2; fi
      shift
    done
    printf '%s\n' "$outf" >>"$LOADTEST_ROOT/compare-calls"
    [[ -n $outf && $outf != /parity.json ]] || exit 2
    printf '%s\n' "$FAKE_PARITY_JSON" >"$outf"
    if [ "${FAKE_COMPARE_KILL:-}" = after ]; then kill -KILL "$PPID"; exit 1; fi
    printf 'PASS\n'
    exit 0 ;;
esac
exit 2
`), 0o755)
	r.write(filepath.Join(r.harness, "loadgen"), []byte(`#!/usr/bin/env bash
if [ "$1" = recipients-parity ]; then shift; fi
exec "$PARITY_LATENCY_TEST_EXECUTABLE" -test.run '^TestRecipientsParityLatencyScriptCommand$' -- "$@"
`), 0o755)
	r.write(filepath.Join(r.root, "bin", "loadgen"), []byte(`#!/usr/bin/env bash
if [ "$1" = recipients-parity ]; then shift; fi
exec "$PARITY_LATENCY_TEST_EXECUTABLE" -test.run '^TestRecipientsParityLatencyScriptCommand$' -- "$@"
`), 0o755)
	r.write(filepath.Join(r.harness, "run-step.sh"), []byte(`#!/usr/bin/env bash
dir=$LOADTEST_ROOT/runs/$1
mkdir -p "$dir"
printf '{"replay":{"outbox_wait":{"ended":"quiet"}}}\n' >"$dir/meta.json"
printf '{"replay":{"saturated":false}}\n' >"$dir/summary.json"
printf '%s\n' "$1" >>"$LOADTEST_ROOT/replay-calls"
printf '%s\n' "$*" >>"$LOADTEST_ROOT/manifest-args"
if [[ $1 == parity-lat-* ]]; then printf '0\n' >"$dir/run-exit-status"; fi
`), 0o755)
	r.write(filepath.Join(r.harness, "psql"), []byte(`#!/usr/bin/env bash
if [ "${1:-}" = --version ]; then echo "psql (PostgreSQL) 18.1"; exit 0; fi
sql=""
fixture=${BASH_SOURCE[0]%/*}
while [ $# -gt 0 ]; do
  case $1 in
    -c) sql=$2; shift 2 ;;
    -f) sql="migration $2"; shift 2 ;;
    *) shift ;;
  esac
done
printf '%s\n' "$sql" >>"$fixture/sql-calls"
case $sql in
  "select count(*) from pg_database"*) echo 0 ;;
  "select to_regprocedure"*)
    if [ -f "$fixture/probe-reply" ]; then cat "$fixture/probe-reply"; else echo f; fi
    if [ -f "$fixture/probe-status" ]; then exit "$(cat "$fixture/probe-status")"; fi ;;
  "select count(*) from public.artifact_versions"*) cat "$fixture/authors-count" ;;
esac
`), 0o755)
	r.write(filepath.Join(r.harness, "polls-limits.sh"), []byte(`#!/usr/bin/env bash
side=head
if [ "${4:-}" = --step ]; then side=$5; fi
mkdir -p "$3/$side-polls"
printf '{"window_start":"2026-12-20T10:00:00Z","window_end":"2026-12-20T10:00:02Z"}\n' >"$3/$side-polls/meta.json"
printf '{"requests":{"routes":{"host GET /api/v1/agents/{a}/answers":{"scheduled":1,"count":1,"status":{"200":1}}}}}\n' >"$3/$side-polls/summary.json"
printf 'time=2026-12-20T10:00:01.000Z level=INFO msg="dispatch: request" method=GET route=/api/v1/agents/{session_id}/answers status=200 elapsed_ms=20 db_ms=1\n' >"$3/$side-polls/dispatch.log"
printf 'GET /api/v1/agents/{session_id}/answers\n' >"$3/routes-polls-judged.txt"
if [ "${4:-}" = --step ]; then
  printf '%s\n' "$side" >>"$LOADTEST_ROOT/polls-calls"
  if [ "${FAKE_SIXTH_POLLS_KILL:-}" = before-verdict ] && [ "$(wc -l <"$LOADTEST_ROOT/polls-calls")" = 6 ]; then
    kill -KILL "$PPID"
    exit 1
  fi
  printf '%s-polls: pass (%s/%s-polls-latency.txt)\n' "$side" "$3" "$side" >"$3/verdicts.txt"
  if [ "${FAKE_SIXTH_POLLS_KILL:-}" = auxiliary ] && [ "$(wc -l <"$LOADTEST_ROOT/polls-calls")" = 6 ]; then
    printf 'head-writes started\n' >"$LOADTEST_ROOT/auxiliary-writes"
    kill -KILL "$PPID"
    exit 1
  fi
  exit 0
fi
printf '%s\n' "$3" >>"$LOADTEST_ROOT/evidence-polls-calls"
if [ -n "${FAKE_ANSWERS_TABLE:-}" ]; then
  printf '%s' "$FAKE_ANSWERS_TABLE" >"$3/head-polls-latency.txt"
  exit 0
fi
if [ "${FAKE_EVIDENCE_POLLS:-}" = kill-before ]; then
  rm -rf -- "$3/head-polls"
  kill -KILL "$PPID"
  exit 1
fi
if [ "${FAKE_EVIDENCE_POLLS:-}" = kill-before-render ]; then
  printf 'head-cache-stats: no reading (%s/head-cache-stats.txt)\n' "$3" >>"$3/verdicts.txt"
  kill -KILL "$PPID"
  exit 1
fi
if [[ ${FAKE_EVIDENCE_POLLS:-} == kill-failed-step || ${FAKE_EVIDENCE_POLLS:-} == kill-empty-verdict || ${FAKE_EVIDENCE_POLLS:-} == kill-no-marker ]]; then
  if [ "$FAKE_EVIDENCE_POLLS" = kill-empty-verdict ]; then : >"$3/verdicts.txt"; fi
  if [ "$FAKE_EVIDENCE_POLLS" = kill-no-marker ]; then printf 'head-polls: pass\n' >"$3/verdicts.txt"; fi
  kill -KILL "$PPID"
  exit 1
fi
if [ "${FAKE_EVIDENCE_POLLS:-}" = kill-set-aside ]; then
  printf '{"set_aside":{"why":"the generator broke its schedule"}}\n' >"$3/head-polls/summary.json"
  kill -KILL "$PPID"
  exit 1
fi
if [ "${FAKE_EVIDENCE_POLLS:-}" = kill-empty ]; then
  : >"$3/head-polls-latency.txt"
  kill -KILL "$PPID"
  exit 1
fi
if [ "${FAKE_EVIDENCE_POLLS:-}" = pass ]; then
  printf '| GET /api/v1/agents/{session_id}/answers | 100 | 1 | 20 | 43 | 100 | 0 | 0 | 0 | 1.0 | 100 | 0 | 100 | 100 | 100 | 0 | pass |\n' >"$3/head-polls-latency.txt"
  exit 0
fi
if [ "${FAKE_EVIDENCE_POLLS:-}" = over ] || [ "${FAKE_EVIDENCE_POLLS:-}" = kill-after ]; then
  printf '| GET /api/v1/agents/{session_id}/answers | 100 | 1 | 301 | 1,100 | 1,200 | 1 | 0 | 0 | 1.0 | 100 | 0 | 100 | 100 | 100 | 0 | FAIL: p95 301 ms > 300 ms; p99 1100 ms > 1,000 ms |\n' >"$3/head-polls-latency.txt"
  if [ "${FAKE_EVIDENCE_POLLS:-}" = kill-after ]; then kill -KILL "$PPID"; fi
fi
[ -e "$3/head-polls-latency.txt" ] || rm -rf -- "$3/head-polls"
exit 1
`), 0o755)
	r.write(filepath.Join(r.harness, "mv"), []byte(`#!/usr/bin/env bash
last=${!#}
if [ "${FAKE_REPORT_PUBLISH_KILL:-}" = 1 ] && [[ $last == */raw-report.txt ]]; then kill -KILL "$PPID"; exit 1; fi
if [ "${FAKE_COMPLETION_PUBLISH_KILL:-}" = 1 ] && [[ $last == */completed-inputs.txt ]] &&
  [ "$(wc -l <"$LOADTEST_ROOT/replay-calls")" = 6 ]; then
  source=${@: -2:1}
  line=$(tail -n 1 -- "$source")
  if [[ $line == *$'\tcomplete' ]]; then kill -KILL "$PPID"; exit 1; fi
fi
PATH=${PATH#*:} exec mv "$@"
`), 0o755)
	if err := os.MkdirAll(filepath.Join(r.root, "runs"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.write(filepath.Join(r.root, "stack.json"), []byte(`{"ports":{"postgres":1}}`+"\n"), 0o644)
	return r
}

func (r *parityLatencyScriptRig) write(path string, b []byte, mode os.FileMode) {
	r.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, b, mode); err != nil {
		r.t.Fatal(err)
	}
}

func (r *parityLatencyScriptRig) identity(rate, figure, window string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%040d\x00%040d\x00%s\x00%s\x00%s\x00", 1, 2, rate, figure, window)))
	return filepath.Join(r.root, "parity", "latency", fmt.Sprintf("%x", sum))
}

func (r *parityLatencyScriptRig) seedOriginal(rate, figure, window, content string) {
	r.t.Helper()
	acq := r.acquisition(rate, figure, window, "original")
	file := "parity.json"
	if figure == "answers" {
		file = "head-polls-latency.txt"
	}
	r.write(filepath.Join(acq, file), []byte(content), 0o644)
}

func (r *parityLatencyScriptRig) run(env []string, args ...string) (string, error) {
	r.t.Helper()
	return r.runScript(env, "recipients-parity.sh", args...)
}

func (r *parityLatencyScriptRig) runScript(env []string, script string, args ...string) (string, error) {
	r.t.Helper()
	cmd := exec.Command("bash", append([]string{filepath.Join(r.harness, script)}, args...)...)
	childEnv := slices.DeleteFunc(cmd.Environ(), func(entry string) bool {
		switch name, _, _ := strings.Cut(entry, "="); name {
		case "TEST_TOTAL_SHARDS", "TEST_SHARD_INDEX", "TEST_SHARD_STATUS_FILE":
			return true
		}
		return false
	})
	cmd.Env = append(childEnv, "PATH="+r.harness+string(os.PathListSeparator)+os.Getenv("PATH"),
		"LOADTEST_ROOT="+r.root, "LOADTEST_SRC="+r.harness, "LOADTEST_PG_BINDIR="+r.harness, "LOADTEST_LOCK_TOKEN=", "LOADTEST_POLLS_DURATION=",
		"PARITY_LATENCY_TEST_CHILD=1", "PARITY_LATENCY_TEST_EXECUTABLE="+r.executable)
	cmd.Env = append(cmd.Env, env...)
	b, err := cmd.CombinedOutput()
	return string(b), err
}

func (r *parityLatencyScriptRig) latency(env []string, rate, figure, window string) (string, error) {
	args := []string{"--base", "base", "--rate", rate, "--latency", figure, "--deadline", "9999999999"}
	if window != "" {
		args = append(args, "--to", window)
	}
	return r.run(env, args...)
}

func (r *parityLatencyScriptRig) evidence(env []string, rate string, extra ...string) (string, error) {
	args := []string{"--base", "base", "--rate", rate, "--from-dir", r.t.TempDir()}
	return r.run(env, append(args, extra...)...)
}

func (r *parityLatencyScriptRig) calls(name string) []byte {
	r.t.Helper()
	b, err := os.ReadFile(filepath.Join(r.root, name))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return b
}

func TestRecipientsParityLatencyScriptSelectionAndInvocation(t *testing.T) {
	r := newParityLatencyScriptRig(t)
	if output, err := r.latency(nil, "1", "answers", ""); err != nil {
		t.Fatalf("unjudged answers: %v\n%s", err, output)
	}
	calls := r.calls("polls-calls")
	if string(calls) != "base\nhead\nbase\nhead\nbase\nhead\n" {
		t.Fatalf("measurement order = %q", calls)
	}
	state := parityLatencyTestRead(t, filepath.Join(r.identity("1", "answers", ""), "state.json"))
	if state["verdict"] != "pass" {
		t.Fatalf("below-limit answers did not pass: %v", state)
	}
	if output, err := r.latency(nil, "1", "answers", ""); err != nil {
		t.Fatalf("reused answers: %v\n%s", err, output)
	}
	if !bytes.Equal(calls, r.calls("polls-calls")) {
		t.Fatal("completed pass repeated measurements")
	}
}

func TestRecipientsParityLatencyScriptNewOriginalUpdatesPublicJudgment(t *testing.T) {
	for _, discovery := range []string{"acquisition", "evidence"} {
		t.Run(discovery, func(t *testing.T) {
			r := newParityLatencyScriptRig(t)
			if output, err := r.latency(nil, "1", "answers", ""); err != nil {
				t.Fatalf("initial absolute pass: %v\n%s", err, output)
			}
			before := slices.Clone(r.calls("polls-calls"))
			id := r.identity("1", "answers", "")
			r.seedOriginal("1", "answers", "", "| GET /api/v1/agents/{session_id}/answers | 100 | 1 | 301 | 600 | 700 | 0 | 0 | 0 | 1.0 | 100 | 0 | 100 | 100 | 100 | 0 | FAIL: p95 301 ms > 300 ms |\n")
			statePath := filepath.Join(id, "state.json")
			stateBefore, err := os.ReadFile(statePath)
			if err != nil {
				t.Fatal(err)
			}
			publicPath := filepath.Join(r.root, "parity", "results", "latency-judgment-answers.json")
			publicBefore, err := os.ReadFile(publicPath)
			if err != nil {
				t.Fatal(err)
			}
			newOriginal := filepath.Join(id, "acquisition-2")
			path, directory := newOriginal, id
			if discovery == "evidence" {
				path, directory = filepath.Join(newOriginal, "head-polls-latency.txt"), newOriginal
			}
			env := r.failDiscovery(path, directory)
			if output, err := r.latency(env, "1", "answers", ""); err == nil {
				t.Fatalf("failed discovery omitted a new original and retained an earlier pass\n%s", output)
			}
			if after, err := os.ReadFile(statePath); err != nil || !bytes.Equal(stateBefore, after) {
				t.Fatalf("failed discovery replaced saved judgment: %v", err)
			}
			if after, err := os.ReadFile(publicPath); err != nil || !bytes.Equal(publicBefore, after) {
				t.Fatalf("failed discovery replaced public judgment: %v", err)
			}
			if !bytes.Equal(before, r.calls("polls-calls")) {
				t.Fatal("failed discovery ran another measurement")
			}
			if output, err := r.latency(nil, "1", "answers", ""); err == nil {
				t.Fatalf("new measured breach was erased by earlier derived pass\n%s", output)
			}
			if !bytes.Equal(before, r.calls("polls-calls")) {
				t.Fatal("reconstructing from a newer original repeated completed measurements")
			}
			state, err := os.ReadFile(filepath.Join(id, "state.json"))
			if err != nil {
				t.Fatal(err)
			}
			public, err := os.ReadFile(filepath.Join(r.root, "parity", "results", "latency-judgment-answers.json"))
			if err != nil || !bytes.Equal(state, public) {
				t.Fatalf("public judgment differs from reconstruction: %v", err)
			}
			got := parityLatencyTestRead(t, filepath.Join(id, "state.json"))
			f := parityLatencyTestFamily(t, got, "GET /api/v1/agents/{session_id}/answers")
			if got["verdict"] != "OVER" || f["trigger"] == nil || f["samples"] != nil {
				t.Fatalf("reconstruction did not require fresh comparison for newer breach: %v", got)
			}
		})
	}
}

func TestRecipientsParityLatencyScriptIdentitySwitches(t *testing.T) {
	for _, kind := range []string{"rate", "window"} {
		t.Run(kind, func(t *testing.T) {
			r := newParityLatencyScriptRig(t)
			rateA, rateB, figure, windowA, windowB := "1", "0.5", "answers", "", ""
			if kind == "window" {
				rateB, figure, windowA, windowB = "1", "writes", "5m", "10m"
			}
			idA := r.identity(rateA, figure, windowA)
			if figure == "writes" {
				r.seedOriginal(rateA, figure, windowA, `{"latency":[{"family":"POST /api/v1/issues","base":null,"head":{"count":10,"p95_ms":501,"p99_ms":600},"verdict":"OVER"}]}`)
			} else {
				r.seedOriginal(rateA, figure, windowA, "| GET /api/v1/agents/{session_id}/answers | 100 | 1 | 301 | 600 | 700 | 0 | 0 | 0 | 1.0 | 100 | 0 | 100 | 100 | 100 | 0 | FAIL: p95 301 ms > 300 ms |\n")
			}
			if output, err := r.latency(nil, rateA, figure, windowA); err == nil {
				t.Fatalf("identity A breach passed\n%s", output)
			}
			if output, err := r.latency([]string{"FAKE_RAW=pass"}, rateB, figure, windowB); err != nil {
				t.Fatalf("identity B: %v\n%s", err, output)
			}
			before := append(slices.Clone(r.calls("polls-calls")), r.calls("replay-calls")...)
			if output, err := r.latency([]string{"FAKE_RAW=pass"}, rateA, figure, windowA); err == nil {
				t.Fatalf("identity B replaced identity A failure\n%s", output)
			}
			after := append(slices.Clone(r.calls("polls-calls")), r.calls("replay-calls")...)
			if !bytes.Equal(before, after) {
				t.Fatal("returning to completed failure repeated measurements")
			}
			pub := parityLatencyTestRead(t, filepath.Join(r.root, "parity", "results", "latency-judgment-"+figure+".json"))
			if pub["verdict"] != "fail" || pub["rate"] != rateA || pub["window"] != windowA {
				t.Fatalf("public judgment is another identity: %v", pub)
			}
			a, err := os.ReadFile(filepath.Join(idA, "raw-report.txt"))
			if err != nil {
				t.Fatal(err)
			}
			public, err := os.ReadFile(filepath.Join(r.root, "parity", "results", "latency-"+figure+".txt"))
			if err != nil || !bytes.Equal(a, public) {
				t.Fatalf("public raw text did not return to identity A: %v", err)
			}
		})
	}
}

func TestRecipientsParityLatencyScriptRecoversAllOriginals(t *testing.T) {
	r := newParityLatencyScriptRig(t)
	id := r.identity("1", "writes", "")
	r.seedOriginal("1", "writes", "", `{"latency":[{"family":"POST /api/v1/issues","base":null,"head":{"count":10,"p95_ms":501,"p99_ms":600},"verdict":"OVER"}]}`)
	below := `{"latency":[{"family":"POST /api/v1/issues","base":null,"head":{"count":10,"p95_ms":20,"p99_ms":30},"verdict":"within"}]}`
	if output, err := r.evidence([]string{"FAKE_PARITY_JSON=" + below, "FAKE_EVIDENCE_POLLS=pass"}, "1"); err != nil {
		t.Fatalf("new evidence: %v\n%s", err, output)
	}
	state := parityLatencyTestRead(t, filepath.Join(id, "state.json"))
	if state["verdict"] == "pass" || parityLatencyTestFamily(t, state, "POST /api/v1/issues")["trigger"] == nil {
		t.Fatalf("newest original erased unpublished older breach: %v", state)
	}
	figures := r.calls("parity/results/latency-figures.txt")
	if !strings.Contains(string(figures), "writes\n") {
		t.Fatalf("evidence-mode selection omitted original breach: %q", figures)
	}
}

func TestRecipientsParityScriptReplaysOneSeedUnderARoot(t *testing.T) {
	r := newParityLatencyScriptRig(t)
	manifest := filepath.Join(t.TempDir(), "finished.json")
	r.write(manifest, []byte(`{"seed":{"dump_sha256":"finished-seed"}}`), 0o644)
	env := []string{"FAKE_PARITY_JSON=" + `{"latency":[{"family":"POST /api/v1/issues","base":null,"head":{"count":10,"p95_ms":20,"p99_ms":30},"verdict":"within"}]}`, "FAKE_EVIDENCE_POLLS=pass"}
	if output, err := r.evidence(env, "1", "--manifest", manifest); err != nil {
		t.Fatalf("a run on the given manifest: %v\n%s", err, output)
	}
	calls := strings.Split(strings.TrimSpace(string(r.calls("manifest-args"))), "\n")
	if len(calls) != 4 {
		t.Fatalf("the seed was fetched and replayed by %q, want a replay-get and a step for each build", calls)
	}
	for _, call := range calls {
		if !strings.Contains(call, "--manifest "+manifest) {
			t.Errorf("%q does not name the given manifest", call)
		}
	}

	output, err := r.evidence(env, "1")
	if err == nil || !strings.Contains(output, "finished-seed") || !strings.Contains(output, "default-seed") {
		t.Fatalf("a run on another seed under the same root: err=%v, want a refusal that names both seeds\n%s", err, output)
	}
	if after := string(r.calls("manifest-args")); strings.Count(after, "\n") != 4 {
		t.Fatalf("the refused run fetched or replayed a seed:\n%s", after)
	}
}

func TestRecipientsParityLatencyScriptCompletedInitialProducerRecovery(t *testing.T) {
	r := newParityLatencyScriptRig(t)
	breach := `{"latency":[{"family":"POST /api/v1/issues","base":null,"head":{"count":10,"p95_ms":501,"p99_ms":600},"verdict":"OVER"}]}`
	if _, err := r.evidence([]string{"FAKE_PARITY_JSON=" + breach, "FAKE_COMPARE_KILL=after"}, "1"); err == nil {
		t.Fatal("expected interruption after initial producer output")
	}
	before := slices.Clone(r.calls("replay-calls"))
	if output, err := r.latency(nil, "1", "writes", ""); err == nil {
		t.Fatalf("completed original producer breach was orphaned\n%s", output)
	}
	state := parityLatencyTestRead(t, filepath.Join(r.identity("1", "writes", ""), "state.json"))
	if state["verdict"] != "fail" || parityLatencyTestFamily(t, state, "POST /api/v1/issues")["trigger"] == nil {
		t.Fatalf("completed original producer output was not recovered: %v", state)
	}
	if len(r.calls("replay-calls")) <= len(before) {
		t.Fatal("missing six-run evidence was not acquired")
	}
}

func TestRecipientsParityLatencyScriptOriginalPollsAreIdentityOwned(t *testing.T) {
	r := newParityLatencyScriptRig(t)
	custom := t.TempDir()
	within := `{"latency":[{"family":"POST /api/v1/issues","base":null,"head":{"count":10,"p95_ms":20,"p99_ms":30},"verdict":"within"}]}`
	if _, err := r.evidence([]string{"FAKE_PARITY_JSON=" + within, "FAKE_EVIDENCE_POLLS=kill-before"}, "1", "--out", custom); err == nil {
		t.Fatal("expected interruption before rate-1 original head polls")
	}
	if err := os.RemoveAll(custom); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(custom, 0o755); err != nil {
		t.Fatal(err)
	}
	if output, err := r.evidence([]string{"FAKE_PARITY_JSON=" + within, "FAKE_EVIDENCE_POLLS=pass"}, "0.5", "--out", custom); err != nil {
		t.Fatalf("replacement output rate 0.5: %v\n%s", err, output)
	}
	before := slices.Clone(r.calls("polls-calls"))
	if output, err := r.latency(nil, "1", "answers", ""); err != nil {
		t.Fatalf("obtaining missing rate-1 answers: %v\n%s", err, output)
	}
	if bytes.Equal(before, r.calls("polls-calls")) {
		t.Fatal("rate-1 imported another rate's reused output table and skipped measurements")
	}
}

func TestRecipientsParityLatencyScriptPollsInterruption(t *testing.T) {
	for _, stop := range []string{"kill-before", "kill-after"} {
		t.Run(stop, func(t *testing.T) {
			r := newParityLatencyScriptRig(t)
			mixed := `{"latency":[{"family":"POST /api/v1/issues","base":null,"head":{"count":10,"p95_ms":501,"p99_ms":600},"verdict":"OVER"},{"family":"PATCH /api/v1/issues/{key}","base":null,"head":{"count":10,"p95_ms":50,"p99_ms":60},"verdict":"within"}]}`
			if _, err := r.evidence([]string{"FAKE_PARITY_JSON=" + mixed, "FAKE_EVIDENCE_POLLS=" + stop}, "1"); err == nil {
				t.Fatal("expected interruption during polls")
			}
			figure := "writes"
			if stop == "kill-after" {
				figure = "answers"
			}
			if output, err := r.latency(nil, "1", figure, ""); err == nil {
				t.Fatalf("completed initial breach was lost\n%s", output)
			}
			state := parityLatencyTestRead(t, filepath.Join(r.identity("1", figure, ""), "state.json"))
			if state["verdict"] != "fail" {
				t.Fatalf("completed original did not retain its obligation: %v", state)
			}
		})
	}
}

func TestRecipientsParityLatencyScriptEvidenceSelection(t *testing.T) {
	for _, pass := range []bool{false, true} {
		t.Run(fmt.Sprint(pass), func(t *testing.T) {
			r := newParityLatencyScriptRig(t)
			original := `{"latency":[{"family":"POST /api/v1/issues","base":null,"head":{"count":10,"p95_ms":501,"p99_ms":600},"verdict":"OVER"}]}`
			env := []string{"FAKE_PARITY_JSON=" + original}
			if pass {
				original = `{"latency":[{"family":"POST /api/v1/issues","base":null,"head":{"count":10,"p95_ms":20,"p99_ms":30},"verdict":"within"}]}`
				env = []string{"FAKE_PARITY_JSON=" + original, "FAKE_EVIDENCE_POLLS=pass"}
			}
			if output, err := r.evidence(env, "1"); err != nil {
				t.Fatalf("evidence selection: %v\n%s", err, output)
			}
			want := "writes\nanswers\n"
			if pass {
				want = ""
			}
			if got := string(r.calls("parity/results/latency-figures.txt")); got != want {
				t.Fatalf("selection = %q, want %q", got, want)
			}
			state := parityLatencyTestRead(t, filepath.Join(r.identity("1", "writes", ""), "state.json"))
			for _, path := range state["original_evidence"].([]any) {
				if _, err := os.Stat(path.(string)); err != nil {
					t.Fatalf("original provenance not durable: %v", err)
				}
			}
			if pass {
				before := slices.Clone(r.calls("replay-calls"))
				if output, err := r.latency(nil, "1", "writes,answers", ""); err != nil {
					t.Fatalf("absolute-pass evidence: %v\n%s", err, output)
				}
				if !bytes.Equal(before, r.calls("replay-calls")) || len(r.calls("polls-calls")) != 0 {
					t.Fatal("absolute-pass evidence was measured again")
				}
			}
		})
	}
}

func TestRecipientsParityLatencyScriptResolvesInvalidOriginal(t *testing.T) {
	for _, figure := range []string{"writes", "answers"} {
		t.Run(figure, func(t *testing.T) {
			r := newParityLatencyScriptRig(t)
			id := r.identity("1", figure, "")
			within := `{"latency":[{"family":"POST /b","base":null,"head":{"count":10,"p95_ms":20,"p99_ms":30},"verdict":"within"}]}`
			a, b := "POST /a", "POST /b"
			if figure == "writes" {
				r.seedOriginal("1", "writes", "", `{"latency":[{"family":"POST /a","base":null,"head":{"count":10,"p95_ms":501,"p99_ms":600},"verdict":"OVER"},{"family":"POST /b","base":null,"head":{"count":10,"p95_ms":null,"p99_ms":20},"verdict":"within"}]}`)
			} else {
				a, b = "GET /api/v1/agents/{session_id}/answers", "GET /api/v2/agents/{session_id}/answers"
				r.seedOriginal("1", "answers", "", "| "+a+" | 100 | 1 | 301 | 600 | 700 | 0 | 0 | 0 | 1.0 | 100 | 0 | 100 | 100 | 100 | 0 | FAIL: p95 301 ms > 300 ms |\n| "+b+" | 100 | 1 | 20 | 30 | 40 | 0 | 0 | 0 | 1.0 | 100 | 0 | 101 | 100 | 100 | 0 | FAIL: 1 sent request has no request line |\n")
				r.seedOriginal("1", "answers", "", "| "+b+" | 100 | 1 | 20 | 30 | 40 | 0 | 0 | 0 | 1.0 | 100 | 0 | 100 | 100 | 100 | 0 | pass |\n")
			}
			for range 2 {
				if output, err := r.evidence([]string{"FAKE_PARITY_JSON=" + within}, "1"); err != nil {
					t.Fatalf("valid replacement could not resolve retained invalid original: %v\n%s", err, output)
				}
				state := parityLatencyTestRead(t, filepath.Join(id, "state.json"))
				if parityLatencyTestFamily(t, state, a)["trigger"] == nil || parityLatencyTestFamily(t, state, b)["verdict"] != "pass" {
					t.Fatalf("ordered recovery did not retain A and resolve B: %v", state)
				}
			}
		})
	}
}

func TestRecipientsParityLatencyScriptRejectsInvalidSnapshot(t *testing.T) {
	for _, corruption := range []string{"malformed", "foreign identity"} {
		t.Run(corruption, func(t *testing.T) {
			r := newParityLatencyScriptRig(t)
			if output, err := r.latency(nil, "1", "answers", ""); err != nil {
				t.Fatalf("initial snapshot: %v\n%s", err, output)
			}
			path := filepath.Join(r.identity("1", "answers", ""), "state.json")
			bad := []byte("{malformed\n")
			if corruption == "foreign identity" {
				state := parityLatencyTestRead(t, path)
				state["rate"] = "0.5"
				var err error
				bad, err = json.Marshal(state)
				if err != nil {
					t.Fatal(err)
				}
			}
			r.write(path, bad, 0o644)
			before := slices.Clone(r.calls("polls-calls"))
			if output, err := r.latency(nil, "1", "answers", ""); err == nil {
				t.Fatalf("invalid existing derived snapshot was silently overwritten\n%s", output)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(after, bad) {
				t.Fatalf("invalid snapshot was replaced: %q, %v", after, err)
			}
			if !bytes.Equal(before, r.calls("polls-calls")) {
				t.Fatal("snapshot validation repeated measurements")
			}
		})
	}
}

func TestRecipientsParityLatencyScriptLateInvalidOriginalStaysUnresolved(t *testing.T) {
	r := newParityLatencyScriptRig(t)
	if output, err := r.latency(nil, "1", "answers", ""); err != nil {
		t.Fatalf("completed original comparative pass: %v\n%s", err, output)
	}
	before := slices.Clone(r.calls("polls-calls"))
	within := `{"latency":[{"family":"POST /api/v1/issues","base":null,"head":{"count":10,"p95_ms":20,"p99_ms":30},"verdict":"within"}]}`
	invalid := "| GET /api/v1/agents/{session_id}/answers | 100 | 1 | 20 | 30 | 40 | 0 | 0 | 0 | 1.0 | 100 | 0 | 101 | 100 | 100 | 0 | FAIL: 1 sent request has no request line |\n"
	r.write(filepath.Join(r.harness, "late-invalid-table.txt"), []byte(invalid), 0o644)
	polls := []byte(`#!/usr/bin/env bash
mkdir -p "$3"
cp -- "$LOADTEST_SRC/late-invalid-table.txt" "$3/head-polls-latency.txt"
exit 1
`)
	r.write(filepath.Join(r.harness, "polls-limits.sh"), polls, 0o755)
	if output, err := r.evidence([]string{"FAKE_PARITY_JSON=" + within}, "1"); err != nil {
		t.Fatalf("retaining late invalid original: %v\n%s", err, output)
	}
	id := r.identity("1", "answers", "")
	state := parityLatencyTestRead(t, filepath.Join(id, "state.json"))
	family := parityLatencyTestFamily(t, state, "GET /api/v1/agents/{session_id}/answers")
	if state["verdict"] == "pass" || family["unresolved"] == "" {
		t.Fatalf("older completed raw comparison resolved a later invalid original: %v", state)
	}
	if output, err := r.latency(nil, "1", "answers", ""); err == nil {
		t.Fatalf("later invalid original disappeared on recovery\n%s", output)
	}
	if !bytes.Equal(before, r.calls("polls-calls")) {
		t.Fatal("late invalid original caused completed six-run acquisition to repeat")
	}
	public := parityLatencyTestRead(t, filepath.Join(r.root, "parity", "results", "latency-judgment-answers.json"))
	if public["verdict"] == "pass" {
		t.Fatalf("public judgment ignored late invalid original: %v", public)
	}
}

func TestRecipientsParityLatencyScriptLateOriginalBreachAfterComparison(t *testing.T) {
	r := newParityLatencyScriptRig(t)
	if output, err := r.latency([]string{"FAKE_RAW=within-pass"}, "1", "answers", ""); err != nil {
		t.Fatalf("initial below-limit comparative pass: %v\n%s", err, output)
	}
	before := slices.Clone(r.calls("polls-calls"))
	within := `{"latency":[{"family":"POST /api/v1/issues","base":null,"head":{"count":10,"p95_ms":20,"p99_ms":30},"verdict":"within"}]}`
	if output, err := r.evidence([]string{"FAKE_PARITY_JSON=" + within, "FAKE_EVIDENCE_POLLS=over"}, "1"); err != nil {
		t.Fatalf("recording late original breach: %v\n%s", err, output)
	}
	id := r.identity("1", "answers", "")
	state := parityLatencyTestRead(t, filepath.Join(id, "state.json"))
	family := parityLatencyTestFamily(t, state, "GET /api/v1/agents/{session_id}/answers")
	if state["verdict"] != "OVER" || family["trigger"] == nil || family["samples"] != nil {
		t.Fatalf("older raw comparative pass satisfied later breach: %v", state)
	}
	if figures := string(r.calls("parity/results/latency-figures.txt")); !strings.Contains(figures, "answers\n") {
		t.Fatalf("evidence selection omitted late breached answers: %q", figures)
	}
	if output, err := r.latency(nil, "1", "answers", ""); err == nil {
		t.Fatalf("late original breach passed from older raw pass\n%s", output)
	}
	if !bytes.Equal(before, r.calls("polls-calls")) {
		t.Fatal("late original breach repeated completed load measurements")
	}
	public := parityLatencyTestRead(t, filepath.Join(r.root, "parity", "results", "latency-judgment-answers.json"))
	if public["verdict"] != "OVER" {
		t.Fatalf("public judgment did not publish OVER for late breach: %v", public)
	}
	later := r.acquisition("1", "answers", "", "six-run")
	r.write(filepath.Join(later, "raw-report.txt"), []byte("figure answers measured again: the head passes a family where its lowest p95 and p99 are no higher than the base's highest\n  GET /api/v1/agents/{session_id}/answers: base p95 [40 40 40] p99 [50 50 50]; head p95 [20 20 20] p99 [30 30 30]; pass\nPASS\n"), 0o644)
	if output, err := r.latency(nil, "1", "answers", ""); err != nil {
		t.Fatalf("later qualifying comparison should pass: %v\n%s", err, output)
	}
	if !bytes.Equal(before, r.calls("polls-calls")) {
		t.Fatal("later qualifying comparison repeated load measurements")
	}
	if final := parityLatencyTestRead(t, filepath.Join(id, "state.json")); final["verdict"] != "pass" || parityLatencyTestFamily(t, final, "GET /api/v1/agents/{session_id}/answers")["trigger"] == nil {
		t.Fatalf("later qualifying comparison did not pass with preserved trigger: %v", final)
	}
}

func TestRecipientsParityLatencyScriptRefusesUnavailableEarlierComparison(t *testing.T) {
	for _, corruption := range []string{"kind", "directory", "report", "trailing reference"} {
		t.Run(corruption, func(t *testing.T) {
			r := newParityLatencyScriptRig(t)
			header := "figure writes measured again: the head passes a family where its lowest p95 and p99 are no higher than the base's highest\n"
			earlier := r.acquisition("1", "writes", "", "six-run")
			r.write(filepath.Join(earlier, "raw-report.txt"), []byte(header+"  POST /a: base p95 [100 100 100] p99 [200 200 200]; head p95 [501 501 501] p99 [600 600 600]; FAIL\nFAIL: POST /a\n"), 0o644)
			later := r.acquisition("1", "writes", "", "six-run")
			r.write(filepath.Join(later, "raw-report.txt"), []byte(header+"  POST /a: base p95 [10 10 10] p99 [20 20 20]; head p95 [30 30 30] p99 [40 40 40]; FAIL\nFAIL: POST /a\n"), 0o644)
			if output, err := r.latency(nil, "1", "writes", ""); err == nil {
				t.Fatalf("earlier comparison trigger was not retained\n%s", output)
			}
			path := filepath.Join(r.identity("1", "writes", ""), "state.json")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			switch corruption {
			case "kind":
				err = os.Remove(filepath.Join(earlier, "kind"))
			case "directory":
				err = os.RemoveAll(earlier)
			case "report":
				err = os.Remove(filepath.Join(earlier, "raw-report.txt"))
			case "trailing reference":
				err = os.RemoveAll(later)
			}
			if err != nil {
				t.Fatal(err)
			}
			if output, err := r.latency(nil, "1", "writes", ""); err == nil {
				t.Fatalf("unavailable classified comparison was ignored\n%s", output)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) || len(r.calls("replay-calls")) != 0 {
				t.Fatalf("unavailable earlier comparison replaced judgment or ran load: %v", err)
			}
		})
	}
}

func TestRecipientsParityLatencyScriptPreservesOriginalOnProbeFailure(t *testing.T) {
	r := newParityLatencyScriptRig(t)
	r.write(filepath.Join(r.harness, "jq"), []byte(`#!/usr/bin/env bash
for arg in "$@"; do
  if [[ $arg == "$LOADTEST_ROOT/parity/latency/"*/acquisition-*/parity.json ]]; then exit 2; fi
done
PATH=${PATH#*:} exec jq "$@"
`), 0o755)
	original := `{"latency":[{"family":"POST /a","base":null,"head":{"count":10,"p95_ms":501,"p99_ms":600},"verdict":"OVER"}]}`
	output, err := r.evidence([]string{"FAKE_PARITY_JSON=" + original}, "1")
	calls := strings.Fields(string(r.calls("compare-calls")))
	if len(calls) != 1 {
		t.Fatalf("expected one registered original producer, got %q\n%s", calls, output)
	}
	b, readErr := os.ReadFile(calls[0])
	if readErr != nil || string(b) != original+"\n" {
		t.Fatalf("failed jq probe deleted or changed original evidence: %q, %v", b, readErr)
	}
	if err == nil {
		t.Fatalf("unexpected original probe failure did not stop classification\n%s", output)
	}
}
