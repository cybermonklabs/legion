package store

import (
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// TaskRunStartsSelectionForTest, TaskRunStartsTextReadForTest and TaskRunStartsValueWriteForTest
// are the text of the fill's owed selection, which a fill sends with more clauses after it, of its
// text read and of its value write, for a test of package store_test that finds them among the
// statements a fill sent.
var (
	TaskRunStartsSelectionForTest  = taskRunStartsSelectionStatement
	TaskRunStartsTextReadForTest   = taskRunStartsTextsStatement
	TaskRunStartsValueWriteForTest = taskRunStartsValueWrite
)

func TestAnUnreadableVersionsParseErrorIsRecordedByItsClassAndNeverByItsMessage(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		err  error
		want string
	}{
		{"a text outside the schema", fmt.Errorf("%w: typed block directives use :::name{...}", pmdoc.ErrSchema), "outside Proof schema"},
		{"an element this build does not know", fmt.Errorf("%w: plan_step", pmdoc.ErrUnknownElement), "element this build does not know"},
		{"an error with no class", errors.New("expected key=\"value\" MARKER-5521"), "unclassified"},
		{"a reader that panicked", fmt.Errorf("%w: reading markdown: MARKER-5521", pmdoc.ErrPanic), "unclassified"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := taskRunStartsParseClass(row.err); got != row.want {
				t.Errorf("the class recorded for %q = %q, want %q", row.err, got, row.want)
			}
		})
	}
}
