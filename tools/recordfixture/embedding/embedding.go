// Package embedding uses the recorder's fixture and embeds a file, so that the fixture's external test
// has its build compile the package again.
package embedding

import (
	_ "embed"

	"github.com/sjawhar/legion/tools/recordfixture"
)

//go:embed embedded.txt
var embedded string

// Embedded returns the package's own embedded text and what the fixture's Reached returns.
func Embedded() (string, int) { return embedded, recordfixture.Reached() }
