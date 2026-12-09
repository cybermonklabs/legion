package listenerwire_test

// The listener's Go clients held to its wire package: wirecheck.Check type-checks them over
// the export data of `go list -deps -export`, which it runs in each module's own directory.
//ci:builds packages/envoy ./internal/cipher/wake ./internal/dispatch/envoy ./loadtest/listenerclient ./internal/testnats/cmd/refillrig TestListenerClientsUseListenerwire wirecheck.Check runs go list -deps -export over them in packages/envoy (internal/wirecheck/wirecheck.go goList)
//ci:builds packages/daemon ./internal/notify ./internal/controller TestListenerClientsUseListenerwire wirecheck.Check runs go list -deps -export over them in packages/daemon (internal/wirecheck/wirecheck.go goList)

import (
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/wirecheck"
)

// The listener's Go clients encode every request body and decode every answer with a type this
// package declares, and copy none, whole or in part: the broker's wake, Dispatch's client, the
// load-test rigs' listener client and the refill rig, and the daemon's publisher and controller
// probe, which is another module and so is read by its own directory. A type with the same
// fields, a map and an anonymous struct are each a finding. Each module is a subtest of its own
// and they run in parallel: each loads its own export data with a `go` command of its own
// (wirecheck.Check), the two share no state but the Go build cache, which serves two commands at
// once, and the row takes the time of the slower load rather than the sum of the two.
func TestListenerClientsUseListenerwire(t *testing.T) {
	const wire = "github.com/sjawhar/envoy/listenerwire"
	for _, clients := range []struct {
		module string
		dir    string
		pkgs   []string
	}{
		{module: "the envoy module", dir: "..", pkgs: []string{"./internal/cipher/wake", "./internal/dispatch/envoy", "./loadtest/listenerclient", "./internal/testnats/cmd/refillrig"}},
		{module: "the daemon module", dir: "../../daemon", pkgs: []string{"./internal/notify", "./internal/controller"}},
	} {
		t.Run(clients.module, func(t *testing.T) {
			t.Parallel()
			for _, finding := range wirecheck.Check(t, clients.dir, clients.pkgs, wire, nil) {
				t.Errorf("%s: %s", clients.dir, finding)
			}
		})
	}
}

// namesListenerRoute reports whether s, a string literal's value, names a route of the listener's
// API, which the listener mounts whole at /v1 of its base URL (cmd/listener/main.go, v1Handler): a
// /v1 path segment at the start of s, after a format verb that stands for the base ("%s/v1/..."),
// or after a URL's scheme and host with no path between ("http://host:port/v1/..."), and the
// "v1" segment a path join takes on its own. A /v1 after a path segment is another API's version
// (Dispatch's /api/v1, the metadata server's /computeMetadata/v1), which the harness also calls.
func namesListenerRoute(s string) bool {
	if s == "v1" || strings.HasPrefix(s, "v1/") {
		return true
	}
	for i := strings.Index(s, "/v1"); i >= 0; {
		end := i + len("/v1")
		if end == len(s) || strings.ContainsRune("/?#", rune(s[end])) {
			if before := s[:i]; before == "" || formatVerbAtEnd.MatchString(before) || baseURLOnly.MatchString(before) {
				return true
			}
		}
		next := strings.Index(s[end:], "/v1")
		if next < 0 {
			break
		}
		i = end + next
	}
	return false
}

var (
	formatVerbAtEnd = regexp.MustCompile(`%[a-z]$`)
	baseURLOnly     = regexp.MustCompile(`^[a-z][a-z0-9+.-]*://[^/]*$`)
)

func TestTheRouteGuardNamesEveryFormOfAListenerRoute(t *testing.T) {
	for value, want := range map[string]bool{
		"/v1":                                true,
		"/v1/":                               true,
		"/v1/sessions":                       true,
		"/v1/a-route-added-later":            true,
		"%s/v1/interests/subscribe":          true,
		"GET %s/v1/sessions answered %d":     true,
		"http://127.0.0.1:8080/v1/sessions":  true,
		"https://listener.example/v1?x=1":    true,
		"v1":                                 true,
		"v1/sessions":                        true,
		"/api/v1/issues":                     false,
		"GET %s/api/v1/projects answered %d": false,
		"http://metadata.example/computeMetadata/v1/instance": false,
		"/v10/sessions": false,
		"v12":           false,
	} {
		if got := namesListenerRoute(value); got != want {
			t.Errorf("namesListenerRoute(%q) = %v, want %v", value, got, want)
		}
	}
}
