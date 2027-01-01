#!/usr/bin/env bash
# people-s5-count.sh: the database statements of one connection read of a grant, at the tree it runs in
set -uo pipefail; D=packages/envoy/internal/cipher/proxy
cat > $D/s5_count_test.go <<'GO'
package proxy

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

type countTracer struct {
	mu   sync.Mutex
	said []string
}

func (c *countTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	c.mu.Lock()
	c.said = append(c.said, strings.Join(strings.Fields(d.SQL), " "))
	c.mu.Unlock()
	return ctx
}
func (c *countTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func (c *countTracer) take() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	said := c.said
	c.said = nil
	return said
}

func TestS5Count(t *testing.T) {
	st := storetest.Open(t)
	tracer := &countTracer{}
	config := st.Pool.Config()
	config.ConnConfig.Tracer = tracer
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	plainPool := st.Pool
	st.Pool = pool
	t.Cleanup(func() { st.Pool = plainPool })
	token := policytest.Proxied(policytest.Secret("SLACK_TOKEN", policy.OwnerShared, policy.TierAgent, "v1"), "slack")
	token.Tags[policy.TagProjectChannels] = policy.ProjectChannelsSlack
	private := policytest.Proxied(policytest.Secret("PRIV_TOKEN", policy.OwnerShared, policy.TierAgent, "v2"), "slack")
	private.Tags[policy.TagProject] = "PRIV"
	local := memory.New(token, private)
	loader := policytest.Loader(local)
	loader.Configuration.ProjectChecks = true
	loader.Profiles = policytest.Profiles(t, policytest.KindsFileOf(slackKindJSON))
	loader = policytest.Bind(loader, st)
	current, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	row := projectaccesstest.Row{Visibility: "private", Owner: "alice@example.com", Listed: []string{"sami@example.com"}, SlackChannels: []string{"C0ALLOWED1"}}
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{"PRIV": row, "TEAM": row}, nil)
	clock := clocktest.New(time.Now().Add(time.Minute))
	client := projectaccess.New(dispatch.URL, dispatch.Account, nil)
	client.UseClock(clock.Now)
	m := &requests.Machine{Store: st, Policy: current, Secrets: local, PendingTTL: 12 * time.Hour, Audience: "broker", Skew: time.Minute, Replay: replayOnce(st),
		Chain: requests.NewChainVerifier(st, "broker", time.Minute, current), AirlockProxyURL: "http://127.0.0.1:13381",
		ProxyRoots: func() string { return "-----BEGIN CERTIFICATE-----\nx\n-----END CERTIFICATE-----\n" }, Projects: client}
	for _, c := range []struct {
		name     string
		projects []string
	}{{"SLACK_TOKEN", nil}, {"SLACK_TOKEN", []string{"PRIV"}}, {"SLACK_TOKEN", []string{"PRIV", "TEAM"}}, {"PRIV_TOKEN", []string{"PRIV"}}} {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		thumbprint, _ := proof.Thumbprint(&key.PublicKey)
		credential, id := uuid.New(), uuid.NewString()
		if _, err := st.Pool.Exec(t.Context(), `insert into launcher_credentials (id, operator, service, host, key_thumbprint, public_jwk, expires_at)
			values ($1,'sami@example.com',null,'devbox-test',$2,'{}'::jsonb, now() + interval '30 days')`, credential, uuid.NewString()); err != nil {
			t.Fatal(err)
		}
		projects := c.projects
		if projects == nil {
			projects = []string{}
		}
		if _, err := st.Pool.Exec(t.Context(), `insert into enrollments (id, kind, runtime_id, operator, thumbprint, subject, launcher_credential_id, lease_expires_at, projects)
			values ($1,'session',$2,'sami@example.com',$3,null,$4, now() + interval '1 hour', $5)`, id, "box-"+id, thumbprint, credential, projects); err != nil {
			t.Fatal(err)
		}
		compact, err := record.Sign(key, "broker", []record.AuthorizationDetail{{Type: "agent_secret", Identifier: c.name, Actions: []string{"inject"}}}, "count", "", nil, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		request, err := m.Create(t.Context(), fixturePrincipal(t, m, id), compact, "")
		if err != nil || request.GrantID == nil {
			t.Fatalf("Create: %+v %v", request, err)
		}
		release, err := m.Values(t.Context(), *request.GrantID, id, requests.ReleaseCall{})
		if err != nil || release.Airlock == nil {
			t.Fatalf("Values: %+v %v", release, err)
		}
		for _, state := range []string{"kept answers", "answers older than 30 s"} {
			if state != "kept answers" {
				clock.Advance(projectaccess.CacheTTL + time.Second)
			} else if _, err := m.AirlockConnection(t.Context(), release.Airlock.ProxyPassword); err != nil {
				t.Fatal(err)
			}
			tracer.take()
			calls := dispatch.Calls()
			if _, err := m.AirlockConnection(t.Context(), release.Airlock.ProxyPassword); err != nil {
				t.Fatal(err)
			}
			said := tracer.take()
			fmt.Printf("S5COUNT %s of %v, %s: %d statements, %d questions to Dispatch\n", c.name, c.projects, state, len(said), dispatch.Calls()-calls)
			for _, s := range said {
				fmt.Printf("S5SAID   %.110s\n", s)
			}
		}
	}
}
GO
export AIRLOCK_PROXY_TEST_PROTOCOL=http/1.1
go -C packages/envoy test -tags testhooks -count=1 -v -run '^TestS5Count$' ./internal/cipher/proxy/ >/tmp/s5c.log 2>&1; rc=$?
grep -E "S5COUNT|S5SAID|FAIL|_test.go:|^ok" /tmp/s5c.log | cut -c1-200 | head -90; echo "S5_COUNT_EXIT $rc"
