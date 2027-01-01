#!/usr/bin/env bash
# people-ends-cost.sh: how long the cleaning up after an account's end takes, how many statements it sends, and how many sessions one call ends within its limit, beside 2,000 logins that ran out and 10,000 tokens of others
set -uo pipefail
cat > packages/envoy/internal/cipher/enroll/zz_end_cost_test.go <<'GOTEST'
package enroll

import (
	"context"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

type statementCount struct {
	n    atomic.Int64
	trip time.Duration
}

func (c *statementCount) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.n.Add(1)
	time.Sleep(c.trip)
	return ctx
}

func (c *statementCount) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *statementCount) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	c.n.Add(1)
	time.Sleep(c.trip)
	return ctx
}

func (c *statementCount) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (c *statementCount) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func TestTheCostOfAnEnd(t *testing.T) {
	for _, size := range []struct{ logins, sessions int }{{1, 100}, {250, 250}, {1, 1000}, {1, 4000}} {
		for _, trip := range []time.Duration{0, time.Millisecond, 5 * time.Millisecond, 10 * time.Millisecond} {
			carried := false
			if size.sessions > 1000 && trip > time.Millisecond || os.Getenv("ENDS_CONTROL") != "" && (size.sessions != 100 || trip != 5*time.Millisecond) {
				continue
			}
			r, expires := newEndRig(t), time.Now().Add(59*time.Minute)
			var creds []Credential
			for range size.logins {
				creds = append(creds, r.issue(t, machineLoginOf(newLoginKey(t), expires)))
			}
			for i := range size.sessions {
				enrolled := r.session(t, creds[i%len(creds)], fmt.Sprintf("box-%d", i))
				if carried {
					r.grantWithAPassword(t, enrolled)
				}
			}
			for range 2000 {
				old := machineLoginOf(newLoginKey(t), expires)
				if _, err := r.svc.Store.Pool.Exec(t.Context(), `insert into launcher_credentials (id, service, host, key_thumbprint, public_jwk, subject, expires_at)
					select gen_random_uuid(), service, host, $2, public_jwk, $3, now() - interval '1 day' from launcher_credentials where id = $1`, creds[0].ID, old.Thumbprint, old.Subject); err != nil {
					t.Fatal(err)
				}
			}
			neighbour := machineLoginOf(newLoginKey(t), expires)
			neighbour.Subject = google.MachineSubject(google.Identity{Account: neighbourAccount}, neighbour.Thumbprint)
			r.storeToken(t, "other", oauthstore.Origin{Own: oauthstore.OwnPane}, r.issue(t, neighbour).ID.String())
			if _, err := r.svc.Store.Pool.Exec(t.Context(), `insert into oauth_access_tokens (signature, request_id, credential_id, request, expires_at, signer_key_id)
				select signature || n, request_id || n, credential_id, request, expires_at, signer_key_id from oauth_access_tokens cross join generate_series(2, 10000) n`); err != nil {
				t.Fatal(err)
			}
			sent := &statementCount{trip: trip}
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
			live := func() int { return r.count(t, `select count(*) from enrollments where revoked_at is null`) }
			for call := 1; call <= 30; call++ {
				before := live()
				sent.n.Store(0)
				began := time.Now()
				done, err := counted.svc.EndService(t.Context(), accountEnd())
				took := time.Since(began)
				fmt.Printf("ENDS_COST portion=%d trip=%s at_a_time=%d logins=%d sessions=%d call=%d logins_ended=%d sessions_ended=%d took_ms=%d statements=%d err=%v\n",
					endedBatch, trip, max(1, min(endedAtATime, pool.Config().MaxConns/2)), size.logins, size.sessions, call, done.Logins, before-live(), took.Milliseconds(), sent.n.Load(), err)
				if err == nil {
					break
				}
			}
			pool.Close()
			if left := live(); left != 0 {
				t.Errorf("%d of %d sessions are left", left, size.sessions)
			}
		}
	}
}
GOTEST
gofmt -l packages/envoy/internal/cipher/enroll
run() { go -C packages/envoy test -v -tags testhooks -count=1 -timeout 20m -run '^TestTheCostOfAnEnd$' ./internal/cipher/enroll 2>&1 | grep -vE ' INFO | WARN |storetest: |^=== ' | cut -c1-400; return "${PIPESTATUS[0]}"; }
run; printf 'ENDS_COST_EXIT %d\n' "$?"
sed -i 's/^const endedBatch = 25$/const endedBatch = 100/' packages/envoy/internal/cipher/enroll/service_end.go; grep -c '^const endedBatch = 100$' packages/envoy/internal/cipher/enroll/service_end.go
ENDS_CONTROL=1 run; printf 'ENDS_CONTROL_EXIT %d (1 is right)\n' "$?"
