#!/usr/bin/env bash
# The driver of the after-merge check c-doc-links-production: every step of the browser check
# c-doc-links, through its driver packages/dispatch/e2e/doc-links.e2e.ts, on a Dispatch stack built
# at the commit --commit names, plus the production check's own assertion of each first load: no
# single comment, ask or message read is sent for a link written with a whole id or for an
# open-ask card.
#
#   DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin \
#     bash scripts/e2e/dispatch-doc-links.sh --commit <B> --mode base --out <absolute dir>
#   DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin \
#     bash scripts/e2e/dispatch-doc-links.sh --commit <P> --mode head \
#       --base-ledger <the base run's out>/doc-links-base.json --out <absolute dir>
#
# --commit is required and names the commit the stack is built at: for the check, P, the commit
# production's /healthz serves; for its negative control, B, the commit of main the change started
# from. Its tree is taken with `git archive` into the run's work directory under TMPDIR, so this
# checkout is never touched. The tree's own packages/dispatch/e2e/doc-links*.ts files are then
# replaced by this checkout's, every one of them: the driver this checkout holds runs on the stack
# of that commit, and B and P get the same driver bytes. A checkout that holds no doc-links.e2e.ts
# is refused.
# --mode is base or head, the driver's DOC_LINKS_MODE. --base-ledger names the ledger a base run
# wrote: a head run requires it, and a base run refuses it.
# --out is an absolute directory that is empty or does not exist yet, so no earlier run's ledger
# reads as this run's. The run writes there what the driver writes (doc-links-<mode>.json,
# doc-links-<mode>-network.jsonl, playwright/), the run's stdout and stderr (run.stdout and
# run.stderr, which holds the stack's server log), install.log and summary.json.
#
# The stack is the browser suite's own (packages/dispatch/e2e/README.md): one Dispatch server built
# from the tree, its fakes and a Postgres of the run's own, started from DISPATCH_E2E_PG_BIN, a
# directory holding initdb and pg_ctl, which the run requires. Every other DISPATCH_E2E_* the shell
# exports, and PLAYWRIGHT_BASE_URL, DATABASE_URL and DOC_LINKS_*, is dropped first and its name
# printed, so the fixture writes reach no server and no database but the ones the run starts.
# Step (4) bounds a title at 5 s, which measures the machine as well as the build: run this in a
# Job with at least 4 CPU (scripts/e2e/docs/dispatch-doc-links.md).
#
# summary.json holds the built commit and its tree; the driver: this script, the checkout's HEAD,
# and each file copied with its sha256; the e2e run's exit status; each step's verdict from the
# ledger, and in base mode its negative controls; the single comment, ask and message reads of each
# first load; the client bundle the stack built and each web_build its access log names; the
# access-log line of each read of several records the first loads sent; and the CPU the run had.
# The run fails when the e2e run fails or tee could not write all of its stdout to run.stdout, and
# in head mode also when a first load sent such a single read or the ledger records no first load.
# In base mode the counts are reported: the driver's own negative control of (1) already fails a
# base whose first load sends no single read of each linked comment and two of each block's ask.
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

# cleanup prints the run's last line through lib/run-verdict.sh. The work directory holds the
# commit's tree with its node_modules and builds: it goes with a pass and stays for a failure.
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

# record_driver_file FILE adds FILE's line to the driver files summary.json lists: its sha256 in
# this checkout, whether those bytes are FILE at the checkout's HEAD, and what the tree of the
# built commit held at FILE before the copy (absent, the same bytes or other bytes).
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
  # The driver reads it from the tree's packages/dispatch, so a relative path is made absolute.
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

# Each of these would point the suite at a server, a database or a harness the run did not start,
# or set the driver's inputs, which are the arguments' alone.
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

# The driver is every doc-links*.ts of this checkout's e2e directory: the spec and the modules it
# imports, whatever their number.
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
# The tree's own doc-links*.ts files go before the copy, so the driver that runs is exactly this
# checkout's set; one the checkout does not hold is named here and in summary.json.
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
# The command packages/dispatch/e2e/README.md gives for the mode, with the resolved commit as the
# ledger's commit; the run's stdout is kept beside its stderr. --retries=0 keeps the first
# attempt's evidence.
: >"$out/run.stderr"
# `|| true` keeps errexit off for the whole group, so both statuses are read from PIPESTATUS right
# after the pipeline: a failed tee is not lost behind the e2e run's own status.
{
  (
    cd "$work/tree/packages/dispatch" || exit 1
    export DOC_LINKS_MODE="$mode" DOC_LINKS_OUT="$out" DOC_LINKS_COMMIT="$sha"
    if [ "$mode" = head ]; then
      export DOC_LINKS_BASE="$base_ledger"
    fi
    exec bun run e2e -- --project=chromium --workers=1 --retries=0 \
      --output="$out/playwright" e2e/doc-links.e2e.ts 2>"$out/run.stderr"
  ) | tee "$out/run.stdout"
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
# The entry chunk the tree's SPA build names, which each page request's web_build should name.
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

# The initial load of each page of step (1), which the driver calls its first load, is the context
# load-first or load-second, from its start through the request the ledger's record of that load
# (steps.s1.first or .second) names last: the ledger lists every reference read of the load, and
# the network ledger every request of the context, the Conversation's after the load among them. A
# single read is a GET whose `multi` is null; one counts where it reads a comment, an ask or a
# message, but for the whole record behind the link written with a shortened id (the seed's token
# {comment-short}), which the assertion does not name. A ledger with no such record, or one whose
# requests carry no `seq`, is an unrecorded load, which fails a head run.
# The access log is one `dispatch: request` line per request, read by its members' names in either
# form the server writes it: the JSON object of the built tree's server, among its other lines in
# slog's text, or, where the tree predates that form, slog's text line, whose message is `msg` and a
# quoted value of which is read back as the string it quotes. The reads of several records of the
# first loads are the lines whose user_agent is doc-links/<mode>/<context>/multi-<n>
# (tagMultiReads), less the line a member whose single read answered a server fault writes of its
# own under the same user_agent, which names its read of several in member_of.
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
# The run's verdict line: the steps as the ledger judged them, base's negative controls, and the
# single reads of each first load.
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
