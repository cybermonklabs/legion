#!/usr/bin/env bash
set -euo pipefail

repository=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/daemon-dispatch-skew-test.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
# shellcheck source=bazel/sh/test-lib.sh
source "$repository/bazel/sh/test-lib.sh"

export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
export GIT_AUTHOR_NAME='Skew test' GIT_AUTHOR_EMAIL=skew-test@example.invalid
export GIT_COMMITTER_NAME='Skew test' GIT_COMMITTER_EMAIL=skew-test@example.invalid
export GIT_CEILING_DIRECTORIES="$work"

repo=$work/repo
bin=$work/bin
mkdir -p "$repo/scripts/e2e" "$repo/packages/daemon/internal/daemon" "$bin"
cp "$repository/scripts/e2e/daemon-dispatch-skew.sh" "$repo/scripts/e2e/"
git init -q --template= --object-format=sha1 -b main "$repo"
groups=packages/daemon/internal/daemon/test_groups.bzl
cat >"$repo/$groups" <<'BZL'
GROUPS = [
    [
        "TestOther",
    ],
    [
        "TestAlpha",
        "TestBeta",
    ],
]
BZL
printf 'historical\n' >"$repo/packages/daemon/fixture"
git -C "$repo" add packages
git -C "$repo" -c core.hooksPath=/dev/null commit -qm historical
git -C "$repo" branch historical
git -C "$repo" rm -q "$groups"
printf 'current\n' >"$repo/packages/daemon/fixture"
git -C "$repo" add packages
git -C "$repo" -c core.hooksPath=/dev/null commit -qm current
git -C "$repo" branch current

cat >"$bin/boundary" <<'PY'
#!/usr/bin/env python3
import json
import os
from pathlib import Path
import re
import sys

name, args = Path(sys.argv[0]).name, sys.argv[1:]
case = Path(os.environ["FIXTURE_CASE"])
with (case / "calls").open("a") as log:
    log.write(name + "\n")
with (case / (name + ".args")).open("a") as log:
    log.write("\n".join(args) + "\n")
if name == "omp":
    print("fixture omp")
elif name == "psql":
    print("1039")
elif name == "docker":
    container = case / "container"
    if args[:2] == ["run", "--detach"]:
        container.write_text(args[args.index("--name") + 1])
        print("fixture-container")
    elif args[0] == "exec":
        assert args[1] == container.read_text()
    elif args[:2] == ["inspect", "-f"]:
        assert args[3] == container.read_text()
        print("192.0.2.2")
    elif args[:3] == ["rm", "--force", "--volumes"]:
        assert args[3] == container.read_text()
        container.unlink()
    else:
        sys.exit(f"unexpected Docker invocation: {args}")
elif name == "daemon-go-job.sh":
    sys.exit("unexpected Job launch")
elif name == "go":
    pattern = args[args.index("-run") + 1]
    names = [test for test in ["TestAlpha", "TestBeta", "TestAlphaExtra", "TestOther"] if re.search(pattern, test)]
    (case / "refs").write_text(Path("fixture").read_text() + (Path(os.environ["LEGION_E2E_REPO_ROOT"]) / "packages/daemon/fixture").read_text())
    count = int(next(arg.removeprefix("-count=") for arg in args if arg.startswith("-count=")))
    mode = os.environ["FIXTURE_MODE"]
    for test in names:
        for run in range(count):
            if test == "TestBeta" and (mode == "missing" or (mode == "short" and run > 0)):
                continue
            action = mode if test == "TestBeta" and mode in ("skip", "fail") else "pass"
            if action == "fail":
                print(json.dumps({"Action": "output", "Test": test, "Output": "fixture failure details\n"}))
            print(json.dumps({"Action": action, "Test": test}))
    sys.exit(1 if mode in ("fail", "go-error") else 0)
else:
    sys.exit(f"unexpected external command: {name}")
PY
chmod +x "$bin/boundary"
for name in go docker psql omp curl; do ln -s boundary "$bin/$name"; done
ln -s "$bin/boundary" "$repo/scripts/e2e/daemon-go-job.sh"

number=0
mode=pass
run() {
  number=$((number + 1))
  case_dir=$work/case-$number
  mkdir -p "$case_dir/tmp"
  : >"$case_dir/calls"
  status=0
  output=$(PATH="$bin:$PATH" TMPDIR="$case_dir/tmp" LEGION_TEST_OMP="$bin/omp" DOCKER_HOST=unix:///fixture/docker.sock \
    FIXTURE_CASE="$case_dir" FIXTURE_MODE="$mode" \
    bash "$repo/scripts/e2e/daemon-dispatch-skew.sh" --out "$case_dir/out" "$@" 2>&1) || status=$?
  check "$case_name: removes temporary worktrees and scratch files" "$(is "$(find "$case_dir/tmp" -mindepth 1 -print -quit)" '')"
  check "$case_name: keeps only its main worktree registered" "$(is "$(git -C "$repo" worktree list --porcelain | grep '^worktree ')" "worktree $(git -C "$repo" rev-parse --show-toplevel)")"
  check "$case_name: removes its container" "$(is "$(test ! -e "$case_dir/container" && echo true || echo false)" true)"
}
expect_status() {
  check "$case_name: exits $1" "$(is "$status" "$1")"
  if [ "$status" != "$1" ]; then printf '%s\n' "$output"; fi
}
row() { printf '%s\t%s\t%s\t%s\t%s\n' "$@"; }

case_name='current ref has no numeric declaration'
run --daemon-ref current --dispatch-ref historical --group 1
expect_status 2
check "$case_name: gives explicit-run guidance" "$(contains "$output" 'no numeric groups.*--run')"
check "$case_name: starts no external command" "$(is "$(cat "$case_dir/calls")" '')"

case_name='historical ref owns group membership and exact anchored selection'
run --daemon-ref historical --dispatch-ref current --group 2 --count 2
expect_status 0
check "$case_name: uses only the two exact names" "$(is "$(cat "$case_dir/out/verdict.tsv")" "$(row TestAlpha PASS 2 0 0; row TestBeta PASS 2 0 0)")"
check "$case_name: passes the anchored pattern" "$(is "$(grep -Fx '^(TestAlpha|TestBeta)$' "$case_dir/go.args")" '^(TestAlpha|TestBeta)$')"
check "$case_name: uses the two selected commits" "$(is "$(cat "$case_dir/refs")" $'historical\ncurrent')"

case_name='current explicit regex keeps unanchored Go selection'
run --daemon-ref current --dispatch-ref historical --run Alpha
expect_status 0
check "$case_name: includes both matching tests" "$(is "$(cat "$case_dir/out/verdict.tsv")" "$(row TestAlpha PASS 1 0 0; row TestAlphaExtra PASS 1 0 0)")"
check "$case_name: keeps daemon and Dispatch ownership" "$(is "$(cat "$case_dir/refs")" $'current\nhistorical')"

for mode in missing skip fail short; do
  case_name="historical group with $mode results"
  run --daemon-ref historical --dispatch-ref current --group 2 --count 2
  expect_status 1
  case $mode in
    missing) want=$(row TestBeta MISSING 0 0 0) ;;
    skip) want=$(row TestBeta SKIP 0 0 2) ;;
    fail) want=$(row TestBeta FAIL 0 2 0) ;;
    short) want=$(row TestBeta MISSING 1 0 0) ;;
  esac
  check "$case_name: reports the member's actual verdict" "$(is "$(cat "$case_dir/out/verdict.tsv")" "$(row TestAlpha PASS 2 0 0; printf '%s\n' "$want")")"
  if [ "$mode" = fail ]; then
    check "$case_name: includes failed-test output" "$(contains "$output" 'fixture failure details')"
  fi
done
mode=pass

mode=missing
case_name='local regex judges observed results without an expected-name list'
run --daemon-ref current --dispatch-ref historical --run '^Test(Alpha|Beta)$'
expect_status 0
check "$case_name: does not invent the absent member" "$(is "$(cat "$case_dir/out/verdict.tsv")" "$(row TestAlpha PASS 1 0 0)")"
mode=pass

case_name='local regex with no observed result'
run --daemon-ref current --dispatch-ref historical --run NoSuchTest
expect_status 1
check "$case_name: cannot prove a pass" "$(contains "$output" 'SUMMARY UNKNOWN')"

mode=go-error
case_name='nonzero Go exit despite passing test events'
run --daemon-ref current --dispatch-ref historical --run '^TestAlpha$'
expect_status 1
mode=pass

for selector in neither both zero negative fractional text; do
  case_name="invalid selector: $selector"
  case $selector in
    neither) args=() ;;
    both) args=(--group 1 --run Alpha) ;;
    zero) args=(--group 0) ;;
    negative) args=(--group -1) ;;
    fractional) args=(--group 1.5) ;;
    text) args=(--group other) ;;
  esac
  run --daemon-ref historical --dispatch-ref current "${args[@]}"
  expect_status 2
  check "$case_name: starts no external command" "$(is "$(cat "$case_dir/calls")" '')"
done

case_name='invalid count'
run --daemon-ref current --dispatch-ref historical --run Alpha --count 0
expect_status 2
check "$case_name: starts no external command" "$(is "$(cat "$case_dir/calls")" '')"

case_name='Job rejects a subtest regex'
run --daemon-ref current --dispatch-ref current --run TestAlpha/subtest --job
expect_status 2
check "$case_name: starts no external command" "$(is "$(cat "$case_dir/calls")" '')"

blob=$(git -C "$repo" rev-parse "historical:$groups")
rm -f -- "$repo/.git/objects/${blob:0:2}/${blob:2}"
case_name='a declared but unreadable group blob is not absent'
run --daemon-ref historical --dispatch-ref current --group 2
expect_status 3
check "$case_name: starts no external command" "$(is "$(cat "$case_dir/calls")" '')"

tree=$(git -C "$repo" rev-parse historical:packages/daemon/internal/daemon)
rm -f -- "$repo/.git/objects/${tree:0:2}/${tree:2}"
case_name='an unreadable declaration tree is not absent'
run --daemon-ref historical --dispatch-ref current --group 2
expect_status 3
check "$case_name: starts no external command" "$(is "$(cat "$case_dir/calls")" '')"

summary 'daemon-dispatch-skew.sh selector and results'
