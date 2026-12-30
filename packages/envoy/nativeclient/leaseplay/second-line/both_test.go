package nativeclient

import (
	"fmt"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	code := m.Run()
	fmt.Fprint(os.Stderr, bothTells())
	os.Exit(code)
}
