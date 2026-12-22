#!/usr/bin/env bash
# The history cells of results-many-heads.sh alone (scripts/e2e/docs/results-many-heads.md, "The
# history cells" and "The cold-read cells"): every cell whose id starts c9, beside the cells each is
# judged against, which RESULTS_MANY_HEADS_CELLS chooses. They prove that the default results read
# and Delivery read a pull request's whole history where GitHub lists its newest 250 commits alone,
# inside the client's 60 s bound at a measured history latency, with each not-known answer's cause
# written on its own request, beside the prior build, which counts the cut list whole; and that a
# cold read of a large issue at production's latency, on GitHub and on the database, ends 10 s
# inside that bound, beside the prior build's, which does not. It takes every input of
# results-many-heads.sh but RESULTS_MANY_HEADS_CELLS, which it sets:
#
#   DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     [RESULTS_MANY_HEADS_BASELINE=<commit>] [RESULTS_MANY_HEADS_PRIOR=<commit>] \
#     [RESULTS_MANY_HEADS_EVIDENCE_DIR=<dir>] [RESULTS_MANY_HEADS_CACHE_DIR=<dir>] \
#     bash scripts/e2e/results-many-heads-history.sh
#
# It prints and exits as results-many-heads.sh does.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export RESULTS_MANY_HEADS_CELLS='c9m-access-token-*,c9m-installation-*'
exec bash "$root/scripts/e2e/results-many-heads.sh"
