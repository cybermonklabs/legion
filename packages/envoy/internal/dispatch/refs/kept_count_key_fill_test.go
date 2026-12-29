package refs

import "testing"

const unfilledKeys = `project_key = null, target_project_keys = null, target_owner_required = null, target_parties = null,
	copied_project_keys = null, copied_owner_required = null, copied_parties = null`

// TestAKeyFillMarksNoQuestionForANewCount: a row that an older build wrote has no keys, and the fill writes them later. An empty
// copied_owner_required restricts nobody, as false does, so only a change to true or back asks for a new count.
func TestAKeyFillMarksNoQuestionForANewCount(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	rows := map[string]string{
		"messages":       `id = $6::uuid`,
		"message_blocks": `message_id = $6::uuid`,
		"graph_nodes":    `kind = 'comment' and id = $7`,
	}
	args := []string{w.ids.ask, w.ids.other, w.ids.bare, w.ids.source, w.ids.comment, w.ids.message, w.ids.private}
	for _, spec := range keptSourceTriggerSpecs {
		where, named := rows[spec.table]
		if !named {
			where = `to_id in ($1, 'ask/' || $1 || '#p2')`
		}
		w.replica(`update `+spec.table+` set `+unfilledKeys+` where `+where, args...)
		w.settle()
		w.unchanged("the fill of "+spec.table, func() {
			w.write(`update `+spec.table+` set copied_owner_required = copied_owner_required where `+where, args...)
		})
		var filled, empty int
		if err := w.pools[0].QueryRow(w.ctx, keptSQL(`select count(*) filter (where not copied_owner_required), count(*) filter (where copied_owner_required is null)
			from `+spec.table+` where `+where, args...)).Scan(&filled, &empty); err != nil {
			t.Fatal(err)
		}
		if filled == 0 || empty != 0 {
			t.Fatalf("%s holds %d filled rows and %d empty ones, want the fill to have written each", spec.table, filled, empty)
		}
		w.write(`update `+spec.table+` set copied_owner_required = true, copied_parties = '{person:alice}' where `+where, args...)
		w.requireReached(w.ids.ask, "after a row of "+spec.table+" got a restricted source")
		w.settle()
	}
}

func TestACitationWithoutKeysRestrictsItsQuestionNoMoreThanAFilledOne(t *testing.T) {
	t.Parallel()
	f := newKeptRequestFixture(t)
	restricted := func(when string) {
		t.Helper()
		var got bool
		if err := f.database.Pool.QueryRow(f.ctx, keptSourceRestrictedSQL, f.ask).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got {
			t.Errorf("%s, the question counts as restricted", when)
		}
	}
	restricted("with its citation filled")
	tx := f.begin()
	for _, statement := range []string{`set local session_replication_role = replica`, `update refs set ` + unfilledKeys} {
		if _, err := tx.Exec(f.ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	restricted("with its citation empty")
}
