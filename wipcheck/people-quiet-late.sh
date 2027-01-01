#!/usr/bin/env bash
# people-quiet-late.sh RUNS PART...: the live parts RUNS times in CI's form; for each round when the third copy went silent and spoke, how many connections were half open then, each lost hub connection of a copy; for a round that is late also the server's sessions every 3 s and the third copy's log. On this checkout alone
set -uo pipefail
printf 'QUIET_HEAD %s\n' "$(git rev-parse HEAD)"
python3 -I - <<'X'
def edit(p, subs, tail=''):
    s=open(p).read()
    for a,b in subs:
        assert s.count(a)==1,(p,s.count(a),a); s=s.replace(a,b)
    open(p,'w').write(s+tail)
edit('packages/envoy/cmd/cipherd/session_paths_held_live_test.go',[
 ('type silence struct {\n	begun atomic.Bool\n','type silence struct {\n	begun atomic.Bool\n	ready atomic.Bool\n	since time.Time\n'),
 ('	silent bool\n	ends   *silencer\n}','	silent bool\n	ends   *silencer\n	late   []string\n}'),
 ('	silent = &silence{}\n','	silent = &silence{since: time.Now()}\n	if d.silent {\n		d.late = append(d.late, "opened while silent at "+silent.since.UTC().Format("05.000"))\n	}\n'),
 ('	for _, silent := range silenced {\n		silent.begun.Store(true)\n','	for _, silent := range silenced {\n		silent.begun.Store(true)\n		if !silent.ready.Load() {\n			d.late = append(d.late, "half open at the silence, for "+time.Since(silent.since).String())\n		}\n'),
 ('			d.trips.Add(1)\n','			d.trips.Add(1)\n			silent.ready.Store(true)\n'),
])
edit('packages/envoy/cmd/cipherd/quiet_migration_live_test.go',[
 ('				wentSilent, silent = time.Now(), nil\n','				wentSilent, silent = time.Now(), nil\n				t.Logf("LATE %s silent %s after the start, at %s", t.Name(), time.Since(r.began), wentSilent.UTC().Format("05.000"))\n'),
 ('				r.reads.speak()\n				spoke = true\n','				r.reads.speak()\n				spoke = true\n				t.Logf("LATE %s spoke %s after the start", t.Name(), time.Since(r.began))\n'),
 ('	waits := r.watchWaits(t)\n	r.startThird(t)\n	r.signInWhile(t, func() bool { return during() || !r.was })\n','	waits := r.watchWaits(t)\n	r.startThird(t)\n	r.watchLate(t)\n	r.signInWhile(t, func() bool { return during() || !r.was })\n	t.Logf("LATE %s third ready %s after the start", t.Name(), time.Since(r.began))\n'),
],r'''
func (r *rollout) watchLate(t *testing.T) {
	t.Helper()
	watch := connectTo(t, r.tables)
	var seen []string
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case <-time.After(3 * time.Second):
			}
			at := time.Since(r.began).Round(time.Millisecond)
			var sessions string
			if err := watch.QueryRow(context.Background(), `select coalesce(string_agg(format('%s %s %s %s %s/%s start %ss change %ss locks[%s]: %s', a.pid, right(a.datname, 6), a.backend_type, a.state, a.wait_event_type, a.wait_event,
				round(extract(epoch from clock_timestamp()-a.backend_start)), round(extract(epoch from clock_timestamp()-a.state_change)),
				(select string_agg(l.locktype||' '||l.mode||' '||l.granted, ', ') from pg_locks l where l.pid = a.pid and l.locktype <> 'virtualxid' and (not l.granted or l.mode like '%Exclusive%')),
				regexp_replace(left(a.query,100), '\s+', ' ', 'g')), E'\n'), '') from pg_stat_activity a where a.pid <> pg_backend_pid() and (a.state is distinct from 'idle' or a.state_change < clock_timestamp() - interval '2 seconds')`).Scan(&sessions); err != nil {
				sessions = err.Error()
			}
			titles, _ := filepath.Glob("/proc/[0-9]*/cmdline")
			for _, title := range titles {
				text, _ := os.ReadFile(title)
				if line := strings.Trim(string(text), "\x00 "); strings.HasPrefix(line, "postgres: ") && !strings.HasSuffix(line, " idle") {
					sessions += "\nTITLE " + title + " " + line
				}
			}
			for _, line := range strings.Split(sessions, "\n") {
				seen = append(seen, fmt.Sprintf("LATEDB %s %s", at, line))
			}
		}
	}()
	t.Cleanup(func() {
		took := time.Since(r.began)
		close(stop)
		<-done
		r.reads.mu.Lock()
		t.Logf("LATE %s ended %s after the start; failed %t; connections: %s", t.Name(), took, t.Failed(), strings.Join(r.reads.late, "; "))
		r.reads.mu.Unlock()
		for i, broker := range append(slices.Clone(r.brokers), r.third) {
			for _, line := range strings.Split(broker.Log(), "\n") {
				low := strings.ToLower(line)
				if strings.Contains(low, "stale") || strings.Contains(low, "disconnect") || strings.Contains(low, "reconnect") {
					t.Logf("LATEHUB copy %d: %s", i+1, line)
				}
			}
		}
		if took < 33*time.Second && os.Getenv("TEST_RUN_NUMBER") != "1" {
			return
		}
		t.Logf("LATE began %s", r.began.UTC().Format(time.RFC3339Nano))
		for _, line := range strings.Split(r.third.Log(), "\n") {
			if !strings.Contains(line, `"outcome":"admitted"`) {
				t.Logf("LATELOG %s", line)
			}
		}
		if took >= 33*time.Second {
			for _, line := range seen {
				t.Log(line)
			}
		}
	})
}
''')
X
printf 'QUIET_GOFMT [%s]\n' "$(gofmt -l packages/envoy/cmd/cipherd 2>/dev/null)"
[ -z "${QUIET_WITH_FAULT:-}" ] || git apply "packages/envoy/internal/cipher/sessionpath/testdata/mutants/$QUIET_WITH_FAULT.patch" || exit 1
. .github/scripts/ci-tools.sh; tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit "$?"; chmod +x "$tools/bazel"
B=("$tools/bazel" --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m)
runs=$1; shift; labels=(); for p in "$@"; do labels+=("//packages/envoy/cmd/cipherd:cipherd_quiet_migration_${p}_test"); done
"${B[@]}" test --config=ci --jobs=8 --local_resources=cpu=8 --flaky_test_attempts=1 --spawn_strategy=local --test_output=errors --test_summary=detailed --runs_per_test="$runs" "${labels[@]}" >/tmp/bt.log 2>&1; rc=$?
grep -E '^//|^FAIL|^ERROR|Stats over|_test\.go:[0-9]+:[0-9]+' /tmp/bt.log | cut -c1-300
logs=$("${B[@]}" info --config=ci bazel-testlogs 2>/dev/null)
for l in $(find -L "$logs" -path '*quiet_migration*' -name test.log | sort -V); do printf 'LATEFILE %s\n' "${l#*cmd/cipherd/cipherd_quiet_migration_}"; grep -aE 'LATE |LATEHUB|LATELOG|LATEDB|^LATE|gave up waiting|was refused|drop the test database' "$l" | sed 's/^ *quiet_migration_live_test.go:[0-9]*: //' | cut -c1-700 | head -900; done
printf 'QUIET_LATE_EXIT %d\n' "$rc"; "${B[@]}" shutdown; exit "$rc"
