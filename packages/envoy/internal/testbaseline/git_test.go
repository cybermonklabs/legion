package testbaseline

import "testing"

func TestGitAnswersWhatGitPrintedTrimmed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	Git(t, dir, "init", "--quiet")
	if got := Git(t, dir, "rev-parse", "--is-inside-work-tree"); got != "true" {
		t.Errorf("git rev-parse --is-inside-work-tree = %q, want %q", got, "true")
	}
}
