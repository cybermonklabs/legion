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

// The rule of the parsing part of the deleted TestTheInstalledSchemaIsOneAtomicValue
// (requireTheRegistrationIsAWake): the server's main.go registering a Handle of the schema's
// channel, by schemanodes.Channel or by a literal of its value, under Handle or a name ending in
// it, is reported; schemanodes' one Wake, the server's RegisterWake(listenerHub), a Wake of the
// channel in main.go, a Handle of another channel or a route, one installer that closes the
// sockets once, a test file's Handle, and another file of the server are not.
func TestAHandleOfTheSchemaChannelIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), schemawake.Analyzer, packages...)
}

// Each other branch of the deleted rule: schemanodes making a Handle and two Wakes, a main.go
// that registers the wake on another hub and builds no installer, a RegisterWake that makes no
// Wake, a package with no RegisterWake and no Wake, a server with no main.go, an installer whose
// OnSwitch closes no socket (the plant of requireTheServerClosesItsSocketsOnASwitch) or closes
// them twice, and two installers, are each reported.
func TestEachOtherBranchIsReported(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{"handles", "stale", "plant", "twice", "two"} {
		analysistest.Run(t, filepath.Join(analysistest.TestData(), tree), schemawake.Analyzer, packages...)
	}
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "gone"), schemawake.Analyzer, packages[0])
}
