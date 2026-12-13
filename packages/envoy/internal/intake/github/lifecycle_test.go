//go:build unix

package github_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/github"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// grantWire holds a real broker call or its already-read response at a chosen boundary.
type grantWire func(*http.Request) (*http.Response, error)

func (f grantWire) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

func TestAStoppedKeeperDropsCoverageWithoutRevokingItsGrant(t *testing.T) {
	rig := intakeRig(t, true)
	cipher, wire := processorCipher(t, rig)
	clk := clocktest.New(time.Now())
	log := &lineLog{}
	env := &grantEnv{}
	live := github.NewLive(github.LiveConfig{Cipher: cipher, Clock: clk, Logger: log.Logger()})
	keeper, err := github.NewKeeper(github.KeeperConfig{
		Cipher: cipher, Entry: readEntry, Target: github.Target{Account: "acme", Repositories: []string{"acme/proofs"}},
		Live: live, Clock: clk, Logger: log.Logger(), Uncovered: env.uncovered,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	done := make(chan struct{})
	go func() {
		defer close(done)
		keeper.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the stopped Keeper", done)
	})
	waitServed(t, keeper)
	grant := servedGrant(t, log)
	recorder := github.NewRecorder(github.RecorderConfig{Installations: rigInstallations})
	client := grantClient(t, recorder, keeper, github.CallRead, github.AuthInstallationToken)
	if answer, err := client.Get(testwait.Context(t), "/repos/{owner}/{repo}", "acme", "/repos/acme/proofs"); err != nil || answer.Status != http.StatusOK {
		t.Fatalf("the live grant answered %d, %v", answer.Status, err)
	}
	cancel()
	testwait.Receive(t, "the Keeper's exit", done)
	before := len(callsMade(rig.GitHubCalls()))
	if keeper.Covered() {
		t.Error("a stopped Keeper still covers its repositories")
	}
	if _, err := client.Get(testwait.Context(t), "/repos/{owner}/{repo}", "acme", "/repos/acme/proofs"); !errors.Is(err, cipherclient.ErrNoGrant) {
		t.Fatalf("the stopped grant answered %v, want ErrNoGrant", err)
	}
	if len(callsMade(rig.GitHubCalls())) != before || len(env.Reasons()) != 0 || strings.Contains(log.Text(), "intake grant: no live grant;") {
		t.Fatal("stopping sent a GitHub call or reported an uncovered event")
	}
	self, _, err := cipher.Session.Self(testwait.Context(t), cipher.Signer)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(self.Grants, func(g cipherclient.Grant) bool { return g.GrantID == grant }) || wire.Count("POST /v1/grants/"+grant+"/revoke") != 0 {
		t.Fatal("stopping revoked the broker's grant")
	}

	// Neither a Keeper never run nor one given an already-cancelled context asks Cipher.
	for _, runCancelled := range []bool{false, true} {
		unused, err := github.NewKeeper(github.KeeperConfig{Cipher: cipher, Entry: appEntry, Live: live, Clock: clk})
		if err != nil {
			t.Fatal(err)
		}
		if runCancelled {
			unused.Run(ctx)
		}
		if unused.Covered() {
			t.Fatal("an unused Keeper covers repositories")
		}
	}
	if n := wire.Count("POST /v1/requests"); n != 1 {
		t.Fatalf("stopped and unused Keepers sent %d requests, want the original one", n)
	}
}

func TestRemovedReadGrantsKeepTheirLabelsAndAreNotEndedEarly(t *testing.T) {
	rig := intakeRig(t, true)
	cipher, wire := processorCipher(t, rig)
	clk := clocktest.New(time.Now())
	readsClock := clocktest.New(clk.Now())
	var failListing atomic.Bool
	wire.base = grantWire(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/v1/enrollments/self" && failListing.Swap(false) {
			return nil, errors.New("the test holds the broker's listing unavailable")
		}
		return http.DefaultTransport.RoundTrip(request)
	})
	log := &lineLog{}
	registry := metrics.New()
	live := github.NewLive(github.LiveConfig{Cipher: cipher, Clock: clk, Logger: log.Logger()})
	covered := &coveredList{}
	covered.Set("acme/proofs", "ada/one")
	reads, err := github.NewReadGrants(github.ReadGrantsConfig{
		Cipher: cipher, Entry: readEntry, Installations: rigInstallations, Covered: covered.Read,
		Live: live, Clock: readsClock, Logger: log.Logger(), Metrics: github.NewMetrics(registry),
	})
	if err != nil {
		t.Fatal(err)
	}
	run(t, reads.Run)
	run(t, live.Run)
	testwait.Until(t, "both groups covered", func() (bool, bool) {
		return reads.Covers("ada/one"), reads.Covers("ada/one") && reads.Covers("acme/proofs")
	})
	removed := grantOf(t, log, "ada/one")
	covered.Set("acme/proofs")
	if err := reads.Refresh(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if reads.Covers("ada/one") {
		t.Fatal("the removed repository remains covered")
	}
	if _, ok := reads.Transport("ada/one"); ok {
		t.Fatal("the removed repository still has a transport")
	}
	failListing.Store(true)
	clk.AwaitArmedAt(t, "the listing that fails after removal", clk.Now().Add(github.LiveEvery))
	clk.Advance(github.LiveEvery)
	testwait.Until(t, "the failed authoritative listing", func() (int, bool) {
		n := len(log.Lines(t, "intake grant: the live grants could not be read; read again at the next read's time", ""))
		return n, n == 1
	})
	// The stopped group's grant is still live at Cipher, and its labels must survive more
	// than one authoritative listing even though no Keeper holds it now.
	for range 2 {
		before := len(log.Lines(t, github.GrantLine, github.KindLive))
		clk.AwaitArmedAt(t, "the live reader", clk.Now().Add(github.LiveEvery))
		clk.Advance(github.LiveEvery)
		line := testwait.Until(t, "the removed group's still-listed grant", func() (map[string]any, bool) {
			lines := log.Lines(t, github.GrantLine, github.KindLive)
			if len(lines) <= before {
				return nil, false
			}
			return lines[len(lines)-1], slices.Contains(liveGrants(lines[len(lines)-1])["ada"], removed)
		})
		if slices.Contains(endedEarly(line), removed) {
			t.Fatal("a stopped group's grant was named ended early")
		}
	}
	if err := cipher.Session.RevokeGrant(testwait.Context(t), cipher.Signer, removed); err != nil {
		t.Fatal(err)
	}
	before := len(log.Lines(t, github.GrantLine, github.KindLive))
	clk.AwaitArmedAt(t, "the read after revocation", clk.Now().Add(github.LiveEvery))
	clk.Advance(github.LiveEvery)
	line := testwait.Until(t, "the listing after the removed grant was revoked", func() (map[string]any, bool) {
		lines := log.Lines(t, github.GrantLine, github.KindLive)
		if len(lines) <= before {
			return nil, false
		}
		return lines[len(lines)-1], !slices.Contains(liveGrants(lines[len(lines)-1])["ada"], removed)
	})
	if len(endedEarly(line)) != 0 || counted(t, registry, github.ReadGrantRefusalsMetric)[`{reason="ended_early"}`] != 0 {
		t.Fatal("revoking a stopped group's grant reported ended_early")
	}
	if answer, err := readThrough(t, reads, "acme/proofs", "acme/proofs"); err != nil || answer.Status != http.StatusOK {
		t.Fatalf("the unchanged group answered %d, %v", answer.Status, err)
	}
}

func TestALiveListingDoesNotEndAGrantServedDuringItsCall(t *testing.T) {
	rig := intakeRig(t, true)
	cipher, wire := processorCipher(t, rig)
	clk := clocktest.New(time.Now())
	log := &lineLog{}
	env := &grantEnv{}
	live := github.NewLive(github.LiveConfig{Cipher: cipher, Clock: clk, Logger: log.Logger()})
	held := make(chan chan struct{}, 2)
	var listings atomic.Int32
	wire.base = grantWire(func(request *http.Request) (*http.Response, error) {
		response, err := http.DefaultTransport.RoundTrip(request)
		if err == nil && request.Method == http.MethodGet && request.URL.Path == "/v1/enrollments/self" && listings.Add(1) <= 2 {
			body, readErr := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if readErr != nil {
				return nil, readErr
			}
			response.Body = io.NopCloser(bytes.NewReader(body))
			release := make(chan struct{})
			held <- release
			select {
			case <-release:
			case <-request.Context().Done():
			}
		}
		return response, err
	})
	keeperOn(t, cipher, live, appEntry, github.Target{}, clk, log, nil, nil)
	run(t, live.Run)
	first := testwait.Receive(t, "the older broker listing held after its body was read", held)
	fresh := keeperOn(t, cipher, live, readEntry, github.Target{Account: "ada", Repositories: []string{"ada/one"}}, clk, log, nil, env.uncovered)
	waitServed(t, fresh)
	grant := grantOf(t, log, "ada/one")
	// Also stop a grant served during the held listing. Its labels must survive even though
	// it is no longer among the currently held grants when that older response arrives.
	transient, err := github.NewKeeper(github.KeeperConfig{
		Cipher: cipher, Entry: readEntry, Target: github.Target{Account: "acme", Repositories: []string{"acme/proofs"}},
		Live: live, Clock: clk, Logger: log.Logger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	transientCtx, stopTransient := context.WithCancel(testwait.Context(t))
	transientDone := make(chan struct{})
	go func() {
		defer close(transientDone)
		transient.Run(transientCtx)
	}()
	t.Cleanup(func() {
		stopTransient()
		testwait.Receive(t, "the transient Keeper stopped", transientDone)
	})
	waitServed(t, transient)
	stillListed := grantOf(t, log, "acme/proofs")
	stopTransient()
	testwait.Receive(t, "the transient grant stopped during the older listing", transientDone)
	close(first)
	second := testwait.Receive(t, "the fresh grant's follow-up listing", held)
	lines := log.Lines(t, github.GrantLine, github.KindLive)
	if len(lines) != 1 || slices.Contains(endedEarly(lines[0]), grant) || !fresh.Covered() || len(env.Reasons()) != 0 {
		t.Fatal("the earlier listing ended or uncovered the fresh grant")
	}
	recorder := github.NewRecorder(github.RecorderConfig{Installations: rigInstallations})
	if answer, err := grantClient(t, recorder, fresh, github.CallRead, github.AuthInstallationToken).Get(testwait.Context(t), "/repos/{owner}/{repo}", "ada", "/repos/ada/one"); err != nil || answer.Status != http.StatusOK {
		t.Fatalf("the fresh grant answered %d, %v", answer.Status, err)
	}
	close(second)
	testwait.Until(t, "the fresh grant labelled in its own listing", func() (bool, bool) {
		lines := log.Lines(t, github.GrantLine, github.KindLive)
		labelled := len(lines) > 1 && slices.Contains(liveGrants(lines[1])["ada"], grant) && slices.Contains(liveGrants(lines[1])["acme"], stillListed)
		return labelled, labelled
	})
}

func TestUnusableGrantsKeepTheRetryAndRefusalLatch(t *testing.T) {
	rig := intakeRig(t, false, ciphertest.WithGrantLifetime(time.Minute))
	cipher, wire := processorCipher(t, rig)
	clk := clocktest.New(time.Now().Add(time.Hour))
	log := &lineLog{}
	registry := metrics.New()
	keeper := keeperOn(t, cipher, nil, appEntry, github.Target{}, clk, log, github.NewMetrics(registry), nil)
	clk.AwaitArmedAt(t, "the first refusal's five-second retry", clk.Now().Add(5*time.Second))
	putApp(t, rig, 0)
	clk.Advance(5 * time.Second)
	waits := []time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second, 160 * time.Second, github.MaxRetry, github.MaxRetry}
	for i, wait := range waits {
		clk.AwaitArmedAt(t, "the unusable grant's growing retry", clk.Now().Add(wait))
		if keeper.Covered() {
			t.Fatal("a grant already ended on the Keeper's clock covers repositories")
		}
		if i < len(waits)-1 {
			clk.Advance(wait)
		}
	}
	// The store holds the App under its full name. With it gone, the broker's re-check of the
	// live grant before handing it back fails, so the next request is refused.
	rig.Secrets.Delete(policytest.ID(rigApp))
	if err := rig.Policy.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	clk.Advance(github.MaxRetry)
	clk.AwaitArmedAt(t, "the refusal after unusable grants", clk.Now().Add(github.MaxRetry))
	if n := wire.Count("POST /v1/requests"); n != 9 {
		t.Errorf("sent %d requests, want two refusals and seven unusable served answers", n)
	}
	if n := counted(t, registry, github.GrantRefusalsMetric)[`{entry="`+appEntry+`"}`]; n != 9 {
		t.Errorf("counted %d refused or unserved answers, want the two refusals and the seven unusable grants", n)
	}
	if lines := log.Lines(t, grantRefusedLine, ""); len(lines) != 1 || lines[0]["level"] != "ERROR" {
		t.Fatalf("unusable grants reset the first-refusal ERROR latch: %v", lines)
	}
}

func TestAnUnusableRenewalKeepsThePreviousGrantUntilItsEnd(t *testing.T) {
	rig := intakeRig(t, true)
	cipher, wire := processorCipher(t, rig)
	clk := clocktest.New(time.Now())
	log := &lineLog{}
	env := &grantEnv{}
	var releases atomic.Int32
	wire.base = grantWire(func(request *http.Request) (*http.Response, error) {
		response, err := http.DefaultTransport.RoundTrip(request)
		if err == nil && strings.HasSuffix(request.URL.Path, "/values") && releases.Add(1) > 1 {
			var values cipherclient.GrantValues
			err = json.NewDecoder(response.Body).Decode(&values)
			_ = response.Body.Close()
			if err != nil {
				return nil, err
			}
			ended := clk.Now().Add(-time.Second)
			values.ExpiresAt = &ended
			body, err := json.Marshal(values)
			if err != nil {
				return nil, err
			}
			response.Body = io.NopCloser(bytes.NewReader(body))
			response.ContentLength = int64(len(body))
		}
		return response, err
	})
	registry := metrics.New()
	keeper := keeperOn(t, cipher, nil, readEntry, github.Target{Account: "acme", Repositories: []string{"acme/proofs"}}, clk, log, github.NewMetrics(registry), env.uncovered)
	waitServed(t, keeper)
	end := servedEnd(t, log)
	clk.AwaitArmedAt(t, "the grant's renewal", end.Add(-renewLead))
	clk.Set(end.Add(-renewLead))
	clk.AwaitArmedAt(t, "the unusable renewal's retry", clk.Now().Add(5*time.Second))
	if !keeper.Covered() || len(env.Reasons()) != 0 {
		t.Fatal("the unusable renewal discarded the previous valid grant")
	}
	if n := counted(t, registry, github.GrantRefusalsMetric)[`{entry="`+readEntry+`"}`]; n != 1 || refusedAtError(t, log) != 1 {
		t.Fatalf("the unusable renewal was counted %d times and logged at ERROR %d times; want once each", n, refusedAtError(t, log))
	}
	recorder := github.NewRecorder(github.RecorderConfig{Installations: rigInstallations})
	client := grantClient(t, recorder, keeper, github.CallRead, github.AuthInstallationToken)
	if answer, err := client.Get(testwait.Context(t), "/repos/{owner}/{repo}", "acme", "/repos/acme/proofs"); err != nil || answer.Status != http.StatusOK {
		t.Fatalf("the previous grant answered %d, %v", answer.Status, err)
	}
	rig.Secrets.Delete(policytest.ID(rigApp))
	if err := rig.Policy.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	clk.Set(end)
	testwait.Until(t, "the previous grant dropped at its stated end", func() ([]string, bool) {
		return env.Reasons(), !keeper.Covered() && slices.Contains(env.Reasons(), github.ReasonEnded)
	})
	if _, err := client.Get(testwait.Context(t), "/repos/{owner}/{repo}", "acme", "/repos/acme/proofs"); !errors.Is(err, cipherclient.ErrNoGrant) {
		t.Fatalf("the ended grant answered %v, want ErrNoGrant", err)
	}
}

func TestReadGrantsCancelEveryRemovedGroupBeforeJoining(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		name := "refresh"
		if shutdown {
			name = "shutdown"
		}
		t.Run(name, func(t *testing.T) {
			rig := intakeRig(t, true)
			cipher, wire := processorCipher(t, rig)
			clk := clocktest.New(time.Now())
			covered := &coveredList{}
			covered.Set("acme/proofs", "ada/one", "cybermonklabs/legion")
			type heldRequest struct {
				ctx     context.Context
				release chan struct{}
			}
			held := make(chan heldRequest, 2)
			releaseAll := make(chan struct{})
			wire.base = grantWire(func(request *http.Request) (*http.Response, error) {
				if request.Method == http.MethodPost && request.URL.Path == "/v1/requests" {
					body, err := io.ReadAll(request.Body)
					if err != nil {
						return nil, err
					}
					request.Body = io.NopCloser(bytes.NewReader(body))
					var created struct {
						Request string `json:"request"`
					}
					if err := json.Unmarshal(body, &created); err != nil {
						return nil, err
					}
					locations, err := record.SignedLocations(created.Request)
					if err != nil {
						return nil, err
					}
					if len(locations) > 0 && !strings.HasPrefix(locations[0], location("acme")+"/") {
						release := make(chan struct{})
						held <- heldRequest{request.Context(), release}
						// Deliberately ignore cancellation until the test permits this exit.
						select {
						case <-release:
						case <-releaseAll:
						}
						return nil, request.Context().Err()
					}
				}
				return http.DefaultTransport.RoundTrip(request)
			})
			reads, err := github.NewReadGrants(github.ReadGrantsConfig{
				Cipher: cipher, Entry: readEntry, Installations: map[string]string{"acme": "1", "ada": "2", "cybermonklabs": "3"}, Covered: covered.Read, Clock: clk,
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(testwait.Context(t))
			done := make(chan struct{})
			go func() {
				defer close(done)
				reads.Run(ctx)
			}()
			t.Cleanup(func() {
				cancel()
				close(releaseAll)
				testwait.Receive(t, "read grants shutdown", done)
			})
			first := testwait.Receive(t, "the first removed group's broker call", held)
			second := testwait.Receive(t, "the second removed group's broker call", held)
			testwait.Until(t, "the unchanged group's live grant", func() (bool, bool) { return reads.Covers("acme/proofs"), reads.Covers("acme/proofs") })
			joined := done
			if shutdown {
				cancel()
			} else {
				covered.Set("acme/proofs")
				joined = make(chan struct{})
				go func() {
					defer close(joined)
					if err := reads.Refresh(ctx); err != nil {
						t.Error(err)
					}
				}()
			}
			testwait.Receive(t, "the first removed context cancelled", first.ctx.Done())
			testwait.Receive(t, "the second removed context cancelled before either exit", second.ctx.Done())
			lookup := make(chan bool, 1)
			go func() {
				_, ok := reads.Transport("acme/proofs")
				lookup <- reads.Covers("acme/proofs") == !shutdown && ok == !shutdown
			}()
			if !testwait.Receive(t, "coverage and transport while removed exits block", lookup) {
				t.Fatal("coverage or repository mapping changed for the wrong group")
			}
			select {
			case <-joined:
				t.Fatal("the lifecycle operation returned before its removed Keepers")
			default:
			}
			close(first.release)
			select {
			case <-joined:
				t.Fatal("the lifecycle operation did not join every removed Keeper")
			default:
			}
			close(second.release)
			testwait.Receive(t, "all removed Keepers joined", joined)
			if !shutdown {
				if answer, err := readThrough(t, reads, "acme/proofs", "acme/proofs"); err != nil || answer.Status != http.StatusOK {
					t.Fatalf("the unchanged group's transport answered %d, %v", answer.Status, err)
				}
			}
		})
	}
}

// pausedRefusal is a grant's transport whose call waits until release closes, then answers as the
// proxy answers a call on a grant Cipher ended.
type pausedRefusal struct{ entered, release chan struct{} }

func (p pausedRefusal) RoundTrip(*http.Request) (*http.Response, error) {
	close(p.entered)
	<-p.release
	return nil, cipherclient.ErrProxyRefusedGrant
}

// A call in flight on a grant that the proxy then refuses ends that grant, and that grant alone: a
// successor served while the call was in flight stays in use, while the same grant served again
// with a new end is still the grant the call was on, and is ended.
func TestAnInFlightCallsRefusalEndsTheGrantItWasOnAlone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		serve   func(t *testing.T, keeper *github.Keeper, end time.Time)
		covered bool
		reasons []string
	}{
		{"a successor served meanwhile", func(t *testing.T, keeper *github.Keeper, end time.Time) {
			keeper.HoldForTest("grant-b", http.DefaultTransport, end)
		}, true, nil},
		{"the same grant served again meanwhile", func(t *testing.T, keeper *github.Keeper, end time.Time) {
			if err := keeper.ServeAgainForTest(end.Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
		}, false, []string{github.ReasonRevoked}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			env := &grantEnv{}
			clk := clocktest.New(time.Now())
			cipher := &github.Cipher{Session: cipherclient.NewSessionClient(cipheraddr.New("http://127.0.0.1:1"), http.DefaultClient), Signer: &cipherclient.KeySigner{}}
			keeper, err := github.NewKeeper(github.KeeperConfig{Cipher: cipher, Entry: readEntry, Target: github.Target{Account: "acme", Repositories: []string{"acme/proofs"}}, Clock: clk, Logger: (&lineLog{}).Logger(), Uncovered: env.uncovered})
			if err != nil {
				t.Fatal(err)
			}
			end := clk.Now().Add(time.Hour)
			call := pausedRefusal{entered: make(chan struct{}), release: make(chan struct{})}
			keeper.HoldForTest("grant-a", call, end)
			request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, rigAPI+"/repos/acme/proofs", nil)
			if err != nil {
				t.Fatal(err)
			}
			answered := make(chan error, 1)
			go func() {
				_, err := keeper.Transport().RoundTrip(request)
				answered <- err
			}()
			testwait.Receive(t, "the call on grant-a in flight", call.entered)
			row.serve(t, keeper, end)
			close(call.release)
			if err := testwait.Receive(t, "the call on grant-a answered", answered); !errors.Is(err, cipherclient.ErrProxyRefusedGrant) {
				t.Fatalf("the call answered %v; want %v", err, cipherclient.ErrProxyRefusedGrant)
			}
			if keeper.Covered() != row.covered || !slices.Equal(env.Reasons(), row.reasons) {
				t.Fatalf("after the late refusal: covered %v, uncovered %v; want covered %v, uncovered %v", keeper.Covered(), env.Reasons(), row.covered, row.reasons)
			}
		})
	}
}
