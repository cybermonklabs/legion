package main

import (
	"fmt"
	"path"
	"strings"
	"testing"
)

// legacyContextBuild is a build of a legacy JetStream context: a call of (*nats.Conn).JetStream,
// as the census's REQ and LOCAL lines name it, or the method taken as a value, as its VALUE lines
// do.
const (
	legacyContextBuild      = "nats.Conn.JetStream"
	legacyContextBuildValue = "(*nats.Conn).JetStream"
)

// jetStreamOnFile and jetStreamOnFunction are the one place a legacy JetStream context is built:
// bus.JetStreamOn, whose context is the wrappers' (main.go's wrapperTypes).
const (
	jetStreamOnFile     = "internal/bus/reconnecting.go"
	jetStreamOnFunction = "JetStreamOn"
)

// unwrappedBuilders are the packages TestEveryLegacyContextIsBuiltInJetStreamOn does not read,
// each by its directory, with "dir/..." for it and each package under it, and its reason: each
// builds JetStream contexts of its own, and its requests are no listener's or relay's.
var unwrappedBuilders = []struct{ dir, reason string }{
	{"loadtest/...", "a load test, whose requests census-sites.md ends \"not a listener's or a relay's request\""},
	{"internal/testnats/cmd/refillrig", "a test rig, whose requests census-sites.md ends \"not a listener's or a relay's request\""},
}

// TestEveryLegacyContextIsBuiltInJetStreamOn holds the premise of census -callers' wrapper lines
// (t-bound-jetstream, Decision 13): a call of a legacy JetStream interface's method is a call of
// the wrappers only when its context was built in bus.JetStreamOn. It reads the non-test files of
// every package the census keeps, Dispatch's included, through the census's own type-check, so a
// build through any receiver of type *nats.Conn is found, but the packages of unwrappedBuilders,
// and fails on each build of a legacy context outside JetStreamOn, naming it.
func TestEveryLegacyContextIsBuiltInJetStreamOn(t *testing.T) {
	root := censusRoot(t)
	builtInJetStreamOn := false
	var problems []string
	for _, s := range censusSites(t, root) {
		if s.prefix != "" || s.kind == "VALUE" && s.callee != legacyContextBuildValue || s.kind != "VALUE" && s.callee != legacyContextBuild {
			continue
		}
		if reason, ok := unwrappedBuilder(path.Dir(s.file)); ok {
			t.Logf("%s, in %s, is not read: %s", s.text, s.function, reason)
			continue
		}
		if s.file == jetStreamOnFile && s.function == jetStreamOnFunction {
			builtInJetStreamOn = true
			continue
		}
		problems = append(problems, fmt.Sprintf("%s, in %s, builds a legacy JetStream context outside bus.JetStreamOn (%s), so its requests are not the wrappers'", s.text, s.function, jetStreamOnFile))
	}
	if !builtInJetStreamOn {
		t.Fatalf("the census of %s prints no build of a legacy JetStream context in bus.JetStreamOn (%s), so it read nothing this test can judge", root, jetStreamOnFile)
	}
	for _, problem := range problems {
		t.Error(problem)
	}
}

// unwrappedBuilder is the reason unwrappedBuilders gives the package at dir, and whether it names
// one.
func unwrappedBuilder(dir string) (string, bool) {
	for _, builder := range unwrappedBuilders {
		if base, ok := strings.CutSuffix(builder.dir, "/..."); ok && (dir == base || strings.HasPrefix(dir, base+"/")) || dir == builder.dir {
			return builder.reason, true
		}
	}
	return "", false
}
