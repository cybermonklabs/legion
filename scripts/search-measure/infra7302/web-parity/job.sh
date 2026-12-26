#!/usr/bin/env bash
set -euo pipefail
export LC_ALL=C PYTHONDONTWRITEBYTECODE=1

input=${1:?usage: job.sh INPUT SOURCE PURPOSE}
source_root=${2:?usage: job.sh INPUT SOURCE PURPOSE}
purpose=${3:?usage: job.sh INPUT SOURCE PURPOSE}
out=/work/out
work=/work/tmp/web-parity/setup
mkdir -p "$out/setup" "$work/bin" "$work/home" "$work/runner-temp"
first_rc=0
step_name=bootstrap

finish() {
    local raw=$? collect_rc=0
    trap - EXIT
    set +e
    if ((first_rc == 0 && raw != 0)); then first_rc=$raw; fi
    if [[ -f "$work/home/.bazelrc" ]]; then
        cp "$work/home/.bazelrc" "$out/setup/home.bazelrc"
        collect_rc=$?
        if ((first_rc == 0 && collect_rc != 0)); then first_rc=$collect_rc; fi
    fi
    printf '%s\n' "$first_rc" > "$out/command.exit"
    printf 'web-parity: last step %s; original command exit %s\n' "$step_name" "$first_rc"
    exit "$first_rc"
}
trap finish EXIT

step() {
    local name=$1 rc
    shift
    step_name=$name
    printf 'web-parity: %s\n' "$name"
    printf '%q ' "$@" >> "$out/setup/commands.shell"
    printf '\n' >> "$out/setup/commands.shell"
    if "$@" > "$out/setup/$name.stdout" 2> "$out/setup/$name.stderr"; then rc=0; else rc=$?; fi
    printf '%s\t%s\n' "$name" "$rc" >> "$out/setup/raw-exits.tsv"
    if ((first_rc == 0 && rc != 0)) && [[ $name != user-namespaces ]]; then first_rc=$rc; fi
    return "$rc"
}

seal_value() {
    python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))[sys.argv[2]])' "$input/seal.json" "$1"
}

apply_env() {
    local line
    while IFS= read -r line; do
        [[ $line =~ ^[A-Za-z_][A-Za-z0-9_]*= ]] || return 1
        export "$line"
    done < "$1"
}

step resource-profile python3 "$input/proof.py" resources --seal "$input/seal.json" --out "$out/setup/resources.json"
sealed_purpose=$(seal_value purpose)
[[ $purpose == "$sealed_purpose" ]]
case $purpose in
    parity) proof_command=run ;;
    capture) proof_command=capture ;;
    *) printf 'Unknown sealed purpose: %s\n' "$purpose" >&2; exit 1 ;;
esac

cd "$source_root"
export GITHUB_WORKSPACE=$source_root
export HOME=$work/home RUNNER_TEMP=$work/runner-temp
export GITHUB_ENV=$work/env GITHUB_PATH=$work/path GITHUB_OUTPUT=$work/output
export GITHUB_STEP_SUMMARY=$work/summary
: > "$GITHUB_ENV"
: > "$GITHUB_PATH"
: > "$GITHUB_OUTPUT"
: > "$GITHUB_STEP_SUMMARY"
unset ACTIONS_ID_TOKEN_REQUEST_TOKEN ACTIONS_ID_TOKEN_REQUEST_URL
unset CI_TOOLS_MANIFEST CI_TOOLS_GITHUB_BASE CI_TOOLS_GHCR_BASE CI_TOOLS_NPM_BASE CI_TOOLS_URL_BASE
unset CI_TOOLS_AR_GHCR CI_TOOLS_AR_NPM CI_TOOLS_AR_TOKEN_URL
unset BAZEL_OPTS BAZEL_STARTUP_OPTIONS BAZELRC USE_BAZEL_VERSION DISPATCH_TEST_HOOKS
export CI=true GITHUB_ACTIONS=true
export TESTED_SHA
TESTED_SHA=$(seal_value candidate)
base=$(seal_value base)
export LEGION_BASE_SHA=$base
export LEGION_BASE_KIND
LEGION_BASE_KIND=$(seal_value base_kind)
export REGISTRY_MODE
REGISTRY_MODE=$(seal_value registry_mode)
export REGISTRY_BASE_SHA=$base REGISTRY_HEAD_SHA=$TESTED_SHA
export PATH=$work/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

install_bazel() {
    local version pinned digest cached
    [[ $(uname -m) == x86_64 ]] || return 1
    source .github/scripts/ci-tools.sh || return $?
    version=$(ci_tools_field bazel version) || return $?
    pinned=$(tr -d '[:space:]' < .bazelversion) || return $?
    [[ $version == "$pinned" ]] || return 1
    digest=$(ci_tools_digest bazel) || return $?
    [[ $digest =~ ^[0-9a-f]{64}$ ]] || return 1
    export BAZELISK_HOME=$work/bazelisk BAZELISK_VERIFY_SHA256=$digest
    cached=$BAZELISK_HOME/downloads/sha256/$digest/bin/bazel
    mkdir -p "${cached%/*}" "$BAZELISK_HOME/downloads/metadata/bazelbuild" || return $?
    ci_tools_fetch bazelisk "$work/bin/bazel" || return $?
    ci_tools_fetch bazel "$cached" || return $?
    chmod 0755 "$work/bin/bazel" "$cached" || return $?
    printf '%s' "$digest" > "$BAZELISK_HOME/downloads/metadata/bazelbuild/bazel-$version-linux-x86_64" || return $?
    printf 'bazelisk_sha256=%s\nbazel_sha256=%s\n' "$(ci_tools_digest bazelisk)" "$digest" > "$out/setup/tool-pins.txt" || return $?
    bazel --version
}
step bazel-install install_bazel
step home-rc bash .github/actions/setup-bazel/home-rc.sh
step host-go bash .github/actions/setup-bazel/host-go.sh
apply_env "$GITHUB_ENV"
while IFS= read -r directory; do
    [[ -z $directory ]] || PATH=$directory:$PATH
done < "$GITHUB_PATH"
export PATH
export GOCACHE GOMODCACHE GOROOT
GOCACHE=$(go env GOCACHE)
GOMODCACHE=$(go env GOMODCACHE)
GOROOT=$(go env GOROOT)
expected_userns=$(seal_value expected_userns_exit)
if step user-namespaces unshare --user --map-root-user true; then userns_rc=0; else userns_rc=$?; fi
if [[ $userns_rc != "$expected_userns" ]]; then
    first_rc=$userns_rc
    ((first_rc != 0)) || first_rc=1
    printf 'Expected user namespace exit %s; observed %s; refusing environment drift.\n' "$expected_userns" "$userns_rc" >&2
    exit "$first_rc"
fi
if ((userns_rc == 0)); then
    step sandbox-rc bash .github/actions/setup-bazel/sandbox-rc.sh
    cat "$out/setup/sandbox-rc.stdout" >> "$HOME/.bazelrc"
    for cache in "$GOCACHE" "$GOMODCACHE"; do
        mkdir -p "$cache"
        printf 'build --sandbox_writable_path=%s\n' "$cache" >> "$HOME/.bazelrc"
    done
else
    printf '%s\n' 'Sealed environment: user namespaces unavailable; Bazel default spawn strategy, not CI sandbox parity.' > "$out/setup/sandbox-policy.txt"
fi
step base-stage python3 bazel/stage-change-base.py "$base" "$RUNNER_TEMP/change-base"
export LEGION_BASE_SNAPSHOTS=$RUNNER_TEMP/change-base

source .github/scripts/ci-tools.sh
bun_digest=$(ci_tools_digest bun-linux-x64)
[[ $bun_digest =~ ^[0-9a-f]{64}$ ]]
printf 'bun_sha256=%s\n' "$bun_digest" >> "$out/setup/tool-pins.txt"
printf '%s\n' 'No action cache or remote executor is configured by this proof.' > "$out/setup/cache-policy.txt"
printf 'CI=%s\nGITHUB_ACTIONS=%s\nLEGION_BASE_SHA=%s\nLEGION_BASE_KIND=%s\nREGISTRY_MODE=%s\nREGISTRY_BASE_SHA=%s\nREGISTRY_HEAD_SHA=%s\nLEGION_BASE_SNAPSHOTS=%s\nGOCACHE=%s\nGOMODCACHE=%s\nGOROOT=%s\nPATH=%s\n' \
    "$CI" "$GITHUB_ACTIONS" "$LEGION_BASE_SHA" "$LEGION_BASE_KIND" "$REGISTRY_MODE" \
    "$REGISTRY_BASE_SHA" "$REGISTRY_HEAD_SHA" "$LEGION_BASE_SNAPSHOTS" "$GOCACHE" "$GOMODCACHE" "$GOROOT" "$PATH" > "$out/setup/environment.txt"
step proof python3 "$input/proof.py" "$proof_command" --seal "$input/seal.json" --source "$source_root" --out "$out" --bun-digest "$bun_digest"
