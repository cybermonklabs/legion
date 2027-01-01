package access_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func requireClosedByTheHeartbeatAfter(t *testing.T, fake *clocktest.Fake, client *heldSocketClient, next time.Time, heartbeat time.Duration, what string) {
	t.Helper()
	for _, at := range []time.Time{next, next.Add(heartbeat)} {
		fake.Set(at)
		after := at.Add(heartbeat)
		testwait.Until(t, what+": the socket's end, or its heartbeat armed for "+after.Format(time.RFC3339Nano), func() ([]time.Time, bool) {
			armed := fake.ArmedChannelTimers()
			return armed, !client.Open() || slices.ContainsFunc(armed, after.Equal)
		})
		if !client.Open() {
			break
		}
	}
	if client.Open() {
		t.Fatalf("%s stayed open through its heartbeat at %s, the first after its person was held, want it closed with 1008", what, next.Format(time.RFC3339Nano))
	}
	// A held person signs in again: the socket closes (1008), and is not rotated, as an expired
	// credential is (4001, which the page answers by reopening it at once through her credential).
	switch code, _ := client.CloseCode(t); code {
	case gws.ClosePolicyViolation:
	case contracts.LiveSocketMaxAgeClose:
		t.Fatalf("%s was rotated (%d) once its person was held, want it closed with 1008", what, code)
	default:
		t.Fatalf("%s closed with %d once its person was held, want 1008", what, code)
	}
}

func TestALiveSocketOfAHeldPersonCloses(t *testing.T) {
	t.Parallel()
	testserver.RequireHoldDatabase(t)
	t.Run("a personal token's socket", func(t *testing.T) {
		t.Parallel()
		resolutions := clocktest.New(time.Now())
		opened := resolutions.Now()
		rig := newHeldSocketRig(t, heldSocketOptions{Clock: resolutions, LiveSocketClock: clocktest.Held(), Standing: testserver.HoldStandingAnswers{}})
		heartbeat := rig.deps.CredentialCheck
		token := heldSocketPersonalToken(t, rig.database, "alice", model.ScopePerson)
		client := rig.Dial(t, heldSocketBearer(token))

		next := driveHeldHeartbeats(t, rig, resolutions, opened.Add(heartbeat), 3, heartbeat, 1)
		client.SentNothingUnread(t, "the socket of alice's personal token while she is not held")
		holdPerson(t, rig.database, "alice", "")
		rig.deps.IdentityCache.ForgetLogin("alice")
		requireClosedByTheHeartbeatAfter(t, resolutions, client, next, heartbeat, "the socket of alice's personal token")
	})
	t.Run("a broker token's socket, held through introspection alone", func(t *testing.T) {
		t.Parallel()
		answer := heldSocketBrokerAnswer("", time.Now())
		heartbeat, err := ciphertoken.ValidFor(answer)
		if err != nil {
			t.Fatal(err)
		}
		fake := clocktest.New(time.Now())
		opened := fake.Now()
		broker := ciphertokentest.NewStubBroker(t)
		rig := newHeldSocketRig(t, heldSocketOptions{
			Clock: fake, LiveSocketClock: clocktest.Held(), LiveSocketPingClock: clocktest.Held(), CredentialCheck: heartbeat,
			BrokerTokens: heldSocketBrokerTokens(t, broker, fake.Now),
			Standing:     testserver.HoldStandingAnswers{},
		})
		caller := ciphertokentest.NewCaller(t)
		const token = "alices-broker-token-holding-the-socket-open"
		broker.Says(token, heldSocketBrokerAnswer(caller.JKT(), opened))
		client := rig.Dial(t, heldSocketProof(caller.Signed(t, http.MethodGet, heldSocketServerURL+"/ws/live", token)))

		next := driveHeldHeartbeats(t, rig, fake, opened.Add(heartbeat), 3, heartbeat, 1)
		client.SentNothingUnread(t, "the socket of alice's broker token while the broker answers her not held")
		held := heldSocketBrokerAnswer(caller.JKT(), opened)
		held.Held = true
		broker.Says(token, held)
		requireClosedByTheHeartbeatAfter(t, fake, client, next, heartbeat, "the socket of alice's broker token")
		var recorded bool
		if err := rig.database.Pool.QueryRow(context.Background(), `select coalesce(held_since > signed_in_at, false) from people where email = 'alice'`).Scan(&recorded); err != nil || recorded {
			t.Fatalf("alice's row records a hold (%t, %v): the socket was to close on the broker's answer alone", recorded, err)
		}
	})
}

func TestAPersonalTokenSocketClosesWithinNineSecondsOfAHold(t *testing.T) {
	for _, sameProcess := range []bool{true, false} {
		name := "second process reaches the cache deadline"
		if sameProcess {
			name = "writing process drops before the next check"
		}
		t.Run(name, func(t *testing.T) {
			hold := testserver.NewGoogleHold(t)
			const person = "ada@" + testserver.HoldTestDomain
			hold.SignIn(person, "g-ada")
			fake := clocktest.New(time.Now())
			cache := identity.NewCache(fake)
			hold.Membership.Cache = cache
			if !sameProcess {
				hold.Membership.Cache = identity.NewCache(fake)
			}
			rig := newHeldSocketRig(t, heldSocketOptions{
				Store: hold.Database, Standing: hold.Membership, IdentityCache: cache, Clock: fake,
				LiveSocketClock: clocktest.Held(), LiveSocketPingClock: clocktest.Held(),
			})
			check := rig.deps.CredentialCheck
			if budget := identity.IdentityCacheTTL + check + requestkit.DefaultSocketCheckBound; budget > 9*time.Second {
				t.Fatalf("credential cache + next check + check time = %s, want at most 9s", budget)
			}
			token := heldSocketPersonalToken(t, hold.Database, person, model.ScopePerson)
			client := rig.Dial(t, heldSocketBearer(token))
			heldAt := fake.Now()
			first := heldAt.Add(check)
			awaitHeldArmedAt(t, fake, "the first credential check", first)
			hold.Google.RefuseRefreshOf(person)
			hold.ConfirmedAgo(person, 2*identity.MembershipMaxAge)
			if _, err := hold.Membership.Confirm(t.Context(), person); !errors.Is(err, identity.ErrEndedHeld) || !hold.RecordsAHold(person) {
				t.Fatalf("refresh did not commit the hold: %v", err)
			}
			next := first
			if !sameProcess {
				for next.Before(heldAt.Add(identity.IdentityCacheTTL)) {
					next = driveHeldHeartbeats(t, rig, fake, next, 1, check, 1)
				}
			}
			fake.Set(next.Add(-time.Nanosecond))
			if !client.Open() {
				t.Fatal("the socket closed before the first check that could see the hold")
			}
			awaitHeldArmedAt(t, fake, "the first credential check that can see the hold", next)
			fake.Set(next)
			if _, ended := testwait.Within(client.Ended, 9*time.Second-next.Sub(heldAt)); !ended {
				t.Fatal("the socket remained open at the nine-second hold bound")
			}
			if code, _ := client.CloseCode(t); code != gws.ClosePolicyViolation {
				t.Fatalf("the first check that could see the hold closed with %d, want 1008", code)
			}
			if elapsed := next.Sub(heldAt) + requestkit.DefaultSocketCheckBound; elapsed > 9*time.Second {
				t.Fatalf("close-check bound after the hold = %s, want at most 9s", elapsed)
			}
		})
	}
}
