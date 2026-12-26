#!/usr/bin/env bash
set -euo pipefail

if (($# < 2 || $# > 3)); then
  printf 'usage: %s <retained|signal-kill|composite> <new-private-proof-directory> [selected-results.json]\n' "$0" >&2
  exit 2
fi
mode="$1"
output="$2"
case "$mode:$#" in
  retained:2|signal-kill:2|composite:3) ;;
  *) printf 'use retained or signal-kill with two arguments, or composite with selected results\n' >&2; exit 2 ;;
esac
proof_dir="$(cd "$(dirname "$0")" && pwd)"
if [[ -e "$output" ]]; then
  printf 'proof directory must not already exist\n' >&2
  exit 2
fi
umask 077
mkdir -p -- "$output"
output="$(cd "$output" && pwd)"
exec 9>/legion/scratch/tmp/pod.lock
flock 9
export PYTHONDONTWRITEBYTECODE=1

capture() {
  local name="$1" code=0
  shift
  printf '%q ' "$@" >"$output/$name.command"
  printf '\n' >>"$output/$name.command"
  "$@" >"$output/$name.stdout" 2>"$output/$name.stderr" || code=$?
  printf '%s\n' "$code" >"$output/$name.exit"
}

capture parser python3 -B -c 'import ast,pathlib,sys; [ast.parse(pathlib.Path(p).read_text(), filename=p) for p in sys.argv[1:]]' \
  "$proof_dir/synthetic_parity.py" "$proof_dir/fixtures.py" "$proof_dir/fault_driver.py"
if [[ "$(<"$output/parser.exit")" != 0 ]]; then
  exit "$(<"$output/parser.exit")"
fi
capture shell bash -n "$0"
if [[ "$(<"$output/shell.exit")" != 0 ]]; then
  exit "$(<"$output/shell.exit")"
fi

if [[ "$mode" == signal-kill ]]; then
  capture selected python3 -B "$proof_dir/synthetic_parity.py" \
    --budget-seconds 35 --case signal-kill --output "$output/selected"
else
  capture retained-events python3 -B "$proof_dir/synthetic_parity.py" --retained-evaluation \
    --case attachment-events --case invalid-json-events --output "$output/retained-events"
  capture publication-control python3 -B "$proof_dir/synthetic_parity.py" --retained-evaluation --publication-control \
    --case attachment-events --case invalid-json-events --output "$output/publication-control"
  capture known-wrong python3 -B "$proof_dir/synthetic_parity.py" --retained-evaluation \
    --case tiny --known-wrong --output "$output/known-wrong"
  capture wrong-input python3 -B "$proof_dir/synthetic_parity.py" --retained-evaluation \
    --case not-a-fixture --output "$output/wrong-input"
  if [[ "$mode" == composite ]]; then
    capture composite python3 -B "$proof_dir/synthetic_parity.py" --retained-evaluation \
      --selected-results "$3" --output "$output/composite"
  fi
fi

python3 -B - "$output" "$mode" <<'PY'
import json
from pathlib import Path
import sys

root, mode = Path(sys.argv[1]), sys.argv[2]
def code(name):
    return int((root / (name + ".exit")).read_text())
def load(name):
    return json.loads((root / name / "results.json").read_bytes())

if mode == "signal-kill":
    selected = load("selected")
    runs = selected["cases"][0]["runs"] if len(selected["cases"]) == 1 else []
    ok = (code("selected") == 0 and selected["status"] == "pass" and not selected["complete_matrix"]
          and selected["selected_cases"] == ["signal-kill"] and selected["budget_seconds"] == 35
          and selected["limits"] == {"process_wait_seconds": 35, "signal_route_wait_seconds": 8, "handler_wait_seconds": 12}
          and [(run["kind"], run["destination"]) for run in runs] == [("candidate", "fresh"), ("candidate", "prior")]
          and all(run["signal_sent"] == "KILL" and run["signal_route_reached"] and not run["timed_out"] and not run["errors"] for run in runs))
    summary = {"status": "pass" if ok else "fail", "mode": mode, "complete_matrix": False,
               "selected_exit": code("selected"), "results": str(root / "selected/results.json")}
else:
    events, publication, wrong = load("retained-events"), load("publication-control"), load("known-wrong")
    before = [case["candidate_before_control"] for case in publication["cases"]]
    ok = (code("retained-events") == 0 and events["status"] == "pass" and not events["complete_matrix"]
          and code("publication-control") == 1 and publication["publication_control_detected"] and not publication["errors"]
          and len(before) == 2 and all(item["status"] == "pass" and not item["errors"] and not any(item["run_errors"]) for item in before)
          and all(not case["errors"] and len(case["runs"]) == 1
                  and {"premature-canonical-corpus", "incomplete-export-qualified"} <= set(case["runs"][0]["errors"])
                  for case in publication["cases"])
          and code("known-wrong") == 1 and wrong["known_wrong_detected"] and not wrong["errors"]
          and {error for case in wrong["cases"] for error in case["errors"]} == {"corpus-byte-mismatch-known-wrong"}
          and not any(run["errors"] for case in wrong["cases"] for run in case["runs"])
          and code("wrong-input") == 2 and not (root / "wrong-input").exists())
    summary = {"status": "pass" if ok else "fail", "mode": mode, "complete_matrix": False,
               "retained_events_exit": code("retained-events"), "publication_control_exit": code("publication-control"),
               "publication_control_detected": publication["publication_control_detected"],
               "known_wrong_exit": code("known-wrong"), "wrong_input_exit": code("wrong-input")}
    if mode == "composite":
        composite = load("composite")
        ok = (ok and code("composite") == 0 and composite["status"] == "pass"
              and composite["composite_complete"] and not composite["complete_matrix"]
              and len(composite["cases"]) == 34 and composite["original_attempt"]["status"] == "fail")
        summary.update(status="pass" if ok else "fail", composite_exit=code("composite"),
                       composite_complete=composite["composite_complete"], results=str(root / "composite/results.json"))
print(json.dumps(summary, sort_keys=True))
sys.exit(0 if ok else 1)
PY
