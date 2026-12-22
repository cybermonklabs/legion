#!/usr/bin/env bash
# The live proof that an automatic plugin-contract refresh does not replace a worker's process
# while the background work that process reported still runs, that the refresh comes once that
# work ends, that the project controller keeps its immediate refresh, that an old plugin is
# served its re-registration, its ready and its activity reports while its refresh waits, and that
# a refresh held past `worker_background_hours` tells the held role's owner, once for the hold and
# once more for a waiting task that no telling named, once it has waited past the limit, while the
# held work goes on. Two builds of the daemon, the old side and the fixed side, run one after the
# other over one store, one state directory, one tmux server and one held API socket, as external
# `legion start` processes, with real Oh My Pi panes on each side's own plugins; the driver
# (packages/daemon/internal/daemon/stale_plugin_background_live_test.go, built with `-tags e2e`)
# stops the old daemon with `legion stop`, boots the fixed one, and drives the panes' children and
# the old plugin's own client (scripts/e2e/stale-plugin-background-host.ts) through each check.
# scripts/e2e/docs/stale-plugin-background.md names every check and what it reads.
#
# It makes two runs of the driver, each through lib/live-daemon-proof.sh with a nats-server, a
# store database, a state directory and an evidence subdirectory of its own:
#   main        TestStalePluginBackgroundLive: the Oh My Pi and tmux part (boot-hold,
#               controller-relaunch, missing-report, paced-take, paced-park, race, race-report,
#               race-child-alive, sweep-hold, w-refresh-once, r-refresh-once, initial-registration),
#               the host part (host-register, host-activity, host-fences, host-read-record,
#               host-grant-refused, host-refresh-once, host-old-generation, no-refusal) and the
#               limit case, with `worker_background_hours` at 0.3 (limit-child-alive, limit-told,
#               limit-told-once, limit-later-task, limit-marker);
#   read-fault  TestStalePluginActivityReadFaultLive: its fixed side is the checkout with
#               lib/stale-plugin-fault-activity-read.go.txt written into packages/daemon/internal/
#               daemon/ and the daemon package's one wiring of supervise.Deps.ClaimActivity
#               pointed at it, so the machine's activity read fails while the run's fault file
#               exists (fault-boot-hold, read-failed-hold, read-failed-marker, read-recovered).
# Each check prints `check <name>: pass|fail <detail>` in that order, and a run stops at its first
# failed check; checks.txt in the run's evidence subdirectory holds the same lines. After each run
# this script prints `stale plugin background <run>: first failed check: <line>` where one failed.
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later, bun (after `bun install`),
# tmux, tar, jq, awk, python3 and sha256sum, as
#   LEGION_OMP_PATH=/opt/omp/bin/omp \
#     LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/stale-plugin-background.sh [--old-commit <rev> [--old-tree <dir>]] [--part main|read-fault]
#   bash scripts/e2e/stale-plugin-background.sh --old-release legion-v<x.y.z> --fixed-release legion-v<x.y.z>
#   bash scripts/e2e/stale-plugin-background.sh --part main --control-patch <file.patch>
#   bash scripts/e2e/stale-plugin-background.sh --part main --fixed-tree <dir>
# LEGION_OMP_PATH names the Oh My Pi every pane runs, an absolute executable; LEGION_TEST_PG_DSN
# names a loopback PostgreSQL (lib/loopback-dsn.sh), on which each run makes a database of its own.
# STALE_PLUGIN_BACKGROUND_EVIDENCE_DIR (default a fresh directory under TMPDIR, kept and printed)
# keeps stale-plugin-background.log (this whole run's output), bindings.txt, each build's log and
# each run's subdirectory, which the run empties first: its transcript, proof.log, checks.txt,
# bindings.txt, both daemons' JSON logs (old-daemon.log, fixed-daemon.log), daemon-lines.jsonl
# (each hold, pass, wake and relaunch line the driver read), lifecycle.jsonl (from each child's
# flag on, every 200 ms read of the claim's row, its Oh My Pi process and the child's), rows.jsonl
# (each claim row a check read that differs from that claim's last one), markers/ (each child's pid
# file, flag and marker), the host's request log (host-requests.jsonl, no secret and no body) and
# its stderr (host.log), the Dispatch calls the panes made (dispatch-pane-requests.log), and what
# the driver keeps before it ends the panes: model-requests.jsonl and model-rules.jsonl (each model
# stand-in's requests and scripted answers), sessions/ (every Oh My Pi session file of the run) and
# panes/ (each tmux pane's screen).
#
# The sides. lib/stale-plugin-baseline.sh selects a pre-repair old side with a lower supported
# numeric contract; --old-commit <rev> instead names exactly the old side. The fixed side is HEAD.
# The script first fetches HEAD and main with no blobs (fetch_head_and_main), since selection and
# both stamps read their history. Each side's tree is a `git archive` of
# its commit in the run's own directory, where .github/scripts/release-build-legion.sh builds its
# `legion` with that commit's stamp (scripts/daemon-contract-order.sh --stamp), the build the
# release makes. A stamp is the merge order that numbers a commit's contract entries, so a build
# speaks the contract its stamp gives the entries its tree holds. The build first narrows the
# tree's target list (.github/go-release-targets.json) to this host's linux target, the one binary
# the run executes, rewriting that file in the tree. Each side's two plugins are packed with that
# tree's lib/pack-plugin.sh, the fixed side's from the checkout itself, whose plugins no control
# patch changes, and installed into the Oh My Pi profile `old` or `new` as
# lib/install-plugin-profile.sh installs one (unpack, `omp plugin install`, `omp plugin list` shows
# it enabled at the unpacked directory), under one home made by lib/omp-home.sh's make_omp_home;
# each run takes a copy of that home, which its driver removes at its end. The driver is built
# once, with HEAD's stamp, for both runs, unless STALE_PLUGIN_BACKGROUND_DRIVER names one its caller
# built so, which both runs then take.
# --old-release <tag> --fixed-release <tag> take both sides from published releases instead, each
# tag legion-v<version>: the release's legion-linux-<arch>.tar.gz, held to its SHA256SUMS, and the
# @sjawhar/pi-legion and @sjawhar/pi-envoy versions the binary's `legion version` names on its
# second line, from npm, held to the integrity npm records. They need curl and npm. The driver is
# then built with no stamp, numbering its entries by id. A published release takes no fault
# overlay, so they make the main run alone and print `read-fault: not run on a published build`.
# --control-patch <file.patch>, --fixed-tree <dir>, --old-tree <dir> and
# STALE_PLUGIN_BACKGROUND_DRIVER are scripts/e2e/stale-plugin-background-controls.sh's, and all
# but --fixed-tree also scripts/e2e/stale-plugin-background-limit-controls.sh's.
# --control-patch and --fixed-tree each need --part main. The control patch is a unified diff of
# the repository, in `git diff`'s form, of files under packages/daemon/ alone, renaming and copying
# none: the fixed side's plugins are packed from the checkout, not from the patched tree, so a
# patch that breaks that rule (lib/stale-plugin-control-patch.sh's control_patch_paths) is refused
# with exit 2, naming why. The fixed side is then built from a `git archive` of HEAD with the patch
# applied by `git apply`, and a patch that does not apply cleanly to that tree is refused with exit
# 2, naming the patch and git's words. --fixed-tree names a tree prepared as the fixed side, built
# with HEAD's stamp, which numbers HEAD's contract entries, so the tree must hold those entries; it
# is built and packed as it stands, and the build writes into it: out/, assets/, the narrowed
# .github/go-release-targets.json and, where the tree has none, node_modules. --old-tree names a
# tree of --old-commit's commit, which --old-tree needs, built and packed as the old side in the
# same way, so a caller that makes several runs builds that tree once and each run finds Go's build
# cache and node_modules there.
#
# Preflight. The two contracts differ; each side's `legion version --contracts` first line,
# `contract <n>`, names the <n> its profile's pi-legion manifest declares as
# legion.daemonApiVersion; the read-fault run's build speaks the fixed side's contract; the old
# contract is 48 or above, the contract the activity route arrived at; and the old side registers
# contract entry 20261130025255 (state-read-credential) where the fixed side does. Each binary's
# sha256, each `legion version` and each plugin's version and integrity go to bindings.txt.
#
# Exit 0: every run made passed. Exit 2: an input refused (a LEGION_OMP_PATH that is unset, not
# absolute or not executable among them), a failed preflight, a race the pacing did not give, or a
# main run whose waits on pass lines before the limit case ended past the fixed boot plus the limit
# (`check <name>: void …`), each naming the fact. Exit 1: every other failure.
# The last line is `stale plugin background e2e: PASS|FAIL … (evidence: <dir>)`.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
old_commit=''
old_release=''
fixed_release=''
control_patch=''
fixed_tree=''
old_tree=''
part=''
handed_driver=${STALE_PLUGIN_BACKGROUND_DRIVER:-}
setup_refuse() {
  echo "FAIL setup: $*" >&2
  exit 2
}
# lib/stale-plugin-control-patch.sh holds control_patch_paths, the rule a control patch is held to,
# which the argument check below reads of --control-patch. It needs nothing of this file's.
# shellcheck source-path=SCRIPTDIR source=lib/stale-plugin-control-patch.sh
. "$root/scripts/e2e/lib/stale-plugin-control-patch.sh"
# shellcheck source-path=SCRIPTDIR source=lib/stale-plugin-baseline.sh
. "$root/scripts/e2e/lib/stale-plugin-baseline.sh"
while [ $# -gt 0 ]; do
  case "$1" in
    --old-commit | --old-release | --fixed-release | --control-patch | --fixed-tree | --old-tree | --part)
      [ $# -ge 2 ] && [ -n "$2" ] || setup_refuse "$1 takes a value"
      case "$1" in
        --old-commit) old_commit=$2 ;;
        --old-release) old_release=$2 ;;
        --fixed-release) fixed_release=$2 ;;
        --control-patch) control_patch=$(realpath -e -- "$2") || setup_refuse "--control-patch $2 names no file" ;;
        --fixed-tree) fixed_tree=$(realpath -e -- "$2") || setup_refuse "--fixed-tree $2 names no directory" ;;
        --old-tree) old_tree=$(realpath -e -- "$2") || setup_refuse "--old-tree $2 names no directory" ;;
        --part) part=$2 ;;
      esac
      shift 2
      ;;
    *) setup_refuse "unknown argument '$1': this script takes --old-commit, --old-tree, --old-release, --fixed-release, --control-patch, --fixed-tree and --part" ;;
  esac
done
case "$part" in
  '' | main | read-fault) ;;
  *) setup_refuse "--part is main or read-fault, not '$part'" ;;
esac
releases=false
if [ -n "$old_release$fixed_release" ]; then
  [ -n "$old_release" ] && [ -n "$fixed_release" ] || setup_refuse "--old-release and --fixed-release go together: a published release names both sides"
  [ -z "$old_commit$old_tree$control_patch$fixed_tree$handed_driver" ] || setup_refuse "--old-release and --fixed-release take both sides from releases, and their driver carries no stamp, so --old-commit, --old-tree, --control-patch, --fixed-tree and STALE_PLUGIN_BACKGROUND_DRIVER do not go with them"
  [ "$part" != read-fault ] || setup_refuse "a published release takes no fault overlay, so --part read-fault does not go with --old-release and --fixed-release"
  for tag in "$old_release" "$fixed_release"; do
    [[ "$tag" =~ ^legion-v[0-9]+\.[0-9]+\.[0-9]+$ ]] || setup_refuse "release tag '$tag' is not legion-v<x.y.z>"
  done
  releases=true
fi
if [ -n "$control_patch$fixed_tree" ]; then
  [ -z "$control_patch" ] || [ -z "$fixed_tree" ] || setup_refuse "--control-patch and --fixed-tree each name the fixed side; give one"
  [ "$part" = main ] || setup_refuse "--control-patch and --fixed-tree are a control arm's fixed side, which the main run alone runs: add --part main"
fi
control_paths=''
if [ -n "$control_patch" ]; then
  control_paths=$(control_patch_paths "$control_patch") || setup_refuse "--control-patch $control_patch $control_paths"
fi
[ -z "$old_tree" ] || [ -n "$old_commit" ] || setup_refuse "--old-tree names the tree of the old side's commit, which --old-commit names: give both"
if [ -n "$handed_driver" ]; then
  handed_driver=$(realpath -e -- "$handed_driver") && [ -f "$handed_driver" ] && [ -x "$handed_driver" ] ||
    setup_refuse "STALE_PLUGIN_BACKGROUND_DRIVER ($STALE_PLUGIN_BACKGROUND_DRIVER) is not an executable file"
fi
runs=()
case "$part" in
  main) runs=(main) ;;
  read-fault) runs=(read-fault) ;;
  '') runs=(main read-fault) ;;
esac
[ "$releases" = false ] || runs=(main)
[ -n "${LEGION_OMP_PATH:-}" ] ||
  setup_refuse "LEGION_OMP_PATH is required: it names the Oh My Pi every pane of this proof runs (an absolute executable path). This proof launches real agents and guesses no build."
case "$LEGION_OMP_PATH" in
  /*) ;;
  *) setup_refuse "LEGION_OMP_PATH ($LEGION_OMP_PATH) is not an absolute path" ;;
esac
[ -f "$LEGION_OMP_PATH" ] && [ -x "$LEGION_OMP_PATH" ] || setup_refuse "LEGION_OMP_PATH ($LEGION_OMP_PATH) is not an executable file"

# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
# shellcheck source-path=SCRIPTDIR source=lib/omp-home.sh
. "$root/scripts/e2e/lib/omp-home.sh"

evidence_dir=${STALE_PLUGIN_BACKGROUND_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-stale-plugin-background-evidence.XXXXXXXX")}
mkdir -p "$evidence_dir"
evidence_dir=$(realpath -e -- "$evidence_dir")
setup_dir=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-stale-plugin-background.XXXXXXXX")
bindings=$evidence_dir/bindings.txt
proof_started=$SECONDS
outcomes=()

# finish is the EXIT trap: it removes the run's own directory and prints the last line through
# lib/run-verdict.sh's run_verdict, PASS only for a run that reached its end (run_end) with status
# 0, which every run it made passing gives. run_verdict ends the subshell it runs in, so this shell
# then waits until the transcript's tee has written that line (transcript_close) and exits with
# run_verdict's status, 2 kept for a refusal or a void run.
finish() {
  local status=$? verdict_status=0
  rm -rf "$setup_dir"
  (run_verdict "$status" \
    "stale plugin background e2e: PASS (${outcomes[*]}) in $((SECONDS - proof_started))s (evidence: $evidence_dir)" \
    "stale plugin background e2e: FAIL at $check (${outcomes[*]:-no run made}) after $((SECONDS - proof_started))s (evidence: $evidence_dir)") ||
    verdict_status=$?
  transcript_close
  exit "$verdict_status"
}
transcript_to "$evidence_dir/stale-plugin-background.log"
trap finish EXIT
: >"$bindings"

case "$(uname -m)" in
  x86_64 | amd64) arch=amd64 ;;
  aarch64 | arm64) arch=arm64 ;;
  *) fail "this host's machine $(uname -m) is neither amd64 nor arm64, the linux targets the release builds" ;;
esac

begin inputs
tools=(go git jj bun tmux tar jq awk python3 sha256sum)
[ "$releases" = false ] || tools+=(curl npm)
require_test_pg_dsn "${tools[@]}"
check_jj
[ -d "$root/node_modules" ] || fail "$root/node_modules is missing; run \`bun install --frozen-lockfile\` at the checkout's root first"
note "runs: ${runs[*]}; Oh My Pi $("$LEGION_OMP_PATH" --version) at $LEGION_OMP_PATH; $(jj --version); bun $(bun --version)"
pass

# release_build NAME TREE SHA STAMP builds TREE's `legion` with .github/scripts/release-build-legion.sh,
# the release's own build, its target list narrowed to this host's linux target, and sets built to
# the binary. The plugin pair the binary links is TREE's own packages' versions.
release_build() {
  local name=$1 tree=$2 sha=$3 stamp=$4 targets=$2/.github/go-release-targets.json
  jq --arg target "linux/$arch" '.legion = [$target]' "$targets" >"$targets.narrowed" && mv "$targets.narrowed" "$targets" ||
    fail "could not narrow $targets to linux/$arch"
  (
    cd "$tree" &&
      VERSION="0.0.0-stale-plugin.${sha:0:12}" \
        PI_LEGION_VERSION=$(jq -r .version packages/pi-legion/package.json) \
        PI_ENVOY_VERSION=$(jq -r .version packages/pi-envoy/package.json) \
        LEGION_CONTRACT_ORDER=$stamp GITHUB_SHA=$sha GITHUB_WORKSPACE=$tree \
        bash .github/scripts/release-build-legion.sh
  ) >"$evidence_dir/build-$name.log" 2>&1 ||
    fail "release-build-legion.sh failed for the $name side; see $evidence_dir/build-$name.log"
  built=$tree/out/legion-linux-$arch/legion
  [ -x "$built" ] || fail "release-build-legion.sh left no $built"
  note "$name: built $built with the stamp $stamp"
}

# archive_tree REV DIR takes the tree of REV into DIR with `git archive`.
archive_tree() {
  mkdir -p "$2"
  git -C "$root" archive "$1" | tar -x -C "$2" || fail "could not take the tree of $1 into $2"
}

# pack_from TREE SIDE packs TREE's two plugins with TREE's own lib/pack-plugin.sh into
# $setup_dir/pack/SIDE, and sets packed_envoy and packed_legion to the two tarballs.
pack_from() {
  local tree=$1 side=$2
  [ -d "$tree/node_modules" ] || (cd "$tree" && bun install --frozen-lockfile) >"$evidence_dir/bun-install-$side.log" 2>&1 ||
    fail "bun install in $tree failed; see $evidence_dir/bun-install-$side.log"
  packed_envoy=$(bash "$tree/scripts/e2e/lib/pack-plugin.sh" pi-envoy "$setup_dir/pack/$side-pi-envoy" 2>>"$evidence_dir/pack-$side.log") ||
    fail "pack-plugin.sh pi-envoy failed in $tree; see $evidence_dir/pack-$side.log"
  packed_legion=$(bash "$tree/scripts/e2e/lib/pack-plugin.sh" pi-legion "$setup_dir/pack/$side-pi-legion" 2>>"$evidence_dir/pack-$side.log") ||
    fail "pack-plugin.sh pi-legion failed in $tree; see $evidence_dir/pack-$side.log"
}

# fetch_release SIDE TAG downloads TAG's legion-linux-<arch>.tar.gz and SHA256SUMS, holds the
# archive to its sum, and sets built to its binary; then packs, from npm, the plugin pair that
# binary's `legion version` names on its second line, holding each tarball to the integrity npm
# records, and sets packed_envoy and packed_legion.
fetch_release() {
  local side=$1 tag=$2 dir=$setup_dir/release-$1 base archive pair legion_version envoy_version pkg version tarball want got
  base="https://github.com/cybermonklabs/legion/releases/download/$tag"
  archive=legion-linux-$arch.tar.gz
  mkdir -p "$dir/npm"
  curl -fsSL -o "$dir/$archive" "$base/$archive" || refuse "could not download $base/$archive"
  curl -fsSL -o "$dir/SHA256SUMS" "$base/SHA256SUMS" || refuse "could not download $base/SHA256SUMS"
  (cd "$dir" && grep -E "^[0-9a-f]{64}  $archive\$" SHA256SUMS | sha256sum -c -) >/dev/null ||
    refuse "$tag's $archive does not match its SHA256SUMS"
  echo "$side release $tag: $archive sha256 $(sha256sum "$dir/$archive" | awk '{print $1}')" >>"$bindings"
  tar -xzf "$dir/$archive" -C "$dir" || fail "could not unpack $dir/$archive"
  built=$dir/legion-linux-$arch/legion
  [ -x "$built" ] || refuse "$tag's $archive holds no legion-linux-$arch/legion"
  pair=$("$built" version | sed -n 2p)
  [[ "$pair" =~ ^plugins\ @sjawhar/pi-legion\ ([^ ]+)\ @sjawhar/pi-envoy\ ([^ ]+)$ ]] ||
    refuse "$tag's legion version names no plugin pair on its second line: '$pair'"
  legion_version=${BASH_REMATCH[1]} envoy_version=${BASH_REMATCH[2]}
  for pkg in pi-envoy pi-legion; do
    version=$legion_version
    [ "$pkg" = pi-legion ] || version=$envoy_version
    tarball=$(cd "$dir/npm" && npm pack --silent "@sjawhar/$pkg@$version") || refuse "npm pack @sjawhar/$pkg@$version failed"
    want=$(npm view "@sjawhar/$pkg@$version" dist.integrity) || refuse "npm view @sjawhar/$pkg@$version dist.integrity failed"
    got=$(integrity_of "$dir/npm/$tarball")
    [ "$got" = "$want" ] || refuse "@sjawhar/$pkg@$version's tarball has integrity $got, and npm records $want"
    if [ "$pkg" = pi-envoy ]; then packed_envoy=$dir/npm/$tarball; else packed_legion=$dir/npm/$tarball; fi
  done
}

# integrity_of FILE prints FILE's integrity in npm's form: sha512-<base64 of the digest>.
integrity_of() {
  python3 - "$1" <<'PY'
import base64, hashlib, sys
with open(sys.argv[1], "rb") as packed:
    print("sha512-" + base64.b64encode(hashlib.sha512(packed.read()).digest()).decode())
PY
}

fault_legion=''
if [ "$releases" = false ]; then
  begin history
  # The stamp reads the history of HEAD and of main, which a shallow clone (CI's checkout) lacks:
  # both are fetched with no blobs, as owner-steps-client.sh fetches them.
  fetch_head_and_main || fail "fetching the history of HEAD and of main with no blobs failed; the stamps and the old side read both"
  if [ -n "$old_commit" ]; then
    stale_plugin_baseline "$root" "$old_commit" || refuse "the explicit old side was refused, or a contract stamp could not be read; see the baseline diagnostic above"
  else
    stale_plugin_baseline "$root" || refuse "no suitable default old side or contract stamps; see the baseline diagnostic above"
  fi
  note "old side $old_sha, fixed side HEAD $head_sha"
  echo "old side: commit $old_sha, stamp $old_stamp${old_tree:+, its tree prepared in $old_tree}" >>"$bindings"
  pass

  begin old-side
  old_root=$old_tree
  if [ -z "$old_root" ]; then
    old_root=$setup_dir/old
    archive_tree "$old_sha" "$old_root"
  fi
  release_build old "$old_root" "$old_sha" "$old_stamp"
  old_legion=$built
  pack_from "$old_root" old
  old_envoy=$packed_envoy old_plugin=$packed_legion
  pass

  begin fixed-side
  if [ -n "$fixed_tree" ]; then
    fixed_root=$fixed_tree
    echo "fixed side: the prepared tree $fixed_tree, built with HEAD's stamp $stamp" >>"$bindings"
    pack_from "$fixed_tree" fixed
  else
    fixed_root=$setup_dir/fixed
    archive_tree "$head_sha" "$fixed_root"
    if [ -n "$control_patch" ]; then
      # The patch is applied to the archive's files, never to a repository: the ceiling keeps git
      # from finding one above the tree, where `git apply` would skip every path outside the
      # directory it runs in and still succeed.
      ceiling=$(cd "$fixed_root/.." && pwd -P)
      applied=$(GIT_CEILING_DIRECTORIES=$ceiling git -C "$fixed_root" apply --check "$control_patch" 2>&1) ||
        refuse "the control patch $control_patch does not apply cleanly to the tree of HEAD $head_sha: $applied"
      GIT_CEILING_DIRECTORIES=$ceiling git -C "$fixed_root" apply "$control_patch" ||
        fail "git apply of $control_patch failed in $fixed_root after its check passed"
      note "applied $control_patch to $(paste -sd ' ' <<<"$control_paths")"
      echo "fixed side: HEAD $head_sha with the control patch $control_patch (sha256 $(sha256sum "$control_patch" | awk '{print $1}')), stamp $stamp" >>"$bindings"
    else
      echo "fixed side: HEAD $head_sha, stamp $stamp" >>"$bindings"
    fi
    pack_from "$root" fixed
  fi
  release_build fixed "$fixed_root" "$head_sha" "$stamp"
  fixed_legion=$built
  fixed_envoy=$packed_envoy fixed_plugin=$packed_legion
  pass

  if [[ " ${runs[*]} " == *" read-fault "* ]]; then
    begin read-fault-side
    fault_root=$setup_dir/fault
    archive_tree "$head_sha" "$fault_root"
    package_dir=$fault_root/packages/daemon/internal/daemon
    wired='^[[:space:]]*ClaimActivity:[[:space:]]+st\.ClaimActivity,$'
    mapfile -t sources < <(find "$package_dir" -maxdepth 1 -name '*.go' ! -name '*_test.go' | sort)
    wirings=$(cat "${sources[@]}" | grep -cE "$wired" || true)
    [ "$wirings" = 1 ] ||
      fail "the daemon package's non-test files hold $wirings wirings 'ClaimActivity: st.ClaimActivity,'; the fault overlay rewrites exactly one"
    wiring=$(grep -lE "$wired" "${sources[@]}")
    sed -E -i 's/^([[:space:]]*ClaimActivity:[[:space:]]+)st\.ClaimActivity,$/\1faultActivityRead(st.ClaimActivity),/' "$wiring"
    cp "$root/scripts/e2e/lib/stale-plugin-fault-activity-read.go.txt" \
      "$package_dir/stale_plugin_fault_activity_read.go"
    echo "read-fault side: HEAD $head_sha with lib/stale-plugin-fault-activity-read.go.txt (sha256 $(sha256sum "$root/scripts/e2e/lib/stale-plugin-fault-activity-read.go.txt" | awk '{print $1}')) and the wiring in ${wiring#"$fault_root"/} pointed at it" >>"$bindings"
    release_build read-fault "$fault_root" "$head_sha" "$stamp"
    fault_legion=$built
    pass
  fi
else
  begin releases
  stamp=''
  fetch_release old "$old_release"
  old_legion=$built old_envoy=$packed_envoy old_plugin=$packed_legion
  fetch_release fixed "$fixed_release"
  fixed_legion=$built fixed_envoy=$packed_envoy fixed_plugin=$packed_legion
  pass
fi

begin old-migrations
# The driver migrates its store with the old side's own store migrations, taken from the old side's
# commit (lib/stale-plugin-baseline.sh's stale_plugin_migrations), and the few the driver's seed
# needs that only create functions of legion_ names no other HEAD migration creates, which the old
# daemon never calls, or add a column with a constant default and no constraint but not null that it
# never names (seedMigrations), so the old daemon reads and writes the store as it does the schema
# its own release made; the fixed side's boot applies the migrations its build embeds that the store
# lacks, as an upgrade does. A release's commit is the one its `legion version` names; a run on
# releases fetched no history, so that commit's trees come first.
old_rev=${old_sha:-}
if [ "$releases" = true ]; then
  old_version=$("$old_legion" version) || fail "$old_release's legion version failed"
  read -r _ _ old_commit_word old_rev _ <<<"${old_version%%$'\n'*}"
  [ "$old_commit_word" = commit ] && [[ "$old_rev" =~ ^[0-9a-f]{40}$ ]] ||
    refuse "$old_release's legion version names no commit on its first line ('${old_version%%$'\n'*}'), so its store migrations cannot be read"
  git -C "$root" cat-file -e "$old_rev^{tree}" 2>/dev/null ||
    git -C "$root" fetch --quiet --no-tags --filter=blob:none origin "$old_rev" ||
    fail "fetching $old_release's commit $old_rev with no blobs failed"
fi
old_migrations=$setup_dir/old-migrations
stale_plugin_migrations "$root" "$old_rev" "$old_migrations" ||
  fail "the old side's store migrations could not be taken; see the baseline diagnostic above"
old_migration_files=("$old_migrations"/*.up.sql)
echo "old side store migrations: ${#old_migration_files[@]} from $old_rev, the newest ${old_migration_files[-1]##*/}" >>"$bindings"
note "the old side's ${#old_migration_files[@]} store migrations, the newest ${old_migration_files[-1]##*/}"
pass

begin profiles
# install_tarball PROFILE TARBALL DEST installs one packed plugin into PROFILE under the run's
# home with lib/install-plugin-profile.sh's three steps: unpacked into DEST, `omp plugin install
# DEST`, and `omp plugin list` showing it enabled, at a path that resolves to DEST. The helper itself
# packs this checkout's package, and these tarballs come from the old side's tree or from npm, so
# its steps are taken here. Its version and integrity go to bindings.txt.
install_tarball() {
  local profile=$1 tarball=$2 dest=$3 manifest name version listing installed
  manifest=$(tar -xzOf "$tarball" package/package.json) || fail "$tarball holds no package/package.json"
  name=$(jq -r .name <<<"$manifest") version=$(jq -r .version <<<"$manifest")
  mkdir -p "$dest"
  tar -xzf "$tarball" -C "$dest" --strip-components=1 || fail "could not unpack $tarball"
  (cd "$dest" && HOME=$home OMP_PROFILE=$profile exec "$LEGION_OMP_PATH" plugin install "$dest") >>"$evidence_dir/profiles.log" 2>&1 ||
    fail "omp plugin install $dest into the profile $profile failed; see $evidence_dir/profiles.log"
  listing=$(cd "$dest" && HOME=$home OMP_PROFILE=$profile exec "$LEGION_OMP_PATH" plugin list --json) || fail "omp plugin list of the profile $profile failed"
  jq -e --arg name "$name" --arg version "$version" '[.npm[]? | select(.name == $name and .version == $version and .enabled == true)] | length == 1' \
    <<<"$listing" >/dev/null || fail "the profile $profile does not show $name@$version enabled: $listing"
  installed=$(jq -r --arg name "$name" '[.npm[]? | select(.name == $name)][0].path' <<<"$listing")
  [ "$(realpath -m -- "$installed")" = "$(realpath -m -- "$dest")" ] ||
    fail "the profile $profile resolves $name to $installed, not the unpacked $dest"
  echo "profile $profile: $name@$version integrity $(integrity_of "$tarball")" >>"$bindings"
  note "$name@$version enabled in the profile $profile"
}
home=$setup_dir/omp-home
mkdir -p "$home"
make_omp_home "$home" || fail "make_omp_home $home failed"
plugins=$setup_dir/plugins
install_tarball old "$old_envoy" "$plugins/old/pi-envoy"
install_tarball old "$old_plugin" "$plugins/old/pi-legion"
install_tarball new "$fixed_envoy" "$plugins/new/pi-envoy"
install_tarball new "$fixed_plugin" "$plugins/new/pi-legion"
pass

begin preflight
# contract_of LEGION prints the <n> of the first line `contract <n>` of `LEGION version --contracts`.
contract_of() { exec "$1" version --contracts | awk 'NR == 1 && $1 == "contract" && $2 ~ /^[0-9]+$/ {print $2}'; }
# entry_number LEGION ID prints the number LEGION's own order gives the contract entry ID, from its
# `legion version --contracts` line `<id> <number> <slug>`, or nothing where LEGION registers no
# such entry. A build lists each entry it registers above api.LastNumberedContract, which never
# moves, whatever order numbers it.
entry_number() { exec "$1" version --contracts | awk -v id="$2" '$1 == id && $2 ~ /^[0-9]+$/ {print $2}'; }
old_contract=$(contract_of "$old_legion")
fixed_contract=$(contract_of "$fixed_legion")
old_declared=$(jq -r '.legion.daemonApiVersion' "$plugins/old/pi-legion/package.json")
new_declared=$(jq -r '.legion.daemonApiVersion' "$plugins/new/pi-legion/package.json")
[ -n "$old_contract" ] || refuse "the old legion's \`legion version --contracts\` opens with no line \`contract <n>\`"
[ -n "$fixed_contract" ] || refuse "the fixed legion's \`legion version --contracts\` opens with no line \`contract <n>\`"
[ "$old_contract" = "$old_declared" ] || refuse "the old legion speaks contract $old_contract, and the profile old's pi-legion declares $old_declared"
[ "$fixed_contract" = "$new_declared" ] || refuse "the fixed legion speaks contract $fixed_contract, and the profile new's pi-legion declares $new_declared"
[ "$old_contract" != "$fixed_contract" ] || refuse "both sides speak contract $old_contract, so no claim of the old side is stale"
[ "$old_contract" -ge 48 ] || refuse "the old side speaks contract $old_contract, below 48, the contract the activity route arrived at"
# From the contract entry state-read-credential on, an issue's record answers only a credential of
# the daemon, which a plugin from before that entry does not send, so an old side without it would
# fail host-read-record with a 403 that says nothing of the repair. The entry's number is its place
# in the order that numbers it, and a branch whose main base predates it can speak a higher
# contract without it, so the old build's own entry list decides, not a contract floor.
state_read_credential=20261130025255
credential_number=$(entry_number "$fixed_legion" "$state_read_credential")
[ -z "$credential_number" ] || [ -n "$(entry_number "$old_legion" "$state_read_credential")" ] ||
  refuse "the old side speaks contract $old_contract and does not register the daemon API contract entry $state_read_credential state-read-credential (contract $credential_number on the fixed side): from that entry on, an issue's record answers only a credential of the daemon, and the old plugin sends none, so host-read-record would fail with 403"
for side in old fixed read-fault; do
  case "$side" in
    old) binary=$old_legion ;;
    fixed) binary=$fixed_legion ;;
    read-fault) binary=${fault_legion:-} ;;
  esac
  [ -n "$binary" ] || continue
  {
    echo "$side legion $binary sha256 $(sha256sum "$binary" | awk '{print $1}')"
    exec "$binary" version | sed "s/^/$side version: /"
    echo "$side contracts: $(exec "$binary" version --contracts | sed -n 1p)"
  } >>"$bindings"
done
if [ -n "${fault_legion:-}" ]; then
  fault_contract=$(contract_of "$fault_legion")
  [ "$fault_contract" = "$fixed_contract" ] || refuse "the read-fault build speaks contract $fault_contract, and the fixed side $fixed_contract"
fi
note "old contract $old_contract, fixed contract $fixed_contract; bindings in $bindings"
pass

begin driver-build
if [ -n "$handed_driver" ]; then
  driver_bin=$handed_driver
  note "the caller built the driver $driver_bin with -tags e2e and HEAD's stamp (STALE_PLUGIN_BACKGROUND_DRIVER); this step builds nothing"
else
  driver_bin=$setup_dir/stale-plugin-background.test
  build_daemon_driver "$driver_bin" "$stamp" || fail "the driver did not build"
  note "built the driver from $root/packages/daemon with -tags e2e${stamp:+ and the stamp $stamp}"
fi
pass

# run_proof RUN TEST LEGION TIMEOUT makes one run of the driver through lib/live-daemon-proof.sh,
# in a subshell of its own (live_daemon_proof ends the shell it runs in), with the run's own copy
# of the home and its own evidence subdirectory, emptied first so no file of an earlier run (a
# marker above all) answers for this one, and records its outcome: pass, fail at its first failed
# check, or void.
run_proof() {
  local run=$1 test=$2 legion=$3 timeout=$4 dir=$evidence_dir/$1 status first
  rm -rf "$dir"
  mkdir -p "$dir"
  cp "$bindings" "$dir/bindings.txt"
  rm -rf "$setup_dir/omp-home-$run"
  cp -a "$home" "$setup_dir/omp-home-$run" || fail "could not copy the Oh My Pi home for the $run run"
  set +e
  (
    set -e
    export STALE_PLUGIN_OLD_LEGION=$old_legion STALE_PLUGIN_FIXED_LEGION=$legion \
      STALE_PLUGIN_OLD_CONTRACT=$old_contract STALE_PLUGIN_FIXED_CONTRACT=$fixed_contract \
      STALE_PLUGIN_OMP_HOME=$setup_dir/omp-home-$run STALE_PLUGIN_HOST_BUNDLES=$plugins/old \
      STALE_PLUGIN_BACKGROUND_EVIDENCE_DIR=$dir STALE_PLUGIN_OLD_MIGRATIONS=$old_migrations
    live_daemon_proof "stale plugin background $run" "stale-plugin-background-$run" "$test" "$dir" "$timeout" "$driver_bin"
  )
  status=$?
  set -e
  first=$(grep -m1 -E '^check [^:]+: (fail|void) ' "$dir/checks.txt" 2>/dev/null || true)
  if [ "$status" -eq 0 ]; then
    outcomes+=("$run pass")
  elif [[ "$first" == *": void "* ]]; then
    outcomes+=("$run void")
    echo "stale plugin background $run: void: $first"
  else
    outcomes+=("$run fail")
    echo "stale plugin background $run: first failed check: ${first:-none; the run failed before its first check, see $dir/transcript.log}"
  fi
}

for run in "${runs[@]}"; do
  case "$run" in
    main) run_proof main TestStalePluginBackgroundLive "$fixed_legion" 80m ;;
    read-fault) run_proof read-fault TestStalePluginActivityReadFaultLive "$fault_legion" 25m ;;
  esac
done
[ "$releases" = false ] || echo "read-fault: not run on a published build"

check=verdict
case " ${outcomes[*]} " in
  *" fail "*) exit 1 ;;
  *" void "*) exit 2 ;;
esac
run_end
