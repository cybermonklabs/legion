package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type afterBrokerProofSpend func(context.Context, string, string, string, string, string, time.Time) (bool, error)

func (f afterBrokerProofSpend) CheckAndSetDPoPProofUsed(ctx context.Context, jti, jkt, nonce, htm, htu string, expires time.Time) (bool, error) {
	return f(ctx, jti, jkt, nonce, htm, htu, expires)
}

func TestDispatchRechecksStandingThatAgesWhileRecordingTheProof(t *testing.T) {
	t.Parallel()
	requireHoldDatabase(t)
	for _, row := range []struct {
		name string
		held bool
		want int
	}{
		{"now held", true, http.StatusUnauthorized},
		{"still not held", false, http.StatusOK},
	} {
		t.Run(row.name, func(t *testing.T) {
			const token = "token-whose-proof-outlasts-its-standing"
			key := newBrokerCaller(t)
			clk := clocktest.New(time.Now())
			answer := ciphertoken.Introspection{
				Active: true, Session: brokerTestSession, Service: "example-fleet",
				ProjectScope: ciphertoken.ProjectScopePerson, Scope: "dispatch.write",
				ExpiresAt: clk.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)),
				ClientID: ciphertoken.ExchangeClientID, Thumbprint: key.jkt,
			}
			broker := ciphertokentest.NewStubBroker(t)
			handler, _, deps := newTestServer(t, testServerOptions{
				brokerTokens: stubBrokerTokens(t, broker, func(o *ciphertoken.Options) {
					o.Now = clk.Now
					spend := o.Replay.CheckAndSetDPoPProofUsed
					o.Replay = afterBrokerProofSpend(func(ctx context.Context, jti, jkt, nonce, htm, htu string, expires time.Time) (bool, error) {
						used, err := spend(ctx, jti, jkt, nonce, htm, htu, expires)
						fresh := answer
						fresh.Held = row.held
						broker.Says(token, fresh)
						clk.Advance(2 * time.Millisecond)
						return used, err
					})
				}),
			})
			broker.Says(token, answer)
			request := key.presenting(t, http.MethodGet, "/api/v1/whoami", token, nil)
			if _, _, err := deps.BrokerTokens.LiveKeptUntil(t.Context(), request); err != nil {
				t.Fatal(err)
			}
			clk.Advance(time.Duration(*answer.ValidFor)*time.Second - time.Millisecond)
			response := httpServe(handler, request)
			if response.Code != row.want || (row.held && gateRefusalOf(response).Code != apicode.MembershipHeld.V1Name()) {
				t.Fatalf("after proof recording crossed the deadline: status %d %s; want status %d", response.Code, response.Body.String(), row.want)
			}
			if calls := broker.Count(); calls != 2 {
				t.Fatalf("introspection calls = %d; want the original answer and a new one after proof recording", calls)
			}
		})
	}
}
