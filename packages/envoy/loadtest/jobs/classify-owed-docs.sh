#!/usr/bin/env bash
# Bounded, strictly read-only metadata classifier entrypoint for pinned base de491400.
# Runs ONLY on a disposable migrated copy of the restored seed without starting envoy-dispatch.
# Every stage runs under `timeout -k 2`; all exported/emitted lines pass classify-output-allowlist.jq.
set -euo pipefail

DISPOSABLE_DB=dispatch_replay_classify_de491400
PINNED_BASE_COMMIT=de4914008508f10fd3e9c1c29d258890e58fae73
# The immutable packages/envoy subtree, not the repository root tree.
PINNED_BASE_TREE=b0f605450da96ab1dc792d543629e621225e5083
EXPECTED_SEED_MIGRATION=114

first_nonzero() {
  local current=$1 next=$2
  if ((current == 0 && next != 0)); then
    printf '%d\n' "$next"
  else
    printf '%d\n' "$current"
  fi
}

emit_allowlisted_file() {
  local allowlist=$1 src=$2 dst=$3
  jq -Rc -f "$allowlist" "$src" >"$dst"
}

emit_allowlisted_line() {
  local allowlist=$1 line=$2
  printf '%s\n' "$line" | jq -Rc -f "$allowlist"
}

copy_clock_ms() {
  local uptime seconds fraction
  read -r uptime _ </proc/uptime
  seconds=${uptime%.*}
  fraction=${uptime#*.}000
  # Linux uptime is monotonic; its centisecond precision gives integer 10 ms samples.
  printf '%d\n' "$((10#$seconds * 1000 + 10#${fraction:0:3}))"
}

record_copy_signal() {
  printf 'stop\t%s\t%s\n' "${step:-between_steps}" "$(copy_clock_ms)" >>"$copy_status_dir/copy-steps.tsv"
}

prepare_disposable_copy() {
  local psql_bin=$1 pg_port=$2 db=$3 status_dir=$4 jobs_dir=$5 step rc sql
  local -a psql=("$psql_bin" -X -h 127.0.0.1 -p "$pg_port" -U postgres -v ON_ERROR_STOP=1)
  for step in copy_database fixup_person fixup_legacy; do
    printf 'start\t%s\t%s\n' "$step" "$(copy_clock_ms)" >>"$status_dir/copy-steps.tsv"
    rc=0
    case "$step" in
      copy_database)
        "${psql[@]}" -d postgres -c "drop database if exists $db" &&
          "${psql[@]}" -d postgres -c "create database $db template dispatch_replay_seed" || rc=$?
        ;;
      fixup_person|fixup_legacy)
        # cat keeps an unreadable input on the step's ordinary error path.
        if sql=$(cat -- "$jobs_dir/classify-copy-${step#fixup_}.sql"); then
          "${psql[@]}" -d "$db" -c "$sql" || rc=$?
        else
          rc=$?
        fi
        ;;
    esac
    printf 'end\t%s\t%s\t%d\n' "$step" "$(copy_clock_ms)" "$rc" >>"$status_dir/copy-steps.tsv"
    ((rc == 0)) || return "$rc"
  done
}

run_bounded_copy_stage() {
  local bound=$1 psql_bin=$2 pg_port=$3 db=$4 status_dir=$5 jobs_dir=$6 combined_rc=0
  local event step stamp step_rc running_step=between_steps interrupted= signaled_step= elapsed_end
  local -A starts=() elapsed=() exits=()
  printf 'start\tcopy_database\t%s\n' "$(copy_clock_ms)" >"$status_dir/copy-steps.tsv"
  # Copy and both fixups run under one timeout.
  timeout --kill-after=2 "$bound" bash -euo pipefail -c \
    "$(declare -f copy_clock_ms record_copy_signal prepare_disposable_copy); copy_status_dir=\$4; trap record_copy_signal TERM; prepare_disposable_copy \"\$@\"" \
    _ "$psql_bin" "$pg_port" "$db" "$status_dir" "$jobs_dir" || combined_rc=$?
  elapsed_end=$(copy_clock_ms)
  while IFS=$'\t' read -r event step stamp step_rc; do
    case "$step" in copy_database|fixup_person|fixup_legacy|between_steps) ;; *) continue;; esac
    [[ $stamp =~ ^[0-9]+$ ]] || continue
    if [[ $event == start ]]; then
      starts[$step]=$stamp
      running_step=$step
    elif [[ $event == end && $step_rc =~ ^[0-9]+$ && -n ${starts[$step]+set} ]]; then
      elapsed[$step]=$((stamp - starts[$step]))
      exits[$step]=$step_rc
      running_step=between_steps
    elif [[ $event == stop ]]; then
      signaled_step=$step
    fi
  done <"$status_dir/copy-steps.tsv"
  if ((combined_rc != 0)); then
    interrupted=${signaled_step:-$running_step}
    if [[ $interrupted != between_steps && -n ${starts[$interrupted]+set} ]]; then
      if [[ -z ${elapsed[$interrupted]+set} ]]; then
        elapsed[$interrupted]=$((elapsed_end - starts[$interrupted]))
      fi
    elif ((combined_rc != 124 && combined_rc != 137)); then
      interrupted=
    fi
  elif [[ -z ${exits[fixup_legacy]+set} ]]; then
    combined_rc=1
  fi
  copy_rc=${exits[copy_database]:-$combined_rc}
  fixup_rc=-2
  if [[ -n ${starts[fixup_person]+set} ]]; then
    fixup_rc=$combined_rc
    if [[ -n ${exits[fixup_person]+set} ]] && ((exits[fixup_person] != 0)); then
      fixup_rc=${exits[fixup_person]}
    elif [[ -n ${exits[fixup_legacy]+set} ]]; then
      fixup_rc=${exits[fixup_legacy]}
    fi
  fi
  if ((combined_rc == 124 || combined_rc == 137)); then
    case "$interrupted" in
      copy_database) copy_rc=$combined_rc;;
      fixup_person|fixup_legacy) fixup_rc=$combined_rc;;
    esac
  fi
  copy_timing_json=$(jq -nc \
    --argjson copied "${elapsed[copy_database]:-null}" \
    --argjson person "${elapsed[fixup_person]:-null}" \
    --argjson legacy "${elapsed[fixup_legacy]:-null}" --arg stopped "$interrupted" \
    '{step_elapsed_ms:{copy_database:$copied,fixup_person:$person,fixup_legacy:$legacy,migrate_copy:null},
      interrupted_step:(if $stopped == "" then null else $stopped end)}')
  return "$combined_rc"
}

write_stages_json() {
  local file=$1 exit_rc=$2 verify_rc=$3 restore_rc=$4 copy_rc=$5 fixup_rc=$6 build_rc=$7 migrate_rc=$8 ro_rc=$9 classify_rc=${10} upload_rc=${11} cleanup_rc=${12} timing_json=${13}
  jq -nc \
    --arg at "$(date -u +%FT%TZ)" \
    --argjson exit_rc "$exit_rc" \
    --argjson verify_rc "$verify_rc" \
    --argjson restore_rc "$restore_rc" \
    --argjson copy_rc "$copy_rc" \
    --argjson fixup_rc "$fixup_rc" \
    --argjson build_rc "$build_rc" \
    --argjson migrate_rc "$migrate_rc" \
    --argjson ro_rc "$ro_rc" \
    --argjson classify_rc "$classify_rc" \
    --argjson upload_rc "$upload_rc" \
    --argjson timing "$timing_json" \
    --argjson cleanup_rc "$cleanup_rc" '
    def stage($rc; $bound):
      {
        status: (if $rc == -2 then "not-attempted"
                 elif $rc == 0 then "complete"
                 elif $rc == 124 or $rc == 137 then "timed-out"
                 else "failed" end),
        exit_status: (if $rc < 0 then null else $rc end),
        bound_seconds: $bound,
        kill_grace_seconds: 2
      };
    {
      record: "owed-document-classifier-stages",
      recorded_at: $at,
      exit_status: $exit_rc,
      raw_output_policy: "withheld-by-policy",
      step_elapsed_ms: $timing.step_elapsed_ms,
      interrupted_step: $timing.interrupted_step,
      verify_inputs: stage($verify_rc; 300),
      restore_seed: stage($restore_rc; 600),
      copy_database: stage($copy_rc; 180),
      copy_fixup: (stage($fixup_rc; 180) + {shares_bound_with: "copy_database"}),
      build_helpers: stage($build_rc; 300),
      migrate_copy: stage($migrate_rc; 180),
      set_db_read_only: stage($ro_rc; 30),
      classify: stage($classify_rc; 120),
      upload: stage($upload_rc; 90),
      cleanup: stage($cleanup_rc; 60)
    }
  ' >"$file"
}

run_bounded_classify_stage() {
  local bound=$1 allowlist=$2 raw_out=$3 stdio_jsonl=$4 safe_json=$5
  shift 5
  local raw_stdio=$raw_out.stdio.private
  local rc=0 kill_grace=2
  local term_bound=$((bound - kill_grace))
  ((term_bound > 0)) || return 2
  # Reserve the kill grace inside the stated overall process bound.
  timeout --kill-after="$kill_grace" "$term_bound" "$@" >"$raw_stdio" 2>&1 || rc=$?
  emit_allowlisted_file "$allowlist" "$raw_stdio" "$stdio_jsonl"
  rm -f -- "$raw_stdio"
  if ((rc == 124 || rc == 137)) && [[ ! -s $raw_out ]]; then
    printf '{"record":"owed-document-classifier-error","status":"process_deadline_exceeded","stderr_detail":"withheld-by-policy"}\n' >"$raw_out"
  fi
  if [[ ! -s $raw_out ]]; then
    printf '{"record":"owed-document-classifier-error","status":"report_validation_failed","stderr_detail":"withheld-by-policy"}\n' >"$raw_out"
    rc=$(first_nonzero "$rc" 1)
  fi
  local filtered=$raw_out.filtered.private
  emit_allowlisted_file "$allowlist" "$raw_out" "$filtered"
  if jq -es 'length == 1 and .[0].record_withheld == false' "$filtered" >/dev/null 2>&1; then
    jq -sc '.[0].payload' "$filtered" >"$safe_json"
  else
    printf '{"record":"owed-document-classifier-error","status":"report_validation_failed","stderr_detail":"withheld-by-policy"}\n' >"$safe_json"
    rc=$(first_nonzero "$rc" 1)
  fi
  rm -f -- "$filtered" "$raw_out"
  return "$rc"
}

# Allow isolated shell tests to source helpers without contacting storage or Postgres.
[[ ${BASH_SOURCE[0]} == "$0" ]] || return 0

: "${BUILD_BUCKET:?}" "${CLASSIFY_RUN:?}" "${CLASSIFY_POD_UID:?}" "${CLASSIFY_SCRATCH:?}"
: "${BASE_COMMIT:?}" "${BASE_TREE:?}" "${CLASSIFIER_PATCH_GENERATION:?}" "${CLASSIFIER_PATCH_SHA256:?}"
: "${REPLAY_STAGED_INDEX_GENERATION:?}" "${REPLAY_STAGED_INDEX_SHA256:?}" "${SEED_DUMP_SHA256:?}"

[[ $BASE_COMMIT == "$PINNED_BASE_COMMIT" ]] || exit 2
[[ $BASE_TREE == "$PINNED_BASE_TREE" ]] || exit 2
[[ $CLASSIFY_RUN =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || exit 2
[[ $CLASSIFY_POD_UID =~ ^[0-9a-f-]+$ ]] || exit 2
[[ $CLASSIFIER_PATCH_GENERATION =~ ^[0-9]+$ && $CLASSIFIER_PATCH_SHA256 =~ ^[0-9a-f]{64}$ ]] || exit 2
[[ $REPLAY_STAGED_INDEX_GENERATION =~ ^[0-9]+$ && $REPLAY_STAGED_INDEX_SHA256 =~ ^[0-9a-f]{64}$ ]] || exit 2
[[ $SEED_DUMP_SHA256 =~ ^[0-9a-f]{64}$ ]] || exit 2
((EUID != 0)) || exit 2

for tool in go jq curl git timeout sha256sum; do
  command -v "$tool" >/dev/null || exit 2
done

export LOADTEST_SRC=$CLASSIFY_SCRATCH/src
export LOADTEST_ROOT=$CLASSIFY_SCRATCH/stack
export TMPDIR=$CLASSIFY_SCRATCH/tmp
export GOCACHE=$CLASSIFY_SCRATCH/go-build
export GOMODCACHE=$CLASSIFY_SCRATCH/go-mod
export GOWORK=off GOFLAGS=-p=4 GOMEMLIMIT=16GiB
mkdir -p -- "$TMPDIR" "$CLASSIFY_SCRATCH/parts" "$CLASSIFY_SCRATCH/bin" "$CLASSIFY_SCRATCH/out" "$CLASSIFY_SCRATCH/private"

loadtest=$LOADTEST_SRC/packages/envoy/loadtest
stack=$loadtest/stack.sh
allowlist=$loadtest/jobs/classify-output-allowlist.jq
parts=$CLASSIFY_SCRATCH/parts
bin_dir=$CLASSIFY_SCRATCH/bin
out_dir=$CLASSIFY_SCRATCH/out
priv=$CLASSIFY_SCRATCH/private
in_prefix=in/INFRA-7301/replay-2026-10-26
out_prefix=out/INFRA-7301/$CLASSIFY_RUN/$CLASSIFY_POD_UID
metadata=http://${GCE_METADATA_HOST:-metadata.google.internal}/computeMetadata/v1/instance/service-accounts/default/token
storage=https://storage.googleapis.com

gcs() {
  local token
  token=$(curl -q -fsS --max-time 15 -H 'Metadata-Flavor: Google' "$metadata" | jq -er '.access_token | select(length > 0)') || return "$?"
  curl -q -fsS --connect-timeout 15 -H @/dev/fd/3 "$@" 3<<<"Authorization: Bearer $token"
}

object_url() {
  local encoded
  encoded=$(jq -rn --arg name "$1" '$name | @uri')
  printf '%s/storage/v1/b/%s/o/%s' "$storage" "$BUILD_BUCKET" "$encoded"
}

upload_allowlisted() {
  local name=$1 file=$2 content_type=$3 encoded
  encoded=$(jq -rn --arg name "$out_prefix/$name" '$name | @uri')
  gcs --max-time 60 --request POST --upload-file "$file" --output /dev/null \
    --header "Content-Type: $content_type" \
    "$storage/upload/storage/v1/b/$BUILD_BUCKET/o?uploadType=media&ifGenerationMatch=0&name=$encoded"
}

first_rc=0
verify_rc=-2 restore_rc=-2 copy_rc=-2 fixup_rc=-2 build_rc=-2 migrate_rc=-2 ro_rc=-2 classify_rc=-2 upload_rc=-2 cleanup_rc=-2
copy_timing_json='{"step_elapsed_ms":{"copy_database":null,"fixup_person":null,"fixup_legacy":null,"migrate_copy":null},"interrupted_step":null}'
verified_parts_count=0
verified_seed_sha=
verified_patch_sha=
pg_file=$priv/pg.dsn
pg_port=

# Stage 1: verify patch hash, staged index generation/hash, and seed part generations/hashes.
stage_verify_inputs() {
  local actual_patch
  actual_patch=$(sha256sum -- "$CLASSIFY_SCRATCH/classifier.patch")
  verified_patch_sha=${actual_patch%% *}
  [[ $verified_patch_sha == "$CLASSIFIER_PATCH_SHA256" ]] || return 1
  [[ $(git -C "$LOADTEST_SRC" rev-parse HEAD) == "$PINNED_BASE_COMMIT" ]] || return 1

  gcs --max-time 60 --output "$parts/staged.jsonl" \
    "$(object_url "$in_prefix/staged.jsonl")?alt=media&generation=$REPLAY_STAGED_INDEX_GENERATION"
  local actual_idx
  actual_idx=$(sha256sum -- "$parts/staged.jsonl")
  [[ ${actual_idx%% *} == "$REPLAY_STAGED_INDEX_SHA256" ]] || return 1

  jq -ers --arg prefix "$in_prefix/" --slurpfile manifest "$loadtest/replay-2026-10-26.json" '
    ($manifest[0] | [.bundle.parts[], .seed.parts[]] | map([.file, .sha256]) | sort) as $expected_all
    | ($manifest[0] | [.seed.parts[] | .file]) as $seed_files
    | if length == 0 or (map([.file, .sha256]) | sort) != $expected_all then error("staged parts differ from manifest") else . end
    | .[]
    | select(.file | IN($seed_files[]))
    | if .name == ($prefix + .file) and (.file | test("^[A-Za-z0-9][A-Za-z0-9._-]*$"))
         and (.generation | type == "string" and test("^[0-9]+$"))
         and (.sha256 | test("^[a-f0-9]{64}$"))
      then [.name, .generation, .file, .sha256] | @tsv
      else error("invalid staged seed part") end
  ' "$parts/staged.jsonl" >"$parts/seed-parts.tsv"

  local count=0 object generation file hash actual
  while IFS=$'\t' read -r object generation file hash; do
    gcs --max-time 240 --output "$parts/$file" "$(object_url "$object")?alt=media&generation=$generation"
    actual=$(sha256sum -- "$parts/$file")
    [[ ${actual%% *} == "$hash" ]] || return 1
    count=$((count + 1))
  done <"$parts/seed-parts.tsv"
  ((count > 0)) || return 1
  printf '%d\n' "$count" >"$priv/verified-parts-count"
}

verify_rc=0
timeout --kill-after=2 300 bash -c "$(declare -f gcs object_url stage_verify_inputs); $(declare -p BUILD_BUCKET CLASSIFY_SCRATCH CLASSIFIER_PATCH_SHA256 PINNED_BASE_COMMIT LOADTEST_SRC loadtest parts priv in_prefix metadata storage REPLAY_STAGED_INDEX_GENERATION REPLAY_STAGED_INDEX_SHA256); stage_verify_inputs" >"$priv/verify.log" 2>&1 || verify_rc=$?
first_rc=$(first_nonzero "$first_rc" "$verify_rc")
if [[ -s $priv/verified-parts-count ]]; then
  verified_parts_count=$(cat "$priv/verified-parts-count")
fi
verified_patch_sha=$CLASSIFIER_PATCH_SHA256

# Stage 2: set up the local stack and restore dispatch_replay_seed.
# setup builds envoy-dispatch and other tools; start runs Postgres, proxy, NATS and listener,
# but never envoy-dispatch or its document workers.
if ((first_rc == 0)); then
  restore_rc=0
  timeout --kill-after=2 600 bash -euo pipefail -c '
    stack=$1 loadtest=$2 parts=$3 priv=$4 seed_sha=$5 expected_mig=$6
    bash "$stack" setup
    bash "$stack" start
    pg_port=$(jq -er .ports.postgres "$LOADTEST_ROOT/stack.json")
    pg_bin=$LOADTEST_ROOT/pg/venv/lib/python3.12/site-packages/pgserver/pginstall/bin
    psql_bin=$pg_bin/psql
    restore_bin=$pg_bin/pg_restore
    [[ -x $psql_bin ]] || psql_bin=$(command -v psql)
    [[ -x $restore_bin ]] || restore_bin=$(command -v pg_restore)
    dump=$priv/seed.dump
    mapfile -t seed_files < <(jq -er ".seed.parts[].file" "$loadtest/replay-2026-10-26.json")
    : >"$dump"
    for f in "${seed_files[@]}"; do cat "$parts/$f" >>"$dump"; done
    actual_dump=$(sha256sum -- "$dump")
    actual_dump=${actual_dump%% *}
    [[ $actual_dump == "$seed_sha" ]] || exit 1
    "$psql_bin" -X -h 127.0.0.1 -p "$pg_port" -U postgres -d postgres -v ON_ERROR_STOP=1 -c "drop database if exists dispatch_replay_seed"
    "$psql_bin" -X -h 127.0.0.1 -p "$pg_port" -U postgres -d postgres -v ON_ERROR_STOP=1 -c "create database dispatch_replay_seed"
    "$restore_bin" --no-owner --no-privileges -j 2 -h 127.0.0.1 -p "$pg_port" -U postgres -d dispatch_replay_seed "$dump"
    rm -f -- "$dump"
    mig=$("$psql_bin" -X -h 127.0.0.1 -p "$pg_port" -U postgres -d dispatch_replay_seed -Atq -c "select max(version) from public.schema_migrations")
    [[ $mig == "$expected_mig" ]] || exit 1
    jq -nc --arg sha "$actual_dump" --argjson mig "$mig" --arg port "$pg_port" --arg psql "$psql_bin" "{seed_dump_sha256:\$sha,migration:\$mig,pg_port:\$port,psql_bin:\$psql}" >"$priv/seed-restored.json"
  ' _ "$stack" "$loadtest" "$parts" "$priv" "$SEED_DUMP_SHA256" "$EXPECTED_SEED_MIGRATION" >"$priv/restore.log" 2>&1 || restore_rc=$?
  first_rc=$(first_nonzero "$first_rc" "$restore_rc")
fi

if [[ -s $priv/seed-restored.json ]]; then
  verified_seed_sha=$(jq -er .seed_dump_sha256 "$priv/seed-restored.json")
  pg_port=$(jq -er .pg_port "$priv/seed-restored.json")
  printf 'postgres://postgres@127.0.0.1:%s/%s?sslmode=disable\n' "$pg_port" "$DISPOSABLE_DB" >"$pg_file"
  chmod 0600 "$pg_file"
fi

# Record verified inputs artifact (only fixed schema fields).
jq -nc \
  --arg at "$(date -u +%FT%TZ)" \
  --arg base "$PINNED_BASE_COMMIT" \
  --arg tree "$PINNED_BASE_TREE" \
  --arg pgen "$CLASSIFIER_PATCH_GENERATION" \
  --arg psha "$verified_patch_sha" \
  --arg db "$DISPOSABLE_DB" \
  --arg ssha "${verified_seed_sha:-$SEED_DUMP_SHA256}" \
  --argjson smig "$EXPECTED_SEED_MIGRATION" \
  --arg igen "$REPLAY_STAGED_INDEX_GENERATION" \
  --arg isha "$REPLAY_STAGED_INDEX_SHA256" \
  --argjson parts_n "$verified_parts_count" '
  {
    record: "owed-document-classifier-inputs",
    recorded_at: $at,
    base_commit: $base,
    base_tree: $tree,
    classifier_patch_generation: $pgen,
    classifier_patch_sha256: $psha,
    disposable_database: $db,
    seed_dump_sha256: $ssha,
    seed_migration: $smig,
    staged_index_generation: $igen,
    staged_index_sha256: $isha,
    verified_parts_count: $parts_n
  }
' >"$out_dir/input-verification.json"
emit_allowlisted_line "$allowlist" "$(cat "$out_dir/input-verification.json")"

# Stage 3: copy the seed, then apply the exact harness preparation before migration.
if ((first_rc == 0)); then
  copy_stage_rc=0
  run_bounded_copy_stage 180 "$(jq -er .psql_bin "$priv/seed-restored.json")" "$pg_port" \
    "$DISPOSABLE_DB" "$priv" "$loadtest/jobs" >"$priv/copy.log" 2>&1 || copy_stage_rc=$?
  first_rc=$(first_nonzero "$first_rc" "$copy_stage_rc")
fi

# Stage 4: build the two diagnostic helpers; stack setup has already built its own tools.
if ((first_rc == 0)); then
  build_rc=0
  timeout --kill-after=2 300 bash -euo pipefail -c '
    src=$1 bin_dir=$2
    cd "$src/packages/envoy"
    go build -o "$bin_dir/dispatch-migrate-copy" ./cmd/dispatch-migrate-copy
    go build -o "$bin_dir/dispatch-classify-owed-docs" ./cmd/dispatch-classify-owed-docs
  ' _ "$LOADTEST_SRC" "$bin_dir" >"$priv/build.log" 2>&1 || build_rc=$?
  first_rc=$(first_nonzero "$first_rc" "$build_rc")
fi

# Stage 5: migrate ONLY dispatch_replay_classify_de491400 from 114 -> 20261210003352 without server runtime.
if ((first_rc == 0)); then
  migrate_rc=0
  migrate_started_ms=$(copy_clock_ms)
  timeout --kill-after=2 180 "$bin_dir/dispatch-migrate-copy" \
    --pg-file "$pg_file" --database-name "$DISPOSABLE_DB" >"$priv/migrate.raw" 2>&1 || migrate_rc=$?
  migrate_elapsed_ms=$(($(copy_clock_ms) - migrate_started_ms))
  copy_timing_json=$(jq -nc --argjson timing "$copy_timing_json" \
    --argjson elapsed "$migrate_elapsed_ms" --argjson rc "$migrate_rc" \
    '$timing | .step_elapsed_ms.migrate_copy = $elapsed |
      if $rc == 124 or $rc == 137 then .interrupted_step = "migrate_copy" else . end')
  emit_allowlisted_file "$allowlist" "$priv/migrate.raw" "$out_dir/migrate-copy.jsonl"
  cat "$out_dir/migrate-copy.jsonl"
  rm -f -- "$priv/migrate.raw"
  first_rc=$(first_nonzero "$first_rc" "$migrate_rc")
fi

# Stage 6: lock the disposable copy read-only at the PostgreSQL database level before classification.
if ((first_rc == 0)); then
  ro_rc=0
  timeout --kill-after=2 30 bash -euo pipefail -c '
    psql_bin=$1 pg_port=$2 db=$3
    "$psql_bin" -X -h 127.0.0.1 -p "$pg_port" -U postgres -d postgres -v ON_ERROR_STOP=1 -c "alter database $db set default_transaction_read_only = on"
  ' _ "$(jq -er .psql_bin "$priv/seed-restored.json")" "$pg_port" "$DISPOSABLE_DB" >"$priv/set-ro.log" 2>&1 || ro_rc=$?
  first_rc=$(first_nonzero "$first_rc" "$ro_rc")
fi

# Stage 7: run strictly read-only classifier under the exact 120-second hard overall bound.
if ((first_rc == 0)); then
  classify_rc=0
  run_bounded_classify_stage 120 "$allowlist" "$priv/classification-raw.json" \
    "$out_dir/classify-stdio.jsonl" "$out_dir/classification.json" \
    "$bin_dir/dispatch-classify-owed-docs" \
      --pg-file "$pg_file" \
      --expected-database "$DISPOSABLE_DB" \
      --patch-sha256 "$verified_patch_sha" \
      --seed-sha256 "$verified_seed_sha" \
      --out "$priv/classification-raw.json" || classify_rc=$?
  emit_allowlisted_line "$allowlist" "$(cat "$out_dir/classification.json")"
  first_rc=$(first_nonzero "$first_rc" "$classify_rc")
fi

# Stage 8: upload allowlisted records BEFORE cleanup stops Postgres, preserving first_rc.
write_stages_json "$out_dir/classification-stage-status.json" "$first_rc" \
  "$verify_rc" "$restore_rc" "$copy_rc" "$fixup_rc" "$build_rc" "$migrate_rc" "$ro_rc" "$classify_rc" -2 -2 "$copy_timing_json"

upload_rc=0
timeout --kill-after=2 90 bash -euo pipefail -c "$(declare -f gcs object_url upload_allowlisted); $(declare -p BUILD_BUCKET out_prefix out_dir metadata storage);
  for pair in \
    'input-verification.json:application/json' \
    'migrate-copy.jsonl:application/x-ndjson' \
    'classify-stdio.jsonl:application/x-ndjson' \
    'classification.json:application/json'; do
    name=\${pair%%:*} ctype=\${pair#*:}
    [[ -f \$out_dir/\$name ]] || continue
    upload_allowlisted \"\$name\" \"\$out_dir/\$name\" \"\$ctype\"
  done" >"$priv/upload.log" 2>&1 || upload_rc=$?
first_rc=$(first_nonzero "$first_rc" "$upload_rc")

# Stage 9: cleanup AFTER uploads, then upload final stage-status record and exit with first_rc.
rm -f -- "$pg_file"
cleanup_rc=0
if [[ -f $LOADTEST_ROOT/stack.json ]]; then
  timeout --kill-after=2 60 bash "$stack" stop >"$priv/cleanup.log" 2>&1 || cleanup_rc=$?
fi
write_stages_json "$out_dir/classification-stage-status.json" "$first_rc" \
  "$verify_rc" "$restore_rc" "$copy_rc" "$fixup_rc" "$build_rc" "$migrate_rc" "$ro_rc" "$classify_rc" "$upload_rc" "$cleanup_rc" "$copy_timing_json"
timeout --kill-after=2 30 bash -euo pipefail -c "$(declare -f gcs object_url upload_allowlisted); $(declare -p BUILD_BUCKET out_prefix out_dir metadata storage); upload_allowlisted 'classification-stage-status.json' \"\$out_dir/classification-stage-status.json\" 'application/json'" >"$priv/upload-stages.log" 2>&1 || true
emit_allowlisted_line "$allowlist" "$(cat "$out_dir/classification-stage-status.json")"

exit "$first_rc"
