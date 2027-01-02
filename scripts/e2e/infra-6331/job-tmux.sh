#!/usr/bin/env bash
# Runs in a build Job at the checkout of HEAD (the working directory is the repository root).
# job-tmux.sh <name> [role-profile-tmux.sh arguments...]
# Runs scripts/e2e/role-profile-tmux.sh of HEAD once, as the daemon launches each role under tmux,
# and keeps its evidence under /work/out/<name>.
set -uo pipefail
name=$1
shift
out=/work/out/$name
mkdir -p "$out"
{
  printf 'head=%s\n' "$(git rev-parse HEAD)"
  printf 'tree=%s\n' "$(git rev-parse 'HEAD^{tree}')"
  printf 'arguments=%s\n' "$*"
  printf 'started=%s\n' "$(date -u +%FT%TZ)"
  printf 'omp=%s %s\n' "$LEGION_TEST_OMP" "$("$LEGION_TEST_OMP" --version 2>&1 | head -n 1)"
} >"$out/inputs.txt"
# The tmux proof needs the Oh My Pi that the commit pins (legion-remote-test --omp installs it),
# the Claude Code pin that the worker image installs, and the Job's loopback PostgreSQL sidecar.
export LEGION_OMP_PATH=$LEGION_TEST_OMP
export LEGION_E2E_CLAUDE_CODE_PIN=$PWD/packages/daemon/docker/claude-code
export ROLE_PROFILE_TMUX_EVIDENCE_DIR=$out/evidence
bash scripts/e2e/role-profile-tmux.sh "$@" >"$out/command.log" 2>&1
rc=$?
printf 'ended=%s\nexit=%s\n' "$(date -u +%FT%TZ)" "$rc" >>"$out/inputs.txt"
tail -n 40 "$out/command.log"
exit "$rc"
