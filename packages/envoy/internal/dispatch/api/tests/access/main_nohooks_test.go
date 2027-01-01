//go:build !testhooks

package access_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) {
	os.Exit(storetest.Main(m))
}
