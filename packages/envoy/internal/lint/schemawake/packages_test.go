package schemawake

import (
	"testing"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// The schema package whose wakes the rule reads and the server whose startup it reads are
// packages of the module: were one moved, the rule would judge nothing and pass.
func TestEveryPackageItReadsIsAPackageOfTheModule(t *testing.T) {
	t.Parallel()
	linttest.RequirePackages(t, schemaPackage, serverPackage)
}
