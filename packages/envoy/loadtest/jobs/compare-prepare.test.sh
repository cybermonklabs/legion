#!/usr/bin/env bash
# Exercise compare-replay.sh and prepare-diagnostics.sh with local stack, psql and storage stand-ins.
set -euo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
((EUID != 0)) || { echo 'Run this check as a non-root user, as required by compare-replay.sh' >&2; exit 2; }
temporary_dir=$(mktemp -d)
trap 'rm -rf -- "$temporary_dir"' EXIT
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
real_tar=$(command -v tar)
real_jq=$(command -v jq)
real_timeout=$(command -v timeout)
export LOADTEST_TEST_REAL_TIMEOUT=$real_timeout
export LOADTEST_TEST_REAL_TAR=$real_tar LOADTEST_TEST_REAL_JQ=$real_jq
# The fake stack records its own psql's directory as pg_bindir; an override would select another.
unset LOADTEST_PG_BINDIR

mkdir -p "$temporary_dir/bin" "$temporary_dir/fixture"
fixture=$temporary_dir/fixture
export LOADTEST_TEST_FIXTURE=$fixture
printf 'immutable seed input\n' >"$fixture/input.part"
hash=$(sha256sum "$fixture/input.part"); hash=${hash%% *}
seed_sha=1111111111111111111111111111111111111111111111111111111111111111
printf '{"bundle":{"parts":[{"file":"input.part","sha256":"%s"}]},"seed":{"parts":[]}}\n' "$hash" >"$fixture/manifest.json"
printf '{"name":"in/INFRA-7301/replay-2026-10-26/input.part","file":"input.part","generation":"1234","sha256":"%s","secret_extra":"SECRET_STAGED_META"}\n' "$hash" >"$fixture/staged.jsonl"
index_hash=$(sha256sum "$fixture/staged.jsonl"); index_hash=${index_hash%% *}

# Synthetic log combining safe block-index records, Go escapes, unknown messages, unparseable lines and secrets.
cat >"$fixture/server.log" <<'EOF'
time=2026-12-11T04:03:54.123Z level=INFO msg="dispatch: block index" documents=10 items=2 item_blocks=0 texts=0 windows=0 retired=1 events=5 marked=0 comments=0 object_nodes=0 orphans_gone=0 stale_lenses_gone=0 another_build=false owed_documents=2 owed_items=2 owed_item_blocks=0 owed_texts=0 live_ahead=1 oldest_owed_at=2026-12-11T04:00:00Z oldest_owed_age_seconds=234.5 unknown_secret=SECRET_LOG_UNKNOWN
time=2026-12-11T04:03:55.456Z level=ERROR msg="dispatch: block index skipped a document it could not index" artifact=00000000-0000-0000-0000-000000000001 error="SECRET_LOG_ERROR \x1b raw body text" secret_attr="SECRET_LOG_ATTR"
time=2026-12-11T04:03:56.789Z level=ERROR msg="dispatch: block index skipped an item it could not index" kind=comment id=00000000-0000-0000-0000-000000000003 error="SECRET_GRAMMAR_ERROR"
time=2026-12-11T04:03:57.000Z level=WARN msg="SECRET_LOG_UNKNOWN_MSG body leak" artifact=00000000-0000-0000-0000-000000000001
unparseable raw panic line with SECRET_LOG_UNPARSEABLE and Bearer tok_123
EOF
synthetic_url=$(printf '%s://%s:%s@%s/path?%s=%s' https user SECRET_AUTH_URL private.example token SECRET_AUTH_QUERY)
printf 'time=2026-12-11T04:04:00Z level=ERROR msg="dispatch: block index reconciliation" error="%s" body="SECRET_RAW_BODY" env="SECRET_ENV_DUMP"\n' "$synthetic_url" >>"$fixture/server.log"
for ((i = 0; i < 200; i++)); do
  printf 'time=2026-12-11T04:04:00.%03dZ level=INFO msg="dispatch: block index" documents=%d owed_documents=2 owed_items=2\n' "$i" "$i"
done >>"$fixture/server.log"
expected_log_bytes=$(stat -c %s -- "$fixture/server.log")
expected_log_hash=$(sha256sum <"$fixture/server.log"); expected_log_hash=${expected_log_hash%% *}
expected_log_lines=$(wc -l <"$fixture/server.log")

cat >"$fixture/rows.json" <<'EOF'
{"documents":{"truncated":false,"rows":[{"artifact_id":"00000000-0000-0000-0000-000000000001","version":null,"artifact_exists":true,"retired":true,"latest_version":null,"latest_markdown_version":null,"settlement_pending":true,"settlement_pending_at":"2026-12-11T04:00:00Z"},{"artifact_id":"00000000-0000-0000-0000-000000000002","version":null,"artifact_exists":false,"retired":false,"latest_version":0,"latest_markdown_version":null,"settlement_pending":false,"settlement_pending_at":null}]},"grammar":{"truncated":false,"rows":[{"kind":"comment","id":"00000000-0000-0000-0000-000000000003","enqueued_at":"2026-12-11T04:00:00Z","source_found":true,"issue_scoped_source_found":true,"source_deleted":true,"source_characters":0,"source_bytes":0},{"kind":"message","id":"00000000-0000-0000-0000-000000000004","enqueued_at":"2026-12-11T04:01:00Z","source_found":false,"issue_scoped_source_found":false,"source_deleted":false,"source_characters":null,"source_bytes":null}]}}
EOF

cat >"$temporary_dir/bin/curl" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
out= upload=
url=${!#}
while (($#)); do
  case $1 in
    --output) out=$2; shift ;;
    --upload-file) upload=$2; shift ;;
  esac
  shift
done
if [[ -n $upload ]]; then
  case ${upload##*/} in
    result.json)
      printf 'upload-result\n' >>"$COMPARE_SCRATCH/stack/events"
      [[ $LOADTEST_TEST_CASE != success-upload-failed ]] || exit 47
      cp -- "$upload" "$COMPARE_SCRATCH/uploaded.json" ;;
    stage-status.json)
      printf 'upload-stages\n' >>"$COMPARE_SCRATCH/stack/events"
      [[ $LOADTEST_TEST_CASE != upload-failed ]] || exit 47
      cp -- "$upload" "$COMPARE_SCRATCH/uploaded-stage-status.json" ;;
    *)
      printf 'upload-archive\n' >>"$COMPARE_SCRATCH/stack/events"
      [[ $LOADTEST_TEST_CASE != upload-failed ]] || exit 47
      cp -- "$upload" "$COMPARE_SCRATCH/uploaded.tar.gz" ;;
  esac
elif [[ -z $out ]]; then
  printf '{"access_%s":"local-%s"}\n' token test-token
elif [[ $out == */staged.jsonl ]]; then
  if [[ $LOADTEST_TEST_CASE == compare-failed || $LOADTEST_TEST_CASE == calibrate-failed ]]; then
    [[ $url != *'&generation='* ]] || exit 86
  else
    [[ $url == *'&generation=5678' ]] || exit 85
  fi
  cp -- "$LOADTEST_TEST_FIXTURE/staged.jsonl" "$out"
else
  cp -- "$LOADTEST_TEST_FIXTURE/input.part" "$out"
fi
EOF
cat >"$temporary_dir/bin/git" <<'EOF'
#!/usr/bin/env bash
if [[ ${LOADTEST_TEST_CASE:-} == capture-timeout ]]; then
  printf 'collection-blocked\n' >>"$COMPARE_SCRATCH/stack/events"
  sleep 30 &
  printf '%d\n' "$!" >"$COMPARE_SCRATCH/capture-timeout-child.pid"
  wait "$!"
fi
printf 'cccccccccccccccccccccccccccccccccccccccc\n'
EOF
printf '#!/usr/bin/env bash\nexit 99\n' >"$temporary_dir/bin/go"
cat >"$temporary_dir/bin/tar" <<'EOF'
#!/usr/bin/env bash
if [[ ${LOADTEST_TEST_CASE:-} == archive-failed && $1 == -czf ]]; then exit 49; fi
exec "$LOADTEST_TEST_REAL_TAR" "$@"
EOF
cat >"$temporary_dir/bin/jq" <<'EOF'
#!/usr/bin/env bash
# command-sanitizer-failed: the sanitizer of a preparation command's own output fails once, after
# setup succeeded, which must not start the failure path.
if [[ ${LOADTEST_TEST_CASE:-} == command-sanitizer-failed && ${1:-} == -Rc && $* == *prepare-command-private.log* &&
      $(tail -n 1 "$COMPARE_SCRATCH/stack/events") == "setup "* ]]; then
  echo 'SECRET_SANITIZER_STDERR' >&2
  exit 52
fi
if [[ ${LOADTEST_TEST_CASE:-} == collector-failed ||
      (${LOADTEST_TEST_CASE:-} == sanitizer-failed && ${1:-} == -Rc) ]]; then
  for arg in "$@"; do
    if [[ $arg == *dispatch-replay-prepare-*.log ]]; then
      echo 'SECRET_SANITIZER_STDERR' >&2
      exit 51
    fi
  done
fi
exec "$LOADTEST_TEST_REAL_JQ" "$@"
EOF
cat >"$temporary_dir/bin/timeout" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
# Compress only the fake collection deadline. The shipped CLI still requests its real 120 s bound.
if [[ ${LOADTEST_TEST_CASE:-} == capture-timeout && ${3:-} == 120 && ${5:-} == */prepare-diagnostics.sh ]]; then
  printf 'collection-deadline\n' >>"$COMPARE_SCRATCH/stack/events"
  exec "$LOADTEST_TEST_REAL_TIMEOUT" -k 2 2 "${@:4}"
fi
if [[ ${LOADTEST_TEST_CASE:-} == log-byte-cap && ${3:-} == 45 && ${4:-} == jq ]]; then
  # Exercise the real sanitizer under a smaller kernel file cap, without creating a large file.
  ulimit -f 1
fi
exec "$LOADTEST_TEST_REAL_TIMEOUT" "$@"
EOF

cat >"$fixture/psql" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
# pg_tool reads each client's major before sql_dispatch runs it.
if [[ ${1:-} == --version ]]; then printf 'psql (PostgreSQL) 18.1\n'; exit; fi
root=${HOME%/home}
[[ -e $root/postgres-running ]] || exit 81
[[ ! -e $root/dispatch-running ]] || exit 80
sql_file=
prev=
for arg in "$@"; do
  if [[ $prev == -f ]]; then sql_file=$arg; prev=; continue; fi
  [[ $arg != -f ]] || prev=$arg
done
counts_sql=
if [[ $sql_file == - ]]; then
  kind=counts
  counts_sql=$(cat)
else
  kind=rows
  [[ -f $sql_file ]] || exit 89
fi
printf 'query-%s\n' "$kind" >>"$root/events"
echo 'psql diagnostic stderr containing SECRET_PSQL_STDERR' >&2
[[ ! -e $root/fail-query ]] || exit 46
if [[ $kind == counts ]]; then
  if [[ -e $root/many-rows ]]; then
    printf '{"document_versions_owed":201,"grammar_items_owed":2}\n'
    exit
  fi
  # The pinned seed's query also counts its four documents apart: five owed, four of them excluded.
  if [[ $counts_sql == *excluded_documents_owed* ]]; then
    printf '{"document_versions_owed":5,"grammar_items_owed":2,"excluded_documents_owed":4}\n'
    exit
  fi
  printf '{"document_versions_owed":2,"grammar_items_owed":2}\n'
else
  cat "$root/rows.json"
fi
EOF

cat >"$fixture/loadgen" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
[[ $1 == stub-embed ]] || exit 82
cert= latency=
while (($#)); do
  case $1 in -cert-out) cert=$2; shift ;; -latency) latency=$2; shift ;; esac
  shift
done
printf 'stub-%s\n' "$latency" >>"$LOADTEST_ROOT/events"
printf 'local certificate\n' >"$cert"
mkfifo "$cert.wait"
read -r _ <>"$cert.wait"
EOF

cat >"$fixture/stack.sh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
root=$LOADTEST_ROOT
mkdir -p "$root"
printf '%s %s\n' "$1" "${LOADTEST_DISPATCH_COMMIT:-none}" >>"$root/events"
case $1 in
  setup)
    mkdir -p "$root/bin" "$root/logs" "$root/replay" "$root/home" "$root/tmp" "$root/pg/bin"
    cp "$LOADTEST_TEST_FIXTURE/loadgen" "$root/bin/loadgen"
    cp "$LOADTEST_TEST_FIXTURE/psql" "$root/pg/bin/psql"
    printf '{"dispatch_commit":"%s","dispatch_binary_sha256":"%064d","newest_migration":121,"patch_sha256":"SECRET_INVALID_META","credential":"SECRET_BUILD_META"}\n' "$LOADTEST_DISPATCH_COMMIT" 0 >"$root/bin/envoy-dispatch.json"
    printf '{"ports":{"postgres":12345},"pg_bindir":"%s","postgres_version":"postgres (PostgreSQL) 18.1","dispatch_token":"SECRET_STACK_JSON","listener_token":"SECRET_STACK_JSON"}\n' "$root/pg/bin" >"$root/stack.json"
    printf 'SECRET_ENV_FILE\n' >"$root/private.env"
    printf 'SECRET_SIGNING_KEY\n' >"$root/signing.key"
    cp "$LOADTEST_TEST_FIXTURE/rows.json" "$root/rows.json"
    if [[ $LOADTEST_TEST_CASE == capture-failed ]]; then touch "$root/fail-query"; fi
    if [[ $LOADTEST_TEST_CASE == truncated ]]; then
      "$LOADTEST_TEST_REAL_JQ" '.documents.truncated=true' "$root/rows.json" >"$root/rows.new"
      mv "$root/rows.new" "$root/rows.json"
    fi
    if [[ $LOADTEST_TEST_CASE == export-safety ]]; then
      touch "$root/many-rows"
      "$LOADTEST_TEST_REAL_JQ" '
        .documents.rows[0] as $first
        | .documents.rows += [range(3;201) | $first + {artifact_id:("00000000-0000-0000-0000-" + ("000000000000"+tostring)[-12:])}]
        | .documents.truncated=true' "$root/rows.json" >"$root/rows.new"
      mv "$root/rows.new" "$root/rows.json"
    fi
    ;;
  start) touch "$root/postgres-running" ;;
  replay-get)
    printf '{"seed_dump_sha256":"1111111111111111111111111111111111111111111111111111111111111111","migration":114,"check_passed":true,"dispatch_commit":"35efd32635efd32635efd32635efd32635efd326","restored_at":"2026-12-11T03:00:00Z","credential":"SECRET_SEED_META"}\n' >"$root/replay/seed-restored.json"
    if [[ $LOADTEST_TEST_CASE == success-metadata-failed ]]; then
      printf '{"seed_dump_sha256":"SECRET_INVALID_SEED","migration":114}\n' >"$root/replay/seed-restored.json"
    fi
    if [[ $LOADTEST_TEST_CASE == pinned-seed ]]; then
      printf '{"seed_dump_sha256":"9b0349e48790a80eafe98e3698f999024579020d3cc54289f5d83af037fd6ca0","migration":114,"check_passed":true,"dispatch_commit":"35efd32635efd32635efd32635efd32635efd326","restored_at":"2026-12-11T03:00:00Z"}\n' >"$root/replay/seed-restored.json"
    fi
    ;;
  replay-prepare)
    touch "$root/dispatch-running"
    trap 'rm -f "$root/dispatch-running"; printf "dispatch-stopped\n" >>"$root/events"' EXIT
    if [[ $LOADTEST_TEST_CASE == oversize-log ]]; then
      truncate -s 135266304 "$root/logs/dispatch-replay-prepare-0000000000000000.log"
    elif [[ $LOADTEST_TEST_CASE != missing-log ]]; then
      cp "$LOADTEST_TEST_FIXTURE/server.log" "$root/logs/dispatch-replay-prepare-0000000000000000.log"
    fi
    if [[ $LOADTEST_TEST_CASE == success* ]]; then
      echo 'stack.sh: block-index backfill done after 12 s'
      echo 'raw stderr SECRET_STACK_STDERR' >&2
      exit 0
    fi
    if [[ $LOADTEST_TEST_CASE == dispatch-exited ]]; then
      echo 'stack.sh: Dispatch exited while the block index still owed 4 entries; see /private/SECRET_STACK_STDERR' >&2
      exit 39
    fi
    if [[ $LOADTEST_TEST_CASE == pinned-seed ]]; then
      echo 'stack.sh: seed dump 9b0349e48790a80eafe98e3698f999024579020d3cc54289f5d83af037fd6ca0: the block-index waits leave out its unindexable documents 6d24d231-20c9-41b1-9d43-8ac68d79b843 8d394b39-3288-41c8-b7c9-b3ddd3374ae6 ab484197-58f4-4279-bcbb-ec453dbb47ac ec571e3c-d70e-4ea1-abdb-997dc40d3321' >&2
      echo 'stack.sh: Dispatch still owes 3 block-index entries after 3600 s; see /private/SECRET_STACK_STDERR' >&2
      exit 37
    fi
    echo 'stack.sh: Dispatch still owes 4 block-index entries after 3600 s; see /private/SECRET_STACK_STDERR' >&2
    exit 37
    ;;
  stop)
    rm -f "$root/postgres-running"
    echo 'stack.sh stop stderr SECRET_STOP_STDERR' >&2
    [[ $LOADTEST_TEST_CASE != cleanup-failed ]] || exit 48
    ;;
  *) exit 83 ;;
esac
EOF
chmod +x "$temporary_dir/bin/"* "$fixture/psql" "$fixture/loadgen"
export PATH="$temporary_dir/bin:$PATH"
export LABEL_DOMAIN=loadtest.example BUILD_BUCKET=local-test COMPARE_RUN=diagnostic-test
export COMPARE_POD_UID=00000000-0000-0000-0000-000000000000
export BASE_COMMIT=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa HEAD_COMMIT=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
export REPLAY_RATE=1 REPLAY_RNG_SEED=1 REPLAY_GOMAXPROCS=1

stage_workspace() {
  local dir=$1
  local src=$dir/src/packages/envoy/loadtest
  mkdir -p "$src/jobs"
  cp "$here/compare-replay.sh" "$here/prepare-diagnostics.sh" "$here/prepare-debt.sql" \
    "$here/prepare-log.jq" "$here/prepare-metadata.jq" "$src/jobs/"
  cp "$here/../common.sh" "$src/common.sh"
  cp "$fixture/stack.sh" "$src/stack.sh"
  cp "$fixture/manifest.json" "$src/replay-2026-10-26.json"
  cat >"$src/run-step.sh" <<'EOF'
printf 'measured-slot\n' >>"$LOADTEST_ROOT/events"
exit 84
EOF
}

for mode in gate-timeout dispatch-exited compare-failed calibrate-failed capture-failed sanitizer-failed \
  collector-failed upload-failed capture-timeout archive-failed cleanup-failed missing-log oversize-log log-byte-cap \
  truncated export-safety pinned-seed command-sanitizer-failed success success-metadata-failed success-upload-failed; do
  export LOADTEST_TEST_CASE=$mode COMPARE_SCRATCH=$temporary_dir/$mode
  stage_workspace "$COMPARE_SCRATCH"
  src=$COMPARE_SCRATCH/src/packages/envoy/loadtest
  rc=0
  flags=(--prepare-only)
  env_args=(REPLAY_STAGED_INDEX_GENERATION=5678 "REPLAY_STAGED_INDEX_SHA256=$index_hash")
  case $mode in
    compare-failed)
      flags=(--stub-latency 2s)
      env_args=(REPLAY_WINDOW_END_BURST=1 REPLAY_STAGED_INDEX_GENERATION='${REPLAY_STAGED_INDEX_GENERATION}' REPLAY_STAGED_INDEX_SHA256='${REPLAY_STAGED_INDEX_SHA256}')
      ;;
    calibrate-failed)
      flags=(--calibrate --stub-latency 2s)
      env_args=(REPLAY_STAGED_INDEX_GENERATION= REPLAY_STAGED_INDEX_SHA256=)
      ;;
  esac
  started=$SECONDS
  env "${env_args[@]}" bash "$src/jobs/compare-replay.sh" "${flags[@]}" >"$COMPARE_SCRATCH/output" 2>&1 || rc=$?
  expected=37
  [[ $mode != dispatch-exited ]] || expected=39
  case $mode in
    success) expected=0 ;;
    success-metadata-failed) expected=1 ;;
    success-upload-failed) expected=47 ;;
  esac
  ((rc == expected)) || { cat "$COMPARE_SCRATCH/output" >&2; fail "$mode exited $rc, expected $expected"; }

  events=$(<"$COMPARE_SCRATCH/stack/events")
  [[ $events != *measured-slot* && $events != *"setup $HEAD_COMMIT"* && $events != *stub-2s* ]] || fail "$mode ran HEAD or a measured slot/stub"
  [[ $(grep -c '^setup ' "$COMPARE_SCRATCH/stack/events") == 1 ]] || fail "$mode set up more than BASE"

  # In --prepare-only mode, raw stack/psql/sanitizer stderr must not reach durable pod stdout/stderr.
  if [[ $mode != compare-failed && $mode != calibrate-failed ]]; then
    ! grep -q SECRET_ "$COMPARE_SCRATCH/output" || { cat "$COMPARE_SCRATCH/output" >&2; fail "$mode leaked a secret to pod output"; }
  else
    # Outside --prepare-only, replay-prepare prints its own lines as it always has.
    grep -qF 'stack.sh: Dispatch still owes 4 block-index entries after 3600 s; see /private/SECRET_STACK_STDERR' \
      "$COMPARE_SCRATCH/output" || { cat "$COMPARE_SCRATCH/output" >&2; fail "$mode withheld replay-prepare's own output"; }
  fi

  if [[ $mode == success* ]]; then
    [[ $events != *query-* && ! -e $COMPARE_SCRATCH/uploaded.tar.gz && ! -d $COMPARE_SCRATCH/prepare-aaaaaaaaaaaaaaaa ]] ||
      fail 'success ran failed-state queries or capture/archive'
    if [[ $mode != success ]]; then
      grep -q 'No failed-state capture ran' "$COMPARE_SCRATCH/output" || fail "$mode was not reported as a metadata/upload failure"
      [[ ! -e $COMPARE_SCRATCH/uploaded-stage-status.json ]] || fail 'metadata failure invoked failed-state stage export'
      printf 'PASS: prepare-diagnostic-success (%s preserves metadata failure without failed-state collection)\n' "$mode"
      continue
    fi
    "$real_jq" -e --arg base "$BASE_COMMIT" --arg sha "$index_hash" --arg seed "$seed_sha" \
      '.outcome=="diagnostic-not-reproduced" and .preparation_exit_status==0 and .base_commit==$base
       and .staged_index.generation=="5678" and .staged_index.sha256==$sha
       and .seed.seed_dump_sha256==$seed and .build.patch_sha256==null and .inputs[0].generation=="1234"' \
      "$COMPARE_SCRATCH/uploaded.json" >/dev/null || fail 'success did not preserve validated diagnostic metadata'
    ! grep -q SECRET_ "$COMPARE_SCRATCH/uploaded.json" || fail 'success metadata contains a secret'
    printf 'PASS: prepare-diagnostic-success (metadata only; no failed-state queries, capture or measured slots)\n'
    continue
  fi

  if [[ $mode == capture-timeout ]]; then
    ((SECONDS - started <= 6)) || fail 'collection exceeded its compressed deadline and kill grace'
    [[ $(grep -c '^collection-deadline$' "$COMPARE_SCRATCH/stack/events") == 1 ]] || fail 'collection was retried'
    [[ $events == *dispatch-stopped*collection-blocked*stop* ]] || fail 'timed-out collection did not precede Postgres stop'
    child=$(<"$COMPARE_SCRATCH/capture-timeout-child.pid")
    child_state=$(ps -p "$child" -o stat=) || child_state=
    [[ -z $child_state || $child_state == Z* ]] || fail 'a collection child outlived its stage'
    "$real_jq" -e '.collection.status=="timed-out" and .collection.exit_status==124
      and .collection.bound_seconds==120 and .preparation_exit_status==37
      and .archive.status=="complete" and .upload.status=="complete"' \
      "$COMPARE_SCRATCH/uploaded-stage-status.json" >/dev/null || fail 'capture timeout stage outcomes missing'
    printf 'PASS: prepare-diagnostic-capture-timeout (original exit 37; one attempt; no surviving collector child)\n'
    continue
  fi

  if [[ $mode == collector-failed ]]; then
    [[ $events == *dispatch-stopped*stop* ]] || fail 'collector failure prevented cleanup'
    extracted=$COMPARE_SCRATCH/extracted
    mkdir "$extracted"
    "$real_tar" -xzf "$COMPARE_SCRATCH/uploaded.tar.gz" -C "$extracted"
    ! grep -R -q SECRET_ "$extracted" || fail 'collector error leaked into its archive'
    "$real_jq" -e '.collection_exit_status==51 and .collector_output=="withheld-by-policy"
      and (.missing_items | index("counts.json"))!=null
      and (.missing_items | index("rows.json"))!=null' \
      "$extracted/collection-status.json" >/dev/null || fail 'collector failure did not report withheld/missing evidence'
    printf 'PASS: prepare-diagnostic-export-safety (collector stderr withheld; original exit 37; missing evidence explicit)\n'
    continue
  fi

  [[ $events == *dispatch-stopped*query-counts*query-rows*stop* ]] || fail "$mode did not collect both queries after Dispatch stopped and before Postgres stopped"
  if [[ $mode == upload-failed ]]; then
    grep -q 'upload_status=47' "$COMPARE_SCRATCH/output" || fail 'upload failure was not reported'
    [[ $(grep -c '^upload-archive$' "$COMPARE_SCRATCH/stack/events") == 1 ]] || fail 'archive upload was retried'
    "$real_jq" -e '.upload.status=="failed" and .upload.exit_status==47 and .upload.bound_seconds==90' \
      "$COMPARE_SCRATCH/prepare-aaaaaaaaaaaaaaaa/stage-status.json" >/dev/null || fail 'failed upload stage outcome missing'
    printf 'PASS: prepare-diagnostic-upload-failure (one upload attempt; original exit 37)\n'
    continue
  fi
  if [[ $mode == archive-failed ]]; then
    grep -q 'archive_status=49' "$COMPARE_SCRATCH/output" || fail 'archive failure was not reported'
    continue
  fi

  extracted=$COMPARE_SCRATCH/extracted
  mkdir "$extracted"
  "$real_tar" -xzf "$COMPARE_SCRATCH/uploaded.tar.gz" -C "$extracted"
  ! grep -R -q SECRET_ "$extracted" || fail "$mode archived a secret value"
  "$real_jq" -e '.collection.bound_seconds==120 and .sanitization.bound_seconds==120
    and .archive.status=="complete" and .archive.bound_seconds==45 and .upload.status=="complete"
    and .upload.bound_seconds==90 and .preparation_exit_status>0' \
    "$COMPARE_SCRATCH/uploaded-stage-status.json" >/dev/null || fail "$mode durable stage outcomes missing"
  gate_total=4
  [[ $mode != pinned-seed ]] || gate_total=3
  "$real_jq" -e --arg branch "$([[ $mode == dispatch-exited ]] && echo dispatch-exited || echo timeout)" \
    --argjson total "$gate_total" '
    .gate.reported_total==$total and .gate.branch==$branch and .gate.message_redacted
    and (.gate.message|contains("owes \($total) ") or contains("owed \($total) ")) and (.captured_at|type=="string")' \
    "$extracted/capture.json" >/dev/null || fail "$mode gate total/message/capture time missing"
  [[ ! -e $extracted/stack.json && ! -e $extracted/private.env && ! -e $extracted/signing.key && ! -e $extracted/logs/dispatch-replay-prepare-0000000000000000.log ]] ||
    fail "$mode archived raw logs or secret files"
  "$real_jq" -e --arg base "$BASE_COMMIT" --argjson rc "$expected" \
    '.base_commit==$base and .preparation_exit_status==$rc and .harness_revision=="cccccccccccccccccccccccccccccccccccccccc"
     and .bounds.sql_statement_timeout_seconds==15 and .bounds.sql_lock_timeout_seconds==1 and .bounds.query_seconds==20
     and .bounds.row_limit_per_table==200 and .bounds.log_bytes_total==134217728
     and .bounds.collection_seconds==120 and .bounds.archive_seconds==45 and .bounds.upload_seconds==90 and .bounds.kill_grace_seconds==2' \
    "$extracted/metadata.json" >/dev/null || fail "$mode metadata or bounds missing"
  if [[ $mode == compare-failed || $mode == calibrate-failed ]]; then
    "$real_jq" -e '.staged_index.generation==null and .staged_index.sha256==null' "$extracted/metadata.json" >/dev/null ||
      fail "$mode recorded unrendered staged_index"
  else
    "$real_jq" -e --arg sha "$index_hash" '.staged_index.generation=="5678" and .staged_index.sha256==$sha' "$extracted/metadata.json" >/dev/null ||
      fail "$mode missing pinned staged_index metadata"
  fi
  "$real_jq" -e '.patch_sha256==null and .credential==null' "$extracted/build.json" >/dev/null || fail 'build metadata validation failed'
  "$real_jq" -e '.[0].generation=="1234" and (.[0].sha256|length)==64 and (.[0]|has("secret_extra")|not)' "$extracted/input-generations.json" >/dev/null || fail 'immutable input proof missing or leaked'

  case $mode in
    missing-log)
      "$real_jq" -es 'any(.[]; .item=="prepare_server_log" and .status=="missing") and any(.[]; .item=="current_prepare_server_log" and .status=="missing")' "$extracted/capture.jsonl" >/dev/null || fail 'missing log not explicit'
      ;;
    oversize-log)
      "$real_jq" -es 'any(.[]; .item=="dispatch-replay-prepare-0000000000000000.log" and .status=="omitted-size-limit")' "$extracted/capture.jsonl" >/dev/null || fail 'oversize log omission not explicit'
      [[ ! -e $extracted/logs/dispatch-replay-prepare-0000000000000000.log.jsonl ]] || fail 'oversize log wrote partial output'
      ;;
    sanitizer-failed)
      "$real_jq" -es 'any(.[]; .item=="dispatch-replay-prepare-0000000000000000.log" and .status=="incomplete-sanitization")' "$extracted/capture.jsonl" >/dev/null || fail 'sanitizer failure not explicit'
      [[ ! -e $extracted/logs/dispatch-replay-prepare-0000000000000000.log.jsonl ]] || fail 'failed sanitizer left partial output'
      ;;
    log-byte-cap)
      "$real_jq" -e '.output_truncated and .status=="truncated-size-limit" and .source_sha256!=null' \
        "$extracted/logs/dispatch-replay-prepare-0000000000000000.log.coverage.json" >/dev/null || fail 'log byte cap did not explicitly report truncated output'
      [[ ! -e $extracted/logs/dispatch-replay-prepare-0000000000000000.log.jsonl ]] || fail 'log byte cap exported partial output'
      ;;
    *)
      sanitized=$extracted/logs/dispatch-replay-prepare-0000000000000000.log.jsonl
      coverage=$extracted/logs/dispatch-replay-prepare-0000000000000000.log.coverage.json
      [[ -s $sanitized && -s $coverage ]] || fail "$mode missing sanitized log or coverage record"
      "$real_jq" -e --argjson n "$expected_log_lines" --argjson bytes "$expected_log_bytes" --arg hash "$expected_log_hash" \
        '.source_lines==$n and .source_bytes==$bytes and .source_sha256==$hash
         and .records_withheld==2 and .fields_withheld>=4 and .raw_content=="withheld-by-policy"' \
        "$coverage" >/dev/null || fail "$mode coverage counts wrong"
      "$real_jq" -es --argjson n "$expected_log_lines" '
        length == $n
        and any(.[]; .record_withheld==false and .message_class=="dispatch: block index"
                     and .fields.owed_documents==2 and .fields.owed_items==2 and .fields.live_ahead==1
                     and .fields.another_build==false and .fields.oldest_owed_at=="2026-12-11T04:00:00Z"
                     and .fields_withheld==1)
        and any(.[]; .record_withheld==false and .message_class=="dispatch: block index skipped a document it could not index"
                     and .fields.artifact=="00000000-0000-0000-0000-000000000001" and .fields_withheld==2)
        and any(.[]; .record_withheld==false and .message_class=="dispatch: block index skipped an item it could not index"
                     and .fields.kind=="comment" and .fields.id=="00000000-0000-0000-0000-000000000003" and .fields_withheld==1)
        and any(.[]; .record_withheld==true and .reason=="unknown-message-class")
        and any(.[]; .record_withheld==true and .reason=="unparseable")
      ' "$sanitized" >/dev/null || fail "$mode sanitized log missing safe records or withholding markers"
      ;;
  esac

  if [[ $mode == capture-failed ]]; then
    "$real_jq" -e '.collection_exit_status!=0' "$extracted/collection-status.json" >/dev/null || fail 'capture failure not explicit'
    "$real_jq" -es 'any(.[]; .item=="counts" and .status=="failed-exit-46") and any(.[]; .item=="rows" and .status=="failed-exit-46")' "$extracted/capture.jsonl" >/dev/null || fail 'query failure not explicit'
    "$real_jq" -e '.components==null and .component_sum==null and .still_matches_gate_total==null
      and .gate.reported_total==4' "$extracted/capture.json" >/dev/null || fail 'failed count query was represented as zero or lost the gate total'
  else
    expected_documents=2
    [[ $mode != export-safety ]] || expected_documents=201
    [[ $mode != pinned-seed ]] || expected_documents=5
    "$real_jq" -e --argjson documents "$expected_documents" \
      '.document_versions_owed==$documents and .grammar_items_owed==2' "$extracted/counts.json" >/dev/null || fail 'exact count components missing'
    "$real_jq" -e --argjson matches "$([[ $mode == export-safety ]] && echo false || echo true)" '
      .still_matches_gate_total==$matches and .counts_captured_at!=null' "$extracted/capture.json" >/dev/null ||
      fail 'later counts were not compared with the gate total'
    if [[ $mode == pinned-seed ]]; then
      # Every owed row is counted; the gate's total is compared with the rows it counts, which leave
      # the pinned seed's four out, and the capture records that the exclusion applied.
      "$real_jq" -e '.components.excluded_documents_owed==4 and .component_sum==7 and .gate_counted_sum==3
        and .block_index_excluded.seed_dump_sha256=="9b0349e48790a80eafe98e3698f999024579020d3cc54289f5d83af037fd6ca0"
        and (.block_index_excluded.artifact_ids|length)==4' "$extracted/capture.json" >/dev/null ||
        fail 'pinned seed capture did not count the four apart or record the exclusion'
      grep -q '"message_class":"stack.sh: block-index waits leave out unindexable documents".*"artifact_ids":\["6d24d231-20c9-41b1-9d43-8ac68d79b843","8d394b39-3288-41c8-b7c9-b3ddd3374ae6","ab484197-58f4-4279-bcbb-ec453dbb47ac","ec571e3c-d70e-4ea1-abdb-997dc40d3321"\]' \
        "$COMPARE_SCRATCH/output" || fail 'pinned seed exclusion note missing from the sanitized pod output'
    else
      "$real_jq" -e '.block_index_excluded==null and .components.excluded_documents_owed==null
        and .gate_counted_sum==.component_sum' "$extracted/capture.json" >/dev/null ||
        fail "$mode recorded an exclusion for a seed that has none"
    fi
    "$real_jq" -e '.documents.rows[0].retired and .documents.rows[1].latest_version==0 and .grammar.rows[0].source_deleted and (.grammar.rows[1].source_found|not)' "$extracted/rows.json" >/dev/null || fail 'raw debt identifiers or flags missing'
    cmp -s "$COMPARE_SCRATCH/stack/rows.json" "$extracted/rows.json" || fail 'raw debt output changed'
  fi
  if [[ $mode == truncated || $mode == export-safety ]]; then
    "$real_jq" -es 'any(.[]; .item=="row_ids" and .status=="truncated-at-200-per-table")' "$extracted/capture.jsonl" >/dev/null || fail 'truncation not explicit'
  fi
  if [[ $mode == dispatch-exited ]]; then
    grep -q '"message_class":"stack.sh: dispatch exited during block-index backfill"' "$COMPARE_SCRATCH/output" || fail 'dispatch-exited sanitized marker missing from pod output'
  fi
  if [[ $mode == command-sanitizer-failed ]]; then
    # Setup succeeded with its sanitizer failing: the Job said so and went on to replay-prepare,
    # whose own failure is the one the capture and the exit status report.
    grep -q 'Preparation command output sanitization failed (status 52)' "$COMPARE_SCRATCH/output" ||
      fail 'a failed sanitizer of a successful command was not reported'
    [[ $events == *"replay-prepare $BASE_COMMIT"* ]] || fail 'a failed sanitizer of a successful command stopped the preparation'
  fi
  case_name=$mode
  case $mode in
    gate-timeout) case_name=prepare-diagnostic-timeout ;;
    dispatch-exited) case_name=prepare-diagnostic-server-exit ;;
    capture-failed) case_name=prepare-diagnostic-query-failure ;;
    missing-log|sanitizer-failed) case_name=prepare-diagnostic-log-failure ;;
    export-safety)
      case_name=prepare-diagnostic-export-safety
      "$real_jq" -e '.documents.rows|length==200' "$extracted/rows.json" >/dev/null || fail 'bounded identity population not retained'
      ;;
  esac
  printf 'PASS: %s preserves exit %d, safe sanitized evidence and privacy boundaries\n' "$case_name" "$expected"
done

# Pinning check: a wrong staged index SHA256 must refuse before stack.sh setup runs.
export LOADTEST_TEST_CASE=index-mismatch COMPARE_SCRATCH=$temporary_dir/index-mismatch
stage_workspace "$COMPARE_SCRATCH"
rc=0
env REPLAY_STAGED_INDEX_GENERATION=5678 \
  REPLAY_STAGED_INDEX_SHA256=0000000000000000000000000000000000000000000000000000000000000000 \
  bash "$COMPARE_SCRATCH/src/packages/envoy/loadtest/jobs/compare-replay.sh" --prepare-only \
  >"$COMPARE_SCRATCH/output" 2>&1 || rc=$?
((rc == 1)) || fail "index-mismatch exited $rc, expected 1"
[[ ! -e $COMPARE_SCRATCH/stack/events ]] || fail 'index-mismatch reached stack.sh setup'
printf 'PASS: pinned staged index SHA256 mismatch is refused before stack setup\n'
printf 'PASS: all preparation diagnostic failure, success and privacy checks passed\n'
