#!/usr/bin/env bash
# packages/envoy/smoke-image-notices.test.sh
#
# Tests smoke-image-notices.sh, the check //packages/envoy:smoke_image_notices runs. A stand-in
# `docker` first on PATH records each call's arguments and plays one image: `image inspect` succeeds
# only for DOCKER_IMAGE, and `run --rm --entrypoint <command> <image> <argument>...` runs the real
# <command> with each argument that starts with / read under DOCKER_ROOT, the image's files, so the
# real ls and grep judge them. No image is built or run. Each case gives the image other files:
#
#   1. both notices files, and Go notices with a ce-noslop section: it exits 0, lists both files,
#      prints that section (grep -F -A 4), and runs exactly the base step's docker commands;
#   2. no web notices, and 3. no Go notices: it exits 1 naming the missing file, and runs no grep;
#   4. Go notices without ce-noslop: it exits 1 naming ce-noslop and the file;
#   5. an image that is not in Docker: it exits 1 naming the image and the loader that loads it,
#      //packages/envoy/image:listener_built_load, and runs no container;
#   6. no argument, and an empty one: it exits 2 with its usage, and docker does not run.
#
# It prints a PASS: or FAIL: line per property and then `smoke-image-notices.test.sh: passed` or
# `smoke-image-notices.test.sh: failed (<n> of <m>)`, and exits 0 or 1.
#
# Usage: packages/envoy/smoke-image-notices.test.sh
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
script="$root/packages/envoy/smoke-image-notices.sh"
work="$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/smoke-image-notices-test.XXXXXX")"
trap 'rm -rf -- "$work"' EXIT

image=legion-built/packages/envoy/image:listener
go_notices=/usr/share/doc/legion/THIRD_PARTY_NOTICES
web_notices=/srv/dispatch-web/THIRD_PARTY_NOTICES.txt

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
printf '%s\n' "$*" >>"$DOCKER_LOG"
case "$1 $2" in
  "image inspect")
    [ "$3" = "$DOCKER_IMAGE" ] || { echo "Error: No such image: $3" >&2; exit 1; }
    echo '[{}]'
    exit 0
    ;;
esac
if [ "$1 $2 $3" != "run --rm --entrypoint" ] || [ "$5" != "$DOCKER_IMAGE" ]; then
  echo "stand-in docker: no rule for: $*" >&2
  exit 125
fi
command=$4
shift 5
arguments=()
for argument in "$@"; do
  case $argument in
    /*) arguments+=("$DOCKER_ROOT$argument") ;;
    *) arguments+=("$argument") ;;
  esac
done
exec "$command" "${arguments[@]}"
EOF
chmod +x "$work/bin/docker"

# image_root <case> <go notices: section|plain|none> <web notices: present|none>: the image's files.
image_root() {
  local dir="$work/$1/root"
  mkdir -p "$dir$(dirname "$go_notices")" "$dir$(dirname "$web_notices")"
  case $2 in
    section)
      printf '%s\n' 'Go modules compiled into /usr/local/bin/envoy-listener' '' \
        'The plain-words rules embedded in envoy-dispatch: ce-noslop (skills/ce-noslop)' \
        'MIT License' 'Copyright the authors' 'Permission is hereby granted' 'free of charge' \
        'a line past the section' >"$dir$go_notices"
      ;;
    plain) printf '%s\n' 'Go modules compiled into /usr/local/bin/envoy-listener' 'MIT License' >"$dir$go_notices" ;;
    none) ;;
  esac
  case $3 in
    present) printf '%s\n' 'npm packages inlined into the Dispatch web app' >"$dir$web_notices" ;;
    none) ;;
  esac
  echo "$dir"
}

# run <case> <image root> <argument>...: the script, from $work, with the stand-in docker.
run() {
  local case=$1 dir=$2
  shift 2
  rm -f "$work/$case.log"
  set +e
  (cd "$work" && env PATH="$work/bin:$PATH" DOCKER_LOG="$work/$case.log" DOCKER_IMAGE="$image" \
    DOCKER_ROOT="$dir" bash "$script" "$@") >"$work/$case.out" 2>"$work/$case.err"
  status=$?
  set -e
  out=$(<"$work/$case.out")
  err=$(<"$work/$case.err")
  calls=$(cat "$work/$case.log" 2>/dev/null || true)
}

echo "case 1: both notices files, and Go notices with a ce-noslop section"
run passing "$(image_root passing section present)" "$image"
check "exits 0" "$(is "$status" 0)" "exit $status, stderr $err"
check "runs the base step's docker commands: ls -l of each notices file, then grep -F -A 4 'ce-noslop' of the Go notices" \
  "$(is "$calls" "$(printf '%s\n' "image inspect $image" \
    "run --rm --entrypoint ls $image -l $go_notices" \
    "run --rm --entrypoint ls $image -l $web_notices" \
    "run --rm --entrypoint grep $image -F -A 4 ce-noslop $go_notices")")" \
  "docker got: $(tr '\n' ';' <<<"$calls")"
check "lists the Go notices" "$(holds "$out" "$go_notices")" "stdout $out"
check "lists the web notices" "$(holds "$out" "$web_notices")" "stdout $out"
check "prints the line naming ce-noslop and the four lines after it" \
  "$(holds "$out" "$(printf '%s\n' 'The plain-words rules embedded in envoy-dispatch: ce-noslop (skills/ce-noslop)' \
    'MIT License' 'Copyright the authors' 'Permission is hereby granted' 'free of charge')")" "stdout $out"
check "prints no line past those four" "$(is "$(holds "$out" 'a line past the section')" false)" "stdout $out"

echo "case 2: the image lacks the web notices"
run no-web "$(image_root no-web section none)" "$image"
check "exits 1" "$(is "$status" 1)" "exit $status"
check "names the missing web notices file" \
  "$(holds "$err" "smoke-image-notices.sh: the image $image lacks the notices file $web_notices (ls -l exited 2)")" "stderr $err"
check "does not name the Go notices, which the image holds" "$(is "$(holds "$err" "lacks the notices file $go_notices")" false)" "stderr $err"
check "runs no grep" "$(is "$(holds "$calls" "--entrypoint grep")" false)" "docker got: $(tr '\n' ';' <<<"$calls")"

echo "case 3: the image lacks the Go notices"
run no-go "$(image_root no-go none present)" "$image"
check "exits 1" "$(is "$status" 1)" "exit $status"
check "names the missing Go notices file" \
  "$(holds "$err" "smoke-image-notices.sh: the image $image lacks the notices file $go_notices (ls -l exited 2)")" "stderr $err"
check "still lists the web notices" "$(holds "$calls" "run --rm --entrypoint ls $image -l $web_notices")" "docker got: $(tr '\n' ';' <<<"$calls")"
check "runs no grep" "$(is "$(holds "$calls" "--entrypoint grep")" false)" "docker got: $(tr '\n' ';' <<<"$calls")"

echo "case 4: Go notices in which no line names ce-noslop"
run no-noslop "$(image_root no-noslop plain present)" "$image"
check "exits 1" "$(is "$status" 1)" "exit $status"
check "names ce-noslop and the Go notices file" \
  "$(holds "$err" "smoke-image-notices.sh: no line of $go_notices in the image $image names ce-noslop (grep -F exited 1)")" "stderr $err"
check "ran the grep" "$(holds "$calls" "run --rm --entrypoint grep $image -F -A 4 ce-noslop $go_notices")" "docker got: $(tr '\n' ';' <<<"$calls")"

echo "case 5: an image that is not in Docker"
run absent "$(image_root absent section present)" legion-built/packages/envoy/image:absent
check "exits 1" "$(is "$status" 1)" "exit $status"
check "names the image and the loader that loads it" \
  "$(holds "$err" "smoke-image-notices.sh: the image legion-built/packages/envoy/image:absent is not in this machine's Docker: //packages/envoy/image:listener_built_load loads it")" "stderr $err"
check "runs no container" "$(is "$(holds "$calls" "run ")" false)" "docker got: $(tr '\n' ';' <<<"$calls")"

echo "case 6: no argument, and an empty one"
run bare "$work"
check "no argument exits 2" "$(is "$status" 2)" "exit $status"
check "no argument prints the usage" "$(holds "$err" "usage: smoke-image-notices.sh <image>")" "stderr $err"
check "no argument runs no docker" "$(is "$calls" "")" "docker got: $(tr '\n' ';' <<<"$calls")"
run empty "$work" ""
check "an empty argument exits 2" "$(is "$status" 2)" "exit $status"
check "an empty argument runs no docker" "$(is "$calls" "")" "docker got: $(tr '\n' ';' <<<"$calls")"

if [ "$failed" -eq 0 ]; then
  echo "smoke-image-notices.test.sh: passed"
else
  echo "smoke-image-notices.test.sh: failed ($failed of $((passed + failed)))"
  exit 1
fi
