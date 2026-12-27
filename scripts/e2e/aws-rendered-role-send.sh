#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd -P)
evidence=${AWS_RENDERED_ROLE_SEND_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-aws-rendered.XXXXXXXX")}
mkdir -p "$evidence"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

cases=(live-holder no-holder same-id both-routes no-listener private-project forged-hand-over running-hub aws-identity aws-webhook container-restart renewal)
run=$(head -c 6 /dev/urandom | od -An -tx1 | tr -d ' \n')
image=
check=prerequisites
started=$(date +%s)

remove_leftovers() {
  docker ps -aq --filter "label=legion.e2e.aws-scenario=$run" | xargs -r docker rm -f -v >/dev/null 2>&1 || :
  docker network ls -q --filter "label=legion.e2e.aws-scenario=$run" | xargs -r docker network rm >/dev/null 2>&1 || :
  docker volume ls -q --filter "name=-$run-" | xargs -r docker volume rm -f >/dev/null 2>&1 || :
}

cleanup() {
  local status=$?
  if [ ! -s "$evidence/cases.tsv" ]; then
    for case in "${cases[@]}"; do
      printf '%s\tfail\tthe run stopped at %s before the test reported it\n' "$case" "$check"
    done >"$evidence/cases.tsv"
  fi
  if command -v docker >/dev/null; then
    remove_leftovers
    [ -z "$image" ] || docker image rm -f "$image" >/dev/null 2>&1 || :
  fi
  run_verdict "$status" "aws rendered role send e2e: PASS in $(($(date +%s) - started))s" \
    "aws rendered role send e2e: FAIL at $check after $(($(date +%s) - started))s; the evidence is in $evidence"
}
trap cleanup EXIT

fail() {
  echo "FAIL $check: $*" >&2
  exit 1
}

for tool in docker go git python3 od; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
docker info >/dev/null 2>&1 || fail "docker info failed: this proof needs a Docker daemon it may start containers on"

check=envoy-image
commit=$(git -C "$root" rev-parse HEAD)
image=legion-e2e-aws-rendered-envoy:$commit-$run
echo "building $image from packages/envoy/docker/Dockerfile (envoy-image.log)"
docker build -f "$root/packages/envoy/docker/Dockerfile" --build-arg "LEGION_COMMIT=$commit" -t "$image" "$root" \
  >"$evidence/envoy-image.log" 2>&1 || fail "the Envoy image of $commit did not build; see envoy-image.log"
built=$(date +%s)
echo "the Envoy image built in $((built - started))s"

check=postgres-image
postgres_image=$(python3 - "$root/bazel/images/images.MODULE.bazel" <<'PY'
import re
import sys

with open(sys.argv[1], encoding="utf-8") as pins:
    row = re.search(r'name = "ci_pgvector_textsearch",\s*digest = "(sha256:[0-9a-f]{64})",\s*image = "([^"]+)"', pins.read())
if row is None:
    sys.exit(f"{sys.argv[1]} pins no ci_pgvector_textsearch")
print(f"{row[2]}@{row[1]}")
PY
) || fail "no PostgreSQL image to run"

check=scenario
echo "running TestAwsRenderedRoleSend (go-test.json, go-test.stderr)"
tested=0
(
  cd "$root/packages/envoy/infra"
  AWS_SCENARIO_ENVOY_IMAGE=$image AWS_SCENARIO_POSTGRES_IMAGE=$postgres_image AWS_SCENARIO_RUN=$run TESTCONTAINERS_RYUK_DISABLED=true \
    exec go test -tags aws_scenario -count=1 -timeout 50m -run '^TestAwsRenderedRoleSend$' -json ./aws/
) >"$evidence/go-test.json" 2>"$evidence/go-test.stderr" || tested=$?
echo "the scenario's go test exited $tested after $(($(date +%s) - built))s"

check=cases
python3 - "$evidence/go-test.json" "$evidence/cases.tsv" TestAwsRenderedRoleSend "${cases[@]}" <<'PY'
import json
import re
import sys

path, table, parent, cases = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4:]
outcomes, output = {}, {}
with open(path, encoding="utf-8") as events:
    for line in events:
        try:
            event = json.loads(line)
        except ValueError:
            continue
        test = event.get("Test")
        if not test:
            continue
        action = event.get("Action")
        if action == "output":
            output.setdefault(test, []).append(event.get("Output", ""))
        elif action in ("pass", "fail", "skip"):
            outcomes[test] = action


def skip_reason(test):
    for line in output.get(test, []):
        said = re.match(r"\s+\S+_test\.go:\d+: (.*)", line)
        if said:
            return said.group(1).strip()
    return "the test skipped it and said no reason"


rows, problems = [], []
for case in cases:
    test = f"{parent}/{case}"
    outcome, reason = outcomes.get(test), ""
    if outcome is None and outcomes.get(parent) == "skip":
        outcome, reason = "skip", skip_reason(parent)
    elif outcome is None:
        outcome, reason = "fail", f"the test reported no outcome for it; {parent} is {outcomes.get(parent, 'missing')}"
    elif outcome == "skip":
        reason = skip_reason(test)
    rows.append((case, outcome, reason))
    print(f"{case}: {outcome}" + (f" ({reason})" if reason else ""))
    if outcome != "pass":
        problems.append(f"{case} is {outcome}")
        if outcome == "fail":
            sys.stdout.write("".join(output.get(test, [])))
with open(table, "w", encoding="utf-8") as written:
    for case, outcome, reason in rows:
        written.write("\t".join([case, outcome] + ([reason] if reason else [])) + "\n")
if outcomes.get(parent) != "pass":
    problems.append(f"{parent} is {outcomes.get(parent, 'missing')}")
    if outcomes.get(parent) == "fail":
        sys.stdout.write("".join(output.get(parent, [])))
named = {f"{parent}/{case}" for case in cases}
for test, outcome in sorted(outcomes.items()):
    if outcome == "skip" and test != parent and test not in named:
        problems.append(f"{test} skipped")
if problems:
    sys.exit("the scenario's cases did not all pass: " + "; ".join(problems))
PY
[ "$tested" -eq 0 ] || fail "go test exited $tested though every case passed; see go-test.json and go-test.stderr"
run_end
