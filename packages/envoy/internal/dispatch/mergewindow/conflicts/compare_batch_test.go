package conflicts

import (
	"bytes"
	"os/exec"
	"reflect"
	"strings"
	"testing"
)

// TestDiffTreeRawBatchGivesDiffTreeRawsEntries checks that one diff-tree --stdin over many tree
// pairs gives each pair the entries diffTreeRaw gives it alone, for pairs with additions, deletions,
// edits, a mode change, a subdirectory, the same tree on both sides, the empty tree, and paths
// holding a newline or a colon.
func TestDiffTreeRawBatchGivesDiffTreeRawsEntries(t *testing.T) {
	r := argvClone(t)
	g := &gitRunner{repo: r, dir: r.dir}
	git := func(stdin string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Env = []string{"GIT_DIR=" + r.dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "HOME=" + t.TempDir()}
		cmd.Stdin = strings.NewReader(stdin)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %q: %v\n%s", args, err, stderr.Bytes())
		}
		return strings.TrimSpace(string(out))
	}
	blob := func(text string) string { return git(text, "hash-object", "-w", "--stdin") }
	// tree makes a tree of "<mode> <type> <oid>\t<name>" entries, which may hold a newline.
	tree := func(entries ...string) string {
		var b strings.Builder
		for _, e := range entries {
			b.WriteString(e)
			b.WriteByte(0)
		}
		return git(b.String(), "mktree", "-z")
	}
	sub1 := tree("100644 blob " + blob("n\n") + "\tg")
	sub2 := tree("100644 blob " + blob("n2\n") + "\tg")
	empty := tree()
	t1 := tree("100644 blob "+blob("x\n")+"\ta.txt", "100644 blob "+blob("z\n")+"\tc:olon",
		"100755 blob "+blob("e\n")+"\texec", "100644 blob "+blob("y\n")+"\tnew\nline", "040000 tree "+sub1+"\tsub")
	t2 := tree("100644 blob "+blob("x2\n")+"\ta.txt", "100644 blob "+blob("e\n")+"\texec",
		"100644 blob "+blob("w\n")+"\th", "100644 blob "+blob("y\n")+"\tnew\nline")
	t3 := tree("100644 blob "+blob("x\n")+"\ta.txt", "100644 blob "+blob("z\n")+"\tc:olon",
		"100755 blob "+blob("e\n")+"\texec", "100644 blob "+blob("y\n")+"\tnew\nline", "040000 tree "+sub2+"\tsub")
	pairs := [][2]string{{t1, t2}, {t1, t1}, {empty, t1}, {t2, empty}, {t2, t1}, {t1, t3}, {t3, t3}, {t3, t2}}

	got, err := g.diffTreeRawBatch(t.Context(), pairs)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(pairs) {
		t.Fatalf("%d results for %d pairs", len(got), len(pairs))
	}
	nonEmpty := 0
	for k, p := range pairs {
		want, err := g.diffTreeRaw(t.Context(), p[0], p[1])
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got[k], want) {
			t.Errorf("pair %d (%s %s): batch %+v, alone %+v", k, p[0], p[1], got[k], want)
		}
		if len(want) > 0 {
			nonEmpty++
		}
	}
	if nonEmpty != 6 {
		t.Errorf("%d pairs differ, want 6: the fixture does not test what it says", nonEmpty)
	}

	t.Run("misframed output is refused", func(t *testing.T) {
		var stdin bytes.Buffer
		for _, p := range [][2]string{{t1, t2}, {t3, t2}} {
			stdin.WriteString(p[0] + " " + p[1] + "\n")
		}
		out, err := g.run(t.Context(), stdin.Bytes(), "diff-tree", "-r", "--no-renames", "--raw", "--no-abbrev", "-z", "--stdin")
		if err != nil {
			t.Fatal(err)
		}
		right := []string{t1 + " " + t2, t3 + " " + t2}
		if _, err := parseDiffTreeRawStdin(out, right); err != nil {
			t.Fatalf("the right headers: %v", err)
		}
		for name, c := range map[string]struct {
			out     []byte
			headers []string
		}{
			"pairs out of order": {out, []string{t3 + " " + t2, t1 + " " + t2}},
			"a pair missing":     {out, right[:1]},
			"a pair too many":    {out, append(right, t1+" "+t3)},
			"output cut short":   {out[:len(out)-1], right},
		} {
			if _, err := parseDiffTreeRawStdin(c.out, c.headers); err == nil {
				t.Errorf("%s: parsed with no error", name)
			}
		}
	})
}
