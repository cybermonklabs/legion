#!/usr/bin/env bash
set -uo pipefail

DRIVER_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
JOB_DIR=${JOB_DIR:-/work/job}

usage() {
  cat <<'EOF'
usage: corpus-proof.sh [--help | --check-inputs]

Required environment:
  RUN_ID                  Output prefix under gs://<bucket>/out/infra/infra-7290/<RUN_ID>/
  PROOF_MODE              caller-cost | search-prerequisite
  TEMPLATE_SNAPSHOT       "<object> <generation> <sha256>" from completed copy-86f1deae producer
  DEPLOYED_RELEASE        Full 40-hex commit for original read-back deployed OpenAPI schemas
  INPUTS                  Exact five copy86.inputs lines (shapes, writes, skeletons, links-read, counted-relations)
  PROOF_BASE              Full 40-hex base commit (86f1deaeeefb2fe0d5c6b66d9ef27ec652a7fa53)
  PROOF_MEASURE           Full 40-hex measuring commit (3176f7a37bd36ab21b62a5e5eab02ee933375a4f)

Mode-specific required environment:
  caller-cost:
    CALLER_HEAD           Full 40-hex actual caller commit
    Optional pinned reuse (all four or none):
      BASE_CLI_PIN        "<object> <generation> <sha256>"
      HEAD_CLI_PIN        "<object> <generation> <sha256>"
      CLI_MANIFEST_PIN    "<object> <generation> <sha256>"
      CLI_PROVENANCE_PIN  "<object> <generation> <sha256>" tar.gz of commands/metafiles/builds/manifest.json
  search-prerequisite:
    COUNT_HEAD            Full 40-hex actual final count commit

Forbidden producer/limits-part overrides (must be unset):
  SNAPSHOT_TEMPLATE STOP_AFTER LIMITS_PART LIMITS_PHASES STATEMENT_CAPTURE COVERAGE_ONLY HEAD_LOAD_ONLY
EOF
}

die_usage() {
  echo "corpus-proof.sh: $*" >&2
  exit 2
}

validate_inputs() {
  local v obj gen sha
  for v in SNAPSHOT_TEMPLATE STOP_AFTER LIMITS_PART LIMITS_PHASES STATEMENT_CAPTURE COVERAGE_ONLY HEAD_LOAD_ONLY; do
    [ -z "${!v:-}" ] || die_usage "$v must be unset in corpus-proof.sh"
  done
  [ -n "${RUN_ID:-}" ] || die_usage "RUN_ID is required"
  case "${PROOF_MODE:-}" in
    caller-cost | search-prerequisite) ;;
    *) die_usage "PROOF_MODE must be caller-cost or search-prerequisite" ;;
  esac
  [[ ${PROOF_BASE:-} =~ ^[0-9a-f]{40}$ ]] || die_usage "PROOF_BASE must be a full 40-hex commit"
  [[ ${PROOF_MEASURE:-} =~ ^[0-9a-f]{40}$ ]] || die_usage "PROOF_MEASURE must be a full 40-hex commit"
  [[ ${DEPLOYED_RELEASE:-} =~ ^[0-9a-f]{40}$ ]] || die_usage "DEPLOYED_RELEASE must be a full 40-hex commit"
  [ "$PROOF_BASE" = 86f1deaeeefb2fe0d5c6b66d9ef27ec652a7fa53 ] || die_usage "PROOF_BASE differs from the approved copy86 base"
  [ "$PROOF_MEASURE" = 3176f7a37bd36ab21b62a5e5eab02ee933375a4f ] || die_usage "PROOF_MEASURE differs from the approved base-only instrument"
  [ -n "${TEMPLATE_SNAPSHOT:-}" ] || die_usage "TEMPLATE_SNAPSHOT is required (never default old B3)"
  read -r obj gen sha <<< "$TEMPLATE_SNAPSHOT"
  [[ -n $obj && $gen =~ ^[0-9]+$ && $sha =~ ^[0-9a-f]{64}$ ]] || die_usage "TEMPLATE_SNAPSHOT must be '<object> <generation> <sha256>'"
  [ -n "${INPUTS:-}" ] || die_usage "INPUTS is required"
  printf '%s\n' "$INPUTS" | python3 "$DRIVER_DIR/proof.py" validate-inputs > /dev/null ||
    die_usage "INPUTS must preserve all five copy86 corpus hashes"
  if [ "$PROOF_MODE" = caller-cost ]; then
    [[ ${CALLER_HEAD:-} =~ ^[0-9a-f]{40}$ ]] || die_usage "CALLER_HEAD must be a full 40-hex commit"
    local pins=0
    for v in BASE_CLI_PIN HEAD_CLI_PIN CLI_MANIFEST_PIN CLI_PROVENANCE_PIN; do
      if [ -n "${!v:-}" ]; then
        pins=$((pins + 1))
        read -r obj gen sha <<< "${!v}"
        [[ -n $obj && $gen =~ ^[0-9]+$ && $sha =~ ^[0-9a-f]{64}$ ]] || die_usage "$v must be '<object> <generation> <sha256>'"
      fi
    done
    [ "$pins" -eq 0 ] || [ "$pins" -eq 4 ] || die_usage "set all four CLI reuse pins or none"
  else
    [[ ${COUNT_HEAD:-} =~ ^[0-9a-f]{40}$ ]] || die_usage "COUNT_HEAD must be a full 40-hex commit"
  fi
}

case "${1:-}" in
  --help | -h) usage; exit 0 ;;
  --check-inputs) validate_inputs; echo "corpus-proof.sh: inputs valid for PROOF_MODE=$PROOF_MODE"; exit 0 ;;
  "") ;;
  *) die_usage "unexpected argument: $1 (see --help)" ;;
esac

validate_inputs
for req in lib.sh kept-settle.sh copy.sh run.sh; do
  [ -r "$JOB_DIR/$req" ] || die_usage "missing frozen script $JOB_DIR/$req"
done
(cd "$JOB_DIR" && sha256sum --check --strict "$DRIVER_DIR/frozen.sha256") ||
  die_usage "frozen source bytes differ from the inspected restore helper files"

# shellcheck source=/dev/null
source "$JOB_DIR/lib.sh"
# shellcheck source=/dev/null
source "$JOB_DIR/kept-settle.sh"
# shellcheck source=/dev/null
source "$JOB_DIR/copy.sh"
here=$JOB_DIR

# The existing script tests extract these definitions because sourcing run.sh executes its phases.
for fn in v1same_subids_say template_gates backlink_count_table backlink_fill_read wait_backlink_fill; do
  def=$(awk -v n="$fn() {" '!on && index($0, n) == 1 { print; if ($0 ~ /[{]$/) { on = 1; next } exit } on { print; if ($0 == "}") exit }' "$JOB_DIR/run.sh")
  [ -n "$def" ] || fail "missing frozen function $fn in $JOB_DIR/run.sh"
  eval "$def"
done

BASE=$PROOF_BASE
MEASURE=$PROOF_MEASURE
SHAPES=$IN/shapes.json
WRITES=$IN/writes.json
SKELETONS=$IN/skeletons.json
LINKS_READ=$IN/links-read.jsonl
TARGETS=$IN/targets.json
RNG_SEED=20261203
KEPT_SETTLE_SECONDS=600
export LOADTEST_DISPATCH_HEALTHZ_SECONDS=10800

on_exit() {
  local status=$?
  phase_end "exit=$status" || { [ "$status" != 0 ] || status=1; }
  [ ! -f "$LOADTEST_ROOT/stack.json" ] || stack stop > /dev/null 2>&1 || { [ "$status" != 0 ] || status=1; }
  trap - EXIT
  exit "$status"
}
trap on_exit EXIT

install_pinned_bun() {
  local checkout=$1 row machine dest=/work/home/.bun/bin/bun
  machine=$(uname -m)
  case "$machine" in
    x86_64)
      if grep -q avx2 /proc/cpuinfo 2> /dev/null; then row=bun-linux-x64; else row=bun-linux-x64-baseline; fi ;;
    aarch64 | arm64) row=bun-linux-aarch64 ;;
    *) fail "unsupported architecture for pinned Bun: $machine" ;;
  esac
  mkdir -p /work/home/.bun/bin
  (
    set -uo pipefail
    # shellcheck source=/dev/null
    source "$checkout/.github/scripts/ci-tools.sh"
    CI_TOOLS_MANIFEST="$checkout/.github/ci-tools.yaml" ci_tools_fetch_fallback "$row" "$dest" || exit $?
    chmod 0755 "$dest" || exit $?
    [ "$("$dest" --version)" = "$(tr -d '[:space:]' < "$checkout/.bun-version")" ] ||
      fail "installed Bun version differs from the caller checkout"
    ln -sfn "$dest" /work/home/.bun/bin/bunx || exit $?
  ) || fail "install pinned Bun ($row) from $checkout"
  export PATH="/work/home/.bun/bin:$PATH"
  say "BUN version=$("$dest" --version) sha256=$(sha256sum "$dest" | cut -d' ' -f1) row=$row"
}

build_cli_bundle() {
  local label=$1 commit=$2 out_dir=$3 meta=$4 src=/work/cli-src/$1
  rm -rf "$src" && mkdir -p "$src" "$out_dir"
  git -C "$SRC" archive "$commit" | tar -x -C "$src" || fail "archive $commit for CLI $label"
  printf 'git archive %s\nbun install --frozen-lockfile --ignore-scripts\nbun packages/contracts/scripts/gen-api.ts\nbash packages/envoy-client/scripts/build-dispatch-cli.sh %s %s\n' \
    "$commit" "$out_dir" "$meta" > "$PHASE_DIR/cli-build-$label.commands"
  (
    cd "$src" &&
    bun install --frozen-lockfile --ignore-scripts &&
    bun packages/contracts/scripts/gen-api.ts &&
    bash "$src/packages/envoy-client/scripts/build-dispatch-cli.sh" "$out_dir" "$meta"
  ) > "$PHASE_DIR/cli-build-$label.log" 2>&1 || { tail -n 60 "$PHASE_DIR/cli-build-$label.log"; fail "build CLI $label at $commit"; }
  mv -f "$out_dir/dispatch.js" "$out_dir/$label-dispatch.js"
  say "CLI-BUILT $label commit=$commit sha256=$(sha256sum "$out_dir/$label-dispatch.js" | cut -d' ' -f1)"
}

prepare_cli_bundles() {
  local cli_dir=/work/cli-bundles obj gen sha
  mkdir -p "$cli_dir"
  local caller_export=/work/caller-tools
  rm -rf "$caller_export" && mkdir -p "$caller_export"
  git -C "$SRC" archive "$CALLER_HEAD" .github .bun-version | tar -x -C "$caller_export" ||
    fail "export pinned Bun config from $CALLER_HEAD"
  install_pinned_bun "$caller_export"
  if [ -n "${CLI_MANIFEST_PIN:-}" ]; then
    read -r obj gen sha <<< "$CLI_MANIFEST_PIN"
    stage_in cli-manifest.json "$obj" "$gen" "$sha"
    local m_base m_head m_base_sha m_head_sha
    m_base=$(jq -r .base_commit "$IN/cli-manifest.json")
    m_head=$(jq -r .head_commit "$IN/cli-manifest.json")
    m_base_sha=$(jq -r .base_sha256 "$IN/cli-manifest.json")
    m_head_sha=$(jq -r .head_sha256 "$IN/cli-manifest.json")
    if [ "$m_base" = "$BASE" ] && [ "$m_head" = "$CALLER_HEAD" ]; then
      read -r obj gen sha <<< "$CLI_PROVENANCE_PIN"
      stage_in cli-provenance.tar.gz "$obj" "$gen" "$sha"
      mkdir -p "$PHASE_DIR/cli-provenance"
      tar -xzf "$IN/cli-provenance.tar.gz" -C "$PHASE_DIR/cli-provenance" || fail "unpack CLI provenance"
      python3 "$DRIVER_DIR/proof.py" validate-cli-provenance --root "$PHASE_DIR/cli-provenance" \
        --base "$BASE" --head "$CALLER_HEAD" --base-sha "$m_base_sha" --head-sha "$m_head_sha" ||
        fail "retained CLI source/hash provenance does not qualify"
      read -r obj gen sha <<< "$BASE_CLI_PIN"
      [ "$sha" = "$m_base_sha" ] || fail "BASE_CLI_PIN sha256 $sha != manifest base_sha256 $m_base_sha"
      stage_in base-dispatch.js "$obj" "$gen" "$sha"
      read -r obj gen sha <<< "$HEAD_CLI_PIN"
      [ "$sha" = "$m_head_sha" ] || fail "HEAD_CLI_PIN sha256 $sha != manifest head_sha256 $m_head_sha"
      stage_in head-dispatch.js "$obj" "$gen" "$sha"
      cp -f "$IN/base-dispatch.js" "$cli_dir/base-dispatch.js"
      cp -f "$IN/head-dispatch.js" "$cli_dir/head-dispatch.js"
      cp -f "$IN/cli-manifest.json" "$PHASE_DIR/cli-manifest.json"
      cp -f "$cli_dir/base-dispatch.js" "$PHASE_DIR/base-dispatch.js" &&
        cp -f "$cli_dir/head-dispatch.js" "$PHASE_DIR/head-dispatch.js" || fail "retain reused CLI bytes"
      say "CLI-REUSED base=$BASE head=$CALLER_HEAD base_sha256=$m_base_sha head_sha256=$m_head_sha"
      BASE_CLI=$cli_dir/base-dispatch.js
      HEAD_CLI=$cli_dir/head-dispatch.js
      return 0
    fi
    fail "CLI reuse source mismatch: manifest=($m_base,$m_head), actual=($BASE,$CALLER_HEAD). Omit reuse pins to build actual commits."
  fi
  build_cli_bundle base "$BASE" "$cli_dir" "$PHASE_DIR/base-cli-metafile.json"
  build_cli_bundle head "$CALLER_HEAD" "$cli_dir" "$PHASE_DIR/head-cli-metafile.json"
  jq -n --arg bc "$BASE" --arg hc "$CALLER_HEAD" \
    --arg bs "$(sha256sum "$cli_dir/base-dispatch.js" | cut -d' ' -f1)" \
    --arg hs "$(sha256sum "$cli_dir/head-dispatch.js" | cut -d' ' -f1)" \
    '{base_commit:$bc, head_commit:$hc, base_cli:"base-dispatch.js", head_cli:"head-dispatch.js", base_sha256:$bs, head_sha256:$hs}' \
    > "$PHASE_DIR/cli-manifest.json"
  cp -f "$cli_dir/base-dispatch.js" "$PHASE_DIR/base-dispatch.js" &&
    cp -f "$cli_dir/head-dispatch.js" "$PHASE_DIR/head-dispatch.js" || fail "retain rebuilt CLI bytes"
  BASE_CLI=$cli_dir/base-dispatch.js
  HEAD_CLI=$cli_dir/head-dispatch.js
}

prjc_counts_json() {
  local selected_id=$1
  q dispatch "select json_build_object(
    'artifacts', (select count(*) from public.artifacts),
    'versions', (select count(*) from public.artifact_versions),
    'prjc_artifacts', (select count(*) from public.artifacts where project_key = 'PRJC' and issue_key is null and session_id is null),
    'prjc_versions', (select count(*) from public.artifact_versions v join public.artifacts a on a.id = v.artifact_id where a.project_key = 'PRJC' and a.issue_key is null and a.session_id is null),
    'selected_versions', (select count(*) from public.artifact_versions where artifact_id = '$selected_id'::uuid)
  )::text" || fail "read PRJC counts"
}

live_prjc_docs_json() {
  q dispatch "select coalesce(json_agg(json_build_object(
    'id', a.id::text,
    'kind', a.kind,
    'slug', a.slug,
    'name', a.name,
    'retired', exists (select 1 from public.artifact_retirements r where r.artifact_id = a.id),
    'deleted', exists (select 1 from public.artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null),
    'versions', (select count(*) from public.artifact_versions v where v.artifact_id = a.id)
  ) order by a.name, a.id), '[]'::json)::text
  from public.artifacts a
  where a.project_key = 'PRJC' and a.issue_key is null and a.session_id is null" ||
    fail "read live PRJC documents"
}

corpus_counts_json() {
  q dispatch "select json_build_object(
    'schema', (select max(version) from schema_migrations),
    'issues', (select count(*) from public.issues),
    'artifacts', (select count(*) from public.artifacts),
    'versions', (select count(*) from public.artifact_versions),
    'embeddings', (select count(*) from public.embeddings),
    'non_null_vectors', (select count(*) from public.embeddings where embedding is not null)
  )::text" || fail "read disposable corpus counts"
}
say "CORPUS captured-before-decisions-conversion: scratch proof mode=$PROOF_MODE (M=$MEASURE is base-only; proof binaries built independently)"
phase_begin builds
cp -f "$DRIVER_DIR/"{corpus-proof.sh,proof.py,run-cli.mjs,frozen.sha256} "$PHASE_DIR/" || fail "retain proof source"
printf '%s\n' "$INPUTS" > "$PHASE_DIR/input-pins.txt"
printf '%s\n' "$TEMPLATE_SNAPSHOT" > "$PHASE_DIR/snapshot-pin.txt"
printf 'base=%s\nmeasure=%s\ncaller_head=%s\ncount_head=%s\ndeployed_release=%s\n' \
  "$BASE" "$MEASURE" "${CALLER_HEAD:-not-used}" "${COUNT_HEAD:-not-used}" "$DEPLOYED_RELEASE" > "$PHASE_DIR/source-identities.txt"
stage_inputs
checkout "$BASE" "$BASE" "$MEASURE"
quiet_diff "$BASE" "$MEASURE" "$PHASE_DIR/quiet-diff"
for f in "$SHAPES" "$WRITES" "$SKELETONS" "$LINKS_READ" "$COUNTED_RELATIONS"; do
  [ -s "$f" ] || fail "required staged input missing or empty: $f"
done
[ ! -e "$IN/workload.json" ] || fail "workload.json must not be staged; preserve copy_key_check identity"
copy_mode_check
WORKLOAD=$SRC/packages/envoy/loadtest/issue-reads-workload.json
[ -s "$WORKLOAD" ] || fail "missing M workload at $WORKLOAD"
say "WORKLOAD $WORKLOAD sha256=$(sha256sum "$WORKLOAD" | cut -d' ' -f1)"
build_binary base "$BASE"
say "BUILT loadgen from $MEASURE: sha256=$(sha256sum "$BIN/loadgen" | cut -d' ' -f1)"
statement_modules
preload_statements

git -C "$SRC" fetch -q --depth 1 https://github.com/cybermonklabs/legion "$DEPLOYED_RELEASE" || fail "fetch DEPLOYED_RELEASE $DEPLOYED_RELEASE"
for doc in dispatch-openapi dispatch-openapi-v2; do
  git -C "$SRC" show "$DEPLOYED_RELEASE:packages/contracts/schemas/$doc.json" > "$IN/deployed-$doc.json" ||
    fail "read deployed schema $doc.json at $DEPLOYED_RELEASE"
done
"$BIN/dispatch-base" openapi --version 1 --out "$IN/base-dispatch-openapi.json" || fail "base v1 OpenAPI"
"$BIN/dispatch-base" openapi --version 2 --out "$IN/base-dispatch-openapi-v2.json" || fail "base v2 OpenAPI"

if [ "$PROOF_MODE" = caller-cost ]; then
  git -C "$SRC" fetch -q --depth 1 https://github.com/cybermonklabs/legion "$CALLER_HEAD" || fail "fetch CALLER_HEAD $CALLER_HEAD"
  build_binary caller "$CALLER_HEAD"
  prepare_cli_bundles
else
  git -C "$SRC" fetch -q --depth 1 https://github.com/cybermonklabs/legion "$COUNT_HEAD" || fail "fetch COUNT_HEAD $COUNT_HEAD"
  build_binary count "$COUNT_HEAD"
  rm -rf /work/count && mkdir -p /work/count
  git -C "$SRC" archive "$COUNT_HEAD" | tar -x -C /work/count || fail "export COUNT_HEAD $COUNT_HEAD"
  (
    cd /work/count/packages/envoy &&
    GOWORK=off GOTOOLCHAIN=local go test -c -o "$BIN/corpus-search.test" ./internal/dispatch/api
  ) > "$PHASE_DIR/build-native-search.log" 2>&1 ||
    { tail -n 60 "$PHASE_DIR/build-native-search.log"; fail "compile native corpus-search.test at $COUNT_HEAD"; }
  cp -f "$BIN/corpus-search.test" "$PHASE_DIR/corpus-search.test" || fail "retain exact native test binary"
  sha256sum /work/count/packages/envoy/internal/dispatch/api/search_reads_corpus_test.go \
    > "$PHASE_DIR/native-search-source.sha256" || fail "retain actual native test source identity"
  printf 'git archive %s\nGOWORK=off GOTOOLCHAIN=local go test -c -o /work/lt/bin/corpus-search.test ./internal/dispatch/api\n' \
    "$COUNT_HEAD" > "$PHASE_DIR/build-native-search.commands"
  jq -n --arg commit "$COUNT_HEAD" \
    --arg tree "$(git -C "$SRC" rev-parse "$COUNT_HEAD^{tree}")" \
    --arg binary_sha256 "$(sha256sum "$BIN/corpus-search.test" | cut -d' ' -f1)" \
    '{count_head:$commit, tree:$tree, test_binary:"/work/lt/bin/corpus-search.test", test_binary_sha256:$binary_sha256}' \
    > "$PHASE_DIR/native-search-binary.json"
  say "BUILT corpus-search.test $(cat "$PHASE_DIR/native-search-binary.json")"
fi
verdict builds PASS "mode=$PROOF_MODE base=$BASE measure=$MEASURE"
phase_end

phase_begin template
printf 'DISPATCH_TEST_HOOKS=1\nDISPATCH_TEST_HOLD_DECISIONS_STEP=1\n' > "$DISPATCH_ENV_BASE"
export LOADTEST_DISPATCH_ENV=$DISPATCH_ENV_BASE
stack start > "$PHASE_DIR/start.log" 2>&1 || { tail -n 40 "$PHASE_DIR/start.log"; fail "stack.sh start"; }
if [ "$(q postgres 'show pg_stat_statements.max')" != 10000 ]; then
  { stack stop postgres && stack start; } >> "$PHASE_DIR/start.log" 2>&1 || { tail -n 40 "$PHASE_DIR/start.log"; fail "restart Postgres for pg_stat_statements.max=10000"; }
fi
[ "$(q postgres 'show pg_stat_statements.max')" = 10000 ] || fail "Postgres pg_stat_statements.max != 10000"
say "POSTGRES $(q postgres 'select version()'); shared_preload_libraries=$(q postgres 'show shared_preload_libraries')"
q postgres 'create extension if not exists pg_stat_statements' > /dev/null || fail "create pg_stat_statements"
copy_restore_template
phase_end

phase_begin writes
cp -f "$COPY_ROOT/restore/copy/physical-source.jsonl" "$PHASE_DIR/physical-source.jsonl" ||
  fail "retain original physical observations"
[ ! -f "$COPY_ROOT/restore/copy/copy-gate.json" ] ||
  cp -f "$COPY_ROOT/restore/copy/copy-gate.json" "$PHASE_DIR/copy-gate-source.json" ||
  fail "retain source copy gate counts"
copy_restore_writes
phase_end

phase_begin readback
reset_on base real "$PHASE_DIR/dispatch.log"
server_line > "$PHASE_DIR/readback.txt"
stack loadgen issue-reads-readback -shapes "$SHAPES" -writes "$WRITES" -targets "$TARGETS" -skeletons "$SKELETONS" -workload "$WORKLOAD" \
  -schemas "$IN/deployed-dispatch-openapi.json" -schemas "$IN/deployed-dispatch-openapi-v2.json" \
  -base-schemas "$IN/base-dispatch-openapi.json" -base-schemas "$IN/base-dispatch-openapi-v2.json" >> "$PHASE_DIR/readback.txt" 2>&1
rb_status=$?
printf '%s\n' "$rb_status" > "$PHASE_DIR/readback.exit"
tail -n 40 "$PHASE_DIR/readback.txt" | sed "s/^/$P-READBACK /"
stack stop dispatch
[ "$rb_status" = 0 ] || { verdict readback FAIL "issue-reads-readback exit=$rb_status"; fail "original read-back failed"; }
verdict readback PASS "every captured shape, version, file source, and skeleton held"
phase_end

if [ "$PROOF_MODE" = caller-cost ]; then
  phase_begin caller-select
  reset_on caller real "$PHASE_DIR/dispatch.log"
  wait_backlink_fill "$PHASE_DIR/dispatch.log"
  one_source_settle caller caller-select
  wait_store_block_index caller-select "$PHASE_DIR/readiness.txt"
  check_store_block_index caller-select "$PHASE_DIR/readiness.txt"
  live_prjc_docs_json > "$PHASE_DIR/live-prjc-docs.json"
  python3 "$DRIVER_DIR/proof.py" select-prjc --shapes "$SHAPES" --targets "$TARGETS" --live-json "$PHASE_DIR/live-prjc-docs.json" \
    > "$PHASE_DIR/selected-document.json" || fail "PRJC document selection failed"
  stack stop dispatch
  SELECTED_FILE=$(jq -r .selected.filename "$PHASE_DIR/selected-document.json")
  SELECTED_ID=$(jq -r .selected.id "$PHASE_DIR/selected-document.json")
  [[ $SELECTED_ID =~ ^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$ ]] ||
    fail "selected artifact ID is not a UUID"
  SELECTED_SLUG=$(jq -r .selected.slug "$PHASE_DIR/selected-document.json")
  say "CALLER-SELECTED project=PRJC filename=$SELECTED_FILE id=$SELECTED_ID slug=$SELECTED_SLUG"
  phase_end

  SUMMARY_FILES=()
  # Fixed repetition interleaving avoids running all head readings after all base readings.
  for rep in 1 2 3; do
    for cmd_kind in doc-read held-name; do
      for build in base head; do
        phase_begin "cost-${build}-${cmd_kind}-r${rep}"
        reset_on caller real "$PHASE_DIR/dispatch.log"
        wait_backlink_fill "$PHASE_DIR/dispatch.log"
        one_source_settle caller "cost-${build}-${cmd_kind}-r${rep}"
        wait_store_block_index caller-cost "$PHASE_DIR/readiness.txt"
        check_store_block_index caller-cost "$PHASE_DIR/readiness.txt"
        cp -f "$BIN/dispatch-caller.json" "$PHASE_DIR/server-binary.json" || fail "retain caller server identity"
        before_counts=$(prjc_counts_json "$SELECTED_ID") || fail "read counts before CLI command"
        printf '%s\n' "$before_counts" > "$PHASE_DIR/counts-before.json"
        start_offset=$(stat -c %s "$PHASE_DIR/dispatch.log")
        printf '%s\n' "$start_offset" > "$PHASE_DIR/access-start-offset.txt"
        cli_path=$BASE_CLI
        [ "$build" = base ] || cli_path=$HEAD_CLI
        if [ "$cmd_kind" = doc-read ]; then
          cli_args=(doc-read --project PRJC --artifact "$SELECTED_FILE")
        else
          cli_args=(artifact --project PRJC --name "$SELECTED_FILE" --content $'# Comparison upload\n')
        fi
        bun "$DRIVER_DIR/run-cli.mjs" \
          --stack-json "$LOADTEST_ROOT/stack.json" \
          --cli "$cli_path" \
          --home "/work/tmp/cli-home-${build}-${cmd_kind}-r${rep}" \
          --out "$PHASE_DIR/command-result.json" \
          -- "${cli_args[@]}" || fail "run-cli.mjs failed for $build $cmd_kind r$rep"
        stack stop dispatch
        after_counts=$(prjc_counts_json "$SELECTED_ID") || fail "read counts after CLI command"
        printf '%s\n' "$after_counts" > "$PHASE_DIR/counts-after.json"
        python3 "$DRIVER_DIR/proof.py" parse-access \
          --lib "$JOB_DIR/lib.sh" \
          --log "$PHASE_DIR/dispatch.log" \
          --offset "$start_offset" \
          --build "$build" \
          --command "$cmd_kind" \
          --repetition "$rep" \
          --result "$PHASE_DIR/command-result.json" \
          --before "$before_counts" \
          --after "$after_counts" \
          > "$PHASE_DIR/access-summary.json" || fail "parse-access failed for $build $cmd_kind r$rep"
        jq -r '.raw_access_lines[]' "$PHASE_DIR/access-summary.json" > "$PHASE_DIR/access.raw.log"
        jq -r '["method","path","status","elapsed_ms","bytes"], (.requests[] | [.method,.path,.status,.elapsed_ms,.bytes]) | @tsv' \
          "$PHASE_DIR/access-summary.json" > "$PHASE_DIR/requests.tsv"
        cp -f "$PHASE_DIR/access-summary.json" "$OUT/cost-${build}-${cmd_kind}-r${rep}.json"
        SUMMARY_FILES+=("$OUT/cost-${build}-${cmd_kind}-r${rep}.json")
        phase_end
      done
    done
  done

  phase_begin caller-cost-summary
  python3 "$DRIVER_DIR/proof.py" summarize-cost "${SUMMARY_FILES[@]}" > "$PHASE_DIR/caller-cost-report.json"
  cost_status=$?
  if [ "$cost_status" = 0 ]; then
    verdict c-cost PASS "all 6 head commands <100000 bytes, v2 p95<=300ms p99<=1000ms, base negative control observed"
  else
    verdict c-cost FAIL "caller cost criteria or negative control failed (see caller-cost-report.json)"
  fi
  phase_end
  [ "$cost_status" = 0 ] || exit 1
else
  phase_begin search-prerequisite
  non_null_vectors=$(q dispatch 'select count(*) from public.embeddings where embedding is not null') || fail "read non-null vector count"
  [[ $non_null_vectors =~ ^[0-9]+$ ]] || fail "invalid non-null vector count"
  printf '{"database":"dispatch","build":"base-readback-clone","non_null_vectors":%s}\n' "$non_null_vectors" > "$PHASE_DIR/prerequisite.json"
  say "SEARCH-PREREQ non_null_vectors=$non_null_vectors"
  if [ "$non_null_vectors" = 0 ]; then
    verdict search-prerequisite MISSING_PREREQUISITE "non_null_vectors=0 on unchanged restored copy; native test not run, no search pass"
    phase_end
    exit 1
  fi
  reset_on count real "$PHASE_DIR/dispatch.log"
  wait_backlink_fill "$PHASE_DIR/dispatch.log"
  one_source_settle count before-native
  wait_store_block_index count-search "$PHASE_DIR/readiness.txt"
  check_store_block_index count-search "$PHASE_DIR/readiness.txt"
  stack stop dispatch

  cp -f "$BIN/dispatch-count.json" "$PHASE_DIR/server-binary.json" || fail "retain count server identity"
  corpus_counts_json > "$PHASE_DIR/counts-before.json"
  clone_vectors=$(jq -r .non_null_vectors "$PHASE_DIR/counts-before.json")
  [ "$clone_vectors" -gt 0 ] || fail "count-head disposable clone lost the non-null vector prerequisite"
  schema_before=$(q dispatch 'select max(version) from schema_migrations') || fail "read schema before native search"

  mkdir -p /work/tmp/native-home
  native_status=0
  (
    cd /work/count/packages/envoy/internal/dispatch/api &&
    env -i \
      PATH="$PATH" \
      HOME=/work/tmp/native-home \
      TMPDIR="$TMPDIR" \
      LANG=C.UTF-8 \
      DISPATCH_BENCH_DATABASE_URL="$(pg_url dispatch)" \
      TEST_UNDECLARED_OUTPUTS_DIR="$PHASE_DIR" \
      "$BIN/corpus-search.test" \
      -test.run '^TestSearchReadsOnCorpus$' -test.count=1 -test.timeout=30m -test.v
  ) > "$PHASE_DIR/native-search.log" 2>&1 || native_status=$?

  schema_after=$(q dispatch 'select max(version) from schema_migrations') || fail "read schema after native search"
  corpus_counts_json > "$PHASE_DIR/counts-after.json"
  printf '{"schema_before":"%s","schema_after":"%s","non_null_vectors":%s,"exit_code":%s}\n' \
    "$schema_before" "$schema_after" "$non_null_vectors" "$native_status" > "$PHASE_DIR/native-meta.json"
  python3 "$DRIVER_DIR/proof.py" summarize-native --log "$PHASE_DIR/native-search.log" --exit-code "$native_status" \
    > "$PHASE_DIR/native-search-summary.json"
  summary_status=$?
  if [ "$summary_status" = 0 ]; then
    verdict TestSearchReadsOnCorpus PASS "named PASS with 10 distinct reads: observations at $COUNT_HEAD"
  else
    verdict TestSearchReadsOnCorpus FAIL "native test exit=$native_status summary_status=$summary_status (skip is not pass)"
  fi
  phase_end
  [ "$summary_status" = 0 ] || exit 1
fi
