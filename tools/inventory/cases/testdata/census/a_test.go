package census

import (
	"os"
	"testing"

	"example.com/benchtime"
)

const subName = "fromconst"

func TestNested(t *testing.T) {
	t.Run("outer", func(t *testing.T) {
		t.Run("inner space", func(t *testing.T) {})
	})
}

func TestConst(t *testing.T) {
	t.Run(subName, func(t *testing.T) {})
}

func TestComputed(t *testing.T) {
	rows := []struct{ name string }{{"a"}}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {})
	}
}

func TestSiblings(t *testing.T) {
	t.Run("dup", func(t *testing.T) {})
	t.Run("dup", func(t *testing.T) {})
}

func TestSkip(t *testing.T) {
	if os.Getenv("COUNTED") == "" {
		t.Skip("needs COUNTED")
	}
}

func TestEnvHelper(t *testing.T) {
	benchtime.Timing(t, os.Getenv(benchtime.TimingEnv))
}

func TestPlain(t *testing.T) {
	if 1 == 2 {
		t.Fatal("no")
	}
}

func TestViaHelper(t *testing.T) {
	runSub(t)
}

func runSub(t *testing.T) {
	t.Run("helped", func(t *testing.T) {})
}
