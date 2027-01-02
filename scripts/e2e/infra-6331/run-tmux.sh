#!/usr/bin/env bash
# run-tmux.sh <HEAD> <results dir> [name ...]
# Submits the tmux role-profile proof at HEAD as parallel build Jobs: the positive run and each
# negative control that c-repo-roles, c-skills-per-role and c-start-text-and-ask-tool use.
# With names, submits only those (positive, or a control name). Each Job's result is
# <results dir>/<name>.{exit,log,stdout,artifacts.tar.gz}.
set -euo pipefail
. "$(dirname "$0")/lib.sh"
HEAD=${1:-}
require_head "$HEAD"
res=${2:?give a results directory}
shift 2
controls=(
  unread-role-file role-file-first precedence-reversed legion-role-file-omitted legion-tester-launch-omitted
  guidance-in-generic-prompt replace-keeps-role-text replace-drops-the-shared-parts
  replace-drops-the-architect-operations-part overlay-differs unread-controller-skills
  skill-without-reference unfiltered-community-skills
)
names=("$@")
[ ${#names[@]} -gt 0 ] || names=(positive "${controls[@]}")
mkdir -p "$res"
for name in "${names[@]}"; do
  if [ "$name" = positive ]; then
    args=''
  else
    args="--control $name"
  fi
  submit_job "$HEAD" "tmux-$name" "$res" "bash /work/tmp/drivers/job-tmux.sh tmux-$name $args" \
    --omp --mem "${INFRA6331_TMUX_MEM:-16Gi}" --deadline 14400 --expect-secs 9000 &
  sleep 2
done
wait
for name in "${names[@]}"; do
  printf '%-48s legion-remote-test exit %s\n' "tmux-$name" "$(cat "$res/tmux-$name.exit")"
done
