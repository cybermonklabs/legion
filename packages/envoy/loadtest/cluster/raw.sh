# shellcheck shell=bash
# shellcheck disable=SC2016

RAW_SOURCE_FILE=/work/raw/source-record.json
RAW_LEDGER_FILE=/work/raw/rank-ledger.json
RAW_SOURCE_BYTES="" RAW_SOURCE_SHA256="" RAW_SNAPSHOT_SIZE=""

raw_is_run() { [ -n "$(state '.raw_snapshot.name // empty')" ]; }

raw_server_flags_refuse() {
  local flag
  for flag in rollout-at to-commit to-image fleet fleet-image rollback-after-ddl; do
    [ -z "${OPT[$flag]+set}" ] || die "$CMD: raw-build-mismatch server"
  done
}

raw_server_changes_refuse() {
  raw_is_run || return 0
  case ${CMD:-} in
    redeploy | rollout) die "$CMD: raw-build-mismatch server" ;;
  esac
  raw_server_flags_refuse
}

raw_options_check() {
  local flag
  [ -n "${OPT[from-raw-snapshot]:-}${OPT[raw-snapshot-uid]:-}${OPT[raw-source-record]:-}" ] || return 0
  [ -n "${OPT[from-raw-snapshot]:-}" ] && [ -n "${OPT[raw-snapshot-uid]:-}" ] && [ -n "${OPT[raw-source-record]:-}" ] ||
    die "tenfold: raw-input-selectors-required"
  valid pod "${OPT[from-raw-snapshot]}" && valid uid "${OPT[raw-snapshot-uid]}" || die "tenfold: raw-input-identity"
  [ "${OPT[multiple]:-}" = 1 ] && [ -n "${OPT[private-projects]+set}" ] || die "tenfold: raw-input-requires-explicit-multiple-one-and-private-projects"
  [ -n "${OPT[snapshot]:-}" ] && [ -n "${OPT[hold-before-window]:-}" ] || die "tenfold: raw-input-requires-snapshot-and-hold"
  [ "${OPT[database]:-incluster}" = incluster ] && [ -z "${OPT[no-migrate-job]:-}" ] || die "tenfold: raw-input-requires-pod-and-migration-job"
  for flag in from-snapshot seed seed-multiple seed-image reuse-copy dump-bucket dump-claim dump-prefix dump-stage-gib restore-service-account jobs recovery-point build-start baseline-documents baseline-comments baseline-asks accept-dump accept-dump-reason source-size-gib claim-multiple pg-volume; do
    [ -z "${OPT[$flag]+set}" ] || die "tenfold: raw-input-conflicting-flag"
  done
  [ -f "${OPT[raw-source-record]}" ] && [ -r "${OPT[raw-source-record]}" ] || die "tenfold: raw-source-input"
}

raw_snapshot_read() {
  local said
  said=$(kube get "$SNAPSHOT_KIND" "$1" --ignore-not-found -o json 2>/dev/null) || die "tenfold: raw-snapshot-read"
  jq -e --arg n "$1" --arg u "$2" '.metadata.name == $n and .metadata.uid == $u and .status.readyToUse == true
    and .status.error == null and (.status.restoreSize | type == "string")' <<<"${said:-null}" >/dev/null 2>&1 || die "tenfold: raw-snapshot-identity-or-readiness"
  RAW_SNAPSHOT_SIZE=$(jq -r .status.restoreSize <<<"$said")
  valid volume "$RAW_SNAPSHOT_SIZE" || die "tenfold: raw-snapshot-size"
}

raw_snapshot_volume() {
  local claims
  claims=$(kube get pvc -o name 2>/dev/null) || die "tenfold: raw-pvc-read"
  ! grep -qxF persistentvolumeclaim/data-postgres-0 <<<"$claims" || die "tenfold: raw-existing-pvc"
  raw_snapshot_read "${OPT[from-raw-snapshot]}" "${OPT[raw-snapshot-uid]}"
  printf '%s\n' "$RAW_SNAPSHOT_SIZE"
}

raw_build_equal() {
  local expected=$1 component=$2 actual=$3 want
  want=$(jq -er --arg c "$component" '.build | getpath($c | split(".")) | strings' "$expected" 2>/dev/null) || die "tenfold: raw-build-input"
  [ "$want" = "$actual" ] || die "tenfold: raw-build-mismatch $component"
}

raw_build_check() {
  local record=$1 loadgen=$2 fixture=$3 commit=$4 server=$5 listener=$6 migrate=$7 pod image
  valid commit "${LOADTEST_CLUSTER_COMMIT:-}" || die "tenfold: raw-build-mismatch rig.commit"
  raw_build_equal "$record" rig.commit "$LOADTEST_CLUSTER_COMMIT"
  pod=$(kube_read get pod "$(hostname)" -o json 2>/dev/null) || die "tenfold: raw-build-mismatch rig.image"
  image=$(jq -er --arg u "${POD_UID:-}" 'select(.metadata.uid == $u) | [.spec.containers[] | select(.name == "cluster") | .image] | select(length == 1) | .[0]' <<<"$pod" 2>/dev/null) || die "tenfold: raw-build-mismatch rig.image"
  raw_build_equal "$record" rig.image "$image"
  [ -f "$loadgen" ] || die "tenfold: raw-build-mismatch loadgen.sha256"
  [ -f "$fixture" ] || die "tenfold: raw-build-mismatch loadgen.fixturebuckets_sha256"
  raw_build_equal "$record" loadgen.sha256 "$(sha256_of "$loadgen")"
  raw_build_equal "$record" loadgen.fixturebuckets_sha256 "$(sha256_of "$fixture")"
  raw_build_equal "$record" server.commit "$commit"
  raw_build_equal "$record" server.image "$server"
  raw_build_equal "$record" listener.image "$listener"
  [ "$(jq -r '.build.migrate_image.image // ""' "$record")" = "$migrate" ] || die "tenfold: raw-build-mismatch migrate_image.image"
}

raw_source_prepare() {
  local loadgen=$1 dir=$2 commit=$3 server=$4 listener=$5 fixture=${LOADTEST_CLUSTER_FIXTUREBUCKETS:-$INCLUSTER_FIXTUREBUCKETS}
  [ -n "$IN_CLUSTER" ] || die "tenfold: raw-input-requires-in-cluster-mode"
  raw_server_flags_refuse
  install -m 600 -- "${OPT[raw-source-record]}" "$dir/raw-source-record.json" || die "tenfold: raw-source-input"
  "$loadgen" raw-source-record -mode validate -record "$dir/raw-source-record.json" -snapshot "${OPT[from-raw-snapshot]}" -uid "${OPT[raw-snapshot-uid]}" >"$dir/raw-validation.log" 2>&1 || die "tenfold: raw-source-input"
  raw_build_check "$dir/raw-source-record.json" "$loadgen" "$fixture" "$commit" "$server" "$listener" "${OPT[migrate-image]:-}"
  RAW_SOURCE_SHA256=$(sha256_of "$dir/raw-source-record.json") || die "tenfold: raw-source-hash"
  RAW_SOURCE_BYTES=$(base64 -w0 <"$dir/raw-source-record.json") || die "tenfold: raw-source-input"
}

raw_state_admit() {
  local size=$1
  [ -n "$RAW_SOURCE_SHA256" ] && [ -n "$RAW_SOURCE_BYTES" ] || die "tenfold: raw-source-receipt-missing"
  raw_snapshot_read "${OPT[from-raw-snapshot]}" "${OPT[raw-snapshot-uid]}"
  [ "$RAW_SNAPSHOT_SIZE" = "$size" ] || die "tenfold: raw-snapshot-size-changed"
  state_set '.raw_snapshot = {name: $n, uid: $u, admitted_at: $t, restore_size: $z, source_record_sha256: $h}
    | .raw_original = {source_record_b64: $b, source_record_sha256: $h, images: .images, github_fake_image: (.github_fake.image // null)} | del(.from_snapshot)' \
    --arg n "${OPT[from-raw-snapshot]}" --arg u "${OPT[raw-snapshot-uid]}" --arg t "$(utc_now)" --arg z "$size" --arg h "$RAW_SOURCE_SHA256" --rawfile b <(printf '%s' "$RAW_SOURCE_BYTES")
  run_state_keep
}

raw_source_file() {
  local file=$1
  (umask 077; state '.raw_original.source_record_b64 // empty' | base64 -d >"$file") || die "tenfold: raw-source-receipt-missing"
  [ -s "$file" ] && [ "$(sha256_of "$file")" = "$(state '.raw_snapshot.source_record_sha256 // empty')" ] &&
    [ "$(state .raw_original.source_record_sha256)" = "$(state .raw_snapshot.source_record_sha256)" ] || die "tenfold: raw-source-hash"
}

raw_source_put() {
  local file=$RUN_DIR/tmp/raw-source-record.json
  raw_source_file "$file"
  runner_exec mkdir -p /work/raw || die "tenfold: raw-private-storage"
  runner_put "$file" "$RAW_SOURCE_FILE"
}

raw_run_images_check() {
  local changed
  changed=$(jq -r --arg n "${OPT[nats-image]:-}" --arg g "${OPT[github-fake-image]:-}" '
    ((.images + {github_fake: (.github_fake.image // null)})
      | if $n == "" then . else .nats = $n end | if $g == "" then . else .github_fake = $g end) as $now
    | (.raw_original.images + {github_fake: .raw_original.github_fake_image}) as $was
    | [($now + $was) | keys[] | select($now[.] != $was[.])][0] // empty' "$STATE") || die "tenfold: raw-build-input"
  [ -z "$changed" ] || die "tenfold: raw-build-mismatch $changed"
}

raw_build_state_check() {
  raw_is_run || return 0
  local file=$RUN_DIR/tmp/raw-source-record.json listener migrate
  raw_run_images_check
  raw_source_file "$file"
  listener=$(state .images.listener)
  [ -z "${OPT[listener-image]:-}" ] || listener=$(resolve_image "${OPT[listener-image]}") || die "tenfold: raw-build-mismatch listener.image"
  migrate=${OPT[migrate-image]:-$(state '.migrate_image // empty')}
  raw_build_equal "$file" server.commit "$(state .dispatch_commit)"
  raw_build_equal "$file" server.image "$(state .images.dispatch)"
  raw_build_equal "$file" listener.image "$listener"
  [ "$(jq -r '.build.migrate_image.image // ""' "$file")" = "$migrate" ] || die "tenfold: raw-build-mismatch migrate_image.image"
}

raw_take_over_check() {
  local kept=$1 loadgen=$2 scratch file original listener migrate
  original=$(jq -r '.data["state.json"] | @base64d | fromjson | .raw_snapshot.name // empty' <<<"$kept") || die "tenfold: raw-source-receipt-missing"
  if [ -z "$original" ]; then
    [ -z "${OPT[from-raw-snapshot]:-}${OPT[raw-snapshot-uid]:-}${OPT[raw-source-record]:-}" ] || die "tenfold: raw-source-takeover-mismatch"
    return 0
  fi
  scratch=$(mktemp -d "${TMPDIR:-/tmp}/raw-takeover.XXXXXX") || die "tenfold: raw-source-private-storage"
  if (
    trap 'rm -rf -- "$scratch"' EXIT
    file=$scratch/source.json
    jq -r '.data["state.json"] | @base64d | fromjson | .raw_original.source_record_b64' <<<"$kept" | base64 -d >"$file" || die "tenfold: raw-source-receipt-missing"
    jq -r '.data["state.json"] | @base64d' <<<"$kept" >"$scratch/state.json" || die "tenfold: raw-source-receipt-missing"
    local STATE=$scratch/state.json
    [ "${OPT[from-raw-snapshot]:-}" = "$(state .raw_snapshot.name)" ] && [ "${OPT[raw-snapshot-uid]:-}" = "$(state .raw_snapshot.uid)" ] || die "tenfold: raw-source-takeover-mismatch"
    [ -f "${OPT[raw-source-record]:-}" ] && [ "$(sha256_of "${OPT[raw-source-record]}")" = "$(state .raw_snapshot.source_record_sha256)" ] &&
      [ "$(sha256_of "$file")" = "$(state .raw_original.source_record_sha256)" ] || die "tenfold: raw-source-takeover-mismatch"
    listener=$(state .images.listener)
    [ -z "${OPT[listener-image]:-}" ] || listener=$(resolve_image "${OPT[listener-image]}") || die "tenfold: raw-build-mismatch listener.image"
    migrate=${OPT[migrate-image]:-$(state '.migrate_image // empty')}
    raw_build_check "$file" "$loadgen" "${LOADTEST_CLUSTER_FIXTUREBUCKETS:-$INCLUSTER_FIXTUREBUCKETS}" "${OPT[dispatch-commit]:-$(state .dispatch_commit)}" "${OPT[dispatch-image]:-$(state .images.dispatch)}" "$listener" "$migrate"
    raw_build_equal "$file" server.commit "$(state .dispatch_commit)"
    raw_build_equal "$file" server.image "$(state .images.dispatch)"
    raw_build_equal "$file" listener.image "$(state .images.listener)"
    raw_run_images_check
  ); then return 0; else return 1; fi
}

raw_class() {
  local class
  class=$(sed -nE 's/^loadgen raw-source-record: (raw-[a-z-]+)$/\1/p' "$1") || class=""
  printf '%s\n' "${class:-raw-unclassified}"
}

raw_database_check() {
  local mode=$1 db=$2 tail=${3:-} script log=$RUN_DIR/logs/raw-$1.log
  copy_load_state
  script=$(printf 'DSN_DBNAME=%s\n%s\n/work/loadgen raw-source-record %s -mode %s %s\n' "$db" "$COPY_DSN_ENV_PREFIX" "$COPY_TARGET" "$mode" "$tail")
  (umask 077; SOURCE_DATA="" runner_exec -t 360 sh -c "$script" sh >"$log" 2>&1) || die "$CMD: $(raw_class "$log"); its private log is $log"
}

raw_disk_check() {
  local claim
  claim=$(kube get pvc -o json 2>/dev/null) || die "tenfold: raw-pvc-read"
  claim=$(jq -c '[.items[] | select(.metadata.name == "data-postgres-0")][0] // empty' <<<"$claim") || die "tenfold: raw-pvc-read"
  if [ -z "$claim" ]; then
    raw_snapshot_read "$(state .raw_snapshot.name)" "$(state .raw_snapshot.uid)"
    [ "$RAW_SNAPSHOT_SIZE" = "$(state .raw_snapshot.restore_size)" ] || die "tenfold: raw-snapshot-size-changed"
  else
    jq -e --arg l "$RUN_LABEL" --arg r "$RUN" --arg n "$(state .raw_snapshot.name)" \
      '.metadata.labels[$l] == $r and .spec.dataSource.kind == "VolumeSnapshot" and .spec.dataSource.name == $n' <<<"$claim" >/dev/null || die "tenfold: raw-pvc-not-owned"
  fi
}

raw_load() {
  local SOURCE_DATA=1
  raw_disk_check
  raw_source_put
  postgres_up
  pg_parameters_unlog
  snapshot_password_reset
  pg_as_production
  raw_database_check verify dispatch "-record $RAW_SOURCE_FILE -snapshot $(state .raw_snapshot.name) -uid $(state .raw_snapshot.uid)"
  state_set '.raw_progress.load_verified_at = $t | .raw_progress.source_record_sha256 = .raw_snapshot.source_record_sha256' --arg t "$(utc_now)"
  run_state_keep
  save_pg_settings "$RUN_DIR/postgres-settings.txt"
  psql_at postgres 'select version()' >"$RUN_DIR/postgres-version.txt" || die "tenfold: raw-version-read"
}

raw_finish() {
  local record size SOURCE_DATA=1
  [ "$(state '.raw_progress.source_record_sha256 == .raw_snapshot.source_record_sha256 and .raw_progress.load_verified_at != null')" = true ] || die "tenfold: raw-load-receipt-missing"
  psql_write dispatch 'create extension if not exists pg_stat_statements' >/dev/null || die "tenfold: raw-extension-create"
  record=$(psql_at dispatch 'select record::text from loadtest_restore.source') || die "tenfold: raw-source-read"
  size=$(psql_at dispatch "select pg_database_size('dispatch')") || die "tenfold: raw-size-read"
  [[ $size =~ ^[1-9][0-9]*$ ]] || die "tenfold: raw-size-read"
  state_set '.restore = {dump_prefix: $r.dump_prefix, snapshot: $r.snapshot_time, build_started_at: $r.build_started_at,
      restored_at: $r.restored_at, manifest_sha256: $r.manifest_sha256, release_last_migration: $r.release_last_migration,
      dump_server_version: $r.dump_server_version, copy_server_version: $r.copy_server_version, stages: ($r.stages // []), size_bytes: $z}
      + (if $r.accepted_dump == null then {} else {accept: {snapshot: $r.accepted_dump.snapshot_time, reason: $r.accepted_dump.reason}} end)' \
    --argjson r "$record" --argjson z "$size"
}

raw_manual_refuse() { ! raw_is_run || die "$CMD: raw-manual-$1-forbidden"; }

raw_ready() {
  raw_is_run || return 0
  [ "$(state '.steps.copy.ended_at != null and .steps.copy.passed_over != true and .raw_progress.ledger_compared_at != null
    and .raw_progress.source_record_sha256 == .raw_snapshot.source_record_sha256')" = true ] || die "$CMD: raw-copy-or-ledger-incomplete"
}

raw_ledger_save() {
  raw_is_run || return 0
  raw_database_check ledger-save "$COPY_RANK_DB" "-out $RAW_LEDGER_FILE"
  local file=$RUN_DIR/tmp/raw-rank-ledger.json
  (umask 077; kube_read exec "$RUNNER_POD" -c runner -- cat "$RAW_LEDGER_FILE" >"$file" 2>/dev/null) || die "copy: raw-ledger-read"
  state_set '.raw_private.rank_ledger_gzip_b64 = $b | .raw_progress.ledger_sha256 = $h | .raw_progress.ledger_saved_at = $t | del(.raw_progress.ledger_compared_at)' \
    --rawfile b <(gzip -cn <"$file" | base64 -w0) --arg h "$(sha256_of "$file")" --arg t "$(utc_now)"
  run_state_keep
}

raw_ledger_put() {
  raw_is_run || return 0
  local file=$RUN_DIR/tmp/raw-rank-ledger.json
  (umask 077; state '.raw_private.rank_ledger_gzip_b64 // empty' | base64 -d | gzip -dc >"$file" 2>/dev/null) || die "copy: raw-ledger-missing"
  [ -s "$file" ] && [ "$(sha256_of "$file")" = "$(state '.raw_progress.ledger_sha256 // empty')" ] || die "copy: raw-ledger-missing-or-changed"
  runner_exec mkdir -p /work/raw || die "copy: raw-private-storage"
  runner_put "$file" "$RAW_LEDGER_FILE"
}

raw_ledger_compare() {
  raw_is_run || return 0
  state_set 'del(.raw_progress.ledger_compared_at)'
  raw_ledger_put
  raw_database_check ledger-compare dispatch "-ledger $RAW_LEDGER_FILE"
  state_set '.raw_progress.ledger_compared_at = $t' --arg t "$(utc_now)"
  run_state_keep
}

copy_rank_absent() {
  local objects script
  objects=$(kube_read get deployments,services,pods -o json 2>/dev/null) || die "$CMD: ranking resource absence is not established"
  jq -e '[.items[] | select(.metadata.name == "dispatch-rank" or .metadata.name == "dispatch-rank-pprof"
    or .metadata.labels["dispatch-loadtest/role"] == "dispatch-rank"
    or .spec.selector["dispatch-loadtest/role"] == "dispatch-rank"
    or .spec.selector.matchLabels["dispatch-loadtest/role"] == "dispatch-rank")] | length == 0' <<<"$objects" >/dev/null 2>&1 || die "$CMD: ranking resources remain"
  copy_load_state
  script=$(printf 'DSN_DBNAME=dispatch\n%s\n/work/loadgen raw-source-record %s -mode rank-absent\n' "$COPY_DSN_ENV_PREFIX" "$COPY_TARGET")
  (umask 077; SOURCE_DATA="" runner_exec -t 360 sh -c "$script" sh >"$RUN_DIR/logs/rank-absence.log" 2>&1) || die "$CMD: ranking database absence is not established; its private log is $RUN_DIR/logs/rank-absence.log"
}

copy_rank_cleanup() {
  delete_dispatch_rank
  RANK_DISPATCH_UP=""
  copy_detached copy-rank-drop 3600 "loadgen copy -drop-rank-copy" "$(copy_script copy-rank-drop dispatch -drop-rank-copy "")"
  copy_rank_absent
}
