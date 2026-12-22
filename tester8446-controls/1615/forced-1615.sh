#!/usr/bin/env bash
# forced-1615.sh <arm> <tree> <keep dir>
#
# One forced run of found row 1615 (INFRA-8446): //packages/pi-envoy:smoke_role_takeover's R8 row 1
# Oh My Pi case, "an Oh My Pi plugin reload claims under the id that holds the role", with the claim
# stamp of that row's role held back 1.5 s inside the listener (role-takeover-1615-cause.md,
# section 4), read into a verdict. <arm> is base or head; manifest.tsv beside this script names the
# arm's commit, the row, the recorded failure text and the cap, and inputs.tsv its overlay files.
#
#   1. Checks <tree> is a checkout of the arm's commit and extracts that commit with `git archive`
#      into $FORCED_1615_SCRATCH/tree (default ${TMPDIR:-/tmp}/forced-1615/tree; the same path
#      every run, so each run's Go build reads the build cache the run before it filled).
#   2. Holds each overlay input of the arm to its sha256 in inputs.tsv: the file the commit holds
#      and the copy under files/ here. Then it puts each copy in place of the commit's file.
#      The overlay is the forcing in packages/envoy/internal/store/role_claim.go and the smoke
#      script cut to R8 row 1's Oh My Pi case alone; README.md says what each holds.
#   3. Uses the Bun that .bun-version pins: `bun` on PATH where its revision is that pin, else the
#      .github/actions/setup-bun row (x64, x64-baseline or aarch64) fetched through the tree's
#      .github/scripts/ci-tools.sh into $FORCED_1615_TOOLS (default <scratch>-tools). Then it runs
#      `bun install --frozen-lockfile` in the copy.
#   4. Builds natsd, fixturebuckets and the forced listener with `CGO_ENABLED=0 go build` (pure Go,
#      race off, as //packages/envoy:envoy_stack_binaries builds them for the Bazel target) into <scratch>/bin,
#      under `flock $FORCED_1615_GO_LOCK` where that is set, and checks the listener binary holds
#      the guard text.
#   5. Runs `bash packages/pi-envoy/scripts/smoke-role-takeover.sh --listener-bin <bin>/listener`
#      from the copy's root with LEGION_ENVOY_STACK_BIN=<bin> and TMPDIR=<scratch>/t, capped at the
#      manifest's timeout, and keeps its output in <keep dir>/smoke.out. The smoke's logs, proxy
#      logs and client stdout are hard-linked as they appear (the smoke deletes its scratch on a
#      pass) and copied to <keep dir>/smoke-scratch; the listener's log to <keep dir>/listener.log.
#   6. Reads the row's verdict line, the line the smoke's end_row prints:
#
#        PASS: R8 row 1 — an Oh My Pi plugin reload claims under the id that holds the role — <evidence>
#        FAIL: R8 row 1 — an Oh My Pi plugin reload claims under the id that holds the role — <its first failure>
#
# The guard: the forced listener prints the line "FORCED 1615" to its stderr (the smoke's
# logs/listener.log) the first time the delay fires. This script prints each such line of the
# listener log as "forced-1615: listener.log: FORCED 1615", so a run whose forcing engaged once
# prints exactly one line ending ": FORCED 1615".
#
# Exit 0: the listener log holds the guard line exactly once, and the smoke printed exactly one
#         verdict line of the row, its PASS line.
# Exit 1: the guard as for 0, and exactly one verdict line of the row, which is
#           FAIL: <row> — <the manifest's text>
#         that is, its first failure is the assertion "its claim under the holder's own id is
#         granted" reading 409 where it wants 200.
# Exit 2: every other end: a bad argument, a tree at another commit, an overlay input whose sha256
#         differs, a Bun fetch, install or build that failed, a smoke that refused (its exit 2),
#         timed out or was signalled, no verdict line of the row or more than one, a FAIL line of
#         the row with another first failure, or a guard line count other than 1.
# The last line is always "forced-1615: exit <n>: <reason>"; <keep dir>/verdict.txt holds it and
# <keep dir>/smoke-status the smoke's own exit.
#
# FORCED_1615_READ=<keep dir> forced-1615.sh <arm>: run nothing; read <keep dir>/smoke.out,
# listener.log and smoke-status as one run's and decide as a live run does.
set -uo pipefail

readonly id=1615
readonly guard_line="FORCED ${id}"
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
readonly here
scratch=${FORCED_1615_SCRATCH:-${TMPDIR:-/tmp}/forced-1615}
tools=${FORCED_1615_TOOLS:-${scratch}-tools}

keep=''
watcher=''
cleared=''

say() { printf 'forced-1615: %s\n' "$*"; }

verdict() {
  local line="forced-1615: exit $1: $2"
  printf '%s\n' "$line"
  [ -z "$keep" ] || printf '%s\n' "$line" >"$keep/verdict.txt"
  exit "$1"
}

# shellcheck disable=SC2317 # run by the EXIT trap
cleanup() {
  if [ -n "$watcher" ]; then
    kill "$watcher" 2>/dev/null
    wait "$watcher" 2>/dev/null
  fi
  [ -z "$cleared" ] || rm -rf -- "$scratch/tree" "$scratch/bin" "$scratch/t" "$scratch/links" "$scratch/smoke-done"
}
trap cleanup EXIT
trap 'verdict 2 "interrupted"' HUP INT TERM

# ---- the arm -------------------------------------------------------------------------------------
[ "$#" -ge 1 ] || verdict 2 "usage: forced-1615.sh <base|head> <tree> <keep dir>"
arm=$1
case "$arm" in
  base | head) ;;
  *) verdict 2 "the arm is base or head, not '$arm'" ;;
esac
# manifest.tsv: id, arm, tree, ref, package, test, timeout, guard, env, goflags, want, text, label.
row_fields=$(awk -F'\t' -v id="$id" -v arm="$arm" 'NR > 1 && $1 == id && $2 == arm' "$here/manifest.tsv")
[ "$(printf '%s\n' "$row_fields" | grep -c .)" = 1 ] || verdict 2 "manifest.tsv holds no single line for $id $arm"
IFS=$'\t' read -r _ _ commit _ _ smoke_row cap _ _ _ _ text label <<<"$row_fields"
[[ $commit =~ ^[0-9a-f]{40}$ ]] || verdict 2 "manifest.tsv names no 40-hex commit for $id $arm: '$commit'"
[ -n "$smoke_row" ] && [ -n "$text" ] && [ -n "$cap" ] || verdict 2 "manifest.tsv leaves the row, the text or the timeout of $id $arm empty"
readonly pass_prefix="PASS: ${smoke_row} — "
readonly fail_prefix="FAIL: ${smoke_row} — "
readonly fail_line="${fail_prefix}${text}"

# decide <dir> <the smoke's exit>: the verdict of the run that <dir>/smoke.out and
# <dir>/listener.log hold; it ends the script.
decide() {
  local dir=$1 smoke_status=$2 guards=0 count=0 line seen=''
  case "$smoke_status" in
    0 | 1) ;;
    2) verdict 2 "the smoke refused to run (exit 2)" ;;
    124 | 137) verdict 2 "the smoke did not end within $cap (timeout exit $smoke_status)" ;;
    *) verdict 2 "the smoke ended with status $smoke_status" ;;
  esac
  [ -f "$dir/smoke.out" ] || verdict 2 "no smoke output at $dir/smoke.out"
  if [ -f "$dir/listener.log" ]; then
    guards=$(grep -c -x -F "$guard_line" "$dir/listener.log")
    grep -x -F "$guard_line" "$dir/listener.log" | sed 's/^/forced-1615: listener.log: /'
    grep -F 'role claim refused' "$dir/listener.log" | cut -c1-600 | sed 's/^/forced-1615: listener: /'
  fi
  # What each Oh My Pi instance's claims were answered, and how long each took (the proxy's ms).
  for line in "$dir"/smoke-scratch/proxies/omp-reload-*.jsonl; do
    [ -f "$line" ] || continue
    jq -r --arg f "${line##*/}" 'select(.path == "/v1/roles/set") |
      "forced-1615: \($f): /v1/roles/set \(.status) in \(.ms) ms, response \(.response | tostring | .[0:160])"' "$line" 2>/dev/null
  done
  [ "$guards" = 1 ] ||
    verdict 2 "the listener log holds the guard line '$guard_line' $guards times, not once: the forcing did not engage as it must"
  while IFS= read -r line || [ -n "$line" ]; do
    case "$line" in
      "$pass_prefix"* | "$fail_prefix"*)
        count=$((count + 1))
        seen=$line
        ;;
    esac
  done <"$dir/smoke.out"
  [ "$count" -eq 1 ] || verdict 2 "the smoke printed $count verdict lines of '${smoke_row}', not one"
  say "the row's verdict line: $seen"
  case "$seen" in
    "$pass_prefix"*) verdict 0 "PASS: ${smoke_row}, ${guard_line} once" ;;
    "$fail_line") verdict 1 "FAIL: ${smoke_row} at the recorded text (${text}), ${guard_line} once" ;;
    *) verdict 2 "FAIL: ${smoke_row} with another first failure than the recorded text" ;;
  esac
}

if [ -n "${FORCED_1615_READ:-}" ]; then
  [ "$#" -eq 1 ] || verdict 2 "FORCED_1615_READ=<dir> forced-1615.sh <arm> takes no other argument"
  say "read $FORCED_1615_READ (no run)"
  read -r recorded_status <"$FORCED_1615_READ/smoke-status" || verdict 2 "no smoke status at $FORCED_1615_READ/smoke-status"
  decide "$FORCED_1615_READ" "$recorded_status"
fi

[ "$#" -eq 3 ] || verdict 2 "usage: forced-1615.sh <base|head> <tree> <keep dir>"
tree=$2
[ -d "$tree" ] || verdict 2 "no tree at $tree"
mkdir -p -- "$3" || verdict 2 "cannot make $3"
[ -z "$(ls -A -- "$3")" ] || verdict 2 "$3 already holds files: each run keeps its own"
keep=$(cd -- "$3" && pwd) || verdict 2 "cannot enter $3"

say "arm $arm, row '${smoke_row}' of $label, recorded text '${text}', cap $cap"
say "forced-1615.sh sha256 $(sha256sum <"${BASH_SOURCE[0]}" | cut -d' ' -f1), manifest.tsv $(sha256sum <"$here/manifest.tsv" | cut -d' ' -f1), inputs.tsv $(sha256sum <"$here/inputs.tsv" | cut -d' ' -f1)"

# ---- 1. the commit -------------------------------------------------------------------------------
at=$(git -C "$tree" rev-parse HEAD 2>&1) || verdict 2 "cannot read the commit of $tree: $at"
[ "$at" = "$commit" ] || verdict 2 "$tree is at $at, not $commit"
say "tree $tree at $commit"

cleared=1
rm -rf -- "$scratch/tree" "$scratch/bin" "$scratch/t" "$scratch/links" "$scratch/smoke-done" || verdict 2 "cannot clear $scratch"
mkdir -p -- "$scratch/tree" "$scratch/bin" "$scratch/t" "$scratch/links" || verdict 2 "cannot make $scratch"
copy=$scratch/tree
git -C "$tree" archive --format=tar "$commit" | tar -x -C "$copy"
[ "${PIPESTATUS[0]}${PIPESTATUS[1]}" = 00 ] || verdict 2 "git archive $commit into $copy failed"
say "extracted $commit into $copy"

# ---- 2. the overlay ------------------------------------------------------------------------------
# inputs.tsv: id, arm, path in the tree, the tree file's sha256 (or absent), its copy here, the
# copy's sha256.
inputs=0
while IFS=$'\t' read -r i a path want source sourcesum; do
  [ "$i" = "$id" ] && [ "$a" = "$arm" ] || continue
  if [ "$want" = absent ]; then
    [ ! -e "$copy/$path" ] || verdict 2 "$commit holds $path, which the overlay adds"
  else
    got=$(sha256sum <"$copy/$path" | cut -d' ' -f1)
    [ "$got" = "$want" ] || verdict 2 "$commit's $path has sha256 $got, want $want"
  fi
  got=$(sha256sum <"$here/$source" | cut -d' ' -f1)
  [ "$got" = "$sourcesum" ] || verdict 2 "$source has sha256 $got, want $sourcesum"
  cp -- "$here/$source" "$copy/$path" || verdict 2 "cannot put $source in place of $path"
  say "overlay $path ($want) <- $source ($sourcesum)"
  inputs=$((inputs + 1))
done < <(tail -n +2 "$here/inputs.tsv")
[ "$inputs" -gt 0 ] || verdict 2 "inputs.tsv holds no overlay file for $id $arm"

# ---- 3. Bun --------------------------------------------------------------------------------------
pinned=$(tr -d '[:space:]' <"$copy/.bun-version") || verdict 2 "cannot read .bun-version"
revision=$(bun --revision 2>/dev/null) || revision=''
if [ "${revision%%+*}" = "$pinned" ]; then
  say "bun $revision on PATH ($(command -v bun)) is the $pinned .bun-version pins"
else
  case "$(uname -m)" in
    x86_64)
      if grep -q avx2 /proc/cpuinfo 2>/dev/null; then bun_row=bun-linux-x64; else bun_row=bun-linux-x64-baseline; fi
      ;;
    aarch64 | arm64) bun_row=bun-linux-aarch64 ;;
    *) verdict 2 ".github/ci-tools.yaml holds no Bun row for a $(uname -m) machine" ;;
  esac
  # shellcheck source=/dev/null # the copy's own .github/scripts/ci-tools.sh
  . "$copy/.github/scripts/ci-tools.sh" || verdict 2 "cannot read the copy's .github/scripts/ci-tools.sh"
  bun_dir=$tools/bun-$pinned/bin
  mkdir -p -- "$bun_dir" || verdict 2 "cannot make $bun_dir"
  if [ -x "$bun_dir/bun" ] && ci_tools_verify "$bun_row" "$bun_dir/bun" existing-install; then
    say "Bun $pinned at $bun_dir/bun, fetched by an earlier run and held to the $bun_row row again"
  else
    rm -f -- "$bun_dir/bun"
    ci_tools_fetch "$bun_row" "$bun_dir/bun" || verdict 2 "ci_tools_fetch $bun_row served no Bun $pinned"
    chmod 0755 "$bun_dir/bun" || verdict 2 "cannot make $bun_dir/bun executable"
  fi
  export PATH="$bun_dir:$PATH"
  revision=$(bun --revision 2>&1) || verdict 2 "the fetched bun does not run: $revision"
  [ "${revision%%+*}" = "$pinned" ] || verdict 2 "the fetched bun is $revision, not the $pinned .bun-version pins"
  say "bun $revision ($bun_row) at $bun_dir/bun"
fi
(cd -- "$copy" && timeout --foreground 600s bun install --frozen-lockfile) >"$keep/bun-install.log" 2>&1
status=$?
tail -n 3 "$keep/bun-install.log" | sed 's/^/forced-1615: bun install: /'
[ "$status" -eq 0 ] || verdict 2 "bun install --frozen-lockfile failed (exit $status; bun-install.log)"

# ---- 4. natsd, fixturebuckets and the forced listener --------------------------------------------
bin=$scratch/bin
# CGO_ENABLED=0 and no -race: bazel/go/static_binaries.bzl builds the bundle the Bazel target reads
# (//packages/envoy:envoy_stack_binaries) with @rules_go//go/config:pure set, from plain go_binary
# rules.
build=(timeout --foreground 1800s env CGO_ENABLED=0 go build -buildvcs=false -o "$bin/" ./internal/testnats/cmd/natsd ./internal/testnats/cmd/fixturebuckets ./cmd/listener)
# The lock's wait is not the build's: the 1800 s cap starts once the lock is held.
[ -z "${FORCED_1615_GO_LOCK:-}" ] || build=(flock "$FORCED_1615_GO_LOCK" "${build[@]}")
say "$(go version); GOFLAGS=${GOFLAGS-<unset>}; build: ${build[*]}"
start=$SECONDS
(cd -- "$copy/packages/envoy" && "${build[@]}") >"$keep/go-build.log" 2>&1
status=$?
say "the build step took $((SECONDS - start))s, the lock's wait included"
sed 's/^/forced-1615: go build: /' "$keep/go-build.log"
[ "$status" -eq 0 ] || verdict 2 "go build of natsd, fixturebuckets and the forced listener failed (exit $status)"
for binary in natsd fixturebuckets listener; do
  [ -x "$bin/$binary" ] || verdict 2 "go build left no $binary in $bin"
done
grep -q -a -F "$guard_line" "$bin/listener" || verdict 2 "the built listener holds no '$guard_line': it was not built from the forced role_claim.go"
say "the listener at $bin/listener holds the forcing's guard text"

# ---- 5. the smoke --------------------------------------------------------------------------------
smoke_tmp=$scratch/t
links=$scratch/links
# link_scratch: each regular file of the smoke's scratch (logs/, proxies/, each client's .out),
# hard-linked under $links as it appears; the smoke deletes its scratch on a pass, and a link keeps
# a file whole while its writer goes on appending to it.
link_scratch() {
  local f rel
  for f in "$smoke_tmp"/smoke-role-takeover.*/logs/* "$smoke_tmp"/smoke-role-takeover.*/proxies/* \
    "$smoke_tmp"/smoke-role-takeover.*/*.out; do
    [ -f "$f" ] || continue
    rel=${f#"$smoke_tmp"/}
    rel=${rel#*/}
    [ "$f" -ef "$links/$rel" ] && continue
    mkdir -p -- "$(dirname -- "$links/$rel")"
    ln -f -- "$f" "$links/$rel" 2>/dev/null || cp -f -- "$f" "$links/$rel" 2>/dev/null
  done
}
(
  while [ ! -e "$scratch/smoke-done" ]; do
    link_scratch
    sleep 0.2
  done
) &
watcher=$!

say "running the smoke with --listener-bin $bin/listener (cap $cap)"
(cd -- "$copy" &&
  exec env TMPDIR="$smoke_tmp" LEGION_ENVOY_STACK_BIN="$bin" \
    timeout --foreground --kill-after=60s "$cap" \
    bash packages/pi-envoy/scripts/smoke-role-takeover.sh --listener-bin "$bin/listener") 2>&1 |
  tee "$keep/smoke.out"
smoke_status=${PIPESTATUS[0]}
: >"$scratch/smoke-done"
wait "$watcher" 2>/dev/null
watcher=''
link_scratch
say "the smoke exited $smoke_status"
printf '%s\n' "$smoke_status" >"$keep/smoke-status"
mkdir -p -- "$keep/smoke-scratch"
cp -a -- "$links/." "$keep/smoke-scratch/" 2>/dev/null
[ ! -f "$keep/smoke-scratch/logs/listener.log" ] || cp -- "$keep/smoke-scratch/logs/listener.log" "$keep/listener.log"
say "kept the smoke's logs, proxy logs and client stdout in $keep/smoke-scratch"

decide "$keep" "$smoke_status"
