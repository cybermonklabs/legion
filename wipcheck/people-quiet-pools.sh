#!/usr/bin/env bash
# people-quiet-pools.sh COUNT: case 1 and the outage beside each other COUNT times; at each refusal the third copy's own lines, on this checkout alone
set -uo pipefail
printf 'QUIET_HEAD %s\n' "$(git rev-parse HEAD)"
git cat-file -e f6c7bb2859f81f891d4209bfe5842c6e2fa7d580 2>/dev/null || git fetch -q --depth=1 origin f6c7bb2859f81f891d4209bfe5842c6e2fa7d580
python3 -I - <<'X'
p='packages/envoy/cmd/cipherd/quiet_migration_live_test.go'; s=open(p).read()
a='	for _, refused := range slices.Concat(r.refused, r.untold) {\n'; assert s.count(a)==1
s=s.replace(a,'''	for _, line := range strings.Split(r.third.Log(), "\\n") {
		if strings.Contains(line, "connections without") || strings.Contains(line, "\\"state\\":\\"migrating\\"") || strings.Contains(line, "\\"state\\":\\"ready\\"") || strings.Contains(line, "is answering") || strings.Contains(line, "went silent") || strings.Contains(line, "could not be read") {
			t.Logf("THIRD began %s: %s", r.began.UTC().Format(time.RFC3339Nano), line)
		}
	}
'''+a)
open(p,'w').write(s)
X
go -C packages/envoy test -tags testhooks -count="$1" -v -timeout 25m -run '^(TestAnOutageOfBothDatabasesLetsNoCopyJoinBeforeItsTurn|TestAChangeOfTheTablesKeepsNoSessionOutOnTheLoginsOwnDatabase)$' ./cmd/cipherd 2>&1 | grep -E 'THIRD|was refused|sign-ins, |^ *--- |^ok|^FAIL|^panic|_test\.go:[0-9]+:[0-9]+' | cut -c1-900
printf 'QUIET_POOLS_EXIT %d\n' "${PIPESTATUS[0]}"
