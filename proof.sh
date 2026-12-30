#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-${DISPATCH_TEST_DATABASE_URL:-}}"; export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL"
run() { echo "== $1"; (cd packages/daemon && go test -vet=off -count=${2:-1} -timeout 900s ./internal/daemon -run '^TestNoDaemonHearsAReportOfAFailedRoleMessage$' -v 2>&1) > $TMPDIR/out.txt; grep -aE '^\s*--- |^(ok|FAIL|panic)|_test\.go:[0-9]+: ' $TMPDIR/out.txt | cut -c1-900 | head -20; grep -aE '\.go:[0-9]+:[0-9]+: ' $TMPDIR/out.txt | head -20; }
vet() { echo "== go vet $*"; (cd "$1" && shift && go vet "$@" 2>&1) | grep -v '^#' | cut -c1-240 | head -60; echo "exit ${PIPESTATUS[0]}"; }
vet packages/daemon ./internal/daemon ./internal/natsauth ./internal/store ./internal/record ./internal/intake ./internal/testbuild
vet packages/daemon -tags e2e ./internal/daemon
vet packages/envoy ./natsgrant ./listenerwire ./testnatscallout ./internal/cipher/... ./cmd/listener
vet packages/envoy -tags testhooks ./natsgrant ./listenerwire ./testnatscallout ./internal/cipher/... ./cmd/listener
run "the tree as it is"
python3 - <<'P'
def edit(p,a,b):
    s=open(p).read(); assert s.count(a)==1,p; open(p,'w').write(s.replace(a,b))
edit('packages/envoy/natsgrant/natsgrant.go','			listenerwire.GitHubRepositoryCacheSubject,\n			inboxes,\n','			bus.ExceptionTopicPrefix + contracts.RoleTopicPrefix + ">",\n			listenerwire.GitHubRepositoryCacheSubject,\n			inboxes,\n')
edit('packages/envoy/natsgrant/daemon.go','		case listenerwire.GitHubRepositoryCacheSubject:\n','		case listenerwire.GitHubRepositoryCacheSubject, bus.ExceptionTopicPrefix + contracts.RoleTopicPrefix + ">":\n')
P
run "control: the logins hold the right again"
git checkout -q -- packages/envoy
echo "== end"
