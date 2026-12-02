package refuse_test

import (
	"bytes"
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/refuse"
)

// Print writes a refusal, a failure after writing began and any other error each in its own
// format, every one ending with a Next: line, and returns the exit code each stands for.
func TestPrint(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		code int
		want string
	}{
		{
			name: "refusal",
			err:  fmt.Errorf("carry: %w", &refuse.Refusal{Kind: "occupied-destination", Subject: "b/x.go", Reason: "the branch holds this path", Next: "git mv b/x.go b/y.go"}),
			code: 1,
			want: "legion-carry: REFUSED [occupied-destination]: b/x.go: the branch holds this path\nNext: git mv b/x.go b/y.go\n",
		},
		{
			name: "refusal quotes a path with a line break",
			err:  &refuse.Refusal{Kind: "occupied-destination", Subject: "b/two\nlines.go", Reason: "the branch holds this path", Next: "move the file"},
			code: 1,
			want: "legion-carry: REFUSED [occupied-destination]: \"b/two\\nlines.go\": the branch holds this path\nNext: move the file\n",
		},
		{
			name: "failure after writing began",
			err:  &refuse.Failure{What: "write the merge", Err: errors.New("disk full"), Next: "git -C /r merge --abort"},
			code: 3,
			want: "legion-carry: FAILED: write the merge: disk full\nNext: git -C /r merge --abort\n",
		},
		{
			name: "failure before any write",
			err:  errors.New("git ls-tree: bad object"),
			code: 1,
			want: "legion-carry: FAILED: git ls-tree: bad object\nNext: nothing was written; fix the cause above and run the same command again\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			if code := refuse.Print(&out, tc.err); code != tc.code {
				t.Fatalf("Print returned %d, want %d", code, tc.code)
			}
			if out.String() != tc.want {
				t.Fatalf("Print wrote\n%q\nwant\n%q", out.String(), tc.want)
			}
		})
	}
	var out bytes.Buffer
	if code := refuse.Print(&out, nil); code != 0 || out.Len() != 0 {
		t.Fatalf("Print(nil) = %d with %q, want 0 and nothing", code, out.String())
	}
}
