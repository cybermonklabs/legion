package held_test

import (
	"fmt"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
)

// Every helper role is routed here with no build constraint. The separate,
// untagged helper_safety_test.go keeps guarding copies if this file is omitted.
func TestMain(m *testing.M) {
	if role := os.Getenv(heldHelperRole); role != "" {
		if err := runHeldHelper(role); err != nil {
			fmt.Fprintln(os.Stderr, "held helper:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(testnats.Main(m))
}
