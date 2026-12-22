package workflowstore

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A plan's step word can join two or more steps of one task that run together with `+`, as the
// Legion daemon's plan grammar writes them (`tester+reviewer`): the write takes it, each step of it
// checked as a step word alone is, a role a step record takes and an optional key, and the node
// holds the word as it was written, which JoinedSteps reads as its steps. A plan that names each
// step by its own word, as a daemon of every release writes it, is taken too. A `+` that joins no
// two steps, or a step of the word outside the form, is refused ErrPlanInput, naming the word, and
// writes nothing. The fault it catches is the check of the release before, which cut the word at
// `:` alone and refused `tester+reviewer` as a role outside the form (its control: the check with
// the word whole, under which the first write fails).
func TestAPlanStepWordTakesStepsJoinedByPlus(t *testing.T) {
	pool := storetest.Open(t).Pool
	joined := []string{"planner", "implementer", "tester+reviewer", "acceptance:owner"}
	id := uuid.NewString()
	write := defaultPlan(id, "LEG-1", 1)
	write.Tasks[0].Steps = slices.Clone(joined)
	putPlan(t, pool, write, minute(0))
	if held := heldPlan(t, pool, id); len(held.Tasks) != 1 || !slices.Equal(held.Tasks[0].Steps, joined) {
		t.Fatalf("the node of plan %s holds %+v, want the task default with the steps %q as written", id, held.Tasks, joined)
	}
	apart := uuid.NewString()
	putPlan(t, pool, defaultPlan(apart, "LEG-2", 1), minute(0))
	if held := heldPlan(t, pool, apart); !slices.Equal(held.Tasks[0].Steps, defaultSteps) {
		t.Fatalf("the node of plan %s holds %q, want each step by its own word, %q", apart, held.Tasks[0].Steps, defaultSteps)
	}
	for word, want := range map[string][]string{
		"tester+reviewer":          {"tester", "reviewer"},
		"tester:t+reviewer:r+x":    {"tester:t", "reviewer:r", "x"},
		"acceptance:owner":         {"acceptance:owner"},
		"implementer":              {"implementer"},
		"reviewer+tester":          {"reviewer", "tester"},
		"tester+reviewer+reviewer": {"tester", "reviewer", "reviewer"},
	} {
		if got := JoinedSteps(word); !slices.Equal(got, want) {
			t.Errorf("JoinedSteps(%q) = %q, want %q", word, got, want)
		}
	}
	before := wholeLog(t, pool)

	for _, word := range []string{"tester+", "+reviewer", "tester++reviewer", "tester+Reviewer", "tester+reviewer:", "tester+" + strings.Repeat("r", 33)} {
		t.Run(word, func(t *testing.T) {
			write := defaultPlan(uuid.NewString(), "LEG-3", 1)
			write.Tasks[0].Steps = []string{"implementer", word}
			_, err := tryPutPlan(pool, write, minute(1))
			if !errors.Is(err, ErrPlanInput) || !strings.Contains(err.Error(), strconv.Quote(word)) {
				t.Fatalf("a plan of the step word %q answered %v, want %v naming the word", word, err, ErrPlanInput)
			}
		})
	}
	if log := wholeLog(t, pool); len(log) != len(before) {
		t.Fatalf("the refused writes left %d tuples, want none beyond the %d of the two plans taken", len(log)-len(before), len(before))
	}
}
