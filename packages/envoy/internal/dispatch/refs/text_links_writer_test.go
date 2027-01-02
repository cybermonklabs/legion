package refs

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func requireTextLinks(t *testing.T, tx pgx.Tx, when, kind, id string, want ...string) {
	t.Helper()
	got := linesIn(t, tx, `select concat_ws(' ', block_id, kind, to_kind, to_id, coalesce(source_seq::text, '-'), coalesce(source_event::text, '-'))
		from text_links where from_id = $1::uuid order by 1`, id)
	if !slices.Equal(got, want) {
		t.Errorf("%s, text_links holds %q, want %q", when, got, want)
	}
	requireBothAlike(t, tx, when, kind, id)
}

func saveComment(t *testing.T, tx pgx.Tx, id, body string, at time.Time) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), `update comments set body = $2 where id = $1`, id, body); err != nil {
		t.Fatalf("save the words of the comment: %v", err)
	}
	located := NewReader(t.Context(), tx, model.Actor{Kind: "user", ID: "alice"}, string(ItemComment), id, testOrigins).Mentions(body)
	if _, err := IndexItem(t.Context(), tx, ItemComment, id, body, testOrigins, at, located, nil); err != nil {
		t.Fatalf("index the comment: %v", err)
	}
	saveWholeText(t, tx, string(ItemComment), id, body, &at)
}

func saveWholeText(t *testing.T, tx pgx.Tx, kind, id, body string, at *time.Time) {
	t.Helper()
	located := NewReader(t.Context(), tx, model.Actor{Kind: "user", ID: "alice"}, kind, id, testOrigins).Mentions(body)
	replacement, err := PlanReplace(t.Context(), tx, kind, id, text.Refs(located), at)
	if err != nil {
		t.Fatalf("plan the references of the %s: %v", kind, err)
	}
	if err := store.RunWrite(t.Context(), tx, func(b *store.WriteBatch) error {
		replacement.Queue(b)
		return nil
	}); err != nil {
		t.Fatalf("write the references of the %s: %v", kind, err)
	}
}

func stampLinks(t *testing.T, tx pgx.Tx, kind, id string, event int64) {
	t.Helper()
	if err := Stamp(t.Context(), tx, kind, id, event); err != nil {
		t.Fatalf("stamp the %s: %v", kind, err)
	}
}

func requireHeldTargets(t *testing.T, tx pgx.Tx, kind, id string, want ...string) {
	t.Helper()
	held, err := HeldTargets(t.Context(), tx, kind, id)
	if err != nil {
		t.Fatalf("read what the %s links to: %v", kind, err)
	}
	got := make([]string, len(held))
	for index, target := range held {
		got[index] = target.Kind + " " + target.ID
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("the %s links to %q, want %q", kind, got, want)
	}
}

func TestTextLinksWriter(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	setup := w.begin(t)
	for _, project := range []string{"TWO", "TRE"} {
		createReferenceProject(t, setup, project)
		createReferenceIssue(t, setup, project+"-1", project)
	}
	w.commit(t, setup)
	at := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	stamped := fmt.Sprintf(" %d %[1]d", w.events[0])

	t.Run("comment", func(t *testing.T) {
		tx := w.begin(t)
		comment := createReferenceComment(t, tx, "LNK-1")
		saveComment(t, tx, comment, "First LNK-1 and TWO-1.\n\nThen TWO-1.", at)
		requireTextLinks(t, tx, "after the first save", "comment", comment,
			"b1 mentions issue LNK-1 - -", "b1 mentions issue TWO-1 - -", "b2 mentions issue TWO-1 - -")
		stampLinks(t, tx, "comment", comment, w.events[0])
		saveComment(t, tx, comment, "First LNK-1 and TRE-1.\n\nThen TWO-1.", at.Add(time.Hour))
		requireTextLinks(t, tx, "after an edit", "comment", comment,
			"b1 mentions issue LNK-1"+stamped, "b1 mentions issue TRE-1 - -", "b2 mentions issue TWO-1"+stamped)
		stampLinks(t, tx, "comment", comment, w.events[2])
		requireTextLinks(t, tx, "after a late publication", "comment", comment,
			"b1 mentions issue LNK-1"+stamped, fmt.Sprintf("b1 mentions issue TRE-1 %d 77", w.events[2]), "b2 mentions issue TWO-1"+stamped)
		requireHeldTargets(t, tx, "comment", comment, "issue LNK-1", "issue TRE-1", "issue TWO-1")
		saveComment(t, tx, comment, "Nothing.", at.Add(2*time.Hour))
		requireTextLinks(t, tx, "after an edit without links", "comment", comment)
	})

	t.Run("a question holds the links of its options apart from its own", func(t *testing.T) {
		tx := w.begin(t)
		const question = "Is LNK-1 done?"
		ask := insertAsk(t, tx, "LNK-1", question, model.AskOption{Label: "Yes", Description: "As TWO-1 says."}, model.AskOption{Label: "No"})
		for index := range 2 {
			indexAskPartsAt(t, tx, ask, index)
			saveWholeText(t, tx, "ask", ask.ID, question, &at)
		}
		requireTextLinks(t, tx, "after two saves", "ask", ask.ID, "b1 mentions issue LNK-1 - -", "b2 mentions issue TWO-1 - -")
		requireHeldTargets(t, tx, "ask", ask.ID, "issue LNK-1")
	})

	t.Run("the first index of the blocks takes over the links of the whole text", func(t *testing.T) {
		tx := w.begin(t)
		comment := createReferenceComment(t, tx, "LNK-1")
		earlier := at.Add(-time.Hour)
		const body = "First LNK-1.\n\nThen LNK-1 and TWO-1."
		saveWholeText(t, tx, "comment", comment, "LNK-1", &earlier)
		stampLinks(t, tx, "comment", comment, w.events[0])
		requireTextLinks(t, tx, "before the index", "comment", comment, " mentions issue LNK-1"+stamped)
		saveComment(t, tx, comment, body, at)
		requireTextLinks(t, tx, "after the index", "comment", comment,
			"b1 mentions issue LNK-1"+stamped, "b2 mentions issue LNK-1"+stamped, "b2 mentions issue TWO-1 - -")
		times := linesIn(t, tx, `select to_id || ' ' || extract(epoch from created_at - $2::timestamptz)::int from text_links where from_id = $1::uuid order by 1`, comment, at)
		if want := []string{"LNK-1 -3600", "LNK-1 -3600", "TWO-1 0"}; !slices.Equal(times, want) {
			t.Errorf("the links stand since %q, want %q", times, want)
		}
	})

	t.Run("a save builds a text that an older server left open", func(t *testing.T) {
		tx := w.begin(t)
		comment := createReferenceComment(t, tx, "LNK-1")
		saveComment(t, tx, comment, "First LNK-1 and TWO-1.", at)
		w.exec(t, tx, writesAsACopy)
		w.exec(t, tx, `delete from text_links where from_id = $1`, comment)
		w.exec(t, tx, `select set_config('dispatch.copy_mirrors', '', true)`)
		w.exec(t, tx, `delete from comment_block_refs where comment_id = $1`, comment)
		w.exec(t, tx, `delete from refs where from_id = $1::text`, comment)
		w.exec(t, tx, `select set_config('dispatch.table_copies_spent', '501', true)`)
		for _, target := range []string{"LNK-1", "TWO-1"} {
			w.exec(t, tx, `insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, created_at) values ($1, 'b1', 'n', 'issue', $2, $3)`, comment, target, at)
			w.exec(t, tx, `insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', $1, 'issue', $2)`, comment, target)
		}
		w.exec(t, tx, `set constraints all immediate`)
		if open := linesIn(t, tx, `select why from table_copy_open where copy = 'text_links' and id = $1`, comment); !slices.Equal(open, []string{"to_build"}) {
			t.Fatalf("the older server left the marks %q, want to_build", open)
		}
		w.exec(t, tx, `set constraints all deferred`)
		saveComment(t, tx, comment, "First TWO-1 and TRE-1.", at.Add(time.Hour))
		if got, want := linesIn(t, tx, `select block_id || ' ' || to_id from text_links where from_id = $1::uuid order by 1`, comment), []string{"b1 TRE-1", "b1 TWO-1"}; !slices.Equal(got, want) {
			t.Errorf("the save left the links %q, want %q", got, want)
		}
		if open := linesIn(t, tx, `select why from table_copy_open where copy = 'text_links' and id = $1`, comment); len(open) > 0 {
			t.Errorf("the save left the text open: %q", open)
		}
	})
}

func TestTextLinksWriterOfADocument(t *testing.T) {
	t.Parallel()
	document := newParentDocument(t, parentDatabase(t), "WRITER", "spec")
	require := func(when string, want ...string) {
		t.Helper()
		got := linesIn(t, document.database.Pool, `
			select concat_ws(' ', block_id, kind, to_id, coalesce(created_version::text, '-'), coalesce(source_seq::text, '-'), coalesce(source_event::text, '-'))
			from text_links where from_id = $1::uuid`, document.artifact)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s, text_links holds %q, want %q", when, got, want)
		}
		document.inTransaction(t, "compare the document", func(_ context.Context, tx pgx.Tx) error {
			requireBothAlike(t, tx, when, "artifact", document.artifact)
			if missing := linesIn(t, tx, `
				select l.block_id || ' ' || l.to_id from text_links l join artifacts a on a.id = l.from_id
				where l.from_id = $1::uuid and l.block_id <> '' and l.source_seq is not null and not exists (
					select from graph_edges e where e.from_kind = 'block' and e.from_id = a.ref_key || '#' || l.block_id and e.kind = l.kind and e.to_kind = l.to_kind and e.to_id = l.to_id)
				order by 1`, document.artifact); len(missing) > 0 {
				t.Errorf("%s, the graph does not state the links %q", when, missing)
			}
			return nil
		})
	}
	one := document.writeBatched(t, 1, citingPart("a", "paragraph", "CORE-2"), citingPart("b", "paragraph", "CORE-2"), citingPart("c", "requirement", "CORE-3"))
	first := fmt.Sprintf("%d %[1]d", one.record.event)
	require("before a pass indexes its blocks", " mentions CORE-2 - "+first, " mentions CORE-3 - "+first)
	one.index(t, 100, 0)
	require("after the first index", "a mentions CORE-2 1 "+first, "b mentions CORE-2 1 "+first, "c mentions CORE-3 1 "+first)

	two := document.writeBatched(t, 2, citingPart("a", "paragraph", "CORE-2"), citingPart("c", "requirement", "CORE-3"),
		citingPart("d", "paragraph", "CORE-4"), citingPart("e", "paragraph", "CORE-3"))
	second := fmt.Sprintf("%d %[1]d", two.record.event)
	require("after a version whose blocks wait for a pass",
		" mentions CORE-4 - "+second, "a mentions CORE-2 1 "+first, "b mentions CORE-2 1 "+first, "c mentions CORE-3 1 "+first)
	published := two.lastBatch(t, two.prepare(t))
	require("after the late index", "a mentions CORE-2 1 "+first, "c mentions CORE-3 1 "+first,
		"d mentions CORE-4 2 "+second, fmt.Sprintf("e mentions CORE-3 2 %d %d", published, two.record.event))

	document.inTransaction(t, "forget the document", func(ctx context.Context, tx pgx.Tx) error { return ForgetDocument(ctx, tx, document.artifact) })
	require("after the document is removed")
}
