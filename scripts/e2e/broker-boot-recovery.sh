#!/usr/bin/env bash
# K9's cases, arms, conditions, evidence and exit statuses are in scripts/e2e/docs/broker-boot-recovery.md.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
started=$SECONDS
check=arguments

# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"
# shellcheck source-path=SCRIPTDIR source=lib/loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
# shellcheck source-path=SCRIPTDIR source=lib/merge-base.sh
. "$root/scripts/e2e/lib/merge-base.sh"

refuse() { printf 'FAIL %s: %s\n' "$check" "$*" >&2; exit 2; }
fail() { printf 'FAIL %s: %s\n' "$check" "$*" >&2; exit 1; }

usage() {
  cat <<'EOF'
Usage: bash scripts/e2e/broker-boot-recovery.sh [--evidence-dir <dir>] [--nginx-image <ref@sha256:...>]
       bash scripts/e2e/broker-boot-recovery.sh --case restart|replace|all|upgrade|stall|cancel
         [--legion-under-test <dir>] [--nginx-cpu <cores>] [--nginx-workers <n|auto>]
         [--evidence-dir <dir>] [--nginx-image <ref@sha256:...>]
         [--unpaced] [--preflight]
With no --case it runs the whole of K9 and prints one verdict line.
--preflight checks source binding, driver compilation and pacing without Docker or PostgreSQL.
--unpaced selects the current-source causal fault for one --case run.
Runtime cases require LEGION_TEST_PG_DSN to name a loopback PostgreSQL server.
EOF
}

default_image=ghcr.io/cybermonklabs/legion/ci@sha256:65645c7bb6a0661892a8b03b89d0743208a18dd2f3f17a54ef4b76fb8e2f2a10
daemon_dir=packages/daemon/internal/daemon
driver_files=(
  broker_boot_recovery_diagnostics_test.go
  broker_boot_recovery_diagnostics_live_test.go
  broker_boot_recovery_origin_test.go
  broker_boot_recovery_proxy_test.go
  broker_boot_recovery_kernel_test.go
  broker_boot_recovery_docker_test.go
  broker_boot_recovery_lifecycle_live_test.go
  broker_boot_recovery_live_test.go
  broker_boot_recovery_infra_live_test.go
  broker_boot_recovery_network_live_test.go
  broker_boot_recovery_observe_live_test.go
  broker_dispatch_setup_live_test.go
)
adapter_file=broker_boot_recovery_adapter_live_test.go
base_adapter=scripts/e2e/lib/broker-boot-recovery-base.go.txt
preflight_template=scripts/e2e/lib/broker-boot-recovery-preflight.go.txt
timeline_conditions=(setup fixture-load timeline-complete introspection-availability sidecar-cpu write-bounds
  role-trades live-row-freshness write-accounting authorization)
cancel_conditions=(setup fixture-load timeline-complete cancel-queued cancel-stop-flight cancel-end-flight
  write-accounting authorization)

case_name='' under_test='' nginx_cpu='' nginx_workers='' nginx_image=$default_image
preflight=0 unpaced=0
evidence=${BROKER_BOOT_RECOVERY_EVIDENCE_DIR:-}
while [ "$#" -gt 0 ]; do
  case $1 in
    -h | --help)
      usage
      exit 0
      ;;
    --preflight) preflight=1; shift ;;
    --unpaced) unpaced=1; shift ;;
    --case | --legion-under-test | --nginx-cpu | --nginx-workers | --nginx-image | --evidence-dir)
      [ "$#" -ge 2 ] && [ -n "$2" ] || refuse "$1 needs a value"
      case $1 in
        --case) case_name=$2 ;;
        --legion-under-test) under_test=$2 ;;
        --nginx-cpu) nginx_cpu=$2 ;;
        --nginx-workers) nginx_workers=$2 ;;
        --nginx-image) nginx_image=$2 ;;
        --evidence-dir) evidence=$2 ;;
      esac
      shift 2
      ;;
    *) refuse "it takes no argument '$1' (--help lists the arguments)" ;;
  esac
done
case $case_name in
  '' | restart | replace | all | upgrade | stall | cancel) ;;
  *) refuse "--case $case_name names no case: restart, replace, all, upgrade, stall or cancel" ;;
esac
if [ -z "$case_name" ] && { [ -n "$under_test" ] || [ -n "$nginx_cpu" ] || [ -n "$nginx_workers" ]; }; then
  refuse "--legion-under-test, --nginx-cpu and --nginx-workers choose one run by hand, beside --case"
fi
if [ "$unpaced" -eq 1 ] && { [ "$case_name" != all ] || [ -n "$under_test" ]; }; then
  refuse "--unpaced requires --case all and the current checkout's daemon code"
fi
nginx_cpu=${nginx_cpu:-0.2}
nginx_workers=${nginx_workers:-1}
[[ $nginx_cpu =~ ^[0-9]*\.?[0-9]+$ && $nginx_cpu =~ [1-9] ]] || refuse "--nginx-cpu $nginx_cpu is not a number of cores above 0"
[[ $nginx_workers =~ ^([1-9][0-9]*|auto)$ ]] || refuse "--nginx-workers $nginx_workers is neither a count above 0 nor auto"
[[ $nginx_image =~ ^[a-z0-9][a-z0-9._/:-]*@sha256:[0-9a-f]{64}$ ]] || refuse "--nginx-image $nginx_image is not an image pinned by its sha256 digest"
if [ -n "$under_test" ]; then
  [ -d "$under_test/packages/daemon" ] || refuse "--legion-under-test $under_test holds no packages/daemon"
  under_test=$(cd "$under_test" && pwd)
else
  under_test=$root
fi

work=''
containers="broker-boot-recovery-$$"
summary=''

finish() {
  local status=$1 label='broker boot recovery e2e'
  if [ "$preflight" -eq 1 ]; then label='broker boot recovery preflight'; fi
  trap - EXIT
  if [ -n "$work" ]; then
    rm -rf -- "$work" || true
  fi
  run_verdict "$status" \
    "$label: PASS in $((SECONDS - started))s: $summary (evidence: $evidence)" \
    "$label: FAIL at $check after $((SECONDS - started))s${evidence:+ (evidence: $evidence)}"
}
trap 'finish "$?"' EXIT

check=prerequisites
for tool in go python3 git tar jq cmp sha256sum diff; do
  command -v "$tool" >/dev/null || refuse "$tool is not on PATH"
done

check=evidence
if [ -z "$evidence" ]; then
  evidence=$(mktemp -d "${TMPDIR:-/tmp}/broker-boot-recovery-evidence.XXXXXXXX")
fi
mkdir -p "$evidence" || fail "could not make the evidence directory $evidence"
evidence=$(cd "$evidence" && pwd)
chmod 700 "$evidence"
work=$(mktemp -d "${TMPDIR:-/tmp}/broker-boot-recovery.XXXXXXXX")
work=$(cd "$work" && pwd)
mkdir -p "$work/bin" "$work/tmp"
echo "Evidence: $evidence"

base_sha=''
if [ -z "$case_name" ]; then
  check='merge base'
  head=$(git -C "$root" rev-parse HEAD) || refuse "could not read HEAD"
  base_sha=$(merge_base_with_main "$root" "$head" "$work") || refuse "git could not read the merge base of main and $head from origin"
  if [ "$base_sha" = "$head" ]; then
    echo "No base differs: $head is its own merge base with main; the candidate and causal control still run"
    base_sha=''
  else
    fetch_base_commit "$root" "$base_sha" || refuse "could not fetch $base_sha from origin"
    echo "Base commit: $base_sha"
  fi
fi


# install_driver TREE copies the driver and its adapter into TREE's package daemon and prints
# which adapter it wrote. A tree older than Envoy's public logtest holds no packages/envoy/logtest,
# so there the driver keeps its process output in the syncBuffer that such a tree's package daemon
# defines.
install_driver() {
  local tree=$1 file
  for file in "${driver_files[@]}"; do
    cp "$root/$daemon_dir/$file" "$tree/$daemon_dir/$file" || return 1
  done
  if [ ! -d "$tree/packages/envoy/logtest" ]; then
    grep -qs -E '^type syncBuffer\b' "$tree/$daemon_dir"/*.go || {
      echo "the tree holds neither packages/envoy/logtest nor a syncBuffer of package daemon for the driver's output" >&2
      return 1
    }
    for file in "${driver_files[@]}"; do
      grep -q '"github.com/sjawhar/envoy/logtest"' "$tree/$daemon_dir/$file" || continue
      sed -i -E -e '/^[[:space:]]*"github\.com\/sjawhar\/envoy\/logtest"$/d' -e 's/\blogtest\.Buffer\b/syncBuffer/g' \
        "$tree/$daemon_dir/$file" || return 1
      echo "adapted $file to the tree's syncBuffer: the tree has no packages/envoy/logtest" >&2
    done
  fi
  if grep -qs '^func BindingWrite(' "$tree"/packages/daemon/internal/supervise/*.go; then
    cp "$root/$daemon_dir/$adapter_file" "$tree/$daemon_dir/$adapter_file" || return 1
    echo candidate
  else
    cp "$root/$base_adapter" "$tree/$daemon_dir/$adapter_file" || return 1
    echo base
  fi
}

build_driver() {
  local tree=$1 out=$2 fault=${3:-0} overlay="$2.overlay.json"
  python3 - "$tree" "$root/$preflight_template" "$overlay" "$fault" "$evidence" <<'PY' || return 1
import difflib
import hashlib
import json
import pathlib
import sys

tree, template, overlay = map(pathlib.Path, sys.argv[1:4])
replacements = {str(tree / "packages/daemon/internal/daemon/broker_boot_recovery_preflight_live_test.go"): str(template)}
if sys.argv[4] == "1":
    source = tree / "packages/daemon/internal/cipher/registration.go"
    original = source.read_text()
    before = "\tat := k.client.registrationLimiter().Reserve(now)\n"
    if original.count(before) != 1:
        sys.exit("unpaced control: the current registration reservation is not unique")
    changed = original.replace(before, "\tat := now\n", 1)
    evidence = pathlib.Path(sys.argv[5])
    target = evidence / "unpaced-registration.go.txt"
    target.write_text(changed)
    delta = "".join(difflib.unified_diff(original.splitlines(True), changed.splitlines(True),
                                       fromfile="current/registration.go", tofile="unpaced/registration.go"))
    (evidence / "unpaced-registration.patch").write_text(delta)
    print(delta, end="")
    for name, data in (("current", original), ("unpaced", changed)):
        print("K9_SOURCE registration", name, hashlib.sha256(data.encode()).hexdigest())
    replacements[str(source)] = str(target)
    manifest = json.loads((evidence / "candidate-sources.json").read_text())
    manifest["production"]["packages/daemon/internal/cipher/registration.go"] = hashlib.sha256(changed.encode()).hexdigest()
    manifest_path = evidence / "unpaced-sources.json"
    manifest_path.write_text(json.dumps(manifest, sort_keys=True, indent=2) + "\n")
    print("K9_SOURCE unpaced daemon-and-driver", hashlib.sha256(manifest_path.read_bytes()).hexdigest(), str(manifest_path))
    print("K9_SOURCE unpaced adapter candidate", manifest["driver"]["broker_boot_recovery_adapter_live_test.go"])
    print("K9_SOURCE unpaced broker-client-manifest", hashlib.sha256((evidence / "candidate-client-sources.json").read_bytes()).hexdigest())
overlay.write_text(json.dumps({"Replace": replacements}) + "\n")
PY
  go -C "$tree/packages/daemon" test -overlay "$overlay" -c -tags e2e -o "$out" ./internal/daemon/ || return 1
  printf 'K9_SOURCE driver %s\n' "$(sha256sum "$out")"
  go version -m "$out" >"$evidence/$(basename "$out")-buildinfo.txt"
}

# Only the selected client closure is shared; unrelated server edits do not change its source.
bind_clients() {
  local tree=$1 name=$2
  go -C "$tree/packages/daemon" env -json GOWORK GOMOD GOFLAGS GOTOOLCHAIN GOVERSION GOOS GOARCH CGO_ENABLED GOEXPERIMENT \
    >"$evidence/$name-go-env.json" || return 1
  python3 - "$evidence/$name-go-env.json" <<'PY' || return 1
import json
import pathlib
import shlex
import sys

flags = shlex.split(json.loads(pathlib.Path(sys.argv[1]).read_text())["GOFLAGS"])
if any(flag == "-overlay" or flag.startswith("-overlay=") for flag in flags):
    sys.exit("broker-client binding: GOFLAGS must not supply an unrecorded source overlay")
PY
  go -C "$tree/packages/daemon" list -deps -json -tags e2e github.com/sjawhar/envoy/cipheraddr github.com/sjawhar/envoy/cipherclient \
    >"$work/$name-client-packages.json" || return 1
  python3 - "$tree" "$work/$name-client-packages.json" "$evidence/$name-client-sources.json" <<'PY'
import hashlib
import json
import pathlib
import sys

tree = pathlib.Path(sys.argv[1]).resolve()
text = pathlib.Path(sys.argv[2]).read_text()
decoder = json.JSONDecoder()
packages = []
while text.strip():
    package, end = decoder.raw_decode(text.lstrip())
    text = text.lstrip()[end:]
    packages.append(package)
module = "github.com/sjawhar/envoy"
bound = []
for package in packages:
    if package.get("Error") or package.get("DepsErrors"):
        sys.exit("broker-client binding: go list reported a dependency error")
    path = package["ImportPath"]
    if path != module and not path.startswith(module + "/"):
        continue
    directory = pathlib.Path(package["Dir"]).resolve()
    expected = tree / "packages/envoy" / path.removeprefix(module).lstrip("/")
    if directory != expected or package.get("Module", {}).get("Path") != module:
        sys.exit("broker-client binding: " + path + " resolves outside this arm's Envoy tree")
    files = {}
    for key in ("GoFiles", "CgoFiles", "CFiles", "CXXFiles", "MFiles", "HFiles", "FFiles", "SFiles", "SwigFiles", "SwigCXXFiles", "SysoFiles", "EmbedFiles"):
        for filename in package.get(key, []):
            source = (directory / filename).resolve()
            if not source.is_relative_to(tree / "packages/envoy"):
                sys.exit("broker-client binding: source outside this arm's Envoy tree")
            files[filename] = hashlib.sha256(source.read_bytes()).hexdigest()
    bound.append({"import": path, "imports": sorted(package.get("Imports", [])), "files": files})
roots = {module + "/cipheraddr", module + "/cipherclient"}
if not roots.issubset({p["import"] for p in bound}):
    sys.exit("broker-client binding: a required client root is absent")
dependencies = {}
for package in packages:
    dependency = package.get("Module")
    if dependency and dependency["Path"] != module:
        selected = dependency.get("Replace", dependency)
        if not selected.get("Version"):
            sys.exit("broker-client binding: unversioned external replacement " + dependency["Path"])
        dependencies[dependency["Path"]] = {key: selected.get(key, "") for key in ("Path", "Version", "Sum", "GoModSum")}
result = {"roots": sorted(roots), "packages": sorted(bound, key=lambda p: p["import"]), "dependencies": dependencies}
pathlib.Path(sys.argv[3]).write_text(json.dumps(result, sort_keys=True, indent=2) + "\n")
for package in result["packages"]:
    for filename, digest in sorted(package["files"].items()):
        print("K9_CLIENT_SOURCE", pathlib.Path(sys.argv[3]).stem, package["import"], filename, digest)
PY
}

require_common_clients() {
  if ! cmp -s "$evidence/candidate-client-sources.json" "$evidence/$1-client-sources.json"; then
    diff -u "$evidence/candidate-client-sources.json" "$evidence/$1-client-sources.json" || true
    fail "broker-client sources differ for candidate and $1"
  fi
}

record_sources() {
  python3 - "$1" "$2" "$3" "$root" "$evidence" "$daemon_dir" "${driver_files[@]}" "$adapter_file" <<'PY'
import hashlib
import json
import pathlib
import sys

name, tree, adapter, root, evidence, daemon = sys.argv[1:7]
tree, root, evidence = map(pathlib.Path, (tree, root, evidence))
files = {}
for source in sorted((tree / "packages/daemon").rglob("*.go")):
    if not source.name.endswith("_test.go"):
        files[str(source.relative_to(tree))] = hashlib.sha256(source.read_bytes()).hexdigest()
drivers = {filename: hashlib.sha256((tree / daemon / filename).read_bytes()).hexdigest() for filename in sys.argv[7:]}
drivers["preflight"] = hashlib.sha256((root / "scripts/e2e/lib/broker-boot-recovery-preflight.go.txt").read_bytes()).hexdigest()
metadata = {}
for filename in ("go.work", "go.work.sum", "packages/daemon/go.mod", "packages/daemon/go.sum", "packages/envoy/go.mod", "packages/envoy/go.sum"):
    source = tree / filename
    if source.is_file():
        metadata[filename] = hashlib.sha256(source.read_bytes()).hexdigest()
result = {"adapter": adapter, "production": files, "driver": drivers, "module_metadata": metadata}
target = evidence / (name + "-sources.json")
target.write_text(json.dumps(result, sort_keys=True, indent=2) + "\n")
print("K9_SOURCE", name, "daemon-and-driver", hashlib.sha256(target.read_bytes()).hexdigest(), str(target))
print("K9_SOURCE", name, "adapter", adapter, drivers[sys.argv[-1]])
PY
}

pacing_preflight() {
  local name=$1 binary=$2 mode=$3 statuses=()
  set +e
  LEGION_TEST_PG_DSN='' BROKER_BOOT_RECOVERY_PACING="$mode" TMPDIR="$work/tmp" \
    "$binary" -test.run '^TestBrokerBootRecoveryPacingPreflight$' -test.v -test.count=1 -test.timeout 2m \
    2>&1 | tee "$evidence/$name-preflight.log"
  statuses=("${PIPESTATUS[@]}")
  set -e
  [ "${statuses[1]}" -eq 0 ] || fail "could not persist $name's preflight output"
  preflight_status=${statuses[0]}
  [ "$preflight_status" -eq 0 ] && go_tests_passed "$evidence/$name-preflight.log" TestBrokerBootRecoveryPacingPreflight >/dev/null
}

case_status=0
run_case() {
  local name=$1 side=$2 tree=$3 binary=$4 scenario=$5 cpu=$6 workers=$7 timeout=45m
  case $scenario in stall | cancel) timeout=15m ;; esac
  mkdir -p "$evidence/$name" "$work/tmp/$name"
  echo "== $name: --case $scenario against the $side's daemon code, nginx --cpus $cpu, worker_processes $workers"
  set +e
  (
    cd "$tree/$daemon_dir" || exit 1
    BROKER_BOOT_RECOVERY_RUN=1 BROKER_BOOT_RECOVERY_CASE="$scenario" BROKER_BOOT_RECOVERY_ARM="$side" \
      BROKER_BOOT_RECOVERY_DIR="$evidence/$name" BROKER_BOOT_RECOVERY_CONTAINERS="$containers-$name" \
      BROKER_BOOT_RECOVERY_NGINX_CPU="$cpu" BROKER_BOOT_RECOVERY_NGINX_WORKERS="$workers" \
      BROKER_BOOT_RECOVERY_NGINX_IMAGE="$nginx_image" BROKER_BOOT_RECOVERY_CIPHERD_BIN="$work/bin/cipherd" \
      BROKER_BOOT_RECOVERY_DISPATCH_BIN="$work/bin/dispatch" BROKER_BOOT_RECOVERY_ISSUER_BIN="$work/bin/dev-oidc-issuer" \
      LEGION_E2E_REPO_ROOT="$root" TMPDIR="$work/tmp/$name" \
      "$binary" -test.run '^TestBrokerBootRecoveryLive$' -test.v -test.count=1 -test.timeout "$timeout" 2>&1 |
      tee "$evidence/$name/go-test.log"
  )
  case_status=$?
  set -e
}

verdict_of() {
  awk -v name="$2" '$1 == "K9_CONDITION" && $2 == name { verdict = $3 } END { print (verdict == "" ? "missing" : verdict) }' "$1"
}

details_of() {
  awk -v name="$2" '$1 == "K9_CONDITION" && $2 == name { details = $0; sub(/^K9_CONDITION [^ ]+ [^ ]+ /, "", details) } END { print details }' "$1"
}

show_conditions() {
  awk -v run="$1" '$1 == "K9_CONDITION" { line = $0; sub(/^K9_CONDITION [^ ]+ [^ ]+ /, "", line); print run ": " $3 " " $2 " " line }' "$2"
}

show_data() {
  awk -v run="$1" '$1 == "K9_DATA" && ($2 == "sidecar-listen" || $2 == "pass-through-502") { print run ": " $0 }' "$2"
}

binaries_of() {
  local name got
  for name in cipherd dispatch dev-oidc-issuer; do
    got=$(awk -v side="$2" -v name="$name" '$1 == "K9_BINARY" && $2 == side && $3 == name { print $4 }' "$1")
    if [ "$got" != "${built[$name]}" ]; then
      printf 'the %s ran %s %s, not the %s built' "$2" "$name" "${got:-unrecorded}" "${built[$name]}"
      return 1
    fi
  done
  printf 'the %s ran the built cipherd, dispatch and dev-oidc-issuer' "$2"
}

# Corrupt evidence cannot count as an expected behavioral failure in a control.
transport_evidence_of() {
  python3 - "$1" "$2" <<'PY'
import json
import pathlib
import sys

def refuse(reason):
    print("transport-evidence: " + reason)
    sys.exit(1)

def object_fields(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError("duplicate field")
        result[key] = value
    return result

def invalid_constant(value):
    raise ValueError("nonfinite number")

def decode(value):
    return json.loads(value, object_pairs_hook=object_fields, parse_constant=invalid_constant)

try:
    log = pathlib.Path(sys.argv[1])
    accounts = []
    with log.open() as stream:
        for line in stream:
            fields = line.split(maxsplit=3)
            if fields[:2] == ["K9_CONDITION", "transport-evidence"]:
                accounts.append(fields)
    if len(accounts) != 1:
        refuse("one integrity account is required")
    fields = accounts[0]
    if len(fields) != 4 or fields[2] != "PASS":
        refuse("the integrity account did not pass")
    account = decode(fields[3])
    counts = ("kept_lines", "kept_bytes", "lost_lines", "lost_bytes", "unencodable",
              "flushed_lines", "flushed_bytes", "unwritten", "budget_bytes", "write_errors",
              "drain_errors", "late_lines", "active_dials")
    if not isinstance(account, dict) or any(
            type(account.get(key)) is not int or not 0 <= account[key] <= 2**53 - 1
            for key in counts):
        refuse("a required nonnegative integer count is missing or invalid")
    if account.get("producers_quiesced") is not True:
        refuse("capture producers did not quiesce")
    if any(account[key] != 0 for key in ("lost_lines", "lost_bytes", "unencodable",
                                        "unwritten", "write_errors", "drain_errors",
                                        "late_lines", "active_dials")):
        refuse("capture, persistence or producer integrity failed")
    if not (account["budget_bytes"] == 256 * 1024 * 1024
            and 0 < account["kept_lines"] <= account["kept_bytes"] // 3
            and account["kept_bytes"] <= account["budget_bytes"]
            and account["flushed_lines"] == account["kept_lines"]
            and account["flushed_bytes"] == account["kept_bytes"]):
        refuse("retained and persisted counts are inconsistent")
    lines = size = 0
    with log.with_name("transport-errors.jsonl").open("rb") as stream:
        while raw := stream.readline(1024 * 1024 + 1):
            if len(raw) > 1024 * 1024 or not raw.endswith(b"\n"):
                refuse("JSONL contains an oversized or incomplete line")
            event = decode(raw)
            if not isinstance(event, dict) or event.get("arm") != sys.argv[2] or any(
                    not isinstance(event.get(key), str) or not event[key]
                    for key in ("time", "case", "phase", "component", "operation", "side", "direction")):
                refuse("JSONL contains an invalid diagnostic record")
            lines += 1
            size += len(raw)
            if lines > account["kept_lines"] or size > account["kept_bytes"]:
                refuse("JSONL exceeds the integrity account")
    if lines != account["kept_lines"] or size != account["kept_bytes"]:
        refuse("JSONL is incomplete against the integrity account")
except (OSError, ValueError, TypeError, OverflowError):
    refuse("the integrity account or JSONL could not be read")
print("complete transport evidence")
PY
}

throttled_growth='' throttled_usec_growth=''
judge() {
  local name=$1 expectation=$2 side=$3 status=$4 log=$5 found='' wanted=() condition verdict deadlines unavailable
  local sidecars throttled_sidecars reasons='' integrity=''
  if ! found=$(binaries_of "$log" "$side"); then
    echo "$name: HARNESS: $found"
    return 1
  fi
  if ! integrity=$(transport_evidence_of "$log" "$side"); then
    echo "$name: HARNESS: $integrity"
    return 1
  fi
  case $expectation in
    pass | cancel)
      if [ "$expectation" = pass ]; then wanted=("${timeline_conditions[@]}"); else wanted=("${cancel_conditions[@]}"); fi
      for condition in "${wanted[@]}"; do
        verdict=$(verdict_of "$log" "$condition")
        [ "$verdict" = PASS ] || reasons+="${reasons:+, }$condition $verdict"
      done
      [ "$status" -eq 0 ] || reasons+="${reasons:+, }the driver exited $status"
      go_tests_passed "$log" TestBrokerBootRecoveryLive >/dev/null || reasons+="${reasons:+, }no --- PASS line of TestBrokerBootRecoveryLive"
      ;;
    base | unpaced | stall)
      for condition in setup fixture-load timeline-complete; do
        verdict=$(verdict_of "$log" "$condition")
        [ "$verdict" = PASS ] || reasons+="${reasons:+, }HARNESS: $condition $verdict"
      done
      [ "$status" -eq 1 ] || reasons+="${reasons:+, }HARNESS: the driver exited $status, not the 1 of a test that failed"
      awk 'index($0, "--- FAIL: TestBrokerBootRecoveryLive (") == 1 { found = 1 } END { exit !found }' "$log" ||
        reasons+="${reasons:+, }HARNESS: no --- FAIL line of TestBrokerBootRecoveryLive"
      [ "$(verdict_of "$log" introspection-availability)" = FAIL ] || reasons+="${reasons:+, }introspection-availability did not fail"
      if [ "$expectation" = stall ]; then
        verdict=$(verdict_of "$log" stall-observed)
        [ "$verdict" = PASS ] || reasons+="${reasons:+, }HARNESS: stall-observed $verdict"
      else
        deadlines=$(details_of "$log" introspection-availability | jq -r '.introspection_deadlines // 0' 2>/dev/null) || deadlines=0
        unavailable=$(details_of "$log" introspection-availability | jq -r '.dispatch_503_broker_unavailable // 0' 2>/dev/null) || unavailable=0
        [[ $deadlines =~ ^[0-9]+$ && $unavailable =~ ^[0-9]+$ ]] || deadlines=0 unavailable=0
        if [ "$deadlines" -eq 0 ] || [ "$unavailable" -eq 0 ]; then
          reasons+="${reasons:+, }it counted $deadlines introspection deadlines and $unavailable 503 BROKER_UNAVAILABLE answers, not some of each"
        fi
        verdict=$(verdict_of "$log" sidecar-cpu)
        sidecars=$(details_of "$log" sidecar-cpu | jq -r '.sidecars' 2>/dev/null) || sidecars=''
        throttled_sidecars=$(details_of "$log" sidecar-cpu | jq -r '.sidecars_throttled' 2>/dev/null) || throttled_sidecars=''
        throttled_growth=$(details_of "$log" sidecar-cpu | jq -r '.nr_throttled_growth' 2>/dev/null) || throttled_growth=''
        throttled_usec_growth=$(details_of "$log" sidecar-cpu | jq -r '.throttled_usec_growth' 2>/dev/null) || throttled_usec_growth=''
        if [ "$verdict" != PASS ] || ! [[ $sidecars =~ ^[0-9]+$ && $throttled_sidecars =~ ^[0-9]+$ &&
          $throttled_growth =~ ^[0-9]+$ && $throttled_usec_growth =~ ^[0-9]+$ ]]; then
          reasons+="${reasons:+, }HARNESS: sidecar-cpu $verdict: not every CPU figure was measured (a read failed or lacked a figure, a counter fell, a sidecar had no read in the window, or no sidecar-cpu line was printed), and a figure not measured is no measured zero"
        elif [ "$sidecars" -eq 0 ] || [ "$throttled_sidecars" -ne "$sidecars" ]; then
          reasons+="${reasons:+, }the run did not reproduce the cause: from minute 2 to the end the sidecars' nr_throttled grew by $throttled_growth and their throttled_usec by $throttled_usec_growth, nr_throttled on $throttled_sidecars of the $sidecars sidecars"
        fi
      fi
      ;;
  esac
  if [ -n "$reasons" ]; then
    echo "$name: DOES NOT MATCH ($expectation): $reasons; $found"
    return 1
  fi
  case $expectation in
    pass) echo "$name: matches: every condition passed; $found" ;;
    base | unpaced) echo "$name: matches: it failed on $deadlines introspection deadlines and $unavailable 503 BROKER_UNAVAILABLE answers while nginx was throttled on all $sidecars sidecars, nr_throttled growing by $throttled_growth and throttled_usec by $throttled_usec_growth from minute 2 to the end; $found" ;;
    stall) echo "$name: matches: the held introspections failed it; $found" ;;
    cancel) echo "$name: matches: every cancel count matched; $found" ;;
  esac
}

# Only start-of-line summary entries count; a request's "result <seq> unknown ..." is no summary.
docker_cleanup_of() {
  python3 - "$1" <<'PY'
import fcntl
import pathlib
import sys

journal = pathlib.Path(sys.argv[1]) / "docker-objects"
done = offending = False
try:
    with journal.with_name("docker-objects.lock").open("rb") as lock:
        fcntl.flock(lock, fcntl.LOCK_SH)
        with journal.open() as stream:
            for line in stream:
                line = line.rstrip("\n")
                if line == "done":
                    done = True
                if line.startswith(("leak ", "unknown ", "unverified ")):
                    print(line)
                    offending = True
except (OSError, UnicodeError):
    print("docker cleanup: not clean (lock or journal unavailable)")
    sys.exit(1)
if not done or offending:
    reasons = []
    if not done:
        reasons.append("missing done")
    if offending:
        reasons.append("offending summary entries")
    print("docker cleanup: not clean (" + ", ".join(reasons) + ")")
    sys.exit(1)
print("docker cleanup: clean")
PY
}

mismatched=()
expect() {
  run_case "$1" "$3" "$4" "$5" "$6" "$7" "$8"
  show_conditions "$1" "$evidence/$1/go-test.log"
  show_data "$1" "$evidence/$1/go-test.log"
  judge "$1" "$2" "$3" "$case_status" "$evidence/$1/go-test.log" || mismatched+=("$1")
  echo "$1: Docker cleanup"
  if ! docker_cleanup_of "$evidence/$1"; then
    check='cleanup HARNESS'
    fail "$1: Docker cleanup is not clean"
  fi
}

check='broker-client binding'
bind_clients "$root" candidate | tee -a "$evidence/sources.log" || fail "could not bind the candidate's broker-client sources"
record_sources candidate "$root" candidate | tee -a "$evidence/sources.log"
head=$(git -C "$root" rev-parse HEAD) || fail "could not read HEAD"
printf 'K9_SOURCE candidate commit %s\n' "$head" | tee -a "$evidence/sources.log"
base_mode='' base_expectation='' base_cpu='' base_workers=''
tree=$under_test side=candidate mode=paced
if [ -z "$case_name" ] && [ -n "$base_sha" ]; then
  check='base tree'
  mkdir -p "$work/base"
  (git -C "$root" archive "$base_sha" | tar -x -C "$work/base") || fail "could not take the tree of $base_sha"
  adapter=$(install_driver "$work/base") || fail "could not write the driver into the base's tree"
  base_mode=historical base_expectation=base base_cpu=0.1 base_workers=auto
  if [ "$adapter" = candidate ]; then
    base_mode=paced base_expectation=pass base_cpu=0.2 base_workers=1
  fi
  bind_clients "$work/base" base | tee -a "$evidence/sources.log" || fail "could not bind the base's broker-client sources"
  require_common_clients base
  record_sources base "$work/base" "$adapter" | tee -a "$evidence/sources.log"
  printf 'K9_SOURCE base commit %s mode %s expectation %s nginx-cpu %s nginx-workers %s\n' \
    "$base_sha" "$base_mode" "$base_expectation" "$base_cpu" "$base_workers" | tee -a "$evidence/sources.log"
  delta_status=0
  diff -u "$root/$daemon_dir/$adapter_file" "$work/base/$daemon_dir/$adapter_file" \
    >"$evidence/base-adapter.patch" || delta_status=$?
  [ "$delta_status" -le 1 ] || fail "could not record the base's adapter delta"
  tee -a "$evidence/sources.log" <"$evidence/base-adapter.patch"
  git -C "$root" diff "$base_sha" -- packages/daemon ':(exclude)*_test.go' ':(exclude)*.bazel' \
    >"$evidence/base-daemon.patch" || fail "could not record the actual base-to-head daemon delta"
elif [ -n "$case_name" ] && [ "$under_test" != "$root" ]; then
  check='under-test tree'
  tree=$work/under-test
  mkdir -p "$tree"
  (git -C "$under_test" archive HEAD | tar -x -C "$tree") || fail "could not take the tree of $under_test's HEAD"
  adapter=$(install_driver "$tree") || fail "could not write the driver into $under_test's tree"
  [ "$adapter" = candidate ] || side=base mode=historical
  bind_clients "$tree" under-test | tee -a "$evidence/sources.log" || fail "could not bind the requested daemon's broker-client sources"
  require_common_clients under-test
  record_sources under-test "$tree" "$adapter" | tee -a "$evidence/sources.log"
  git -C "$under_test" rev-parse HEAD >"$evidence/under-test-commit"
  delta_status=0
  diff -u "$root/$daemon_dir/$adapter_file" "$tree/$daemon_dir/$adapter_file" \
    >"$evidence/under-test-adapter.patch" || delta_status=$?
  [ "$delta_status" -le 1 ] || fail "could not record the requested daemon's adapter delta"
fi
for manifest in "$evidence/"*-client-sources.json; do
  printf 'K9_SOURCE broker-client-manifest %s\n' "$(sha256sum "$manifest")" | tee -a "$evidence/sources.log"
done

check='driver build'
if [ -z "$case_name" ]; then
  build_driver "$root" "$work/bin/candidate.test" | tee -a "$evidence/sources.log" || fail "the driver did not build against the head's daemon packages"
  pacing_preflight candidate "$work/bin/candidate.test" paced || fail "the candidate's pacing preflight failed"
  if [ -n "$base_sha" ]; then
    build_driver "$work/base" "$work/bin/base.test" | tee -a "$evidence/sources.log" || fail "the driver did not build against the base's daemon packages"
    pacing_preflight base "$work/bin/base.test" "$base_mode" || fail "the actual base's pacing preflight failed"
  fi
fi
if [ -z "$case_name" ] || [ "$unpaced" -eq 1 ]; then
  build_driver "$root" "$work/bin/unpaced.test" 1 | tee -a "$evidence/sources.log" ||
    fail "the current-source unpaced control did not build"
  pacing_preflight unpaced "$work/bin/unpaced.test" unpaced || fail "the unpaced control's preflight failed"
  if pacing_preflight unpaced-rejects-paced "$work/bin/unpaced.test" paced; then
    fail "the paced preflight accepted the unpaced control"
  fi
  [ "$preflight_status" -eq 1 ] || fail "the unpaced control's paced preflight did not exit as a failed test"
  for failure in \
    'pacing preflight: reconnect sent 2 writes before its turn, want 1' \
    'pacing preflight: renewal sent 4 writes before its turn, want 3'; do
    grep -Fq "$failure" "$evidence/unpaced-rejects-paced-preflight.log" ||
      fail "the unpaced control did not fail the paced preflight on its actual writes: $failure"
  done
elif [ -n "$case_name" ]; then
  build_driver "$tree" "$work/bin/driver.test" | tee -a "$evidence/sources.log" || fail "the driver did not build against $under_test's daemon packages"
  pacing_preflight "$side" "$work/bin/driver.test" "$mode" || fail "the requested daemon's pacing preflight failed"
fi
if [ "$preflight" -eq 1 ]; then
  summary="source binding, driver compilation and registrar pacing preflight only; no live K9 verdict"
  run_end
  exit 0
fi

check=prerequisites
for tool in psql docker flock; do
  command -v "$tool" >/dev/null || refuse "$tool is not on PATH"
done
docker info >/dev/null 2>&1 || refuse "docker does not answer, and the nginx sidecars run in it"
[ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
  refuse "LEGION_TEST_PG_DSN is required: it names the PostgreSQL the broker and Dispatch run on (postgres://<user>@<host>:<port>/<database>?sslmode=disable)"
# lib/loopback-dsn.sh's require_loopback_dsn says why these three are cleared first.
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
db_host=''
require_loopback_env db_host LEGION_TEST_PG_DSN "this run creates and drops databases there" || refuse "$db_host"
psql_env LEGION_TEST_PG_DSN -X -q -t -c 'select 1' >/dev/null 2>&1 || refuse "the PostgreSQL LEGION_TEST_PG_DSN names does not answer"

check=build
declare -A built
# Dispatch is the test server, built with -tags testhooks; the
# broker and the issuer are built untagged, as Bazel builds them.
for name in cipherd dispatch dev-oidc-issuer; do
  tags=()
  [ "$name" = dispatch ] && tags=(-tags testhooks)
  go -C "$root/packages/envoy" build "${tags[@]}" -o "$work/bin/$name" "./cmd/$name" || fail "the head's ./cmd/$name did not build"
  built[$name]=$(sha256sum "$work/bin/$name" | cut -d' ' -f1)
  echo "Built $name, sha256 ${built[$name]}" | tee -a "$evidence/sources.log"
done
check=image
docker pull -q "$nginx_image" >/dev/null || fail "could not pull $nginx_image"
check=cgroup
cgroup_version=$(docker info --format '{{.CgroupVersion}}' 2>/dev/null) || cgroup_version=''
[ "$cgroup_version" = 2 ] ||
  refuse "docker runs its containers under cgroup version '$cgroup_version', not 2: the sidecars' CPU figures are read from cgroup v2's cpu.stat"
probe=$(docker run --rm --cpus 0.1 --memory 256m --entrypoint cat "$nginx_image" /sys/fs/cgroup/cpu.stat 2>&1) ||
  refuse "a probe container of $nginx_image at --cpus 0.1 --memory 256m could not read /sys/fs/cgroup/cpu.stat: $probe"
for figure in nr_periods nr_throttled throttled_usec; do
  grep -q "^$figure " <<<"$probe" ||
    refuse "a probe container of $nginx_image at --cpus 0.1 --memory 256m reads no $figure in /sys/fs/cgroup/cpu.stat: $probe"
done
echo "Docker runs cgroup v2: a probe container of the sidecars' image at --cpus 0.1 --memory 256m reads nr_periods, nr_throttled and throttled_usec in /sys/fs/cgroup/cpu.stat"

check=runs
if [ -z "$case_name" ]; then
  expect candidate-all pass candidate "$root" "$work/bin/candidate.test" all 0.2 1
  if [ -n "$base_sha" ]; then
    expect base-all "$base_expectation" base "$work/base" "$work/bin/base.test" all "$base_cpu" "$base_workers"
  fi
  pair_mismatches=${#mismatched[@]}
  check='matched paced arm'
  expect candidate-paced-all pass candidate "$root" "$work/bin/candidate.test" all 0.1 1
  [ "${#mismatched[@]}" -eq "$pair_mismatches" ] ||
    fail "candidate-paced-all did not end as K9 expects; stopping qualification"
  check='matched unpaced arm'
  expect unpaced-all unpaced unpaced "$root" "$work/bin/unpaced.test" all 0.1 1
  [ "${#mismatched[@]}" -eq "$pair_mismatches" ] ||
    fail "unpaced-all did not end as K9 expects; stopping qualification"
  check=runs
  expect candidate-upgrade pass candidate "$root" "$work/bin/candidate.test" upgrade 0.2 1
  expect candidate-stall stall candidate "$root" "$work/bin/candidate.test" stall 0.2 1
  expect candidate-cancel cancel candidate "$root" "$work/bin/candidate.test" cancel 0.2 1
  check=verdict
  [ "${#mismatched[@]}" -eq 0 ] || fail "${mismatched[*]} did not end as K9 expects"
  summary="candidate all at 0.2/1, matched paced all at 0.1/1 and upgrade passed, actual-base mode ${base_mode:-not-distinct}, unpaced registration at 0.1/1 failed on introspection deadlines and 503 BROKER_UNAVAILABLE while nr_throttled grew by $throttled_growth and throttled_usec by $throttled_usec_growth on every sidecar, stall failed and every cancel count matched"
else
  binary=$work/bin/driver.test
  expectation=pass
  if [ "$unpaced" -eq 1 ]; then
    side=unpaced binary=$work/bin/unpaced.test expectation=unpaced
  fi
  name="$side-$case_name"
  case $case_name in
    stall) expectation=stall ;;
    cancel) expectation=cancel ;;
    *) [ "$side" != base ] || expectation=base ;;
  esac
  expect "$name" "$expectation" "$side" "$tree" "$binary" "$case_name" "$nginx_cpu" "$nginx_workers"
  check=verdict
  [ "${#mismatched[@]}" -eq 0 ] ||
    fail "$name did not end as --case $case_name expects of the $side; its condition lines are above and in $evidence/$name/go-test.log"
  case $expectation in
    base | unpaced | stall) fail "TestBrokerBootRecoveryLive failed, as --case $case_name against the $side's daemon code is meant to: the lines above give what $name counted" ;;
  esac
  summary="$name: every condition passed"
fi
run_end
