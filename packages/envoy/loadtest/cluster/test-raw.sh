# shellcheck shell=bash
# shellcheck disable=SC2154,SC2016

raw_test_state() {
  CMD=tenfold NS=$ns RUN=lt-20261220t100000-abcd
  set_run "$RUN"
  RUNNER_POD=$runner_pod
  mkdir -p "$RUN_DIR/logs" "$RUN_DIR/tmp" "$RUN_DIR/steps" "$RUN_DIR/stage-logs"
  jq -n --arg n "$NS" --arg r "$RUN" --arg p "$RUNNER_POD" --arg c "$commit_ok" --argjson tier "$(pg_tier 4 16)" \
    '{namespace:$n,run:$r,runner_pod:$p,database:"incluster",dispatch_commit:$c,postgres:($tier + {volume:"20Gi"}),
      images:{dispatch:"example.io/server@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",listener:"example.io/listener@sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"},
      secrets:{pg_password:"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},oidc_key:{kid:"present"}}' >"$STATE"
  jq -n --arg r "$RUN" --arg u "$POD_UID" '{metadata:{name:"dispatch-loadtest-lock"},data:{run:$r,"holder-pod":"test-worker-0","holder-uid":$u}}' >"$fake/lock.json"
}

raw_test_record() {
  local file=$1
  jq -n --arg c "$commit_ok" --arg l "$(sha256_of "$LOADGEN")" --arg f "$(sha256_of "$FIXTUREBUCKETS")" \
    '{version:1,snapshot:{name:"example-raw",uid:"11111111-2222-3333-4444-555555555555"},restore:{kind:"dump",snapshot_time:"2026-12-19T03:00:00.123456789Z",build_started_at:"2026-12-19T10:00:00Z",restored_at:"2026-12-19T12:00:00Z",dump_prefix:"dumps/example/",manifest_sha256:("a" * 64),release_last_migration:"example-release",dump_server_version:"18.7 source",copy_server_version:"18.7 copy",accepted_dump:{snapshot_time:"2026-12-19T03:00:00.123456789Z",age_hours:7,reason:"synthetic fixture"}},initial_ledger:{count:2,last_version:"20261217112819"},
      build:{rig:{commit:$c,tree:("b" * 40),image:("example.io/rig@sha256:" + ("a" * 64))},loadgen:{sha256:$l,fixturebuckets_sha256:$f,migrations_tree:("c" * 40)},server:{commit:$c,tree:("d" * 40),image:("example.io/server@sha256:" + ("b" * 64)),migrations_tree:("e" * 40)},listener:{commit:("f" * 40),tree:("a" * 40),image:("example.io/listener@sha256:" + ("c" * 64))},migrate_image:null,evidence:"dispatch://TEST-1/artifact/example-build@v1"}}' >"$file"
  jq -n '{metadata:{name:"example-raw",uid:"11111111-2222-3333-4444-555555555555"},status:{readyToUse:true,restoreSize:"20Gi"}}' >"$fake/snapshot.example-raw.json"
}

raw_test_pin() {
  local file=$1
  RAW_SOURCE_SHA256=$(sha256_of "$file") RAW_SOURCE_BYTES=$(base64 -w0 <"$file")
  OPT=([from-raw-snapshot]=example-raw [raw-snapshot-uid]=11111111-2222-3333-4444-555555555555 [raw-source-record]="$file" [multiple]=1 [private-projects]=none [snapshot]=1 [hold-before-window]=1)
  raw_state_admit 20Gi
}

raw_test_refuses() {
  local why=$1
  shift
  if ("$@") >"$tmp/out" 2>&1; then fail "accepted $why"; fi
  grep -qF "$why" "$tmp/out" || fail "refusal lacks $why: $(cat "$tmp/out")"
  ! grep -qF PRIVATE-raw "$tmp/out" || fail "refusal printed private input"
}

part_raw_admission() {
  reset_fake
  (
    source "$cluster"
    CLUSTER_ROOT=$tmp/raw-admission
    raw_test_state
    printf '#!/bin/sh\nexit 0\n' >"$LOADGEN"
    cp "$LOADGEN" "$FIXTUREBUCKETS"
    local record=$RUN_DIR/tmp/source.json flag good changed
    raw_test_record "$record"
    raw_test_pin "$record"
    good=$(declare -p OPT)
    raw_options_check
    [ "$(raw_snapshot_volume)" = 20Gi ] || fail "raw snapshot size not admitted"
    for flag in from-raw-snapshot raw-snapshot-uid raw-source-record multiple private-projects snapshot hold-before-window; do
      eval "$good"
      unset 'OPT[$flag]'
      raw_test_refuses raw-input raw_options_check
    done
    for flag in from-snapshot seed dump-bucket dump-claim dump-prefix dump-stage-gib recovery-point build-start reuse-copy no-migrate-job; do
      eval "$good"
      OPT[$flag]=example
      raw_test_refuses raw-input raw_options_check
    done
    eval "$good"
    OPT[multiple]=2
    raw_test_refuses raw-input-requires-explicit-multiple-one raw_options_check
    eval "$good"
    FAKE_PVCS=data-postgres-0 raw_test_refuses raw-existing-pvc raw_snapshot_volume
    OPT[raw-snapshot-uid]=11111111-2222-3333-4444-555555555556
    raw_test_refuses raw-snapshot-identity-or-readiness raw_snapshot_volume
    eval "$good"
    for changed in '.status.error = {message:"PRIVATE-raw"}' '.status.readyToUse = false' '.status.restoreSize = "20G"'; do
      jq "$changed" "$fake/snapshot.example-raw.json" >"$tmp/raw-snapshot.json"
      mv "$fake/snapshot.example-raw.json" "$tmp/raw-snapshot-original.json"
      cp "$tmp/raw-snapshot.json" "$fake/snapshot.example-raw.json"
      raw_test_refuses raw-snapshot raw_snapshot_volume
      mv "$tmp/raw-snapshot-original.json" "$fake/snapshot.example-raw.json"
    done
    CMD=up
    raw_test_refuses 'holds no label' snapshot_volume example-raw
    local image=example.io/rig@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
    run_cluster run-job --name example --namespace "$ns" --image "$image" --active-deadline-seconds 3600 -- tenfold --raw-source-record "$record"
    ((RC == 0)) || fail "raw carried-file render failed: $(cat "$tmp/out")"
    jq -r '.items[] | select(.kind == "ConfigMap") | .binaryData["raw-source-record"]' "$tmp/out" | base64 -d >"$tmp/raw-carried.json"
    cmp -s "$record" "$tmp/raw-carried.json" || fail "run-job changed raw source bytes"
    jq -e '.items[] | select(.kind == "Job") | .spec.template.spec.containers[0].args | index("/etc/loadtest-run-job/raw-source-record/source.json") != null' "$tmp/out" >/dev/null || fail "run-job did not replace raw local path"
    ! grep -qE ' (create|apply|patch|delete|scale) ' "$fake/kubectl.log" || fail "admission cases mutated cluster state"
  )
  pass "raw admission requires explicit onefold selectors and refuses wrong UID, ready-with-error, existing disk and finished adoption; run-job carries exact bytes"
}

part_raw_bindings() {
  reset_fake
  (
    source "$cluster"
    CLUSTER_ROOT=$tmp/raw-bindings
    raw_test_state
    printf '#!/bin/sh\nexit 0\n' >"$LOADGEN"
    cp "$LOADGEN" "$FIXTUREBUCKETS"
    local record=$RUN_DIR/tmp/source.json server listener kept lock changed
    raw_test_record "$record"
    raw_test_pin "$record"
    server=$(state .images.dispatch) listener=$(state .images.listener)
    LOADTEST_CLUSTER_COMMIT=$commit_ok
    raw_build_check "$record" "$LOADGEN" "$FIXTUREBUCKETS" "$commit_ok" "$server" "$listener" ""
    kept=$(cat "$fake/run-state.json") lock=$(cat "$fake/lock.json")
    raw_take_over_check "$kept" "$LOADGEN"
    for changed in rig.commit rig.image loadgen.sha256 loadgen.fixturebuckets_sha256 server.commit server.image listener.image; do
      jq --arg p "$changed" 'setpath(("build." + $p | split(".")); "different")' "$record" >"$RUN_DIR/tmp/wrong.json"
      raw_test_refuses "raw-build-mismatch $changed" raw_build_check "$RUN_DIR/tmp/wrong.json" "$LOADGEN" "$FIXTUREBUCKETS" "$commit_ok" "$server" "$listener" ""
    done
    printf 'changed\n' >>"$LOADGEN"
    raw_test_refuses 'raw-build-mismatch loadgen.sha256' raw_take_over_check "$kept" "$LOADGEN"
    printf '#!/bin/sh\nexit 0\n' >"$LOADGEN"
    printf 'changed\n' >>"$record"
    raw_test_refuses raw-source-takeover-mismatch raw_take_over_check "$kept" "$LOADGEN"
    [ "$(cat "$fake/lock.json")" = "$lock" ] || fail "raw takeover refusal changed lock"
    local original=$RUN_DIR/tmp/original.json
    raw_source_file "$original"
    cp "$original" "$record"
    for changed in nats-image github-fake-image; do
      OPT[$changed]=example.io/other@sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd
      raw_test_refuses 'raw-build-mismatch' raw_take_over_check "$kept" "$LOADGEN"
      unset 'OPT[$changed]'
    done
    state_set '.images.postgres = "example.io/other@sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"'
    raw_test_refuses 'raw-build-mismatch postgres' raw_build_state_check
    state_set '.images.postgres = .raw_original.images.postgres | if .images.postgres == null then del(.images.postgres) else . end'
    OPT[migrate-image]=example.io/fallback@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
    raw_test_refuses 'raw-build-mismatch migrate_image.image' copy_migrate_image
    unset 'OPT[migrate-image]'
    OPT[listener-image]=example.io/listener@sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd
    raw_test_refuses 'raw-build-mismatch listener.image' held_bus_up
    unset 'OPT[listener-image]'
    for changed in rollout-at to-commit to-image fleet fleet-image rollback-after-ddl; do
      OPT[$changed]=example
      raw_test_refuses 'raw-build-mismatch server' raw_server_changes_refuse
      unset 'OPT[$changed]'
    done
    for CMD in rollout redeploy; do raw_test_refuses 'raw-build-mismatch server' raw_server_changes_refuse; done
    ! grep -qE ' (patch|delete|scale) ' "$fake/kubectl.log" || fail "binding refusal mutated cluster state"
  )
  pass "raw build and takeover compare selected binary hashes and fixed image inputs before mutation and refuse replacement arms"
}

part_raw_state() {
  reset_fake
  (
    source "$cluster"
    CLUSTER_ROOT=$tmp/raw-state
    raw_test_state
    printf '#!/bin/sh\nexit 0\n' >"$LOADGEN"
    cp "$LOADGEN" "$FIXTUREBUCKETS"
    local record=$RUN_DIR/tmp/source.json source_hash stages old=2026-12-19T12:00:00Z command
    raw_test_record "$record"
    raw_test_pin "$record"
    jq '.restore + {stages:[{name:"analyze",started_at:"2026-12-19T11:00:00Z",ended_at:"2026-12-19T12:00:00Z",bytes:0}]}' "$record" >"$fake/restore-source"
    source_hash=$(sha256_of "$fake/restore-source")
    FAKE_RAW_FAIL_MODE=verify raw_test_refuses raw-verify-mismatch raw_load
    [ -z "$(state '.raw_progress.load_verified_at // empty')" ] || fail "failed load recorded success"
    grep -qF PRIVATE-raw "$RUN_DIR/logs/raw-verify.log" || fail "raw failure lost private diagnostics"
    raw_load
    held_step_end load '{}'
    raw_finish
    held_step_end finish '{}'
    [ "$(state .restore.restored_at)" = "$old" ] || fail "raw finish replaced original restored time"
    [ "$(sha256_of "$fake/restore-source")" = "$source_hash" ] || fail "raw load or finish rewrote disk provenance"
    jq -e '.restore.accept == {snapshot:"2026-12-19T03:00:00.123456789Z",reason:"synthetic fixture"} and .restore.size_bytes == 10737418240 and .steps.copy == null and .steps.snapshot == null and .from_snapshot == null' "$STATE" >/dev/null || fail "raw finish changed acceptance or completed later stages"
    grep -qF 'create extension if not exists pg_stat_statements' "$fake/kubectl.log" || fail "raw finish skipped missing pg_stat_statements"
    for command in load finish copy; do
      HELD_FAILED_STEP=$command HELD_NEXT=""
      held_command repeat go-on
      [ -z "$HELD_NEXT" ] || fail "raw $command failure passed over"
    done
    raw_test_refuses raw-manual-restore-forbidden raw_manual_refuse restore
    raw_test_refuses raw-manual-copy-forbidden raw_manual_refuse copy
    raw_test_refuses raw-copy-or-ledger-incomplete raw_ready
    state_set '.steps.copy.ended_at = "2026-12-20T10:00:00Z"'
    raw_test_refuses raw-copy-or-ledger-incomplete raw_ready
    raw_ledger_save
    FAKE_RAW_FAIL_MODE=ledger-compare raw_test_refuses raw-ledger-compare-mismatch raw_ledger_compare
    raw_test_refuses raw-copy-or-ledger-incomplete raw_ready
    raw_ledger_compare
    raw_ready
    state_set 'del(.raw_private.rank_ledger_gzip_b64)'
    raw_test_refuses raw-ledger-missing raw_ledger_put
    [ "$(grep -c '^verify$' "$fake/raw-modes")" = 2 ] || fail "post-copy helpers compared the initial ledger again"
    HELD_KEEP=1 RUN_TAKEN=1 JOB_DEADLINE_SECONDS=1200 JOB_STARTED=$((EPOCHSECONDS - 1))
    raw_test_refuses 'raw run retained at the Job deadline' held_wait synthetic repeat
    [ -f "$fake/run-state.json" ] && [ -f "$fake/lock.json" ] || fail "raw deadline discarded owned state"
  )
  pass "raw load failures stay private, finish preserves original provenance and acceptance, failed stages cannot pass, and copy requires retained ledger equality"
}

part_raw_absence() {
  reset_fake
  (
    source "$cluster"
    CLUSTER_ROOT=$tmp/raw-absence
    raw_test_state
    local kind
    copy_rank_absent
    for kind in Deployment Service Pod; do
      printf '%s\n' "$kind" >"$fake/rank-resources"
      raw_test_refuses 'ranking resources remain' copy_rank_absent
    done
    rm -- "$fake/rank-resources"
    : >"$fake/rank-database"
    raw_test_refuses 'ranking database absence is not established' copy_rank_absent
    rm -- "$fake/rank-database"
    copy_rank_absent
  )
  pass "the independent absence guard refuses a remaining rank Deployment, Service, pod or database"
}

part_raw_capture() {
  reset_fake
  local dir=$tmp/raw-capture document script status child
  mkdir -p "$dir/bin" "$dir/private" "$dir/data"
  document=$(cat "$here/manifests/postgres.yaml")
  script=$(container_script <<<"$document")
  printf '#!/bin/sh\nprintf started >"$RAW_CAPTURE_DIR/started"\nprintf "PRIVATE-raw stdout\\n"\nprintf "PRIVATE-raw stderr\\n" >&2\nexit 3\n' >"$dir/bin/docker-entrypoint.sh"
  printf '#!/bin/sh\nprintf "Database cluster state:               shut down\\n"\n' >"$dir/bin/pg_controldata"
  chmod +x "$dir/bin/docker-entrypoint.sh" "$dir/bin/pg_controldata"
  script=${script//\/private-log/$dir/private}
  status=0
  RAW_CAPTURE_DIR=$dir PGDATA=$dir/data PATH=$dir/bin:$PATH sh -c "$script" postgres >"$dir/out" 2>&1 || status=$?
  { ((status == 3)) && [ -f "$dir/started" ] && ! grep -qF PRIVATE-raw "$dir/out" && grep -qF PRIVATE-raw "$dir/private/startup.log"; } ||
    fail "raw entrypoint failure escaped private capture or lost its status: $(cat "$dir/out")"
  rm -- "$dir/started" "$dir/private/startup.log"
  mkdir "$dir/private/startup.log"
  status=0
  RAW_CAPTURE_DIR=$dir PGDATA=$dir/data PATH=$dir/bin:$PATH sh -c "$script" postgres >"$dir/out" 2>&1 || status=$?
  { ((status != 0)) && [ ! -e "$dir/started" ] && grep -qxF 'postgres: private capture could not be opened' "$dir/out"; } ||
    fail "raw entrypoint started before private redirection was established: $(cat "$dir/out")"
  rmdir "$dir/private/startup.log"
  printf '#!/bin/sh\nprintf started >"$RAW_CAPTURE_DIR/started"\nprintf "PRIVATE-raw collector failed\\n" >&2\nexit 74\n' >"$dir/bin/docker-entrypoint.sh"
  status=0
  RAW_CAPTURE_DIR=$dir PGDATA=$dir/data PATH=$dir/bin:$PATH sh -c "$script" postgres >"$dir/out" 2>&1 || status=$?
  { ((status == 74)) && ! grep -qF PRIVATE-raw "$dir/out" && grep -qF PRIVATE-raw "$dir/private/startup.log"; } ||
    fail "collector failure escaped private capture or changed its exit"
  local name
  for name in raw_capture raw-load raw_finish; do
    [ -n "$name" ] || fail "empty capture case"
  done
  run_cluster status --namespace "$ns"
  ((RC == 0)) || fail "capture case status exited $RC"
  pass "raw Postgres starts only after private redirection opens and preserves entrypoint and collector failures without exporting their text"
}
