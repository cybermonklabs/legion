#!/usr/bin/env bash





set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
started=$SECONDS
started_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)
check=setup
mode=''
work=''

begin() {
  check=$1
  echo "== $check"
}
note() { echo "   $*"; }
pass() { echo "ok $check"; }
fail() {
  echo "FAIL $check: $*" >&2
  exit 1
}
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

cleanup() {
  local rc=$1
  trap - EXIT
  set +e
  if [ -n "$work" ] && run_passed "$rc"; then
    rm -rf "$work"
  fi
  run_verdict "$rc" \
    "dispatch doc links${mode:+ $mode}: PASS in $((SECONDS - started))s" \
    "dispatch doc links${mode:+ $mode}: FAIL at $check after $((SECONDS - started))s${work:+ (work directory: $work)}"
}
trap 'cleanup "$?"' EXIT

sha256_of() {
  local sum
  sum=$(sha256sum "$1") || return 1
  echo "${sum%% *}"
}

record_driver_file() {
  local file=$1 sum head_blob committed=false at_built=absent
  sum=$(sha256_of "$root/$file")
  head_blob=$(git -C "$root" rev-parse --verify --quiet "HEAD:$file" || true)
  if [ -n "$head_blob" ] && [ "$head_blob" = "$(git -C "$root" hash-object -- "$file")" ]; then
    committed=true
  else
    note "$file differs from the checkout's HEAD $driver_commit"
  fi
  if [ -f "$work/tree/$file" ]; then
    at_built=other
    if [ "$(sha256_of "$work/tree/$file")" = "$sum" ]; then
      at_built=same
    fi
  fi
  jq -nc --arg path "$file" --arg sha256 "$sum" --argjson committed "$committed" --arg at_built "$at_built" \
    '{path: $path, sha256: $sha256, matches_checkout_head: $committed, at_built_commit: $at_built}' \
    >>"$work/driver.jsonl"
}

commit=''
base_ledger=''
out=''
while [ $# -gt 0 ]; do
  case "$1" in
    --commit | --mode | --base-ledger | --out)
      [ $# -ge 2 ] || fail "$1 takes a value"
      name=${1#--}
      value=$2
      shift 2
      ;;
    --commit=* | --mode=* | --base-ledger=* | --out=*)
      name=${1%%=*}
      name=${name#--}
      value=${1#*=}
      shift
      ;;
    *) fail "unknown argument '$1': this script takes --commit, --mode, --base-ledger and --out" ;;
  esac
  case "$name" in
    commit) commit=$value ;;
    mode) mode=$value ;;
    base-ledger) base_ledger=$value ;;
    out) out=$value ;;
  esac
done

begin prerequisites
[ -n "$commit" ] || fail "--commit is required: it names the commit the stack is built at"
case "$mode" in
  base | head) ;;
  *) fail "--mode is required and is base or head, not '$mode'" ;;
esac
case "$out" in
  /*) ;;
  *) fail "--out is required and names an absolute directory, not '$out'" ;;
esac
if [ -e "$out" ]; then
  [ -d "$out" ] || fail "--out $out is no directory"
  [ -z "$(find "$out" -mindepth 1 -print -quit)" ] ||
    fail "--out $out holds files already: name an empty or new directory, so no earlier run's ledger reads as this run's"
fi
if [ "$mode" = head ]; then
  [ -n "$base_ledger" ] ||
    fail "--base-ledger is required in head mode: it names the ledger a base run wrote (<its --out>/doc-links-base.json)"
  if [ ! -f "$base_ledger" ] || [ ! -r "$base_ledger" ]; then
    fail "--base-ledger $base_ledger is no readable file"
  fi
  base_ledger=$(cd "$(dirname "$base_ledger")" && pwd)/$(basename "$base_ledger")
elif [ -n "$base_ledger" ]; then
  fail "--base-ledger is for head mode alone: a base run writes the ledger a head run is held to"
fi
for tool in git tar bun go jq psql python3 sha256sum nproc; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
pg_bin=${DISPATCH_E2E_PG_BIN:-}
[ -n "$pg_bin" ] ||
  fail "DISPATCH_E2E_PG_BIN is required: it names the directory holding initdb and pg_ctl, from which the run starts a Postgres of its own"
for tool in initdb pg_ctl; do
  [ -x "$pg_bin/$tool" ] || fail "DISPATCH_E2E_PG_BIN=$pg_bin holds no $tool"
done

mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    DISPATCH_E2E_PG_BIN) ;;
    DISPATCH_E2E_* | DOC_LINKS_* | PLAYWRIGHT_BASE_URL | DATABASE_URL)
      unset "$name"
      note "dropped $name from the environment"
      ;;
  esac
done

sha=$(git -C "$root" rev-parse --verify --quiet "$commit^{commit}") ||
  fail "--commit '$commit' names no commit of the repository of $root (a shallow clone may need it fetched)"
tree_sha=$(git -C "$root" rev-parse "$sha^{tree}")
driver_commit=$(git -C "$root" rev-parse --verify HEAD) || fail "$root has no HEAD commit to name the driver by"

legacy_head=0
native_link_commit=fc85e44085b060de9398978c6ed51990af38de71
if [ "$mode" = head ] && [ "$(git -C "$root" rev-parse --is-shallow-repository)" = false ] &&
  common=$(git -C "$root" merge-base "$sha" "$native_link_commit" 2>/dev/null) &&
  [ "$common" != "$native_link_commit" ]; then
  legacy_head=1
  note "Git history places $sha before native document links"
fi

driver_files=()
for path in "$root"/packages/dispatch/e2e/doc-links*.ts; do
  if [ -f "$path" ]; then
    driver_files+=("${path#"$root"/}")
  fi
done
[ -f "$root/packages/dispatch/e2e/doc-links.e2e.ts" ] ||
  fail "this checkout holds no packages/dispatch/e2e/doc-links.e2e.ts: the driver runs from the checkout this script is in"
note "the stack is built at $sha (tree $tree_sha)"
note "the driver is this checkout's, at $driver_commit: ${driver_files[*]}"
[ "$driver_commit" = "$sha" ] || note "the checkout's HEAD is not the built commit"
pass

begin tree
work=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-doc-links.XXXXXXXX")
note "work directory $work"
mkdir -p "$work/tree" "$out"
git -C "$root" archive "$sha" | tar -x -C "$work/tree" || fail "could not take the tree of $sha"
: >"$work/driver.jsonl"
for file in scripts/e2e/dispatch-doc-links.sh "${driver_files[@]}"; do
  record_driver_file "$file"
done
: >"$work/removed.jsonl"
for path in "$work/tree"/packages/dispatch/e2e/doc-links*.ts; do
  [ -f "$path" ] || continue
  file=${path#"$work/tree"/}
  if [ ! -f "$root/$file" ]; then
    note "removed $file, which the tree of $sha holds and this checkout does not"
    jq -nc --arg path "$file" '$path' >>"$work/removed.jsonl"
  fi
  rm -f "$path"
done
for file in "${driver_files[@]}"; do
  cp "$root/$file" "$work/tree/$file"
done
note "copied ${#driver_files[@]} driver files over the tree of $sha"
pass

begin install
(cd "$work/tree" && bun install --frozen-lockfile) >"$out/install.log" 2>&1 ||
  fail "bun install --frozen-lockfile failed in the tree of $sha (log: $out/install.log)"
pass

begin e2e
: >"$out/run.stderr"
{
  (
    cd "$work/tree/packages/dispatch" || exit 1
    export DOC_LINKS_MODE="$mode" DOC_LINKS_OUT="$out" DOC_LINKS_COMMIT="$sha"
    if [ "$mode" = head ]; then
      export DOC_LINKS_BASE="$base_ledger" DOC_LINKS_LEGACY_HEAD="$legacy_head"
    fi
    bun run build:contracts &&
      bun --bun run build:web &&
      exec bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 \
        --output="$out/playwright" e2e/doc-links.e2e.ts
  ) 2>"$out/run.stderr" | tee "$out/run.stdout"
  statuses=("${PIPESTATUS[@]}")
} || true
e2e_status=${statuses[0]}
tee_status=${statuses[1]}
note "the e2e run exited $e2e_status"

begin summary
ledger_input=$out/doc-links-$mode.json
[ -f "$ledger_input" ] || ledger_input=/dev/null
network_input=$out/doc-links-$mode-network.jsonl
[ -f "$network_input" ] || network_input=/dev/null
base_input=/dev/null
base_sum=''
if [ "$mode" = head ]; then
  base_input=$base_ledger
  base_sum=$(sha256_of "$base_ledger")
fi
built_entry=$(grep -o -m 1 '/assets/index-[A-Za-z0-9_-]*\.js' "$work/tree/packages/dispatch/web/dist/index.html" 2>/dev/null || true)
built_entry=${built_entry%%$'\n'*}
cgroup_file=''
cgroup_value=''
if [ -r /sys/fs/cgroup/cpu.max ]; then
  cgroup_file=/sys/fs/cgroup/cpu.max
  cgroup_value=$(cat /sys/fs/cgroup/cpu.max)
elif [ -r /sys/fs/cgroup/cpu/cpu.cfs_quota_us ] && [ -r /sys/fs/cgroup/cpu/cpu.cfs_period_us ]; then
  cgroup_file=/sys/fs/cgroup/cpu/cpu.cfs_quota_us
  cgroup_value="$(cat /sys/fs/cgroup/cpu/cpu.cfs_quota_us) $(cat /sys/fs/cgroup/cpu/cpu.cfs_period_us)"
fi

# shellcheck disable=SC2016 # the program is jq's, and $name is jq's variable
summary_program='
def num: if type == "string" and test("^-?[0-9]+(\\.[0-9]+)?$") then tonumber else . end;
def slog_fields:
  [match("([A-Za-z_][A-Za-z0-9_.]*)=(\"(?:[^\"\\\\]|\\\\.)*\"|[^ ]*)"; "g") | .captures | map(.string)]
  | map({key: .[0], value: (.[1] | if startswith("\"") then (try fromjson catch .) else . end)})
  | from_entries;
def request_line:
  if startswith("{") then fromjson? | objects | select(.message == "dispatch: request")
  elif contains("msg=\"dispatch: request\"") then slog_fields | select(.msg == "dispatch: request")
  else empty end;
def family_of: split(" ")[0];
def id_of: (split(" ")[1] // "") | split(":")[1:] | join(":");
def post_read: family_of | . == "comment" or . == "ask" or . == "message";
($ledger[0] // null) as $l
| ($l.seed.tokens // {}) as $tokens
| ($tokens | to_entries | map({key: .value, value: .key}) | from_entries) as $token_of
| ($tokens["{comment-short}"] // "") as $short
| ($stderr | split("\n") | map(request_line)) as $requests
| [{page: "first", context: "load-first"}, {page: "second", context: "load-second"}]
  | map(
      . as $p
      | ($l.steps.s1 // {})[$p.page] as $load
      | [($load.requests // [])[] | .seq] as $seqs
      | if $load == null or ($seqs | length) == 0 or any($seqs[]; type != "number") then
          {page: $p.page, context: $p.context, recorded: false, single_reads: null}
        else
          ($seqs | max) as $last
          | [ $network[]
              | select(.context == $p.context and .method == "GET" and .multi == null and .seq <= $last)
              | ([(.reads // [])[] | select(post_read)][0]) as $read
              | select($read != null)
              | ($read | id_of) as $id
              | {seq, path, outcome, status, read: $read, token: ($token_of[$id] // null),
                 shortened_id: ($short != "" and $id == $short)} ] as $singles
          | ($singles | map(select(.shortened_id | not))) as $counted
          | {page: $p.page, context: $p.context, recorded: true, last_seq: $last,
             single_reads: ($counted | length),
             by_family: ($counted | group_by(.read | family_of)
               | map({key: (.[0].read | family_of), value: length}) | from_entries),
             shortened_id_reads: ($singles | map(select(.shortened_id)) | length),
             ledger_by_family: ($load.by_family // null),
             reads: $singles}
        end
    ) as $loads
| ($requests
   | map(select(.member_of == null and ((.user_agent // "") | test("^doc-links/" + $mode + "/[^/]+/multi-[0-9]+$"))))
   | map({time, user_agent, method, route, status: (.status | num), elapsed_ms: (.elapsed_ms | num),
          bytes: (.bytes | num), db_ms: (.db_ms | num), db_wait_ms: (.db_wait_ms | num)})) as $multi
| ($requests | map(.web_build // empty) | group_by(.) | map({web_build: .[0], lines: length})) as $builds
| {
    check: "c-doc-links-production",
    mode: $mode,
    started_at: $started_at,
    finished_at: $finished_at,
    built: {requested: $requested, commit: $sha, tree: $tree},
    driver: {
      script: "scripts/e2e/dispatch-doc-links.sh",
      checkout_head: $driver_commit,
      files: $driver,
      removed_from_built_tree: $removed
    },
    base_ledger: (if $mode == "head"
      then {path: $base_path, sha256: $base_sum, commit: ($base[0].commit // null)}
      else null end),
    e2e: {
      exit_status: $e2e_status,
      ledger_written: ($ledger | length > 0),
      ledger_error: ($l.error // null),
      network_entries: ($network | length)
    },
    verdicts: ($l.verdicts // null),
    negative_controls: (if $mode == "base" then ($l.negative_controls // null) else null end),
    initial_load_single_reads: $loads,
    singles_assertion: (if $mode == "head"
      then {asserted: true, pass: ($loads | all(.recorded and .single_reads == 0))}
      else {asserted: false, pass: null} end),
    client_bundle: {
      built_entry_chunk: (if $built_entry == "" then null else $built_entry end),
      web_builds: $builds
    },
    multi_reads: $multi,
    cpu: {
      nproc: $nproc,
      cgroup: (if $cgroup_file == "" then null else {file: $cgroup_file, value: $cgroup_value} end)
    }
  }'
jq -n \
  --arg mode "$mode" --arg requested "$commit" --arg sha "$sha" --arg tree "$tree_sha" \
  --arg driver_commit "$driver_commit" --argjson e2e_status "$e2e_status" \
  --arg started_at "$started_at" --arg finished_at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
  --arg base_path "$base_ledger" --arg base_sum "$base_sum" --arg built_entry "$built_entry" \
  --argjson nproc "$(nproc)" --arg cgroup_file "$cgroup_file" --arg cgroup_value "$cgroup_value" \
  --slurpfile driver "$work/driver.jsonl" --slurpfile removed "$work/removed.jsonl" \
  --slurpfile ledger "$ledger_input" --slurpfile base "$base_input" \
  --slurpfile network "$network_input" --rawfile stderr "$out/run.stderr" \
  "$summary_program" >"$out/summary.json" || fail "could not write $out/summary.json"
jq -r '
  "c-doc-links-production \(.mode) at \(.built.commit): e2e exit \(.e2e.exit_status); steps "
  + ((.verdicts // {}) | to_entries | map("(\(.key)) \(if .value.pass then "pass" else "fail" end)")
     | join(" ") | if . == "" then "none recorded" else . end)
  + (if .mode == "base"
     then "; negative controls " + ((.negative_controls // {}) | to_entries
       | map("\(.key) \(if .value.pass then "observed" else "not observed" end)")
       | join(" ") | if . == "" then "none recorded" else . end)
     else "" end)
  + "; single comment, ask and message reads in the first loads: "
  + (.initial_load_single_reads
     | map("\(.page) \(if .recorded then .single_reads else "unrecorded" end)") | join(", "))
' "$out/summary.json"
note "summary $out/summary.json"
pass

begin e2e-result
[ "$e2e_status" -eq 0 ] ||
  fail "the e2e run of c-doc-links exited $e2e_status (run.stderr, playwright/ and the ledgers in $out)"
[ "$tee_status" -eq 0 ] ||
  fail "tee exited $tee_status, so $out/run.stdout may not hold all of the e2e run's stdout"
pass

begin first-load-single-reads
if [ "$mode" = head ]; then
  [ "$(jq -r '.singles_assertion.pass' "$out/summary.json")" = true ] ||
    fail "a first load sent a single comment, ask or message read, or the ledger records no first load (summary.json's initial_load_single_reads)"
  note "no first load sent a single comment, ask or message read"
else
  note "reported, not asserted: base's own negative control of (1) holds its single reads"
fi
pass
run_end
