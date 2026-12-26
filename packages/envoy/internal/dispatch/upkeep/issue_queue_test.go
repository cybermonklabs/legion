package upkeep_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
)

func TestPlanIssueQueueIsTheWorkersApplication(t *testing.T) {
	t.Parallel()
	f := openFixture(t, true)
	f.api(t)
	for qi, queue := range []string{"none", "pending", "dead"} {
		for vi, stored := range []string{"no vector", "stored A"} {
			for _, sequence := range []string{"no marks", "A to B", "A to B to A", "unchanged", "B to C to B", "deleted", "kept markdown", "repair"} {
				t.Run(queue+"/"+stored+"/"+sequence, func(t *testing.T) {
					checkIssueQueuePlan(t, f, queue, stored == "stored A", sequence, 10000+2*qi+vi)
				})
			}
		}
	}
}

func checkIssueQueuePlan(t *testing.T, f *fixture, queue string, stored bool, sequence string, bareNumber int) {
	t.Helper()
	ctx := t.Context()
	const aTitle, bTitle, cTitle = "A — é", "B — 日本語", "C"
	var spec string
	if sequence == "kept markdown" {
		spec = "Original markdown."
	}
	var key, artifactID string
	if sequence == "deleted" {
		key = fmt.Sprintf("UP-%d", bareNumber)
		exec(t, f.Pool, `insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, 'UP', $2, $3, '{"kind":"user","id":"alice"}', 'A')`, key, bareNumber, aTitle)
	} else {
		issue := f.create(t, aTitle, spec)
		key, artifactID = issue.Key, issue.PrimaryArtifactID
	}
	a := currentText(t, f, key)
	if stored {
		saveVector(t, f, key, a)
	}
	if sequence == "B to C to B" {
		f.title(t, key, bTitle)
	}
	b := bTitle + a[len(aTitle):]
	if queue != "none" {
		exec(t, f.Pool, `insert into embedding_queue (kind, id, text_snapshot, content_hash, project_key, dead)
			values ('issue', $1, $2, $3, 'UP', $4)`, key, b, hash(b), queue == "dead")
	}
	exec(t, f.Pool, `delete from search_upkeep_marks where source = any($1) and source = 'issue_text' and key = $2`, upkeep.OwnSources, key)

	var bodies []*string
	edit := func(title string) {
		f.title(t, key, title)
		body := currentText(t, f, key)
		bodies = append(bodies, &body)
	}
	switch sequence {
	case "A to B":
		edit(bTitle)
	case "A to B to A":
		edit(bTitle)
		edit(aTitle)
	case "unchanged":
		exec(t, f.Pool, `update issues set created_at = created_at - interval '1 second' where key = $1`, key)
		bodies = append(bodies, &a)
	case "B to C to B":
		edit(cTitle)
		edit(bTitle)
	case "deleted":
		exec(t, f.Pool, `delete from issues where key = $1`, key)
		bodies = append(bodies, nil)
	case "kept markdown":
		edit(bTitle)
		exec(t, f.Pool, `update artifact_versions set markdown = 'Replaced markdown.'
			where artifact_id = $1 and number = 1`, artifactID)
		body := currentText(t, f, key)
		bodies = append(bodies, &body)
	case "repair":
		edit(bTitle)
		exec(t, f.Pool, `update search_upkeep_state set marking = false where id`)
		f.title(t, key, cTitle)
		exec(t, f.Pool, `update search_upkeep_state set marking = true where id`)
	}

	tx := begin(t, f, pgx.ReadCommitted)
	must(t, store.LockOwners(ctx, tx, store.IssueOwner(key)))
	must(t, upkeep.LockSlots(ctx, tx, upkeep.ItemSlot("issue", key)))
	states, err := upkeep.ReadIssueTextStates(ctx, tx, []string{key}, upkeep.IssueTextReadOptions{Texts: true})
	must(t, err)
	state := states[key]
	if len(state.Marks) != len(bodies) {
		t.Fatalf("read %d text marks, want %d", len(state.Marks), len(bodies))
	}
	for i, body := range bodies {
		got := state.Marks[i]
		if body == nil {
			if got.Text != nil || got.Hash != nil {
				t.Fatalf("deleted issue mark %d has text or hash", got.ID)
			}
		} else if got.Text == nil || *got.Text != *body || got.Hash == nil || *got.Hash != hash(*body) {
			t.Fatalf("mark %d has text %v and hash %v, want text %q and hash %s", got.ID, got.Text, got.Hash, *body, hash(*body))
		}
	}
	actions, end := upkeep.PlanIssueQueue(state.Start, state.Marks, state.CurrentHash)
	switch {
	case queue == "none" && stored && sequence == "no marks":
		if len(actions) != 0 || end.Hash != nil {
			t.Fatalf("stored A with no marks planned %+v, end %+v; want no action and no row", actions, end)
		}
	case queue == "none" && stored && sequence == "A to B to A":
		if len(actions) != 2 || actions[0].Outcome != "queued" || actions[1].Outcome != "satisfied" ||
			actions[0].Mark == nil || actions[1].Mark == nil ||
			actions[0].Mark.XID != state.Marks[0].XID || actions[1].Mark.XID != state.Marks[1].XID ||
			actions[0].Mark.XID == actions[1].Mark.XID || end.Hash != nil {
			t.Fatalf("stored A with A to B to A planned %+v, end %+v; want B queued, A satisfied, no row", actions, end)
		}
	case queue == "pending" && sequence == "deleted":
		if len(actions) == 0 || actions[0].Outcome != "clear" || end.Hash != nil {
			t.Fatalf("deleted issue with a queue row planned %+v, end %+v; want clear and no row", actions, end)
		}
	}
	var now time.Time
	must(t, tx.QueryRow(ctx, `select now()`).Scan(&now))
	var worker upkeep.TestWorker
	must(t, worker.ApplyIssue(ctx, tx, key))
	must(t, tx.Commit(ctx))

	rows, err := f.Pool.Query(ctx, `select write_xid, written_at, content_hash, outcome
		from search_upkeep_enqueues where kind = 'issue' and id = $1 order by ctid`, key)
	must(t, err)
	defer rows.Close()
	for _, action := range actions {
		if action.Outcome == "clear" {
			continue
		}
		if !rows.Next() {
			t.Fatalf("missing %s witness: %v", action.Outcome, rows.Err())
		}
		var xid, wantXID pgtype.Uint64
		var at time.Time
		var gotHash, outcome string
		must(t, rows.Scan(&xid, &at, &gotHash, &outcome))
		wantAt := now
		if action.Mark != nil {
			wantXID, wantAt = action.Mark.XID, action.Mark.WrittenAt
		}
		if xid != wantXID || !at.Equal(wantAt) || outcome != action.Outcome || gotHash != *action.Hash {
			t.Fatalf("witness = (%v, %v, %s, %s), want (%v, %v, %s, %s)", xid, at, gotHash, outcome, wantXID, wantAt, *action.Hash, action.Outcome)
		}
	}
	if rows.Next() {
		t.Fatal("the worker wrote an extra witness")
	}
	must(t, rows.Err())
	var gotHash, body string
	var dead bool
	err = f.Pool.QueryRow(ctx, `select content_hash, text_snapshot, dead from embedding_queue
		where kind = 'issue' and id = $1`, key).Scan(&gotHash, &body, &dead)
	if end.Hash == nil {
		if err != pgx.ErrNoRows {
			t.Fatalf("queue read = (%q, dead=%v, %v), want no row", gotHash, dead, err)
		}
	} else if err != nil || gotHash != *end.Hash || dead != end.Dead {
		t.Fatalf("queue read = (%q, dead=%v, %v), want (%q, dead=%v)", gotHash, dead, err, *end.Hash, end.Dead)
	} else if hash(body) != gotHash {
		t.Fatalf("queue text %q does not match its hash %s", body, gotHash)
	}
}

func TestTheSamplersStateReadTakesNoLock(t *testing.T) {
	t.Parallel()
	f := openFixture(t, true)
	f.api(t)
	key := f.create(t, "A", "").Key
	saveVector(t, f, key, "A")
	f.title(t, key, "B")
	other := f.create(t, "C", "").Key
	ctx := t.Context()
	tx, err := f.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	must(t, err)
	defer func() {
		if err := tx.Rollback(context.Background()); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("roll back the sampler snapshot: %v", err)
		}
	}()
	keys := []string{key, other}
	states, err := upkeep.ReadIssueTextStates(ctx, tx, keys, upkeep.IssueTextReadOptions{})
	must(t, err)
	for key, title := range map[string]string{key: "B", other: "C"} {
		state := states[key]
		if len(state.Marks) == 0 || state.CurrentHash == nil || *state.CurrentHash != hash(title) || state.CurrentText != nil {
			t.Fatalf("%s state = %+v, want marks and the current hash of %q only", key, state, title)
		}
		for _, mark := range state.Marks {
			if mark.Hash == nil || mark.Text != nil {
				t.Fatalf("%s mark = %+v, want its hash but not its text", key, mark)
			}
		}
	}
	_, err = upkeep.ReadIssueTextStates(ctx, tx, keys, upkeep.IssueTextReadOptions{Lock: true})
	sqlState(t, err, "25006")
}
