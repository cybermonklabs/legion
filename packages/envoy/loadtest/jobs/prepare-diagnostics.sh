#!/usr/bin/env bash
# Capture only fail-closed sanitized preparation logs, raw debt identifiers and validated nonsecret metadata.
set -euo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=../common.sh
source "$here/../common.sh"
ROOT=${LOADTEST_ROOT:?}

# sql_dispatch supplies the stack's psql and a clean environment. The final --dbname selects
# the prepared database instead of dispatch. Session and transaction settings enforce read-only bounds.
if [[ ${1:-} == --query ]]; then
  db=$2
  sql_dispatch --dbname="$db" -At \
    -c "set default_transaction_read_only = on; set statement_timeout = '15s'; set lock_timeout = '1s';" \
    "${@:3}"
  exit
fi

metadata_only=false
if [[ ${1:-} == --metadata-only ]]; then metadata_only=true; shift; fi
out=${1:?output directory required} commit=${2:?commit required}
original_status=${3:?original exit status required} outcome=${4:?outcome required}
umask 077
mkdir -p -- "$out"
status=0
report=$out/capture.jsonl
if $metadata_only; then report=$out/metadata-status.jsonl; fi
: >"$report"
record() {
  jq -cn --arg item "$1" --arg state "$2" '{item:$item,status:$state}' >>"$report"
  if [[ $2 != complete ]]; then
    printf 'Preparation capture: %s: %s\n' "$1" "$2" >&2
    status=1
  fi
}

# Each bounded child owns a process group. If the outer collection deadline interrupts this
# shell, kill that entire group too: nested timeout groups must not survive their stage.
active_child=
interrupt_collection() {
  trap - TERM INT HUP
  if [[ -n $active_child ]]; then
    kill -KILL -- "-$active_child" 2>/dev/null || kill -KILL "$active_child" 2>/dev/null || true
    wait "$active_child" 2>/dev/null || true
  fi
  exit 143
}
trap interrupt_collection TERM INT HUP
run_bounded() {
  local seconds=$1 cap_kib=$2 rc=0
  shift 2
  (
    if ((cap_kib > 0)); then ulimit -f "$cap_kib"; fi
    exec timeout -k 1 "$seconds" "$@"
  ) <&0 &
  active_child=$!
  wait "$active_child" || rc=$?
  active_child=
  return "$rc"
}
counts_at=
# restored_seed_sha: the validated restored seed's dump sha256 (seed.json), or nothing.
restored_seed_sha() {
  [[ -s $out/seed.json ]] || return 0
  jq -r '.seed_dump_sha256 // empty' "$out/seed.json" 2>/dev/null || true
}
# The capture counts every owed row. Where the restored seed is the one whose four documents the
# readiness waits leave out (common.sh replay_block_index_skip), it also counts those four still
# owed (excluded_documents_owed) and records them (block_index_excluded), and the gate's total is
# compared with what the gate counts: every owed row less those four.
write_capture_summary() {
  local gate=null counts=null excluded=null seed
  if [[ -f $COMPARE_SCRATCH/prepare-gate.json ]]; then
    gate=$(jq -c --arg kind gate -f "$here/prepare-metadata.jq" "$COMPARE_SCRATCH/prepare-gate.json" 2>/dev/null) || gate=null
  fi
  if [[ -s $out/counts.json ]]; then
    counts=$(jq -c '{document_versions_owed,grammar_items_owed,excluded_documents_owed}' "$out/counts.json" 2>/dev/null) || counts=null
  fi
  seed=$(restored_seed_sha)
  if [[ -n $(replay_unindexable_ids_sql "$seed") ]]; then
    excluded=$(jq -cn --arg seed "$seed" '{seed_dump_sha256:$seed,artifact_ids:$ARGS.positional}' \
      --args "${REPLAY_UNINDEXABLE_ARTIFACTS[@]}")
  fi
  jq -n --arg captured_at "$(date -u +%FT%TZ)" --arg counts_at "$counts_at" \
    --argjson rc "$original_status" --argjson gate "$gate" --argjson counts "$counts" \
    --argjson excluded "$excluded" '
    {captured_at:$captured_at,counts_captured_at:(if $counts_at=="" then null else $counts_at end),
     preparation_exit_status:$rc,gate:$gate,gate_status:(if $gate==null then "missing" else "retained-with-redacted-log-location" end),
     block_index_excluded:$excluded,components:$counts,component_sum:(if $counts==null then null else
       $counts.document_versions_owed+$counts.grammar_items_owed end)}
    | . + {gate_counted_sum:(if .component_sum==null then null
                             elif $excluded==null then .component_sum
                             elif ($counts.excluded_documents_owed|type)!="number" then null
                             else .component_sum-$counts.excluded_documents_owed end)}
    | . + {still_matches_gate_total:(if .gate_counted_sum==null or $gate==null then null
                                    else .gate_counted_sum==$gate.reported_total end)}
    ' >"$out/capture.json"
}
if ! $metadata_only; then
  printf '{"exit_status":null,"status":"not-started","bound_seconds":120,"per_log_bound_seconds":45}\n' >"$out/sanitization-status.json"
  write_capture_summary
fi

revision=unknown
if run_bounded 5 0 git -C "${LOADTEST_SRC:?}" rev-parse HEAD >"$out/revision.tmp" 2>/dev/null; then
  IFS= read -r revision <"$out/revision.tmp" || true
fi
rm -f -- "$out/revision.tmp"
if [[ ! $revision =~ ^[a-f0-9]{40}$ ]]; then revision=unknown; record harness_revision missing; fi
index_gen= index_sha=
if [[ ${REPLAY_STAGED_INDEX_GENERATION:-} =~ ^[0-9]+$ ]]; then index_gen=$REPLAY_STAGED_INDEX_GENERATION; fi
if [[ ${REPLAY_STAGED_INDEX_SHA256:-} =~ ^[a-f0-9]{64}$ ]]; then index_sha=$REPLAY_STAGED_INDEX_SHA256; fi
jq -n --arg outcome "$outcome" --arg commit "$commit" --arg base "${BASE_COMMIT:?}" \
  --arg head "${HEAD_COMMIT:?}" --arg revision "$revision" --arg run "${COMPARE_RUN:?}" \
  --arg uid "${COMPARE_POD_UID:?}" --arg at "$(date -u +%FT%TZ)" --argjson rc "$original_status" \
  --arg index_generation "$index_gen" --arg index_sha256 "$index_sha" \
  'def orNull: if . == "" then null else . end;
   {outcome:$outcome,preparation_exit_status:$rc,prepare_commit:$commit,base_commit:$base,
    head_commit:$head,harness_revision:$revision,run:$run,pod_uid:$uid,captured_at:$at,
    staged_index:{generation:($index_generation|orNull),sha256:($index_sha256|orNull)},
    bounds:{row_limit_per_table:200,log_bytes_total:134217728,sql_statement_timeout_seconds:15,
            sql_lock_timeout_seconds:1,query_seconds:20,collection_seconds:120,
            archive_seconds:45,upload_seconds:90,kill_grace_seconds:2}}' >"$out/metadata.json"
: >"$out/harness.sha256"
for script in compare-replay.sh prepare-diagnostics.sh prepare-debt.sql prepare-log.jq prepare-metadata.jq; do
  run_bounded 5 0 sha256sum -- "$here/$script" >>"$out/harness.sha256" 2>/dev/null ||
    record harness_hashes failed
done

# Never copy stack.json, environment files, signing keys or whole directories.
if jq -e --arg kind build -f "$here/prepare-metadata.jq" \
  "$ROOT/bin/envoy-dispatch.json" >"$out/build.json" 2>/dev/null; then
  if jq -e --arg commit "$commit" '.dispatch_commit == $commit' "$out/build.json" >/dev/null; then
    record build complete
  else
    record build commit-mismatch
  fi
else
  rm -f -- "$out/build.json"
  record build missing-or-invalid
fi
if jq -e --arg kind seed -f "$here/prepare-metadata.jq" \
  "$ROOT/replay/seed-restored.json" >"$out/seed.json" 2>/dev/null; then
  record restored_seed complete
else
  rm -f -- "$out/seed.json"
  record restored_seed missing-or-invalid
fi
if jq -es --arg kind inputs -f "$here/prepare-metadata.jq" "${COMPARE_SCRATCH:?}/parts/staged.jsonl" \
  >"$out/input-generations.json" 2>/dev/null; then
  record input_generations complete
else
  rm -f -- "$out/input-generations.json"
  record input_generations missing-or-invalid
fi
if $metadata_only; then
  for f in "$out/build.json" "$out/seed.json" "$out/input-generations.json"; do
    [[ -s $f ]] || printf 'null\n' >"$f"
  done
  jq -n --slurpfile metadata "$out/metadata.json" --slurpfile build "$out/build.json" \
    --slurpfile seed "$out/seed.json" --slurpfile inputs "$out/input-generations.json" \
    --slurpfile status "$report" --rawfile harness "$out/harness.sha256" \
    '$metadata[0] + {build:$build[0],seed:$seed[0],inputs:$inputs[0],
      metadata_status:$status,harness_sha256:$harness}' >"$out/result.json"
  exit "$status"
fi

mkdir -p -- "$out/logs"
printf '{"exit_status":null,"status":"in-progress","bound_seconds":120,"per_log_bound_seconds":45}\n' >"$out/sanitization-status.json"
sanitization_status=0

# Hash the complete local file even when its content cannot be exported. Export only the
# sanitizer's allowlisted records, with an explicit coverage or withholding record.
remaining=134217728 output_remaining=134217728 found=false
for log in "$ROOT"/logs/dispatch-replay-prepare-*.log; do
  [[ -f $log && ! -L $log ]] || continue
  name=${log##*/}
  [[ $name =~ ^dispatch-replay-prepare-[0-9a-f]{16}\.log$ ]] || continue
  found=true
  bytes=$(stat -c %s -- "$log") || { record "$name" stat-failed; sanitization_status=1; continue; }
  raw_hash=null hash_status=0
  run_bounded 20 0 sha256sum <"$log" >"$out/logs/$name.hash.tmp" 2>/dev/null || hash_status=$?
  if ((hash_status == 0)); then
    read -r raw_hash _ <"$out/logs/$name.hash.tmp" || true
  fi
  rm -f -- "$out/logs/$name.hash.tmp"
  [[ $raw_hash =~ ^[a-f0-9]{64}$ ]] || raw_hash=null
  if [[ $raw_hash == null ]]; then record "$name" raw-hash-missing; sanitization_status=1; fi
  coverage=$out/logs/$name.coverage.json
  jq -n --argjson bytes "$bytes" --arg hash "$raw_hash" --argjson hash_status "$hash_status" \
    '{source_bytes:$bytes,source_sha256:(if $hash=="null" then null else $hash end),
      hash_exit_status:$hash_status,source_lines:null,records_withheld:null,fields_withheld:null,
      raw_content:"withheld-by-policy",status:"in-progress",output_truncated:false}' >"$coverage"
  if ((bytes > remaining || output_remaining < 1024)); then
    jq '.status="omitted-size-limit" | .output_truncated=true' "$coverage" >"$coverage.new"
    mv -- "$coverage.new" "$coverage"
    record "$name" omitted-size-limit
    sanitization_status=1
    continue
  fi
  log_status=0
  cap_kib=$((output_remaining / 1024))
  run_bounded 45 "$cap_kib" jq -Rc -f "$here/prepare-log.jq" "$log" \
    >"$out/logs/$name.jsonl" 2>/dev/null || log_status=$?
  output_bytes=$(stat -c %s -- "$out/logs/$name.jsonl")
  if ((log_status == 0)); then
    remaining=$((remaining - bytes))
    output_remaining=$((output_remaining - output_bytes))
    if run_bounded 10 0 jq -n --slurpfile coverage "$coverage" '
      reduce inputs as $r ($coverage[0] + {source_lines:0,records_withheld:0,fields_withheld:0,status:"complete"};
        .source_lines += 1 | .records_withheld += (if $r.record_withheld then 1 else 0 end)
        | .fields_withheld += $r.fields_withheld)
      ' "$out/logs/$name.jsonl" >"$coverage.new" 2>/dev/null; then
      mv -- "$coverage.new" "$coverage"
      record "$name" complete
    else
      rm -f -- "$coverage.new"
      jq '.status="coverage-failed"' "$coverage" >"$coverage.new"
      mv -- "$coverage.new" "$coverage"
      record "$name" coverage-failed
      sanitization_status=1
    fi
  else
    truncated=false
    if ((output_bytes >= cap_kib * 1024 || log_status == 153)); then truncated=true; fi
    jq --argjson rc "$log_status" --argjson truncated "$truncated" \
      '.status=(if $truncated then "truncated-size-limit" elif $rc==124 or $rc==137 then "timed-out"
                else "incomplete-sanitization" end) | .exit_status=$rc | .output_truncated=$truncated' \
      "$coverage" >"$coverage.new"
    mv -- "$coverage.new" "$coverage"
    rm -f -- "$out/logs/$name.jsonl"
    record "$name" incomplete-sanitization
    sanitization_status=$log_status
  fi
done
if ! $found; then record prepare_server_log missing; sanitization_status=1; fi
jq -n --argjson rc "$sanitization_status" \
  '{exit_status:$rc,status:(if $rc==0 then "complete" else "failed-or-incomplete" end),
    bound_seconds:120,per_log_bound_seconds:45}' >"$out/sanitization-status.json"

sha=$(jq -er '.dispatch_binary_sha256 | select(test("^[a-f0-9]{64}$"))' "$out/build.json" 2>/dev/null) || sha=
if [[ -n $sha ]]; then
  db=dispatch_replay_${sha:0:16}
  [[ -f $ROOT/logs/dispatch-replay-prepare-${sha:0:16}.log ]] ||
    record current_prepare_server_log missing
  # Record only validated local database identifier, never stack.json or credentials.
  jq -n --arg db "$db" '{database:$db}' >"$out/database.json"
  if [[ -f $ROOT/replay/prepared/${sha:0:16}.json ]]; then
    jq --arg kind prepared -f "$here/prepare-metadata.jq" \
      "$ROOT/replay/prepared/${sha:0:16}.json" >"$out/prepared.json" 2>/dev/null || {
      rm -f -- "$out/prepared.json"
      record prepared_record invalid
    }
  fi
  excluded_ids=$(replay_unindexable_ids_sql "$(restored_seed_sha)")
  excluded_sql=""
  if [[ -n $excluded_ids ]]; then
    excluded_sql=",
  'excluded_documents_owed', (select count(*) from public.document_block_versions
    where version is null and artifact_id in ($excluded_ids))"
  fi
  counts_sql="begin transaction read only;
set local statement_timeout = '15s';
set local lock_timeout = '1s';
select json_build_object(
  'document_versions_owed', (select count(*) from public.document_block_versions where version is null),
  'grammar_items_owed', (select count(*) from public.block_grammar_owed)$excluded_sql);
commit;"
  for kind in counts rows; do
    rc=0
    # Query stderr can contain database values. Report its status, not its unfiltered text.
    if [[ $kind == counts ]]; then
      run_bounded 20 1024 bash "$0" --query "$db" -f - \
        <<<"$counts_sql" >"$out/counts.json" 2>/dev/null || rc=$?
      valid='type == "object" and (.document_versions_owed | type == "number") and (.grammar_items_owed | type == "number")'
      [[ -z $excluded_ids ]] || valid+=' and (.excluded_documents_owed | type == "number")'
    else
      run_bounded 20 1024 bash "$0" --query "$db" -f "$here/prepare-debt.sql" \
        >"$out/rows.json" 2>/dev/null || rc=$?
      valid='type == "object" and (.documents.rows | type == "array") and (.grammar.rows | type == "array") and (.documents.truncated | type == "boolean") and (.grammar.truncated | type == "boolean")'
    fi
    if ((rc == 0)) && jq -e "$valid" "$out/$kind.json" >/dev/null 2>&1; then
      record "$kind" complete
      if [[ $kind == counts ]]; then counts_at=$(date -u +%FT%TZ); write_capture_summary; fi
      if [[ $kind == rows ]] && jq -e '.documents.truncated or .grammar.truncated' "$out/rows.json" >/dev/null; then
        record row_ids truncated-at-200-per-table
      fi
    else
      query_bytes=$(stat -c %s -- "$out/$kind.json")
      if ((query_bytes >= 1048576 || rc == 153)); then
        record "$kind" "truncated-size-limit-exit-$rc"
      else
        record "$kind" "failed-exit-$rc"
      fi
      rm -f -- "$out/$kind.json"
    fi
  done
else
  record database missing-binary-hash
  record counts missing-database
  record rows missing-database
fi
write_capture_summary
exit "$status"
