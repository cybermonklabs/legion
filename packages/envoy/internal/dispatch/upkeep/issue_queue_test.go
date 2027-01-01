package upkeep_test

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/upkeep"
)

func TestPlanIssueQueueIsTheWorkersApplication(t *testing.T) {
	f := openFixture(t, true)
	f.api(t)
	exec(t, f.Pool, `create table queue_writes (n bigint generated always as identity, id text, content_hash text, text_snapshot text);
		create function record_queue_write() returns trigger language plpgsql as $$begin
			insert into queue_writes (id, content_hash, text_snapshot) values (new.id, new.content_hash, new.text_snapshot);
			return null;
		end$$;
		create trigger record_queue_write after insert or update on embedding_queue
			for each row execute function record_queue_write()`)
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
	storetest.HoldUpkeepSlot(t, tx, "issue", key)
	states, err := upkeep.ReadIssueTextStates(ctx, tx, []string{key}, upkeep.IssueTextReadOptions{})
	must(t, err)
	state := states[key]
	if len(state.Marks) != len(bodies) {
		t.Fatalf("read %d text marks, want %d", len(state.Marks), len(bodies))
	}
	for i, body := range bodies {
		got := state.Marks[i]
		if body == nil {
			if got.Hash != nil {
				t.Fatalf("deleted issue mark %d has a hash", got.ID)
			}
		} else if got.Hash == nil || *got.Hash != hash(*body) {
			t.Fatalf("mark %d has hash %v, want %s, the hash of %q", got.ID, got.Hash, hash(*body), *body)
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
	exec(t, tx, `delete from queue_writes where id = $1`, key)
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
	var wantWrites []string
	for _, action := range actions {
		if action.Outcome != "clear" && !action.Satisfied {
			wantWrites = append(wantWrites, *action.Hash)
		}
	}
	written, err := f.Pool.Query(ctx, `select text_snapshot, content_hash from queue_writes where id = $1 order by n`, key)
	must(t, err)
	writes, err := pgx.CollectRows(written, func(row pgx.CollectableRow) (string, error) {
		var text, contentHash string
		err := row.Scan(&text, &contentHash)
		if hash(text) != contentHash {
			t.Errorf("the worker queued %q with the hash %s, which is not its own", text, contentHash)
		}
		return contentHash, err
	})
	must(t, err)
	if !slices.Equal(writes, wantWrites) {
		t.Fatalf("the worker queued texts with the hashes %v, want %v", writes, wantWrites)
	}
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

type countedConn struct {
	net.Conn
	moved *atomic.Int64
}

func (c countedConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.moved.Add(int64(n))
	return n, err
}

func (c countedConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	c.moved.Add(int64(n))
	return n, err
}

// A batch takes up to 500 issues with every mark that waits for them, so after a pause of the upkeep their texts together
// can pass the memory of the process, which would then end at the same batch at each start.
func TestABatchKeepsTheIssueTextsInTheDatabase(t *testing.T) {
	f := openFixture(t, true)
	f.api(t)
	config := f.Pool.Config()
	var moved atomic.Int64
	config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
		return countedConn{conn, &moved}, err
	}
	leases, _ := oneConnection(t, config)
	w := upkeep.NewTestWorker(leases, holdUpkeep(t, f))
	must(t, w.Activate(t.Context()))
	version, kept, repair, settled := f.create(t, "Version", "Small."), f.create(t, "Kept", "Small."), f.create(t, "Repair", "Small."), f.create(t, "Settled", "Small.")
	drain(t, w, f)

	const size = 1 << 20
	replace := func(issue model.Issue, letter string) {
		exec(t, f.Pool, `update artifact_versions set markdown = $2 where artifact_id = $1`, issue.PrimaryArtifactID, strings.Repeat(letter, size))
	}
	for _, issue := range []model.Issue{version, kept, settled} {
		replace(issue, "a")
	}
	replace(kept, "b")
	f.title(t, repair.Key, "Repair edited")
	exec(t, f.Pool, `update search_upkeep_state set marking = false where id`)
	replace(repair, "c")
	exec(t, f.Pool, `update search_upkeep_state set marking = true where id`)
	saveVector(t, f, settled.Key, currentText(t, f, settled.Key))
	exec(t, f.Pool, `update embeddings set text_snapshot = 'An older text.' where kind = 'issue' and id = $1`, settled.Key)
	replace(settled, "b")
	replace(settled, "a")

	before := moved.Load()
	if more, err := w.Batch(t.Context()); err != nil || !more {
		t.Fatalf("batch = (%t, %v), want one batch applied", more, err)
	}
	if got := moved.Load() - before; got > size/4 {
		t.Errorf("one batch over texts of %d bytes each moved %d bytes between the worker and the database, want at most %d", size, got, size/4)
	}
	requireNoMarkLeft(t, f)
	for _, issue := range []model.Issue{version, kept, repair} {
		want := currentText(t, f, issue.Key)
		if len(want) < size {
			t.Fatalf("the text of %s holds %d bytes, want at least %d", issue.Key, len(want), size)
		}
		requireQueue(t, f, issue.Key, want)
	}
	if got, want := textAt(t, f, `select text_snapshot from embeddings where kind = 'issue' and id = $1`, settled.Key), currentText(t, f, settled.Key); got != want {
		t.Errorf("the settled issue's row holds a text of %d bytes, want its current text of %d", len(got), len(want))
	}
}

func TestTheSamplersStateReadTakesNoLock(t *testing.T) {
	f := openFixture(t, true)
	f.api(t)
	key := f.create(t, "A", "").Key
	saveVector(t, f, key, "A")
	f.title(t, key, "B")
	other := f.create(t, "C", "").Key
	ctx := t.Context()
	tx, err := f.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	must(t, err)
	defer tx.Rollback(ctx)
	keys := []string{key, other}
	states, err := upkeep.ReadIssueTextStates(ctx, tx, keys, upkeep.IssueTextReadOptions{})
	must(t, err)
	for key, title := range map[string]string{key: "B", other: "C"} {
		state := states[key]
		if len(state.Marks) == 0 || state.CurrentHash == nil || *state.CurrentHash != hash(title) {
			t.Fatalf("%s state = %+v, want marks and the current hash of %q", key, state, title)
		}
		for _, mark := range state.Marks {
			if mark.Hash == nil {
				t.Fatalf("%s mark = %+v, want its hash", key, mark)
			}
		}
	}
	_, err = upkeep.ReadIssueTextStates(ctx, tx, keys, upkeep.IssueTextReadOptions{Lock: true})
	sqlState(t, err, pgerrcode.ReadOnlySQLTransaction)
}
