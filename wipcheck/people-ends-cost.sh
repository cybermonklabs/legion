#!/usr/bin/env bash
# people-ends-cost.sh: how long the broker's half of an account's end takes with many sessions, each with an approved secret
set -uo pipefail
cat > packages/envoy/internal/cipher/enroll/zz_end_cost_test.go <<'GOTEST'
package enroll

import (
	"fmt"
	"testing"
	"time"
)

func TestTheCostOfAnEnd(t *testing.T) {
	for _, sessions := range []int{1, 100, 400, 1600} {
		for _, carried := range []bool{true, false} {
			r := newEndRig(t)
			r.svc.Lease = time.Hour
			cred := r.machine(t)
			for i := range sessions {
				enrolled := r.session(t, cred, fmt.Sprintf("box-%d", i))
				if carried {
					insertLiveGrant(t, r.svc, enrolled.ID)
				}
			}
			began := time.Now()
			done := r.end(t, accountEnd())
			took := time.Since(began)
			fmt.Printf("ENDS_COST sessions=%d with_a_secret=%t ended=%d took_ms=%d\n", sessions, carried, done.Enrollments, took.Milliseconds())
			if done.Enrollments != sessions {
				t.Errorf("%d of %d sessions ended", done.Enrollments, sessions)
			}
		}
	}
	r := newEndRig(t)
	began := time.Now()
	for range 1000 {
		if _, err := r.svc.Store.Pool.Exec(t.Context(), `select 1`); err != nil {
			t.Fatal(err)
		}
	}
	fmt.Printf("ENDS_COST one_statement_us=%d\n", time.Since(began).Microseconds()/1000)
}
GOTEST
go -C packages/envoy test -tags testhooks -count=1 -run '^TestTheCostOfAnEnd$' ./internal/cipher/enroll 2>&1 | grep -v ' INFO ' | cut -c1-400; rc=${PIPESTATUS[0]}
rm packages/envoy/internal/cipher/enroll/zz_end_cost_test.go
printf 'ENDS_COST_EXIT %d\n' "$rc"; exit "$rc"
