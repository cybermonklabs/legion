package workflowstore

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The pull request of a run: the repository, owner/name, and the number of the pull request the
// run worked on, which the daemon writes onto the run's record with the run's own writes, so a
// reader can tell which of an issue's pull requests a run accepted.

// pullRequestOf is identity with the pull request repo#number.
func pullRequestOf(identity StepWrite, repo string, number int) StepWrite {
	identity.PullRequest = &StepPullRequest{Repo: repo, Number: number}
	return identity
}

// A run's record takes its pull request once: the start names acme/widgets#12, the end, which
// names none, keeps it, and a later write naming #13 or another repository changes nothing and
// appends nothing. A second run of the same step names #13 and keeps its own, and a third, written
// without one, holds none: the read lists each run with its own.
func TestAStepRecordTakesItsPullRequestOnce(t *testing.T) {
	pool := storetest.Open(t).Pool
	first, second, none := uuid.NewString(), uuid.NewString(), uuid.NewString()

	started := put(t, pool, pullRequestOf(startOf(implementer(first), minute(0)), "acme/widgets", 12), minute(0))
	if started.PullRequest == nil || *started.PullRequest != (StepPullRequest{Repo: "acme/widgets", Number: 12}) || started.StartedAt == nil {
		t.Fatalf("the start answers pull request %+v started %v, want acme/widgets#12 beside the run's start", started.PullRequest, started.StartedAt)
	}
	ended := put(t, pool, endOf(implementer(first), ResultPassed, minute(20)), minute(20))
	if ended.PullRequest == nil || *ended.PullRequest != (StepPullRequest{Repo: "acme/widgets", Number: 12}) {
		t.Fatalf("the end, which names none, answers pull request %+v, want acme/widgets#12 kept", ended.PullRequest)
	}
	for _, field := range []string{AttributeRepo, AttributePullRequest} {
		if tuples := valueTuples(t, pool, first, field); tuples != 1 {
			t.Fatalf("the log holds %d %s tuples of the run, want one", tuples, field)
		}
	}

	before := wholeLog(t, pool)
	for _, other := range []StepWrite{
		pullRequestOf(implementer(first), "acme/widgets", 13),
		pullRequestOf(implementer(first), "other/widgets", 12),
	} {
		again := put(t, pool, other, minute(30))
		if again.PullRequest == nil || *again.PullRequest != (StepPullRequest{Repo: "acme/widgets", Number: 12}) {
			t.Fatalf("a write of %+v answers %+v, want the first, acme/widgets#12", *other.PullRequest, again.PullRequest)
		}
	}
	if after := wholeLog(t, pool); !reflect.DeepEqual(after, before) {
		t.Fatalf("a second pull request appended %d tuples, want none", len(after)-len(before))
	}

	put(t, pool, pullRequestOf(startOf(implementer(second), minute(40)), "acme/widgets", 13), minute(40))
	put(t, pool, startOf(implementer(none), minute(50)), minute(50))
	want := map[string]*StepPullRequest{
		first:  {Repo: "acme/widgets", Number: 12},
		second: {Repo: "acme/widgets", Number: 13},
		none:   nil,
	}
	steps := issueSteps(t, pool, "LEG-1")
	if len(steps) != len(want) {
		t.Fatalf("the read lists %d runs, want %d", len(steps), len(want))
	}
	for _, step := range steps {
		if !reflect.DeepEqual(step.PullRequest, want[step.ID]) {
			t.Errorf("the read lists run %s (attempt %d) with pull request %+v, want %+v", step.ID, step.Attempt, step.PullRequest, want[step.ID])
		}
	}
	if tuples := valueTuples(t, pool, none, AttributeRepo) + valueTuples(t, pool, none, AttributePullRequest); tuples != 0 {
		t.Fatalf("the run written without a pull request holds %d of its tuples, want none", tuples)
	}
}

// A pull request is stated whole, a repository of the owner/name form GitHub allows with a number
// of 1 or more: a repository without its number, a number without its repository, a number below
// 1, and a repository that is no owner/name each are refused, naming the field, and write nothing.
// The same write with both in their forms lands, which is the control.
func TestAPullRequestWriteRefusesAValueOutsideItsForm(t *testing.T) {
	pool := storetest.Open(t).Pool
	put(t, pool, startOf(implementer(uuid.NewString()), minute(0)), minute(0))
	before := wholeLog(t, pool)
	for name, write := range map[string]StepWrite{
		"repo without its pull_request": pullRequestOf(implementer(uuid.NewString()), "acme/widgets", 0),
		"pull_request without its repo": pullRequestOf(implementer(uuid.NewString()), "", 12),
		"pull_request below 1":          pullRequestOf(implementer(uuid.NewString()), "acme/widgets", -3),
		"repo that names no owner":      pullRequestOf(implementer(uuid.NewString()), "widgets", 12),
		"repo of three parts":           pullRequestOf(implementer(uuid.NewString()), "acme/widgets/extra", 12),
		"repo holding a space":          pullRequestOf(implementer(uuid.NewString()), "acme/wid gets", 12),
		"repo whose name is a dot-dot":  pullRequestOf(implementer(uuid.NewString()), "acme/..", 12),
		"repo with an empty name":       pullRequestOf(implementer(uuid.NewString()), "acme/", 12),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := tryPut(pool, write, minute(1))
			if !errors.Is(err, ErrStepInput) {
				t.Fatalf("the write answered %v, want %v", err, ErrStepInput)
			}
			if field := strings.Fields(name)[0]; !strings.Contains(err.Error(), field) {
				t.Errorf("the refusal %q does not name %s", err, field)
			}
		})
	}
	if after := wholeLog(t, pool); !reflect.DeepEqual(after, before) {
		t.Fatalf("the refused writes moved the log from %d tuples to %d", len(before), len(after))
	}

	landed := put(t, pool, pullRequestOf(implementer(uuid.NewString()), "Acme-Org/widgets.js", 1), minute(2))
	if landed.PullRequest == nil || *landed.PullRequest != (StepPullRequest{Repo: "Acme-Org/widgets.js", Number: 1}) {
		t.Fatalf("the write in its forms answers pull request %+v, want Acme-Org/widgets.js#1 as written", landed.PullRequest)
	}
}

func TestStepPullRequestListRefusesOverflowWithoutChangingTheRun(t *testing.T) {
	pool := storetest.Open(t).Pool
	id := uuid.NewString()
	write := startOf(implementer(id), minute(0))
	for number := 1; number <= 20; number++ {
		write.PullRequests = append(write.PullRequests, model.StepPullRequest{Repo: "Acme/Docs", Number: number})
	}
	started := put(t, pool, write, minute(0))
	if !reflect.DeepEqual(started.PullRequests, write.PullRequests) {
		t.Fatalf("the start held %v, want all %v", started.PullRequests, write.PullRequests)
	}
	before := wholeLog(t, pool)

	repeat := implementer(id)
	repeat.PullRequests = []model.StepPullRequest{{Repo: "acme/docs", Number: 1}}
	put(t, pool, repeat, minute(1))

	overflows := endOf(implementer(id), ResultPassed, minute(2))
	overflows.PullRequests = []model.StepPullRequest{{Repo: "acme/docs", Number: 21}}
	oversized := implementer(id)
	oversized.PullRequests = append(append([]model.StepPullRequest(nil), write.PullRequests...), repeat.PullRequests...)
	for _, input := range []StepWrite{overflows, oversized} {
		if _, err := tryPut(pool, input, minute(2)); !errors.Is(err, ErrStepInput) || !strings.Contains(err.Error(), "pull_requests") {
			t.Fatalf("overflow answered %v, want step input naming pull_requests", err)
		}
	}
	if after := wholeLog(t, pool); !reflect.DeepEqual(after, before) {
		t.Fatalf("repeated and refused writes added %d tuples, want none", len(after)-len(before))
	}
	steps := issueSteps(t, pool, "LEG-1")
	if len(steps) != 1 || steps[0].EndedAt != nil {
		t.Fatalf("overflow changed the records: %+v, want one running step", steps)
	}
	if got := steps[0].Record().PullRequests; !reflect.DeepEqual(got, write.PullRequests) {
		t.Fatalf("overflow changed the list: %v", got)
	}
}

func TestAStepRecordKeepsEveryOtherPullRequestItsRunNamed(t *testing.T) {
	pool := storetest.Open(t).Pool
	pulls := make([]model.StepPullRequest, 21)
	for i := range pulls {
		pulls[i] = model.StepPullRequest{Repo: "Acme/Docs", Number: i + 1}
	}
	for _, first := range []int{21, 20} {
		t.Run(fmt.Sprintf("%d on the first write", first), func(t *testing.T) {
			id := uuid.NewString()
			start := startOf(implementer(id), minute(0))
			start.PullRequests = pulls[:first]
			put(t, pool, start, minute(0))
			end := endOf(implementer(id), ResultPassed, minute(1))
			// A later spelling of the same repository must not replace the original pair.
			end.PullRequests = append([]model.StepPullRequest{{Repo: "acme/docs", Number: 1}}, pulls[first:]...)
			finished := put(t, pool, end, minute(1))
			if finished.EndedAt == nil || !reflect.DeepEqual(finished.PullRequests, pulls) {
				t.Fatalf("the end kept %v, want an ended step with all %v", finished.PullRequests, pulls)
			}
			for _, step := range issueSteps(t, pool, "LEG-1") {
				if step.ID == id {
					if got := step.Record().PullRequests; !reflect.DeepEqual(got, pulls) {
						t.Fatalf("the steps read kept %v, want all %v", got, pulls)
					}
					return
				}
			}
			t.Fatalf("the steps read returned no record for %s", id)
		})
	}
}
