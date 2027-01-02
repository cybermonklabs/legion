package mergebot

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"
)

type scriptedEndedJobs struct {
	BuildJournal
	listed []BuildEvent
}

func (j *scriptedEndedJobs) BuildJobsToDelete(context.Context, string) ([]BuildEvent, error) {
	return slices.Clone(j.listed), nil
}

func (j *scriptedEndedJobs) MarkBuildJobsCleaned(context.Context, string) error { return nil }

type checkedTokens struct {
	BuildManager
	journal *scriptedEndedJobs
	stays   string
	checked []string
}

func (m *checkedTokens) ListJobs(_ context.Context, _, token string) ([]BuildJob, error) {
	m.checked = append(m.checked, token)
	if token != m.stays {
		m.journal.listed = slices.DeleteFunc(m.journal.listed, func(e BuildEvent) bool { return e.Token == token })
	}
	return nil, nil
}

// TestEndedJobCleanupChecksTheJobsInTheJournalsOrderAfterTheLastOneChecked: each staging step checks
// the listed Jobs of ended build runs in the journal's order, beginning with the first after the last
// one that the step before checked, in rounds: a round ends at the newest Job listed when it began,
// and the next round begins with the oldest. So a Job listed while the steps ran waits for the older
// ones alone, and a Job that stays listed after each check, as one whose delete keeps failing, is
// checked again in the next round, also where a new Job is listed before each step. One Job is
// checked at each step; each Job is an intent whose create got no answer, within the end grace, and a
// check that lists the manager's Jobs of its run token leaves it listed only where the row says so.
func TestEndedJobCleanupChecksTheJobsInTheJournalsOrderAfterTheLastOneChecked(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		stays  string
		listed int
		want   []string
	}{
		{name: "two_Jobs_listed_before_each_later_step", listed: 2, want: []string{"t1", "t2", "t3", "t4", "t5", "t6"}},
		{name: "the_oldest_Job_stays_listed_after_each_check", stays: "t1", want: []string{"t1", "t2", "t3", "t1", "t1", "t1"}},
		{name: "a_Job_listed_before_each_later_step_while_the_oldest_stays", stays: "t1", listed: 1, want: []string{"t1", "t2", "t3", "t1", "t4", "t5"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			journal := &scriptedEndedJobs{}
			var last int64
			list := func() {
				last++
				journal.listed = append(journal.listed, BuildEvent{Repo: "acme/widgets", Kind: BuildJobIntent, Job: fmt.Sprintf("run-%d", last),
					Token: fmt.Sprintf("t%d", last), At: time.Now(), ID: last})
			}
			for range 3 {
				list()
			}
			manager := &checkedTokens{journal: journal, stays: row.stays}
			tester := &BuildTester{Journal: journal, Manager: manager, Settings: BuildSettings{TokenLabel: "token", EndGrace: time.Hour}, endedJobsPerStep: 1}
			for step := range row.want {
				if step > 0 {
					for range row.listed {
						list()
					}
				}
				if err := tester.deleteEndedJobs(t.Context(), "acme/widgets"); err != nil {
					t.Fatalf("cleanup step %d: %v", step+1, err)
				}
			}
			if !slices.Equal(manager.checked, row.want) {
				t.Fatalf("the steps checked the Jobs of the run tokens %v; want %v", manager.checked, row.want)
			}
		})
	}
}
