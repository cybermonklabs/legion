package racedtest_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/racedtest"
)

func TestReadyFromOutside(t *testing.T) {
	if !racedtest.Ready() {
		t.Fatal("not ready")
	}
}
