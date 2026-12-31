package full_test

import (
	"testing"

	"example.com/legion/full"
)

func TestHelperRegisters(t *testing.T) {
	cases(t, "a", "b")
}

func cases(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			if got := full.New(1).Value(); got != 1 {
				t.Fatalf("Value = %d, want 1", got)
			}
		})
	}
}

type suite struct {
	t *testing.T
}

func (s suite) Run(name string, f func(t *testing.T)) bool {
	return s.t.Run(name, f)
}

type runner interface {
	Run(name string, f func(t *testing.T)) bool
}

func TestThroughAnInterface(t *testing.T) {
	var r runner = suite{t: t}
	r.Run("interface", func(t *testing.T) {})
}

func TestTheMethodValue(t *testing.T) {
	run := t.Run
	run("value", func(t *testing.T) {})
}

func TestAcrossLines(t *testing.T) {
	t.
		Run("across", func(t *testing.T) {})
}

func TestFromAnotherPackage(t *testing.T) {
	full.Suite{}.Run("elsewhere", func(t *testing.T) {})
}
