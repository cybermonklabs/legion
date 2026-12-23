package testnats

import (
	"os"
	"testing"
)

// URL serves a test only under Main, which shuts the shared server down once the tests end.
func TestMain(m *testing.M) {
	os.Exit(Main(m))
}
