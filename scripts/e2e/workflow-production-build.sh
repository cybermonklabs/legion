#!/usr/bin/env bash
set -euo pipefail

[[ $# == 1 && $1 == /* ]] || exit 2
kit=$1
root=$(cd -- "$(dirname -- "$0")/../.." && pwd -P)
cd "$root"
mkdir -- "$kit"
[[ -z $(git status --porcelain --untracked-files=no) ]]

case ${WORKFLOW_PRODUCTION_BUILD_MODE:-all} in
  all|base) ;;
  *) exit 2 ;;
esac
bun_build=(bun)
if [[ -x /work/bin/rt-npm-cache ]]; then
  bun_build=(/work/bin/rt-npm-cache bun)
fi
"${bun_build[@]}" install --frozen-lockfile --ignore-scripts
bun run --cwd packages/dispatch build:contracts
bun run --cwd packages/dispatch build:web:test

go -C packages/daemon test -c -buildvcs=true -tags e2e -o "$kit/driver" ./internal/daemon
go -C packages/daemon build -buildvcs=true -o "$kit/legion" ./cmd/legion
go -C packages/envoy build -buildvcs=true -tags testhooks -o "$kit/dispatch" ./cmd/dispatch
nats_stamp_text=$(bash packages/envoy/scripts/nats-server-stamp.sh)
mapfile -t nats_stamp <<< "$nats_stamp_text"
go -C packages/envoy build "${nats_stamp[@]}" -buildvcs=true -o "$kit/listener" ./cmd/listener
go -C packages/envoy build "${nats_stamp[@]}" -buildvcs=true -o "$kit/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
[[ ${WORKFLOW_PRODUCTION_BUILD_MODE:-all} == all ]] || exit 0

for control in accept-late-report live-manager management-fence parent-approval access-bypass; do
  mkdir -- "$kit/${control//-/_}"
  patch=$root/scripts/e2e/controls/composed-workflows/$control.patch
  (
    git apply --check "$patch"
    git apply "$patch"
    trap 'git apply --reverse "$patch"' EXIT
    go -C packages/envoy build -buildvcs=true -tags testhooks -o "$kit/${control//-/_}/dispatch" ./cmd/dispatch
  )
done
