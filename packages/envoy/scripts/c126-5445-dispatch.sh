#!/usr/bin/env bash
# C-126 at #5445 (INFRA-8446 tester): one forced run of TestADispatchStartKeepsAThreeCopyStreamsCopiesByteLimitAndIDAsItCorrectsTheStream through forced-order-c126.sh, the
# commit's own forced-order.sh with only its -list and -run patterns read from FORCED_LIST and FORCED_RUN.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)/packages/envoy"
export CGO_ENABLED=1
export FORCED_LIST='^TestADispatchStartKeepsAThreeCopyStreamsCopiesByteLimitAndIDAsItCorrectsTheStream$'
export FORCED_RUN="^TestADispatchStartKeepsAThreeCopyStreamsCopiesByteLimitAndIDAsItCorrectsTheStream\$/^no_duplicate_window\$/^the_deployment's_settings\$"
exec bash scripts/forced-order-c126.sh ./cmd/dispatch
