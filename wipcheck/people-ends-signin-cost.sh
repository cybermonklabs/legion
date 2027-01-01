#!/usr/bin/env bash
# people-ends-signin-cost.sh: what the question for an end costs a session's sign-in, at four distances to the login's database
set -uo pipefail
export GOMAXPROCS=8
cat > packages/envoy/cmd/cipherd/zz_signin_cost_test.go <<'GOTEST'
//go:build unix

package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

func delayed(half time.Duration) func(context.Context, net.Conn, net.Conn) {
	type chunk struct {
		due   time.Time
		bytes []byte
	}
	one := func(from, to net.Conn) {
		queue := make(chan chunk, 4096)
		go func() {
			defer close(queue)
			for {
				buffer := make([]byte, 32<<10)
				n, err := from.Read(buffer)
				if n > 0 {
					queue <- chunk{time.Now().Add(half), buffer[:n]}
				}
				if err != nil {
					return
				}
			}
		}()
		for c := range queue {
			time.Sleep(time.Until(c.due))
			if _, err := to.Write(c.bytes); err != nil {
				return
			}
		}
	}
	return func(_ context.Context, client, server net.Conn) {
		if half == 0 {
			go func() { _, _ = io.Copy(server, client); _ = server.Close() }()
			_, _ = io.Copy(client, server)
			return
		}
		go func() { one(client, server); _ = server.Close() }()
		one(server, client)
	}
}

func TestZZSignInCost(t *testing.T) {
	const sessions, workers, rounds = 3000, 64, 3
	key := proofKey(t)
	thumbprint, _ := ciphertest.Thumbprint(&key.PublicKey)
	type signIn struct {
		answer oauthwire.Introspection
		req    natscallout.Request
	}
	all := make([]signIn, sessions)
	answers := map[string]oauthwire.Introspection{}
	for i := range all {
		name := fmt.Sprintf("ses_%05d", i)
		token := "token-of-" + name
		all[i] = signIn{oauthwire.Introspection{Active: true, Session: name, Person: "ada@example.com", ClientID: ciphertoken.ExchangeClientID,
			ProjectScope: ciphertoken.ProjectScopePerson, Thumbprint: thumbprint, ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)),
			Path: oauthwire.SessionPath{Path: "legacy", Programs: []string{"legacy", "native"}}, Records: oauthwire.TokenRecords{Request: name, Pod: uuid.NewString()}},
			natscallout.Request{UserNkey: "UUSER", ServerID: "NSERVER", Nonce: "nonce", Token: token, Host: "127.0.0.1"}}
		answers[token] = all[i].answer
	}
	public, private, _ := ed25519.GenerateKey(nil)
	signedAt := time.Now().UTC().Truncate(time.Second)
	held := natshold.Reading{Gen: 1, Phase: "released", SignedAt: signedAt}
	held.Sig, _ = signedrecord.Sign(private, signedrecord.HoldRow(held.Gen, held.Phase, held.HoldID, held.SignedAt))
	databaseURL := storetest.DatabaseURL(t)
	for _, trip := range []time.Duration{0, 2 * time.Millisecond, 10 * time.Millisecond, 20 * time.Millisecond} {
		address, _ := storetest.Relay(t, databaseURL, "disable", delayed(trip/2))
		login, err := logindb.Open(t.Context(), config.NATSLoginDatabaseVariable, address, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if due, err := login.MigrationDue(t.Context()); err != nil {
			t.Fatal(err)
		} else if due {
			if err := login.Migrate(t.Context()); err != nil {
				t.Fatal(err)
			}
			for i := range 200 {
				if _, err := (ends.Store{Pool: login.Pool, Schema: login.Schema}).EndPod(t.Context(), uuid.NewString(), "example", "example"); err != nil {
					t.Fatal(i, err)
				}
			}
		}
		paths, err := login.OpenPool("the paths", 8, preparesASignIn(login.Schema))
		if err != nil {
			t.Fatal(err)
		}
		holds, err := login.OpenPool("the hold", 2, natshold.Store{Schema: login.Schema}.PrepareRead)
		if err != nil {
			t.Fatal(err)
		}
		login.PreparePools(t.Context())
		base := natscallout.Deps{
			Introspect: func(_ context.Context, token string) (oauthwire.Introspection, error) { return answers[token], nil },
			Paths: func(ctx context.Context, l sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
				return sessionpath.Store{Pool: paths, Schema: login.Schema}.Admit(ctx, sessionpath.Rules{Offer: sessionpath.Offered}, l)
			},
		}
		run := func(deps natscallout.Deps, at int) (took time.Duration, each []time.Duration, refused map[string]int) {
			for i := range all {
				signed, err := cipherclient.ConnectionProofAt(key, all[i].req.Token, "nonce", time.Now())
				if err != nil {
					t.Fatal(err)
				}
				all[i].req.Sig = base64.RawURLEncoding.EncodeToString([]byte(signed))
			}
			var next atomic.Int64
			var mu sync.Mutex
			refused = map[string]int{}
			var working sync.WaitGroup
			began := time.Now()
			for range at {
				working.Go(func() {
					for {
						i := int(next.Add(1)) - 1
						if i >= len(all) || at == 1 && i >= 150 {
							return
						}
						ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
						asked := time.Now()
						_, err := natscallout.Decide(ctx, deps, nil, all[i].req)
						lasted := time.Since(asked)
						cancel()
						mu.Lock()
						each = append(each, lasted)
						if err != nil {
							refused[err.Error()]++
						}
						mu.Unlock()
					}
				})
			}
			working.Wait()
			took = time.Since(began)
			slices.Sort(each)
			return took, each, refused
		}
		run(base, workers)
		for _, hold := range []bool{false, true} {
			for _, at := range []int{1, workers} {
				for round := range rounds {
					for _, asks := range []bool{false, true} {
						deps := base
						if hold {
							deps.Hold = natscallout.NewHoldView(func(ctx context.Context) (natshold.Reading, bool, error) {
								_, _, err := natshold.Read(ctx, holds, login.Schema)
								return held, true, err
							}, []ed25519.PublicKey{public}, nil, nil)
						}
						if asks {
							deps.Ended = ends.Store{Pool: paths, Schema: login.Schema}.IsEnded
						}
						took, each, refused := run(deps, at)
						t.Logf("COST trip=%s hold=%t at_once=%d round=%d asks_ends=%t signins=%d per_second=%.0f p50=%s p99=%s max=%s refused=%v", trip, hold, at, round, asks,
							len(each), float64(len(each))/took.Seconds(), each[len(each)/2].Round(10*time.Microsecond), each[len(each)*99/100].Round(10*time.Microsecond), each[len(each)-1].Round(10*time.Microsecond), refused)
					}
				}
			}
		}
		paths.Close()
		holds.Close()
		login.Close()
	}
}
GOTEST
go -C packages/envoy test -tags testhooks -count=1 -timeout 25m -v -run '^TestZZSignInCost$' ./cmd/cipherd 2>&1 | grep -E 'COST|^ok|FAIL|panic|zz_|undefined|cannot|_test.go'
printf 'ENDS_COST_EXIT %d\n' "${PIPESTATUS[0]}"
