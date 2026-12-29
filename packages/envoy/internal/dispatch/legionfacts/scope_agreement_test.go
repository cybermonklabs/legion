package legionfacts

import (
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion/metrics"
)

func TestEveryIssueComputedAloneHoldsTheFactsTheProjectComputedWhole(t *testing.T) {
	seeded := seed(t, 6)
	project := seeded.fixture.Project
	pool := seeded.database.Pool

	queued, blocked, blocker := seeded.fixture.Keys[3], seeded.fixture.Keys[2], seeded.fixture.Keys[1]
	seedAdmission(t, seeded, legion.Admission{
		Waiting: []string{queued},
		Blocked: []legion.BlockedIssue{{Issue: blocked, BlockedBy: []string{blocker}}},
	})
	root, unstarted := seeded.fixture.Keys[0], seeded.fixture.Keys[4]
	seedPhase(t, seeded, root, legion.PhaseImplementing, seeded.now)
	seedPhase(t, seeded, unstarted, legion.PhaseAdmitted, seeded.now)
	countedOn := cardAbove(t, seeded, unstarted)
	if countedOn != root {
		t.Fatalf("the line counts %s on %q and not on the card of %s above it, so this test never made the line climb a tree",
			unstarted, countedOn, root)
	}

	whole, _, err := ComputeProject(t.Context(), pool, project, seeded.now)
	if err != nil {
		t.Fatalf("compute the project whole: %v", err)
	}
	wholeRows := make(map[string]Row, len(whole))
	for _, row := range whole {
		wholeRows[row.Issue] = row
	}

	differed, first, compared := 0, "", 0
	note := func(difference string) {
		differed++
		if first == "" {
			first = difference
		}
	}
	for _, key := range seeded.fixture.Keys {
		alone, _, err := computeKeys(t.Context(), pool, project, []string{key}, nil, seeded.now, nil)
		if err != nil {
			t.Fatalf("compute %s on its own: %v", key, err)
		}
		if len(alone) > 1 {
			t.Fatalf("computing %s on its own answered %d rows, want the one row of that issue alone", key, len(alone))
		}
		row, has := wholeRows[key]
		switch {
		case len(alone) == 0 && has:
			note(fmt.Sprintf("%s has no row computed on its own and this row computed with its project: %s", key, show(row)))
		case len(alone) == 1 && !has:
			note(fmt.Sprintf("%s has no row computed with its project and this row computed on its own: %s", key, show(alone[0])))
		case len(alone) == 1:
			compared++
			if difference := rowDifference(alone[0], row); difference != "" {
				note(fmt.Sprintf("%s computed on its own against the same issue computed with its project: %s", key, difference))
			}
		}
	}

	if len(wholeRows) == 0 || len(seeded.fixture.Keys) == 0 {
		t.Fatalf("the project holds %d issues and the whole-project computation answered %d rows, so this test examined nothing",
			len(seeded.fixture.Keys), len(wholeRows))
	}
	if compared != len(wholeRows) {
		t.Errorf("%d rows were compared field by field, want every one of the %d rows the project computed whole", compared, len(wholeRows))
	}
	if differed > 0 {
		t.Errorf("%d of the %d issues hold different facts computed alone and computed with their project; the first is %s",
			differed, len(seeded.fixture.Keys), first)
	}
	t.Logf("%d issues computed alone against the project computed whole, %d rows of them compared field by field; %d differed. The whole-project computation answered %d rows, %s stands in the waiting line, a blocker link holds %s, and %s is a child its tree has not started, counted on %s",
		len(seeded.fixture.Keys), compared, differed, len(wholeRows), queued, blocked, unstarted, countedOn)
}

func seedPhase(t *testing.T, seeded history, issue, phase string, at time.Time) {
	t.Helper()
	if _, err := seeded.database.Pool.Exec(t.Context(), `
		insert into legion_observations (project, issue_key, field, value, observed_at)
		values ($1, $2, $3, $4::jsonb, $5)
	`, seeded.fixture.Project, issue, legion.FieldPhase, fmt.Sprintf("%q", phase), at); err != nil {
		t.Fatalf("seed the %s phase of %s: %v", phase, issue, err)
	}
}

func cardAbove(t *testing.T, seeded history, key string) string {
	t.Helper()
	population, err := metrics.ReadProject(t.Context(), seeded.database.Pool, seeded.fixture.Project, seeded.now)
	if err != nil {
		t.Fatalf("read the project's population: %v", err)
	}
	line := legion.NewWaitingLine(legion.WaitingLineInput{
		Admission: population.Admission,
		Issue:     func(key string) (legion.LineIssue, bool) { return lineIssue(population, key) },
		Tree:      population.TreeNode,
	})
	return line.CountedOn(key)
}
