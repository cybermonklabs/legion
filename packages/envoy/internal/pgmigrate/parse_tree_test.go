package pgmigrate

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// PostgreSQL refuses migration SQL that is not valid UTF-8, including bytes in comments.
func TestTheTypedReaderRefusesATextThatIsNotUTF8(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, sql string }{
		{"in a string literal", "select 'a\xffb'"},
		{"in a quoted name", "select 1 as \"a\xffb\""},
		{"in a dollar-quoted body", "select $$a\xffb$$"},
		{"in a comment (control)", "select 1 -- c\xff"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree, err := parseTree(tc.sql)
			if tree != nil || !errors.Is(err, errNotUTF8) || err.Error() != "the text is not valid UTF-8" {
				t.Errorf("parseTree(%q) = %v, %v; want nil, errNotUTF8", tc.sql, tree, err)
			}
			marked := "-- pgmigrate:non-transactional\n" + tc.sql
			_, err = concurrentIndex(marked)
			const want = "parse non-transactional migration: the text is not valid UTF-8"
			if err == nil || err.Error() != want {
				t.Errorf("concurrentIndex(%q) err = %v, want %q", marked, err, want)
			}
		})
	}
}

// A parser trap poisons its pool, so later texts must be refused too. The child keeps that
// poisoned pool out of this test binary.
func TestTheTypedReaderRefusesEveryTextAfterATrap(t *testing.T) {
	t.Parallel()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "trapchild", Target: "./testdata/trapchild"})
	child := exec.CommandContext(testwait.Context(t), binary)
	var stderr bytes.Buffer
	child.Stderr = &stderr
	stdout, err := child.Output()
	if err != nil {
		t.Fatalf("run testdata/trapchild: %v\nstdout:\n%s\nstderr:\n%s", err, stdout, &stderr)
	}
	want := "ok 1\n" +
		"migration 1_deep.up.sql: cannot parse non-transactional migration\n" +
		fmt.Sprintf("migration 1_index.up.sql: parse non-transactional migration: the parser trapped earlier in this process, on a text whose first line of SQL is %q\n", strings.Repeat("SELECT (", 10))
	if string(stdout) != want {
		t.Errorf("testdata/trapchild printed:\n%s\nwant:\n%s\nstderr:\n%s", stdout, want, &stderr)
	}
}

func TestFirstLineIsCutAtEightyBytesOnARuneBoundary(t *testing.T) {
	t.Parallel()
	a79, a80 := strings.Repeat("a", 79), strings.Repeat("a", 80)
	for _, row := range []struct{ name, sql, want string }{
		{"a short first line before a second", "select 1\nselect 2", "select 1"},
		{"a first line of exactly 80 bytes", a80 + "\nselect 2", a80},
		{"a first line of 81 bytes", a80 + "b", a80},
		{"a 3-byte rune starting at byte 79", a79 + "名b\nselect 2", a79},
		{"a blank first line is skipped", "\nselect 1", "select 1"},
		{"a marker line is skipped", "-- pgmigrate:non-transactional\nselect 1", "select 1"},
		{"blank lines and indented comments are skipped", "\n  -- c\n\n-- d\nselect 2\nselect 3", "select 2"},
		{"comments and blanks alone keep the first line", "-- a\n-- b", "-- a"},
		{"a long line after a comment is cut on a rune boundary", "-- c\n" + a79 + "名b\nselect 2", a79},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := firstLine(row.sql); got != row.want {
				t.Errorf("firstLine(%q) = %q (%d bytes), want %q (%d bytes)", row.sql, got, len(got), row.want, len(row.want))
			}
		})
	}
}
