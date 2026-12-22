#!/usr/bin/env bash
# Run from the checkout root: the launcher queries the committed BUILD and its loaded macros.
set -euo pipefail
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/daemon-go-job-route.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
mkdir "$work/bin"
printf '#!/usr/bin/env sh\nprintf kueue.x-k8s.io/multikueue\n' > "$work/bin/kubectl"
chmod +x "$work/bin/kubectl"
if [ -n "${ROUTING_BAZEL:-}" ]; then
  # The parent Bazel server is waiting for this test; use a different output base.
  printf '#!/usr/bin/env bash\nexec %q --batch --output_base=%q "$@"\n' \
    "$TEST_SRCDIR/$ROUTING_BAZEL" "$work/bazel" > "$work/bin/bazel"
  chmod +x "$work/bin/bazel"
fi
export PATH="$work/bin:$PATH" TMPDIR="$work"
export LEGION_BUILD_JOB_SETTINGS="$work/settings.json"
printf '%s\n' '{"bucket":"example","labelDomain":"example.org","managerKubeconfig":"/example","nodeSelector":{"example":"test"},"owner":"fixture","project":"fixture"}' > "$LEGION_BUILD_JOB_SETTINGS"
name=TestThePrioritiesReadAnswersWithinItsBoundOnEveryPlan
bash scripts/e2e/daemon-go-job.sh --ref HEAD --dry-run --session fixture --session-title fixture \
  --step "packages/envoy:./internal/dispatch/api:$name" --out "$work/out"
jq -e --arg name "$name" '.steps == [{dir:"packages/envoy",packages:["./internal/dispatch/api"],tests:[$name],database:"pg_stat"}]' \
  "$work/out/config.json"
printf 'PASS: %s routes to pg_stat\n' "$name"
