package legionfacts

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
)

func TestASessionsEventOnTheProjectTakesTheRowOfAClosedIssueItLeftAndKeepsTheWorkedOnes(t *testing.T) {
	run := newConsumer(t, 3)
	run.pass(t)

	left := run.closedWithNoRow(t)
	const session = "s-one-role"

	writeRoleEvent(t, run.history, session, left, run.at.Add(-2*time.Hour))
	run.at = run.at.Add(time.Minute)
	run.pass(t)
	if _, has := run.rows(t)[left]; !has {
		t.Fatalf("%s carries Legion phase work and has no stored row, so this test examined nothing", left)
	}

	titled := run.fixture.PhaseWork[0]
	writeProjectTitledEvent(t, run, session, titled, run.at)
	before := run.rows(t)
	stated := statedSet(t, run, []string{left, titled}, nil)

	work, err := legion.PhaseWorkKeys(t.Context(), run.database.Pool)
	if err != nil {
		t.Fatalf("read the issues that carry Legion phase work: %v", err)
	}
	kept := ""
	for _, key := range slices.Sorted(maps.Keys(before)) {
		_, works := work[key]
		if before[key].ClosedAt != nil && works && !slices.Contains(stated, key) {
			kept = key
			break
		}
	}
	if kept == "" {
		t.Fatalf("no closed issue of %s has a stored row, carries Legion phase work and stands outside %v: the half of this test that watches such a row examined nothing",
			run.fixture.Project, stated)
	}

	run.at = run.at.Add(time.Minute)
	changed := run.pass(t)
	after := run.rows(t)
	deleted := deletedBetween(before, after)
	moved := movedOutside(before, after, stated)

	if _, stands := after[left]; stands {
		t.Errorf("%s is closed, carries no Legion phase work and keeps its stored row after the pass that read its session's event: the table holds %d rows",
			left, len(after))
	}
	if !slices.Equal(deleted, []string{left}) {
		t.Errorf("the pass deleted %v, want %s alone: the one row whose issue lost its work", deleted, left)
	}
	if !slices.Contains(changed, left) {
		t.Errorf("the pass deleted %s and answered the changed keys %v, which does not hold it: a row that went is a change",
			left, changed)
	}
	stood, stands := after[kept]
	switch {
	case !stands:
		t.Errorf("%s is closed and still carries Legion phase work, and the pass deleted its row: %s", kept, show(before[kept]))
	case !sameRow(stood, before[kept]):
		t.Errorf("%s is closed and still carries Legion phase work, and the pass rewrote its row as\n\tgot  %s\n\twant %s",
			kept, show(stood), show(before[kept]))
	}
	if len(moved) > 0 {
		t.Errorf("%d rows outside the set the event states are no longer the rows they were: %v",
			len(moved), moved)
	}
	t.Logf("the session's event on the project states %d rows (%v); the pass deleted %d of them (%v), and %d row(s) outside them changed; the closed %s carries Legion phase work still and its row stands",
		len(stated), stated, len(deleted), deleted, len(moved), kept)
}

func writeProjectTitledEvent(t *testing.T, run *consumer, session, titled string, at time.Time) {
	t.Helper()
	run.exec(t, "write session "+session+"'s event on the project", `
		insert into events (project_key, seq, type, actor, payload, notify, created_at)
		values ($1, (select coalesce(max(seq), 0) + 1 from events where project_key = $1),
		        'comment.created',
		        jsonb_build_object('kind', 'session', 'id', $2::text,
		          'origin', jsonb_build_object('session_title', 'Legion implementer · ' || $3)),
		        '{}'::jsonb, false, $4)
	`, run.fixture.Project, session, titled, at)
}
