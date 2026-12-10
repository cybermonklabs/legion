#!/usr/bin/env bash
# scripts/e2e/envoy-writer-hold.sh
#
# External-process runtime writer-exclusion proof. Runs prebuilt binaries from
# ENVOY_WRITER_HOLD_BUNDLE_DIR after verifying every required binary's sha256
# against manifest.json; never compiles.
#
# Exit codes:
#   0  all required checks passed
#   1  assertion failure (or fault control did not fail its required assertion)
#   2  usage error (invalid or unsupported flags/values)
#   3  unavailable resource, digest mismatch, missing/skipped/UNKNOWN case, or
#      an UNKNOWN forced arrangement (hooked queued-work)
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"

# shellcheck source=lib/run-verdict.sh
. "$SCRIPT_DIR/lib/run-verdict.sh"
# shellcheck source=envoy-writer-hold/lib.sh
. "$SCRIPT_DIR/envoy-writer-hold/lib.sh"
# shellcheck source=../../packages/envoy/scripts/lib/pg-url.sh
source "$REPO_ROOT/packages/envoy/scripts/lib/pg-url.sh"

usage_error() {
  echo "envoy-writer-hold: usage error: $*" >&2
  echo "usage: envoy-writer-hold.sh --nats-server-version <major.minor.patch> [--also-deployed-version] --cases <c1,c2,...> [--fault <fault>]" >&2
  exit 2
}

NATS_SERVER_VERSION=""
ALSO_DEPLOYED_VERSION=false
CASES_CSV=""
FAULT=""

while [ "$#" -gt 0 ]; do
  case "$1" in
    --nats-server-version)
      [ "$#" -ge 2 ] || usage_error "--nats-server-version requires a value"
      NATS_SERVER_VERSION="$2"
      shift 2
      ;;
    --nats-server-version=*)
      NATS_SERVER_VERSION="${1#--nats-server-version=}"
      shift
      ;;
    --also-deployed-version)
      ALSO_DEPLOYED_VERSION=true
      shift
      ;;
    --cases)
      [ "$#" -ge 2 ] || usage_error "--cases requires a comma-separated case list"
      CASES_CSV="$2"
      shift 2
      ;;
    --cases=*)
      CASES_CSV="${1#--cases=}"
      shift
      ;;
    --fault)
      [ "$#" -ge 2 ] || usage_error "--fault requires one of: ${EWH_ALL_FAULTS[*]}"
      FAULT="$2"
      shift 2
      ;;
    --fault=*)
      FAULT="${1#--fault=}"
      shift
      ;;
    *)
      usage_error "unsupported flag or argument: $1"
      ;;
  esac
done

[ -n "$NATS_SERVER_VERSION" ] || usage_error "--nats-server-version is required"
ewh_valid_version "$NATS_SERVER_VERSION" || usage_error "invalid --nats-server-version: $NATS_SERVER_VERSION"
[ -n "$CASES_CSV" ] || usage_error "--cases is required"
if [ -n "$FAULT" ] && ! ewh_is_known_fault "$FAULT"; then
  usage_error "unknown --fault $FAULT (expected one of: ${EWH_ALL_FAULTS[*]})"
fi

IFS=',' read -r -a REQUESTED_CASES <<<"$CASES_CSV"
[ "${#REQUESTED_CASES[@]}" -gt 0 ] || usage_error "--cases must list at least one case"
declare -A seen_cases=()
for c in "${REQUESTED_CASES[@]}"; do
  [ -n "$c" ] || usage_error "--cases contains an empty case name"
  ewh_is_known_case "$c" || usage_error "unknown case in --cases: $c"
  if [ -n "${seen_cases[$c]+x}" ]; then
    usage_error "duplicate case in --cases: $c"
  fi
  seen_cases["$c"]=1
done

verdict_label="FAIL"
verdict_detail="stopped before completion"
EVIDENCE_DIR=""

cleanup() {
  local status=$?
  run_verdict "$status" \
    "envoy-writer-hold: PASS (${verdict_detail})" \
    "envoy-writer-hold: ${verdict_label} (${verdict_detail})"
}
trap cleanup EXIT

fail_unknown() {
  verdict_label="UNKNOWN"
  verdict_detail="$*"
  echo "envoy-writer-hold: UNKNOWN: $*" >&2
  exit 3
}

for tool in jq sha256sum; do
  command -v "$tool" >/dev/null 2>&1 || fail_unknown "required tool missing on PATH: $tool"
done

BUNDLE_DIR="${ENVOY_WRITER_HOLD_BUNDLE_DIR:-}"
[ -n "$BUNDLE_DIR" ] || fail_unknown "ENVOY_WRITER_HOLD_BUNDLE_DIR is not set"
[ -d "$BUNDLE_DIR" ] || fail_unknown "bundle directory does not exist: $BUNDLE_DIR"
BUNDLE_DIR="$(cd "$BUNDLE_DIR" && pwd)"
MANIFEST="$BUNDLE_DIR/manifest.json"
[ -f "$MANIFEST" ] || fail_unknown "bundle manifest missing: $MANIFEST"
jq empty "$MANIFEST" >/dev/null 2>&1 || fail_unknown "bundle manifest is not valid JSON: $MANIFEST"

PG_DSN="${LEGION_TEST_PG_DSN:-${DATABASE_URL:-}}"
[ -n "$PG_DSN" ] || fail_unknown "neither LEGION_TEST_PG_DSN nor DATABASE_URL is set"
DISPLAY_PG="$(pg_url_without_password "$PG_DSN")" || fail_unknown "Postgres DSN is invalid"

VERSIONS=("$NATS_SERVER_VERSION")
DEPLOYED_VERSION=""
DEPLOYED_SOURCE="none (--also-deployed-version not set)"
if [ "$ALSO_DEPLOYED_VERSION" = true ]; then
  resolved="$(ewh_resolve_deployed_version "$REPO_ROOT")" || fail_unknown "could not resolve deployed nats-server version"
  DEPLOYED_VERSION="${resolved%%	*}"
  DEPLOYED_SOURCE="${resolved#*	}"
  if [ "$DEPLOYED_VERSION" != "$NATS_SERVER_VERSION" ]; then
    VERSIONS+=("$DEPLOYED_VERSION")
  fi
fi

# Verify every required prebuilt binary digest against manifest.json before running anything.
broker_entry="$(ewh_verify_manifest_binary "$BUNDLE_DIR" "$MANIFEST" '.binaries.broker')" || fail_unknown "broker binary failed manifest verification"
BROKER_BIN="${broker_entry%%	*}"
BROKER_SHA="${broker_entry#*	}"

issuer_entry="$(ewh_verify_manifest_binary "$BUNDLE_DIR" "$MANIFEST" '.binaries["dev-oidc-issuer"]')" || fail_unknown "dev-oidc-issuer binary failed manifest verification"
ISSUER_BIN="${issuer_entry%%	*}"
ISSUER_SHA="${issuer_entry#*	}"

driver_entry="$(ewh_verify_manifest_binary "$BUNDLE_DIR" "$MANIFEST" '.binaries.holddriver')" || fail_unknown "holddriver binary failed manifest verification"
DRIVER_BIN="${driver_entry%%	*}"
DRIVER_SHA="${driver_entry#*	}"

FAULT_PATCH_SHA=""
FAULT_VARIANT_SHA=""
if [ -n "$FAULT" ]; then
  patch_file="$SCRIPT_DIR/envoy-writer-hold/faults/$FAULT.patch"
  [ -f "$patch_file" ] || fail_unknown "missing checked-in fault patch: $patch_file"
  actual_patch_sha="$(sha256sum "$patch_file" | cut -d' ' -f1)"
  manifest_patch_sha="$(jq -r --arg f "$FAULT" '.variants[$f].inputs.patch_sha256 // empty' "$MANIFEST")"
  [ -n "$manifest_patch_sha" ] || fail_unknown "manifest has no variant entry for fault $FAULT"
  if [ "$actual_patch_sha" != "$manifest_patch_sha" ]; then
    fail_unknown "fault $FAULT patch sha256 mismatch: checked-in=$actual_patch_sha manifest=$manifest_patch_sha"
  fi
  FAULT_PATCH_SHA="$actual_patch_sha"

  variant_entry="$(ewh_verify_manifest_binary "$BUNDLE_DIR" "$MANIFEST" ".variants[\"$FAULT\"]")" || fail_unknown "fault variant $FAULT failed manifest verification"
  variant_bin="${variant_entry%%	*}"
  FAULT_VARIANT_SHA="${variant_entry#*	}"
  target_bin="$(ewh_fault_target_binary "$FAULT")"
  case "$target_bin" in
    broker)
      BROKER_BIN="$variant_bin"
      BROKER_SHA="$FAULT_VARIANT_SHA"
      ;;
    holddriver)
      DRIVER_BIN="$variant_bin"
      DRIVER_SHA="$FAULT_VARIANT_SHA"
      ;;
    *)
      fail_unknown "unexpected fault target binary $target_bin"
      ;;
  esac
fi

declare -A NATS_BINS=()
declare -A NATS_SHAS=()
for ver in "${VERSIONS[@]}"; do
  nats_entry="$(ewh_verify_manifest_binary "$BUNDLE_DIR" "$MANIFEST" ".nats_servers[\"$ver\"]")" || fail_unknown "nats-server $ver binary missing or digest mismatch in bundle"
  NATS_BINS["$ver"]="${nats_entry%%	*}"
  NATS_SHAS["$ver"]="${nats_entry#*	}"
done

# The hooked nats-server of each required version, for the forced arrangements
# section. Its binary and its four checked-in inputs are verified against
# manifest.json before anything runs, and a mismatch is UNKNOWN. A version
# with no hooks in this checkout, or no available manifest entry, is UNKNOWN in
# that section, never a pass; the stock cases still run.
declare -A HOOKED_BINS=()
declare -A HOOKED_SHAS=()
declare -A HOOKED_INPUTS_DESC=()
declare -A HOOKED_MISSING=()
for ver in "${VERSIONS[@]}"; do
  if ! ewh_has_hooks "$REPO_ROOT" "$ver"; then
    HOOKED_MISSING["$ver"]="no hooks in this checkout: packages/envoy/internal/testnats/testdata/hooked/v$ver holds no server.patch and zz_measure_write.go"
    continue
  fi
  if [ "$(jq -r --arg v "$ver" '.hooked_nats_servers[$v].available // false' "$MANIFEST")" != "true" ]; then
    HOOKED_MISSING["$ver"]="manifest.json has no available hooked_nats_servers[\"$ver\"] entry"
    continue
  fi
  hooked_kind="$(jq -r --arg v "$ver" '.hooked_nats_servers[$v].kind // empty' "$MANIFEST")"
  hooked_upstream="$(jq -r --arg v "$ver" '.hooked_nats_servers[$v].upstream_version // empty' "$MANIFEST")"
  if [ "$hooked_kind" != "hooked" ] || [ "$hooked_upstream" != "$ver" ]; then
    fail_unknown "hooked_nats_servers[$ver] is not a hooked build of upstream nats-server $ver (kind=$hooked_kind upstream_version=$hooked_upstream)"
  fi
  hooked_entry="$(ewh_verify_manifest_binary "$BUNDLE_DIR" "$MANIFEST" ".hooked_nats_servers[\"$ver\"]")" || fail_unknown "hooked nats-server $ver binary missing or digest mismatch in bundle"
  HOOKED_BINS["$ver"]="${hooked_entry%%	*}"
  HOOKED_SHAS["$ver"]="${hooked_entry#*	}"
  hooked_desc=""
  for input in "${EWH_HOOKED_INPUTS[@]}"; do
    input_rel="$(ewh_hooked_input_path "$ver" "$input")"
    [ -f "$REPO_ROOT/$input_rel" ] || fail_unknown "missing checked-in hooked input $input_rel"
    input_sha="$(sha256sum "$REPO_ROOT/$input_rel" | cut -d' ' -f1)"
    recorded_sha="$(jq -r --arg v "$ver" --arg k "${input}_sha256" '.hooked_nats_servers[$v].inputs[$k] // empty' "$MANIFEST")"
    if [ "$input_sha" != "$recorded_sha" ]; then
      fail_unknown "hooked nats-server $ver input $input_rel sha256 mismatch: checked-in=$input_sha manifest=${recorded_sha:-missing}"
    fi
    hooked_desc+="${hooked_desc:+ }${input_rel##*/}_sha256=$input_sha"
  done
  HOOKED_INPUTS_DESC["$ver"]="$hooked_desc"
done

if [ -n "${ENVOY_WRITER_HOLD_EVIDENCE_DIR:-}" ]; then
  mkdir -p "$ENVOY_WRITER_HOLD_EVIDENCE_DIR"
  EVIDENCE_DIR="$(cd "$ENVOY_WRITER_HOLD_EVIDENCE_DIR" && pwd)"
else
  EVIDENCE_DIR="$(mktemp -d "${TMPDIR:-/tmp}/envoy-writer-hold.XXXXXX")"
fi

CANDIDATE_REV="$(jq -r '.source_revision // "unknown"' "$MANIFEST")"
CANDIDATE_MOD="$(jq -r '.vcs_modified // false' "$MANIFEST")"

echo "envoy-writer-hold: candidate_revision=$CANDIDATE_REV modified=$CANDIDATE_MOD"
echo "envoy-writer-hold: bundle_dir=$BUNDLE_DIR evidence_dir=$EVIDENCE_DIR postgres=$DISPLAY_PG"
echo "envoy-writer-hold: deployed_version_source=$DEPLOYED_SOURCE"
echo "envoy-writer-hold: required_versions=${VERSIONS[*]}"
echo "envoy-writer-hold: binary broker=$BROKER_BIN sha256=$BROKER_SHA"
echo "envoy-writer-hold: binary dev-oidc-issuer=$ISSUER_BIN sha256=$ISSUER_SHA"
echo "envoy-writer-hold: binary holddriver=$DRIVER_BIN sha256=$DRIVER_SHA"
for ver in "${VERSIONS[@]}"; do
  echo "envoy-writer-hold: binary nats-server-$ver=${NATS_BINS[$ver]} sha256=${NATS_SHAS[$ver]}"
done
for ver in "${VERSIONS[@]}"; do
  if [ -n "${HOOKED_BINS[$ver]+x}" ]; then
    echo "envoy-writer-hold: binary nats-server-hooked-$ver=${HOOKED_BINS[$ver]} sha256=${HOOKED_SHAS[$ver]} kind=hooked (not upstream) upstream_version=$ver ${HOOKED_INPUTS_DESC[$ver]}"
  else
    echo "envoy-writer-hold: binary nats-server-hooked-$ver=unavailable kind=hooked upstream_version=$ver (${HOOKED_MISSING[$ver]})"
  fi
done
if [ -n "$FAULT" ]; then
  echo "envoy-writer-hold: fault=$FAULT patch_sha256=$FAULT_PATCH_SHA variant_sha256=$FAULT_VARIANT_SHA"
fi

# Run every requested case on every distinct required version without stopping
# early on a failed case.
declare -A case_status=()
declare -A case_assertion=()
declare -A case_engaged=()
driver_printed=false

for ver in "${VERSIONS[@]}"; do
  echo "version $ver:"
  for c in "${REQUESTED_CASES[@]}"; do
    case_work="$EVIDENCE_DIR/work-$ver-$c"
    mkdir -p "$case_work"
    json_out="$EVIDENCE_DIR/case-$ver-$c.json"
    stderr_log="$EVIDENCE_DIR/case-$ver-$c.stderr"

    cmd=("$DRIVER_BIN"
      --case "$c"
      --nats-bin "${NATS_BINS[$ver]}"
      --nats-version "$ver"
      --broker-bin "$BROKER_BIN"
      --issuer-bin "$ISSUER_BIN"
      --work-dir "$case_work"
      --json-out "$json_out"
    )
    if [ -n "$FAULT" ]; then
      cmd+=(--fault "$FAULT")
    fi

    driver_rc=0
    "${cmd[@]}" 2>"$stderr_log" || driver_rc=$?

    status="UNKNOWN"
    assertion=""
    detail="driver exited $driver_rc without valid JSON report"
    engaged="false"
    if [ -f "$json_out" ] && jq empty "$json_out" >/dev/null 2>&1; then
      status="$(jq -r '.status // "UNKNOWN"' "$json_out")"
      assertion="$(jq -r '.assertion // ""' "$json_out")"
      detail="$(jq -r '.detail // ""' "$json_out")"
      engaged="$(jq -r '.fault_engaged // false' "$json_out")"
      if [ "$driver_printed" = false ]; then
        drv_path="$(jq -r '.driver_path // ""' "$json_out")"
        drv_rev="$(jq -r '.driver_revision // ""' "$json_out")"
        echo "envoy-writer-hold: driver_path=$drv_path driver_revision=$drv_rev"
        driver_printed=true
      fi
      servers_desc="$(jq -r '[(.servers // [])[] | "\(.name)(id=\(.server_id),ver=\(.version),gen=\(.generations))"] | join(", ")' "$json_out")"
      replicas_desc="$(jq -r '[(.auth_replicas // [])[] | "\(.name)(\(.identity),hold_read=\(.hold_read))"] | join(", ")' "$json_out")"
      echo "  case $c [version=$ver]: status=$status${assertion:+ assertion=$assertion} servers=[$servers_desc] replicas=[$replicas_desc]"
    else
      echo "  case $c [version=$ver]: status=UNKNOWN detail=$detail"
    fi
    if [ -n "$FAULT" ] && grep -qF "FAULT $FAULT engaged" "$stderr_log" 2>/dev/null; then
      engaged="true"
    fi

    key="${ver}:${c}"
    case_status["$key"]="$status"
    case_assertion["$key"]="$assertion"
    case_engaged["$key"]="$engaged"
  done
done

# Judge stock cases: exact 13-case set once per required version; missing,
# duplicate, skipped, or UNKNOWN cases are never a pass.
missing_required_cases=()
for req in "${EWH_ALL_CASES[@]}"; do
  if [ -z "${seen_cases[$req]+x}" ]; then
    missing_required_cases+=("$req")
  fi
done

stock_unknown=0
stock_fail=0
fault_control_failed=0
fault_engaged_any=false

for ver in "${VERSIONS[@]}"; do
  for c in "${REQUESTED_CASES[@]}"; do
    key="${ver}:${c}"
    st="${case_status[$key]:-UNKNOWN}"
    [ "${case_engaged[$key]:-false}" = "true" ] && fault_engaged_any=true
    # Under skip-stream-barrier the stock queued-work result is recorded and
    # decides nothing: the stock arrangement cannot force the race, and the
    # forced arrangements section judges that fault.
    if [ "$FAULT" = "skip-stream-barrier" ] && [ "$c" = "queued-work" ]; then
      continue
    fi
    case "$st" in
      PASS) ;;
      FAIL) stock_fail=$((stock_fail + 1)) ;;
      *) stock_unknown=$((stock_unknown + 1)) ;;
    esac
  done

  if [ -n "$FAULT" ] && [ "$FAULT" != "skip-stream-barrier" ]; then
    while IFS= read -r pair; do
      [ -n "$pair" ] || continue
      req_case="${pair%%:*}"
      req_assert="${pair#*:}"
      key="${ver}:${req_case}"
      got_st="${case_status[$key]:-MISSING}"
      got_assert="${case_assertion[$key]:-}"
      if [ "$got_st" != "FAIL" ] || [ "$got_assert" != "$req_assert" ]; then
        echo "envoy-writer-hold: fault $FAULT control miss on $ver: wanted ($req_case, FAIL/$req_assert), got ($got_st/$got_assert)" >&2
        fault_control_failed=$((fault_control_failed + 1))
      fi
    done < <(ewh_fault_required_pairs "$FAULT")
  fi
done

# The forced arrangements: the hooked queued-work arrangement on each required
# version, inside this run and under its --fault, with this run's broker,
# issuer and driver binaries (a fault's variant included). It is reported here,
# never as a case.
echo "forced arrangements:"
forced_unknown=0
forced_fail=0
for ver in "${VERSIONS[@]}"; do
  label="queued-work-hooked [version=$ver${FAULT:+ fault=$FAULT}]"
  if [ -z "${HOOKED_BINS[$ver]+x}" ]; then
    echo "  $label: UNKNOWN (${HOOKED_MISSING[$ver]}; absence is never a pass)"
    forced_unknown=$((forced_unknown + 1))
    continue
  fi
  # A short work directory: each hooked server's control socket path, under
  # it, must fit a Unix socket address.
  hooked_work="$EVIDENCE_DIR/hk-$ver"
  mkdir -p "$hooked_work"
  json_out="$EVIDENCE_DIR/forced-$ver-queued-work-hooked.json"
  stderr_log="$EVIDENCE_DIR/forced-$ver-queued-work-hooked.stderr"
  cmd=("$DRIVER_BIN"
    --hooked-queued-work
    --hooked-nats-bin "${HOOKED_BINS[$ver]}"
    --nats-version "$ver"
    --broker-bin "$BROKER_BIN"
    --issuer-bin "$ISSUER_BIN"
    --work-dir "$hooked_work"
    --json-out "$json_out"
  )
  if [ -n "$FAULT" ]; then
    cmd+=(--fault "$FAULT")
  fi
  driver_rc=0
  "${cmd[@]}" 2>"$stderr_log" || driver_rc=$?

  hooked_status="UNKNOWN"
  hooked_assertion=""
  hooked_failure=""
  hooked_detail="driver exited $driver_rc without valid JSON report"
  hooked_engaged="false"
  hooked_valid=false
  if [ -f "$json_out" ] && jq empty "$json_out" >/dev/null 2>&1; then
    hooked_valid=true
    hooked_status="$(jq -r '.status // "UNKNOWN"' "$json_out")"
    hooked_assertion="$(jq -r '.assertion // ""' "$json_out")"
    hooked_failure="$(jq -r '.hooked.failure_kind // ""' "$json_out")"
    hooked_detail="$(jq -r '.detail // ""' "$json_out")"
    hooked_engaged="$(jq -r '.fault_engaged // false' "$json_out")"
  fi
  if [ -n "$FAULT" ] && grep -qF "FAULT $FAULT engaged" "$stderr_log" 2>/dev/null; then
    hooked_engaged="true"
  fi
  judged="$(ewh_judge_hooked_queued_work "$FAULT" "$hooked_status" "$hooked_assertion" "$hooked_failure" "$hooked_engaged")"
  echo "  $label: status=$hooked_status${hooked_assertion:+ assertion=$hooked_assertion}${hooked_failure:+ failure_kind=$hooked_failure} judged=$judged${FAULT:+ fault_engaged=$hooked_engaged}"
  echo "    nats-server: kind=hooked (not upstream) path=${HOOKED_BINS[$ver]} sha256=${HOOKED_SHAS[$ver]} upstream_version=$ver"
  echo "    inputs: ${HOOKED_INPUTS_DESC[$ver]}"
  if [ "$hooked_valid" = true ]; then
    echo "    hold: $(jq -r '.hooked | "hold=\(.hold_id // "") phase=\(.hold_phase // "") generations=\(.generations // {} | tojson) leader=\(.leader // "")"' "$json_out")"
    echo "    parked (the hook's own observation): $(jq -r 'if .hooked.parked then (.hooked.parked | "point=\(.point) server=\(.server) stream=\(.stream) subject=\(.subject) seq=\(.seq) recovering=\(.recovering) at=\(.at)") else "none" end' "$json_out")"
    echo "    read began: $(jq -r '.hooked | "leader=\(.leader_at_read_start // "") parked=\(.parked_at_read_start) unbarriered_read_while_parked=\(.unbarriered_read_while_parked // "")"' "$json_out")"
    echo "    barrier: $(jq -r '.hooked | "publishes=\((.barrier_publishes // []) | length) applied_while_parked=\(.barrier_applies_while_parked) read_returned_while_parked=\(.read_returned_while_parked) applied_after_release=\([(.barrier_applies // [])[] | .seq] | tojson)"' "$json_out")"
    echo "    callback read: $(jq -r '.hooked | "\(.callback_read // "none") read_bucket=\(.read_bucket_result // "")"' "$json_out")"
    echo "    stored: $(jq -r '.hooked | "value=\(.stored_value // "") seq=\(.stored_seq // 0) write_ack=\(.write_ack // "")"' "$json_out")"
  fi
  echo "    detail: $hooked_detail"
  case "$judged" in
    pass | recorded) ;;
    fail) forced_fail=$((forced_fail + 1)) ;;
    *) forced_unknown=$((forced_unknown + 1)) ;;
  esac
done

final_exit=0
if [ "${#missing_required_cases[@]}" -gt 0 ]; then
  verdict_label="UNKNOWN"
  verdict_detail="missing required cases: ${missing_required_cases[*]}"
  final_exit=3
elif [ "$stock_unknown" -gt 0 ]; then
  verdict_label="UNKNOWN"
  verdict_detail="$stock_unknown case(s) returned UNKNOWN; evidence=$EVIDENCE_DIR"
  final_exit=3
elif [ -z "$FAULT" ]; then
  # The check passes only when all thirteen stock cases and the hooked
  # queued-work baseline pass on each required version.
  if [ "$stock_fail" -gt 0 ]; then
    verdict_label="FAIL"
    verdict_detail="$stock_fail stock case(s) failed; evidence=$EVIDENCE_DIR"
    final_exit=1
  elif [ "$forced_unknown" -gt 0 ]; then
    verdict_label="UNKNOWN"
    verdict_detail="all 13 stock cases passed on ${VERSIONS[*]}, but the hooked queued-work baseline is UNKNOWN on $forced_unknown version(s); evidence=$EVIDENCE_DIR"
    final_exit=3
  elif [ "$forced_fail" -gt 0 ]; then
    verdict_label="FAIL"
    verdict_detail="the hooked queued-work baseline failed on $forced_fail version(s); evidence=$EVIDENCE_DIR"
    final_exit=1
  else
    verdict_detail="all 13 stock cases and the hooked queued-work baseline passed on ${VERSIONS[*]}; evidence=$EVIDENCE_DIR"
    final_exit=0
  fi
elif [ "$FAULT" = "skip-stream-barrier" ]; then
  # Judged in the forced arrangements: the hooked control must fail the
  # queued-work assertion by a stale read on each required version. The stock
  # queued-work result is recorded and decides nothing.
  if [ "$forced_unknown" -gt 0 ]; then
    verdict_label="UNKNOWN"
    verdict_detail="fault skip-stream-barrier: the hooked queued-work control is UNKNOWN on $forced_unknown version(s); evidence=$EVIDENCE_DIR"
    final_exit=3
  elif [ "$forced_fail" -gt 0 ]; then
    verdict_label="FAIL"
    verdict_detail="fault skip-stream-barrier: the hooked queued-work control did not fail queued-work by a stale read on $forced_fail version(s); evidence=$EVIDENCE_DIR"
    final_exit=1
  else
    verdict_detail="fault skip-stream-barrier control passed: the hooked queued-work arrangement failed queued-work by a stale read on ${VERSIONS[*]}; evidence=$EVIDENCE_DIR"
    final_exit=0
  fi
else
  # The fault's required stock cases decide; the hooked arrangement's result is
  # recorded, and only its absence leaves the run UNKNOWN.
  if [ "$forced_unknown" -gt 0 ]; then
    verdict_label="UNKNOWN"
    verdict_detail="fault $FAULT: the hooked queued-work arrangement could not run on $forced_unknown version(s); evidence=$EVIDENCE_DIR"
    final_exit=3
  elif [ "$fault_engaged_any" != "true" ]; then
    verdict_label="UNKNOWN"
    verdict_detail="fault $FAULT did not emit 'FAULT $FAULT engaged'; evidence=$EVIDENCE_DIR"
    final_exit=3
  elif [ "$fault_control_failed" -gt 0 ]; then
    verdict_label="FAIL"
    verdict_detail="fault $FAULT missed $fault_control_failed required (case, assertion) failure(s); evidence=$EVIDENCE_DIR"
    final_exit=1
  else
    verdict_detail="fault $FAULT control passed (all required assertions failed, 0 UNKNOWN) on ${VERSIONS[*]}; evidence=$EVIDENCE_DIR"
    final_exit=0
  fi
fi

if [ "$final_exit" -ne 0 ]; then
  exit "$final_exit"
fi
run_end
