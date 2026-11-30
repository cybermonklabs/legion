package textcheck

//ci:reads packages/envoy/**/*.go !packages/envoy/infra/** !packages/envoy/testdata/** TestEveryProgramFileIsWrittenUnderTheForkLock calls testexec.RequireGuarded on ../.., whose Unguarded (testexec/unguarded.go) walks it, passes over node_modules, vendor, testdata and dot directories and infra, a directory holding a go.mod of its own, and through unguardedInPackage parses every .go file it finds, test files included

import (
	"testing"

	"github.com/sjawhar/envoy/testexec"
)

func TestEveryProgramFileIsWrittenUnderTheForkLock(t *testing.T) {
	t.Parallel()
	testexec.RequireGuarded(t, "../..")
}
