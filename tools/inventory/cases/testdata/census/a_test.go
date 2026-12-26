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

func TestSubSkip(t *testing.T) {
	t.Run("inner", func(t *testing.T) {
		if os.Getenv("INNER") == "" {
			t.Skip("needs INNER")
		}
	})
}

func TestDeepSkip(t *testing.T) {
	t.Run("outer two", func(t *testing.T) {
		t.Run("deep inner", func(t *testing.T) {
			t.Skip("always")
		})
	})
}

func TestComputedSkip(t *testing.T) {
	for _, row := range []struct{ name string }{{"a"}} {
		t.Run(row.name, func(t *testing.T) {
			t.Skip("computed")
		})
	}
}

func TestSharedHelper(t *testing.T) {
	t.Run("one", func(t *testing.T) { skipShared(t) })
	t.Run("two", func(t *testing.T) { skipShared(t) })
}

func skipShared(t *testing.T) {
	if os.Getenv("SHARED") == "" {
		t.Skip("needs SHARED")
	}
}

func TestEnvMixed(t *testing.T) {
	benchtime.Timing(t, os.Getenv("DISPATCH_X")+os.Getenv(benchtime.TimingEnv))
}
