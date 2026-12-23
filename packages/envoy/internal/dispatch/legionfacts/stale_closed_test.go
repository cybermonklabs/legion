package legionfacts

import (
	"testing"
	"time"
)

func TestAClosedIssueThatLosesItsPhaseWorkLosesItsStoredRow(t *testing.T) {
	run := newConsumer(t, 3)
	run.pass(t)

	closed := run.closedWithNoRow(t)
	other := run.fixture.PhaseWork[0]
	const session = "s-one-role"

	writeRoleEvent(t, run.history, session, closed, run.at.Add(-2*time.Hour))
	run.at = run.at.Add(time.Minute)
	run.pass(t)
	if _, has := run.rows(t)[closed]; !has {
		t.Fatalf("%s carries Legion phase work and has no stored row, so this test examined nothing", closed)
	}

	writeRoleEvent(t, run.history, session, other, run.at.Add(-time.Hour))
	computed, _, err := ComputeProject(t.Context(), run.database.Pool, run.fixture.Project, run.at)
	if err != nil {
		t.Fatalf("compute the project's facts: %v", err)
	}
	for _, row := range computed {
		if row.Issue == closed {
			t.Fatalf("%s still carries Legion phase work after its session moved, so this test examined nothing", closed)
		}
	}

	for pass := range 3 {
		run.at = run.at.Add(time.Minute)
		run.pass(t)
		if stored := run.rows(t); stored[closed].Issue != "" {
			t.Errorf("%s is closed, carries no Legion phase work and keeps its stored row after pass %d of the three, the first of which read its session's event: the computation answers %d issues and the table holds %d rows",
				closed, pass+1, len(computed), len(stored))
		}
	}
}

func (c *consumer) closedWithNoRow(t *testing.T) string {
	t.Helper()
	closed := ""
	if err := c.database.Pool.QueryRow(t.Context(), `
		select i.key from issues i
		left join issue_facts f on f.issue_key = i.key
		where i.project_key = $1 and i.closed_at is not null and f.issue_key is null
		order by i.key limit 1`, c.fixture.Project).Scan(&closed); err != nil {
		t.Fatalf("find a closed issue of %s with no stored row: %v", c.fixture.Project, err)
	}
	return closed
}
