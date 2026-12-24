package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

// TestTheJSAPIModeNamesEachSiteAndEachHelperCall runs -jsapi over the two modules under
// testdata/jsapi, whose nats.go is the stub module beside them, so go list builds them with no
// network and no module cache. daemon has the daemon's module path and takes eventline from the
// stub of envoy's module; envoy has Envoy's, with a stand-in of the bus, its request helpers and a
// wrapper.
// Each case's comment says what it prints: in daemon, internal/intake holds the cases (reach.go
// those that reach a request only in ways no caller waits on), internal/kv implements intake's
// leaderReader, and internal/unbuilt, which the program does not build, prints nothing; in envoy,
// internal/store calls the bus's helpers, directly and through interfaces.
func TestTheJSAPIModeNamesEachSiteAndEachHelperCall(t *testing.T) {
	// The modules are no modules of the repository's go.work, and need nothing downloaded.
	t.Setenv("GOWORK", "off")
	t.Setenv("GOPROXY", "off")
	exceptions := filepath.Join("testdata", "jsapi", "exceptions.txt")
	daemon := []string{
		"SITE internal/intake/intake.go:26 Durable.Info nats.JetStreamManager.ConsumerInfo",
		"SITE internal/intake/intake.go:36 streamExists jetstream.JetStream.Stream",
		"SITE internal/intake/intake.go:42 bindDurable nats.JetStream.Subscribe",
		"SITE internal/intake/intake.go:62 lastMessage intake.Requester.Request",
		"SITE internal/intake/intake.go:84 purge nats.Conn.RequestWithContext",
		"SITE internal/intake/intake.go:123 stopWatch nats.KeyWatcher.Stop",
		"SITE internal/intake/intake.go:130 stopKeyWatch jetstream.KeyWatcher.Stop",
		"SITE internal/intake/reach.go:32 reconnects.reconnect nats.JetStreamManager.StreamInfo",
		"SITE internal/kv/kv.go:17 Bucket.GetFromLeader nats.JetStreamManager.StreamInfo",
		"EXCEPTED internal/intake/intake.go:42 bindDurable nats.JetStream.Subscribe the bind's own consumer read, whose answer nats.go handles inside Subscribe",
		"MISSING internal/intake/intake.go:36 streamExists jetstream.JetStream.Stream",
		"MISSING internal/intake/intake.go:130 stopKeyWatch jetstream.KeyWatcher.Stop",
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
		{"the daemon's program", "daemon", nil, daemon},
		{"Envoy's programs", "envoy", nil, envoy},
		// The pattern narrows the lines, not what the census reads: the bus, outside it, still
		// makes getter's method one whose implementation's body makes a request.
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
}
