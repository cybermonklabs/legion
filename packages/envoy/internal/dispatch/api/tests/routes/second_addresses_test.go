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
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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
// A refusal is compared in the codes of the cases: where the public address answers a code that has a
// partner (apicode.Code.Partner), the internal one has to answer the partner.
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
	wantInternal := maps.Clone(want)
	for row, answer := range wantInternal {
		answer.Code = inTheCodesOfTheCases(answer.Code)
		wantInternal[row] = answer
	}
	service, iap := apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t)
	for _, address := range secondAddressesOfPart(secondAddresses(t, apptest.ReadOnlyTable(), mounts), part) {
		t.Run(address.Name(), func(t *testing.T) {
			t.Parallel()
			newWorld := callerfixture.NewCallerWrites
			if address.public.Method == http.MethodGet {
				newWorld = callerfixture.NewCallerReads
			}
			internal := func(send callerfixture.CallerSend) callerfixture.CallerSend { return address.internal(t, send) }
			compare := func(unkeyed bool, callers ...string) map[string]callerfixture.WalkedAnswer {
				var world *callerfixture.CallerWorld
				runs := map[string]*callerRun{}
				wants := map[string]map[callerRow]callerAnswer{"the public address": want, "the internal address": wantInternal}
				for where, moved := range map[string]func(callerfixture.CallerSend) callerfixture.CallerSend{"the public address": nil, "the internal address": internal} {
					if world == nil || address.public.Method != http.MethodGet {
						world = newWorld(t, address.server, service, iap, callerfixture.CallerQuiet)
					}
					run := &callerRun{want: wants[where], held: map[callerRow]bool{}, failures: map[string][]string{}, counts: map[string]map[string]int{},
						reached: map[callerReach]bool{}, moved: moved, unkeyed: unkeyed, bodies: map[string]callerfixture.WalkedAnswer{}, beside: map[string]string{}}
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
				for caller, answer := range public.beside {
					public.beside[caller] = inTheCodesOfTheCases(answer)
				}
				if !maps.Equal(internal.beside, public.beside) {
					t.Errorf("the callers that no row records here get %v at the internal address, want the public one's answers: %v", internal.beside, public.beside)
				}
				method, pattern, _ := address.public.Address()
				for caller, want := range public.bodies {
					got := internal.bodies[caller]
					if want.Status >= http.StatusBadRequest {
						want.Text = inTheCodesOfTheCases(want.Text)
					}
					got.Text = strings.ReplaceAll(got.Text, address.route.Method+" "+address.route.Pattern, method+" "+pattern)
					if got.ContentType != want.ContentType || !bytes.Equal(comparedBody(got.Text), comparedBody(want.Text)) {
						t.Errorf("%s gets %s %s at the internal address, want the public one's answer: %s %s",
							caller, got.ContentType, comparedBody(got.Text), want.ContentType, comparedBody(want.Text))
					}
				}
				return public.bodies
			}
			answers := compare(false, "results", "read-only-cut")
			if address.public.Method != http.MethodGet {
				admitted := slices.IndexFunc(callerfixture.CapturedCallers(), func(kind callerfixture.CapturedCaller) bool {
					answer, sent := answers[kind.Id]
					return sent && answer.Status < http.StatusBadRequest
				})
				if admitted < 0 && address.server != (callerfixture.CallerServer{}) {
					return
				}
				if admitted < 0 {
					t.Fatalf("no caller is admitted at %s, so none can send it without an Idempotency-Key", address.Name())
				}
				compare(true, callerfixture.CapturedCallers()[admitted].Id)
			}
		})
	}
}

var (
	tourProjectPattern    = regexp.MustCompile(`(?i)\btour[0-9]+`)
	eventIDPattern        = regexp.MustCompile(`"event_id":[0-9]+`)
	lackingSecondsPattern = regexp.MustCompile(`"oldest_lacking_seconds":[0-9]+`)
)

var refusalCode = regexp.MustCompile(`[A-Z][A-Z0-9_]+|#[a-z][a-z0-9_]+`)

var partnerNames = sync.OnceValue(func() map[string]string {
	names := map[string]string{}
	for _, code := range apicode.All() {
		if partner, paired := code.Partner(); paired {
			names[code.Name()] = partner.Name()
			names["#"+strings.ToLower(code.Name())] = "#" + strings.ToLower(partner.Name())
		}
	}
	return names
})

func inTheCodesOfTheCases(refusal string) string {
	return refusalCode.ReplaceAllStringFunc(refusal, func(word string) string {
		if partner, paired := partnerNames()[word]; paired {
			return partner
		}
		return word
	})
}

func comparedBody(body string) []byte {
	body = tourProjectPattern.ReplaceAllString(body, "<PROJECT>")
	body = eventIDPattern.ReplaceAllString(body, `"event_id":<EVENT_ID>`)
	body = lackingSecondsPattern.ReplaceAllString(body, `"oldest_lacking_seconds":<SECONDS>`)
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
