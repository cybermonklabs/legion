#!/usr/bin/env bash
# Tests for check-pins-locks.sh, the gate that holds each pins lock of the worker image to the
# Dockerfile's ARGs, and for its --expand, the one expansion relock.sh reads. Each case is a
# directory under testdata/pins-locks: a worker.Dockerfile and its pins/*.lock, whose URLs are on
# example.invalid, so nothing here reads the network. The gate runs from the case's directory, as
# its callers run it from the repository root, because a pin file is read from the current
# directory.
#
# Run from anywhere: bash scripts/check-pins-locks.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/../.github/scripts/test-lib.sh"

gate="$script_dir/check-pins-locks.sh"
cases="$script_dir/testdata/pins-locks"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

# The checksums the fixtures hold. They are strings to the gate, which downloads nothing.
readonly X=2f8fe63a6224321de5d0a24cf30067d37a358706b1ed38b015282ab68dc69ae9
readonly Y=d72e654c3645b02dde39fe0be595ef173409544f6e10ea1164759d6c284dbade
readonly P=190abbd5ad0b5c29bc432c5a398a948bc468f3ddd26d2ee18cb31d3ec2c207698e5ad13495b0af44faea1d1a7ea04251e8accfc3e4d1554deda9ca6a07b34b09
readonly Q=de513029515eea1fdec222e2f41842f4d43106476f1d41722691bf35a92ac358d905aca8aec6769d52d70e9e27583c6e058b028ae22e227e80edd15e14f39a40

# run_in <directory> <argument>...: runs the gate from the directory. It sets status, output (the
# gate's stdout) and errors (its stderr), so a failure line on stdout, where relock reads --expand's
# lines, is caught.
run_in() {
  local directory=$1
  shift
  set +e
  output=$(cd "$directory" && "$gate" "$@" 2>"$work/stderr")
  status=$?
  set -e
  errors=$(<"$work/stderr")
}

# run_case <case> <argument>...: runs the gate from the case's directory.
run_case() {
  local name=$1
  shift
  run_in "$cases/$name" "$@"
}

# has_line <text> <line>: true when one whole line of the text is the line, byte for byte.
has_line() { grep -qxF -- "$2" <<<"$1" && echo true || echo false; }

# lines <text>: how many lines the text holds; 0 for none. The cases count failure lines, so an
# extra failure the case does not expect fails it too.
lines() { if [ -z "$1" ]; then echo 0; else grep -c '' <<<"$1"; fi; }

echo 'case: good: a lock that matches the Dockerfile passes, and the summary counts it'
run_case good worker.Dockerfile pins/fetch-a.lock
check 'exits 0' "$(is "$status" 0)"
check 'prints the summary alone' "$(is "$output" 'pins locks: 1 locks, 2 files, each held to its ARG')"
check 'prints no failure' "$(is "$errors" '')"

echo 'case: --expand prints each template expanded, its file, its checksum ARG and its URLs in order'
run_case good --expand worker.Dockerfile pins/fetch-a.lock
check 'exits 0' "$(is "$status" 0)"
check 'prints one line per template, a quoted ARG default read without its quotes' "$(is "$output" "$(printf '%s\n' \
  'a.tar A_SHA256 https://example.invalid/a-1.tar' \
  'b.tar B_SHA256 https://example.invalid/b-1.tar https://mirror.example.invalid/b/b-1.tar')")"
check 'prints no failure' "$(is "$errors" '')"

echo 'case: version_bump_lock_unchanged: A_VERSION moved, the lock did not'
run_case version_bump_lock_unchanged worker.Dockerfile pins/fetch-a.lock
check 'exits 1' "$(is "$status" 1)"
check 'names the row, both URLs and the relock command' "$(has_line "$errors" \
  'pins/fetch-a.lock:3: a.tar: worker.Dockerfile expands https://example.invalid/a-2.tar, and the lock holds https://example.invalid/a-1.tar: run packages/daemon/docker/relock.sh pins fetch-a')"
check 'prints that one failure alone' "$(is "$(lines "$errors")" 1)"
check 'prints no summary' "$(is "$output" '')"

echo 'case: relocked_arg_stale: the lock holds the new URL and checksum, the ARG the old checksum'
run_case relocked_arg_stale worker.Dockerfile pins/fetch-a.lock
check 'exits 1' "$(is "$status" 1)"
check 'names both checksums and the ARG to set' "$(has_line "$errors" \
  "pins/fetch-a.lock:3: a.tar: the lock holds sha256:$Y, and A_SHA256 is $X: set A_SHA256 to the checksum relock fetched")"
check 'prints that one failure alone' "$(is "$(lines "$errors")" 1)"

echo 'case: sha512_row: a good row of an ARG that ends in _SHA512 passes'
run_case sha512_row worker.Dockerfile pins/fetch-a.lock
check 'exits 0' "$(is "$status" 0)"
check 'prints the summary' "$(is "$output" 'pins locks: 1 locks, 1 files, each held to its ARG')"
check 'prints no failure' "$(is "$errors" '')"

echo 'case: sha512_row: a row without sha256: fails'
run_case sha512_row worker.Dockerfile pins/no-sha256.lock
check 'exits 1' "$(is "$status" 1)"
check 'names the row' "$(has_line "$errors" 'pins/no-sha256.lock:3: a.tgz: the row holds no sha256:')"
check 'prints that one failure alone' "$(is "$(lines "$errors")" 1)"

echo 'case: sha512_row: a sha512 that differs from the ARG fails'
run_case sha512_row worker.Dockerfile pins/sha512-stale.lock
check 'exits 1' "$(is "$status" 1)"
check 'names both sha512s and the ARG to set' "$(has_line "$errors" \
  "pins/sha512-stale.lock:3: a.tgz: the lock holds sha512:$Q, and A_PACKAGE_SHA512 is $P: set A_PACKAGE_SHA512 to the checksum relock fetched")"
check 'prints that one failure alone' "$(is "$(lines "$errors")" 1)"

echo 'case: sha512_row: a row with no sha512 for an ARG that ends in _SHA512 fails'
run_case sha512_row worker.Dockerfile pins/no-sha512.lock
check 'exits 1' "$(is "$status" 1)"
check 'names the row and the form it lacks' "$(has_line "$errors" \
  "pins/no-sha512.lock:3: a.tgz: the row holds sha256:$X, and a row for A_PACKAGE_SHA512 holds sha256:<64 hex>,sha512:<128 hex>")"
check 'prints that one failure alone' "$(is "$(lines "$errors")" 1)"

echo 'case: duplicate_arg_default: an ARG the lock reads has two default lines'
run_case duplicate_arg_default worker.Dockerfile pins/fetch-a.lock
check 'exits 1' "$(is "$status" 1)"
check 'names both lines' "$(has_line "$errors" \
  'worker.Dockerfile:2: ARG A_VERSION has a default on each of lines 2 and 5: keep one')"
check 'prints that one failure alone, and no stale URL' "$(is "$(lines "$errors")" 1)"

echo 'case: unknown_variable: an unknown name, an ARG with no default, an unknown checksum ARG'
run_case unknown_variable worker.Dockerfile pins/fetch-a.lock
check 'exits 1' "$(is "$status" 1)"
# shellcheck disable=SC2016 # the ${...} is the lock's template text, matched literally
check 'names the unknown ${NAME}' "$(has_line "$errors" \
  'pins/fetch-a.lock:2: a.tar: ${A_VERSOIN} is neither an ARG of worker.Dockerfile nor a pin of this lock')"
check 'names the ARG with no default' "$(has_line "$errors" \
  'pins/fetch-a.lock:3: b.tar: ARG B_VERSION has no default in worker.Dockerfile')"
check 'names the unknown checksum ARG' "$(has_line "$errors" \
  'pins/fetch-a.lock:4: c.tar: C_SHA256 is no ARG of worker.Dockerfile')"
check 'prints those three failures alone' "$(is "$(lines "$errors")" 3)"

echo 'case: unknown_variable: --expand fails like the gate on the names it cannot expand'
run_case unknown_variable --expand worker.Dockerfile pins/fetch-a.lock
check 'exits 1' "$(is "$status" 1)"
# shellcheck disable=SC2016 # the ${...} is the lock's template text, matched literally
check 'names the unknown ${NAME}' "$(has_line "$errors" \
  'pins/fetch-a.lock:2: a.tar: ${A_VERSOIN} is neither an ARG of worker.Dockerfile nor a pin of this lock')"
check 'names the ARG with no default' "$(has_line "$errors" \
  'pins/fetch-a.lock:3: b.tar: ARG B_VERSION has no default in worker.Dockerfile')"
check 'prints those two failures alone: the checksum ARG is the gate'"'"'s, not the expansion'"'"'s' \
  "$(is "$(lines "$errors")" 2)"
check 'prints no expanded line, not even the one it could expand' "$(is "$output" '')"

# shellcheck disable=SC2016 # the ${...} are the lock's template text, printed literally
echo 'case: pin_expansion: ${NAME}, ${NAME.repo}, ${NAME.version} and ${NAME.tag} of two pin forms'
run_case pin_expansion worker.Dockerfile pins/fetch-a.lock
check 'exits 0' "$(is "$status" 0)"
check 'prints the summary' "$(is "$output" 'pins locks: 1 locks, 2 files, each held to its ARG')"
check 'prints no failure' "$(is "$errors" '')"
run_case pin_expansion --expand worker.Dockerfile pins/fetch-a.lock
check '--expand exits 0' "$(is "$status" 0)"
check '--expand prints the expanded URLs' "$(is "$output" "$(printf '%s\n' \
  'omp.tar.gz OMP_SHA256 https://example.invalid/example/omp/releases/download/v1.2.3/omp-1.2.3.tar.gz' \
  'tool.tar TOOL_SHA256 https://example.invalid/tool/4.5.6/tool@4.5.6.tar')")"

echo 'case: pin_expansion: a pin file is read from the current directory, so another directory fails'
run_in "$work" "$cases/pin_expansion/worker.Dockerfile" "$cases/pin_expansion/pins/fetch-a.lock"
check 'exits 1' "$(is "$status" 1)"
check 'names the first pin and its path' "$(has_line "$errors" \
  "$cases/pin_expansion/pins/fetch-a.lock:2: pin OMP_PIN reads omp-pin, which cannot be read")"
check 'names the second pin and its path' "$(has_line "$errors" \
  "$cases/pin_expansion/pins/fetch-a.lock:3: pin TOOL_PIN reads tool-pin, which cannot be read")"
check 'prints those two failures alone, no unknown name for the unread pins' "$(is "$(lines "$errors")" 2)"

echo 'case: pin_expansion: a field a pin does not have fails'
run_case pin_expansion worker.Dockerfile pins/unknown-field.lock
check 'exits 1' "$(is "$status" 1)"
# shellcheck disable=SC2016 # the ${...} is the lock's template text, matched literally
check 'names the field and the fields there are' "$(has_line "$errors" \
  'pins/unknown-field.lock:3: omp.tar.gz: ${OMP_PIN.commit} names no field of pin OMP_PIN; a field is .repo, .version, .tag or .upstream')"
check 'prints that one failure alone' "$(is "$(lines "$errors")" 1)"

# shellcheck disable=SC2016 # the ${...} are the lock's template text, printed literally
echo 'case: arg_fields: ${ARG.repo}, ${ARG.tag}, ${ARG.version} of an ARG pin, and ${ARG.upstream} of a Debian version'
run_case arg_fields worker.Dockerfile pins/fetch-a.lock
check 'exits 0' "$(is "$status" 0)"
check 'prints the summary' "$(is "$output" 'pins locks: 1 locks, 3 files, each held to its ARG')"
check 'prints no failure' "$(is "$errors" '')"
run_case arg_fields --expand worker.Dockerfile pins/fetch-a.lock
check '--expand exits 0' "$(is "$status" 0)"
check '--expand prints the expanded URLs' "$(is "$output" "$(printf '%s\n' \
  'jj.tar.gz JJ_SHA256 https://example.invalid/example/jj/releases/download/v0.46.0-x.1/jj-0.46.0-x.1.tar.gz' \
  'gh.tar.gz GH_SHA256 https://example.invalid/cli/cli/releases/download/v2.98.0/gh_2.98.0.tar.gz' \
  'orig.tar.xz TAR_SHA256 https://example.invalid/tar/1.35+dfsg-4ubuntu0.5/tar_1.35+dfsg.orig.tar.xz')")"

echo 'case: arg_fields: a field of an ARG that has no such part, is no ARG, has no default, or is no field'
run_case arg_fields worker.Dockerfile pins/bad-fields.lock
check 'exits 1' "$(is "$status" 1)"
# shellcheck disable=SC2016 # the ${...} are the lock's template text, matched literally
check 'names an ARG with no @' "$(has_line "$errors" \
  'pins/bad-fields.lock:2: a.tar: ${A_VERSION.repo}: ARG A_VERSION holds 1.2, not <name>@<version>')"
# shellcheck disable=SC2016
check 'names an ARG with no -' "$(has_line "$errors" \
  'pins/bad-fields.lock:3: b.tar: ${A_VERSION.upstream}: ARG A_VERSION holds 1.2, not <upstream>-<revision>')"
# shellcheck disable=SC2016
check 'names a name that is neither ARG nor pin' "$(has_line "$errors" \
  'pins/bad-fields.lock:4: c.tar: ${MISSING.tag} is neither an ARG of worker.Dockerfile nor a pin of this lock')"
check 'names an ARG with no default' "$(has_line "$errors" \
  'pins/bad-fields.lock:5: d.tar: ARG NO_DEFAULT has no default in worker.Dockerfile')"
# shellcheck disable=SC2016
check 'names a field no value has' "$(has_line "$errors" \
  'pins/bad-fields.lock:6: e.tar: ${GH_TOOL.commit} names no field of ARG GH_TOOL; a field is .repo, .version, .tag or .upstream')"
check 'prints those five failures alone, no stale URL for the unexpanded rows' "$(is "$(lines "$errors")" 5)"

echo 'case: duplicate_row: a file named in two rows fails'
run_case duplicate_row worker.Dockerfile pins/fetch-a.lock
check 'exits 1' "$(is "$status" 1)"
check 'names both rows' "$(has_line "$errors" 'pins/fetch-a.lock:4: a.tar: a second row names a.tar; line 3 holds the first')"
check 'prints that one failure alone' "$(is "$(lines "$errors")" 1)"

echo 'case: duplicate_row: a file named in two templates fails'
run_case duplicate_row worker.Dockerfile pins/twice-templated.lock
check 'exits 1' "$(is "$status" 1)"
check 'names both templates' "$(has_line "$errors" \
  'pins/twice-templated.lock:3: a.tar: a second template names a.tar; line 2 holds the first')"
check 'prints that one failure alone' "$(is "$(lines "$errors")" 1)"
run_case duplicate_row --expand worker.Dockerfile pins/twice-templated.lock
check '--expand fails on it too' "$(is "$status" 1)"
check '--expand prints no expanded line' "$(is "$output" '')"

echo 'case: unpaired: a template with no row, and a row with no template'
run_case unpaired worker.Dockerfile pins/fetch-a.lock
check 'exits 1' "$(is "$status" 1)"
check 'names the template and the relock command' "$(has_line "$errors" \
  'pins/fetch-a.lock:2: a.tar: the template has no row: run packages/daemon/docker/relock.sh pins fetch-a')"
check 'names the row' "$(has_line "$errors" 'pins/fetch-a.lock:3: b.tar: the row has no template')"
check 'prints those two failures alone' "$(is "$(lines "$errors")" 2)"

echo 'case: missing_header: the header on line 2 is no header'
run_case missing_header worker.Dockerfile pins/fetch-a.lock
check 'exits 1' "$(is "$status" 1)"
check 'names line 1' "$(has_line "$errors" 'pins/fetch-a.lock:1: the first line is not # pins-lock-v1')"
check 'prints that one failure alone' "$(is "$(lines "$errors")" 1)"
run_case missing_header --expand worker.Dockerfile pins/fetch-a.lock
check '--expand fails on it too, so relock writes no lock without its header' "$(is "$status" 1)"

echo 'case: missing_header: a lock with no template, and an empty lock, are no pass'
run_case missing_header worker.Dockerfile pins/empty.lock pins/zero.lock
check 'exits 1' "$(is "$status" 1)"
check 'names the lock with no template' "$(has_line "$errors" 'pins/empty.lock:1: the lock holds no template')"
check 'names the empty lock'"'"'s header' "$(has_line "$errors" 'pins/zero.lock:1: the first line is not # pins-lock-v1')"
check 'names the empty lock'"'"'s templates' "$(has_line "$errors" 'pins/zero.lock:1: the lock holds no template')"
check 'prints those three failures alone' "$(is "$(lines "$errors")" 3)"

echo 'case: --module: every dockerfile_fetch lock is a given lock, each named once, //pkg:path and //:path'
run_case module_good --module MODULE.bazel worker.Dockerfile pins/fetch-a.lock docker/pins/fetch-b.lock
check 'exits 0' "$(is "$status" 0)"
check 'prints the summary' "$(is "$output" 'pins locks: 2 locks, 2 files, each held to its ARG')"
check 'prints no failure: a commented call and a comment'"'"'s lock = are no call' "$(is "$errors" '')"

echo 'case: module_names_unknown_lock: a dockerfile_fetch call names a lock the gate was not given'
run_case module_names_unknown_lock --module MODULE.bazel worker.Dockerfile pins/fetch-a.lock
check 'exits 1' "$(is "$status" 1)"
check 'names the MODULE.bazel line, the label and its file' "$(has_line "$errors" \
  'MODULE.bazel:7: dockerfile_fetch'"'"'s lock "//:pins/fetch-b.lock" names pins/fetch-b.lock, which is no lock given to this check')"
check 'prints that one failure alone' "$(is "$(lines "$errors")" 1)"

echo 'case: lock_no_call_names: a given lock no dockerfile_fetch call names'
run_case lock_no_call_names --module MODULE.bazel worker.Dockerfile pins/fetch-a.lock pins/fetch-b.lock
check 'exits 1' "$(is "$status" 1)"
check 'names the lock and MODULE.bazel' "$(has_line "$errors" \
  'pins/fetch-b.lock:1: no dockerfile_fetch call of MODULE.bazel names this lock')"
check 'prints that one failure alone' "$(is "$(lines "$errors")" 1)"
run_case lock_no_call_names worker.Dockerfile pins/fetch-a.lock pins/fetch-b.lock
check 'without --module the same locks pass: the failure was the module'"'"'s' "$(is "$status" 0)"

echo 'case: lock_named_twice: two dockerfile_fetch calls name one lock'
run_case lock_named_twice --module MODULE.bazel worker.Dockerfile pins/fetch-a.lock
check 'exits 1' "$(is "$status" 1)"
check 'names both MODULE.bazel lines' "$(has_line "$errors" \
  'MODULE.bazel:5: dockerfile_fetch'"'"'s lock "//:pins/fetch-a.lock" names pins/fetch-a.lock again; line 3 names it first')"
check 'prints that one failure alone' "$(is "$(lines "$errors")" 1)"

echo 'case: module_lock_not_a_label: a call with no lock, a lock that is a variable, a relative label'
run_case module_lock_not_a_label --module MODULE.bazel worker.Dockerfile pins/fetch-a.lock
check 'exits 1' "$(is "$status" 1)"
check 'names the call with no lock' "$(has_line "$errors" 'MODULE.bazel:3: the dockerfile_fetch call has no lock')"
check 'names the variable' "$(has_line "$errors" 'MODULE.bazel:7: dockerfile_fetch'"'"'s lock is not one string label')"
check 'names the relative label' "$(has_line "$errors" \
  'MODULE.bazel:9: dockerfile_fetch'"'"'s lock ":pins/fetch-a.lock" is not //<package>:<path>')"
check 'names the lock no call names' "$(has_line "$errors" \
  'pins/fetch-a.lock:1: no dockerfile_fetch call of MODULE.bazel names this lock')"
check 'prints those four failures alone' "$(is "$(lines "$errors")" 4)"

echo 'case: no_lock: a Dockerfile and no lock is no pass'
run_case good worker.Dockerfile
check 'exits 1' "$(is "$status" 1)"
check 'says it read no lock' "$(is "$errors" 'read no lock')"
check 'prints no summary' "$(is "$output" '')"
run_case module_good --module MODULE.bazel worker.Dockerfile
check 'with --module too, exits 1' "$(is "$status" 1)"
check 'with --module too, says it read no lock' "$(is "$errors" 'read no lock')"

echo 'case: usage errors exit 2'
run_case good
check 'no argument exits 2' "$(is "$status" 2)"
check 'no argument prints the usage' "$(contains "$errors" '^usage: check-pins-locks.sh')"
run_case good --expand worker.Dockerfile
check '--expand without its lock exits 2' "$(is "$status" 2)"
run_case good --expand worker.Dockerfile pins/fetch-a.lock pins/fetch-a.lock
check '--expand with two locks exits 2' "$(is "$status" 2)"
run_case good --module
check '--module without its file exits 2' "$(is "$status" 2)"
run_case good --bogus worker.Dockerfile pins/fetch-a.lock
check 'an unknown option exits 2' "$(is "$status" 2)"
run_case good worker.Dockerfile pins/missing.lock
check 'a lock that is not there exits 2' "$(is "$status" 2)"
check 'and is named' "$(has_line "$errors" 'check-pins-locks.sh: cannot read pins/missing.lock')"

summary 'check-pins-locks.sh: the pins gate, its --module check and its --expand'
