//go:build testhooks

package serverentry_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/serverentry"
)

func panicOf(f func()) (message string) {
	defer func() {
		if r := recover(); r != nil {
			message, _ = r.(string)
			if message == "" {
				message = "a panic that is not a string"
			}
		}
	}()
	f()
	return ""
}

func TestAccessorParseBoundary(t *testing.T) {
	t.Setenv("SERVERENTRY_FIXTURE_SETTING", "the value")
	serverentry.ResetParsing()
	t.Cleanup(serverentry.ResetParsing)

	reads := map[string]func(){
		"Lookup":    func() { serverentry.Lookup("SERVERENTRY_FIXTURE_SETTING") },
		"Getenv":    func() { serverentry.Getenv("SERVERENTRY_FIXTURE_SETTING") },
		"CheckRead": func() { serverentry.CheckRead("SERVERENTRY_FIXTURE_SETTING") },
		"Environ":   func() { serverentry.Environ() },
	}
	for name, read := range reads {
		message := panicOf(read)
		if message == "" {
			t.Fatalf("%s before parsing ended returned; want a panic", name)
		}
		want := "SERVERENTRY_FIXTURE_SETTING"
		if name == "Environ" {
			want = "the environment"
		}
		if !strings.Contains(message, "before argument parsing ended") || !strings.Contains(message, want) {
			t.Fatalf("%s before parsing ended panicked with %q; want it to name %q and the parse boundary", name, message, want)
		}
	}
	if serverentry.ParsingEnded() {
		t.Fatal("a refused read ended parsing")
	}

	serverentry.EndParsing()
	serverentry.EndParsing()
	if !serverentry.ParsingEnded() {
		t.Fatal("EndParsing did not end parsing")
	}
	for name, read := range reads {
		if message := panicOf(read); message != "" {
			t.Fatalf("%s after parsing ended panicked with %q", name, message)
		}
	}
	if value, ok := serverentry.Lookup("SERVERENTRY_FIXTURE_SETTING"); !ok || value != "the value" {
		t.Fatalf("Lookup = %q, %v; want %q, true", value, ok, "the value")
	}
	if value, ok := serverentry.Lookup("SERVERENTRY_FIXTURE_UNSET"); ok || value != "" {
		t.Fatalf("Lookup of an unset setting = %q, %v; want \"\", false", value, ok)
	}
	if value := serverentry.Getenv("SERVERENTRY_FIXTURE_SETTING"); value != "the value" {
		t.Fatalf("Getenv = %q; want %q", value, "the value")
	}
	if !slices.Contains(serverentry.Environ(), "SERVERENTRY_FIXTURE_SETTING=the value") {
		t.Fatal("Environ lacks SERVERENTRY_FIXTURE_SETTING=the value")
	}
}
