#!/usr/bin/env bash
set -euo pipefail

fail() {
  printf '%s\n' "$*" >&2
  exit 1
}

check=${WORKSPACE_CHECK:?WORKSPACE_CHECK is required}
case $check in
  v-pod-workspace)
    required='assigned-worktrees isolated-files shared-attach refused-checkout drop-workspace drop-place-key issue-directory swap-revisions fallback earlier-init shared-only tmux-only stop-peer-after-refusal'
    ;;
  v-own-worktree | v-own-worktree-combined)
    required='concurrent-shared background-attach branch-file-preserved separate-worktree separate-pod git-trace index-read-only force-new-copy wait-turn wait-background reset-branch ignore-separate-worktree ignore-separate-pod launcher-checkout sandbox-status index-build index-incomplete index-unreadable'
    ;;
  v-parallel)
    required='concurrent-distinct-worktrees shared-workspace-preserved separate-pod separate-pod-sign-in separate-pod-recovery sibling-remains-in-issue-pod share-worktree-directory reset-shared-workspace ignore-separate-pod'
    ;;
  *) fail "Unknown workspace check $check" ;;
esac

[[ $(git rev-parse HEAD) == "${GITHUB_SHA:?GITHUB_SHA is required}" ]] ||
  fail "$check checked out a different commit from $GITHUB_SHA"

judge_installed() {
  local evidence=${KIND_DIR:?KIND_DIR is required}
  printf 'Shared kind job: %s\n' "${KIND_JOB_RESULT:?KIND_JOB_RESULT is required}"
  [[ ${KIND_DOWNLOAD_OUTCOME:?KIND_DOWNLOAD_OUTCOME is required} == success ]] ||
    fail "$check could not download the shared kind evidence (download result: $KIND_DOWNLOAD_OUTCOME)"
  if [[ -f $evidence/status.txt ]]; then
    cat "$evidence/status.txt"
  fi
  if [[ ! ${LEGION_E2E_IMAGE:-} =~ @sha256:[a-f0-9]{64}$ ]] ||
    ! cmp -s "$evidence/input.txt" <(printf 'checkout=%s\nimage=%s\nearlier_image=%s\n' \
      "$GITHUB_SHA" "$LEGION_E2E_IMAGE" "${FIRST_MESSAGE_POD_EARLIER_INIT_IMAGE:-}"); then
    fail "$check has no installed evidence for commit $GITHUB_SHA and its exact worker image"
  fi
  [[ -f $evidence/workspace-verdicts.tsv ]] ||
    fail "$check has no workspace-verdicts.tsv from the kind runner"

  local status=0
  awk -F '\t' -v check="$check" -v required="$required" '
    BEGIN {
      count = split(required, ids, " ")
      for (i = 1; i <= count; i++) expected[ids[i]] = 1
    }
    $1 == check {
      if (!($2 in expected)) {
        print check, $2, "unexpected installed case"
        failed = 1
      } else if (++seen[$2] > 1) {
        print check, $2, "duplicate installed verdict"
        failed = 1
      } else if (NF != 4 || ($4 == "" && $3 != "PASS")) {
        print check, $2, "malformed installed verdict"
        failed = 1
      } else {
        print $0
        if ($3 != "PASS") failed = 1
      }
    }
    END {
      for (i = 1; i <= count; i++) {
        if (!(ids[i] in seen)) {
          print check, ids[i], "missing installed verdict"
          failed = 1
        }
      }
      exit failed
    }
  ' "$evidence/workspace-verdicts.tsv" || status=$?

  if ! grep -Fxq '=== RUN   TestFirstMessageInIssuePod' "$evidence/proof.log" ||
     ! grep -Eq '^--- (PASS|FAIL): TestFirstMessageInIssuePod \(' "$evidence/proof.log"; then
    fail "$check has no completed, non-skipped TestFirstMessageInIssuePod in the shared kind log"
  fi
  return "$status"
}

run_bazel() {
  local source_dir=tests/census/infra-3570
  local evidence=${WORKSPACE_CHECK_EVIDENCE:?WORKSPACE_CHECK_EVIDENCE is required}
  local driver=${RUNNER_TEMP:?RUNNER_TEMP is required}/workspace-proof-driver
  local map_head=${CHECK_PROOFS_MAP_HEAD:?CHECK_PROOFS_MAP_HEAD is required}
  local driver_head=${CHECK_PROOFS_DRIVER_HEAD:?CHECK_PROOFS_DRIVER_HEAD is required}
  local source="$evidence/source.tsv" selected="$evidence/$check.tsv"
  local expected actual patch_path
  [[ $(git -C "$driver" rev-parse HEAD) == "$driver_head" ]] || fail "Bazel proof driver is at the wrong commit"
  mkdir -p "$evidence"

  git fetch --no-tags --no-write-fetch-head --depth=1 --filter=blob:none origin "$map_head"
  git show "$map_head:$source_dir/$check.tsv" > "$source"
  awk -F '\t' -v OFS='\t' -v check="$check" '
    NR == 1 { print; next }
    $2 != "bazel" || $4 == "TestFirstMessageInIssuePod" { next }
    check == "v-pod-workspace" && $6 == "control" && $7 == "4" {
      $3 = "//packages/daemon/internal/daemon:daemon_test_shard_36"
      $4 = "TestNativeTaskLaunchUsesSeparateWorkingCopies"
      $5 = "-"
    }
    check == "v-pod-workspace" && $3 == "//packages/daemon/internal/runtime/sandbox:sandbox_test_shard_3" &&
      $4 == "TestSandboxSendsWorktreeOnlyToTheCapableRoleInTheKeptPod" {
      $3 = "//packages/daemon/internal/runtime/sandbox:sandbox_task_worktree_test"
    }
    check != "v-parallel" || $6 == "treatment" || $7 ~ /^[1-4]$/ { print }
  ' "$source" > "$selected"

  while IFS= read -r patch_path; do
    mkdir -p "$evidence/$(dirname "$patch_path")"
    git show "$map_head:$patch_path" > "$evidence/$patch_path"
  done < <(awk -F '\t' 'NR > 1 && $6 == "control" { print $8 }' "$selected" | sort -u)

  expected=$(awk -F '\t' 'NR > 1 { print $3 }' "$selected" | sort -u)
  [[ -n $expected ]] || fail "$check has no Bazel labels in the pinned proof map"
  actual=$(bazel query --lockfile_mode=error --output=label "kind(\".*_test rule$\", set(${expected//$'\n'/ }))" | sort -u)
  if [[ $actual != "$expected" ]]; then
    printf 'Expected test labels:\n%s\nResolved test labels:\n%s\n' "$expected" "$actual" >&2
    fail "$check cannot use the pinned targets at $GITHUB_SHA"
  fi
  printf '%s\n' "$actual" > "$evidence/bazel-targets.txt"

  CHECK_PROOFS_BAZEL_FLAGS="--jobs=4 --repo_env=LEGION_BASE_SHA=${LEGION_BASE_SHA:?} --repo_env=LEGION_BASE_SNAPSHOTS=${LEGION_BASE_SNAPSHOTS:?}" \
    python3 -I -u "$driver/scripts/check-proofs/check_proofs.py" run "$check" \
    --map "$evidence" --out "$evidence" --patch-root "$evidence"
}

case ${1:-} in
  installed) judge_installed ;;
  bazel) run_bazel ;;
  *) fail 'Use installed or bazel as the workspace proof phase' ;;
esac
