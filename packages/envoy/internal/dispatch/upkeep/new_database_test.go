package upkeep_test

import (
	"testing"
)

// TestANewDatabaseHoldsWhatAnActivationLeaves: the migrations leave a database with no content active, and no worker has
// run on it. What they leave must be what an activation of that database leaves, or a later step that reads the state, the
// switch or the counts works on one of the two alone.
func TestANewDatabaseHoldsWhatAnActivationLeaves(t *testing.T) {
	t.Parallel()
	const left = `select jsonb_build_object(
		'state', (select jsonb_agg(to_jsonb(s) - 'holder' || jsonb_build_object(
			'activated_at', s.activated_at is not null, 'ages_filled_at', s.ages_filled_at is not null,
			'filled_first', s.ages_filled_at <= s.activated_at)) from search_upkeep_state s),
		'switched', (select jsonb_agg(w order by w.id) from search_upkeep_switched w),
		'counts', (select jsonb_agg(c order by c.kind, c.model, c.matched, c.dead) from search_upkeep_counts c),
		'issues', (select count(*) from search_upkeep_issues),
		'ages', (select count(*) from search_upkeep_window_ages),
		'marks', (select count(*) from search_upkeep_marks))::text`
	f := openFixture(t)
	migrated := textAt(t, f, left)
	w, _ := f.worker(t)
	f.clearActivation(t)
	exec(t, f.Pool, `update search_upkeep_state set marking = false where id`)
	exec(t, f.Pool, `delete from search_upkeep_switched`)
	exec(t, f.Pool, `delete from search_upkeep_counts`)
	must(t, w.Activate(t.Context()))
	if activated := textAt(t, f, left); activated != migrated {
		t.Errorf("the migrations leave\n%s\nand an activation leaves\n%s", migrated, activated)
	}
}
