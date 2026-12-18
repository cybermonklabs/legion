#!/usr/bin/env bash
# packages/envoy/merge-window-image.test.sh
#
# Tests merge-window-image.sh, the build //packages/envoy:merge_window_image runs. A stand-in
# `docker` first on PATH records its arguments, its working directory and the MERGE_WINDOW_IMAGE it
# was given, and exits with DOCKER_STATUS, so no image is built. Each case runs a copy of the script
# at its repository path in a scratch checkout of this test's own, started from another directory:
#
#   1. in a checkout with a commit, it exports MERGE_WINDOW_IMAGE=legion-merge-window:<HEAD> and runs
#      `docker buildx build --tag <that tag>` with its own arguments after it, from the checkout's
#      root, and exits 0;
#   2. docker's failure is its failure: the stand-in exits 3, and so does the script;
#   3. in a checkout with no commit, and 4. in a directory that is no checkout, it exits 1 naming
#      MERGE_WINDOW_IMAGE, and docker does not run;
#   5. with no argument it exits 2, and docker does not run.
#
# It prints a PASS: or FAIL: line per property and then `merge-window-image.test.sh: passed` or
# `merge-window-image.test.sh: failed (<n> of <m>)`, and exits 0 or 1.
#
# Usage: packages/envoy/merge-window-image.test.sh
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
script="$root/packages/envoy/merge-window-image.sh"
work="$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/merge-window-image-test.XXXXXX")"
trap 'rm -rf -- "$work"' EXIT

# git reads no configuration of the machine or the user, every commit carries one fixed identity,
# and git looks for no repository above the scratch directory.
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
export GIT_AUTHOR_NAME='Image test' GIT_AUTHOR_EMAIL=image-test@example.invalid
export GIT_COMMITTER_NAME='Image test' GIT_COMMITTER_EMAIL=image-test@example.invalid
export GIT_CEILING_DIRECTORIES="$work"
unset MERGE_WINDOW_IMAGE

passed=0
failed=0
check() { # <property> <true|false> <what was seen>
  if [ "$2" = true ]; then
    passed=$((passed + 1))
    echo "PASS: $1"
  else
    failed=$((failed + 1))
    echo "FAIL: $1 ($3)"
  fi
}
is() { [ "$1" = "$2" ] && echo true || echo false; }
holds() { case $1 in *"$2"*) echo true ;; *) echo false ;; esac; }

mkdir -p "$work/bin"
cat >"$work/bin/docker" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$@" >"$DOCKER_LOG"
printf 'dir=%s\nMERGE_WINDOW_IMAGE=%s\n' "$PWD" "${MERGE_WINDOW_IMAGE-unset}" >"$DOCKER_ENV"
exit "${DOCKER_STATUS:-0}"
EOF
chmod +x "$work/bin/docker"

# checkout <name> <commit|empty|none>: a directory holding the script at its repository path; a
# git checkout with one commit, a git checkout with none, or no checkout at all.
checkout() {
  local dir="$work/$1"
  mkdir -p "$dir/packages/envoy"
  cp "$script" "$dir/packages/envoy/merge-window-image.sh"
  case $2 in
    commit)
      git init -q "$dir"
      git -C "$dir" add -A
      git -C "$dir" commit -q -m 'the image build'
      ;;
    empty) git init -q "$dir" ;;
    none) ;;
  esac
  echo "$dir"
}

# run <case> <checkout> [<VAR=value>...] -- [<argument>...]: the checkout's script, from $work.
run() {
  local case=$1 dir=$2
  shift 2
  local -a env=()
  while [ "$1" != -- ]; do
    env+=("$1")
    shift
  done
  shift
  rm -f "$work/$case.log" "$work/$case.env"
  set +e
  (cd "$work" && env PATH="$work/bin:$PATH" DOCKER_LOG="$work/$case.log" DOCKER_ENV="$work/$case.env" "${env[@]}" \
    bash "$dir/packages/envoy/merge-window-image.sh" "$@") >"$work/$case.out" 2>"$work/$case.err"
  status=$?
  set -e
  out=$(<"$work/$case.out")
  err=$(<"$work/$case.err")
}
ran() { [ -e "$work/$1.log" ] && echo true || echo false; }

args=(--load --provenance=false --file packages/envoy/docker/merge-window.Dockerfile .)

echo "case 1: a checkout with a commit tags the image legion-merge-window:<HEAD>"
dir=$(checkout tagged commit)
head=$(git -C "$dir" rev-parse HEAD)
run tagged "$dir" -- "${args[@]}"
check "exits 0" "$(is "$status" 0)" "exit $status, stderr $err"
check "docker runs buildx build --tag legion-merge-window:<HEAD>, then the script's arguments" \
  "$(is "$(cat "$work/tagged.log" 2>/dev/null)" "$(printf '%s\n' buildx build --tag "legion-merge-window:$head" "${args[@]}")")" \
  "docker got $(tr '\n' ' ' <"$work/tagged.log" 2>/dev/null)"
check "docker is given MERGE_WINDOW_IMAGE=legion-merge-window:<HEAD>" \
  "$(is "$(sed -n 's/^MERGE_WINDOW_IMAGE=//p' "$work/tagged.env" 2>/dev/null)" "legion-merge-window:$head")" \
  "$(tr '\n' ' ' <"$work/tagged.env" 2>/dev/null)"
check "docker runs from the checkout's root, though the script was started elsewhere" \
  "$(is "$(sed -n 's/^dir=//p' "$work/tagged.env" 2>/dev/null)" "$(cd "$dir" && pwd)")" \
  "$(tr '\n' ' ' <"$work/tagged.env" 2>/dev/null)"
check "it prints the tag it set" "$(holds "$out" "MERGE_WINDOW_IMAGE=legion-merge-window:$head")" "stdout $out"

echo "case 2: docker's failure is the script's"
run failing "$dir" DOCKER_STATUS=3 -- "${args[@]}"
check "exits 3, docker's status" "$(is "$status" 3)" "exit $status, stderr $err"

echo "case 3: a checkout with no commit"
dir=$(checkout unborn empty)
run unborn "$dir" -- "${args[@]}"
check "exits 1" "$(is "$status" 1)" "exit $status"
check "names MERGE_WINDOW_IMAGE and the missing HEAD commit" \
  "$(holds "$err" "MERGE_WINDOW_IMAGE cannot be set: $(cd "$dir" && pwd) has no HEAD commit")" "stderr $err"
check "docker does not run" "$(is "$(ran unborn)" false)" "docker ran"

echo "case 4: a directory that is no checkout"
dir=$(checkout plain none)
run plain "$dir" -- "${args[@]}"
check "exits 1" "$(is "$status" 1)" "exit $status"
check "names MERGE_WINDOW_IMAGE and the missing HEAD commit" \
  "$(holds "$err" "MERGE_WINDOW_IMAGE cannot be set: $(cd "$dir" && pwd) has no HEAD commit")" "stderr $err"
check "docker does not run" "$(is "$(ran plain)" false)" "docker ran"

echo "case 5: no argument"
dir=$(checkout bare commit)
run bare "$dir" --
check "exits 2" "$(is "$status" 2)" "exit $status"
check "prints its usage" "$(holds "$err" "usage: merge-window-image.sh")" "stderr $err"
check "docker does not run" "$(is "$(ran bare)" false)" "docker ran"

if [ "$failed" -eq 0 ]; then
  echo "merge-window-image.test.sh: passed"
else
  echo "merge-window-image.test.sh: failed ($failed of $((passed + failed)))"
  exit 1
fi
