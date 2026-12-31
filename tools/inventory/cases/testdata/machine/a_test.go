package machine

import (
	"os"
	"testing"

	"example.com/benchtime"
	"github.com/sjawhar/envoy/testmachine"
)

func TestMarked(t *testing.T) {
	account := os.Getenv("ACCOUNT")
	if account == "" {
		testmachine.Skip(t, "a second Unix account", "marked")
	}
}

func TestMarkedSubtest(t *testing.T) {
	t.Run("inner", func(t *testing.T) {
		if os.Getuid() != 0 {
			testmachine.Skip(t, "root", "subtest")
		}
	})
}

func TestMarkedInHelper(t *testing.T) {
	needsRoot(t)
}

func needsRoot(t *testing.T) {
	if os.Getuid() != 0 {
		testmachine.Skip(t, "root", "helper")
	}
}

func TestOfAnotherPackage(t *testing.T) {
	benchtime.Skip(t, "no marker")
}

func TestHandsOnNoTest(t *testing.T) {
	testmachine.Skip(nil, "root", "no test")
}
