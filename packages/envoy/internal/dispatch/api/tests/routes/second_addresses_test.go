//go:build testhooks

package routes_test

import (
	"bytes"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
)

func secondAddressParts() []func(*testing.T) {
	return []func(*testing.T){
		TestASecondAddressAnswersEachCallerAsThePublicOnePart1,
		TestASecondAddressAnswersEachCallerAsThePublicOnePart2,
		TestASecondAddressAnswersEachCallerAsThePublicOnePart3,
		TestASecondAddressAnswersEachCallerAsThePublicOnePart4,
		TestASecondAddressAnswersEachCallerAsThePublicOnePart5,
		TestASecondAddressAnswersEachCallerAsThePublicOnePart6,
	}
}

type secondAddress struct {
	route  core.ApiRouteForTest
	public callerfixture.CallerMount
	server callerfixture.CallerServer
}

func (address secondAddress) Name() string {
	_, _, caseName := address.public.Address()
	return callerfixture.CallerMountName(address.route.Method, address.route.Pattern, caseName) + ", " + address.server.String()
}

func (address secondAddress) internal(t *testing.T, send callerfixture.CallerSend) callerfixture.CallerSend {
	t.Helper()
	send = send.AtItsCase(t)
	method, pattern, _ := address.public.Address()
	send.Method, send.Target = address.route.Method, callerTargetAt(callerfixture.CallerMount{Method: method, Pattern: pattern}, address.route.Pattern, send.Target)
	return send
}

func secondAddresses(t *testing.T, table []core.ApiRouteForTest, mounts []callerfixture.CallerMount) []secondAddress {
	t.Helper()
	var walk []secondAddress
	for _, route := range table {
		if !route.AtSecondAddress() {
			continue
		}
		method, pattern := route.KeyedAddress()
		mounted := false
		for _, mount := range mounts {
			if atMethod, atPattern, _ := mount.Address(); atMethod != method || atPattern != pattern {
				continue
			}
			mounted = true
			for _, server := range callerServers {
				if callerServerSends(server, mount) {
					walk = append(walk, secondAddress{route: route, public: mount, server: server})
				}
			}
		}
		if !mounted {
			t.Fatalf("no server mounts %s %s, the public address of %s %s", method, pattern, route.Method, route.Pattern)
		}
	}
	return walk
}

func secondAddressesOfPart(walk []secondAddress, part int) []secondAddress {
	var own []secondAddress
	for at := part; at < len(walk); at += len(secondAddressParts()) {
		own = append(own, walk[at])
	}
	return own
}

func TestEachSecondAddressIsComparedByOnePart(t *testing.T) {
	t.Parallel()
	walk := secondAddresses(t, apptest.ReadOnlyTable(), callerfixture.CallerMounts(t))
	if len(walk) == 0 {
		t.Fatal("no row has an internal address beside its public one")
	}
	listed := map[string]bool{}
	for _, part := range secondAddressParts() {
		name := apitest.TestName(part)
		if listed[name] {
			t.Errorf("secondAddressParts lists %s twice, so no test compares the addresses of its second place", name)
		}
		listed[name] = true
	}
	answered := map[string]bool{}
	for row, answer := range readCallerAnswers(t).byRow(t) {
		if answer.Status < http.StatusBadRequest {
			answered[callerfixture.CallerMountName(row.method, row.pattern, row.caseName)] = true
		}
	}
	for _, address := range walk {
		if public := address.public.Name(); !answered[public] {
			t.Errorf("the recorded answers hold none below 400 for %s, so no body of %s is compared", public, address.Name())
		}
	}
}

// A route with cases that has an internal address too is compared there once for each case, with the
// words that choose the case and the values at the places where the internal address has them.
func TestEachCaseOfASecondAddressIsCompared(t *testing.T) {
	t.Parallel()
	row := listedHoldRow(&core.Server{})
	row.Pattern = "/made-up-holds/{issue}"
	row.Internal = core.InternalAddress{Programs: []core.Program{core.LegionDaemon}, Pattern: "/made-up-held/{issue}/holds"}
	var table []core.ApiRouteForTest
	var mounts []callerfixture.CallerMount
	for _, route := range requestkit.MountRowForTest(row) {
		if table = append(table, route); !route.AtSecondAddress() {
			mounts = append(mounts, callerfixture.CallerMountsOf(route)...)
		}
	}
	targets := map[string]string{}
	for _, address := range secondAddresses(t, table, mounts) {
		send := callerfixture.CallerSend{Method: http.MethodDelete, Target: strings.NewReplacer("{key}", "TEST-1", "{session_id}", "s1").Replace(address.public.Pattern), At: address.public.At}
		sent := address.internal(t, send)
		targets[address.Name()] = sent.Method + " " + sent.Target
	}
	const claim, subscription = "DELETE /api/internal/made-up-held/{issue}/holds (claim), ", "DELETE /api/internal/made-up-held/{issue}/holds (subscription), "
	want := map[string]string{}
	for _, server := range []callerfixture.CallerServer{{}, {Public: true}} {
		want[claim+server.String()] = "DELETE /api/internal/made-up-held/TEST-1/holds?hold=claim"
		want[subscription+server.String()] = "DELETE /api/internal/made-up-held/TEST-1/holds?hold=subscription&session_id=s1"
	}
	if !maps.Equal(targets, want) {
		t.Errorf("the second address of a route with two cases is asked %v, want %v", targets, want)
	}
}

// TestASecondAddressAnswersEachCallerAsThePublicOnePart1 and the other parts send the valid request of
// each row that has both addresses to the internal one, as each kind of caller, and hold the answer to
// the one that is recorded for the public address, and its body to the body that the public one gives.
// A results-only token and a read-only token with a cut are sent to every row, recorded there or not,
// since what these two may call is decided by the route and not by its caller rule.
func TestASecondAddressAnswersEachCallerAsThePublicOnePart1(t *testing.T) {
	t.Parallel()
	compareSecondAddresses(t)
}

func TestASecondAddressAnswersEachCallerAsThePublicOnePart2(t *testing.T) {
	t.Parallel()
	compareSecondAddresses(t)
}

func TestASecondAddressAnswersEachCallerAsThePublicOnePart3(t *testing.T) {
	t.Parallel()
	compareSecondAddresses(t)
}

func TestASecondAddressAnswersEachCallerAsThePublicOnePart4(t *testing.T) {
	t.Parallel()
	compareSecondAddresses(t)
}

func TestASecondAddressAnswersEachCallerAsThePublicOnePart5(t *testing.T) {
	t.Parallel()
	compareSecondAddresses(t)
}

func TestASecondAddressAnswersEachCallerAsThePublicOnePart6(t *testing.T) {
	t.Parallel()
	compareSecondAddresses(t)
}

func compareSecondAddresses(t *testing.T) {
	t.Helper()
	if *captureCallerAnswers {
		t.Skip("a capture is the walk of TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit alone")
	}
	part := slices.IndexFunc(secondAddressParts(), func(test func(*testing.T)) bool { return apitest.TestName(test) == t.Name() })
	if part < 0 {
		t.Fatalf("secondAddressParts does not list %s, so nothing says which addresses it compares", t.Name())
	}
	mounts, requests, want := sharedCallerParts(t)
	service, iap := apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t)
	for _, address := range secondAddressesOfPart(secondAddresses(t, apptest.ReadOnlyTable(), mounts), part) {
		t.Run(address.Name(), func(t *testing.T) {
			t.Parallel()
			newWorld := callerfixture.NewCallerWrites
			if address.public.Method == http.MethodGet {
				newWorld = callerfixture.NewCallerReads
			}
			internal := func(send callerfixture.CallerSend) callerfixture.CallerSend { return address.internal(t, send) }
			var world *callerfixture.CallerWorld
			answered, beside := map[string]map[string]string{}, map[string]map[string]string{}
			for where, moved := range map[string]func(callerfixture.CallerSend) callerfixture.CallerSend{"the public address": nil, "the internal address": internal} {
				if world == nil || address.public.Method != http.MethodGet {
					world = newWorld(t, address.server, service, iap, callerfixture.CallerQuiet)
				}
				run := &callerRun{want: want, held: map[callerRow]bool{}, failures: map[string][]string{}, counts: map[string]map[string]int{},
					reached: map[callerReach]bool{}, moved: moved, bodies: map[string]string{},
					beside: map[string]string{"results": "", "read-only-cut": ""}}
				run.Answers(t, world, address.public, requests[address.public.Name()](t, world, address.public))
				for pass, failures := range run.failures {
					for _, failure := range failures {
						t.Errorf("at %s, %s: %s", where, pass, failure)
					}
				}
				if len(run.held) == 0 {
					t.Errorf("no answer at %s was compared", where)
				}
				answered[where], beside[where] = run.bodies, run.beside
			}
			if got, want := beside["the internal address"], beside["the public address"]; !maps.Equal(got, want) {
				t.Errorf("the callers that no row records here get %v at the internal address, want the public one's answers: %v", got, want)
			}
			for caller, body := range answered["the public address"] {
				want, got := comparedBody(body), comparedBody(answered["the internal address"][caller])
				if !bytes.Equal(got, want) {
					t.Errorf("%s gets %s at the internal address, want the public one's answer: %s", caller, got, want)
				}
			}
		})
	}
}

var (
	tourProjectPattern = regexp.MustCompile(`(?i)\btour[0-9]+`)
	eventIDPattern     = regexp.MustCompile(`"event_id":[0-9]+`)
)

func comparedBody(body string) []byte {
	body = tourProjectPattern.ReplaceAllString(body, "<PROJECT>")
	body = eventIDPattern.ReplaceAllString(body, `"event_id":<EVENT_ID>`)
	return (&v1Normalizer{}).normalize([]byte(body))
}

func callerTargetAt(mount callerfixture.CallerMount, pattern, target string) string {
	values := mount.PathValues(target)
	segments := strings.Split(pattern, "/")
	for at, segment := range segments {
		if name, wildcard := strings.CutPrefix(segment, "{"); wildcard {
			segments[at] = url.PathEscape(values[strings.TrimSuffix(name, "}")])
		}
	}
	moved := strings.Join(segments, "/")
	if _, query, asked := strings.Cut(target, "?"); asked {
		moved += "?" + query
	}
	return moved
}
