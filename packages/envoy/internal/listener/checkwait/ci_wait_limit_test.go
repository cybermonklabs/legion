//go:build testhooks

package checkwait

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listener/callers"
	"github.com/sjawhar/envoy/internal/listener/checkwaittest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/testexec"
)

const ciWaitLimitHead = "1234567890abcdef1234567890abcdef12345678"

func TestCIWaitRefusesACallerPastItsLimitWhileAnotherCallerIsAdmitted(t *testing.T) {
	t.Parallel()
	client := parttest.Client(t)
	routes := ciWaitLimitRoutes(client, newCheckWaitLimits(1, 8))
	settled := checkwaittest.PublishSettlement(t, client, ciWaitLimitSubject(43), "example/repo", 43, ciWaitLimitHead)

	first, endFirst := startCIWaitLimitRequest(t, routes, "ada@example.com", 42, "20s")
	testwait.Until(t, "ada's first wait to pull its settlement", func() (string, bool) {
		return pendingCIWaitConsumer(t, client, ciWaitLimitSubject(42))
	})

	refused := askCIWaitLimit(routes, "ada@example.com", 43, "3s")
	requireCIWaitRefusal(t, "ada's second wait", refused, http.StatusTooManyRequests, listenerwire.CodeCheckWaitsCallerFull)
	if got := ciWaitConsumers(t, client); got != 1 {
		t.Fatalf("the stream holds %d check wait consumers after ada's refused wait, want only her first wait's 1", got)
	}

	admitted := askCIWaitLimit(routes, "bob@example.com", 43, "3s")
	if admitted.Code != http.StatusOK || strings.TrimSpace(admitted.Body.String()) != settled {
		t.Fatalf("bob's wait, while ada holds her limit, answered HTTP %d %s, want HTTP 200 %s", admitted.Code, admitted.Body, settled)
	}
	endFirst()
	testwait.Receive(t, "ada's first wait to end", first)
}

// The sign-in service renews a broker token's kept answer while the token waits: the renewed answer
// names another session, key, projects and projects check time (ProjectsCheckedAt), and the same
// person. The person's next wait counts against the same limit, so renewal opens no new one.
func TestCIWaitCountsARenewedTokensWaitsAgainstItsPersonsLimit(t *testing.T) {
	t.Parallel()
	client := parttest.Client(t)
	var answers atomic.Int64
	routes := ciWaitLimitRoutesAs(client, newCheckWaitLimits(1, 8), func(*http.Request) ciphertoken.Caller {
		n := answers.Add(1)
		return ciphertoken.Caller{
			Person: "ada@example.com", Session: fmt.Sprintf("ses_renewed_%d", n), KeyThumbprint: fmt.Sprintf("key-%d", n),
			Projects: []string{fmt.Sprintf("project-%d", n)}, IssuedProjects: []string{fmt.Sprintf("project-%d", n)},
			ProjectsCheckedAt: time.Now().Add(time.Duration(n) * time.Minute).Unix(),
		}
	})
	settled := checkwaittest.PublishSettlement(t, client, ciWaitLimitSubject(43), "example/repo", 43, ciWaitLimitHead)

	first, endFirst := startCIWaitLimitRequest(t, routes, "", 42, "20s")
	testwait.Until(t, "ada's first wait to pull its settlement", func() (string, bool) {
		return pendingCIWaitConsumer(t, client, ciWaitLimitSubject(42))
	})
	renewed := askCIWaitLimit(routes, "", 43, "3s")
	requireCIWaitRefusal(t, "ada's wait with her renewed token", renewed, http.StatusTooManyRequests, listenerwire.CodeCheckWaitsCallerFull)
	if got := answers.Load(); got != 2 {
		t.Fatalf("the listener read %d broker answers, want one for each of ada's two waits", got)
	}

	endFirst()
	testwait.Receive(t, "ada's first wait to end", first)
	admitted := askCIWaitLimit(routes, "", 43, "3s")
	if admitted.Code != http.StatusOK || strings.TrimSpace(admitted.Body.String()) != settled {
		t.Fatalf("ada's renewed wait after her first ended answered HTTP %d %s, want HTTP 200 %s", admitted.Code, admitted.Body, settled)
	}
}

// A wait whose consumer the listener could not delete keeps its slot while the consumer stays, so
// its caller opens no other wait meanwhile, while another caller is admitted. The listener asks
// again every checkWaitRetryAfter: a delete NATS denies, and a read that finds the consumer, keep
// the slot; a read that finds it gone frees the slot. The server removes such a consumer only after
// its inactivity threshold (checkWaitInactive), and not always by then, so no timer frees the slot.
func TestCIWaitKeepsTheSlotOfAConsumerItCouldNotDelete(t *testing.T) {
	t.Parallel()
	const machine = "ci-wait-limit-kept"
	seed, public := testnats.User(t)
	grant := testnats.ListenerGrant(t, machine)
	deletePrefix := "$JS.API.CONSUMER.DELETE." + bus.Stream + "."
	grant.Publish.Deny = append(grant.Publish.Deny, deletePrefix+"*")
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grant})
	admin := parttest.ClientOn(t, server.AdminURL)
	client, err := bus.Connect([]string{server.URL()}, parttest.ClientOptions(t, bus.WithReplicas(1), bus.WithEnvironment(testnats.SeedOnly(seed)))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	routes := ciWaitLimitRoutes(client, newCheckWaitLimits(1, 8))
	settled := checkwaittest.PublishSettlement(t, admin, ciWaitLimitSubject(43), "example/repo", 43, ciWaitLimitHead)

	first := askCIWaitLimit(routes, "ada@example.com", 43, "3s")
	ended := time.Now()
	if first.Code != http.StatusOK || strings.TrimSpace(first.Body.String()) != settled {
		t.Fatalf("ada's first wait answered HTTP %d %s, want HTTP 200 %s", first.Code, first.Body, settled)
	}
	names := ciWaitConsumerNames(t, admin)
	if len(names) != 1 {
		t.Fatalf("the stream holds the check wait consumers %q after ada's first wait, want its 1, whose delete NATS denied", names)
	}
	kept := askCIWaitLimit(routes, "ada@example.com", 43, "3s")
	requireCIWaitRefusal(t, "ada's wait while her first wait's consumer stays", kept, http.StatusTooManyRequests, listenerwire.CodeCheckWaitsCallerFull)
	admitted := askCIWaitLimit(routes, "bob@example.com", 43, "3s")
	if admitted.Code != http.StatusOK || strings.TrimSpace(admitted.Body.String()) != settled {
		t.Fatalf("bob's wait answered HTTP %d %s, want HTTP 200 %s", admitted.Code, admitted.Body, settled)
	}

	recheck := time.NewTimer(time.Until(ended.Add(checkWaitRetryAfter + 2*time.Second)))
	defer recheck.Stop()
	testwait.Receive(t, "the listener's first recheck of ada's consumer", recheck.C)
	stays := askCIWaitLimit(routes, "ada@example.com", 43, "3s")
	requireCIWaitRefusal(t, "ada's wait after the listener's recheck found her first wait's consumer", stays, http.StatusTooManyRequests, listenerwire.CodeCheckWaitsCallerFull)
	if _, err := admin.JS().ConsumerInfo(bus.Stream, names[0]); err != nil {
		t.Fatalf("ada's first wait's consumer %s after the listener's recheck: %v, want it still on the stream", names[0], err)
	}

	if err := admin.JS().DeleteConsumer(bus.Stream, names[0]); err != nil {
		t.Fatalf("delete ada's first wait's consumer %s: %v", names[0], err)
	}
	gone := time.Now()
	for {
		again := askCIWaitLimit(routes, "ada@example.com", 43, "3s")
		if again.Code == http.StatusOK {
			if strings.TrimSpace(again.Body.String()) != settled {
				t.Fatalf("ada's wait after her first wait's consumer went answered HTTP 200 %s, want %s", again.Body, settled)
			}
			if waited := time.Since(gone); waited > checkWaitRetryAfter+5*time.Second {
				t.Fatalf("ada's wait was admitted %s after her first wait's consumer went, want within one recheck (%s)", waited, checkWaitRetryAfter)
			}
			break
		}
		requireCIWaitRefusal(t, "ada's wait before the listener reads that her first wait's consumer went", again, http.StatusTooManyRequests, listenerwire.CodeCheckWaitsCallerFull)
		if waited := time.Since(gone); waited > checkWaitRetryAfter+5*time.Second {
			t.Fatalf("ada's wait was still refused %s after her first wait's consumer went, want it admitted within one recheck (%s)", waited, checkWaitRetryAfter)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// A create of a wait's consumer that brought no answer can still make the consumer after the wait
// ends, when the wait's own delete has already found nothing. Its slot stays taken until a read
// UnansweredCreateSettles after the create finds the consumer gone, so the consumer it makes counts.
func TestCIWaitKeepsTheSlotOfAWaitWhoseCreateGotNoAnswer(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	admin := parttest.ClientOn(t, url)
	proxy := testnats.StartProxy(t, url)
	client, err := bus.Connect([]string{proxy.URL()}, parttest.ClientOptions(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	routes := ciWaitLimitRoutes(client, newCheckWaitLimits(1, 8))
	settled := checkwaittest.PublishSettlement(t, admin, ciWaitLimitSubject(43), "example/repo", 43, ciWaitLimitHead)

	create := proxy.Withhold("", `"name":"ci-wait-`)
	first, endFirst := startCIWaitLimitRequest(t, routes, "ada@example.com", 42, "20s")
	testwait.Receive(t, "the proxy to hold the create of ada's first wait's consumer", create.Held())
	endFirst()
	testwait.Receive(t, "ada's first wait to end while its create is held", first)
	if got := ciWaitConsumers(t, admin); got != 0 {
		t.Fatalf("the stream holds %d check wait consumers while the create is held, want 0", got)
	}
	create.Release()
	testwait.Until(t, "the held create to make ada's first wait's consumer", func() (int, bool) {
		got := ciWaitConsumers(t, admin)
		return got, got == 1
	})

	kept := askCIWaitLimit(routes, "ada@example.com", 43, "3s")
	requireCIWaitRefusal(t, "ada's wait while the consumer of her first wait's unanswered create stays", kept, http.StatusTooManyRequests, listenerwire.CodeCheckWaitsCallerFull)
	admitted := askCIWaitLimit(routes, "bob@example.com", 43, "3s")
	if admitted.Code != http.StatusOK || strings.TrimSpace(admitted.Body.String()) != settled {
		t.Fatalf("bob's wait answered HTTP %d %s, want HTTP 200 %s", admitted.Code, admitted.Body, settled)
	}
}

// A create that NATS denies makes no consumer, so the wait gives its slot back at once: each wait on
// a listener whose grant may not make check wait consumers answers check_wait_unavailable, never the
// caller's limit, and leaves nothing to check again.
func TestCIWaitHoldsNoSlotForAWaitWhoseCreateNATSDenied(t *testing.T) {
	t.Parallel()
	denied := testnats.ListenerGrant(t, "ci-wait-slot-denied")
	denied.Publish.Deny = append(denied.Publish.Deny, "$JS.API.CONSUMER.CREATE."+bus.Stream+".>")
	server := testnats.StartGranted(t, testnats.GrantedUser{User: "denied", Password: "denied", Grant: denied})
	publisher := parttest.ClientOn(t, server.AdminURL)
	checkwaittest.PublishSettlement(t, publisher, ciWaitLimitSubject(42), "example/repo", 42, ciWaitLimitHead)
	client, err := bus.Connect([]string{parttest.AsUser(t, server.URL(), "denied")}, parttest.ClientOptions(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	routes := ciWaitLimitRoutes(client, newCheckWaitLimits(1, 8))
	for i := range 3 {
		reply := askCIWaitLimit(routes, "ada@example.com", 42, "2s")
		const want = `{"code":"check_wait_unavailable","error":"check subscription unavailable"}`
		if reply.Code != http.StatusServiceUnavailable || strings.TrimSpace(reply.Body.String()) != want {
			t.Fatalf("ada's wait %d on a listener NATS denies check wait consumers answered HTTP %d %s, want HTTP 503 %s", i+1, reply.Code, reply.Body, want)
		}
	}
	testwait.Eventually(t, "NATS to deny the creates of the waits' consumers", func() bool {
		return strings.Contains(strings.Join(parttest.Violations(server.Log()), "\n"), "$JS.API.CONSUMER.CREATE."+bus.Stream+".ci-wait-")
	})
}

// A create that was never sent, as on a client with no connection, makes no consumer, so the wait
// gives its slot back at once: each wait answers check_wait_unavailable, never the caller's limit.
func TestCIWaitHoldsNoSlotForAWaitWhoseCreateWasNeverSent(t *testing.T) {
	t.Parallel()
	client := parttest.Client(t)
	routes := ciWaitLimitRoutes(client, newCheckWaitLimits(1, 8))
	client.Close()
	for i := range 3 {
		reply := askCIWaitLimit(routes, "ada@example.com", 42, "2s")
		var answer listenerwire.APIError
		if err := json.Unmarshal(reply.Body.Bytes(), &answer); err != nil || reply.Code != http.StatusServiceUnavailable || answer.Code != listenerwire.CodeCheckWaitUnavailable {
			t.Fatalf("ada's wait %d on a listener whose bus client has no connection answered HTTP %d %s, want HTTP 503 with code %s", i+1, reply.Code, reply.Body, listenerwire.CodeCheckWaitUnavailable)
		}
	}
}

// A create's error frees its slot at once only where it shows that no consumer was made: NATS
// denied the create, it was never sent, or the stream's consumer cap refused it. Another refusal,
// such as a member that cannot find the stream (JSErrCodeStreamNotFound), can come after the consumer's assignment,
// so the slot stays while the consumer may: the wait frees it once a delete succeeds or finds
// nothing. A 503 answer, such as no meta leader (10008), may come after the meta leader made the
// consumer, and a create that brought no answer may still make it: such a slot stays at least
// UnansweredCreateSettles.
func TestCIWaitFreesTheSlotOnlyOfACreateThatMadeNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                  string
		err                   error
		nothing, mayStillLand bool
	}{
		{"no meta leader", fmt.Errorf("create: %w", &jetstream.APIError{Code: http.StatusServiceUnavailable, ErrorCode: 10008, Description: "JetStream system temporarily unavailable"}), false, true},
		{"the stream's consumer cap", fmt.Errorf("create: %w", &jetstream.APIError{Code: http.StatusBadRequest, ErrorCode: jetstream.JSErrCodeMaximumConsumersLimit, Description: "maximum consumers limit reached"}), true, false},
		{"a member without the stream", fmt.Errorf("create: %w", &jetstream.APIError{Code: http.StatusNotFound, ErrorCode: jetstream.JSErrCodeStreamNotFound, Description: "stream not found"}), false, false},
		{"denied", fmt.Errorf("create: %w", bus.ErrPublishDenied), true, false},
		{"never sent", fmt.Errorf("%w: %w", bus.ErrUnsent, bus.ErrRequestLostWithConnection), true, false},
		{"lost with its connection", bus.ErrRequestLostWithConnection, false, true},
		{"no answer before the deadline", context.DeadlineExceeded, false, true},
	} {
		if got := checkWaitCreateMadeNothing(row.err); got != row.nothing {
			t.Errorf("a create that ended with %s (%v): made nothing = %t, want %t", row.name, row.err, got, row.nothing)
		}
		if got := checkWaitCreateUnanswered(row.err); got != row.mayStillLand {
			t.Errorf("a create that ended with %s (%v): may still land = %t, want %t", row.name, row.err, got, row.mayStillLand)
		}
	}
}

// An identity token's principal is the service the broker names for a token of that same identity,
// so a service that waits with both kinds of token counts against one limit.
func TestCIWaitCountsAServicesIdentityAndBrokerTokensAsOneCaller(t *testing.T) {
	t.Parallel()
	client := parttest.Client(t)
	const service = "system:serviceaccount:ci:runner"
	limits := newCheckWaitLimits(1, 8)
	broker := ciWaitLimitRoutesAs(client, limits, func(*http.Request) ciphertoken.Caller {
		return ciphertoken.Caller{Service: service}
	})
	mux := ciWaitRoutes(Config{Client: client, limits: limits, Logger: logging.New("ci-wait-limit")})
	identity := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(callers.WithAdmission(r.Context(), callers.Admission{Principal: service})))
	})
	settled := checkwaittest.PublishSettlement(t, client, ciWaitLimitSubject(43), "example/repo", 43, ciWaitLimitHead)

	first, endFirst := startCIWaitLimitRequest(t, broker, "", 42, "20s")
	testwait.Until(t, "the service's broker token wait to pull its settlement", func() (string, bool) {
		return pendingCIWaitConsumer(t, client, ciWaitLimitSubject(42))
	})
	refused := askCIWaitLimit(identity, "", 43, "3s")
	requireCIWaitRefusal(t, "the same service's wait with its identity token", refused, http.StatusTooManyRequests, listenerwire.CodeCheckWaitsCallerFull)

	endFirst()
	testwait.Receive(t, "the broker token wait to end", first)
	admitted := askCIWaitLimit(identity, "", 43, "3s")
	if admitted.Code != http.StatusOK || strings.TrimSpace(admitted.Body.String()) != settled {
		t.Fatalf("the service's identity token wait after its other ended answered HTTP %d %s, want HTTP 200 %s", admitted.Code, admitted.Body, settled)
	}
}

func TestCIWaitRefusesAWaitPastTheListenersLimit(t *testing.T) {
	t.Parallel()
	client := parttest.Client(t)
	routes := ciWaitLimitRoutes(client, newCheckWaitLimits(2, 2))
	settled := checkwaittest.PublishSettlement(t, client, ciWaitLimitSubject(43), "example/repo", 43, ciWaitLimitHead)

	ada, endAda := startCIWaitLimitRequest(t, routes, "ada@example.com", 42, "20s")
	bob, endBob := startCIWaitLimitRequest(t, routes, "bob@example.com", 44, "20s")
	for _, pr := range []int{42, 44} {
		testwait.Until(t, fmt.Sprintf("the wait on #%d to pull its settlement", pr), func() (string, bool) {
			return pendingCIWaitConsumer(t, client, ciWaitLimitSubject(pr))
		})
	}

	refused := askCIWaitLimit(routes, "carol@example.com", 43, "3s")
	requireCIWaitRefusal(t, "carol's wait on a full listener", refused, http.StatusServiceUnavailable, listenerwire.CodeCheckWaitsFull)
	if got := ciWaitConsumers(t, client); got != 2 {
		t.Fatalf("the stream holds %d check wait consumers after carol's refused wait, want the listener's 2", got)
	}

	endBob()
	testwait.Receive(t, "bob's wait to end", bob)
	admitted := askCIWaitLimit(routes, "carol@example.com", 43, "3s")
	if admitted.Code != http.StatusOK || strings.TrimSpace(admitted.Body.String()) != settled {
		t.Fatalf("carol's wait after bob's ended answered HTTP %d %s, want HTTP 200 %s", admitted.Code, admitted.Body, settled)
	}
	endAda()
	testwait.Receive(t, "ada's wait to end", ada)
}

func TestCIWaitFreesTheConsumerOfAWaitWhoseClientGoesAway(t *testing.T) {
	t.Parallel()
	client := parttest.Client(t)
	routes := ciWaitLimitRoutes(client, newCheckWaitLimits(1, 8))
	settled := checkwaittest.PublishSettlement(t, client, ciWaitLimitSubject(43), "example/repo", 43, ciWaitLimitHead)
	handled := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes.ServeHTTP(w, r)
		close(handled)
	}))
	t.Cleanup(server.Close)

	ctx, goAway := context.WithCancel(testwait.Context(t))
	defer goAway()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+ciWaitLimitPath(42, "10m"), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set(ciWaitLimitPersonHeader, "ada@example.com")
	gone := make(chan error, 1)
	go func() {
		response, err := server.Client().Do(request)
		if err == nil {
			response.Body.Close()
			err = fmt.Errorf("the wait answered HTTP %d before its client went away", response.StatusCode)
		}
		gone <- err
	}()
	name := testwait.Until(t, "ada's wait to pull its settlement", func() (string, bool) {
		return pendingCIWaitConsumer(t, client, ciWaitLimitSubject(42))
	})

	left := time.Now()
	goAway()
	if err := testwait.Receive(t, "ada's client to go away", gone); !errors.Is(err, context.Canceled) {
		t.Fatalf("ada's client ended with %v, want its own cancellation", err)
	}
	testwait.Eventually(t, "the listener to delete the consumer of the wait whose client went away", func() bool {
		_, err := client.JS().ConsumerInfo(bus.Stream, name)
		return errors.Is(err, nats.ErrConsumerNotFound)
	})
	testwait.Receive(t, "the listener's handler of the wait to return", handled)
	if took := time.Since(left); took >= 15*time.Second {
		t.Fatalf("the consumer went and the handler returned %s after its client left, want the listener's delete at once, well inside the server's %s inactivity threshold", took, checkWaitInactive)
	}

	again := askCIWaitLimit(routes, "ada@example.com", 43, "3s")
	if again.Code != http.StatusOK || strings.TrimSpace(again.Body.String()) != settled {
		t.Fatalf("ada's next wait after her client went away answered HTTP %d %s, want HTTP 200 %s, her only slot given back", again.Code, again.Body, settled)
	}
}

// net/http notices a client that goes away only once the request's body is read to its end, so a
// wait with a body would keep its slot and its consumer after its client left. The listener refuses
// such a wait at once, and it holds no slot and makes no consumer.
func TestCIWaitRefusesAWaitWithABodyAndHoldsNothingForIt(t *testing.T) {
	t.Parallel()
	client := parttest.Client(t)
	routes := ciWaitLimitRoutes(client, newCheckWaitLimits(1, 8))
	settled := checkwaittest.PublishSettlement(t, client, ciWaitLimitSubject(43), "example/repo", 43, ciWaitLimitHead)
	server := httptest.NewServer(routes)
	t.Cleanup(server.Close)

	for _, body := range []string{"Content-Length: 2\r\n\r\n{}", "Transfer-Encoding: chunked\r\n\r\n2\r\n{}\r\n0\r\n\r\n"} {
		conn, err := net.Dial("tcp", server.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: listener\r\n%s: ada@example.com\r\nContent-Type: application/json\r\n%s",
			ciWaitLimitPath(42, "20s"), ciWaitLimitPersonHeader, body); err != nil {
			t.Fatal(err)
		}
		if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		response, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			conn.Close()
			t.Fatalf("ada's wait with the body %q gave no answer within 5 s, so it waits: %v", body, err)
		}
		answer, _ := io.ReadAll(response.Body)
		response.Body.Close()
		conn.Close()
		if response.StatusCode != http.StatusBadRequest {
			t.Fatalf("ada's wait with the body %q answered HTTP %d %s, want HTTP 400", body, response.StatusCode, answer)
		}
		if got := ciWaitConsumers(t, client); got != 0 {
			t.Fatalf("the stream holds %d check wait consumers after the refused wait with the body %q, want 0", got, body)
		}
	}
	again := askCIWaitLimit(routes, "ada@example.com", 43, "3s")
	if again.Code != http.StatusOK || strings.TrimSpace(again.Body.String()) != settled {
		t.Fatalf("ada's next wait answered HTTP %d %s, want HTTP 200 %s: the refused wait held no slot", again.Code, again.Body, settled)
	}
}

// The Legion command and the listener, each as it ships, agree on the refusal: the command waits
// out the Retry-After of a caller past its limit, asks again, and is served once a slot frees, with
// no GitHub request.
func TestCIWaitLegionWaitsOutACallersFullLimitAndAsksGitHubNothing(t *testing.T) {
	t.Parallel()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "legion", Dir: "../../../../daemon/cmd/legion"})
	dir := t.TempDir()
	if err := testexec.WriteFile(filepath.Join(dir, "dispatch"), []byte("#!/bin/sh\nprintf 'Authorization: Bearer fixture\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	gh, ghCalled := filepath.Join(dir, "gh"), filepath.Join(dir, "gh-called")
	if err := testexec.WriteFile(gh, []byte("#!/bin/sh\ntouch \"$WAIT_CI_GH_CALLED\"\nexit 99\n"), 0700); err != nil {
		t.Fatal(err)
	}
	client := parttest.Client(t)
	mux := ciWaitRoutes(Config{Client: client, limits: newCheckWaitLimits(1, 8), Logger: logging.New("ci-wait-limit-cli")})
	var mu sync.Mutex
	var asked []time.Time
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("pr") == "43" {
			mu.Lock()
			asked = append(asked, time.Now())
			mu.Unlock()
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	settled := checkwaittest.PublishSettlement(t, client, ciWaitLimitSubject(43), "example/repo", 43, ciWaitLimitHead)
	held, endHeld := startCIWaitLimitRequest(t, mux, "", 42, "40s")
	testwait.Until(t, "the held wait to pull its settlement", func() (string, bool) {
		return pendingCIWaitConsumer(t, client, ciWaitLimitSubject(42))
	})

	cmd := exec.CommandContext(testwait.Context(t), binary, "gh", "wait-ci", "--repo", "example/repo", "--pr", "43", "--sha", ciWaitLimitHead, "--timeout", "40s")
	cmd.Env = append(os.Environ(), "ENVOY_URL="+server.URL, "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"LEGION_GH_PATH="+gh, "WAIT_CI_GH_CALLED="+ghCalled)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	refused, lines := make(chan string, 1), make(chan string, 1)
	go func() {
		var all strings.Builder
		for scanner := bufio.NewScanner(stderr); scanner.Scan(); {
			all.WriteString(scanner.Text() + "\n")
			if strings.Contains(scanner.Text(), "asking Envoy again in 10s") {
				select {
				case refused <- scanner.Text():
				default:
				}
			}
		}
		select {
		case refused <- "":
		default:
		}
		lines <- all.String()
	}()
	said := testwait.Receive(t, "Legion to be refused and say when it asks again, or to end", refused)
	endHeld()
	testwait.Receive(t, "the held wait to end", held)
	waited := testwait.Receive(t, "Legion's stderr to close", lines)
	err = cmd.Wait()
	if said == "" {
		t.Fatalf("legion gh wait-ci ended with %v and never said it would ask Envoy again in 10s; stdout %q, stderr %q", err, &stdout, waited)
	}
	if err != nil || strings.TrimSpace(stdout.String()) != settled {
		t.Fatalf("legion gh wait-ci ended with %v, stdout %q, stderr %q; want exit 0 and %s", err, &stdout, waited, settled)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asked) != 2 {
		t.Fatalf("Legion asked the listener %d times, want the refused request and the served one", len(asked))
	}
	if gap := asked[1].Sub(asked[0]); gap < checkWaitRetryAfter {
		t.Errorf("Legion asked again %s after the refusal, want at least its Retry-After of %s", gap, checkWaitRetryAfter)
	}
	if _, err := os.Stat(ghCalled); !os.IsNotExist(err) {
		t.Errorf("the wait ran the GitHub CLI, or its marker could not be read: %v", err)
	}
}

const ciWaitLimitPersonHeader = "Test-Ci-Wait-Person"

func ciWaitLimitRoutes(client *bus.Client, limits *checkWaitLimits) http.Handler {
	return ciWaitLimitRoutesAs(client, limits, func(r *http.Request) ciphertoken.Caller {
		return ciphertoken.Caller{Person: r.Header.Get(ciWaitLimitPersonHeader)}
	})
}

func ciWaitLimitRoutesAs(client *bus.Client, limits *checkWaitLimits, caller func(*http.Request) ciphertoken.Caller) http.Handler {
	mux := ciWaitRoutes(Config{Client: client, limits: limits, Logger: logging.New("ci-wait-limit")})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		broker := caller(r)
		admission := callers.Admission{Broker: &broker, Recheck: func(context.Context) error { return nil }}
		mux.ServeHTTP(w, r.WithContext(callers.WithAdmission(r.Context(), admission)))
	})
}

func ciWaitLimitSubject(pr int) string {
	return fmt.Sprintf("notifications.github.example.repo.pr.%d.checks", pr)
}

func ciWaitLimitPath(pr int, timeout string) string {
	return fmt.Sprintf("%s?repo=example%%2Frepo&pr=%d&sha=%s&timeout=%s", listenerwire.CheckWaitPath, pr, ciWaitLimitHead, timeout)
}

func askCIWaitLimit(routes http.Handler, person string, pr int, timeout string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, ciWaitLimitPath(pr, timeout), nil)
	request.Header.Set(ciWaitLimitPersonHeader, person)
	reply := httptest.NewRecorder()
	routes.ServeHTTP(reply, request)
	return reply
}

func startCIWaitLimitRequest(t *testing.T, routes http.Handler, person string, pr int, timeout string) (<-chan *httptest.ResponseRecorder, func()) {
	t.Helper()
	ctx, end := context.WithCancel(testwait.Context(t))
	t.Cleanup(end)
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, ciWaitLimitPath(pr, timeout), nil)
	request.Header.Set(ciWaitLimitPersonHeader, person)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		reply := httptest.NewRecorder()
		routes.ServeHTTP(reply, request)
		done <- reply
	}()
	return done, end
}

func requireCIWaitRefusal(t *testing.T, what string, reply *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var answer listenerwire.APIError
	decoded := json.Unmarshal(reply.Body.Bytes(), &answer)
	want := strconv.Itoa(int(checkWaitRetryAfter / time.Second))
	if reply.Code != status || decoded != nil || answer.Code != code || reply.Header().Get("Retry-After") != want {
		t.Fatalf("%s answered HTTP %d, Retry-After %q, %s; want HTTP %d with code %s and Retry-After %s",
			what, reply.Code, reply.Header().Get("Retry-After"), reply.Body, status, code, want)
	}
}

func ciWaitConsumers(t *testing.T, client *bus.Client) int {
	t.Helper()
	return len(ciWaitConsumerNames(t, client))
}

func ciWaitConsumerNames(t *testing.T, client *bus.Client) []string {
	t.Helper()
	consumers, err := bus.ListConsumers(testwait.Context(t), client.Connection(), bus.Stream)
	if err != nil {
		t.Fatalf("list the consumers of %s: %v", bus.Stream, err)
	}
	var names []string
	for _, consumer := range consumers {
		if strings.HasPrefix(consumer.Name, "ci-wait-") {
			names = append(names, consumer.Name)
		}
	}
	return names
}
