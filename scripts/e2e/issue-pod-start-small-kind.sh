#!/usr/bin/env bash
# legion: tool - measures a small repository's issue pod start at a commit and at its merge base with main, for a person or an agent who changes workspace-init and runs it by hand
# The issue-pod start proof of issue-pod-start-kind.sh on a small repository, tmux/tmux (master):
# the same two arms, base and then head, on one runner, each a throwaway kind cluster with two
# issue pods under gVisor, and the same reads of each arm's second pod, with the verdict that the
# head's workspace-init run is at most the base's plus 10 s, the before-merge reading of "a pod of a
# small repository starts no slower". It runs issue-pod-start-kind.sh --small, whose header says
# what the run needs, reads and keeps.
#
# Run it from a checkout on an amd64 (x86_64) Linux host whose HEAD is pushed to
# cybermonklabs/legion, as
#   bash scripts/e2e/issue-pod-start-small-kind.sh
# with what issue-pod-start-kind.sh needs, by hand, by a person or an agent, from a checkout of a
# pushed commit whose worker image worker-image.yaml has published.
# ISSUE_POD_START_SMALL_EVIDENCE_DIR (default a fresh /tmp directory, kept and printed) keeps its
# transcript and each arm's evidence.
set -euo pipefail

exec bash "$(cd "$(dirname "$0")" && pwd)/issue-pod-start-kind.sh" --small
