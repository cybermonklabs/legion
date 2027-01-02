# shellcheck shell=bash disable=SC2154 # root is the caller's

controller_rig_omp_binary() {
  if [ -n "${LEGION_OMP_PATH:-}" ] && [ -x "$(dirname "$LEGION_OMP_PATH")/omp.real" ] && [ "$(head -c 2 "$LEGION_OMP_PATH")" = '#!' ]; then
    LEGION_OMP_PATH="$(dirname "$LEGION_OMP_PATH")/omp.real"
    export LEGION_OMP_PATH
    say "LEGION_OMP_PATH is the agent-session wrapper; the run takes the binary beside it, $LEGION_OMP_PATH"
  fi
}

controller_rig_unset_session() {
  unset LEGION_BOOT_TOKEN_FILE LEGION_DAEMON_URL LEGION_GENERATION LEGION_ISSUE LEGION_PROJECT LEGION_ROLE \
    LEGION_STATE_DIR LEGION_TREE LEGION_WORKSPACE LEGION_WORKSPACE_RECREATED
}

controller_rig_prebuilt() {
  [ -n "$1" ] || return 0
  export LIVE_RIG_PREBUILT=$1 LEGION_E2E_LEGION_BINARY=$1/legion LEGION_E2E_PREBUILT_ENVOY=$1
  export LEGION_E2E_CHECKOUT_ROOT=$2
}

controller_rig_scratch_copy() {
  local dir=$1
  shift
  mkdir -p "$dir" &&
    tar -C "$root" --exclude=./.git --exclude=./.jj --exclude=node_modules \
      --exclude='./.codegraph' --exclude='./.codegraph-worktree-*' -cf - "${@:-.}" | tar -C "$dir" -xf -
}

# controller_rig_control [--fixture] SLUG CONTROL EVIDENCE EVIDENCE_VAR MUTATE TEST SCRIPT [ARG...]
# Runs one negative control: SCRIPT, with ARGs, of the checkout changed by `MUTATE SOURCE DIFF CONTROL`, must
# fail at its proof, with TEST's own FAIL line, and tear down cleanly. Without --fixture the change is laid over
# a scratch copy; with it, the checkout's HEAD must be that change, exactly, over HEAD^. A change that cannot be
# applied ends the control with exit 2 (UNKNOWN), not 1. See docs/lib/controller-rig.md.
controller_rig_control() {
  local fixture=''
  if [ "$1" = --fixture ]; then
    fixture=1
    shift
  fi
  local slug=$1 control=$2 evidence=$3 evidence_var=$4 mutate=$5 test_name=$6 script=$7 tree revision='' why='' ceiling
  shift 7
  if [ -n "${LIVE_RIG_PREBUILT:-}" ]; then
    say 'A control must build its driver from the changed sources, not a prebuilt bundle. Unset LIVE_RIG_PREBUILT.' >&2
    exit 2
  fi
  evidence=${evidence:-$(mktemp -d "${TMPDIR:-/tmp}/$slug-$control-evidence.XXXXXXXX")}
  mkdir -p "$evidence"
  controller_rig_evidence=$(realpath "$evidence")
  if [ -e "$controller_rig_evidence/proof.log" ] || [ -e "$controller_rig_evidence/mutation.diff" ]; then
    say 'Use a new evidence directory for each control.' >&2
    exit 2
  fi
  controller_rig_kit=$(mktemp -d "${TMPDIR:-/tmp}/$slug-control.XXXXXXXX")
  trap 'rm -rf -- "$controller_rig_kit"' EXIT
  if [ -n "$fixture" ]; then
    tree=$root ceiling=(-u GIT_CEILING_DIRECTORIES)
    why=$(controller_rig_fixture "$mutate" "$control") || {
      printf '%s\n' "$why" >&2
      say "control could not be applied: the checkout's HEAD is not exactly the $control change over HEAD^, so the control ran nothing (evidence: $controller_rig_evidence)" >&2
      exit 2
    }
    printf '%s\n' "$why" >"$controller_rig_evidence/fixture.txt"
    why=''
  else
    tree=$controller_rig_kit/source ceiling=(GIT_CEILING_DIRECTORIES="$controller_rig_kit")
    say "scratch sources: $tree"
    controller_rig_scratch_copy "$tree"
    if ! why=$(GIT_CEILING_DIRECTORIES="$controller_rig_kit" "$mutate" "$tree" "$controller_rig_evidence/mutation.diff" "$control" 2>&1); then
      printf '%s\n' "$why" >&2
      say "control could not be applied: $control does not apply to this checkout, so the control ran nothing (evidence: $controller_rig_evidence)" >&2
      exit 2
    fi
    why=''
    (cd "$tree" && bun install --frozen-lockfile) >"$controller_rig_evidence/install.log" 2>&1
  fi
  if [ -e "$root/.git" ]; then
    revision=$(git -C "$root" rev-parse --verify HEAD)
  fi
  controller_rig_status=0
  env -u GOWORK -u LEGION_E2E_LEGION_BINARY -u LEGION_E2E_PREBUILT_ENVOY "${ceiling[@]}" \
    LIVE_RIG_CHECKOUT_GIT="$root" LIVE_RIG_SOURCE_REVISION="${revision:-${LIVE_RIG_SOURCE_REVISION:-}}" \
    "$evidence_var=$controller_rig_evidence" \
    bash "$tree/$script" "$@" 2>&1 |
    tee "$controller_rig_evidence/control.log" || controller_rig_status=${PIPESTATUS[0]}
  if [ "$controller_rig_status" -eq 2 ]; then
    say "control refused: the run exited 2, an input it needs is missing or wrong, so the control says nothing of the proof (evidence: $controller_rig_evidence)" >&2
    exit 2
  elif [ "$controller_rig_status" -ne 1 ]; then
    why="the run exited $controller_rig_status, not 1"
  elif ! grep -q ' e2e: FAIL at proof ' "$controller_rig_evidence/control.log"; then
    why='the run failed before or after its proof'
  elif ! grep -q '^   the driver exited 1$' "$controller_rig_evidence/control.log"; then
    why='the driver did not exit 1'
  elif ! grep -Eq "^--- FAIL: $test_name \\(" "$controller_rig_evidence/proof.log"; then
    why="proof.log holds no FAIL line of $test_name"
  elif ! grep -q '^ok teardown (' "$controller_rig_evidence/control.log" ||
    grep -q "the run's sweep of its own processes failed" "$controller_rig_evidence/control.log"; then
    why='the teardown was not clean'
  fi
  if [ -n "$why" ]; then
    say "FAIL control $control: $why (evidence: $controller_rig_evidence)" >&2
    exit 1
  fi
}

# controller_rig_fixture MUTATE CONTROL: succeeds, naming the fixture, only where the checkout is a clean commit
# whose change over its parent is exactly what `MUTATE SOURCE DIFF CONTROL` makes of the parent's copies of the
# files that commit changes; the diff goes to mutation.diff in the evidence directory.
controller_rig_fixture() {
  local mutate=$1 control=$2 parent=$controller_rig_kit/parent path changed
  git -C "$root" rev-parse --verify -q HEAD^ >/dev/null || {
    echo "the checkout $root has no HEAD^"
    return 1
  }
  git -C "$root" diff --quiet HEAD -- || {
    echo "the checkout $root changes tracked files of HEAD"
    return 1
  }
  changed=$(git -C "$root" diff --name-only HEAD^ HEAD) || return 1
  [ -n "$changed" ] || {
    echo 'HEAD changes nothing over HEAD^'
    return 1
  }
  mkdir -p "$parent"
  while IFS= read -r path; do
    mkdir -p "$parent/$(dirname "$path")"
    if git -C "$root" cat-file -e "HEAD^:$path" 2>/dev/null; then
      git -C "$root" show "HEAD^:$path" >"$parent/$path" || return 1
    fi
  done <<<"$changed"
  GIT_CEILING_DIRECTORIES="$controller_rig_kit" "$mutate" "$parent" "$controller_rig_evidence/mutation.diff" "$control" || return 1
  while IFS= read -r path; do
    git -C "$root" show "HEAD:$path" | cmp -s - "$parent/$path" || {
      echo "HEAD's $path is not the parent's $path with the $control change"
      return 1
    }
  done <<<"$changed"
  [ "$(cd "$parent" && find . -type f | sed 's|^\./||' | sort)" = "$(sort <<<"$changed")" ] || {
    echo "the $control change writes files HEAD does not change"
    return 1
  }
  git -C "$root" show -s --format='fixture %H tree %T parent %P' HEAD
}
