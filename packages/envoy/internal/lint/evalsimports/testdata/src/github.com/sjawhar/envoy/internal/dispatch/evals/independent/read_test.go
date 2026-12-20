package independent

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics" // allowed: a test file may read what the reading is compared with
)

func TestTheReadingAgrees(t *testing.T) {
	if metrics.Name == "" {
		t.Fatal("no name")
	}
}
