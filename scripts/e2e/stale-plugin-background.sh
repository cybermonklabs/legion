#!/usr/bin/env bash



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

archive_tree() {
  mkdir -p "$2"
  git -C "$root" archive "$1" | tar -x -C "$2" || fail "could not take the tree of $1 into $2"
}

pack_from() {
  local tree=$1 side=$2
  [ -d "$tree/node_modules" ] || (cd "$tree" && bun install --frozen-lockfile) >"$evidence_dir/bun-install-$side.log" 2>&1 ||
    fail "bun install in $tree failed; see $evidence_dir/bun-install-$side.log"
  packed_envoy=$(bash "$tree/scripts/e2e/lib/pack-plugin.sh" pi-envoy "$setup_dir/pack/$side-pi-envoy" 2>>"$evidence_dir/pack-$side.log") ||
    fail "pack-plugin.sh pi-envoy failed in $tree; see $evidence_dir/pack-$side.log"
  packed_legion=$(bash "$tree/scripts/e2e/lib/pack-plugin.sh" pi-legion "$setup_dir/pack/$side-pi-legion" 2>>"$evidence_dir/pack-$side.log") ||
    fail "pack-plugin.sh pi-legion failed in $tree; see $evidence_dir/pack-$side.log"
}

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
old_reader_root=${old_root:-}
if [ -z "$old_reader_root" ]; then
  old_reader_root=$setup_dir/old-reader-source
  archive_tree "$old_rev" "$old_reader_root"
fi
[ -d "$old_reader_root/node_modules" ] ||
  (cd "$old_reader_root" && bun install --frozen-lockfile) >"$evidence_dir/reader-install.log" 2>&1 ||
  fail "installing the exact old reader's dependencies failed; see $evidence_dir/reader-install.log"
old_reader=$setup_dir/old-daemon-client.mjs
(
  cd "$old_reader_root" &&
    bun build packages/pi-shared/src/daemon-client.ts --target bun --format esm --outfile "$old_reader" --metafile="$evidence_dir/old-reader-metafile.json"
) >"$evidence_dir/reader-build.log" 2>&1 ||
  fail "building the old commit $old_rev's unchanged normal daemon reader failed; see $evidence_dir/reader-build.log"
cp "$old_reader" "$evidence_dir/old-daemon-client.mjs"
echo "old normal reader: commit $old_rev entry packages/pi-shared/src/daemon-client.ts sha256 $(sha256sum "$old_reader_root/packages/pi-shared/src/daemon-client.ts" | awk '{print $1}'); built module sha256 $(sha256sum "$old_reader" | awk '{print $1}')" >>"$bindings"
echo "old normal reader compiler: bun $(bun --version); plugin contract bound by preflight below" >>"$bindings"
(
  cd "$old_reader_root" &&
    jq -r '.inputs | keys[]' "$evidence_dir/old-reader-metafile.json" |
    while IFS= read -r input; do
      [ -f "$input" ] || { echo "unreadable reader dependency $input" >&2; exit 1; }
      sha256sum "$input"
    done
) >"$evidence_dir/old-reader-inputs.sha256" ||
  fail "hashing the old normal reader's exact dependency inputs failed"
sha256sum "$evidence_dir/old-reader-inputs.sha256" >>"$bindings"
pass

begin profiles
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
contract_of() { exec "$1" version --contracts | awk 'NR == 1 && $1 == "contract" && $2 ~ /^[0-9]+$/ {print $2}'; }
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
echo "driver $driver_bin sha256 $(sha256sum "$driver_bin" | awk '{print $1}')" >>"$bindings"
pass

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
      STALE_PLUGIN_OMP_HOME=$setup_dir/omp-home-$run STALE_PLUGIN_HOST_BUNDLES=$plugins/old STALE_PLUGIN_OLD_READER=$old_reader \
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
