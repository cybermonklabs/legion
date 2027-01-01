#!/usr/bin/env bash
# people-wait-service.sh: the sign-in of a service at the real auth service while every commit stands still, three times; then the same with a service's sign-in that writes a row, which has to fail
set -uo pipefail
export GOMAXPROCS=8
cd packages/envoy
go vet -tags testhooks ./cmd/cipherd/ > /tmp/vet.log 2>&1; printf 'SERVICE_VET %d\n' "$?"; grep -v downloading /tmp/vet.log | head -n 30
T='^TestAServiceSignsInWhileEveryCommitStandsStill$'
show() { grep -aE '^\s*--- |^(ok|FAIL|panic)|_test\.go:[0-9]+: ' "$1" | grep -vE '> (POST|PUT|GET) ' | cut -c1-300 | head -n 30; }
go test -tags testhooks -count=3 -timeout 12m -v -run "$T" ./cmd/cipherd/ > /tmp/service.log 2>&1; printf 'SERVICE_EXIT %d\n' "$?"; show /tmp/service.log
python3 -I - <<'X'
p='internal/cipher/ends/ends.go'
s=open(p).read()
a='	var ended bool\n	if err := s.Pool.QueryRow(ctx, s.selectIsEnded()'
assert s.count(a)==1
s=s.replace(a,'''	if _, err := s.Pool.Exec(ctx, `insert into session_paths (session, path, link, set_at, used_at) values ('ses_' || md5(random()::text), 'legacy', repeat('ab', 32), now(), now())`); err != nil {
		return false, err
	}
'''+a)
open(p,'w').write(s)
X
go test -tags testhooks -count=1 -timeout 12m -v -run "$T" ./cmd/cipherd/ > /tmp/writes.log 2>&1; printf 'SERVICE_THAT_WRITES_EXIT %d (has to be 1)\n' "$?"; show /tmp/writes.log
echo SERVICE_DONE
