#!/usr/bin/env bash
# people-ends-cost.sh: how long the broker's half of an account's end takes with many sessions, each with or without an approved secret, and how many statements it sends
set -uo pipefail
cat > packages/envoy/internal/cipher/enroll/zz_end_cost_test.go <<'GOTEST'
package enroll

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type statementCount struct{ n atomic.Int64 }

func (c *statementCount) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.n.Add(1)
	return ctx
}

func (c *statementCount) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestTheCostOfAnEnd(t *testing.T) {
	for _, sessions := range []int{0, 1, 100, 400, 1600} {
		for _, carried := range []bool{true, false} {
			r := newEndRig(t)
			cred := r.machine(t)
			for i := range sessions {
				enrolled := r.session(t, cred, fmt.Sprintf("box-%d", i))
				if carried {
					insertLiveGrant(t, r.svc, enrolled.ID)
				}
			}
			sent := &statementCount{}
			config := r.svc.Store.Pool.Config()
			config.ConnConfig.Tracer = sent
			pool, err := pgxpool.NewWithConfig(t.Context(), config)
			if err != nil {
				t.Fatal(err)
			}
			counted := r.on(t, pool)
			if err := pool.Ping(t.Context()); err != nil {
				t.Fatal(err)
			}
			sent.n.Store(0)
			began := time.Now()
			done := counted.end(t, accountEnd())
			took := time.Since(began)
			fmt.Printf("ENDS_COST sessions=%d with_a_secret=%t ended=%d took_ms=%d statements=%d\n", sessions, carried, done.Enrollments, took.Milliseconds(), sent.n.Load())
			pool.Close()
			if done.Enrollments != sessions {
				t.Errorf("%d of %d sessions ended", done.Enrollments, sessions)
			}
		}
	}
}
GOTEST
gofmt -l packages/envoy/internal/cipher/enroll
go -C packages/envoy test -tags testhooks -count=1 -run '^TestTheCostOfAnEnd$' ./internal/cipher/enroll 2>&1 | grep -v ' INFO ' | cut -c1-400; rc=${PIPESTATUS[0]}
rm packages/envoy/internal/cipher/enroll/zz_end_cost_test.go
printf 'ENDS_COST_EXIT %d\n' "$rc"; exit "$rc"
