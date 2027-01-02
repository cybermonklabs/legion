#!/usr/bin/env bash
# Controls for compare.sh (INFRA-6812 task hs): shows that each compared field can fail.
#
# Usage: compare-controls.sh <oracle dir in bytes> [<oracle dir or result.json in digests>]
#
# From the first oracle's answers it writes service-shaped `answered` responses (<name>.json with
# stdout, stderr, exitCode and commit) and runs compare.sh on: the same answers (EQUAL, exit 0), one
# stdout byte changed, one stderr byte changed (or a byte added where stderr is empty), one exit
# status flipped, and another commit (each DIFFERENT in that field alone, exit 1). It runs each in
# bytes mode and in digest mode (--digest, then with the answers given as --digests-of digests).
# With the second argument, it also compares the digest-only oracle against the same answers. Each
# case prints compare.sh's output and the expected and actual exit status; the script exits 1 when a
# case does not give the expected status.
set -euo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
[[ $# -ge 1 ]] || { echo 'usage: compare-controls.sh <oracle dir in bytes> [<digest oracle>]' >&2; exit 2; }
oracle=$1 digest_oracle=${2:-}
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

python3 -I - "$oracle" "$work" <<'PY'
import json, pathlib, sys
oracle, work = pathlib.Path(sys.argv[1]), pathlib.Path(sys.argv[2])
result = json.loads((oracle / "result.json").read_text())
names = [c["name"] for c in result["commands"]]
commit = result["commit"]
def answers(name, mutate=None):
    out = work / name
    out.mkdir()
    for i, n in enumerate(names):
        r = {"state": "answered", "repo": result["repo"], "ref": "", "commit": commit, "requestedCommit": commit,
             "engine": "1.6.4", "source": "build",
             "exitCode": int((oracle / f"{n}.exit").read_text().strip()),
             "stdout": (oracle / f"{n}.stdout").read_bytes().decode("utf-8"),
             "stderr": (oracle / f"{n}.stderr").read_bytes().decode("utf-8")}
        if mutate and i == 0:
            mutate(r)
        (out / f"{n}.json").write_text(json.dumps(r))
def flip(text):
    if not text:
        return "x"
    return ("Y" if text[0] != "Y" else "Z") + text[1:]
answers("same")
answers("stdout", lambda r: r.update(stdout=flip(r["stdout"])))
answers("stderr", lambda r: r.update(stderr=flip(r["stderr"])))
answers("exit", lambda r: r.update(exitCode=1 if r["exitCode"] == 0 else 0))
answers("commit", lambda r: r.update(commit="0" * 40))
print(f"first command: {names[0]}; commands: {len(names)}")
PY

failed=0
run_case() { # <label> <expected exit> compare.sh arguments...
  local label=$1 want=$2 got
  shift 2
  printf '\n=== %s (expect exit %s)\n' "$label" "$want"
  set +e
  "$here/compare.sh" "$@"
  got=$?
  set -e
  printf -- '--- exit %s: %s\n' "$got" "$([[ $got == "$want" ]] && echo as expected || echo NOT AS EXPECTED)"
  [[ $got == "$want" ]] || failed=1
}
for case in same stdout stderr exit commit; do
  want=1
  [[ $case != same ]] || want=0
  run_case "bytes: $case" "$want" "$oracle" "$work/$case"
  run_case "digest (--digest): $case" "$want" --digest "$oracle" "$work/$case"
  "$here/compare.sh" --digests-of "$work/$case" >"$work/$case.digests.json"
  run_case "digest (answers as digests only): $case" "$want" "$oracle" "$work/$case.digests.json"
  if [[ -n $digest_oracle ]]; then
    run_case "digest (oracle as digests only): $case" "$want" "$digest_oracle" "$work/$case"
  fi
done
printf '\ncontrols: %s\n' "$([[ $failed == 0 ]] && echo 'every case gave its expected exit status' || echo 'a case did NOT give its expected exit status')"
exit "$failed"
