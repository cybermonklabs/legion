#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-fakes.sh
. "$lib/daemon-go-job-fakes.sh"
daemon_go_fakes daemon-go-job-script-runner-envoy
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-runner-fakes.sh
. "$lib/daemon-go-job-runner-fakes.sh"
root=$(cd -- "$e2e/../.." && pwd -P)
daemon_go_psql
daemon_go_origin
daemon_go_go_faults
daemon_go_runner_fixture
mkdir -p "$tools/bazel/go" "$tools/packages/envoy/scripts" "$runner_tree/packages/envoy/scripts"
cp "$lib/daemon-go-job-envoy.py" "$tools/scripts/e2e/lib/"
cp "$root/bazel/bazel_patterns.py" "$tools/bazel/"
cp "$root/bazel/go/go_name_lists.py" "$root/bazel/go/go_build_tags.py" "$tools/bazel/go/"
cp "$root/packages/envoy/scripts/database-skips.sh" "$tools/packages/envoy/scripts/"
cp "$root/packages/envoy/scripts/database-skips.sh" "$runner_tree/packages/envoy/scripts/"

runner_config '{"dir": "packages/envoy", "packages": ["."], "whole_package": true, "tests": [], "pg_stat_tests": []}' \
  >"$scratch/envoy.json"
FAKE_GO_TESTS=TestWhole runner valid "$scratch/envoy.json"
expect 'packages/envoy, Go output that parses: the runner finishes' "$runner_status" 0
[ "$runner_status" = 0 ] || cat "$scratch/valid.log" >&2
expect 'packages/envoy, Go output that parses: the verdict names the test' \
  "$(cut -f 2,3 "$scratch/valid-dest/verdict.tsv" 2>/dev/null)" $'TestWhole\tPASS'
FAKE_GO_TESTS=TestWhole MALFORMED_GO=1 runner malformed "$scratch/envoy.json"
dest=$scratch/malformed-dest
expect 'packages/envoy, Go output that does not parse: the runner has no verdict' "$runner_status" 3
expect 'packages/envoy, Go output that does not parse: no verdict is published' \
  "$(test -e "$dest/verdict.tsv" && echo published || echo none)" none
expect 'packages/envoy, Go output that does not parse: its log, with that output, is at the destination' \
  "$(grep -cx NOT_A_GO_EVENT "$dest/step-1.log" 2>/dev/null || true)" 1
expect "packages/envoy, Go output that does not parse: its error log, with Go's stderr, is at the destination" \
  "$(grep -cx GO_STDERR_MARK "$dest/step-1.stderr.log" 2>/dev/null || true)" 1
expect "packages/envoy, Go output that does not parse: the error log at the destination is all of the runner's own, which the Envoy check wrote to" \
  "$(cmp -s "$scratch/malformed-out/step-1.stderr.log" "$dest/step-1.stderr.log" && echo the-same || echo differs)" the-same
expect "packages/envoy, Go output that does not parse: the error log at the destination holds more than Go's own stderr" \
  "$(grep -cvx GO_STDERR_MARK "$dest/step-1.stderr.log" 2>/dev/null || true)" 1

for form in older unread; do
  case $form in
    older) line='example.test/mod TestWhole needs nothing the Job lacks' ;;
    unread) line='example.test/mod [chromium] a pause asks once' ;;
  esac
  printf "EXPECTED_SKIPS='%s'\n" "$line" >"$runner_tree/packages/envoy/scripts/database-skips.sh"
  FAKE_GO_TESTS=TestWhole runner "$form" "$scratch/envoy.json"
done
expect 'packages/envoy, a tested tree whose table holds bare names: its allowance is read' \
  "$(jq '.database_skip_checks[0].status' "$scratch/older-dest/run.json" 2>/dev/null)" 0
expect 'packages/envoy, a tested tree whose table holds a line in no form: the check fails' \
  "$(jq '.database_skip_checks[0].status' "$scratch/unread-dest/run.json" 2>/dev/null)" 1
expect 'packages/envoy, a tested tree whose table holds a line in no form: the error log names the line' \
  "$(grep -cF 'a reason: example.test/mod [chromium] a pause asks once' "$scratch/unread-dest/step-1.stderr.log" 2>/dev/null || true)" 1

# A row can name a subtest of a test that only another binary of the package holds, as the
# `/rollback-floor` rows of the two-build tests do. The binaries list the tests above it alone.
mkdir -p "$scratch/rows/pkg"
touch "$scratch/rows/pkg/BUILD.bazel"
rows=$(cd "$scratch/rows" && python3 - "$tools" <<'PY'
import importlib.util
import sys
from pathlib import Path
from types import SimpleNamespace

tools = Path(sys.argv[1])
sys.path[:0] = [str(tools / part) for part in ("scripts/e2e/lib", "bazel", "bazel/go")]
spec = importlib.util.spec_from_file_location("envoy", tools / "scripts/e2e/lib/daemon-go-job-envoy.py")
envoy = importlib.util.module_from_spec(spec)
spec.loader.exec_module(envoy)
target = SimpleNamespace(package="pkg", build=("//pkg:other",), race=False, tag="twobuild", args=[])
envoy.RuleGraph = SimpleNamespace(load=lambda **_: SimpleNamespace(values=lambda *_: []))
envoy.go_name_lists = SimpleNamespace(
    problems=[], go_tests=lambda graph: {"//pkg:other": target},
    built_tests=lambda builds: {build: {"TestOther"} for build in builds})
allowed = {"TestOther", "TestOther/case", "TestHere/case", "TestGone", "TestGone/case"}
print(*sorted(envoy.target_selection(Path("pkg"), {"TestHere"}, allowed, True)[1]))
PY
)
expect "packages/envoy, rows of another binary's tests and subtests: those alone are left out of the check" \
  "$rows" 'TestOther TestOther/case'

exit "$failed"
