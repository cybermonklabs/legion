#!/usr/bin/env bash
# Acceptance of cybermonklabs/legion#11088 (INFRA-3663, PR B) on real nats-server processes. It
# builds envoy-listener at this checkout (stream generation 6), two generation-7 variants of it
# (testdata/accept-prb/g7-superset.patch adds notifications.envoy.github_rate.>,
# g7-narrower.patch drops notifications.ghostwispr.>), and main's before PR B at $RT_SECOND_ROOT
# (generation 5), then runs testdata/accept-prb against three-member clusters of
# $RT_INPUTS/nats-server. Run it with agent-infra's legion-remote-test: --script with
# --second-ref <main> and --input nats-server=<staged binary>. The first argument names the
# nats-server build; the rest go to accept-prb (for example -run S3).
set -euo pipefail
label=${1:?the nats-server build is named first}
shift
: "${RT_INPUTS:?the staged nats-server is required}"
: "${RT_SECOND_ROOT:?the checkout before PR B is required}"
root=$(git rev-parse --show-toplevel)
fixture="$root/packages/envoy/internal/bus/testdata/accept-prb"
work=$(mktemp -d)
bin="$work/bin"
src=$(mktemp -d "$root/packages/envoy/internal/bus/accept-prb.XXXXXX")
cleanup() {
  for variant in g7-superset g7-narrower; do
    git -C "$root" worktree remove --force "$work/src-$variant" 2>/dev/null || true
  done
  rm -rf -- "$src"
}
trap cleanup EXIT
mkdir -p "$bin"
install -m 0755 "$RT_INPUTS/nats-server" "$bin/nats-server"
sha256sum "$bin/nats-server"
git -C "$root" log -1 --format='this build at %H'
git -C "$RT_SECOND_ROOT" log -1 --format='main build at %H'
cp "$fixture/main.go" "$src/main.go"
(cd "$root/packages/envoy" && go build -o "$bin/accept" "$src/main.go")
(cd "$root/packages/envoy" && go build -o "$bin/listener-g6" ./cmd/listener)
for variant in g7-superset g7-narrower; do
  git -C "$root" worktree add --detach "$work/src-$variant" HEAD >/dev/null
  git -C "$work/src-$variant" apply "$fixture/$variant.patch"
  (cd "$work/src-$variant/packages/envoy" && go build -o "$bin/listener-$variant" ./cmd/listener)
done
(cd "$RT_SECOND_ROOT/packages/envoy" && go build -o "$bin/listener-main" ./cmd/listener)
rc=0
"$bin/accept" -nats-server "$bin/nats-server" -nats-label "$label" \
  -g6 "$bin/listener-g6" -g7-superset "$bin/listener-g7-superset" -g7-narrower "$bin/listener-g7-narrower" \
  -main "$bin/listener-main" -work "$work/run" "$@" || rc=$?
# Every member's and listener's log, under legion-remote-test's --artifacts /work/accept-out.
if [[ -d /work/accept-out && -w /work/accept-out ]]; then
  (cd "$work/run" && find . -name '*.log' -exec cp --parents {} /work/accept-out/ \;)
fi
exit "$rc"
