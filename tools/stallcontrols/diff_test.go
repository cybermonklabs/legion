package main

import "testing"

func TestAMutationPatchShowsEachChangeInThreeLinesOfContext(t *testing.T) {
	t.Parallel()
	before := "a\nb\nc\nd\ne\nf\ng\nh\ni\nj\nk\nl\nm\nn\no\np\n"
	after := "a\nb\nc\nd\nE\nf\ng\nh\ni\nj\nk\nl\nM\nn\no\np\n"
	// Seven equal lines part the changes, more than twice the context, so each has its own hunk.
	want := "--- a/x.go\n+++ b/x.go\n" +
		"@@ -2,7 +2,7 @@\n b\n c\n d\n-e\n+E\n f\n g\n h\n" +
		"@@ -10,7 +10,7 @@\n j\n k\n l\n-m\n+M\n n\n o\n p\n"
	if got := unifiedDiff(before, after, "x.go"); got != want {
		t.Fatalf("patch\n%s\nwant\n%s", got, want)
	}
	if got := unifiedDiff(before, before, "x.go"); got != "" {
		t.Fatalf("an unchanged file's patch is %q, want none", got)
	}
}
