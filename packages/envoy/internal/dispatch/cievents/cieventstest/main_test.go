package cieventstest_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMain removes the databases the package's tests clone their pools from (storetest.Main).
func TestMain(m *testing.M) {
	os.Exit(storetest.Main(m))
}
