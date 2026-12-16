#!/usr/bin/env bash
# Tests for apt-lock-check.sh over scripts/testdata/apt-lock-check/good: the fixture passes, and
# each case changes one input in a scratch copy and expects the failure line that names it. A stale
# lock must fail by name, never install the old set.
#
# Run from anywhere: bash scripts/apt-lock-check.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/../.github/scripts/test-lib.sh"
checker=$script_dir/apt-lock-check.sh
good=$script_dir/testdata/apt-lock-check/good

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
b1=ghcr.io/cybermonklabs/legion/ci@sha256:1111111111111111111111111111111111111111111111111111111111111111
b2=ghcr.io/cybermonklabs/legion/ci@sha256:2222222222222222222222222222222222222222222222222222222222222222
b3=ghcr.io/cybermonklabs/legion/ci@sha256:3333333333333333333333333333333333333333333333333333333333333333
key=0144068502a1eddd2a0280ede10ef607d1ec592ce819940991203941564e8e76
moved_key=9999999999999999999999999999999999999999999999999999999999999999

# fresh <name>: a scratch copy of the fixture at $work/<name>, in $tree.
fresh() {
  tree=$work/$1
  cp -R "$good" "$tree"
}

# run <tree>: runs the checker on a tree's Dockerfile and apt directory. Sets status, out (stdout)
# and err (stderr).
run() {
  status=0
  out=$(sh "$checker" "$1/Dockerfile" "$1/apt" 2>"$work/stderr") || status=$?
  err=$(<"$work/stderr")
}

has_line() { grep -qxF -- "$2" <<<"$1" && echo true || echo false; }

echo 'case: good'
fresh good
run "$tree"
check 'exits 0' "$(is "$status" 0)"
check 'prints the summary' "$(is "$out" 'apt locks: 3 locks, each held to its request and its stage'"'"'s FROM')"
check 'prints no failure' "$(is "$err" '')"

echo 'case: request_changed_lock_not'
fresh request_changed_lock_not
sed -i 's/^packages: jq$/packages: jq less/' "$tree/apt/plugin-deps.request"
run "$tree"
check 'exits 1' "$(is "$status" 1)"
check 'names the lock, the field, the request and the relock command' \
  "$(has_line "$err" "$tree/apt/plugin-deps.amd64.lock: packages differs from plugin-deps.request: run packages/daemon/docker/relock.sh apt plugin-deps")"
check 'names no other lock' "$(is "$(wc -l <<<"$err")" 1)"

echo 'case: request_field_added_lock_not'
fresh request_field_added_lock_not
printf '%s\n' 'after: runtime-bootstrap' >>"$tree/apt/plugin-deps.request"
run "$tree"
check 'exits 1' "$(is "$status" 1)"
check 'names a field the lock lacks' "$(contains "$err" 'plugin-deps.amd64.lock: after differs from plugin-deps.request')"

echo 'case: base_moved'
fresh base_moved
sed -i "s|^FROM $b2 AS runtime-base\$|FROM $b3 AS runtime-base|" "$tree/Dockerfile"
run "$tree"
check 'exits 1' "$(is "$status" 1)"
check 'names the lock, its base and the stage'"'"'s new FROM' \
  "$(has_line "$err" "$tree/apt/runtime.amd64.lock: base $b2 is not the FROM of stage runtime-base, $b3: run packages/daemon/docker/relock.sh apt runtime")"
check 'names the bootstrap lock the same stage installs' "$(contains "$err" "runtime-bootstrap.amd64.lock: base $b2 is not the FROM of stage runtime-base")"

echo 'case: base_moved_through_a_stage'
fresh base_moved_through_a_stage
sed -i "s|^FROM $b1 AS bun\$|FROM $b3 AS bun|" "$tree/Dockerfile"
run "$tree"
check 'exits 1' "$(is "$status" 1)"
check 'follows FROM bun AS plugin-deps to the moved base' "$(contains "$err" "plugin-deps.amd64.lock: base $b1 is not the FROM of stage plugin-deps, $b3")"

echo 'case: pgdg_key_moved'
fresh pgdg_key_moved
sed -i "s|^ARG PGDG_KEY_SHA256=$key\$|ARG PGDG_KEY_SHA256=$moved_key|" "$tree/Dockerfile"
run "$tree"
check 'exits 1' "$(is "$status" 1)"
check 'names the PGDG lock, its pin and the ARG' \
  "$(has_line "$err" "$tree/apt/runtime.amd64.lock: pgdg_key_sha256 $key is not $tree/Dockerfile's ARG PGDG_KEY_SHA256 $moved_key: run packages/daemon/docker/relock.sh apt runtime")"

echo 'case: lock_no_run_installs'
fresh lock_no_run_installs
sed -i '/from=debs-plugin-deps,target=\/tmp\/debs \\$/d' "$tree/Dockerfile"
run "$tree"
check 'exits 1' "$(is "$status" 1)"
check 'names the lock no stage installs' "$(contains "$err" 'plugin-deps.amd64.lock: no RUN binds debs-plugin-deps, so no stage installs it')"

echo 'case: request_without_lock'
fresh request_without_lock
cp "$tree/apt/plugin-deps.request" "$tree/apt/extra.request"
run "$tree"
check 'exits 1' "$(is "$status" 1)"
check 'names the request with no lock' "$(contains "$err" 'extra.request: there is no extra.amd64.lock beside it')"

echo 'case: version_1_lock'
fresh version_1_lock
sed -i '1s/.*/# apt-lock-v1/' "$tree/apt/runtime-bootstrap.amd64.lock"
run "$tree"
check 'exits 1' "$(is "$status" 1)"
check 'names the lock'"'"'s version' "$(contains "$err" 'runtime-bootstrap.amd64.lock: the first line is not # apt-lock-v2')"

echo 'case: heredoc_body_is_no_instruction (control: the same body read as instructions fails)'
fresh heredoc_read
sed -i "s/python3 - <<'PY'/python3 -/; /^PY\$/d" "$tree/Dockerfile"
run "$tree"
check 'exits 1 once the body is read as instructions' "$(is "$status" 1)"
check 'the body'"'"'s RUN then binds plugin-deps'"'"'s lock in another stage' "$(contains "$err" "plugin-deps.amd64.lock: base $b1 is not the FROM of stage runtime-base, $b2")"

echo 'case: no_lock'
mkdir -p "$work/no_lock/apt"
cp "$good/Dockerfile" "$work/no_lock/Dockerfile"
run "$work/no_lock"
check 'exits 1' "$(is "$status" 1)"
check 'says it read no lock' "$(contains "$err" 'read no lock')"

echo 'case: usage'
status=0
sh "$checker" "$good/Dockerfile" >/dev/null 2>"$work/stderr" || status=$?
check 'one argument exits 2' "$(is "$status" 2)"
check 'prints the usage' "$(contains "$(<"$work/stderr")" 'usage: apt-lock-check.sh <Dockerfile> <apt directory>')"

summary 'apt-lock-check.sh: each apt lock held to its request, its stage'"'"'s FROM and the PGDG pin'
