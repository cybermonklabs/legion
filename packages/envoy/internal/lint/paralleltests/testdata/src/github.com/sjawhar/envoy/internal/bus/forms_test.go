package bus

import (
	"os"
	"testing"
)

var other *testing.T

// allowed: t.Parallel() as the first statement
func TestKeepsParallel(t *testing.T) {
	t.Parallel()
}

// allowed: a call of t.Parallel() in parentheses as the first statement
func TestKeepsParenthesizedParallel(t *testing.T) {
	(t.Parallel())
}

// allowed: t.Parallel() called on t in parentheses as the first statement
func TestKeepsParallelOnAParenthesizedT(t *testing.T) {
	(t).Parallel()
}

// allowed: a reason that names the call that keeps the test from running beside the others
func TestKeepsSayingWhyNot(t *testing.T) {
	// Not parallel: it sets an environment variable of the whole process (t.Setenv).
	t.Setenv("PARALLELTESTS_FIXTURE", "1")
}

// allowed: a subtest's own t.Parallel() under a serial test
func TestKeepsSayingWhyNotWithAParallelSubtest(t *testing.T) {
	// Not parallel: it swaps the default logger, which every test of the process reads (slog.SetDefault).
	t.Run("sub", func(t *testing.T) { t.Parallel() })
}

// allowed: Testimony is no test go test runs, since a lower-case letter follows Test
func Testimony(t *testing.T) {
	_ = t.TempDir()
}

// allowed: TestMain is no test go test runs
func TestMain(m *testing.M) {
	os.Exit(m.Run())
}

// want +1 `^paralleltests: TestBreaksForgettingBoth neither calls t\.Parallel\(\) as its first statement nor gives a reason in a .// Not parallel:. comment on its first line; call t\.Parallel\(\) first, or write on the test's first line .// Not parallel:. and the call or bound that keeps it from running beside the others, never a line \(docs/testing\.md\)$`
func TestBreaksForgettingBoth(t *testing.T) {
	_ = t.TempDir()
}

// want +1 `^paralleltests: TestBreaksCallingParallelLate neither calls t\.Parallel\(\) as its first statement`
func TestBreaksCallingParallelLate(t *testing.T) {
	dir := t.TempDir()
	t.Parallel()
	_ = dir
}

// want +1 `^paralleltests: TestBreaksCallingAnotherTestsParallel neither calls t\.Parallel\(\) as its first statement`
func TestBreaksCallingAnotherTestsParallel(t *testing.T) {
	other.Parallel()
}

// want +1 `^paralleltests: TestBreaksCallingParallelInASubtestOnly neither calls t\.Parallel\(\) as its first statement`
func TestBreaksCallingParallelInASubtestOnly(t *testing.T) {
	t.Run("sub", func(t *testing.T) { t.Parallel() })
}

// want +1 `^paralleltests: TestBreaksGivingNoReason neither calls t\.Parallel\(\) as its first statement`
func TestBreaksGivingNoReason(t *testing.T) {
	// Not parallel:
	_ = t.TempDir()
}

// want +1 `^paralleltests: TestBreaksGivingItsReasonAfterAnEmptyCommentLine neither calls t\.Parallel\(\) as its first statement`
func TestBreaksGivingItsReasonAfterAnEmptyCommentLine(t *testing.T) {
	//
	// Not parallel: it sets an environment variable of the whole process (t.Setenv).
	t.Setenv("PARALLELTESTS_FIXTURE", "1")
}

// Not parallel: above the test, which is no line of its body.
// want +1 `^paralleltests: TestBreaksSayingWhyNotAboveItself neither calls t\.Parallel\(\) as its first statement`
func TestBreaksSayingWhyNotAboveItself(t *testing.T) {
	_ = t.TempDir()
}

// want +1 `^paralleltests: TestBreaksCallingParallelBehindAnIf calls t\.Parallel\(\) under a .// Not parallel:. comment; call t\.Parallel\(\) first`
func TestBreaksCallingParallelBehindAnIf(t *testing.T) {
	// Not parallel: its run alone counts allocations with testing.AllocsPerRun.
	if os.Getenv("PARALLELTESTS_RUN_ALONE") == "" {
		t.Parallel()
		return
	}
	_ = t.TempDir()
}

// want +1 `^paralleltests: TestBreaksTakingParallelAsAMethodValue calls t\.Parallel\(\) under a .// Not parallel:. comment`
func TestBreaksTakingParallelAsAMethodValue(t *testing.T) {
	// Not parallel: it says so, and calls t.Parallel through a method value.
	p := t.Parallel
	p()
}

// want +1 `^paralleltests: TestBreaksCallingParallelInAClosure calls t\.Parallel\(\) under a .// Not parallel:. comment`
func TestBreaksCallingParallelInAClosure(t *testing.T) {
	// Not parallel: it says so, and a closure over t calls t.Parallel.
	func() { t.Parallel() }()
}

// want +1 `^paralleltests: TestBreaksSayingWhyNotAndCallingParallelFirst calls t\.Parallel\(\) under a .// Not parallel:. comment`
func TestBreaksSayingWhyNotAndCallingParallelFirst(t *testing.T) {
	// Not parallel: it says so, and calls t.Parallel all the same.
	t.Parallel()
}

// want +1 `^paralleltests: TestBreaksSayingWhyNotAndCallingParallelSecond calls t\.Parallel\(\) under a .// Not parallel:. comment`
func TestBreaksSayingWhyNotAndCallingParallelSecond(t *testing.T) {
	// Not parallel: it says so, and calls t.Parallel after another statement.
	_ = t.TempDir()
	t.Parallel()
}

// want +1 `^paralleltests: TestBreaksDeferringParallel neither calls t\.Parallel\(\) as its first statement`
func TestBreaksDeferringParallel(t *testing.T) {
	defer t.Parallel()
}

// want +1 `^paralleltests: TestBreaksGivingItsReasonOnTheNextLine neither calls t\.Parallel\(\) as its first statement`
func TestBreaksGivingItsReasonOnTheNextLine(t *testing.T) {
	// Not parallel:
	// it sets an environment variable of the whole process (t.Setenv).
	_ = t.TempDir()
}

// want +1 `^paralleltests: TestBreaksSayingWhyNotAfterAStatement neither calls t\.Parallel\(\) as its first statement`
func TestBreaksSayingWhyNotAfterAStatement(t *testing.T) {
	_ = t.TempDir()
	// Not parallel: it sets an environment variable of the whole process (t.Setenv).
}

// want +1 `^paralleltests: TestBreaksSayingWhyNotAfterAnotherComment neither calls t\.Parallel\(\) as its first statement`
func TestBreaksSayingWhyNotAfterAnotherComment(t *testing.T) {
	// A comment about the test.

	// Not parallel: it sets an environment variable of the whole process (t.Setenv).
	_ = t.TempDir()
}

func TestBreaksWithAnUnnamedParameter(*testing.T) {} // want `^paralleltests: TestBreaksWithAnUnnamedParameter neither calls`

func TestBreaksEmpty(t *testing.T) {} // want `^paralleltests: TestBreaksEmpty neither calls`
