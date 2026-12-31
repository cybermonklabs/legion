package run

import "testing"

func want(t *testing.T, got, want int) {
	t.Helper()
	if got != want {
		t.Fatalf("got %d, want %d", got, want)
	}
}

func TestLiteral(t *testing.T) { want(t, Handler(), 5) }

func TestLiteralInALiteral(t *testing.T) { want(t, Handlers["nested"](), 6) }

func TestLiteralOfTheSecondOfTwo(t *testing.T) { want(t, first()+second()-first(), 2) }

func TestLiteralOfTheSecondOfTwoAlone(t *testing.T) { want(t, second(), 2) }

func TestLiteralOfOneCallForTwo(t *testing.T) { want(t, alsoPaired(), 7) }

func TestLiteralOfABlankVariable(t *testing.T) { want(t, registered[0](), 8) }

func TestInstalls(t *testing.T) { Install() }

func TestRunsWhatAnotherTestInstalled(t *testing.T) { want(t, Installed(), 9) }
