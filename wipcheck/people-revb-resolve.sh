set -uo pipefail; cd packages/envoy
cat > internal/login/people/zz_probe_test.go <<'G'
package people_test

import (
	"context"
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

func TestProbeResolveOfManyLosses(t *testing.T) {
	a := applyFixture(t, false)
	projects := make([]accesswire.Project, 200)
	for i := range projects {
		projects[i] = accesswire.Project{Key: fmt.Sprintf("P%03d", i), State: accesswire.Private, Named: []string{"stays@example.com"}}
	}
	body, err := accesswire.Encode(accesswire.List{Projects: projects})
	if err != nil {
		t.Fatal(err)
	}
	apply(t, a, 10, body)
	for _, many := range []int{1, 50, 200} {
		for _, sessions := range []int{300, 1000, 3000, 10000} {
			rows := make([]ends.Row, many)
			for i := range rows {
				rows[i] = ends.Row{Number: int64(i + 1), Kind: people.KindProject, Record: fmt.Sprintf("P%03d", i)}
			}
			read := func(context.Context, pgx.Tx) (people.Authorities, error) {
				held := make([]people.Authority, sessions)
				for i := range held {
					held[i] = people.Authority{Session: fmt.Sprintf("s%d", i), ID: fmt.Sprintf("l%d", i), Subject: rights.Subject{Person: "leaves@example.com", Scope: rights.ScopePerson, Granted: []string{fmt.Sprintf("P%03d", i%200), fmt.Sprintf("P%03d", (i+1)%200)}}}
				}
				return people.Authorities{Held: held}, nil
			}
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			began := time.Now()
			resolved, err := a.store.Resolve(t.Context(), rows, &people.Access{Keys: a.keys}, read, cutLabel, isPersonCutLabel)
			if err != nil {
				t.Fatal(err)
			}
			took := time.Since(began)
			runtime.ReadMemStats(&after)
			asked, found := time.Now(), 0
			for i := range sessions {
				labels := []string{cutLabel("person", "leaves@example.com"), cutLabel("list", fmt.Sprintf("l%d", i)), cutLabel("member", "full")}
				for _, row := range resolved.Rows {
					if row.Holds(fmt.Sprintf("session/s%d", i), labels) {
						found++
					}
				}
			}
			t.Logf("PROBE %d losses, %d sessions: Resolve %s, %d MiB; asking each connection about each row %s, %d matches", many, sessions, took.Round(time.Millisecond), (after.TotalAlloc-before.TotalAlloc)>>20, time.Since(asked).Round(time.Millisecond), found)
		}
	}
}
G
go test -tags testhooks -count=1 -v -run TestProbeResolveOfManyLosses ./internal/login/people/ 2>&1 | grep -E 'PROBE|ok|FAIL|panic|go:[0-9]+' | cut -c1-300; echo "RESOLVE_PROBE ${PIPESTATUS[0]}"
rm internal/login/people/zz_probe_test.go
