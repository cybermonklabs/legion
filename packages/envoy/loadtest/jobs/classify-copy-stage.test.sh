#!/usr/bin/env bash
# Execute the real entrypoint with isolated command fixtures, without a database, network or Job.
set -Eeuo pipefail
((EUID != 0)) || { printf 'copy-stage proof requires a non-root user, as the entrypoint does\n' >&2; exit 2; }
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d "${TMPDIR:?}/classify-copy-test.XXXXXX")
cleanup() {
  local pid
  if [[ -f $tmp/deadline/hung.pid ]]; then
    read -r pid <"$tmp/deadline/hung.pid"
    [[ $pid =~ ^[0-9]+$ ]] && kill -KILL "$pid" 2>/dev/null || true
  fi
  rm -rf -- "$tmp"
}
trap cleanup EXIT
trap 'printf "copy-stage proof failed at line %s, case %s\n" "$LINENO" "${fail:-deadline}" >&2; if [[ -n ${stages:-} ]]; then jq -c "{copy_database,copy_fixup,interrupted_step,step_elapsed_ms}" "$stages" >&2; fi' ERR
mkdir -p "$tmp/bin"
real_timeout=$(command -v timeout)
cat >"$tmp/bin/timeout" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
export FIXTURE_TIMEOUT_ID=$BASHPID
printf '%s\t%s\t%s\n' "$FIXTURE_TIMEOUT_ID" "$1" "$2" >>"$FIXTURE_ROOT/timeouts"
exec "$FIXTURE_REAL_TIMEOUT" "$@"
SH

cat >"$tmp/bin/curl" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
out= url=
while (($#)); do
  case "$1" in
    --output) out=$2; shift 2;;
    --upload-file) exit 0;;
    *) url=$1; shift;;
  esac
done
case "$url" in
  */token) printf '{"access_token":"fixture"}\n';;
  *staged.jsonl*) cp "$FIXTURE_ROOT/staged.jsonl" "$out";;
  *seed.part*) cp "$FIXTURE_ROOT/seed.part" "$out";;
  *) exit 91;;
esac
SH
cat >"$tmp/bin/git" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$BASE_COMMIT"
SH
cat >"$tmp/bin/psql" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
sql=${!#}
case "$sql" in
  'select max(version)'*) printf '114\n';;
  'create database dispatch_replay_classify_de491400 template dispatch_replay_seed')
    printf 'copy\n' >>"$FIXTURE_ROOT/trace"
    printf '%s\n' "$FIXTURE_TIMEOUT_ID" >>"$FIXTURE_ROOT/copy-timeout-ids";;
  'insert into people'*)
    printf 'person\n' >>"$FIXTURE_ROOT/trace"
    printf '%s\n' "$FIXTURE_TIMEOUT_ID" >>"$FIXTURE_ROOT/copy-timeout-ids"
    [[ $FIXTURE_FAIL != person ]] || exit 23;;
  *to_regclass*)
    printf 'legacy\n' >>"$FIXTURE_ROOT/trace"
    printf '%s\n' "$FIXTURE_TIMEOUT_ID" >>"$FIXTURE_ROOT/copy-timeout-ids"
    if [[ $FIXTURE_FAIL == timeout || $FIXTURE_FAIL == term ]]; then
      printf '%s\n' "$BASHPID" >"$FIXTURE_ROOT/hung.pid"
      if [[ $FIXTURE_FAIL == timeout ]]; then trap '' TERM; else trap 'exit 143' TERM; fi
      while :; do :; done
    fi
    [[ $FIXTURE_FAIL != legacy ]] || exit 24;;
esac
SH
cat >"$tmp/bin/pg_restore" <<'SH'
#!/usr/bin/env bash
exit 0
SH
cat >"$tmp/bin/go" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
[[ $1 == build && $2 == -o ]]
case "${!#}" in
  ./cmd/dispatch-migrate-copy) cp "$FIXTURE_ROOT/migrate-helper" "$3";;
  ./cmd/dispatch-classify-owed-docs) cp "$FIXTURE_ROOT/classify-helper" "$3";;
  *) exit 92;;
esac
chmod +x "$3"
SH
chmod +x "$tmp/bin/curl" "$tmp/bin/git" "$tmp/bin/psql" "$tmp/bin/pg_restore" "$tmp/bin/go" "$tmp/bin/timeout"

run_case() {
  local fail=$1 expected=$2 root=$tmp/$1 rc=0
  mkdir -p "$root/scratch/src/packages/envoy/loadtest/jobs"
  cp "$here/classify-owed-docs.sh" "$here/classify-output-allowlist.jq" \
    "$here/classify-copy-person.sql" "$here/classify-copy-legacy.sql" \
    "$root/scratch/src/packages/envoy/loadtest/jobs/"
  cat >"$root/scratch/src/packages/envoy/loadtest/stack.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
if [[ $1 == start ]]; then
  mkdir -p "$LOADTEST_ROOT"
  printf '{"ports":{"postgres":55999}}\n' >"$LOADTEST_ROOT/stack.json"
fi
SH
  cat >"$root/migrate-helper" <<'SH'
#!/usr/bin/env bash
printf 'migrate\n' >>"$FIXTURE_ROOT/trace"
printf '{"record":"disposable-copy-migrated","status":"ok","database":"dispatch_replay_classify_de491400","migration_before":114,"migration_after":20261210003352,"stderr_detail":"withheld-by-policy"}\n'
SH
  cat >"$root/classify-helper" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
while (($#)); do
  if [[ $1 == --out ]]; then
    printf '{"record":"owed-document-classifier-error","status":"invalid_arguments","stderr_detail":"withheld-by-policy"}\n' >"$2"
    exit 7
  fi
  shift
done
exit 93
SH
  printf 'synthetic seed\n' >"$root/seed.part"
  mkdir -p "$root/scratch"
  printf 'synthetic patch\n' >"$root/scratch/classifier.patch"
  local seed_sha patch_sha index_sha
  seed_sha=$(sha256sum "$root/seed.part"); seed_sha=${seed_sha%% *}
  patch_sha=$(sha256sum "$root/scratch/classifier.patch"); patch_sha=${patch_sha%% *}
  jq -nc --arg sha "$seed_sha" '{bundle:{parts:[]},seed:{parts:[{file:"seed.part",sha256:$sha}]}}' \
    >"$root/scratch/src/packages/envoy/loadtest/replay-2026-10-26.json"
  jq -nc --arg sha "$seed_sha" '{name:"in/INFRA-7301/replay-2026-10-26/seed.part",generation:"1",file:"seed.part",sha256:$sha}' >"$root/staged.jsonl"
  index_sha=$(sha256sum "$root/staged.jsonl"); index_sha=${index_sha%% *}
  if [[ $fail == missing ]]; then
    rm -- "$root/scratch/src/packages/envoy/loadtest/jobs/classify-copy-person.sql"
  fi
  FIXTURE_ROOT=$root FIXTURE_FAIL=$fail FIXTURE_REAL_TIMEOUT=$real_timeout PATH="$tmp/bin:$PATH" \
    BUILD_BUCKET=fixture CLASSIFY_RUN=synthetic CLASSIFY_POD_UID=00000000-0000-0000-0000-000000000000 \
    CLASSIFY_SCRATCH=$root/scratch BASE_COMMIT=de4914008508f10fd3e9c1c29d258890e58fae73 \
    BASE_TREE=b0f605450da96ab1dc792d543629e621225e5083 \
    CLASSIFIER_PATCH_GENERATION=1 CLASSIFIER_PATCH_SHA256=$patch_sha \
    REPLAY_STAGED_INDEX_GENERATION=1 REPLAY_STAGED_INDEX_SHA256=$index_sha SEED_DUMP_SHA256=$seed_sha \
    bash "$root/scratch/src/packages/envoy/loadtest/jobs/classify-owed-docs.sh" >"$root/stdout" 2>"$root/stderr" || rc=$?
  ((rc == expected)) || { printf 'copy fixture %s: expected exit %d, got %d\n' "$fail" "$expected" "$rc" >&2; exit 1; }
  local stages=$root/scratch/out/classification-stage-status.json
  jq -Rc -f "$here/classify-output-allowlist.jq" "$stages" | jq -e '.record_withheld == false' >/dev/null
  jq -e '.step_elapsed_ms.copy_database | type == "number" and . >= 0 and floor == .' "$stages" >/dev/null
  jq -e '.interrupted_step == null' "$stages" >/dev/null
  if [[ $fail == none ]]; then
    diff -u <(printf 'copy\nperson\nlegacy\nmigrate\n') "$root/trace"
    jq -e '.copy_database.exit_status == 0 and .copy_fixup.status == "complete" and .copy_fixup.shares_bound_with == "copy_database" and .migrate_copy.exit_status == 0 and .classify.exit_status == 7' "$stages" >/dev/null
    jq -e '.step_elapsed_ms | all(.[]; type == "number" and . >= 0 and floor == .)' "$stages" >/dev/null
    jq -Rn '[inputs] | unique | length == 1' "$root/copy-timeout-ids" >/dev/null
    local timeout_id
    read -r timeout_id <"$root/copy-timeout-ids"
    grep -Fx "$timeout_id"$'\t--kill-after=2\t180' "$root/timeouts" >/dev/null
  else
    case "$fail" in
      person) diff -u <(printf 'copy\nperson\n') "$root/trace";;
      legacy) diff -u <(printf 'copy\nperson\nlegacy\n') "$root/trace";;
      missing) diff -u <(printf 'copy\n') "$root/trace";;
    esac
    jq -e --argjson rc "$expected" '.exit_status == $rc and .copy_database.exit_status == 0 and .copy_fixup.status == "failed" and .copy_fixup.exit_status == $rc and .build_helpers.status == "not-attempted" and .migrate_copy.status == "not-attempted" and .classify.status == "not-attempted"' "$stages" >/dev/null
  fi
}
run_case none 7
run_case person 23
run_case legacy 24
run_case missing 1

# Exercise TERM-responsive and TERM-resistant final fixups under short synthetic budgets.
# shellcheck source=packages/envoy/loadtest/jobs/classify-owed-docs.sh
source "$here/classify-owed-docs.sh"
deadline=$tmp/deadline
mkdir -p "$deadline/status"
for mode in term timeout; do
  rc=0
  expected=124
  [[ $mode != timeout ]] || expected=137
  FIXTURE_ROOT=$deadline FIXTURE_FAIL=$mode FIXTURE_REAL_TIMEOUT=$real_timeout PATH="$tmp/bin:$PATH" \
    run_bounded_copy_stage 1 "$tmp/bin/psql" 55999 "$DISPOSABLE_DB" "$deadline/status" "$here" \
    >"$deadline/stdio" 2>&1 || rc=$?
  ((rc == expected && copy_rc == 0 && fixup_rc == expected)) || {
    printf 'deadline fixture %s: wrapper=%d copy=%d fixup=%d\n' "$mode" "$rc" "$copy_rc" "$fixup_rc" >&2
    exit 1
  }
  jq -e '.interrupted_step == "fixup_legacy" and
    (.step_elapsed_ms.copy_database | type == "number") and
    (.step_elapsed_ms.fixup_person | type == "number") and
    (.step_elapsed_ms.fixup_legacy | type == "number" and . >= 0 and floor == .) and .step_elapsed_ms.migrate_copy == null' \
    <<<"$copy_timing_json" >/dev/null
  if [[ $mode == term ]]; then
    jq -Rn --argjson timing "$copy_timing_json" '
      [inputs | split("\t") | select(.[1] == "fixup_legacy")] as $rows |
      ($rows | map(select(.[0] == "start")) | .[0][2] | tonumber) as $start |
      ($rows | map(select(.[0] == "end")) | .[0][2] | tonumber) as $end |
      $timing.step_elapsed_ms.fixup_legacy == ($end - $start)' \
      "$deadline/status/copy-steps.tsv" | jq -e . >/dev/null
  else
    jq -e '.step_elapsed_ms.fixup_legacy >= 2000' <<<"$copy_timing_json" >/dev/null
  fi
done
printf 'classify-copy-stage.test.sh: PASS (copy-before-fixups-before-migrate, each-fixup-failure-stops-helper, missing-SQL-fails, shared-timeout-identity, integer-step-timings, TERM-and-KILL-running-step)\n'
