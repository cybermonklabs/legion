package brokertokens_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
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

	"github.com/sjawhar/envoy/internal/accountsession/accountsessiontest"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// everyProfile is each profile the package names, in the order the tests ask for them.
var everyProfile = brokertokens.Profiles

func newClient(t *testing.T, rig *accountsessiontest.Rig) *brokertokens.Client {
	t.Helper()
	client, err := brokertokens.New(brokertokens.Config{
		BrokerURL: rig.BrokerURL, ProxyURL: rig.ProxyURL, CAFile: rig.CAFile, IAMCredentialsURL: rig.IAMURL,
	})
	require.NoError(t, err)
	return client
}

// Each grant is one request that names its profile alone, from a session the broker made of
// Dispatch's account's identity token and so serves as dispatch-writer; one session serves them all.
func TestBrokerTokensGrantEachProfileToTheDispatchWriterSession(t *testing.T) {
	rig := accountsessiontest.NewRig(t, brokertokens.Account)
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
		require.Equal(t, accountsessiontest.WriterService, request.Service)
		require.Equal(t, requests[0].Enrollment, request.Enrollment)
	}
	require.Equal(t, 1, rig.Trades())
}

// The controls: the same client refused by every path that is not dispatch-writer's session
// granted the profile.
func TestBrokerTokensGrantNothingToAnotherIdentity(t *testing.T) {
	for _, row := range []struct {
		name  string
		setup func(rig *accountsessiontest.Rig)
		want  string
	}{
		{"an account the broker maps to another service", func(rig *accountsessiontest.Rig) {
			rig.MapAccount(brokertokens.Account, "box")
		}, "GITHUB_MERGE_BOT_LAND: requester-not-listed"},
		{"an account the broker lists under no service", func(rig *accountsessiontest.Rig) {
			rig.MapAccount(brokertokens.Account, "")
		}, "no entry lists the Google account " + brokertokens.Account},
		{"a profile the broker refuses", func(rig *accountsessiontest.Rig) {
			rig.Refuse(brokertokens.GITHUB_MERGE_BOT_LAND, "requester-not-listed")
		}, "GITHUB_MERGE_BOT_LAND: requester-not-listed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := accountsessiontest.NewRig(t, brokertokens.Account)
			row.setup(rig)
			_, err := newClient(t, rig).Grant(t.Context(), brokertokens.GITHUB_MERGE_BOT_LAND)
			require.ErrorContains(t, err, row.want)
			require.ErrorContains(t, err, brokertokens.GITHUB_MERGE_BOT_LAND)
		})
	}
}

// A session the broker no longer holds is registered again, once, under a new key; while it
// holds it, no second trade is made.
func TestBrokerTokensRegisterAgainOnceTheSessionEnds(t *testing.T) {
	rig := accountsessiontest.NewRig(t, brokertokens.Account)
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

// A grant held from a session the broker ended is dropped once another profile's grant registers
// a new session, so the next Grant of it asks the new session rather than answering with a grant
// that ended with the old one.
func TestBrokerTokensDropTheGrantsOfASessionThatEnded(t *testing.T) {
	rig := accountsessiontest.NewRig(t, brokertokens.Account)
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

// A grant the broker ends before grantReuse has passed answers again until it ends, and the next
// Grant of its profile after its end asks the broker again; a grant released at the same moment
// that names no end answers again for the whole of grantReuse.
func TestBrokerTokensAskAgainForAGrantOnceItEnds(t *testing.T) {
	rig := accountsessiontest.NewRig(t, brokertokens.Account)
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

// A Grant waits for the client, which another Grant holds while the broker takes its trade, only
// while its own context lives: once that ends it answers an error that wraps its context's and
// names its profile, long before the holder's trade could give up and let the client go (the
// session gives a trade 30 s), and the Grant that holds the client is released once the broker
// answers.
func TestBrokerTokensGrantWaiterGivesUpWithItsContext(t *testing.T) {
	rig := accountsessiontest.NewRig(t, brokertokens.Account)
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

// The probe reads the repository through the proxy once with each profile's own token; a profile
// the broker refuses is the one failure it answers, and a call with no grant is sent nowhere.
func TestBrokerTokensProbeReadsEachRepositoryThroughTheProxy(t *testing.T) {
	rig := accountsessiontest.NewRig(t, brokertokens.Account)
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

// The client speaks HTTP/1.1 alone, by both of Go's settings for it: an HTTP/2 connection is pooled
// by its target host and taken before the transport chooses the proxy, so a call under another
// grant, or under none, would ride the first grant's tunnel.
func TestBrokerTokensClientSpeaksHTTP1Alone(t *testing.T) {
	rig := accountsessiontest.NewRig(t, brokertokens.Account)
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

// Calls under two grants on one HTTPClient each go through a tunnel the proxy opened with the
// password of the grant the call was made under, and a later call on the same client under no
// grant is refused before it is sent: a connection an earlier call left open carries no call of
// another grant, or of none, though the proxy offers HTTP/2.
func TestBrokerTokensClientKeepsEachTunnelToItsGrant(t *testing.T) {
	rig := accountsessiontest.NewRig(t, brokertokens.Account)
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
	want := []accountsessiontest.Tunnel{{Host: "api.github.test", Profile: profiles[0]}, {Host: "api.github.test", Profile: profiles[1]}}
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

// A git push to a local origin goes through the proxy with the placeholder: the conflict worker,
// given the grant's proxy and the airlock authority, fetches a member and pushes its staging through
// the proxy, which swaps the placeholder for the token, and the origin sees the token alone. Without
// the proxy, or trusting another authority, nothing reaches the origin.
func TestBrokerTokensPushThroughTheProxy(t *testing.T) {
	rig := accountsessiontest.NewRig(t, brokertokens.Account)
	origin := newHTTPOrigin(t, rig)
	grant, err := newClient(t, rig).Grant(t.Context(), brokertokens.GITHUB_MERGE_BOT_STAGE)
	require.NoError(t, err)
	worker := httptest.NewServer(conflicts.NewHandler(t.TempDir(), "https://github.test", 2))
	t.Cleanup(worker.Close)
	stage := conflicts.NewClient(worker.URL, worker.Client())
	// request is the staging of the origin's one member on its base, pushed to the nth ref where
	// expect, the staging commit, is set.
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

// httpOrigin is a bare repository o/r served by git http-backend at github.test behind the rig's
// proxy, which admits a call carrying a token the broker issued for the staging profile alone. Its
// main is at head, and its branch feature holds one member commit, member, on head.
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

// ref is the commit the origin's branch ref names, "" for none.
func (o *httpOrigin) ref(ref string) string {
	out, err := gitCommand(o.bare, "rev-parse", "--verify", "--quiet", "refs/heads/"+ref).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func newHTTPOrigin(t *testing.T, rig *accountsessiontest.Rig) *httpOrigin {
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

// gitCommand is git in dir with no configuration but its own: dir, a directory of the test's, is
// its HOME too. It and mustGit are their own runner, not testbaseline.Git, because they run git in
// an isolated environment (its own HOME, no system or global configuration, a fixed author and
// committer), and mustGit answers the combined output untrimmed and fails the test through
// require. testbaseline.Git does none of these.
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

// otherAuthority is the PEM certificate of an authority the proxy's certificates do not chain to.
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
