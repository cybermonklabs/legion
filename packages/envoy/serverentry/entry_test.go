package serverentry_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/serverentry"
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
		for _, args := range [][]string{{"-h"}, {"--help"}, {"help"}, {"--port", "1", "--help"}, {"--root", "/srv", "-h"}} {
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
			{"--port", "1", "--help", "extra"},
			{"--port", "1", "-h", "-h"},
			{"--help=true"},
			{"-help"},
			{"--port", "1", "-help"},
			{"--port", "1", "--h"},
			{"---port", "1"},
		} {
			got := runEntry(t, fixture(), args...)
			if got.code != 2 || got.starts != 0 || got.parsedAfterRun || got.stdout != "" || !strings.Contains(got.stderr, "fixtured was not started: ") {
				t.Fatalf("%q: exit %d, %d starts, parsing ended %v, stdout %q, stderr %q; want exit 2 with a refusal, no start, parsing not ended, no stdout", args, got.code, got.starts, got.parsedAfterRun, got.stdout, got.stderr)
			}
		}
	})
	t.Run("refusal does not echo a word, an option or a value", func(t *testing.T) {
		for _, c := range []struct {
			args []string
			want string
		}{
			{[]string{"s3cr3t-word"}, "1 word is not an option"},
			{[]string{"--s3cr3t-option"}, "an option is not one that it declares"},
			{[]string{"--s3cr3t-option=s3cr3t-value"}, "an option is not one that it declares"},
			{[]string{"--port", "s3cr3t-value"}, "the value of -port is not valid"},
			{[]string{"--port=s3cr3t-value"}, "the value of -port is not valid"},
			{[]string{"--root", "/srv", "--port"}, "-port needs a value"},
			{[]string{"--port=s3cr3t-value", "--s3cr3t-option"}, "the value of -port is not valid"},
		} {
			got := runEntry(t, fixture(), c.args...)
			if got.code != 2 || strings.Contains(got.stdout+got.stderr, "s3cr3t") || !strings.Contains(got.stderr, c.want) {
				t.Fatalf("%q: exit %d, stdout %q, stderr %q; want exit 2 naming %q and no caller token", c.args, got.code, got.stdout, got.stderr, c.want)
			}
		}
	})
	t.Run("help after options parses each option once", func(t *testing.T) {
		for _, args := range [][]string{{"--root=/srv"}, {"--root=/srv", "--help"}, {"--root=/srv", "-h"}} {
			serverentry.ResetParsing()
			calls := 0
			server := fixture()
			server.Options = flag.NewFlagSet("ignored", flag.ContinueOnError)
			server.Options.Func("root", "the directory it serves, given once", func(string) error {
				calls++
				if calls > 1 {
					return errors.New("given twice")
				}
				return nil
			})
			var stdout, stderr bytes.Buffer
			code := server.Run(args, &stdout, &stderr, func() int { return 7 })
			want := 0
			if len(args) == 1 {
				want = 7
			}
			if code != want || calls != 1 || stderr.Len() != 0 {
				t.Fatalf("%q: exit %d, %d parses of -root, stderr %q; want exit %d after one parse", args, code, calls, stderr.String(), want)
			}
		}
		serverentry.ResetParsing()
	})
	t.Run("help shows each default that is not its type's zero", func(t *testing.T) {
		serverentry.ResetParsing()
		t.Cleanup(serverentry.ResetParsing)
		server := fixture()
		server.Options = flag.NewFlagSet("ignored", flag.ContinueOnError)
		server.Options.String("mode", "false", "the mode it runs in")
		server.Options.Int("port", 0, "the port it listens on")
		var stdout, stderr bytes.Buffer
		code := server.Run([]string{"--help"}, &stdout, &stderr, func() int { return 0 })
		if code != 0 || !strings.Contains(stdout.String(), `(default "false")`) || strings.Contains(stdout.String(), "(default 0)") {
			t.Fatalf("exit %d, stdout %q; want the string default \"false\" shown and the int zero hidden", code, stdout.String())
		}
	})
	t.Run("help calls no option value", func(t *testing.T) {
		serverentry.ResetParsing()
		t.Cleanup(serverentry.ResetParsing)
		value := &countingValue{}
		options := flag.NewFlagSet("ignored", flag.ContinueOnError)
		options.Var(value, "source", "the `FILE` it reads")
		value.calls = 0
		server := fixture()
		server.Options = options
		var stdout, stderr bytes.Buffer
		code := server.Run([]string{"--help"}, &stdout, &stderr, func() int { return 0 })
		if code != 0 || value.calls != 0 || !strings.Contains(stdout.String(), "-source FILE") {
			t.Fatalf("exit %d, %d calls of the option's value, stdout %q; want exit 0, no call and -source FILE", code, value.calls, stdout.String())
		}
	})
	t.Run("stdout refuses the help or the version", func(t *testing.T) {
		for _, args := range [][]string{{"--help"}, {"help"}, {"--port", "1", "--help"}, {"--version"}} {
			serverentry.ResetParsing()
			server := fixture()
			server.Options = flag.NewFlagSet("ignored", flag.ContinueOnError)
			server.Options.Int("port", 0, "the port it listens on")
			var stderr bytes.Buffer
			code := server.Run(args, closedWriter{}, &stderr, func() int { return 0 })
			if code != 1 || !strings.Contains(stderr.String(), "was not written") {
				t.Fatalf("%q: exit %d, stderr %q; want exit 1 saying the output was not written", args, code, stderr.String())
			}
		}
		serverentry.ResetParsing()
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
	t.Run("reserved option names", func(t *testing.T) {
		for _, name := range []string{"h", "help", "version"} {
			serverentry.ResetParsing()
			server := fixture()
			server.Options = flag.NewFlagSet("ignored", flag.ContinueOnError)
			server.Options.Bool(name, false, "a product option")
			var stdout, stderr bytes.Buffer
			starts := 0
			code := server.Run([]string{"--" + name}, &stdout, &stderr, func() int { starts++; return 0 })
			if code != 1 || starts != 0 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "-"+name) {
				t.Fatalf("an option named %s: exit %d, %d starts, stdout %q, stderr %q; want exit 1 naming it, no start", name, code, starts, stdout.String(), stderr.String())
			}
		}
		serverentry.ResetParsing()
	})
}

type countingValue struct{ calls int }

func (v *countingValue) String() string   { v.calls++; return "" }
func (v *countingValue) Set(string) error { v.calls++; return nil }
func (v *countingValue) IsBoolFlag() bool { v.calls++; return false }

type closedWriter struct{}

func (closedWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
