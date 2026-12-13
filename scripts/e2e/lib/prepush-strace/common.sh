# shellcheck shell=bash
# What prepush-strace-experiment.sh and prepush-strace-control.sh share
# (scripts/e2e/docs/prepush-strace-helpers.md). Sourced, never run. The caller sets root, evidence,
# ps_lib, ps_kind, ps_timeout and ps_outcome, sources lib/run-verdict.sh and lib/print-log.sh, and
# traps EXIT to ps_cleanup.

ps_tag=refs/tags/preserve/INFRA-8089/base-strace-recorder-r5
ps_case=TestPushStepTrustsNoUnlistedDestination/jj_git_push/a_served_repository_the_role_lists_itself
ps_pattern='^TestPushStepTrustsNoUnlistedDestination$/^jj_git_push$/^a_served_repository_the_role_lists_itself$'
ps_work=''
ps_base_dir=''
ps_stage=setup
ps_stage_started=$SECONDS
ps_started=$SECONDS

ps_fail() {
  printf 'FAIL %s: %s\n' "$ps_stage" "$*" >&2
  exit 1
}

ps_begin() {
  ps_stage=$1
  ps_stage_started=$SECONDS
  printf '== %s\n' "$ps_stage"
}

ps_end() { printf 'ok %s (%ss)\n' "$ps_stage" "$((SECONDS - ps_stage_started))"; }

# ps_cleanup removes BASE_DIR's worktree and the scratch, keeps the evidence, and prints the
# run's last line through lib/run-verdict.sh.
ps_cleanup() {
  local status=$1
  trap - EXIT
  if [ -n "$ps_base_dir" ] && [ -d "$ps_base_dir" ]; then
    git -C "$root" worktree remove --force "$ps_base_dir" || status=1
  fi
  if [ -n "$ps_work" ]; then rm -rf -- "$ps_work"; fi
  local failed="prepush strace $ps_kind: FAIL at $ps_stage after $((SECONDS - ps_started))s (evidence: $evidence)"
  if [ "$ps_kind" = experiment ]; then failed="$failed; the stop gate holds Stage 2 back"; fi
  run_verdict "$status" \
    "prepush strace $ps_kind: PASS in $((SECONDS - ps_started))s: $ps_outcome (evidence: $evidence)" \
    "$failed"
}

# ps_setup readies everything both stages run before their first test: it checks the tools,
# fetches the preserve tag by name and refuses a BASE that is more than HEAD with the recorder
# correction taken out, builds each arm's recorder with its own tree's install.sh, compiles the
# three helpers with this runner's gcc, writes the control-only overlay of prepushCheck and fixes
# the environment every go test runs with.
ps_setup() {
  ps_begin prerequisites
  local tool
  for tool in go git jj gcc ldd python3 jq sha256sum curl tar xz patch make install timeout; do
    command -v "$tool" >/dev/null || ps_fail "missing facility: $tool is not on PATH"
  done
  [ "$(uname -s)" = Linux ] || ps_fail "missing facility: this runs on Linux's native ptrace and seccomp, not $(uname -s)"
  [ ! -e "$evidence/recorders" ] || ps_fail "$evidence holds an earlier run's evidence; give a fresh directory, and never retry identical inputs"
  ps_work=$(mktemp -d "${TMPDIR:-/tmp}/prepush-strace.XXXXXXXX")
  ps_work=$(cd "$ps_work" && pwd -P)
  mkdir "$evidence/recorders" "$evidence/native" "$evidence/native/records" "$evidence/arms" "$evidence/runs" "$ps_work/tmp"
  ps_head=$(git -C "$root" rev-parse HEAD) || ps_fail 'could not read HEAD'
  printf 'HEAD=%s\nGITHUB_SHA=%s\nGITHUB_REF=%s\nGITHUB_RUN_ID=%s\nGITHUB_RUN_ATTEMPT=%s\nBASE_TAG=%s\n' \
    "$ps_head" "${GITHUB_SHA:-}" "${GITHUB_REF:-}" "${GITHUB_RUN_ID:-}" "${GITHUB_RUN_ATTEMPT:-}" "$ps_tag" >"$evidence/revisions.env"
  ps_end

  ps_begin base
  git -C "$root" fetch --no-tags --depth=1 origin "$ps_tag" >"$evidence/base-fetch.log" 2>&1 ||
    ps_fail "could not fetch $ps_tag from origin by name (base-fetch.log)"
  ps_base=$(git -C "$root" rev-parse --verify "FETCH_HEAD^{commit}") || ps_fail "$ps_tag names no commit"
  git -C "$root" diff --no-ext-diff --no-renames "$ps_base" "$ps_head" >"$evidence/base-to-head.diff"
  local recipe=.github/actions/install-strace file
  git -C "$root" diff --name-only --no-renames "$ps_base" "$ps_head" >"$ps_work/base-names" ||
    ps_fail 'could not list what git diff BASE HEAD changes'
  printf '%s\n' "$recipe/install.sh" "$recipe/next-event.patch" "$recipe/source.json" |
    cmp -s - "$ps_work/base-names" ||
    ps_fail "git diff BASE HEAD changes $(paste -sd' ' "$ps_work/base-names"), not just the recorder correction's three recipe files"
  [ -z "$(git -C "$root" ls-tree --name-only "$ps_base" "$recipe/next-event.patch")" ] ||
    ps_fail 'BASE still holds next-event.patch'
  for file in install.sh source.json; do
    git -C "$root" show "$ps_head:$recipe/$file" >"$ps_work/head-$file" &&
      git -C "$root" show "$ps_base:$recipe/$file" >"$ps_work/base-$file" ||
      ps_fail "could not read $recipe/$file at HEAD and BASE"
    awk '!/next[-_]event/' "$ps_work/head-$file" >"$ps_work/removed-$file"
    ! cmp -s "$ps_work/removed-$file" "$ps_work/head-$file" && cmp -s "$ps_work/removed-$file" "$ps_work/base-$file" ||
      ps_fail "BASE's $file is not HEAD's with exactly its lines that name next-event taken out"
  done
  jq -e . "$ps_work/base-source.json" >/dev/null || ps_fail "BASE's source.json is no JSON"
  echo 'git diff BASE HEAD is exactly the recorder correction: next-event.patch, its source.json hash, its place in the inputs hash and its apply step'
  git -C "$root" worktree add --detach "$ps_work/base" "$ps_base" >"$evidence/base-worktree.log" 2>&1 ||
    ps_fail 'could not make the worktree of BASE (base-worktree.log)'
  ps_base_dir=$ps_work/base
  printf 'BASE=%s\nBASE_DIR=%s\n' "$ps_base" "$ps_base_dir" >>"$evidence/revisions.env"
  ps_end

  ps_begin recorders
  ps_install corrected "$root"
  ps_install base "$ps_base_dir"
  [ "$ps_corrected_hash" != "$ps_base_hash" ] || ps_fail 'the base and corrected recorders are one binary'
  cmp -s "$evidence/recorders/corrected/install-identity.json" "$evidence/recorders/base/install-identity.json" &&
    ps_fail 'the base and corrected recorders have one install identity'
  ps_end

  ps_begin helpers
  gcc --version >"$evidence/native/gcc-version.txt"
  local name
  for name in launcher supervisor disposable; do
    printf 'gcc -std=c11 -Wall -Wextra -Werror -O2 -o %q %q\n' "$evidence/native/$name" "$ps_lib/$name.c" >>"$evidence/native/build.commands"
    gcc -std=c11 -Wall -Wextra -Werror -O2 -o "$evidence/native/$name" "$ps_lib/$name.c" >"$evidence/native/$name.build.log" 2>&1 ||
      ps_fail "gcc could not build $name.c ($name.build.log)"
  done
  (cd "$evidence/native" && sha256sum launcher supervisor disposable >sha256.txt)
  printf 'bash %q %q %q %q\n' "$ps_lib/overlay.sh" "$root" "$evidence/native/disposable" "$evidence/overlay" >"$evidence/overlay.command"
  bash "$ps_lib/overlay.sh" "$root" "$evidence/native/disposable" "$evidence/overlay" ||
    ps_fail 'could not write the control-only overlay of prepushCheck'
  ps_overlay=$evidence/overlay/overlay.json
  diff -u "$evidence/overlay/original.go.txt" "$evidence/overlay/prepush_kit_test.go" >"$evidence/overlay/prepushCheck.diff" || :
  ps_environment=("HOME=$HOME" "PATH=$PATH" "TMPDIR=$ps_work/tmp" "GOTOOLCHAIN=$(go env GOTOOLCHAIN)"
    "GOCACHE=$(go env GOCACHE)" "GOMODCACHE=$(go env GOMODCACHE)" "GOPROXY=$(go env GOPROXY)" "LC_ALL=C")
  if [ -n "${GITHUB_ACTIONS:-}" ]; then ps_environment+=("GITHUB_ACTIONS=$GITHUB_ACTIONS"); fi
  printf '%s\n' "${ps_environment[@]}" >"$evidence/test-environment.env"
  go version >"$evidence/go-version.txt"
  jj --version >"$evidence/jj-version.txt"
  ps_end
}

# ps_install ARM TREE builds ARM's recorder with TREE's own install.sh into the evidence and holds
# its two lines of standard output to the binary it built. Then it holds the reuse the hosted
# action relies on: a second run reuses the build unchanged, --check accepts it, and --check
# refuses a copy whose binary gained one byte.
ps_install() {
  local arm=$1 tree=$2 dest=$evidence/recorders/$1 hash
  printf 'bash %q %q\n' "$tree/.github/actions/install-strace/install.sh" "$dest" >"$evidence/recorders/$arm.command"
  bash "$tree/.github/actions/install-strace/install.sh" "$dest" >"$evidence/recorders/$arm.stdout" 2>"$evidence/recorders/$arm.log" ||
    ps_fail "the $arm arm's install.sh failed (recorders/$arm.log)"
  hash=$(sha256sum "$dest/bin/strace") || ps_fail "the $arm arm's install.sh built no bin/strace"
  hash=${hash%% *}
  printf 'LEGION_PREPUSH_STRACE=%s\nLEGION_PREPUSH_STRACE_SHA256=%s\n' "$dest/bin/strace" "$hash" | cmp -s - "$evidence/recorders/$arm.stdout" ||
    ps_fail "the $arm arm's install.sh printed other lines than its binary's path and SHA-256 (recorders/$arm.stdout)"
  [ -f "$dest/install-identity.json" ] || ps_fail "the $arm arm's install.sh wrote no install-identity.json"
  "$dest/bin/strace" -V >"$evidence/recorders/$arm.version" 2>&1 || ps_fail "the $arm arm's strace -V failed"
  local installer=$tree/.github/actions/install-strace/install.sh before tampered=$ps_work/tampered-$arm
  before=$(stat -c '%d:%i:%s:%Y' "$dest/bin/strace")
  bash "$installer" "$dest" >"$evidence/recorders/$arm.reuse.stdout" 2>"$evidence/recorders/$arm.reuse.log" ||
    ps_fail "the $arm arm's second install.sh run failed (recorders/$arm.reuse.log)"
  cmp -s "$evidence/recorders/$arm.stdout" "$evidence/recorders/$arm.reuse.stdout" &&
    grep -q 'matches its install-identity.json' "$evidence/recorders/$arm.reuse.log" &&
    [ "$(stat -c '%d:%i:%s:%Y' "$dest/bin/strace")" = "$before" ] ||
    ps_fail "the $arm arm's second install.sh run did not reuse its build unchanged (recorders/$arm.reuse.log)"
  bash "$installer" --check "$dest" >"$evidence/recorders/$arm.check.stdout" 2>"$evidence/recorders/$arm.check.log" &&
    cmp -s "$evidence/recorders/$arm.stdout" "$evidence/recorders/$arm.check.stdout" ||
    ps_fail "the $arm arm's install.sh --check did not accept its build (recorders/$arm.check.log)"
  cp -a "$dest" "$tampered"
  printf '\0' >>"$tampered/bin/strace"
  if bash "$installer" --check "$tampered" >/dev/null 2>"$evidence/recorders/$arm.tampered.log"; then
    ps_fail "the $arm arm's install.sh --check accepted a binary that gained one byte"
  fi
  rm -rf -- "$tampered"
  printf '%s  %s\n' "$hash" "$arm" >>"$evidence/recorders/sha256.txt"
  printf 'the %s recorder: %s, sha256 %s\n' "$arm" "$dest/bin/strace" "$hash"
  if [ "$arm" = corrected ]; then
    ps_corrected=$dest/bin/strace ps_corrected_hash=$hash
  else
    ps_base_recorder=$dest/bin/strace ps_base_hash=$hash
  fi
}

# ps_arm NAME INNER MODE makes the arm directory the launcher reads: its own copies of the
# launcher and the supervisor, the arm's inner recorder, the corrected recorder as the outer one,
# and fault or nofault.
ps_arm() {
  local arm=$evidence/arms/$1
  mkdir "$arm"
  cp "$evidence/native/launcher" "$evidence/native/supervisor" "$arm/"
  ln -s "$2" "$arm/inner"
  ln -s "$ps_corrected" "$arm/outer"
  printf '%s\n' "$3" >"$arm/mode"
}

# ps_freeze writes the SHA-256 of every input the runs share, before the first run; the caller
# checks it again after the last.
ps_freeze() {
  local inputs=("$ps_overlay" "$evidence/overlay/prepush_kit_test.go" "$evidence/test-environment.env"
    "$evidence/native/launcher" "$evidence/native/supervisor" "$evidence/native/disposable"
    "$ps_corrected" "$ps_base_recorder") arm
  for arm in "$evidence/arms"/*; do inputs+=("$arm/launcher" "$arm/supervisor" "$arm/inner" "$arm/outer" "$arm/mode"); done
  sha256sum "${inputs[@]}" >"$evidence/frozen.sha256"
  for arm in "$evidence/arms"/*; do
    printf '%s inner=%s outer=%s mode=%s\n' "${arm##*/}" "$(readlink "$arm/inner")" "$(readlink "$arm/outer")" "$(cat "$arm/mode")"
  done >"$evidence/arms.txt"
}

# ps_go NAME RECORDER PATTERN [OVERLAY] runs one go test of the leak guard's package from
# packages/daemon in the frozen environment, with LEGION_PREPUSH_STRACE=RECORDER, and keeps the
# command, its native -json stream, its standard error, its exit status and its time under
# runs/NAME. It classifies nothing.
ps_go() {
  local name=$1 recorder=$2 pattern=$3 overlay=${4:-} run=$evidence/runs/$1 start status=0
  local command=(go test -json -count=1 -timeout "$ps_timeout")
  if [ -n "$overlay" ]; then command+=(-overlay "$overlay"); fi
  command+=(-run "$pattern" ./internal/leakguard)
  mkdir "$run"
  {
    printf 'cd %q && env -i' "$root/packages/daemon"
    printf ' %q' "${ps_environment[@]}" "LEGION_PREPUSH_STRACE=$recorder" "${command[@]}"
    printf '\n'
  } >"$run/command"
  printf '== run %s: %s\n' "$name" "$(cat "$run/command")"
  start=$SECONDS
  (cd "$root/packages/daemon" && env -i "${ps_environment[@]}" "LEGION_PREPUSH_STRACE=$recorder" "${command[@]}") \
    >"$run/events.jsonl" 2>"$run/stderr.log" || status=$?
  printf '%s\n' "$status" >"$run/exit"
  printf '%s\n' "$((SECONDS - start))" >"$run/seconds"
  jq -j 'select(.Output != null) | .Output' "$run/events.jsonl" >"$run/output.log" 2>"$run/output.jq.log" || :
  print_log "$run/output.log"
  print_log "$run/stderr.log"
  printf 'run %s: go test exited %s after %ss\n' "$name" "$status" "$((SECONDS - start))"
}

# ps_collect NAME ARM moves under runs/NAME the launch directories ARM's launcher made and the
# helper's wait statuses, so each run's evidence is its own.
ps_collect() {
  local run=$evidence/runs/$1 arm=$evidence/arms/$2 item
  mkdir "$run/launches" "$run/helper"
  for item in "$arm"/launch.* "$evidence/native/records"/*.status; do
    [ -e "$item" ] || continue
    case $item in
      */launch.*) mv "$item" "$run/launches/" ;;
      *) mv "$item" "$run/helper/" ;;
    esac
  done
}
