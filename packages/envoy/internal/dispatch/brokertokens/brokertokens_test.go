package brokertokens_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/testwait"
)

var everyProfile = brokertokens.Profiles

func newClient(t *testing.T, rig *ciphertest.AccountSessionRig) *brokertokens.Client {
	t.Helper()
	return newClientAs(t, rig, rig.Account)
}

func newClientAs(t *testing.T, rig *ciphertest.AccountSessionRig, account string) *brokertokens.Client {
	t.Helper()
	client, err := brokertokens.New(brokertokens.Config{
		BrokerURL: rig.BrokerURL, ProxyURL: rig.ProxyURL, CAFile: rig.CAFile, Account: account, IAMCredentialsURL: rig.IAMURL,
	})
	require.NoError(t, err)
	return client
}

//nolint:paralleltest // ciphertest.NewAccountSessionRig sets GCE_METADATA_HOST with t.Setenv, and the trade reads the identity token there
func TestBrokerTokensTradeTheConfiguredAccount(t *testing.T) {
	const other = "example-other@example-project.iam.gserviceaccount.com"
	rig := ciphertest.NewAccountSessionRig(t, other)
	grant, err := newClientAs(t, rig, other).Grant(t.Context(), brokertokens.GITHUB_MERGE_BOT_STAGE)
	require.NoError(t, err)
	require.Equal(t, brokertokens.GITHUB_MERGE_BOT_STAGE, rig.PlaceholderProfile(grant.Placeholder))
	_, err = newClientAs(t, rig, ciphertest.AccountSessionWriterAccount).Grant(t.Context(), brokertokens.GITHUB_MERGE_BOT_STAGE)
	require.ErrorContains(t, err, "no entry lists the Google account "+ciphertest.AccountSessionWriterAccount)
}

func TestBrokerTokensRefuseAConfigurationWithNoAccount(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewProcessAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)
	for _, account := range []string{"", " \t"} {
		_, err := brokertokens.New(brokertokens.Config{
			BrokerURL: rig.BrokerURL, ProxyURL: rig.ProxyURL, CAFile: rig.CAFile, Account: account, IAMCredentialsURL: rig.IAMURL,
		})
		require.ErrorContains(t, err, "names no account", "account %q", account)
	}
}

func TestBrokerTokensGrantEachProfileToTheDispatchWriterSession(t *testing.T) {
	rig := ciphertest.NewAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)
	client := newClient(t, rig)
	for _, profile := range everyProfile {
		grant, err := client.Grant(t.Context(), profile)
		require.NoError(t, err)
		require.Equal(t, profile, grant.Profile)
		require.True(t, strings.HasPrefix(grant.Placeholder, "agent-secrets-placeholder-"), "the grant's value is the broker's placeholder")
	}
	requests := rig.Requests()
	require.Len(t, requests, len(everyProfile))
	for i, request := range requests {
		require.Equal(t, []string{everyProfile[i]}, request.Profiles)
		require.Equal(t, ciphertest.AccountSessionWriterService, request.Service)
		require.Equal(t, requests[0].Enrollment, request.Enrollment)
	}
	require.Equal(t, 1, rig.Trades())
}

func TestBrokerTokensGrantNothingToAnotherIdentity(t *testing.T) {
	for _, row := range []struct {
		name  string
		setup func(rig *ciphertest.AccountSessionRig)
		want  string
	}{
		{"an account the broker maps to another service", func(rig *ciphertest.AccountSessionRig) {
			rig.MapAccount(ciphertest.AccountSessionWriterAccount, "box")
		}, "GITHUB_MERGE_BOT_LAND: requester-not-listed"},
		{"an account the broker lists under no service", func(rig *ciphertest.AccountSessionRig) {
			rig.MapAccount(ciphertest.AccountSessionWriterAccount, "")
		}, "no entry lists the Google account " + ciphertest.AccountSessionWriterAccount},
		{"a profile the broker refuses", func(rig *ciphertest.AccountSessionRig) {
			rig.Refuse(brokertokens.GITHUB_MERGE_BOT_LAND, "requester-not-listed")
		}, "GITHUB_MERGE_BOT_LAND: requester-not-listed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := ciphertest.NewAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)
			row.setup(rig)
			_, err := newClient(t, rig).Grant(t.Context(), brokertokens.GITHUB_MERGE_BOT_LAND)
			require.ErrorContains(t, err, row.want)
			require.ErrorContains(t, err, brokertokens.GITHUB_MERGE_BOT_LAND)
		})
	}
}

func TestBrokerTokensRegisterAgainOnceTheSessionEnds(t *testing.T) {
	rig := ciphertest.NewAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)
	client := newClient(t, rig)
	_, err := client.Grant(t.Context(), brokertokens.GITHUB_MERGE_BOT_STAGE)
	require.NoError(t, err)
	client.ForgetGrants()
	_, err = client.Grant(t.Context(), brokertokens.GITHUB_MERGE_BOT_STAGE)
	require.NoError(t, err)
	require.Equal(t, 1, rig.Trades(), "a live session is asked again, not registered again")
	rig.EndSessions()
	client.ForgetGrants()
	_, err = client.Grant(t.Context(), brokertokens.GITHUB_MERGE_BOT_STAGE)
	require.NoError(t, err)
	require.Equal(t, 2, rig.Trades())
	requests := rig.Requests()
	require.NotEqual(t, requests[0].Enrollment, requests[len(requests)-1].Enrollment)
}

func TestBrokerTokensDropTheGrantsOfASessionThatEnded(t *testing.T) {
	rig := ciphertest.NewAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)
	client := newClient(t, rig)
	stage, err := client.Grant(t.Context(), brokertokens.GITHUB_MERGE_BOT_STAGE)
	require.NoError(t, err)
	held, err := client.Grant(t.Context(), brokertokens.GITHUB_MERGE_BOT_STAGE)
	require.NoError(t, err)
	require.Equal(t, stage.Placeholder, held.Placeholder, "a held grant answers again")
	rig.EndSessions()
	_, err = client.Grant(t.Context(), brokertokens.GITHUB_MERGE_BOT_LAND)
	require.NoError(t, err)
	again, err := client.Grant(t.Context(), brokertokens.GITHUB_MERGE_BOT_STAGE)
	require.NoError(t, err)
	require.NotEqual(t, stage.Placeholder, again.Placeholder, "the grant of the ended session was dropped")
	require.Equal(t, brokertokens.GITHUB_MERGE_BOT_STAGE, rig.PlaceholderProfile(again.Placeholder))
	requests := rig.Requests()
	require.Len(t, requests, 3)
	require.NotEqual(t, requests[0].Enrollment, requests[1].Enrollment)
	require.Equal(t, requests[1].Enrollment, requests[2].Enrollment, "the dropped profile is asked on the new session")
}

func TestBrokerTokensAskAgainForAGrantOnceItEnds(t *testing.T) {
	rig := ciphertest.NewAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)
	rig.GrantLifetime(brokertokens.GITHUB_MERGE_BOT_STAGE, 30*time.Second)
	client := newClient(t, rig)
	now := time.Now()
	client.SetClock(func() time.Time { return now })
	stage, err := client.Grant(t.Context(), brokertokens.GITHUB_MERGE_BOT_STAGE)
	require.NoError(t, err)
	require.WithinDuration(t, now.Add(30*time.Second), stage.ExpiresAt, 5*time.Second, "the release names the grant's end")
	land, err := client.Grant(t.Context(), brokertokens.GITHUB_MERGE_BOT_LAND)
	require.NoError(t, err)
	require.True(t, land.ExpiresAt.IsZero(), "a grant that lasts as long as its session")

	now = stage.ExpiresAt.Add(-time.Second)
	held, err := client.Grant(t.Context(), brokertokens.GITHUB_MERGE_BOT_STAGE)
	require.NoError(t, err)
	require.Equal(t, stage.Placeholder, held.Placeholder, "the grant answers again before it ends")
	require.Len(t, rig.Requests(), 2)

	now = stage.ExpiresAt
	again, err := client.Grant(t.Context(), brokertokens.GITHUB_MERGE_BOT_STAGE)
	require.NoError(t, err)
	require.NotEqual(t, stage.Placeholder, again.Placeholder, "the Grant after the grant's end asked the broker again")
	heldLand, err := client.Grant(t.Context(), brokertokens.GITHUB_MERGE_BOT_LAND)
	require.NoError(t, err)
	require.Equal(t, land.Placeholder, heldLand.Placeholder, "a grant that names no end answers again within grantReuse")
	requests := rig.Requests()
	require.Len(t, requests, 3)
	require.Equal(t, []string{brokertokens.GITHUB_MERGE_BOT_STAGE}, requests[2].Profiles)
}

func TestBrokerTokensGrantWaiterGivesUpWithItsContext(t *testing.T) {
	rig := ciphertest.NewAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)
	client := newClient(t, rig)
	taken, resume := rig.StallTrades()
	holder := make(chan error, 1)
	go func() {
		_, err := client.Grant(t.Context(), brokertokens.GITHUB_MERGE_BOT_STAGE)
		holder <- err
	}()
	testwait.Receive(t, "the broker taking the holder's trade", taken)

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	waiter := make(chan error, 1)
	began := time.Now()
	go func() {
		_, err := client.Grant(ctx, brokertokens.GITHUB_MERGE_BOT_LAND)
		waiter <- err
	}()
	err := testwait.Receive(t, "the waiter's answer once its own context ended", waiter)
	require.Less(t, time.Since(began), 10*time.Second, "the waiter answered at its own context's end, not once the holder's trade gave up")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.ErrorContains(t, err, brokertokens.GITHUB_MERGE_BOT_LAND)

	resume()
	require.NoError(t, testwait.Receive(t, "the holder's grant once its trade was answered", holder))
	requests := rig.Requests()
	require.Len(t, requests, 1)
	require.Equal(t, []string{brokertokens.GITHUB_MERGE_BOT_STAGE}, requests[0].Profiles)
}

func TestBrokerTokensProbeReadsEachRepositoryThroughTheProxy(t *testing.T) {
	rig := ciphertest.NewAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)
	rig.GitHub("api.github.test")
	rig.Refuse(brokertokens.GITHUB_DISPATCH_CHECKS, "requester-not-listed")
	client := newClient(t, rig)
	failed := client.Probe(t.Context(), "https://api.github.test", []string{"cybermonklabs/legion"}, everyProfile[:5])
	require.Len(t, failed, 1)
	require.ErrorContains(t, failed[brokertokens.GITHUB_DISPATCH_CHECKS], "requester-not-listed")
	var read []string
	for _, r := range rig.Reads() {
		require.Equal(t, "cybermonklabs/legion", r.Repo)
		read = append(read, r.Profile)
	}
	require.Equal(t, everyProfile[:4], read)
	for _, seen := range rig.Seen() {
		require.Equal(t, "api.github.test", seen.Host)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.github.test/repos/cybermonklabs/legion", nil)
	require.NoError(t, err)
	_, err = client.HTTPClient().Do(req)
	require.ErrorContains(t, err, "carries no grant")
}

func TestBrokerTokensUnansweredTellsAnOutageFromARefusal(t *testing.T) {
	const profile = brokertokens.GITHUB_MERGE_BOT_STAGE
	gitHubAnswers := func(status int) func(*testing.T, *ciphertest.AccountSessionRig) {
		return func(_ *testing.T, rig *ciphertest.AccountSessionRig) {
			rig.Upstream("api.github.test", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
		}
	}
	tradeAnswers := func(status int, body string) func(*testing.T, *ciphertest.AccountSessionRig) {
		return func(_ *testing.T, rig *ciphertest.AccountSessionRig) {
			rig.StopTrades(func(w http.ResponseWriter) {
				w.WriteHeader(status)
				_, _ = io.WriteString(w, body)
			})
		}
	}
	var httpClient *http.Client
	answering := func(t *testing.T, status int) *httptest.Server {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Metadata-Flavor", "Google")
			w.WriteHeader(status)
		}))
		t.Cleanup(server.Close)
		return server
	}
	identityAnswers := func(status int) func(*testing.T, *ciphertest.AccountSessionRig) {
		return func(t *testing.T, rig *ciphertest.AccountSessionRig) { rig.IAMURL = answering(t, status).URL }
	}
	metadataAnswers := func(status int) func(*testing.T, *ciphertest.AccountSessionRig) {
		return func(t *testing.T, _ *ciphertest.AccountSessionRig) {
			t.Setenv("GCE_METADATA_HOST", answering(t, status).Listener.Addr().String())
		}
	}
	for name, tc := range map[string]struct {
		arrange func(*testing.T, *ciphertest.AccountSessionRig)
		want    bool
	}{
		"Google's identity service answers 503": {identityAnswers(http.StatusServiceUnavailable), true},
		"Google's identity service answers 429": {identityAnswers(http.StatusTooManyRequests), true},
		"Google's identity service answers 403": {identityAnswers(http.StatusForbidden), false},
		"the metadata server answers 503":       {metadataAnswers(http.StatusServiceUnavailable), true},
		"the metadata server answers 404":       {metadataAnswers(http.StatusNotFound), false},
		"the broker closes the connection": {func(_ *testing.T, rig *ciphertest.AccountSessionRig) {
			rig.StopAnswering(func(http.ResponseWriter) { panic(http.ErrAbortHandler) })
		}, true},
		"the broker answers 503": {func(_ *testing.T, rig *ciphertest.AccountSessionRig) {
			rig.StopAnswering(func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) })
		}, true},
		"the broker refuses the profile": {func(_ *testing.T, rig *ciphertest.AccountSessionRig) {
			rig.Refuse(profile, "requester-not-listed")
		}, false},
		"the token endpoint answers 503":                    {tradeAnswers(http.StatusServiceUnavailable, ""), true},
		"the token endpoint answers 429":                    {tradeAnswers(http.StatusTooManyRequests, ""), true},
		"the token endpoint answers 400 invalid_dpop_proof": {tradeAnswers(http.StatusBadRequest, `{"error":"invalid_dpop_proof"}`), false},
		"the token endpoint answers 400 with no code":       {tradeAnswers(http.StatusBadRequest, ""), false},
		"the proxy answers the tunnel 503": {func(_ *testing.T, rig *ciphertest.AccountSessionRig) {
			rig.StopTunnels(func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) })
		}, true},
		"the proxy answers the tunnel 403": {func(_ *testing.T, rig *ciphertest.AccountSessionRig) {
			rig.StopTunnels(func(w http.ResponseWriter) { w.WriteHeader(http.StatusForbidden) })
		}, false},
		"the metadata server's answer breaks off": {func(t *testing.T, _ *ciphertest.AccountSessionRig) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Metadata-Flavor", "Google")
				w.Header().Set("Content-Length", "100")
				_, _ = io.WriteString(w, `{"access_token":`)
			}))
			t.Cleanup(server.Close)
			t.Setenv("GCE_METADATA_HOST", server.Listener.Addr().String())
		}, true},
		"the identity service drops the request over HTTP/2": {func(t *testing.T, rig *ciphertest.AccountSessionRig) {
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
			server.EnableHTTP2 = true
			server.StartTLS()
			t.Cleanup(server.Close)
			rig.IAMURL, httpClient = server.URL, server.Client()
		}, true},
		"GitHub answers 502": {gitHubAnswers(http.StatusBadGateway), true},
		"GitHub answers 404": {gitHubAnswers(http.StatusNotFound), false},
		"the proxy's authority is not known": {func(_ *testing.T, rig *ciphertest.AccountSessionRig) {
			rig.CAFile = ciphertest.NewAccountSessionRig(t, ciphertest.AccountSessionWriterAccount).CAFile
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			rig := ciphertest.NewAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)
			rig.GitHub("api.github.test")
			httpClient = nil
			tc.arrange(t, rig)
			client, err := brokertokens.New(brokertokens.Config{
				BrokerURL: rig.BrokerURL, ProxyURL: rig.ProxyURL, CAFile: rig.CAFile, Account: rig.Account, IAMCredentialsURL: rig.IAMURL, HTTP: httpClient,
			})
			require.NoError(t, err)
			err = client.Probe(t.Context(), "https://api.github.test", []string{"acme/widgets"}, []string{profile})[profile]
			require.Error(t, err)
			require.Equal(t, tc.want, brokertokens.Unanswered(err), "%v", err)
		})
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.github.test/repos/acme/widgets", nil)
	require.NoError(t, err)
	_, err = newClient(t, ciphertest.NewAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)).HTTPClient().Do(req)
	require.ErrorContains(t, err, "carries no grant")
	require.False(t, brokertokens.Unanswered(err), "a request the client itself refused")
	require.False(t, brokertokens.Unanswered(nil))
}

// TestBrokerTokensDeniedTellsTheBrokersDenialFromEveryOtherFailure: a Grant can fail where the
// broker decided nothing about the profile, as where it refuses the caller's session, holds the
// request for an approver, does not answer, or answers UNKNOWN_SECRET, which it also answers for a
// name it could not reread from its store, and the same ask can succeed later. Denied reports only a
// request the broker's policy refused, which asking again will not change: a denied request, or a
// profile its policy does not serve to the caller. Each failure comes at the request for the grant,
// after the client holds a live session.
//
// It fails where a refused session, a held request, an outage or UNKNOWN_SECRET reads as a denial,
// or where the policy's refusal does not.
//
//nolint:paralleltest // ciphertest.NewAccountSessionRig sets GCE_METADATA_HOST with t.Setenv, and the grant reads the identity token there
func TestBrokerTokensDeniedTellsTheBrokersDenialFromEveryOtherFailure(t *testing.T) {
	const profile = brokertokens.GITHUB_MERGE_BOT_STAGE_WORKFLOWS
	requestAnswers := func(status int, code string) func(*ciphertest.AccountSessionRig) {
		return func(rig *ciphertest.AccountSessionRig) {
			rig.StopRequests(func(w http.ResponseWriter) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				if code != "" {
					_, _ = fmt.Fprintf(w, `{"code":%q,"error":"the policy's answer for %s"}`, code, profile)
				}
			})
		}
	}
	for name, tc := range map[string]struct {
		arrange func(*ciphertest.AccountSessionRig)
		want    bool
	}{
		"the broker denies the request":                               {func(rig *ciphertest.AccountSessionRig) { rig.Refuse(profile, "requester-not-listed") }, true},
		"the broker's policy refuses the profile":                     {requestAnswers(http.StatusForbidden, "PROFILE_REFUSED"), true},
		"the broker's policy serves the name as profiles":             {requestAnswers(http.StatusForbidden, "SERVED_ONLY_AS_PROFILES"), true},
		"the broker does not know the profile or could not reread it": {requestAnswers(http.StatusBadRequest, "UNKNOWN_SECRET"), false},
		"the broker holds the request for an approver":                {func(rig *ciphertest.AccountSessionRig) { rig.Hold(profile) }, false},
		"the broker answers 401":                                      {requestAnswers(http.StatusUnauthorized, ""), false},
		"the broker answers 403 with no policy's refusal":             {requestAnswers(http.StatusForbidden, ""), false},
		"the broker answers 403 PROOF_INVALID":                        {requestAnswers(http.StatusForbidden, "PROOF_INVALID"), false},
		"the broker answers 503":                                      {requestAnswers(http.StatusServiceUnavailable, ""), false},
		"the broker closes the connection at the request": {func(rig *ciphertest.AccountSessionRig) {
			rig.StopRequests(func(http.ResponseWriter) { panic(http.ErrAbortHandler) })
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			rig := ciphertest.NewAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)
			tc.arrange(rig)
			_, err := newClient(t, rig).Grant(t.Context(), profile)
			require.Error(t, err)
			require.Equal(t, tc.want, brokertokens.Denied(err), "%v", err)
		})
	}
	require.False(t, brokertokens.Denied(nil))
}

func TestBrokerTokensClientSpeaksHTTP1Alone(t *testing.T) {
	rig := ciphertest.NewAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)
	wrapper, ok := newClient(t, rig).HTTPClient().Transport.(*brokertokens.PolicyProxyTransport)
	require.True(t, ok, "the client's transport retries stale policy refusals")
	transport := wrapper.Transport
	require.NotNil(t, transport.Protocols)
	require.True(t, transport.Protocols.HTTP1(), "HTTP/1.1")
	require.False(t, transport.Protocols.HTTP2(), "no HTTP/2")
	require.False(t, transport.Protocols.UnencryptedHTTP2(), "no unencrypted HTTP/2")
	require.NotNil(t, transport.TLSNextProto, "an empty TLSNextProto, not the default")
	require.Empty(t, transport.TLSNextProto, "no protocol after TLS but HTTP/1.1")
}

func TestBrokerTokensClientKeepsEachTunnelToItsGrant(t *testing.T) {
	rig := ciphertest.NewAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)
	rig.GitHub("api.github.test")
	client := newClient(t, rig)
	httpClient := client.HTTPClient()
	t.Cleanup(httpClient.CloseIdleConnections)
	read := func(ctx context.Context, token string) (int, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.test/repos/cybermonklabs/legion", nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := httpClient.Do(req)
		if err != nil {
			return 0, err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode, resp.Body.Close()
	}
	profiles := []string{brokertokens.GITHUB_MERGE_BOT_STAGE, brokertokens.GITHUB_MERGE_BOT_LAND}
	var last brokertokens.Grant
	for _, profile := range profiles {
		grant, err := client.Grant(t.Context(), profile)
		require.NoError(t, err)
		status, err := read(brokertokens.WithGrant(t.Context(), grant), grant.Placeholder)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, status, "the call under %s", profile)
		last = grant
	}
	want := []ciphertest.AccountSessionTunnel{{Host: "api.github.test", Profile: profiles[0]}, {Host: "api.github.test", Profile: profiles[1]}}
	require.Equal(t, want, rig.Tunnels(), "each call's tunnel opened with its own grant")
	var readWith []string
	for _, r := range rig.Reads() {
		readWith = append(readWith, r.Profile)
	}
	require.Equal(t, profiles, readWith, "GitHub saw each call with its own grant's token")

	_, err := read(t.Context(), last.Placeholder)
	require.ErrorIs(t, err, brokertokens.ErrNoGrant)
	require.Equal(t, want, rig.Tunnels(), "the call under no grant opened no tunnel")
	require.Len(t, rig.Reads(), len(profiles), "the call under no grant reached nothing")
}

func TestBrokerTokensPushThroughTheProxy(t *testing.T) {
	rig := ciphertest.NewAccountSessionRig(t, ciphertest.AccountSessionWriterAccount)
	origin := newHTTPOrigin(t, rig)
	grant, err := newClient(t, rig).Grant(t.Context(), brokertokens.GITHUB_MERGE_BOT_STAGE)
	require.NoError(t, err)
	worker := httptest.NewServer(conflicts.NewHandler(t.TempDir(), "https://github.test", 2))
	t.Cleanup(worker.Close)
	stage := conflicts.NewClient(worker.URL, worker.Client())
	request := func(n int, proxy *conflicts.Proxy, expect string) conflicts.StageRequest {
		return conflicts.StageRequest{
			Repo: "o/r", Token: grant.Placeholder, Base: origin.head, Members: []conflicts.StageMember{{Number: 1, Head: origin.member}},
			Push: expect != "", ExpectSHA: expect, Proxy: proxy,
			Ref: "automation/merge-bot/0190d1a4-9c2b-7def-8abc-0123456789ab/" + string(rune('0'+n)),
		}
	}
	airlock := &conflicts.Proxy{URL: grant.ProxyURL(), CA: string(grant.CAPEM())}
	built, err := stage.Stage(t.Context(), request(1, airlock, ""))
	require.NoError(t, err)
	require.Nil(t, built.Conflict)
	answer, err := stage.Stage(t.Context(), request(1, airlock, built.SHA))
	require.NoError(t, err)
	require.True(t, answer.Pushed)
	require.Equal(t, built.SHA, origin.ref("automation/merge-bot/0190d1a4-9c2b-7def-8abc-0123456789ab/1"))
	var pushed bool
	for _, seen := range rig.Seen() {
		require.Equal(t, brokertokens.GITHUB_MERGE_BOT_STAGE, seen.Profile)
		pushed = pushed || seen.Method == http.MethodPost && strings.HasSuffix(seen.Path, "/git-receive-pack")
	}
	require.True(t, pushed, "the push went through the proxy")
	require.NotEmpty(t, origin.passwords())
	for _, password := range origin.passwords() {
		require.Equal(t, brokertokens.GITHUB_MERGE_BOT_STAGE, rig.TokenProfile(password), "the origin sees the profile's token, never the placeholder")
	}

	before := len(origin.passwords())
	_, err = stage.Stage(t.Context(), request(2, nil, built.SHA))
	require.Error(t, err, "a push with the placeholder and no proxy")
	_, err = stage.Stage(t.Context(), request(3, &conflicts.Proxy{URL: grant.ProxyURL(), CA: otherAuthority(t)}, built.SHA))
	require.Error(t, err, "a push that trusts another authority than the proxy's")
	require.Len(t, origin.passwords(), before, "neither control reached the origin")
	require.Empty(t, origin.ref("automation/merge-bot/0190d1a4-9c2b-7def-8abc-0123456789ab/3"))
}

type httpOrigin struct {
	bare, head, member string

	mu   sync.Mutex
	seen []string
}

func (o *httpOrigin) passwords() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.seen)
}

func (o *httpOrigin) ref(ref string) string {
	out, err := gitCommand(o.bare, "rev-parse", "--verify", "--quiet", "refs/heads/"+ref).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func newHTTPOrigin(t *testing.T, rig *ciphertest.AccountSessionRig) *httpOrigin {
	t.Helper()
	root := t.TempDir()
	o := &httpOrigin{bare: filepath.Join(root, "o", "r.git")}
	work := t.TempDir()
	mustGit(t, "", "init", "--quiet", "--bare", "--initial-branch=main", o.bare)
	for _, setting := range [][2]string{{"http.receivepack", "true"}, {"uploadpack.allowFilter", "true"}, {"uploadpack.allowAnySHA1InWant", "true"}} {
		mustGit(t, o.bare, "config", setting[0], setting[1])
	}
	mustGit(t, work, "init", "--quiet", "--initial-branch=main")
	require.NoError(t, os.WriteFile(filepath.Join(work, "README"), []byte("origin\n"), 0o600))
	mustGit(t, work, "add", "README")
	mustGit(t, work, "commit", "--quiet", "-m", "origin")
	mustGit(t, work, "push", "--quiet", o.bare, "main")
	o.head = strings.TrimSpace(mustGit(t, work, "rev-parse", "HEAD"))
	require.NoError(t, os.WriteFile(filepath.Join(work, "member"), []byte("member\n"), 0o600))
	mustGit(t, work, "add", "member")
	mustGit(t, work, "commit", "--quiet", "-m", "member")
	mustGit(t, work, "push", "--quiet", o.bare, "HEAD:refs/heads/feature")
	o.member = strings.TrimSpace(mustGit(t, work, "rev-parse", "HEAD"))
	execPath := strings.TrimSpace(mustGit(t, "", "--exec-path"))
	backend := &cgi.Handler{Path: filepath.Join(execPath, "git-http-backend"), Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_NOSYSTEM=1"}}
	rig.Upstream("github.test", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, password, ok := r.BasicAuth()
		if !ok || rig.TokenProfile(password) != brokertokens.GITHUB_MERGE_BOT_STAGE {
			w.Header().Set("WWW-Authenticate", `Basic realm="github"`)
			http.Error(w, "Bad credentials", http.StatusUnauthorized)
			return
		}
		o.mu.Lock()
		o.seen = append(o.seen, password)
		o.mu.Unlock()
		backend.ServeHTTP(w, r)
	}))
	return o
}

func gitCommand(dir string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com"}
	return cmd
}

func mustGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := gitCommand(dir, args...).CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
	return string(out)
}

func otherAuthority(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "another authority"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}
