package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var (
	envoyFixture  = programModule{"envoy", "github.com/cybermonklabs/legion/packages/envoy", []string{"./cmd/listener", "./cmd/dispatch", "./cmd/intake-receiver"}}
	daemonFixture = programModule{"daemon", "github.com/cybermonklabs/legion/packages/daemon", []string{"./cmd/legion", "./cmd/legiond"}}
)

// TestTheJSAPIModeNamesEachSiteAndEachHelperCall runs -jsapi over the two modules under
// testdata/jsapi, whose nats.go is the stub module beside them, so go list builds them with no
// network and no module cache, and hands run a module table that names their paths and programs.
// daemon has the daemon's module path, its two programs, and takes eventline from the stub of
// envoy's module; envoy has Envoy's, with a stand-in of the bus, its request helpers and a wrapper.
// Each case's comment says what it prints: in daemon, cmd/legiond holds a site of its own,
// internal/intake holds the cases (reach.go those whose calls reach a request and are no site),
// internal/kv implements intake's leaderReader, and internal/unbuilt, which no program
// builds, prints nothing; in envoy, internal/store calls the bus's helpers, directly and through
// interfaces, and internal/cistore holds a site that testdata's exceptions do not name and
// jsapi-exceptions.txt does (TestJSAPIExceptionsExceptThePreparedPublicationsCreate). A program the
// module does not hold is an UNKNOWN line that names it. An overlay that replaces
// cmd/legiond/main.go with a copy that drops its line and imports internal/unbuilt adds unbuilt's
// site and makes both sites MISSING, since go list and the type-check both read the copy.
func TestTheJSAPIModeNamesEachSiteAndEachHelperCall(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("GOPROXY", "off")
	exceptions := filepath.Join("testdata", "jsapi", "exceptions.txt")
	daemon := []string{
		"SITE cmd/legiond/main.go:15 main nats.JetStreamManager.StreamInfo",
		"SITE internal/intake/intake.go:26 Durable.Info nats.JetStreamManager.ConsumerInfo",
		"SITE internal/intake/intake.go:36 streamExists jetstream.JetStream.Stream",
		"SITE internal/intake/intake.go:42 bindDurable nats.JetStream.Subscribe",
		"SITE internal/intake/intake.go:63 lastMessage intake.Requester.Request",
		"SITE internal/intake/intake.go:85 purge nats.Conn.RequestWithContext",
		"SITE internal/intake/intake.go:124 stopWatch nats.KeyWatcher.Stop",
		"SITE internal/intake/intake.go:131 stopKeyWatch jetstream.KeyWatcher.Stop",
		"SITE internal/intake/intake.go:137 streamThenConsumer nats.JetStreamManager.StreamInfo",
		"SITE internal/intake/intake.go:140 streamThenConsumer nats.JetStreamManager.ConsumerInfo",
		"SITE internal/intake/intake.go:150 streamOrConsumer nats.JetStreamManager.StreamInfo",
		"SITE internal/intake/intake.go:152 streamOrConsumer nats.JetStreamManager.ConsumerInfo",
		"SITE internal/intake/intake.go:160 stopInItsLine nats.KeyWatcher.Stop",
		"SITE internal/intake/intake.go:170 createOrUpdate nats.JetStreamManager.AddConsumer",
		"SITE internal/intake/intake.go:172 createOrUpdate nats.JetStreamManager.UpdateConsumer",
		"SITE internal/intake/intake.go:183 streamsAndConsumers nats.JetStreamManager.StreamInfo",
		"SITE internal/intake/intake.go:184 streamsAndConsumers nats.JetStreamManager.ConsumerInfo",
		"SITE internal/intake/intake.go:186 streamsAndConsumers nats.JetStreamManager.StreamInfo",
		"SITE internal/intake/intake.go:187 streamsAndConsumers nats.JetStreamManager.ConsumerInfo",
		"SITE internal/intake/intake.go:199 streamOrReturn nats.JetStreamManager.StreamInfo",
		"SITE internal/intake/intake.go:202 streamOrReturn nats.JetStreamManager.ConsumerInfo",
		"SITE internal/intake/intake.go:217 streamOrBreak nats.JetStreamManager.StreamInfo",
		"SITE internal/intake/intake.go:223 streamOrBreak nats.JetStreamManager.ConsumerInfo",
		"SITE internal/intake/intake.go:237 contextStreams.StreamInfo nats.JetStreamManager.StreamInfo",
		"SITE internal/intake/reach.go:32 reconnects.reconnect nats.JetStreamManager.StreamInfo",
		"SITE internal/kv/kv.go:17 Bucket.GetFromLeader nats.JetStreamManager.StreamInfo",
		"EXCEPTED internal/intake/intake.go:237 contextStreams.StreamInfo nats.JetStreamManager.StreamInfo a forwarder that hands the answer back unread to its caller, a site that writes the line",
		"MISSING internal/intake/intake.go:36 streamExists jetstream.JetStream.Stream",
		"MISSING internal/intake/intake.go:131 stopKeyWatch jetstream.KeyWatcher.Stop",
		"MISSING internal/intake/intake.go:137 streamThenConsumer nats.JetStreamManager.StreamInfo",
		"MISSING internal/intake/intake.go:170 createOrUpdate nats.JetStreamManager.AddConsumer",
		"MISSING internal/intake/intake.go:199 streamOrReturn nats.JetStreamManager.StreamInfo",
		"MISSING internal/intake/intake.go:217 streamOrBreak nats.JetStreamManager.StreamInfo",
		`STRAY internal/intake/intake.go:113 lookupLine eventline.APIError "lookupLine"`,
		"STRAY internal/intake/intake.go:118 namedByItsCaller eventline.APIError nonconstant",
	}
	envoy := []string{
		"SITE internal/bus/bus.go:28 KeyValue.sentAgain nats.JetStreamManager.StreamInfo",
		"SITE internal/bus/bus.go:53 Client.ensureDurable bus.refusalReads.ConsumerInfo",
		"SITE internal/bus/raw.go:31 subjectsPage nats.Conn.RequestWithContext",
		"SITE internal/bus/served.go:14 keepStream bus.readStreamServed",
		"SITE internal/bus/served.go:20 gate bus.readStreamServed",
		"SITE internal/cistore/verify.go:17 Store.preparePublication bus.KeyValue.CreateWithin",
		"SITE internal/store/store.go:22 read store.getter.Get",
		"SITE internal/store/store.go:39 readDirect bus.KeyValue.Get",
		"SITE internal/store/store.go:45 stop bus.KeyWatcher.Stop",
		`INNER internal/bus/bus.go:63 KeyValue.Status eventline.APIError "KeyValue.Status"`,
		`INNER internal/bus/bus.go:73 refusalReads.AddConsumer eventline.APIError "refusalReads.AddConsumer"`,
		`UNTRACED internal/bus/raw.go:55 subjectListed eventline.APIError "subjectListed"`,
		"MISSING internal/bus/served.go:20 gate bus.readStreamServed",
		"MISSING internal/cistore/verify.go:17 Store.preparePublication bus.KeyValue.CreateWithin",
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
			code := run(append([]string{"-jsapi", "-exceptions", exceptions, root}, c.patterns...), []programModule{envoyFixture, daemonFixture}, &stdout, &stderr)
			if got, want := stdout.String(), strings.Join(c.want, "\n")+"\n"; got != want {
				t.Errorf("census -jsapi printed\n%s\nwant\n%s\nstderr:\n%s", got, want, stderr.String())
			}
			if code != 1 {
				t.Errorf("census -jsapi exited %d, want 1 for its MISSING and STRAY lines; stderr:\n%s", code, stderr.String())
			}
		})
	}
	t.Run("a program the module does not hold", func(t *testing.T) {
		daemon := daemonFixture
		daemon.programs = append(slices.Clone(daemon.programs), "./cmd/absent")
		root, err := filepath.Abs(filepath.Join("testdata", "jsapi", "daemon"))
		if err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		code := run([]string{"-jsapi", "-exceptions", exceptions, root}, []programModule{envoyFixture, daemon}, &stdout, &stderr)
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
	t.Run("an overlay", func(t *testing.T) {
		root, err := filepath.Abs(filepath.Join("testdata", "jsapi", "daemon"))
		if err != nil {
			t.Fatal(err)
		}
		legiond := filepath.Join(root, "cmd", "legiond", "main.go")
		source, err := os.ReadFile(legiond)
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		replacement, overlay := filepath.Join(dir, "main.go"), filepath.Join(dir, "overlay.json")
		copied := strings.NewReplacer(
			`"github.com/cybermonklabs/legion/packages/envoy/eventline"`, `_ "github.com/cybermonklabs/legion/packages/daemon/internal/unbuilt"`,
			`eventline.APIError("main", "STREAM.INFO", err)`, `_ = err`,
		).Replace(string(source))
		if err := os.WriteFile(replacement, []byte(copied), 0o644); err != nil {
			t.Fatal(err)
		}
		replace, err := json.Marshal(map[string]map[string]string{"Replace": {legiond: replacement}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(overlay, replace, 0o644); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		code := run([]string{"-jsapi", "-exceptions", exceptions, "-overlay", overlay, root}, []programModule{envoyFixture, daemonFixture}, &stdout, &stderr)
		got := strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n")
		var added []string
		for _, line := range got {
			if !slices.Contains(daemon, line) {
				added = append(added, line)
			}
		}
		want := []string{
			"SITE internal/unbuilt/unbuilt.go:7 streamInfo nats.JetStreamManager.StreamInfo",
			"MISSING cmd/legiond/main.go:15 main nats.JetStreamManager.StreamInfo",
			"MISSING internal/unbuilt/unbuilt.go:7 streamInfo nats.JetStreamManager.StreamInfo",
		}
		if !slices.Equal(added, want) || len(got) != len(daemon)+len(want) {
			t.Errorf("census -jsapi -overlay printed\n%s\nwant the daemon's lines and\n%s\nstderr:\n%s", stdout.String(), strings.Join(want, "\n"), stderr.String())
		}
		if code != 1 {
			t.Errorf("census -jsapi -overlay exited %d, want 1 for its MISSING and STRAY lines; stderr:\n%s", code, stderr.String())
		}
	})
}

// TestJSAPIExceptionsExceptThePreparedPublicationsCreate runs -jsapi over envoy's
// internal/cistore in testdata/jsapi with jsapi-exceptions.txt, the exceptions the census reads
// when it is given none. Its Store.preparePublication calls bus.KeyValue.CreateWithin, as Envoy's
// does, and the line of jsapi-exceptions.txt that names that site, a key-value write, excepts it:
// the census prints it EXCEPTED with the line's reason and exits 0. Without that line it prints
// the site MISSING and exits 1.
func TestJSAPIExceptionsExceptThePreparedPublicationsCreate(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("GOPROXY", "off")
	root, err := filepath.Abs(filepath.Join("testdata", "jsapi", "envoy"))
	if err != nil {
		t.Fatal(err)
	}
	const at = "internal/cistore/verify.go:17 Store.preparePublication bus.KeyValue.CreateWithin"
	want := []string{
		"SITE " + at,
		"EXCEPTED " + at + " a KV write, whose answer is its publish's acknowledgement, which the census leaves out with the publishes; the bus helper handles the answers of its own reads inside it",
	}
	var stdout, stderr bytes.Buffer
	code := run([]string{"-jsapi", root, "./internal/cistore"}, []programModule{envoyFixture, daemonFixture}, &stdout, &stderr)
	if got, want := stdout.String(), strings.Join(want, "\n")+"\n"; got != want {
		t.Errorf("census -jsapi printed\n%s\nwant\n%s\nstderr:\n%s", got, want, stderr.String())
	}
	if code != 0 {
		t.Errorf("census -jsapi exited %d, want 0 for a site jsapi-exceptions.txt excepts; stderr:\n%s", code, stderr.String())
	}
}

// TestTheProgramsModePrintsTheLinesThatFailEachModule runs -programs over testdata/jsapi, with a
// module table that names its modules and jsapi-exceptions.txt, which excepts one site of them
// alone, envoy's internal/cistore: it prints each MISSING, STRAY and UNKNOWN line of each module
// after the module's directory, and no other line, and exits 1 for MISSING and STRAY lines and 2
// for an UNKNOWN line.
func TestTheProgramsModePrintsTheLinesThatFailEachModule(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("GOPROXY", "off")
	root, err := filepath.Abs(filepath.Join("testdata", "jsapi"))
	if err != nil {
		t.Fatal(err)
	}
	envoy := []string{
		"envoy: MISSING internal/bus/served.go:20 gate bus.readStreamServed",
		"envoy: MISSING internal/store/store.go:39 readDirect bus.KeyValue.Get",
		`envoy: STRAY internal/bus/bus.go:80 refusalReads.DeleteConsumer eventline.APIError "refusalReads.AddConsumer"`,
		`envoy: STRAY internal/bus/raw.go:62 putRecord eventline.APIError "putRecord"`,
	}
	daemon := []string{
		"daemon: MISSING internal/intake/intake.go:36 streamExists jetstream.JetStream.Stream",
		"daemon: MISSING internal/intake/intake.go:131 stopKeyWatch jetstream.KeyWatcher.Stop",
		"daemon: MISSING internal/intake/intake.go:137 streamThenConsumer nats.JetStreamManager.StreamInfo",
		"daemon: MISSING internal/intake/intake.go:170 createOrUpdate nats.JetStreamManager.AddConsumer",
		"daemon: MISSING internal/intake/intake.go:199 streamOrReturn nats.JetStreamManager.StreamInfo",
		"daemon: MISSING internal/intake/intake.go:217 streamOrBreak nats.JetStreamManager.StreamInfo",
		"daemon: MISSING internal/intake/intake.go:237 contextStreams.StreamInfo nats.JetStreamManager.StreamInfo",
		`daemon: STRAY internal/intake/intake.go:113 lookupLine eventline.APIError "lookupLine"`,
		"daemon: STRAY internal/intake/intake.go:118 namedByItsCaller eventline.APIError nonconstant",
	}
	for _, c := range []struct {
		name    string
		modules []programModule
		want    []string
		unknown string
		code    int
	}{
		{"two modules", []programModule{envoyFixture, daemonFixture}, slices.Concat(envoy, daemon), "", 1},
		{"a module the repository does not hold", []programModule{envoyFixture, {dir: "absent"}}, envoy, "absent: UNKNOWN: ", 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run([]string{"-programs", root}, c.modules, &stdout, &stderr)
			var got, unknown []string
			for line := range strings.Lines(stdout.String()) {
				if line = strings.TrimSuffix(line, "\n"); c.unknown != "" && strings.HasPrefix(line, c.unknown) {
					unknown = append(unknown, line)
				} else {
					got = append(got, line)
				}
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("census -programs printed\n%s\nwant\n%s\nstderr:\n%s", stdout.String(), strings.Join(c.want, "\n"), stderr.String())
			}
			if c.unknown != "" && len(unknown) == 0 {
				t.Errorf("census -programs printed no line that starts %q; stdout:\n%s", c.unknown, stdout.String())
			}
			if code != c.code {
				t.Errorf("census -programs exited %d, want %d; stderr:\n%s", code, c.code, stderr.String())
			}
		})
	}
}
