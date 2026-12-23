#!/usr/bin/env bash
# daemon-contract-order.test.sh - Drives scripts/daemon-contract-order.sh over a scratch
# repository of this test's own, whose history holds each shape a build reads the merge order
# from (dispatch://INFRA-1569/spec, "How a build reads the merge order"). Its main adds entry B,
# then entry A, whose id is earlier; a branch adds C and then forward-merges main; a merge group's
# line past main adds D, then C again with an id earlier than D's, and holds no merge commit;
# another line adds two entries in one commit. Every case of the script reads a clone of that
# repository, as a build does, so main is refs/remotes/origin/main there, the default the script
# reads. One case runs the script from the clone's packages/daemon and requires the list the root
# prints. Another reads a clone that holds main's history and only the merge group's newest
# commit, and requires the script to fail naming the commit before it, which that clone lacks.
#
# The adapter's cases run bazel/go/contract-order-status.sh, the status command of a manual
# stamped run, as Bazel runs it: from the root of a fixture that holds copies of it and of the
# script at their repository paths. In a clone of the repository it prints four lines: the key
# STABLE_DAEMON_CONTRACT_ORDER and the stamp the script prints there, the key STABLE_LEGION_COMMIT
# and the clone's HEAD, then BUILD_HOST ci and BUILD_USER ci, which replace Bazel's host and user
# in stable-status.txt so the stamped link's cache key is the same on every machine. Outside a git
# checkout, in a clone without refs/remotes/origin/main and in a shallow clone, where the script
# fails, it exits nonzero and prints no line of either key, so Bazel fails the build rather than
# link an empty order or commit.
#
# Run from the repository root: bash scripts/daemon-contract-order.test.sh
set -euo pipefail

project_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
readonly project_root
readonly script="${project_root}/scripts/daemon-contract-order.sh"
temporary_dir="$(mktemp -d "${TMPDIR:-/tmp}/daemon-contract-order-test.XXXXXX")"
readonly temporary_dir
trap 'rm -rf -- "$temporary_dir"' EXIT

# git reads no configuration of the machine or the user, so a signing key, a hook or a default
# branch name of theirs changes nothing here, and every commit carries one fixed identity.
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
export GIT_AUTHOR_NAME='Order test' GIT_AUTHOR_EMAIL=order-test@example.invalid
export GIT_COMMITTER_NAME='Order test' GIT_COMMITTER_EMAIL=order-test@example.invalid

# git looks for no repository above the scratch directory, so a fixture that is none stays outside
# every checkout, wherever TMPDIR is.
export GIT_CEILING_DIRECTORIES="$temporary_dir"

readonly api=packages/daemon/internal/api
readonly B=20261102000000 A=20261101000000 C=20261103000000 D=20261104000000
# The two entries of one commit: the earlier id has the later slug, so an order by file name's
# slug, or by the order the commit wrote them, is not taken for the id order.
readonly Y=20261105000000 Z=20261106000000

readonly origin="${temporary_dir}/origin"
git init -q -b main "$origin"

commit() {
  local message=$1 file
  shift
  for file in "$@"; do
    mkdir -p "$origin/$api"
    printf 'package api\n' >"$origin/$api/$file"
    git -C "$origin" add "$api/$file"
  done
  git -C "$origin" commit -q --allow-empty -m "$message"
}

commit 'the package' contracts.go contract_shapes_test.go
root=$(git -C "$origin" rev-parse HEAD)
commit 'entry B' "contract_${B}_bravo.go" "contract_${B}_bravo_test.go"
git -C "$origin" branch feature
commit 'entry A' "contract_${A}_alpha.go" contract_20261101_short.go contract_2026110100000x_alpha.go

git -C "$origin" checkout -q feature
commit 'entry C' "contract_${C}_charlie.go"
git -C "$origin" merge -q --no-ff -m 'merge main into feature' main

# The merge group's line past main: the squash commit of another pull request, adding D, then the
# branch's squash commit, adding C.
git -C "$origin" checkout -q -b merge-group main
commit 'entry D' "contract_${D}_delta.go"
commit 'entry C, squashed' "contract_${C}_charlie.go"

git -C "$origin" checkout -q -b two-in-one main
commit 'entries Y and Z' "contract_${Z}_yankee.go" "contract_${Y}_zulu.go"
git -C "$origin" checkout -q main

readonly clone="${temporary_dir}/clone"
git clone -q --no-local "$origin" "$clone"

failures=0
case_name=''
status=0
output=''
errors=''

run() {
  run_in "$clone" "$@"
}

run_in() {
  local directory=$1
  shift
  status=0
  output="$(cd "$directory" && bash "$script" "$@" 2>"$temporary_dir/stderr")" || status=$?
  errors="$(cat "$temporary_dir/stderr")"
}

fail() {
  echo "FAIL ${case_name}: $*"
  echo "  exit ${status}; stdout:"
  printf '    %s\n' "$output"
  echo "  stderr:"
  printf '    %s\n' "$errors"
  failures=$((failures + 1))
}

expect() {
  local want
  want="$(printf '%s\n' "$@")"
  if [[ $status != 0 ]]; then
    fail "expected exit 0 and $(printf '%s' "$want" | tr '\n' ' ')"
  elif [[ $output != "$want" ]]; then
    fail "expected $(printf '%s' "$want" | tr '\n' ' ')"
  else
    echo "ok ${case_name}"
  fi
}

case_name='main prints B, then A, whose id is earlier: the order main added them'
run origin/main
expect "$B" "$A"

case_name="main's commit before A prints B alone, though main holds A now"
run origin/main~1
expect "$B"

case_name='a branch that adds C and forward-merges main prints B, A, C'
run origin/feature
expect "$B" "$A" "$C"

case_name="a merge group's line that adds D, then C with an earlier id, prints B, A, D, C"
run origin/merge-group
expect "$B" "$A" "$D" "$C"

case_name='two entries one commit adds print in id order'
run origin/two-in-one
expect "$B" "$A" "$Y" "$Z"

case_name='--stamp prints the list in the stamp form'
run --stamp origin/merge-group
expect "v1:$B,$A,$D,$C"

case_name='--stamp of a commit of no entry prints v1: alone'
run --stamp "$root"
expect 'v1:'

case_name='--stamp HEAD run from packages/daemon prints the list the root prints'
run_in "$clone/packages/daemon" --stamp HEAD
expect "v1:$B,$A"

case_name='--main names the ref whose first-parent line is read as main'
run --main refs/remotes/origin/feature origin/feature
expect "$B" "$C" "$A"

case_name="a clone that holds main's history and not the merge group's fails, naming the commit it lacks"
readonly lacking="${temporary_dir}/lacking"
git clone -q --no-local --single-branch --branch main "$origin" "$lacking"
git -C "$lacking" fetch -q --depth=1 origin refs/heads/merge-group:refs/remotes/origin/merge-group
lacked=$(git -C "$origin" rev-parse merge-group~1)
run_in "$lacking" origin/merge-group
if [[ $status == 0 ]]; then
  fail 'expected a failure'
elif [[ $errors != *"$lacked"* ]]; then
  fail "expected the error to name ${lacked}"
else
  echo "ok ${case_name}"
fi

# The adapter's cases. A fixture holds copies of the adapter and of the script at their
# repository paths, where the adapter's cd to its ../.. finds the script.
readonly adapter=bazel/go/contract-order-status.sh
readonly key=STABLE_DAEMON_CONTRACT_ORDER commit_key=STABLE_LEGION_COMMIT

# fixture <directory>: the directory, with those copies in it.
fixture() {
  mkdir -p "$1/bazel/go" "$1/scripts"
  cp "${project_root}/${adapter}" "$1/${adapter}"
  cp "$script" "$1/scripts/"
}

# run_adapter <fixture>: runs the adapter from the fixture's root, where Bazel starts a status
# command.
run_adapter() {
  status=0
  output="$(cd "$1" && bash "$adapter" 2>"$temporary_dir/stderr")" || status=$?
  errors="$(cat "$temporary_dir/stderr")"
}

# refused: the adapter failed and printed no line of either key.
refused() {
  if [[ $status == 0 ]]; then
    fail 'expected a failure'
  elif [[ $output == *"$key"* || $output == *"$commit_key"* ]]; then
    fail "expected no ${key} line and no ${commit_key} line"
  else
    echo "ok ${case_name}"
  fi
}

case_name="the adapter in a clone prints its key and the stamp the script prints there, the clone's HEAD, then a fixed host and user"
readonly full="${temporary_dir}/full"
git clone -q --no-local "$origin" "$full"
fixture "$full"
run_in "$full" --stamp HEAD
if [[ $status != 0 || $output != v1:* ]]; then
  fail 'expected the script to print a v1: stamp'
else
  stamp=$output
  head=$(git -C "$full" rev-parse HEAD)
  run_adapter "$full"
  expect "${key} ${stamp}" "${commit_key} ${head}" 'BUILD_HOST ci' 'BUILD_USER ci'
fi

case_name='the adapter outside a git checkout fails and prints no line of either key'
readonly no_checkout="${temporary_dir}/no-checkout"
fixture "$no_checkout"
run_adapter "$no_checkout"
refused

case_name="the adapter in a clone that lacks main's ref fails and prints no line of either key"
readonly no_main="${temporary_dir}/no-main"
git clone -q --no-local --single-branch --branch feature "$origin" "$no_main"
fixture "$no_main"
run_adapter "$no_main"
refused

case_name='the adapter in a shallow clone fails and prints no line of either key'
readonly shallow="${temporary_dir}/shallow"
git clone -q --no-local --depth=1 "$origin" "$shallow"
fixture "$shallow"
run_adapter "$shallow"
refused

if [[ $failures -gt 0 ]]; then
  echo "FAIL daemon-contract-order.test.sh: ${failures} case(s) failed"
  exit 1
fi
echo 'ok daemon-contract-order.test.sh: every case passed'
