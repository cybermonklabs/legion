package results_test

import (
	"testing"

	"github.com/sjawhar/legion/tools/internal/testcheckout"
)

func TestMain(m *testing.M) {
	testcheckout.Main(m, "main_test.go")
}
