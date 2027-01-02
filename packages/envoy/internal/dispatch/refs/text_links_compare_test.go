package refs

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheComparisonOfTextLinksFindsEachDifference(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	document, comment := w.texts[0], w.texts[4]
	w.save(t, `insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, source_seq) values ($1, 'b1', '', 'issue', 'LNK-1', $2)`, comment.ID, w.events[0])
	w.save(t, `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version) values ($1, 'b1', '', 'issue', 'LNK-1', 1)`, document.ID)
	w.requireEqual(t, "before any mistake")
	for _, mistake := range []struct{ name, statement, kind, detail string }{
		{"a row only in the old table", `delete from text_links where from_id = $1`, "comment", "missing"},
		{"a row only in text_links", `insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at) values ('comment', $1, '', 'mentions', 'issue', 'X-1', now())`, "comment", "left over"},
		{"a wrong time", `update text_links set created_at = created_at - interval '1 microsecond' where from_id = $1`, "comment", "created_at"},
		{"a wrong position", `update text_links set source_seq = null where from_id = $1`, "comment", "source_seq"},
		{"a wrong cause", `update text_links set source_event = null where from_id = $1`, "comment", "source_event"},
		{"a wrong version", `update text_links set created_version = 2 where from_id = $1`, "artifact", "created_version"},
		{"a wrong block", `update text_links set block_id = 'b2' where from_id = $1`, "comment", "left over"},
		{"two wrong columns", `update text_links set source_event = null, source_seq = null where from_id = $1`, "comment", "source_event, source_seq"},
	} {
		t.Run(mistake.name, func(t *testing.T) {
			id := map[string]string{"artifact": document.ID, "comment": comment.ID}[mistake.kind]
			w.spoil(t, mistake.statement, id)
			w.requireDiffers(t, "after the mistake", mistake.kind+" "+id+" differs "+mistake.detail)
			w.save(t, `select text_links_follow($1, $2, false)`, mistake.kind, id)
			if open := w.open(t); len(open) != 1 {
				t.Errorf("a follow that corrected the text left %q in table_copy_open, want its trace", open)
			}
			w.requireEqual(t, "after the text was corrected")
		})
	}
	t.Run("a text that stands open is left out", func(t *testing.T) {
		w.spoil(t, `delete from text_links where from_id = $1`, comment.ID)
		w.save(t, `insert into table_copy_open (copy, kind, id, why, detail) values ('text_links', 'comment', $1, 'failed', '42703')`, comment.ID)
		place, waits := json.RawMessage(nil), false
		for done := false; !done; {
			compared, err := w.links.Compare(t.Context(), w.begin(t), place)
			if err != nil || len(compared.Differs) > 0 {
				t.Fatalf("the comparison of a text that waits for the job found %+v (%v), want that it waits", compared, err)
			}
			place, done, waits = compared.Next, compared.Done, waits || compared.Waits
		}
		if !waits {
			t.Error("the comparison passed a text that waits for the job and did not say so")
		}
		w.mustRun(t)
		w.requireEqual(t, "after the job copied it")
	})
	t.Run("what the API hides today is counted and copied", func(t *testing.T) {
		node := w.refKeys[document.ID] + "#b2"
		w.save(t, `update graph_nodes set state = 'gone' where id = $1`, node)
		w.save(t, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('block', $1, 'mentions', 'issue', 'LNK-1', now(), '{"kind":"user","id":"alice"}', 0, false)`, node)
		w.save(t, `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version, node_kind, node_address)
			values ($1, 'b2', '', 'issue', 'LNK-1', 1, 'block', $2), ($1, 'b2', '', 'issue', 'LNK-3', 1, 'block', $2)`, document.ID, node)
		w.save(t, `update block_refs set source_seq = 5 where artifact_id = $1 and block_id = 'b2' and to_id = 'LNK-1'`, document.ID)
		counts := w.requireEqual(t, "with a fact that is taken back, one that is missing and a node that is gone")
		for name, want := range map[string]int64{"fact_taken_back": 1, "fact_missing": 1, "node_gone": 2, "block_gone": 1, "links": 4, "texts": 2} {
			if counts[name] != want {
				t.Errorf("the comparison counted %d %s, want %d", counts[name], name, want)
			}
		}
	})
}

// Each batch of four meets a table that another transaction holds until its time is over, and the next batch starts
// from the same place.
//
// Control: a comparison that keeps its size takes all three rows again, and a batch that is too large for the time
// limit never ends.
func TestAComparisonThatRanIntoTheTimeLimitTakesASmallerBatch(t *testing.T) {
	t.Parallel()
	w := linkWorldOn(t, storetest.Open(t))
	ids := []string{"00000000-0000-4000-8000-00000000000a", "00000000-0000-4000-8000-00000000000b", "00000000-0000-4000-8000-00000000000c"}
	for _, id := range ids {
		w.linkWholeText(t, linkedText{"comment", id}, "LNK", 1, 1)
	}
	for _, batch := range []struct {
		name, place, table string
		next               textLinksComparePlace
	}{
		{"of the rows of text_links", `{"walk": "left of comment"}`, "text_links", textLinksComparePlace{"left of comment", []string{ids[1], "", "mentions", "issue", "LNK-1"}}},
		{"of the references", `{"walk": "whole texts"}`, "refs", textLinksComparePlace{"whole texts", []string{"comment", ids[1], "issue", "LNK-1"}}},
	} {
		compare := func(timeout string) (store.TableCopyCompared, error) {
			tx := w.begin(t)
			defer tx.Rollback(t.Context())
			w.exec(t, tx, `select set_config('statement_timeout', $1, true)`, timeout)
			return w.links.Compare(t.Context(), tx, json.RawMessage(batch.place))
		}
		w.links.compareSize = 4
		holder := w.begin(t)
		w.exec(t, holder, `lock table `+batch.table)
		if _, err := compare("200ms"); !store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
			t.Fatalf("a batch %s beside the lock answers %v, want the time limit", batch.name, err)
		}
		if err := holder.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		compared, err := compare("30s")
		if err != nil {
			t.Fatalf("a batch %s after the lock: %v", batch.name, err)
		}
		var next textLinksComparePlace
		if err := json.Unmarshal(compared.Next, &next); err != nil {
			t.Fatalf("the place behind a batch %s is %q: %v", batch.name, compared.Next, err)
		}
		if !reflect.DeepEqual(next, batch.next) {
			t.Errorf("the next batch %s goes on from %s, want from the second of three rows", batch.name, compared.Next)
		}
	}
}
