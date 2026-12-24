package main

import (
	"bytes"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestTheJSAPIModeNamesEachSiteAndEachHelperCall runs -jsapi over the two modules under
// testdata/jsapi, whose nats.go is the stub module beside them, so go list builds them with no
// network and no module cache. daemon has the daemon's module path, its two programs, and takes
// eventline from the stub of envoy's module; envoy has Envoy's, with a stand-in of the bus, its
// request helpers and a wrapper.
// Each case's comment says what it prints: in daemon, cmd/legiond holds a site of its own,
// internal/intake holds the cases (reach.go those that reach a request only in ways no caller
// waits on), internal/kv implements intake's leaderReader, and internal/unbuilt, which no program
// builds, prints nothing; in envoy, internal/store calls the bus's helpers, directly and through
// interfaces. A program the module does not hold is an UNKNOWN line that names it.
func TestTheJSAPIModeNamesEachSiteAndEachHelperCall(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("GOPROXY", "off")
	exceptions := filepath.Join("testdata", "jsapi", "exceptions.txt")
	daemon := []string{
		"SITE cmd/legiond/main.go:15 main nats.JetStreamManager.StreamInfo",
		"SITE internal/intake/intake.go:26 Durable.Info nats.JetStreamManager.ConsumerInfo",
		"SITE internal/intake/intake.go:36 streamExists jetstream.JetStream.Stream",
		"SITE internal/intake/intake.go:42 bindDurable nats.JetStream.Subscribe",
		"SITE internal/intake/intake.go:62 lastMessage intake.Requester.Request",
		"SITE internal/intake/intake.go:84 purge nats.Conn.RequestWithContext",
		"SITE internal/intake/intake.go:123 stopWatch nats.KeyWatcher.Stop",
		"SITE internal/intake/intake.go:130 stopKeyWatch jetstream.KeyWatcher.Stop",
		"SITE internal/intake/intake.go:136 streamThenConsumer nats.JetStreamManager.StreamInfo",
		"SITE internal/intake/intake.go:139 streamThenConsumer nats.JetStreamManager.ConsumerInfo",
		"SITE internal/intake/intake.go:149 streamOrConsumer nats.JetStreamManager.StreamInfo",
		"SITE internal/intake/intake.go:151 streamOrConsumer nats.JetStreamManager.ConsumerInfo",
		"SITE internal/intake/intake.go:159 stopInItsLine nats.KeyWatcher.Stop",
		"SITE internal/intake/reach.go:32 reconnects.reconnect nats.JetStreamManager.StreamInfo",
		"SITE internal/kv/kv.go:17 Bucket.GetFromLeader nats.JetStreamManager.StreamInfo",
		"EXCEPTED internal/intake/intake.go:42 bindDurable nats.JetStream.Subscribe the bind's own consumer read, whose answer nats.go handles inside Subscribe",
		"MISSING internal/intake/intake.go:36 streamExists jetstream.JetStream.Stream",
		"MISSING internal/intake/intake.go:130 stopKeyWatch jetstream.KeyWatcher.Stop",
		"MISSING internal/intake/intake.go:136 streamThenConsumer nats.JetStreamManager.StreamInfo",
		`STRAY internal/intake/intake.go:112 lookupLine eventline.APIError "lookupLine"`,
		"STRAY internal/intake/intake.go:117 namedByItsCaller eventline.APIError nonconstant",
	}
	envoy := []string{
		"SITE internal/bus/bus.go:28 KeyValue.sentAgain nats.JetStreamManager.StreamInfo",
		"SITE internal/bus/bus.go:53 Client.ensureDurable bus.refusalReads.ConsumerInfo",
		"SITE internal/bus/raw.go:31 subjectsPage nats.Conn.RequestWithContext",
		"SITE internal/store/store.go:22 read store.getter.Get",
		"SITE internal/store/store.go:39 readDirect bus.KeyValue.Get",
		"SITE internal/store/store.go:45 stop bus.KeyWatcher.Stop",
		`INNER internal/bus/bus.go:63 KeyValue.Status eventline.APIError "KeyValue.Status"`,
		`INNER internal/bus/bus.go:73 refusalReads.AddConsumer eventline.APIError "refusalReads.AddConsumer"`,
		`UNTRACED internal/bus/raw.go:55 subjectListed eventline.APIError "subjectListed"`,
		"MISSING internal/store/store.go:39 readDirect bus.KeyValue.Get",
		`STRAY internal/bus/bus.go:80 refusalReads.DeleteConsumer eventline.APIError "refusalReads.AddConsumer"`,
		`STRAY internal/bus/raw.go:62 putRecord eventline.APIError "putRecord"`,
	}
	var store []string
	for _, line := range envoy {
		if strings.Contains(line, " internal/store/") {
			store = append(store, line)
		}
	}
	for _, c := range []struct {
		name, module string
		patterns     []string
		want         []string
	}{
		{"the daemon's programs", "daemon", nil, daemon},
		{"Envoy's programs", "envoy", nil, envoy},
		{"a pattern", "envoy", []string{"./internal/store"}, store},
	} {
		t.Run(c.name, func(t *testing.T) {
			root, err := filepath.Abs(filepath.Join("testdata", "jsapi", c.module))
			if err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			code := run(append([]string{"-jsapi", "-exceptions", exceptions, root}, c.patterns...), &stdout, &stderr)
			if got, want := stdout.String(), strings.Join(c.want, "\n")+"\n"; got != want {
				t.Errorf("census -jsapi printed\n%s\nwant\n%s\nstderr:\n%s", got, want, stderr.String())
			}
			if code != 1 {
				t.Errorf("census -jsapi exited %d, want 1 for its MISSING and STRAY lines; stderr:\n%s", code, stderr.String())
			}
		})
	}
	t.Run("a program the module does not hold", func(t *testing.T) {
		const module = "github.com/sjawhar/legion/daemon"
		held := programs[module]
		programs[module] = append(slices.Clone(held), "./cmd/absent")
		t.Cleanup(func() { programs[module] = held })
		root, err := filepath.Abs(filepath.Join("testdata", "jsapi", "daemon"))
		if err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		code := run([]string{"-jsapi", "-exceptions", exceptions, root}, &stdout, &stderr)
		var unknown []string
		for line := range strings.Lines(stdout.String()) {
			if strings.HasPrefix(line, "UNKNOWN: ") {
				unknown = append(unknown, line)
			}
		}
		if len(unknown) != 1 || !strings.Contains(unknown[0], "cmd/absent") {
			t.Errorf("census -jsapi of programs that name ./cmd/absent printed the UNKNOWN lines %q, want one naming cmd/absent; stdout:\n%s", unknown, stdout.String())
		}
		if code != 2 {
			t.Errorf("census -jsapi of programs that name ./cmd/absent exited %d, want 2; stderr:\n%s", code, stderr.String())
		}
	})
}
