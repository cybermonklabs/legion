package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

// TestTheJSAPIModeNamesEachSiteAndEachHelperCall runs -jsapi over testdata/jsapi/daemon, a module
// under the daemon's module path whose nats.go and eventline are the stub modules beside it, so
// go list builds it with no network and no module cache. internal/intake holds the cases, with
// what each one prints in its comment (reach.go those that reach a request only in ways no caller
// waits on); internal/kv implements intake's leaderReader, and internal/unbuilt, which the program
// does not build, prints nothing.
func TestTheJSAPIModeNamesEachSiteAndEachHelperCall(t *testing.T) {
	// The module is no module of the repository's go.work, and needs nothing downloaded.
	t.Setenv("GOWORK", "off")
	t.Setenv("GOPROXY", "off")
	root, err := filepath.Abs(filepath.Join("testdata", "jsapi", "daemon"))
	if err != nil {
		t.Fatal(err)
	}
	exceptions := filepath.Join("testdata", "jsapi", "exceptions.txt")
	want := []string{
		"SITE internal/intake/intake.go:26 Durable.Info nats.JetStreamManager.ConsumerInfo",
		"SITE internal/intake/intake.go:36 streamExists jetstream.JetStream.Stream",
		"SITE internal/intake/intake.go:42 bindDurable nats.JetStream.Subscribe",
		"SITE internal/intake/intake.go:62 lastMessage intake.Requester.Request",
		"SITE internal/intake/intake.go:84 purge nats.Conn.RequestWithContext",
		"SITE internal/intake/intake.go:106 claimFromLeader intake.leaderReader.GetFromLeader",
		"SITE internal/intake/reach.go:32 reconnects.reconnect nats.JetStreamManager.StreamInfo",
		"SITE internal/kv/kv.go:17 Bucket.GetFromLeader nats.JetStreamManager.StreamInfo",
		"EXCEPTED internal/intake/intake.go:42 bindDurable nats.JetStream.Subscribe the bind's own consumer read, whose answer nats.go handles inside Subscribe",
		"MISSING internal/intake/intake.go:36 streamExists jetstream.JetStream.Stream",
		`STRAY internal/intake/intake.go:114 lookupLine eventline.APIError "lookupLine"`,
		"STRAY internal/intake/intake.go:119 namedByItsCaller eventline.APIError nonconstant",
	}
	var intake []string
	for _, line := range want {
		if strings.Contains(line, " internal/intake/") {
			intake = append(intake, line)
		}
	}
	for _, c := range []struct {
		name     string
		patterns []string
		want     []string
	}{
		{"the programs' packages", nil, want},
		// The pattern narrows the lines, not what the census reads: kv.Bucket, outside it, still
		// makes leaderReader's method one whose implementation reaches a request.
		{"a pattern", []string{"./internal/intake"}, intake},
	} {
		t.Run(c.name, func(t *testing.T) {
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
