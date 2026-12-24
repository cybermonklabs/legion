package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// TestTheProgramsWriteALineAtEachJetStreamAPISite runs census -jsapi, with jsapi-exceptions.txt,
// over the Envoy and daemon modules of the checkout, and fails on each MISSING, STRAY and UNKNOWN
// line it prints, which it names: each site that handles a JetStream API answer in a package the
// listener, Dispatch, the intake receiver or the daemon builds writes its line, or the exceptions
// say why it does not.
func TestTheProgramsWriteALineAtEachJetStreamAPISite(t *testing.T) {
	for _, module := range []string{"../../..", "../../../../daemon"} {
		root := testcheckout.In(t, module)
		t.Run(filepath.Base(root), func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run([]string{"-jsapi", root}, &stdout, &stderr)
			failed := 0
			for line := range strings.Lines(stdout.String()) {
				if kind, _, _ := strings.Cut(line, " "); kind == "MISSING" || kind == "STRAY" || kind == "UNKNOWN:" {
					t.Error(strings.TrimSpace(line))
					failed++
				}
			}
			if code != 0 && failed == 0 {
				t.Errorf("census -jsapi %s exited %d", root, code)
			}
			t.Log(strings.TrimSpace(stderr.String()))
		})
	}
}
