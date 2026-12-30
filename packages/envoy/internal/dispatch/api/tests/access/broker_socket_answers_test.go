//go:build testhooks

package access_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func holdBrokerSocketAnswer(t *testing.T, rig *testserver.DocumentSocketTokenRig, token string, answer ciphertoken.Introspection) (<-chan struct{}, func()) {
	t.Helper()
	started := make(chan struct{}, 1)
	held := make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	testcleanup.Add(t, release)
	rig.Broker.Answers(token, func(w http.ResponseWriter) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-held
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	})
	return started, release
}

// A broker token's initial upgrade whose active answer runs out on its way is refused before any
// 101 and spends no proof: the broker writes the answer's validity to end at least a second before
// the token's expiry (oauthwire's valid_for), here one second for an expiry two seconds after the
// send, and holds the answer until the clock reaches that expiry, or a quarter second past it. The
// verifier holds each caller to the send plus that validity (ciphertoken.Exhausted), so the upgrade
// is answered 503 BROKER_UNAVAILABLE after one introspection, and its caller comes back to the
// broker's own answer.
//
// Control: Verifier.live with no check of the answer's deadline admits both upgrades, which spend
// their proof, and each subtest fails at its count of proof spends.
func TestABrokerInitialUpgradeRefusesAnAnswerThatExpiredOnItsWay(t *testing.T) {
	t.Parallel()
	const check = 4 * time.Second
	for _, document := range []bool{false, true} {
		name := "live"
		if document {
			name = "document"
		}
		t.Run(name, func(t *testing.T) {
			for _, boundary := range []struct {
				name string
				past time.Duration
			}{{"at expiry", 0}, {"past expiry", 250 * time.Millisecond}} {
				t.Run(boundary.name, func(t *testing.T) {
					fake := clocktest.New(time.Now().Truncate(time.Second))
					opened := fake.Now()
					var spends atomic.Int64
					rig := testserver.NewDocumentSocketTokenRig(t, check, fake, apitest.BrokerTokenOptions(func(o *ciphertoken.Options) {
						o.Replay = countingProofStore{asked: &spends}
					}))
					(*api.ServerSocketCheckBoundForTest(rig.Served)) = time.Hour
					path := core.LiveSocketPatternForTest
					if document {
						rig.CreateSpec(t)
						path = "/ws/doc/" + rig.ArtifactID
					}
					caller := testserver.NewBrokerCaller(t)
					const token = "a-token-expiring-before-its-initial-upgrade-answer-arrives"
					answer := apitest.LiveNamedTokenAt(caller.Jkt, opened)
					if document {
						answer.ProjectScope, answer.Projects = cipheroauth.ProjectScopePerson, nil
					}
					expires := opened.Add(2 * time.Second)
					answer.ExpiresAt, answer.ValidFor = expires.Unix(), new(int64(1))
					started, release := holdBrokerSocketAnswer(t, rig, token, answer)
					header := apitest.PresentedHeaders(caller.Presenting(t, http.MethodGet, path, token, nil))
					header.Set(apitest.SocketHeader, "expired-initial-upgrade")
					upgrade := dialHeld(t, "ws"+strings.TrimPrefix(rig.Server.URL, "http")+path, header)
					testwait.Receive(t, "the broker to hold the initial upgrade's active answer", started)
					if apitest.Ended(upgrade.answered) {
						t.Fatalf("the initial upgrade was answered %s before the broker delivered its answer", upgrade.Answer())
					}
					fake.Set(expires.Add(boundary.past))
					release()
					testwait.Receive(t, "the initial upgrade's answer after its token expired", upgrade.answered)
					if got := spends.Load(); got != 0 {
						t.Fatalf("the initial upgrade spent its proof %d times after its token expired, want 0", got)
					}
					if got := rig.Broker.Count(); got != 1 {
						t.Fatalf("the initial upgrade sent %d introspections, want 1", got)
					}
					requireUpgradeRefused(t, rig.Served, upgrade, http.StatusServiceUnavailable, "BROKER_UNAVAILABLE", "the initial upgrade whose active answer ran out on its way")
					testwait.Receive(t, "the refused initial upgrade's handler to finish", rig.Sockets.Done("expired-initial-upgrade"))
				})
			}
		})
	}
}

// A broker token's upgrade whose kept answer ended during its spend, and whose second answer runs
// out on its way, is refused 503 BROKER_UNAVAILABLE before any 101, as the initial upgrade in
// TestABrokerInitialUpgradeRefusesAnAnswerThatExpiredOnItsWay is: the upgrade is held in its
// second ask (upgradeAskingAfresh), the broker's answer holds one second of an expiry at least two
// seconds after the send, and the broker holds it until the clock reaches that expiry, or a
// quarter second past it.
//
// Control: Verifier.live with no check of the answer's deadline, and Verifier.Recheck admitting the
// second answer without its check, admit both upgrades. Either check alone refuses them.
func TestABrokerFreshUpgradeRefusesAnAnswerThatExpiredOnItsWay(t *testing.T) {
	t.Parallel()
	const check = 4 * time.Second
	for _, document := range []bool{false, true} {
		name := "live"
		if document {
			name = "document"
		}
		t.Run(name, func(t *testing.T) {
			for _, boundary := range []struct {
				name string
				past time.Duration
			}{{"at expiry", 0}, {"past expiry", 250 * time.Millisecond}} {
				t.Run(boundary.name, func(t *testing.T) {
					held := upgradeAskingAfresh(t, check, document, check/2)
					asked := held.rig.Broker.Count()
					answer := apitest.LiveNamedTokenAt(held.caller.Jkt, held.resolved)
					if document {
						answer.ProjectScope, answer.Projects = cipheroauth.ProjectScopePerson, nil
					}
					expires := held.resolved.Truncate(time.Second).Add(3 * time.Second)
					answer.ExpiresAt, answer.ValidFor = expires.Unix(), new(int64(1))
					started, release := holdBrokerSocketAnswer(t, held.rig, held.token, answer)
					held.answer()
					testwait.Receive(t, "the broker to hold the fresh upgrade's active answer", started)
					held.fake.Set(expires.Add(boundary.past))
					if apitest.Ended(held.upgrade.answered) {
						t.Fatalf("the fresh upgrade was answered %s while the broker held its answer", held.upgrade.Answer())
					}
					release()
					testwait.Receive(t, "the fresh upgrade's answer after its token expired", held.upgrade.answered)
					if got := held.rig.Broker.Count() - asked; got != 1 {
						t.Fatalf("the fresh upgrade sent %d introspections after its proof spend, want 1", got)
					}
					requireUpgradeRefused(t, held.rig.Served, held.upgrade, http.StatusServiceUnavailable, "BROKER_UNAVAILABLE", "the fresh upgrade whose active answer ran out on its way")
				})
			}
		})
	}
}

// A broker token's open socket whose check at its kept end gets an active answer that ran out on
// its way closes for a reopen, as on any broker failure, and writes no frame: the check's answer
// holds one second of an expiry two seconds after its send (the broker's valid_for), and the broker
// holds it until the clock reaches that expiry, or a quarter second past it, still inside the
// check's own deadline. The live socket closes 4001 and the document socket 4412, and the reopened
// upgrade asks the broker afresh.
//
// Control: Verifier.live with no check of the answer's deadline keeps both sockets open on that
// answer.
func TestABrokerEstablishedSocketReopensOnAnAnswerThatExpiredOnItsWay(t *testing.T) {
	t.Parallel()
	const check = 4 * time.Second
	for _, document := range []bool{false, true} {
		name := "live"
		if document {
			name = "document"
		}
		t.Run(name, func(t *testing.T) {
			for _, boundary := range []struct {
				name string
				past time.Duration
			}{{"at expiry", 0}, {"past expiry", 250 * time.Millisecond}} {
				t.Run(boundary.name, func(t *testing.T) {
					fake := clocktest.New(time.Now().Truncate(time.Second))
					opened := fake.Now()
					var spends atomic.Int64
					rig := testserver.NewDocumentSocketTokenRig(t, check, fake, apitest.BrokerTokenOptions(func(o *ciphertoken.Options) {
						o.Replay = countingProofStore{asked: &spends}
					}))
					(*api.ServerSocketCheckBoundForTest(rig.Served)) = time.Hour
					results := make(chan error, 2)
					(*api.ServerBrokerTokenCheckForTest(rig.Served)) = func(r *http.Request) error {
						err := api.ServerBrokerTokenStillLiveForTest(rig.Served, r)
						results <- err
						return err
					}
					caller := testserver.NewBrokerCaller(t)
					const token = "a-token-expiring-while-its-established-socket-waits-for-an-answer"
					answer := apitest.LiveNamedTokenAt(caller.Jkt, opened)
					if document {
						answer.ProjectScope, answer.Projects = cipheroauth.ProjectScopePerson, nil
					}
					expires := opened.Add(apitest.BrokerAnswerHolds() + check/2)
					answer.ExpiresAt = expires.Unix()
					rig.Broker.Says(token, answer)
					var client *testserver.SocketClient
					var peer *apitest.SyncedPeer
					if document {
						rig.CreateSpec(t)
						peer = rig.OpenDocument(t, rig.ArtifactID, false, testserver.PresentingAt(t, caller, rig.ArtifactID, token))
					} else {
						client = rig.OpenLiveSocket(t, caller, token)
						registeredLiveSocket(t, rig)
					}
					asked := rig.Broker.Count()
					apitest.AwaitArmedAt(t, fake, "the established socket's first cache-hit check", opened.Add(check))
					checked := api.ServerHeartbeatChecksForTest(rig.Served).Load()
					fake.Set(opened.Add(check))
					testserver.ChecksReturn(t, rig.Served, "the established socket's first cache-hit check to finish", checked, 1, nil)
					if err := testwait.Receive(t, "the established socket's cache-hit check result", results); err != nil {
						t.Fatalf("the established socket's cache-hit check: %v, want no refusal", err)
					}
					keptEnd := opened.Add(apitest.BrokerAnswerHolds())
					apitest.AwaitArmedAt(t, fake, "the established socket's check at its kept end", keptEnd)
					late := answer
					late.ValidFor = new(int64(1))
					started, release := holdBrokerSocketAnswer(t, rig, token, late)
					fake.Set(keptEnd)
					testwait.Receive(t, "the broker to hold the established socket's active answer", started)
					apitest.AwaitArmedAt(t, fake, "the established check's actual deadline", keptEnd.Add(check))
					fake.Set(expires.Add(boundary.past))
					if document {
						if apitest.Ended(peer.Connection().Ended) {
							t.Fatal("the document socket closed while the broker held its answer before the check deadline")
						}
					} else if !client.Open() {
						t.Fatal("the live socket closed while the broker held its answer before the check deadline")
					}
					release()
					if err := testwait.Receive(t, "the established socket's result for the answer that ran out on its way", results); !errors.Is(err, ciphertoken.ErrBrokerUnreachable) {
						t.Fatalf("the established socket's check answered %v for an active answer that ran out on its way, want ErrBrokerUnreachable before its deadline", err)
					}
					if document {
						testwait.Receive(t, "the document socket to close for a reopen", peer.Connection().Ended)
						testwait.Receive(t, "the document socket's handler to finish", rig.Sockets.Done(peer.SocketID))
						if code := peer.Connection().CloseFrame(); code != contracts.DocumentAdmissionRevokedCloseCode {
							t.Fatalf("the document socket closed with %d, want %d for a reopen", code, contracts.DocumentAdmissionRevokedCloseCode)
						}
					} else if code, messages := client.CloseCode(t); code != contracts.LiveSocketMaxAgeClose || messages != 0 {
						t.Fatalf("the live socket closed with %d after %d frames, want %d after 0 frames for a reopen", code, messages, contracts.LiveSocketMaxAgeClose)
					}
					if got := spends.Load(); got != 1 {
						t.Fatalf("the established socket spent its proof %d times, want only its upgrade's 1 spend", got)
					}
					if got := rig.Broker.Count() - asked; got != 1 {
						t.Fatalf("the established socket sent %d introspections after opening, want 1", got)
					}
				})
			}
		})
	}
}

func TestABrokerFreshUpgradeKeepsAPrompt503AndRetryAfter(t *testing.T) {
	t.Parallel()
	const check = 4 * time.Second
	for _, document := range []bool{false, true} {
		name := "live"
		if document {
			name = "document"
		}
		t.Run(name, func(t *testing.T) {
			for _, retryAfter := range []string{"90", ""} {
				name := "with Retry-After"
				if retryAfter == "" {
					name = "without Retry-After"
				}
				t.Run(name, func(t *testing.T) {
					held := upgradeAskingAfresh(t, check, document, check/2)
					asked := held.rig.Broker.Count()
					held.rig.Broker.Answers(held.token, func(w http.ResponseWriter) {
						if retryAfter != "" {
							w.Header().Set("Retry-After", retryAfter)
						}
						http.Error(w, "broker unavailable", http.StatusServiceUnavailable)
					})
					held.answer()
					testwait.Receive(t, "the fresh upgrade's answer to the prompt broker outage", held.upgrade.answered)
					if got := held.rig.Broker.Count() - asked; got != 1 {
						t.Fatalf("the refused fresh upgrade sent %d introspections after its proof spend, want 1", got)
					}
					requireUpgradeRefused(t, held.rig.Served, held.upgrade, http.StatusServiceUnavailable, "BROKER_UNAVAILABLE", "the fresh upgrade whose broker promptly answered 503")
					if got := held.upgrade.response.Header.Get("Retry-After"); got != retryAfter {
						t.Fatalf("the fresh upgrade's Retry-After = %q, want %q", got, retryAfter)
					}
				})
			}
		})
	}
}

func TestABrokerEstablishedSocketReconnectsOnAPrompt503(t *testing.T) {
	t.Parallel()
	const check = 4 * time.Second
	for _, document := range []bool{false, true} {
		name := "live"
		if document {
			name = "document"
		}
		t.Run(name, func(t *testing.T) {
			fake := clocktest.New(time.Now().Truncate(time.Second))
			opened := fake.Now()
			var spends atomic.Int64
			rig := testserver.NewDocumentSocketTokenRig(t, check, fake, apitest.BrokerTokenOptions(func(o *ciphertoken.Options) {
				o.Replay = countingProofStore{asked: &spends}
			}))
			(*api.ServerSocketCheckBoundForTest(rig.Served)) = time.Hour
			caller := testserver.NewBrokerCaller(t)
			const token = "a-token-whose-established-socket-gets-a-prompt-broker-outage"
			answer := apitest.LiveNamedTokenAt(caller.Jkt, opened)
			if document {
				answer.ProjectScope, answer.Projects = cipheroauth.ProjectScopePerson, nil
			}
			rig.Broker.Says(token, answer)
			var client *testserver.SocketClient
			var peer *apitest.SyncedPeer
			if document {
				rig.CreateSpec(t)
				peer = rig.OpenDocument(t, rig.ArtifactID, false, testserver.PresentingAt(t, caller, rig.ArtifactID, token))
			} else {
				client = rig.OpenLiveSocket(t, caller, token)
				registeredLiveSocket(t, rig)
			}
			asked := rig.Broker.Count()
			apitest.AwaitArmedAt(t, fake, "the established socket's first cache-hit check", opened.Add(check))
			checked := api.ServerHeartbeatChecksForTest(rig.Served).Load()
			fake.Set(opened.Add(check))
			testserver.ChecksReturn(t, rig.Served, "the established socket's first cache-hit check to finish", checked, 1, nil)
			keptEnd := opened.Add(apitest.BrokerAnswerHolds())
			apitest.AwaitArmedAt(t, fake, "the established socket's check at its kept end", keptEnd)
			rig.Broker.Answers(token, func(w http.ResponseWriter) {
				w.Header().Set("Retry-After", "90")
				http.Error(w, "broker unavailable", http.StatusServiceUnavailable)
			})
			fake.Set(keptEnd)
			if document {
				testwait.Receive(t, "the document socket to close for a reconnect on the prompt broker outage", peer.Connection().Ended)
				testwait.Receive(t, "the document socket's handler to finish after the prompt broker outage", rig.Sockets.Done(peer.SocketID))
				if code := peer.Connection().CloseFrame(); code != contracts.DocumentAdmissionRevokedCloseCode {
					t.Fatalf("the document socket closed with %d, want %d for a reconnect", code, contracts.DocumentAdmissionRevokedCloseCode)
				}
			} else if code, messages := client.CloseCode(t); code != contracts.LiveSocketMaxAgeClose || messages != 0 {
				t.Fatalf("the live socket closed with %d after %d frames, want %d after 0 frames for a reconnect", code, messages, contracts.LiveSocketMaxAgeClose)
			}
			if got := spends.Load(); got != 1 {
				t.Fatalf("the established socket spent its proof %d times, want only its upgrade's 1 spend", got)
			}
			if got := rig.Broker.Count() - asked; got != 1 {
				t.Fatalf("the established socket sent %d introspections after opening, want 1", got)
			}
		})
	}
}

func TestABrokerLiveUpgradeKeepsAPrompt503WhileItsReadWaits(t *testing.T) {
	t.Parallel()
	const check = 4 * time.Second
	for _, build := range []bool{false, true} {
		name := "viewer read"
		if build {
			name = "build read"
		}
		t.Run(name, func(t *testing.T) {
			fake := clocktest.New(time.Now().Truncate(time.Second))
			opened := fake.Now()
			var spends atomic.Int64
			rig := testserver.NewDocumentSocketTokenRig(t, check, fake, apitest.BrokerTokenOptions(func(o *ciphertoken.Options) {
				o.Replay = countingProofStore{asked: &spends}
			}))
			(*api.ServerSocketCheckBoundForTest(rig.Served)) = time.Hour
			caller := testserver.NewBrokerCaller(t)
			const token = "a-token-whose-live-upgrade-read-waits-during-a-prompt-broker-outage"
			rig.Broker.Says(token, apitest.LiveNamedTokenAt(caller.Jkt, opened))
			var upgrade *heldUpgrade
			var release func()
			if build {
				const entry = "/assets/index-live.js"
				apitest.PublishBuild(t, rig.Database, "build-live", entry)
				apitest.RegisterProcess(t, rig.Database, "build-live", 0)
				upgrade, release = holdLiveUpgradeRead(t, rig.Database, "dashboard_builds", "read of its page's build", func() *heldUpgrade {
					return dialHeld(t, "ws"+strings.TrimPrefix(rig.Server.URL, "http")+core.LiveSocketPatternForTest+"?"+contracts.LiveSocketWebBuildParam+"="+entry,
						apitest.PresentedHeaders(caller.Presenting(t, http.MethodGet, core.LiveSocketPatternForTest, token, nil)))
				})
			} else {
				upgrade, release = liveUpgradeHeld(t, rig, caller, token)
			}
			keptEnd := opened.Add(apitest.BrokerAnswerHolds())
			apitest.AwaitArmedAt(t, fake, "the waiting live upgrade's first cache-hit check", opened.Add(check))
			checked := api.ServerHeartbeatChecksForTest(rig.Served).Load()
			fake.Set(opened.Add(check))
			testserver.ChecksReturn(t, rig.Served, "the waiting live upgrade's cache-hit check to finish", checked, 1, nil)
			apitest.AwaitArmedAt(t, fake, "the waiting live upgrade's check at its kept end", keptEnd)
			asked := rig.Broker.Count()
			rig.Broker.Answers(token, func(w http.ResponseWriter) {
				w.Header().Set("Retry-After", "90")
				http.Error(w, "broker unavailable", http.StatusServiceUnavailable)
			})
			fake.Set(keptEnd)
			testwait.Receive(t, "the live upgrade's answer to a prompt broker outage while its read stays locked", upgrade.answered)
			if got := spends.Load(); got != 1 {
				t.Fatalf("the waiting live upgrade spent its proof %d times, want only its original 1 spend", got)
			}
			if got := rig.Broker.Count() - asked; got != 1 {
				t.Fatalf("the waiting live upgrade sent %d introspections at its kept end, want 1", got)
			}
			requireUpgradeRefused(t, rig.Served, upgrade, http.StatusServiceUnavailable, "BROKER_UNAVAILABLE", "the live upgrade whose check promptly received 503 while its read waited")
			if got := upgrade.response.Header.Get("Retry-After"); got != "90" {
				t.Fatalf("the waiting live upgrade's Retry-After = %q, want 90", got)
			}
			release()
		})
	}
}

// A live upgrade's check at its kept end that meets an introspection which timed out on its own,
// while the upgrade waits in its viewer read, refuses the upgrade 503 BROKER_UNAVAILABLE with no
// Retry-After: the check's own deadline (brokerTokenLiveFrom's context) has not passed, so the
// timeout is the broker's failure, not the check's.
//
// Control, a planted edit: brokerTokenLiveFrom taking a deadline in the error's chain for the
// check's own answers 500 INTERNAL, and the row fails at its refusal.
func TestABrokerLiveUpgradeAnswersATimedOutIntrospection503WhileItsViewerReadWaits(t *testing.T) {
	t.Parallel()
	const check = 4 * time.Second
	fake := clocktest.New(time.Now().Truncate(time.Second))
	opened := fake.Now()
	transport := &slowIntrospectTransport{}
	rig := testserver.NewDocumentSocketTokenRig(t, check, fake, apitest.BrokerTokenOptions(func(o *ciphertoken.Options) {
		o.HTTP = &http.Client{Transport: transport}
	}))
	(*api.ServerSocketCheckBoundForTest(rig.Served)) = time.Hour
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-whose-live-check-times-out-while-its-viewer-read-waits"
	rig.Broker.Says(token, apitest.LiveNamedTokenAt(caller.Jkt, opened))
	upgrade, release := liveUpgradeHeld(t, rig, caller, token)
	keptEnd := opened.Add(apitest.BrokerAnswerHolds())
	apitest.AwaitArmedAt(t, fake, "the waiting live upgrade's first cache-hit check", opened.Add(check))
	checked := api.ServerHeartbeatChecksForTest(rig.Served).Load()
	fake.Set(opened.Add(check))
	testserver.ChecksReturn(t, rig.Served, "the waiting live upgrade's cache-hit check to finish", checked, 1, nil)
	apitest.AwaitArmedAt(t, fake, "the waiting live upgrade's check at its kept end", keptEnd)
	transport.FailWith(context.DeadlineExceeded)
	fake.Set(keptEnd)
	testwait.Receive(t, "the live upgrade's answer to a timed-out introspection while its viewer read waits", upgrade.answered)
	requireUpgradeRefused(t, rig.Served, upgrade, http.StatusServiceUnavailable, "BROKER_UNAVAILABLE", "the live upgrade whose check's introspection timed out while its viewer read waited")
	if got := upgrade.response.Header.Get("Retry-After"); got != "" {
		t.Fatalf("the timed-out check's Retry-After = %q, want none", got)
	}
	release()
}

func TestABrokerFreshUpgradeAnswersATimedOutIntrospection503(t *testing.T) {
	t.Parallel()
	const check = 4 * time.Second
	for _, document := range []bool{false, true} {
		name := "live"
		if document {
			name = "document"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			held := upgradeAskingAfresh(t, check, document, check/2)
			held.transport.FailWith(context.DeadlineExceeded)
			held.answer()
			testwait.Receive(t, "the fresh upgrade's answer to a timed-out introspection", held.upgrade.answered)
			requireUpgradeRefused(t, held.rig.Served, held.upgrade, http.StatusServiceUnavailable, "BROKER_UNAVAILABLE", "the fresh upgrade whose introspection timed out")
			if got := held.upgrade.response.Header.Get("Retry-After"); got != "" {
				t.Fatalf("the introspection timeout's Retry-After = %q, want none", got)
			}
		})
	}
}
