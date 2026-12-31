#!/usr/bin/env bash
# people-keptb-quick2.sh: the page of the changed sessions in its new form: tests, its two planted faults with every line, its times beside the old form; then the ends package of another pull request
cd packages/envoy || exit 1
P="./internal/cipher/logindb/ ./internal/cipher/sessionlist/ ./internal/cipher/sessionpath/"
M=packages/envoy/internal/cipher/sessionpath/testdata/mutants/nats-session-path-changed-sessions
a=0; go vet $P || a=1; go vet -tags testhooks $P ./cmd/cipherd/ || a=1; echo "KEPTB_VET_EXIT $a"
go test -tags testhooks -count=3 -timeout 10m -v -run '^(TestASignInFindsItsRows|TestATokenOfACopy|TestACleanUpOf)' ./internal/cipher/logindb/ 2>&1 | grep -E '^ *--- |_test.go:|Error|^ok|FAIL|panic|undefined|cannot'; b=${PIPESTATUS[0]}; echo "KEPTB_PLANS_EXIT $b"
go test -tags testhooks -count=1 -timeout 10m ./internal/cipher/sessionlist/ ./internal/cipher/sessionpath/; c=$?; echo "KEPTB_PATHS_EXIT $c"
T=internal/cipher/logindb/kept_plan_test.go; cp $T /tmp/kept_plan_test.go
sed -i 's/^\t\tif rows := read() - before; rows > s.most {$/\t\trows := read() - before\n\t\tfmt.Printf("R|plan kept from %d rows|%s|%d rows, at most %d\\n", few, s.what, rows, s.most)\n\t\tif rows > s.most {/' $T
go test -tags testhooks -count=1 -timeout 10m -v -run '^TestASignInFindsItsRows' ./internal/cipher/logindb/ 2>&1 | grep -E '^R\||FAIL|undefined|cannot|_test.go'; cp /tmp/kept_plan_test.go $T
(cd ../.. && git apply "$M-named-twice.patch") || exit 9
go test -tags testhooks -count=1 -timeout 10m -run '^TestTheChangedSessionsComeInPages' ./internal/cipher/sessionpath/ 2>&1 | cut -c1-300 | head -5; (cd ../.. && git apply -R "$M-named-twice.patch") || exit 9
for f in found-by-name joined-with-all-paths; do
  (cd ../.. && git apply "$M-$f.patch") || exit 9
  echo "FAULT $f"; go test -tags testhooks -count=1 -timeout 10m -v -run '^TestASignInFindsItsRows' ./internal/cipher/logindb/ 2>&1 | grep -E ' reads [0-9]+ rows|--- (PASS|FAIL)|undefined|cannot'
  (cd ../.. && git apply -R "$M-$f.patch") || exit 9
done
cat > internal/cipher/logindb/zz_measure_test.go <<'GO'
package logindb_test

import (
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func TestMeasureTheChangedSessions(t *testing.T) {
	const many, lately = 20000, 10
	ctx := t.Context()
	for _, few := range []int{0, 1, 20, many} {
		login := open(t, storetest.URL(t))
		execute := func(sql string, args ...any) {
			t.Helper()
			_, err := login.Pool.Exec(ctx, sql, args...)
			require.NoError(t, err, sql)
		}
		fill := func(prefix string, rows int, ago string) {
			execute(`insert into session_paths (session, path, link, set_at, used_at) select $1::text||i, 'legacy', repeat('ab', 32), now(), now() from generate_series(1, $2::int) i`, prefix, rows)
			execute(`insert into session_path_changes (session, place, transfer, from_path, to_path, link, at, from_path_ends, changed_by)
				select $1::text||i, 1, md5($1::text||i), 'native', 'legacy', repeat('ab', 32), now() - $3::interval, now(), 'operator' from generate_series(1, $2::int) i`, prefix, rows, ago)
		}
		execute(`alter table session_paths set (autovacuum_enabled = false)`)
		execute(`alter table session_path_changes set (autovacuum_enabled = false)`)
		fill("few-", few, "1 hour")
		execute(`analyze session_paths, session_path_changes`)
		pool := pathPool(t, login, 1)
		paths := sessionpath.Store{Pool: pool, Schema: login.Schema}
		page := func(since time.Time) (time.Duration, int) {
			began := time.Now()
			got, _, err := paths.ChangedSince(ctx, since, "", 500)
			require.NoError(t, err)
			return time.Since(began), len(got)
		}
		for range 8 {
			page(time.Now().Add(-30 * time.Minute))
		}
		if few < many {
			fill("many-", many, "1 hour")
		}
		fill("lately-", lately, "1 minute")
		for _, window := range []struct {
			what  string
			since time.Time
		}{{"10 changes", time.Now().Add(-30 * time.Minute)}, {"all 20,010 changes", time.Time{}}} {
			var each []time.Duration
			var sessions int
			for range 21 {
				took, n := page(window.since)
				each, sessions = append(each, took), n
			}
			slices.Sort(each)
			fmt.Printf("C|%s|plan kept from %d rows|window with %s|%d sessions|median %.2f ms, slowest %.2f ms\n", os.Getenv("FORM"), few, window.what, sessions,
				float64(each[10].Microseconds())/1000, float64(each[20].Microseconds())/1000)
		}
	}
}
GO
measure() { FORM="$1" go test -tags testhooks -count=1 -run '^TestMeasureTheChangedSessions$' -v ./internal/cipher/logindb/ 2>&1 | grep -E '^C\||FAIL|_test.go:|undefined|cannot|Error'; }
measure "this change"; (cd ../.. && for f in found-by-name joined-with-all-paths; do patch -p1 -s -i "$M-$f.patch" || exit 9; done) && measure "as on main"
echo "the pages in the old form:"; go test -tags testhooks -count=1 -timeout 10m -v -run "^TestTheChangedSessionsComeInPages" ./internal/cipher/sessionpath/ 2>&1 | grep -E "^--- |^ok|FAIL|_test.go:"; e=${PIPESTATUS[0]}; echo "KEPTB_OLD_FORM_PAGES_EXIT $e"
(cd ../.. && for f in joined-with-all-paths found-by-name; do patch -R -p1 -s -i "$M-$f.patch"; done; git diff --stat); rm internal/cipher/logindb/zz_measure_test.go
cd ../..; bash wipcheck/people-keptb-ends.sh; d=$?
echo "KEPTB_QUICK2_EXIT vet $a plans $b paths $c ends $d old $e"; exit $((a+b+c+d+e))
