package doctext_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestTheTasksOfARefusedTextAreCounted(t *testing.T) {
	t.Parallel()
	const tasks = "- [x] One\n- [ ] Two\n  - [X] Three\n"
	for _, test := range []struct {
		name, markdown string
		want           pmdoc.TaskProgress
	}{
		{"a table row wider than its header", "| A | B |\n| --- | --- |\n| a | b | c |\n\n" + tasks, pmdoc.TaskProgress{Done: 2, Total: 3}},
		{"a block of no known type", ":::unknown{#b1}\nBody.\n:::\n\n" + tasks, pmdoc.TaskProgress{Done: 2, Total: 3}},
		{"no refusal", tasks, pmdoc.TaskProgress{Done: 2, Total: 3}},
	} {
		tree, _, err := doctext.ReadStored(t.Context(), doctext.Go(), test.markdown, nil)
		if refused := test.name != "no refusal"; (err != nil) != refused || (tree == nil) != refused {
			t.Fatalf("%s reads as a document: %v, want it refused: %t", test.name, err, refused)
		}
		if got, err := doctext.CountTasks(t.Context(), doctext.Go(), test.markdown); err != nil || got != test.want {
			t.Errorf("%s: CountTasks = %+v, %v; want %+v", test.name, got, err, test.want)
		}
	}
	if _, err := doctext.CountTasks(t.Context(), doctext.Go(), strings.Repeat("> ", 200)+tasks); err == nil {
		t.Error("a text that is nested too deep to read was counted without an error")
	}
	if _, err := doctext.CountTasks(t.Context(), doctexttest.Failing(doctext.ErrLimit), tasks); !errors.Is(err, doctext.ErrLimit) {
		t.Errorf("a count without an answer ended in %v, want ErrLimit", err)
	}
}

// Not parallel: testing.AllocsPerRun counts the allocations of the whole process.
func TestADocumentWithoutABoxIsCountedWithoutAParse(t *testing.T) {
	const paragraphs = 1000
	plain := strings.Repeat("- A line with a [link](https://example.com) and an array[0].\n\n", paragraphs)
	allocations := func(markdown string, want pmdoc.TaskProgress) float64 {
		t.Helper()
		return testing.AllocsPerRun(5, func() {
			if got, err := doctext.CountTasks(t.Context(), doctext.Go(), markdown); err != nil || got != want {
				t.Fatalf("CountTasks = %+v, %v; want %+v", got, err, want)
			}
		})
	}
	if parsed := allocations(plain+"- [ ] A task\n", pmdoc.TaskProgress{Total: 1}); parsed < paragraphs {
		t.Fatalf("the control, a document with a task, took %.0f allocations, want one for each of its %d items at least: it was not parsed", parsed, paragraphs)
	}
	if got := allocations(plain, pmdoc.TaskProgress{}); got > 10 {
		t.Errorf("a document without a box took %.0f allocations, want at most 10: it was parsed", got)
	}
}
