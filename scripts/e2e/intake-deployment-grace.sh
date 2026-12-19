#!/usr/bin/env bash
# Proves the rendered Deployment termination grace periods of gcp:Intake (18s receiver, 35s
# processor) and the independently compiled negative control where the processor's grace equals its
# 30s drain limit.
#
# Runs only on CI (packages/envoy/infra imports pulumi-gcp compute, which belongs in CI rather than
# a build pod or an issue pod). Needs only Go (packages/envoy/infra/go.mod), git, python3 and
# standard POSIX tools; requires no secret, no cluster and no network access beyond Go module fetch.
#
# Evidence goes to INTAKE_DEPLOYMENT_GRACE_EVIDENCE_DIR (or a temporary directory whose path is
# printed to stderr and included in the JSON summary). The directory holds:
#   - evidence.json: the structured verdict record
#   - pristine-build.log, pristine-test.log: pristine compile and test output
#   - mutant-build.log, mutant-test.log: independently compiled 30s-grace mutant output
#   - mutant.patch: unified diff of the planted 35 -> 30 grace fault
set -euo pipefail

ROOT="$(git rev-parse --show-toplevel)"
cd "$ROOT"

EVIDENCE_DIR="${INTAKE_DEPLOYMENT_GRACE_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/intake-grace-evidence.XXXXXX")}"
mkdir -p "$EVIDENCE_DIR"
echo "evidence: $EVIDENCE_DIR" >&2
WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/intake-grace-work.XXXXXX")"
trap 'rm -rf -- "$WORK_DIR"' EXIT

COMMIT="$(git rev-parse HEAD)"
TREE="$(git rev-parse HEAD^{tree})"
TEST_NAME="TestTheIntakeDeploymentsGracePeriodsAreTheirDrainLimitsPlusFive"
TARGET_REL="packages/envoy/infra/gcp/intake.go"
TARGET_ABS="$ROOT/$TARGET_REL"

# 1. Pristine compilation and execution of the named test alone.
PRISTINE_BIN="$WORK_DIR/gcp-pristine.test"
(
  cd "$ROOT/packages/envoy/infra"
  go test -c -race -o "$PRISTINE_BIN" ./gcp
) >"$EVIDENCE_DIR/pristine-build.log" 2>&1

PRISTINE_EXIT=0
(
  cd "$ROOT/packages/envoy/infra/gcp"
  "$PRISTINE_BIN" -test.v -test.count=1 -test.run "^${TEST_NAME}$"
) >"$EVIDENCE_DIR/pristine-test.log" 2>&1 || PRISTINE_EXIT=$?

# 2. Independent compilation with a Go overlay setting intakeProcessorGraceSeconds = 30.
MUTANT_SRC="$WORK_DIR/intake.go"
OVERLAY_JSON="$WORK_DIR/overlay.json"
python3 - "$TARGET_ABS" "$MUTANT_SRC" "$OVERLAY_JSON" <<'PY'
import json, pathlib, sys
src = pathlib.Path(sys.argv[1])
dst = pathlib.Path(sys.argv[2])
overlay = pathlib.Path(sys.argv[3])
text = src.read_text(encoding="utf-8")
old = "intakeProcessorGraceSeconds = 35"
new = "intakeProcessorGraceSeconds = 30"
if text.count(old) != 1:
    raise SystemExit(f"expected exactly 1 occurrence of {old!r} in {src}, found {text.count(old)}")
dst.write_text(text.replace(old, new, 1), encoding="utf-8")
overlay.write_text(json.dumps({"Replace": {str(src): str(dst)}}, indent=2) + "\n", encoding="utf-8")
PY
diff -u --label "a/$TARGET_REL" --label "b/$TARGET_REL" "$TARGET_ABS" "$MUTANT_SRC" >"$EVIDENCE_DIR/mutant.patch" || true
MUTANT_BIN="$WORK_DIR/gcp-mutant.test"
(
  cd "$ROOT/packages/envoy/infra"
  go test -c -race -overlay="$OVERLAY_JSON" -o "$MUTANT_BIN" ./gcp
) >"$EVIDENCE_DIR/mutant-build.log" 2>&1

MUTANT_EXIT=0
(
  cd "$ROOT/packages/envoy/infra/gcp"
  "$MUTANT_BIN" -test.v -test.count=1 -test.run "^${TEST_NAME}$"
) >"$EVIDENCE_DIR/mutant-test.log" 2>&1 || MUTANT_EXIT=$?

# 3. Parse rendered Deployment grace values from pristine output and verify fail-closed verdict.
python3 - "$EVIDENCE_DIR" "$COMMIT" "$TREE" "$TEST_NAME" "$TARGET_REL" "$PRISTINE_EXIT" "$MUTANT_EXIT" <<'PY'
import hashlib, json, pathlib, re, sys

ev_dir = pathlib.Path(sys.argv[1])
commit, tree, test_name, target_rel = sys.argv[2:6]
pristine_exit, mutant_exit = int(sys.argv[6]), int(sys.argv[7])

pristine_out = (ev_dir / "pristine-test.log").read_text(encoding="utf-8")
mutant_out = (ev_dir / "mutant-test.log").read_text(encoding="utf-8")
mutant_patch = (ev_dir / "mutant.patch").read_text(encoding="utf-8")

def parse_deployments(text):
    found = {}
    for m in re.finditer(r"rendered (envoy-intake-(?:receiver|processor)) terminationGracePeriodSeconds=(\d+)", text):
        found[m.group(1)] = int(m.group(2))
    return found

deployments = parse_deployments(pristine_out)
mutant_deployments = parse_deployments(mutant_out)

def check_run(code, output, want_fail):
    lines = output.splitlines()
    if re.search(r"\[no test files\]|no tests to run|\[setup failed\]|\[build failed\]|^FAIL\s+.*\[", output, re.M):
        return False
    if re.search(r"^\s*--- SKIP:|^\s*panic:|^# ", output, re.M):
        return False
    has_run = any(l == f"=== RUN   {test_name}" or l == f"=== RUN {test_name}" for l in lines)
    outcome = "FAIL" if want_fail else "PASS"
    has_out = any(re.match(rf"^--- {outcome}: {re.escape(test_name)} \(", l) for l in lines)
    return has_run and has_out and code == (1 if want_fail else 0) and (outcome in lines)

pristine_ok = check_run(pristine_exit, pristine_out, False) and deployments == {
    "envoy-intake-receiver": 18,
    "envoy-intake-processor": 35,
}
mutant_ok = (
    check_run(mutant_exit, mutant_out, True)
    and mutant_deployments == {
        "envoy-intake-receiver": 18,
        "envoy-intake-processor": 30,
    }
    and bool(re.search(r"expected:\s*35s\s+actual\s*:\s*30s", mutant_out))
)

evidence = {
    "schema": 1,
    "commit": commit,
    "tree": tree,
    "test": test_name,
    "pristine": {
        "exit": pristine_exit,
        "output": pristine_out,
        "deployments": deployments,
        "ok": pristine_ok,
    },
    "mutant": {
        "changed_path": target_rel,
        "processor_grace_seconds": 30,
        "deployments": mutant_deployments,
        "patch_sha256": hashlib.sha256(mutant_patch.encode("utf-8")).hexdigest(),
        "exit": mutant_exit,
        "output": mutant_out,
        "ok": mutant_ok,
    },
    "verdict": "PASS" if (pristine_ok and mutant_ok) else "FAIL",
}

(ev_dir / "evidence.json").write_text(json.dumps(evidence, indent=2) + "\n", encoding="utf-8")
print(json.dumps({"verdict": evidence["verdict"], "commit": commit, "evidence_dir": str(ev_dir), "deployments": deployments, "mutant_deployments": mutant_deployments, "pristine_exit": pristine_exit, "mutant_exit": mutant_exit}))
raise SystemExit(0 if evidence["verdict"] == "PASS" else 1)
PY
