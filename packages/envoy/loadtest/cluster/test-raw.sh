# shellcheck shell=bash
# shellcheck disable=SC2154,SC2016,SC2034

readonly raw_test_uid=11111111-2222-3333-4444-555555555555
readonly raw_test_server=example.io/server@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
readonly raw_test_listener=example.io/listener@sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc
readonly raw_test_other=example.io/other@sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd

raw_test_state() {
  export LOADTEST_CLUSTER_ROOT=$tmp/root-$1
  CLUSTER_ROOT=$LOADTEST_CLUSTER_ROOT CMD=tenfold NS=$ns RUN=lt-20261220t100000-abcd
  set_run "$RUN"
  RUNNER_POD=$runner_pod
  mkdir -p "$RUN_DIR/logs" "$RUN_DIR/tmp" "$RUN_DIR/steps" "$RUN_DIR/stage-logs"
  jq -n --arg n "$NS" --arg r "$RUN" --arg p "$RUNNER_POD" --arg c "$commit_ok" --arg s "$raw_test_server" --arg l "$raw_test_listener" --argjson tier "$(pg_tier 4 16)" \
    '{namespace:$n,run:$r,runner_pod:$p,database:"incluster",dispatch_commit:$c,postgres:($tier + {volume:"20Gi"}),
      images:{dispatch:$s,listener:$l,nats:"example.io/nats@sha256:example",postgres:"example.io/postgres@sha256:example"},
      secrets:{pg_password:"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},oidc_key:{kid:"present"}}' >"$STATE"
  jq -n --arg r "$RUN" --arg u "$POD_UID" '{metadata:{name:"dispatch-loadtest-lock"},data:{run:$r,"holder-pod":"test-worker-0","holder-uid":$u}}' >"$fake/lock.json"
  printf '#!/bin/sh\n# loadgen\nexit 0\n' >"$LOADGEN"
  printf '#!/bin/sh\n# fixturebuckets\nexit 0\n' >"$FIXTUREBUCKETS"
  chmod 755 "$LOADGEN" "$FIXTUREBUCKETS"
}

raw_test_record() {
  local file=$1 loadgen=${2:-$LOADGEN} fixturebuckets=${3:-$FIXTUREBUCKETS}
  jq -n --arg u "$raw_test_uid" --arg c "$commit_ok" --arg s "$raw_test_server" --arg i "$raw_test_listener" --arg l "$(sha256_of "$loadgen")" --arg f "$(sha256_of "$fixturebuckets")" \
    '{version:1,snapshot:{name:"example-raw",uid:$u},restore:{kind:"dump",snapshot_time:"2026-12-19T03:00:00.123456789Z",build_started_at:"2026-12-19T10:00:00Z",restored_at:"2026-12-19T12:00:00Z",dump_prefix:"dumps/example/",manifest_sha256:("a" * 64),release_last_migration:"example-release",dump_server_version:"18.7 source",copy_server_version:"18.7 copy",accepted_dump:{snapshot_time:"2026-12-19T03:00:00.123456789Z",age_hours:7,reason:"synthetic fixture"}},initial_ledger:{count:2,last_version:"20261217112819"},
      build:{rig:{commit:$c,tree:("b" * 40),image:("example.io/rig@sha256:" + ("a" * 64))},loadgen:{sha256:$l,fixturebuckets_sha256:$f,migrations_tree:("c" * 40)},server:{commit:$c,tree:("d" * 40),image:$s,migrations_tree:("e" * 40)},listener:{commit:("f" * 40),tree:("a" * 40),image:$i},migrate_image:null,evidence:"dispatch://TEST-1/artifact/example-build@v1"}}' >"$file"
  jq -n --arg u "$raw_test_uid" '{metadata:{name:"example-raw",uid:$u},status:{readyToUse:true,restoreSize:"20Gi"}}' >"$fake/snapshot.example-raw.json"
}

raw_test_options() {
  OPT=([from-raw-snapshot]=example-raw [raw-snapshot-uid]=$raw_test_uid [raw-source-record]="$1" [multiple]=1 [private-projects]="$2" [snapshot]=1 [hold-before-window]=1)
}

raw_test_pin() {
  raw_test_options "$1" none
  RAW_SOURCE_SHA256=$(sha256_of "$1") RAW_SOURCE_BYTES=$(base64 -w0 <"$1")
  raw_state_admit 20Gi
}

raw_test_source() { jq '.restore + {stages:[{name:"analyze",started_at:"2026-12-19T11:00:00Z",ended_at:"2026-12-19T12:00:00Z",bytes:0}]}' "$1" >"$fake/restore-source"; }

raw_test_refuses() {
  local why=$1
  shift
  if ("$@") >"$tmp/out" 2>&1; then fail "accepted $why"; fi
  grep -qF -- "$why" "$tmp/out" || fail "refusal lacks $why: $(cat "$tmp/out")"
  ! grep -qE 'PRIVATE-raw|ACME|BETA|ZULU' "$tmp/out" || fail "refusal printed private input: $(cat "$tmp/out")"
}

raw_test_command_refuses() {
  local why=$1
  shift
  # A tenfold that is wrongly admitted holds until its Job's deadline.
  FAKE_PG_START_FAIL_ONCE=1 LOADTEST_JOB_DEADLINE_SECONDS=1205 run_cluster "$@"
  { ((RC != 0)) && grep -qF -- "$why" "$tmp/out"; } || fail "not refused with '$why' (exit $RC): cluster.sh $*: $(tail -n 3 "$tmp/out")"
}

raw_test_unchanged() {
  local said
  said=$(awk -v b="$1" 'NR > b && / (create|apply|patch|delete|scale) / && !/ auth can-i /' "$fake/kubectl.log")
  [ -z "$said" ] || fail "a refusal changed the cluster: $said"
}

raw_test_tenfold() {
  local built=$tmp/raw-built
  reset_fake
  rm -rf -- "$fake/pgdisk"
  mkdir -p "$built"
  go build -o "$built/loadgen" ./loadtest
  go build -o "$built/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
  chmod 755 "$built"/*
  export LOADTEST_CLUSTER_ROOT=$tmp/root-$1 FAKE_FAST_SLEEP=$replay_fast_sleep FAKE_MIGRATE=carries
  export LOADTEST_CLUSTER_IN_CLUSTER=1 "LOADTEST_CLUSTER_LOADGEN=$built/loadgen" "LOADTEST_CLUSTER_FIXTUREBUCKETS=$built/fixturebuckets" "LOADTEST_CLUSTER_COMMIT=$commit_ok"
  export "${pod_dsn_env[@]}"
  (
    source "$cluster"
    raw_test_record "$tmp/raw-source.json" "$built/loadgen" "$built/fixturebuckets"
    raw_test_source "$tmp/raw-source.json"
  )
  held_args
  HELD_FLAGS=("${up_args[@]}" --dispatch-commit "$commit_ok" --dispatch-image "$raw_test_server" --listener-image "$raw_test_listener" "${HELD_FLAGS[@]:$((${#up_args[@]} + 8))}"
    --from-raw-snapshot example-raw --raw-snapshot-uid "$raw_test_uid" --raw-source-record "$tmp/raw-source.json" --multiple 1 --snapshot --hold-before-window)
}

part_raw_admission() {
  local HELD_FLAGS
  raw_test_tenfold raw-admission
  raw_test_command_refuses raw-snapshot-identity-or-readiness tenfold "${HELD_FLAGS[@]/$raw_test_uid/11111111-2222-3333-4444-555555555556}"
  cp -- "$LOADTEST_CLUSTER_FIXTUREBUCKETS" "$tmp/raw-file"
  printf '\n' >>"$LOADTEST_CLUSTER_FIXTUREBUCKETS"
  raw_test_command_refuses 'raw-build-mismatch loadgen.fixturebuckets_sha256' tenfold "${HELD_FLAGS[@]}"
  cp -- "$tmp/raw-file" "$LOADTEST_CLUSTER_FIXTUREBUCKETS"
  raw_test_command_refuses 'tenfold: --private-projects <keys|none> is required' tenfold "${HELD_FLAGS[@]/--private-projects/--report-note}"
  [ ! -f "$fake/lock.json" ] || fail "a refused raw admission took the lock"
  (
    source "$cluster"
    raw_test_state raw-admission
    local record=$RUN_DIR/tmp/source.json costs=$tmp/raw-costs.json flag good changed
    raw_test_record "$record"
    raw_test_options "$record" none
    good=$(declare -p OPT)
    raw_options_check
    [ "$(raw_snapshot_volume)" = 20Gi ] || fail "raw snapshot size not admitted"
    for flag in from-raw-snapshot raw-snapshot-uid raw-source-record multiple snapshot hold-before-window; do
      eval "$good"
      unset 'OPT[$flag]'
      raw_test_refuses raw-input raw_options_check
    done
    for flag in from-snapshot seed dump-bucket dump-claim dump-prefix dump-stage-gib recovery-point build-start reuse-copy; do
      eval "$good"
      OPT[$flag]=example
      raw_test_refuses raw-input-conflicting-flag raw_options_check
    done
    for flag in database=cloudsql no-migrate-job=1; do
      eval "$good"
      OPT[${flag%%=*}]=${flag#*=}
      raw_test_refuses raw-input-requires-pod-and-migration-job raw_options_check
    done
    for flag in rollout-at to-commit to-image fleet fleet-image rollback-after-ddl; do
      eval "$good"
      OPT[$flag]=example
      raw_test_refuses 'raw-build-mismatch server' raw_options_check
    done
    eval "$good"
    OPT[multiple]=2
    raw_test_refuses raw-input-requires-explicit-multiple-one raw_options_check
    eval "$good"
    IN_CLUSTER="" raw_test_refuses raw-input-requires-in-cluster-mode raw_options_check
    eval "$good"
    FAKE_PVCS=data-postgres-0 raw_test_refuses raw-existing-pvc raw_snapshot_volume
    OPT[raw-snapshot-uid]=11111111-2222-3333-4444-555555555556
    raw_test_refuses raw-snapshot-identity-or-readiness raw_snapshot_volume
    eval "$good"
    cp -- "$fake/snapshot.example-raw.json" "$tmp/raw-snapshot-original.json"
    for changed in '.status.error = {message:"PRIVATE-raw"}|identity-or-readiness' '.status.readyToUse = false|identity-or-readiness' '.status.restoreSize = "20G"|size'; do
      jq "${changed%|*}" "$tmp/raw-snapshot-original.json" >"$fake/snapshot.example-raw.json"
      raw_test_refuses "raw-snapshot-${changed##*|}" raw_snapshot_volume
    done
    cp -- "$tmp/raw-snapshot-original.json" "$fake/snapshot.example-raw.json"
    raw_test_refuses 'holds no label' snapshot_volume example-raw
    local image=example.io/rig@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
    { printf '{"fill":"'; head -c 1000000 /dev/zero | tr '\0' x; printf '"}\n'; } >"$costs"
    run_cluster run-job --name example --namespace "$ns" --image "$image" --active-deadline-seconds 3600 -- tenfold --github-fake-graphql-costs "$costs" --raw-source-record "$record"
    ((RC == 0)) || fail "raw carried-file render beside a 1 MB cost file failed: $(tail -c 400 "$tmp/out")"
    jq -r '.items[] | select(.kind == "ConfigMap") | .binaryData["raw-source-record"]' "$tmp/out" | base64 -d | cmp -s - "$record" || fail "run-job changed raw source bytes"
    jq -r '.items[] | select(.kind == "ConfigMap") | .binaryData["github-fake-graphql-costs"]' "$tmp/out" | base64 -d | cmp -s - "$costs" || fail "run-job lost the cost file beside the raw source record"
    jq -e '.items[] | select(.kind == "Job") | .spec.template.spec.containers[0].args | index("/etc/loadtest-run-job/raw-source-record/source.json") != null' "$tmp/out" >/dev/null || fail "run-job did not replace raw local path"
    raw_test_unchanged 0
  )
  pass "raw admission requires explicit onefold selectors and refuses wrong UID, ready-with-error, existing disk and finished adoption; run-job carries exact bytes"
}

part_raw_bindings() {
  reset_fake
  (
    source "$cluster"
    raw_test_state raw-bindings
    local record=$RUN_DIR/tmp/source.json wrong=$RUN_DIR/tmp/wrong.json admit=$RUN_DIR/tmp/admit selected=$tmp/raw-selected line changed flag good kept lock mark replay
    mkdir -p "$admit" "$selected"
    cp -- "$LOADGEN" "$selected/loadgen"
    cp -- "$FIXTUREBUCKETS" "$selected/fixturebuckets"
    export "LOADTEST_CLUSTER_LOADGEN=$selected/loadgen" "LOADTEST_CLUSTER_FIXTUREBUCKETS=$selected/fixturebuckets" "LOADTEST_CLUSTER_COMMIT=$commit_ok"
    prepare() { raw_source_prepare "$LOADTEST_CLUSTER_LOADGEN" "$admit" "$commit_ok" "$raw_test_server" "$raw_test_listener"; }

    raw_test_record "$record"
    raw_test_options "$record" ACME,BETA
    good=$(declare -p OPT)
    for changed in rig.commit rig.image loadgen.sha256 loadgen.fixturebuckets_sha256 server.commit server.image listener.image migrate_image.image; do
      jq --arg p "$changed" 'setpath(("build." + $p | split(".")); "different")' "$record" >"$wrong"
      OPT[raw-source-record]=$wrong
      raw_test_refuses "raw-build-mismatch $changed" prepare
    done
    eval "$good"
    printf '#!/bin/sh\n: >"%s"\n' "$tmp/raw-ran" >"$selected/loadgen"
    raw_test_refuses 'raw-build-mismatch loadgen.sha256' prepare
    [ ! -e "$tmp/raw-ran" ] || fail "admission ran a loadgen that the record does not name"
    printf '#!/bin/sh\necho "PRIVATE-raw record"\nexit 1\n' >"$selected/loadgen"
    raw_test_record "$wrong" "$selected/loadgen"
    OPT[raw-source-record]=$wrong
    raw_test_refuses raw-source-input prepare
    cp -- "$LOADGEN" "$selected/loadgen"
    eval "$good"
    prepare
    raw_state_admit 20Gi

    lock=$(cat "$fake/lock.json") kept=$(cat "$fake/run-state.json") mark=$(wc -l <"$fake/kubectl.log")
    for line in "from-raw-snapshot|example-other|raw-source-takeover-mismatch" "raw-snapshot-uid|11111111-2222-3333-4444-555555555556|raw-source-takeover-mismatch" \
      "private-projects|ACME,BETA,ZULU|raw-private-projects-takeover-mismatch" "dispatch-commit|$(printf 'd%.0s' {1..40})|raw-build-mismatch server.commit" \
      "dispatch-image|$raw_test_other|raw-build-mismatch server.image" "listener-image|$raw_test_other|raw-build-mismatch listener.image" \
      "migrate-image|$raw_test_other|raw-build-mismatch migrate_image.image" "nats-image|$raw_test_other|raw-build-mismatch nats" \
      "github-fake-image|$raw_test_other|raw-build-mismatch github_fake"; do
      eval "$good"
      OPT[${line%%|*}]=$(cut -d'|' -f2 <<<"$line")
      raw_test_refuses "${line##*|}" held_take_over "$RUN"
    done
    for flag in from-raw-snapshot raw-snapshot-uid raw-source-record; do
      eval "$good"
      unset 'OPT[$flag]'
      raw_test_refuses raw-source-takeover-mismatch held_take_over "$RUN"
    done
    eval "$good"
    for line in '.dispatch_commit|raw-build-mismatch server.commit' '.images.dispatch|raw-build-mismatch server.image' '.images.listener|raw-build-mismatch listener' \
      '.images.postgres|raw-build-mismatch postgres' '.migrate_image|raw-build-mismatch migrate_image.image' '.raw_original.source_record_b64|raw-source-hash'; do
      jq '.data["state.json"] |= (@base64d | fromjson | '"${line%%|*}"' = "ZGlmZmVyZW50" | tojson | @base64)' <<<"$kept" >"$fake/run-state.json"
      raw_test_refuses "${line##*|}" held_take_over "$RUN"
    done
    jq '.data["state.json"] |= (@base64d | fromjson | del(.raw_snapshot, .raw_original) | tojson | @base64)' <<<"$kept" >"$fake/run-state.json"
    raw_test_refuses raw-source-takeover-mismatch held_take_over "$RUN"
    printf '%s\n' "$kept" >"$fake/run-state.json"
    for line in "$selected/loadgen|raw-build-mismatch loadgen.sha256" "$selected/fixturebuckets|raw-build-mismatch loadgen.fixturebuckets_sha256" "$record|raw-source-takeover-mismatch"; do
      cp -- "${line%%|*}" "$tmp/raw-file"
      printf '\n' >>"${line%%|*}"
      raw_test_refuses "${line##*|}" held_take_over "$RUN"
      cp -- "$tmp/raw-file" "${line%%|*}"
    done
    [ "$(cat "$fake/lock.json")" = "$lock" ] || fail "a refused take-over changed the lock"
    raw_test_unchanged "$mark"
    raw_take_over_check "$kept" "$LOADTEST_CLUSTER_LOADGEN"

    eval "$good"
    OPT[migrate-image]=$raw_test_other
    raw_test_refuses 'raw-build-mismatch migrate_image.image' copy_migrate_image
    for line in "listener-image|listener.image" "nats-image|nats"; do
      eval "$good"
      OPT[${line%%|*}]=$raw_test_other
      raw_test_refuses "raw-build-mismatch ${line##*|}" held_bus_up
    done
    for flag in rollout-at to-commit to-image fleet fleet-image rollback-after-ddl; do
      eval "$good"
      OPT[$flag]=example
      raw_test_refuses 'raw-build-mismatch server' use_run
    done
    replay=(replay-mix --namespace "$ns" example --mix "$replay_mix_file" "${embed_args[@]}" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m)
    raw_test_command_refuses 'rollout: raw-build-mismatch server' rollout --namespace "$ns" --to-commit "$commit_ok"
    raw_test_command_refuses 'redeploy: raw-build-mismatch server' redeploy --namespace "$ns" --dispatch-commit "$commit_ok"
    raw_test_command_refuses 'replay-mix: raw-build-mismatch server' "${replay[@]}" --rollout-at 30s --to-commit "$commit_ok"
    raw_test_command_refuses 'replay-mix: raw-build-mismatch server' "${replay[@]}" --fleet "$commit_ok:1,$(printf 'b%.0s' {1..40}):1"
    raw_test_unchanged "$mark"
  )
  pass "a raw run is admitted and taken over only with the binaries, images, private projects and record that it was given, whether or not their flags are repeated, before it runs loadgen or touches the lock; every command that would change its server is refused"
}

part_raw_state() {
  reset_fake
  (
    source "$cluster"
    raw_test_state raw-state
    local record=$RUN_DIR/tmp/source.json pvcs=$tmp/raw-pvcs.json source_hash line command mark
    raw_test_record "$record"
    raw_test_pin "$record"
    raw_test_source "$record"
    source_hash=$(sha256_of "$fake/restore-source") mark=$(wc -l <"$fake/kubectl.log")
    claim() {
      jq -n --arg r "$1" --arg n "$2" '{items:[{metadata:{name:"data-postgres-0",labels:{"dispatch-loadtest/run":$r}},spec:{dataSource:{kind:"VolumeSnapshot",name:$n},resources:{requests:{storage:"20Gi"}}}}]}' >"$pvcs"
    }
    export FAKE_PVCS_FILE=$pvcs
    for line in "lt-20260101t000000-beef example-raw" "$RUN example-other"; do
      claim "${line% *}" "${line#* }"
      raw_test_refuses raw-pvc-not-owned raw_load
    done
    echo '{"items":[]}' >"$pvcs"
    cp -- "$fake/snapshot.example-raw.json" "$tmp/raw-snapshot-original.json"
    jq '.metadata.uid = "11111111-2222-3333-4444-555555555556"' "$tmp/raw-snapshot-original.json" >"$fake/snapshot.example-raw.json"
    raw_test_refuses raw-snapshot-identity-or-readiness raw_load
    cp -- "$tmp/raw-snapshot-original.json" "$fake/snapshot.example-raw.json"
    raw_test_unchanged "$mark"

    claim "$RUN" example-raw
    FAKE_RAW_FAIL_ONCE=verify raw_test_refuses raw-verify-mismatch raw_load
    { grep -qF PRIVATE-raw "$RUN_DIR/logs/raw-verify.log" && jq -e '.raw_progress == null' "$STATE" >/dev/null; } || fail "a raw load refused for its disk lost its private diagnostics or kept a receipt"
    raw_test_refuses raw-load-receipt-missing raw_finish
    raw_load
    held_step_end load '{}'
    raw_finish
    held_step_end finish '{}'
    [ "$(state .restore.restored_at)" = 2026-12-19T12:00:00Z ] || fail "raw finish replaced original restored time"
    [ "$(sha256_of "$fake/restore-source")" = "$source_hash" ] || fail "raw load or finish rewrote disk provenance"
    jq -e '.restore.accept == {snapshot:"2026-12-19T03:00:00.123456789Z",reason:"synthetic fixture"} and .restore.size_bytes == 10737418240 and .steps.copy == null and .steps.snapshot == null and .from_snapshot == null' "$STATE" >/dev/null || fail "raw finish changed acceptance or completed later stages"
    grep -qF 'create extension if not exists pg_stat_statements' "$fake/kubectl.log" || fail "raw finish skipped missing pg_stat_statements"

    for command in load finish copy; do
      HELD_FAILED_STEP=$command HELD_NEXT=""
      held_command repeat go-on
      [ -z "$HELD_NEXT" ] || fail "raw $command failure passed over"
    done
    HELD_FAILED_STEP=""
    held_command "" go-on
    [ "$HELD_NEXT" = go-on ] || fail "a raw run held before its window did not go on"

    mark=$(wc -l <"$fake/kubectl.log")
    raw_test_command_refuses raw-manual-restore-forbidden restore --namespace "$ns" --finish
    raw_test_command_refuses raw-manual-copy-forbidden copy --namespace "$ns" --multiple 1 --private-projects none --baseline-documents 1 --baseline-comments 1 --baseline-asks 1
    raw_test_command_refuses raw-manual-restore-forbidden next --namespace "$ns" -- restore --finish
    raw_test_command_refuses raw-manual-copy-forbidden next --namespace "$ns" -- copy --multiple 2
    for line in 'snapshot' 'start' 'replay-mix example' 'window example'; do
      # shellcheck disable=SC2086
      raw_test_command_refuses raw-copy-or-ledger-incomplete next --namespace "$ns" -- $line
    done
    raw_test_command_refuses raw-copy-or-ledger-incomplete replay-mix --namespace "$ns" example --mix "$replay_mix_file" "${embed_args[@]}" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m
    raw_test_command_refuses raw-copy-or-ledger-incomplete snapshot --namespace "$ns" --private-projects none
    echo '{"copy_id": "example"}' >"$tmp/raw-copy.json"
    raw_test_command_refuses raw-copy-or-ledger-incomplete start --namespace "$ns" --reuse-copy "$tmp/raw-copy.json" --private-projects none
    raw_test_unchanged "$mark"

    state_set '.steps.copy.ended_at = "2026-12-20T10:00:00Z"'
    raw_test_refuses raw-copy-or-ledger-incomplete raw_ready
    raw_test_refuses raw-ledger-missing raw_ledger_put
    raw_ledger_save
    cp -- "$fake/runner$RAW_LEDGER_FILE" "$tmp/raw-ledger"
    rm -- "$fake/runner$RAW_LEDGER_FILE" "$RUN_DIR/tmp/raw-rank-ledger.json"
    raw_ledger_compare
    cmp -s "$tmp/raw-ledger" "$fake/runner$RAW_LEDGER_FILE" || fail "a new runner did not get the ranking's saved ledger back before the comparison"
    raw_ready
    raw_ledger_save
    raw_test_refuses raw-copy-or-ledger-incomplete raw_ready
    state_set '.raw_progress.ledger_sha256 = "different"'
    raw_test_refuses raw-ledger-missing-or-changed raw_ledger_put
  )
  pass "a raw load takes only its own claim or the admitted snapshot, finish keeps original provenance and acceptance, a failed stage cannot be passed over, and no command reaches the copy before it ended with an equal, unchanged ledger"
}

part_raw_tenfold() {
  local HELD_FLAGS HELD_PID first before mark pg_doc multiply compare started saved ranked dropped records
  raw_test_tenfold raw-tenfold
  FAKE_PG_START_FAIL_ONCE=1 LOADTEST_JOB_DEADLINE_SECONDS=1205 run_cluster tenfold "${HELD_FLAGS[@]}"
  first=$(jq -r .data.run "$fake/lock.json" 2>/dev/null) || first=""
  { ((RC != 0)) && [ -n "$first" ] && grep -qF 'HOLD: step load failed with status 1' "$tmp/out" && ! grep -q ' delete jobs ' "$fake/kubectl.log" &&
    jq -e '.data["state.json"] | @base64d | fromjson | .steps.load.tries == 1 and .steps.load.ended_at == null and .raw_progress == null' "$fake/run-state.json" >/dev/null; } ||
    fail "a raw run whose Postgres did not start was not kept at its Job's deadline: exit $RC: $(tail -n 6 "$tmp/out")"
  pg_doc=$(doc_of StatefulSet postgres)
  { grep -qx '  replicas: 0' <<<"$pg_doc" && grep -qF 'kind: VolumeSnapshot, name: example-raw}' <<<"$pg_doc" && [ "$(grep -cE ' scale (statefulset|deployment) [a-z-]+ --replicas [1-9]' "$fake/kubectl.log")" = 1 ]; } ||
    fail "the raw admission did not render Postgres at 0 replicas on the snapshot, or started a server beside the load's Postgres: $(grep ' scale ' "$fake/kubectl.log"; grep -E 'replicas:|dataSource' <<<"$pg_doc")"

  export LOADTEST_CLUSTER_ROOT=$tmp/root-raw-tenfold-b POD_UID=99999999-1111-2222-3333-444444444444
  before=$(cat "$fake/lock.json")
  cp -- "$LOADTEST_CLUSTER_LOADGEN" "$tmp/raw-file"
  printf '\n' >>"$LOADTEST_CLUSTER_LOADGEN"
  LOADTEST_JOB_DEADLINE_SECONDS=1205 run_cluster tenfold "${HELD_FLAGS[@]}" --take-over "$first"
  { ((RC != 0)) && grep -qF 'raw-build-mismatch loadgen.sha256' "$tmp/out" && [ "$(cat "$fake/lock.json")" = "$before" ]; } || fail "a take-over with another loadgen exited $RC or took the lock: $(tail -n 3 "$tmp/out")"
  cp -- "$tmp/raw-file" "$LOADTEST_CLUSTER_LOADGEN"
  LOADTEST_JOB_DEADLINE_SECONDS=1205 run_cluster tenfold "${HELD_FLAGS[@]/ACME,BETA/ACME,BETA,ZULU}" --take-over "$first"
  { ((RC != 0)) && grep -qF 'raw-private-projects-takeover-mismatch' "$tmp/out" && [ "$(cat "$fake/lock.json")" = "$before" ] && ! grep -qE 'ACME|BETA|ZULU' "$tmp/out"; } ||
    fail "a take-over with another list of private projects exited $RC, took the lock or named one: $(tail -n 3 "$tmp/out")"

  HELD_FLAGS=("${HELD_FLAGS[@]/ACME,BETA/BETA,ACME,BETA}")
  mark=$(wc -l <"$fake/kubectl.log")
  FAKE_RAW_FAIL_ONCE=ledger-compare held_start --take-over "$first"
  held_until
  grep -qF 'HOLD: step copy failed with status 1' "$tmp/held-out" || fail "the raw take-over did not hold at a copy with another ledger: $(tail -n 8 "$tmp/held-out")"
  multiply=$(kube_after "$mark" '/work/logs/copy-multiply.rc') saved=$(kube_after "$mark" '-mode ledger-save') ranked=$(kube_after "$mark" 'scale deployment dispatch-rank --replicas 1')
  dropped=$(kube_after "$mark" '/work/logs/copy-rank-drop.rc') compare=$(kube_after "$mark" '-mode ledger-compare') started=$(kube_after "$mark" 'scale deployment dispatch --replicas 1')
  { [ -n "$saved" ] && [ -n "$ranked" ] && [ -n "$dropped" ] && [ -n "$multiply" ] && [ -n "$compare" ] && ((saved < ranked && ranked < dropped && dropped < multiply && multiply < compare)) && [ -z "$started" ]; } ||
    fail "the raw copy did not save the ledger, rank, drop the ranking, multiply and compare in that order, or started Dispatch on another ledger (save ${saved:-none}, rank ${ranked:-none}, drop ${dropped:-none}, multiply ${multiply:-none}, compare ${compare:-none}, Dispatch ${started:-none})"
  { ! grep -qF PRIVATE-raw "$tmp/held-out" && grep -qF PRIVATE-raw "$run_dir/logs/raw-ledger-compare.log"; } || fail "the failed comparison printed its private diagnostics or lost them"
  multiply=$(<"$fake/runner-starts")
  [[ $multiply == *"-multiple 1 -private-projects ACME,BETA "* && $multiply == *"-accept-dump 2026-12-19T03:00:00.123456789Z -accept-dump-reason 'synthetic fixture'"* ]] ||
    fail "the raw copy did not multiply by 1 with the run's private projects and the restore's own acceptance"
  raw_test_command_refuses raw-copy-or-ledger-incomplete next --namespace "$ns" -- snapshot --private-projects ACME,BETA
  mark=$(wc -l <"$fake/kubectl.log")
  run_cluster next --namespace "$ns" -- repeat
  wait_for "the repeated raw copy to reach the hold before the window" grep -qF 'HOLD: the copy is ready, and --hold-before-window' "$tmp/held-out"
  compare=$(kube_after "$mark" '-mode ledger-compare') started=$(kube_after "$mark" 'scale deployment dispatch --replicas 1')
  { [ -n "$compare" ] && [ -n "$started" ] && ((compare < started)) && [ "$(held_starts copy-multiply) $(held_starts copy-rank-make) $(grep -c '^verify$' "$fake/raw-modes")" = "1 1 1" ]; } ||
    fail "the repeated raw copy started Dispatch before an equal ledger, or multiplied, ranked or compared the initial ledger again (compare ${compare:-none}, Dispatch ${started:-none}): $(cat "$fake/raw-modes")"
  jq -e --argjson g "$(wc -c <<<"$pg_stage_lines")" '.gained_bytes == $g and .log_bytes >= $g and .limit_bytes == 1073741824' "$run_dir/stage-logs/postgres-copy.json" >/dev/null ||
    fail "the copy's stage does not give what Postgres's private log gained, its size and its volume's limit: $(cat "$run_dir/stage-logs/postgres-copy.json")"
  records=$(tar -xOf "$fake/pgdisk/run-records.tar" stage-logs/run-records.json)
  { jq -e --arg u "$raw_test_uid" --arg h "$(sha256sum <"$tmp/raw-source.json" | cut -d' ' -f1)" '.raw_snapshot | .name == "example-raw" and .uid == $u and .source_record_sha256 == $h and .restore_size == "20Gi" and .admitted_at != null' <<<"$records" >/dev/null &&
    ! grep -qE 'ACME|BETA|raw_original|raw_private' <<<"$records" && [[ $(tar -tf "$fake/pgdisk/run-records.tar") != *raw* ]] && [ -f "$fake/snapshot.copy-$first.json" ]; } ||
    fail "the raw run took no finished snapshot, or its records lack the raw provenance or hold the run's private raw state: $records"
  { [ -s "$fake/identity-probes" ] && ! grep -q '^replay-mix-' "$fake/runner-starts" && ! grep -qE 'ACME|BETA' "$tmp/held-out"; } ||
    fail "the raw run's start did not check Dispatch's identity, a window ran before the hold ended, or the log names a private project: $(tail -n 6 "$tmp/held-out")"
  : >"$fake/rank-database"
  run_cluster next --namespace "$ns" -- snapshot --private-projects ACME,BETA --name beside-ranking
  wait_for "the snapshot beside a ranking database to end" grep -qF 'HOLD: snapshot ended with status' "$tmp/held-out"
  { grep -qF 'HOLD: snapshot ended with status 1' "$tmp/held-out" && grep -qF 'ranking database absence is not established' "$tmp/held-out" && [ ! -e "$fake/snapshot.beside-ranking.json" ]; } ||
    fail "a snapshot was taken beside the ranking database: $(tail -n 5 "$tmp/held-out")"
  run_cluster next --namespace "$ns" -- down
  held_ended
  [ ! -f "$fake/lock.json" ] || fail "the raw run did not go down with its snapshot ready: exit $RC: $(tail -n 5 "$tmp/held-out")"
  pass "a raw tenfold starts no server before its load, keeps the run whose Postgres did not start at its Job's deadline, refuses a take-over with another loadgen or list, goes on with the good one, starts Dispatch only on an equal ledger, and holds after a finished snapshot that names the raw one"
}

part_raw_absence() {
  reset_fake
  (
    source "$cluster"
    raw_test_state raw-absence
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
  local dir=$tmp/raw-capture script status=0
  mkdir -p "$dir/bin" "$dir/private/startup.log" "$dir/data"
  script=$(container_script <"$here/manifests/postgres.yaml")
  printf '#!/bin/sh\n: >"$RAW_CAPTURE_DIR/started"\n' >"$dir/bin/docker-entrypoint.sh"
  chmod +x "$dir/bin/docker-entrypoint.sh"
  RAW_CAPTURE_DIR=$dir PGDATA=$dir/data PATH=$dir/bin:$PATH sh -c "${script//\/private-log/$dir/private}" postgres >"$dir/out" 2>&1 || status=$?
  { ((status != 0)) && [ ! -e "$dir/started" ] && [ "$(cat "$dir/out")" = 'postgres: private capture could not be opened' ]; } ||
    fail "the Postgres entrypoint started before its output had a private file, or said more than that: exit $status: $(cat "$dir/out")"
  pass "the Postgres container does not start its entrypoint where the private file for its output cannot be opened, and says only that"
}
