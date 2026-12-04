package bus

import "testing"

// want +1 `^paralleltests: TestBreaksCitingAFilesLine names a line in its .// Not parallel:. comment, which the next edit above that line makes false: name the call or the bound, and write an address with its host \(\.go:36\); call t\.Parallel\(\) first`
func TestBreaksCitingAFilesLine(t *testing.T) {
	// Not parallel: it reads the default logger back (slog.SetDefault at logtest.go:36).
	_ = t.TempDir()
}

// want +1 `^paralleltests: TestBreaksCitingAFilesLineByAnchor names a line in its .// Not parallel:. comment, .* \(\.go#L36\);`
func TestBreaksCitingAFilesLineByAnchor(t *testing.T) {
	// Not parallel: it reads the default logger back (slog.SetDefault at logtest.go#L36).
	_ = t.TempDir()
}

// want +1 `^paralleltests: TestBreaksCitingABareLineAfterASpace names a line in its .// Not parallel:. comment, .* \(:85\);`
func TestBreaksCitingABareLineAfterASpace(t *testing.T) {
	// Not parallel: it holds an upper bound on a measured time, the check at :85.
	_ = t.TempDir()
}

// want +1 `^paralleltests: TestBreaksCitingABareLineInParentheses names a line in its .// Not parallel:. comment, .* \(\(:85\);`
func TestBreaksCitingABareLineInParentheses(t *testing.T) {
	// Not parallel: it holds an upper bound on a measured time (:85).
	_ = t.TempDir()
}

// want +1 `^paralleltests: TestBreaksCitingALineInWords names a line in its .// Not parallel:. comment, .* \(line 85\);`
func TestBreaksCitingALineInWords(t *testing.T) {
	// Not parallel: it holds an upper bound on a measured time, the check on line 85.
	_ = t.TempDir()
}

// want +1 `^paralleltests: TestBreaksCitingLinesInWordsAcrossALineBreak names a line in its .// Not parallel:. comment, .* \(lines\n85\);`
func TestBreaksCitingLinesInWordsAcrossALineBreak(t *testing.T) {
	// Not parallel: it holds an upper bound on a measured time, the checks on lines
	// 85-90.
	_ = t.TempDir()
}

// want +1 `^paralleltests: TestBreaksCitingALineOnItsSecondLine names a line in its .// Not parallel:. comment, .* \(\.go:36\);`
func TestBreaksCitingALineOnItsSecondLine(t *testing.T) {
	// Not parallel: it reads the default logger back (logtest.SetDefault,
	// slog.SetDefault at logtest.go:36).
	_ = t.TempDir()
}

// want +1 `^paralleltests: TestBreaksCitingALineAfterATab names a line in its .// Not parallel:. comment, .* \(line\t85\);`
func TestBreaksCitingALineAfterATab(t *testing.T) {
	// Not parallel: it holds an upper bound on a measured time, the check on line	85.
	_ = t.TempDir()
}

// allowed: a reason that writes an address with its host
func TestKeepsAnAddressWithItsHost(t *testing.T) {
	// Not parallel: it holds the stand-in at 127.0.0.1:8080, which a parallel test would bind too.
	_ = t.TempDir()
}

// allowed: a reason that names a time of day
func TestKeepsATimeOfDay(t *testing.T) {
	// Not parallel: it sets the clock every test of the process reads to 10:30 (clock.Set).
	_ = t.TempDir()
}
