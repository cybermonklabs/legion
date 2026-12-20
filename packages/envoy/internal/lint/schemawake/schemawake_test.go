package schemawake_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/schemawake"
)

// packages are the two packages the rule reads.
var packages = []string{
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes",
	"github.com/sjawhar/envoy/cmd/dispatch",
}

// A Handle of the schema's channel in a non-test file of the server, main.go or another, by
// schemanodes.Channel or by a literal of its value, under Handle or a name ending in it, is
// reported; schemanodes' one Wake, the server's RegisterWake(listenerHub) in startup_wakes.go, a
// Wake of the channel, a Handle of another channel or a route, one installer that closes the
// sockets once in a file other than main.go, and a test file's Handle, Wake and installer, of
// schemanodes or of the server, are not.
func TestAHandleOfTheSchemaChannelIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), schemawake.Analyzer, packages...)
}

// Each other branch of the rule: schemanodes making a Handle on a hub and on another receiver and
// two Wakes, a startup_wakes.go that registers the wake on another hub while main.go registers it
// on listenerHub, a server that builds no installer, a RegisterWake that makes no Wake, a package
// with no RegisterWake and no Wake, a server with no startup_wakes.go, an installer whose OnSwitch
// closes no socket (the plant) or closes them twice, and two installers in two files, are each
// reported.
func TestEachOtherBranchIsReported(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{"handles", "stale", "plant", "twice", "two"} {
		analysistest.Run(t, filepath.Join(analysistest.TestData(), tree), schemawake.Analyzer, packages...)
	}
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "gone"), schemawake.Analyzer, packages[0])
}
