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
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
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
	public callerMount
	server callerServer
}

func (address secondAddress) Name() string {
	return address.route.Method + " " + address.route.Pattern + ", " + address.server.String()
}

func secondAddresses(t *testing.T, mounts []callerMount) []secondAddress {
	t.Helper()
	var walk []secondAddress
	for _, route := range apptest.ReadOnlyTable() {
		if !route.AtSecondAddress() {
			continue
		}
		method, pattern := route.KeyedAddress()
		at := slices.IndexFunc(mounts, func(mount callerMount) bool { return mount.method == method && mount.pattern == pattern })
		if at < 0 {
			t.Fatalf("no server mounts %s %s, the public address of %s %s", method, pattern, route.Method, route.Pattern)
		}
		for _, server := range callerServers {
			if server.sends(mounts[at]) {
				walk = append(walk, secondAddress{route: route, public: mounts[at], server: server})
			}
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
	walk := secondAddresses(t, callerMounts(t))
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
			answered[row.method+" "+row.pattern] = true
		}
	}
	for _, address := range walk {
		if public := address.public.method + " " + address.public.pattern; !answered[public] {
			t.Errorf("the recorded answers hold none below 400 for %s, so no body of %s is compared", public, address.Name())
		}
	}
}

// TestASecondAddressAnswersEachCallerAsThePublicOnePart1 and the other parts send the valid request of
// each row that has both addresses to the internal one, as each kind of caller, and hold the answer to
// the one that is recorded for the public address, and its body to the body that the public one gives.
// A results-only token and a read-only token with a cut are sent to every row, recorded there or not,
// since what these two may call is decided by the route and not by its caller rule. A write is also
// sent without an Idempotency-Key, as the first caller that it admits. A server of other settings
// is sent only the callers that these settings concern, and where it admits none of them, the keyless
// write is compared at the server of the first settings alone.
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
	service, iap := apitest.NewServiceTokenIssuer(t), newCallerIAP(t)
	for _, address := range secondAddressesOfPart(secondAddresses(t, mounts), part) {
		t.Run(address.Name(), func(t *testing.T) {
			t.Parallel()
			newWorld := newCallerWrites
			if address.public.method == http.MethodGet {
				newWorld = newCallerReads
			}
			internal := func(send callerSend) callerSend {
				send.method, send.target = address.route.Method, address.public.targetAt(address.route.Pattern, send.target)
				return send
			}
			compare := func(unkeyed bool, callers ...string) map[string]walkedAnswer {
				var world *callerWorld
				runs := map[string]*callerRun{}
				for where, moved := range map[string]func(callerSend) callerSend{"the public address": nil, "the internal address": internal} {
					if world == nil || address.public.method != http.MethodGet {
						world = newWorld(t, address.server, service, iap, callerQuiet)
					}
					run := &callerRun{want: want, held: map[callerRow]bool{}, failures: map[string][]string{}, counts: map[string]map[string]int{},
						reached: map[callerReach]bool{}, moved: moved, unkeyed: unkeyed, bodies: map[string]walkedAnswer{}, beside: map[string]string{}}
					for _, caller := range callers {
						run.beside[caller] = ""
					}
					run.Answers(t, world, address.public, requests[address.public.Name()](t, world, address.public))
					for pass, failures := range run.failures {
						for _, failure := range failures {
							t.Errorf("at %s, %s: %s", where, pass, failure)
						}
					}
					for caller, answer := range run.beside {
						if answer == "" {
							t.Errorf("nothing was sent to %s as %s, which is no caller that the walk knows", where, caller)
						}
					}
					if len(run.held) == 0 && !unkeyed {
						t.Errorf("no answer at %s was compared", where)
					}
					runs[where] = run
				}
				public, internal := runs["the public address"], runs["the internal address"]
				if !maps.Equal(internal.beside, public.beside) {
					t.Errorf("the callers that no row records here get %v at the internal address, want the public one's answers: %v", internal.beside, public.beside)
				}
				for caller, want := range public.bodies {
					got := internal.bodies[caller]
					got.text = strings.ReplaceAll(got.text, address.route.Method+" "+address.route.Pattern, address.public.Name())
					if got.contentType != want.contentType || !bytes.Equal(comparedBody(got.text), comparedBody(want.text)) {
						t.Errorf("%s gets %s %s at the internal address, want the public one's answer: %s %s",
							caller, got.contentType, comparedBody(got.text), want.contentType, comparedBody(want.text))
					}
				}
				return public.bodies
			}
			answers := compare(false, "results", "read-only-cut")
			if address.public.method != http.MethodGet {
				admitted := slices.IndexFunc(capturedCallers(), func(kind capturedCaller) bool {
					answer, sent := answers[kind.id]
					return sent && answer.status < http.StatusBadRequest
				})
				if admitted < 0 && address.server != (callerServer{}) {
					return
				}
				if admitted < 0 {
					t.Fatalf("no caller is admitted at %s, so none can send it without an Idempotency-Key", address.Name())
				}
				compare(true, capturedCallers()[admitted].id)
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

func (mount callerMount) targetAt(pattern, target string) string {
	values := mount.pathValues(target)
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
