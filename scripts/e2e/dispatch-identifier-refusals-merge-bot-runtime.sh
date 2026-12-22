#!/usr/bin/env bash
# Runs the merge bot's compared runtime cases twice on B's Dispatch server and twice on H's, H being
# the checkout that holds this script, then TestMergeBotRuntimeBToHComparison over those four runs
# and the existing runtime cases; its guide is
# scripts/e2e/docs/dispatch-identifier-refusals-merge-bot-runtime.md.
set -u

usage() {
  cat <<'USAGE'
usage: scripts/e2e/dispatch-identifier-refusals-merge-bot-runtime.sh
  --base-commit <40-hex> --base-root <checkout of that commit> --out <absent or empty directory>

DISPATCH_TEST_DATABASE_URL names the PostgreSQL server the runtime tests make their databases on.
USAGE
}

refuse() {
  printf 'dispatch-identifier-refusals-merge-bot-runtime: %s\n' "$*" >&2
  usage >&2
  exit 2
}

b_commit=''
b_root=''
out=''
while [ $# -gt 0 ]; do
  case $1 in
    -h | --help)
      usage
      exit 0
      ;;
    --base-commit) b_commit=${2-} ;;
    --base-root) b_root=${2-} ;;
    --out) out=${2-} ;;
    *) refuse "unknown argument: $1" ;;
  esac
  [ $# -ge 2 ] || refuse "$1 needs a value"
  shift 2
done
[[ $b_commit =~ ^[0-9a-f]{40}$ ]] || refuse "--base-commit must be B's commit in 40 lower-case hex characters"
[ -n "$b_root" ] || refuse "--base-root must name a checkout of --base-commit"
[ -n "$out" ] || refuse "--out must name the directory the runs write to"
# The comparison reads every run's files under --out, so a file an earlier run left there would
# stand for one this run failed to write.
if [ -e "$out" ] && { [ ! -d "$out" ] || [ -n "$(find "$out" -mindepth 1 -print -quit)" ]; }; then
  refuse "--out $out must be absent or an empty directory"
fi
# storetest skips every runtime test where this is empty, and a skipped run writes nothing to compare.
[ -n "${DISPATCH_TEST_DATABASE_URL:-}" ] || refuse "DISPATCH_TEST_DATABASE_URL must name the PostgreSQL server the runtime tests make their databases on"

[ "$(git -C "$b_root" rev-parse HEAD)" = "$b_commit" ] || {
  echo SECOND_ROOT_NOT_B
  exit 3
}
b_root=$(cd "$b_root" && pwd) || exit 3
mkdir -p "$out" || exit 3
out=$(cd "$out" && pwd) || exit 3
cd "$(dirname "$0")/../.." || exit 3

rc=0
bun install --frozen-lockfile >/dev/null || {
  echo BUN_INSTALL_FAILED
  exit 3
}
work=$(mktemp -d) || exit 3
trap 'rm -rf "$work"' EXIT
b_bin=$work/b-envoy-dispatch
test_bin=$work/dispatch.test
compare_bin=$work/dispatch-e2e.test
(cd "$b_root/packages/envoy" && go build -buildvcs=false -tags testhooks -ldflags "-X main.buildCommit=$b_commit" -o "$b_bin" ./cmd/dispatch) || {
  echo B_BUILD_FAILED
  exit 3
}
sha256sum "$b_bin"
cd packages/envoy || exit 3
go vet ./cmd/dispatch 2>&1 | sed 's/^/VET /'
s=${PIPESTATUS[0]}
echo "VET EXIT=$s"
[ "$s" -eq 0 ] || rc=1
go vet -tags e2e ./cmd/dispatch 2>&1 | sed 's/^/VET-E2E /'
s=${PIPESTATUS[0]}
echo "VET-E2E EXIT=$s"
[ "$s" -eq 0 ] || rc=1
go test -c -o "$test_bin" ./cmd/dispatch || {
  echo TEST_BUILD_FAILED
  exit 3
}
go test -c -tags e2e -o "$compare_bin" ./cmd/dispatch || {
  echo E2E_TEST_BUILD_FAILED
  exit 3
}
cases='^TestMergeBotStagingRuntime$/^land$/^(refused-squash|failed-stack)$'
for role in B H; do
  for n in 1 2; do
    run_out=$out/runs/$role/$n
    mkdir -p "$run_out"
    extra=()
    if [ "$role" = B ]; then
      extra=(MERGE_BOT_RUNTIME_SERVER_BIN="$b_bin" MERGE_BOT_RUNTIME_SERVER_COMMIT="$b_commit")
    fi
    (cd cmd/dispatch && env TEST_UNDECLARED_OUTPUTS_DIR="$run_out" MERGE_BOT_RUNTIME_ROLE="$role" MERGE_BOT_RUNTIME_RUN_ID="$(hostname)-$role$n" "${extra[@]}" \
      "$test_bin" -test.count=1 -test.timeout=30m -test.v -test.run "$cases") 2>&1 | sed "s/^/RUN-$role$n /"
    s=${PIPESTATUS[0]}
    echo "RUN-$role$n EXIT=$s"
    [ "$s" -eq 0 ] || rc=1
  done
done
(cd cmd/dispatch && env MERGE_BOT_RUNTIME_COMPARE_DIR="$out/runs" TEST_UNDECLARED_OUTPUTS_DIR="$out/compare" \
  "$compare_bin" -test.count=1 -test.timeout=20m -test.v -test.run '^TestMergeBotRuntimeBToHComparison$') 2>&1 | sed 's/^/COMPARE /'
s=${PIPESTATUS[0]}
echo "COMPARE EXIT=$s"
[ "$s" -eq 0 ] || rc=1
(cd cmd/dispatch && env TEST_UNDECLARED_OUTPUTS_DIR="$out/existing" \
  "$test_bin" -test.count=1 -test.timeout=60m -test.v \
  -test.run '^(TestMergeBotStagingRuntime|TestMergeBotStagingRuntimeRecoveryOnTheNextPoll|TestMergeBotPersonOrderRuntime|TestMergeBotResultsReadsRuntime)$') 2>&1 | sed 's/^/EXISTING /'
s=${PIPESTATUS[0]}
echo "EXISTING EXIT=$s"
[ "$s" -eq 0 ] || rc=1
echo "RUNTIME_RUNS_DONE rc=$rc"
exit "$rc"
