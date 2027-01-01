package serverentry_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/serverentry"
)

type entryRun struct {
	code           int
	stdout, stderr string
	starts         int
	parsedAtStart  bool
	parsedAfterRun bool
	port           int
	root           string
}

func runEntry(t *testing.T, server serverentry.Server, args ...string) entryRun {
	t.Helper()
	serverentry.ResetParsing()
	t.Cleanup(serverentry.ResetParsing)
	var got entryRun
	options := flag.NewFlagSet("ignored", flag.ExitOnError)
	options.IntVar(&got.port, "port", 0, "the port it listens on")
	options.StringVar(&got.root, "root", "", "the directory it serves")
	server.Options = options
	var stdout, stderr bytes.Buffer
	got.code = server.Run(args, &stdout, &stderr, func() int {
		got.starts++
		got.parsedAtStart = serverentry.ParsingEnded()
		return 7
	})
	got.stdout, got.stderr = stdout.String(), stderr.String()
	got.parsedAfterRun = serverentry.ParsingEnded()
	return got
}

func fixture() serverentry.Server {
	return serverentry.Server{
		Name:            "fixtured",
		Serves:          "the fixture's repositories",
		SettingsCommand: "fixture config check --config FILE",
		ProductionBuild: serverentry.BuildIdentity{VersionText: "v1.2.3 (abc123)", Metadata: json.RawMessage(`{"release":"v1.2.3"}`)},
	}
}

func TestEntryWords(t *testing.T) {
	t.Run("help", func(t *testing.T) {
		for _, args := range [][]string{{"-h"}, {"--help"}, {"help"}, {"--port", "1", "--help"}} {
			got := runEntry(t, fixture(), args...)
			if got.code != 0 || got.starts != 0 || got.parsedAfterRun || got.stderr != "" {
				t.Fatalf("%q: exit %d, %d starts, parsing ended %v, stderr %q; want exit 0, no start, parsing not ended, no stderr", args, got.code, got.starts, got.parsedAfterRun, got.stderr)
			}
			for _, want := range []string{"fixtured serves the fixture's repositories.", "fixture config check --config FILE prints the settings it reads", "-port int", "the port it listens on", "-h, --help, help", "--version", "takes no commands"} {
				if !strings.Contains(got.stdout, want) {
					t.Fatalf("%q: help lacks %q:\n%s", args, want, got.stdout)
				}
			}
		}
	})
	t.Run("version", func(t *testing.T) {
		got := runEntry(t, fixture(), "--version")
		if got.code != 0 || got.starts != 0 || got.parsedAfterRun || got.stdout != "fixtured v1.2.3 (abc123)\n" || got.stderr != "" {
			t.Fatalf("--version: exit %d, %d starts, stdout %q, stderr %q; want exit 0, no start, %q", got.code, got.starts, got.stdout, got.stderr, "fixtured v1.2.3 (abc123)\n")
		}
		server := fixture()
		server.ProductionBuild = serverentry.BuildIdentity{}
		got = runEntry(t, server, "--version")
		if got.code != 0 || !strings.HasPrefix(got.stdout, "fixtured ") || strings.Count(got.stdout, "\n") != 1 {
			t.Fatalf("--version with Go's build information: exit %d, stdout %q; want exit 0 and one line starting %q", got.code, got.stdout, "fixtured ")
		}
		server.ProductionBuild = serverentry.BuildIdentity{VersionText: "v1"}
		got = runEntry(t, server, "--version")
		if got.code != 1 || got.stdout != "" || !strings.Contains(got.stderr, "incomplete") {
			t.Fatalf("--version with an incomplete production identity: exit %d, stdout %q, stderr %q; want exit 1 naming it incomplete", got.code, got.stdout, got.stderr)
		}
	})
	t.Run("refused", func(t *testing.T) {
		for _, args := range [][]string{
			{"serve"},
			{"completion"},
			{"completion", "bash"},
			{"--nonsense"},
			{"-nonsense"},
			{"help", "extra"},
			{"-h", "extra"},
			{"--help", "--port", "1"},
			{"--version", "extra"},
			{"serve", "--port", "1"},
			{"--port", "1", "serve"},
			{"--port"},
			{"--port", "many"},
			{"--", "serve"},
			{""},
		} {
			got := runEntry(t, fixture(), args...)
			if got.code != 2 || got.starts != 0 || got.parsedAfterRun || got.stdout != "" || !strings.Contains(got.stderr, "fixtured was not started: ") {
				t.Fatalf("%q: exit %d, %d starts, parsing ended %v, stdout %q, stderr %q; want exit 2 with a refusal, no start, parsing not ended, no stdout", args, got.code, got.starts, got.parsedAfterRun, got.stdout, got.stderr)
			}
		}
	})
	t.Run("refusal does not echo a word", func(t *testing.T) {
		got := runEntry(t, fixture(), "s3cr3t-word")
		if got.code != 2 || strings.Contains(got.stderr, "s3cr3t-word") {
			t.Fatalf("exit %d, stderr %q; want exit 2 without the word", got.code, got.stderr)
		}
	})
	t.Run("options start the server once", func(t *testing.T) {
		for _, args := range [][]string{{"--port", "8080", "--root", "/srv"}, {"-port=8080", "-root", "/srv"}, {"--port=8080", "--root=/srv", "--"}} {
			got := runEntry(t, fixture(), args...)
			if got.code != 7 || got.starts != 1 || !got.parsedAtStart || got.port != 8080 || got.root != "/srv" || got.stdout != "" || got.stderr != "" {
				t.Fatalf("%q: exit %d, %d starts, parsing ended at start %v, port %d, root %q, stdout %q, stderr %q; want start's 7 once after parsing ended with port 8080 and root /srv", args, got.code, got.starts, got.parsedAtStart, got.port, got.root, got.stdout, got.stderr)
			}
		}
		got := runEntry(t, fixture())
		if got.code != 7 || got.starts != 1 || !got.parsedAtStart {
			t.Fatalf("no word: exit %d, %d starts, parsing ended at start %v; want start's 7 once after parsing ended", got.code, got.starts, got.parsedAtStart)
		}
	})
	t.Run("no options", func(t *testing.T) {
		serverentry.ResetParsing()
		t.Cleanup(serverentry.ResetParsing)
		var stdout, stderr bytes.Buffer
		starts := 0
		code := fixture().Run([]string{"--port", "1"}, &stdout, &stderr, func() int { starts++; return 0 })
		if code != 2 || starts != 0 {
			t.Fatalf("an option of a server that declares none: exit %d, %d starts; want exit 2, no start", code, starts)
		}
		code = fixture().Run(nil, &stdout, &stderr, func() int { starts++; return 0 })
		if code != 0 || starts != 1 {
			t.Fatalf("no word to a server that declares no option: exit %d, %d starts; want exit 0 after one start", code, starts)
		}
	})
	t.Run("incomplete declaration", func(t *testing.T) {
		for name, server := range map[string]serverentry.Server{
			"Name":            {Serves: "x", SettingsCommand: "x"},
			"Serves":          {Name: "x", SettingsCommand: "x"},
			"SettingsCommand": {Name: "x", Serves: "x"},
		} {
			got := runEntry(t, server, "--help")
			if got.code != 1 || got.stdout != "" || !strings.Contains(got.stderr, name) {
				t.Fatalf("no %s: exit %d, stdout %q, stderr %q; want exit 1 naming %s", name, got.code, got.stdout, got.stderr, name)
			}
		}
	})
}
