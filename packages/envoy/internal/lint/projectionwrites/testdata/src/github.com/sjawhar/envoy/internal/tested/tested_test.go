package tested

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/helper"
)

func TestPurge(t *testing.T) { helper.PlantedCommentPurge("c") }

// purgeInATest holds the violating shape in a test file, which adds nothing to the program.
func purgeInATest() {
	_ = "delete from comments where id = $1" // allowed: a test file adds nothing to the program
}
