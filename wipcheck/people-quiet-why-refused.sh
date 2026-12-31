#!/usr/bin/env bash
# people-quiet-why-refused.sh RUNS PART...: the live parts RUNS times in CI's form; at each refused sign-in what each database session did meanwhile, and the copies' own lines of that moment. On this checkout alone
set -uo pipefail
printf 'QUIET_HEAD %s\n' "$(git rev-parse HEAD)"
[ -z "${QUIET_WITH_FAULT:-}" ] || git apply "packages/envoy/internal/cipher/sessionpath/testdata/mutants/$QUIET_WITH_FAULT.patch" || exit 1
python3 -I - <<'X'
p='packages/envoy/cmd/cipherd/quiet_migration_live_test.go'; s=open(p).read()
def sub(a,b):
    global s
    assert s.count(a)==1,(s.count(a),a); s=s.replace(a,b)
sub('	waits      bool\n}\n\nfunc (a askedMeanwhile) took()','	waits      bool\n	doing      string\n}\n\nfunc (a askedMeanwhile) took()')
sub("and query not like 'alter%')`).Scan(&one.waits); err != nil {","and query not like 'alter%'), coalesce((select string_agg(format('%s %s %s/%s %sms xact %sms: %s', pid, state, wait_event_type, wait_event, round(extract(epoch from clock_timestamp()-query_start)*1000), round(extract(epoch from clock_timestamp()-xact_start)*1000), regexp_replace(left(query,110), '\\s+', ' ', 'g')), ' || ') from pg_stat_activity where pid <> pg_backend_pid() and backend_type = 'client backend' and (state <> 'idle' or state_change > clock_timestamp() - interval '25 milliseconds')), '')`).Scan(&one.waits, &one.doing); err != nil {")
sub('	for _, refused := range slices.Concat(r.refused, r.untold) {\n','''	for _, refused := range slices.Concat(r.refused, r.untold) {
		t.Logf("WHYREF %s refused from %s to %s, third began %s, by %q", refused.session, refused.began.UTC().Format(time.RFC3339Nano), refused.end.UTC().Format(time.RFC3339Nano), r.began.UTC().Format(time.RFC3339Nano), refused.by)
		for _, one := range asked {
			if one.end.After(refused.began.Add(-60*time.Millisecond)) && one.began.Before(refused.end.Add(60*time.Millisecond)) {
				t.Logf("WHYREF db %s %s %s", one.end.UTC().Format("05.000"), one.took(), one.doing)
			}
		}
		for i, broker := range append(slices.Clone(r.brokers), r.third) {
			for _, line := range strings.Split(broker.Log(), "\\n") {
				_, rest, ok := strings.Cut(line, "\\"time\\":\\"")
				if !ok {
					continue
				}
				at, err := time.Parse(time.RFC3339Nano, strings.SplitN(rest, "\\"", 2)[0])
				if err == nil && at.After(refused.began.Add(-700*time.Millisecond)) && at.Before(refused.end.Add(12*time.Second)) {
					t.Logf("WHYREF copy %d: %s", i+1, line)
				}
			}
		}
	}
	for _, refused := range slices.Concat(r.refused, r.untold) {
''')
open(p,'w').write(s)
X
gofmt -l packages/envoy/cmd/cipherd 2>/dev/null
. .github/scripts/ci-tools.sh; tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit "$?"; chmod +x "$tools/bazel"
B=("$tools/bazel" --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m)
runs=$1; shift; labels=(); for p in "$@"; do labels+=("//packages/envoy/cmd/cipherd:cipherd_quiet_migration_${p}_test"); done
"${B[@]}" test --config=ci --jobs=8 --local_resources=cpu=8 --flaky_test_attempts=1 --spawn_strategy=local --test_output=errors --test_summary=detailed --runs_per_test="$runs" "${labels[@]}" >/tmp/bt.log 2>&1; rc=$?
grep -E '^//|^FAIL|^ERROR|Stats over|_test\.go:[0-9]+:[0-9]+' /tmp/bt.log | cut -c1-300
logs=$("${B[@]}" info --config=ci bazel-testlogs 2>/dev/null)
for l in $(find -L "$logs" -path '*quiet_migration*' \( -name test.log -o -name test.xml \) | sort -V); do grep -q WHYREF "$l" || continue; [[ $l = *.xml && -n $(grep -l WHYREF "${l%xml}log" 2>/dev/null) ]] && continue; printf 'WHYFILE %s\n' "${l#*cmd/cipherd/}"; grep -E 'WHYREF|was refused' "$l" | cut -c1-1500 | head -120; done
printf 'QUIET_WHY_EXIT %d\n' "$rc"; "${B[@]}" shutdown; exit "$rc"
