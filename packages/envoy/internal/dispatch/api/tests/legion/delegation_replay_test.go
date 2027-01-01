//go:build testhooks

package legion_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func delegationOrdinarySubjectToken(t *testing.T, rig *testserver.DelegationAPIRig) (string, *testserver.BrokerCaller) {
	t.Helper()
	fixture := rig.BrokerFixture
	subject := fixture.Subject
	response := ciphertest.TokenForm(t, fixture.Broker.URL, subject.Key,
		ciphertest.PodExchangeForm(fixture.Broker.MintSubjectToken(t, subject.Account, subject.PodUID), subject.Session))
	if response.Status != http.StatusOK || response.AccessToken == "" {
		t.Fatalf("subject's ordinary pod token = %d %s; want 200 and access token", response.Status, response.Body)
	}
	return response.AccessToken, testserver.DelegationCaller(t, subject.Key)
}

func delegationSecondSubject(t *testing.T, rig *testserver.DelegationAPIRig, session, account string) *testserver.DelegationAPIRig {
	t.Helper()
	subject := rig.BrokerFixture.RegisterSubject(t, session, account)
	response := rig.BrokerFixture.Trade(t, subject.Session)
	if response.Status != http.StatusOK || response.AccessToken == "" {
		t.Fatalf("real delegation for second subject %q = %d %s; want access token", subject.Session, response.Status, response.Body)
	}
	copy := *rig
	copy.Token, copy.Subject, copy.Person, copy.Service = response.AccessToken, subject.Session, subject.Person, subject.Service
	return &copy
}

func TestDelegationReplayIsolation(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDelegationAPIRig(t)
	own := testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "Delegation request key isolation")
	other := delegationSecondSubject(t, rig, "acme-second-subject", ciphertest.DelegationAccount)
	ordinaryToken, ordinaryCaller := delegationOrdinarySubjectToken(t, rig)

	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		t.Run(prefix, func(t *testing.T) {
			path := prefix + "/issues/" + own.Issue + "/comments"
			key := "delegation-isolation-" + strings.TrimPrefix(prefix, "/api/")
			body := map[string]any{"body": "The same intent under three distinct credentials: " + prefix}
			operation := apitest.DelegationOperation{Name: "first delegated comment", Method: http.MethodPost, Path: path, Body: body, Kind: "comment", Event: "comment.created"}
			first := rig.Send(t, http.MethodPost, path, body, key)
			firstID := rig.RequireRecordedOperation(t, operation, first)
			beforeRetry := delegationEffectSnapshot(t, rig)
			retry := rig.Send(t, http.MethodPost, path, body, key)
			requireDelegationReplay(t, "same-delegation retry", first, retry)
			delegationUnchanged(t, rig, beforeRetry, "same-delegation retry")

			second := other.Send(t, http.MethodPost, path, body, key)
			secondID := other.RequireRecordedOperation(t, operation, second)
			if apitest.Replayed(second) || secondID == firstID {
				t.Fatalf("second subject replayed the first subject's actor: %d %s", second.Code, second.Body.String())
			}

			ordinaryRequest := ordinaryCaller.Presenting(t, http.MethodPost, path, ordinaryToken, body)
			ordinaryRequest.Header.Set(contracts.IdempotencyKeyHeader, key)
			ordinary := rig.Serve(ordinaryRequest)
			apitest.RequireDelegationStatus(t, "ordinary subject under delegated key", ordinary, http.StatusCreated)
			self := apitest.DecodeBody[model.Comment](t, ordinary)
			if apitest.Replayed(ordinary) || self.ID == firstID || self.ID == secondID || self.Author.ID != rig.Subject ||
				!self.Author.Proven || self.Author.Act == nil || self.Author.Act.Session != rig.Subject || !self.Author.Act.SessionProven {
				t.Fatalf("ordinary subject got a delegated actor or replay: %s", ordinary.Body.String())
			}
			var records, events int
			if err := rig.Database.Pool.QueryRow(t.Context(), `
				select (select count(*) from comments where body = $1),
				       (select count(*) from events where type = 'comment.created' and payload->>'body' = $1)
			`, body["body"]).Scan(&records, &events); err != nil {
				t.Fatal(err)
			}
			if records != 3 || events != 3 || delegationKeyCount(t, rig.Database, key) != 3 {
				t.Fatalf("three isolated credentials wrote records=%d events=%d keys=%d; want 3 each", records, events, delegationKeyCount(t, rig.Database, key))
			}

			routeKey := "forbidden-route-replay-" + strings.TrimPrefix(prefix, "/api/")
			patchBody := map[string]any{"title": "Ordinary session's allowed issue edit " + prefix}
			seed := ordinaryCaller.Presenting(t, http.MethodPatch, prefix+"/issues/"+own.Issue, ordinaryToken, patchBody)
			seed.Header.Set(contracts.IdempotencyKeyHeader, routeKey)
			apitest.RequireDelegationStatus(t, "ordinary route replay seed", rig.Serve(seed), http.StatusOK)
			before := delegationEffectSnapshot(t, rig)
			requireDelegationRefusal(t, "forbidden route under stored key", rig.Send(t, http.MethodPatch, prefix+"/issues/"+own.Issue, patchBody, routeKey))
			delegationUnchanged(t, rig, before, "forbidden keyed route")
		})
	}

	t.Run("state before existing response", func(t *testing.T) {
		scene := rig.Scene(t, own)
		path, key := "/api/v2/comments/"+scene.Comment+"/state", "delegated-state-key"
		resolved := rig.Send(t, http.MethodPut, path, map[string]any{"state": "resolved"}, key)
		rig.RequireRecordedOperation(t, apitest.DelegationOperation{Name: "resolved state seed", Kind: "resolution", Event: "comment.resolved"}, resolved)
		for _, state := range []string{"open", "accepted", "rejected"} {
			before := delegationEffectSnapshot(t, rig)
			requireDelegationRefusal(t, state+" with stored resolution response", rig.Send(t, http.MethodPut, path, map[string]any{"state": state}, key))
			delegationUnchanged(t, rig, before, "forbidden keyed state")
		}
	})
}
