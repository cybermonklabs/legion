package upkeep_test

import "testing"

func noteVectorWrites(t *testing.T, f *fixture) {
	t.Helper()
	exec(t, f.Pool, `create table noted_vector_writes (item text not null)`)
	exec(t, f.Pool, `create function note_vector_write() returns trigger language plpgsql as $$
		begin insert into public.noted_vector_writes values (new.kind || '/' || new.id); return null; end $$`)
	exec(t, f.Pool, `create trigger note_vector_write after insert or update on embeddings
		for each row execute function note_vector_write()`)
}

func TestASettledIssueWritesItsVectorRowOnlyWhereItDiffers(t *testing.T) {
	for _, c := range []struct {
		name                          string
		triggersStand, drainedBetween bool
		staleRow                      bool
		wantWrites                    int
	}{
		{name: "the kept triggers dropped, the row is current"},
		{name: "the kept triggers dropped, the row names another text", staleRow: true, wantWrites: 1},
		{name: "the kept triggers stand, one batch", triggersStand: true},
		{name: "the kept triggers stand, two batches", triggersStand: true, drainedBetween: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := openFixture(t, !c.triggersStand)
			f.api(t)
			w, _ := f.worker(t)
			must(t, w.Activate(t.Context()))
			issue := f.create(t, "Original title", "The spec.")
			drain(t, w, f)
			original := currentText(t, f, issue.Key)
			saveVector(t, f, issue.Key, original)
			exec(t, f.Pool, `update embeddings set embedded_at = '2026-01-01' where kind = 'issue' and id = $1`, issue.Key)
			drain(t, w, f)
			exec(t, f.Pool, `delete from search_upkeep_enqueues`)

			f.title(t, issue.Key, "A different title")
			b := queuedWrite(t, f, issue.Key)
			if c.drainedBetween {
				drain(t, w, f)
				requireQueue(t, f, issue.Key, currentText(t, f, issue.Key))
			}
			f.title(t, issue.Key, "Original title")
			a := queuedWrite(t, f, issue.Key)
			a.outcome = "satisfied"

			const holdsText = `select count(*) from embeddings where kind = 'issue' and id = $1 and embedding is not null
				and text_snapshot = $2 and content_hash = $3 and embedded_hash = $3 and covers is null and embedded_at = '2026-01-01'`
			if c.staleRow {
				exec(t, f.Pool, `update embeddings set text_snapshot = 'Another text', content_hash = $2 where kind = 'issue' and id = $1`,
					issue.Key, hash("Another text"))
			} else if number(t, f, holdsText, issue.Key, original, hash(original)) != 1 {
				t.Fatal("the vector's row does not hold the text that the issue went back to before the drain, so the case shows nothing")
			}
			const version = `select ctid::text || ' ' || xmin::text from embeddings where kind = 'issue' and id = $1`
			noteVectorWrites(t, f)
			before := textAt(t, f, version, issue.Key)
			drain(t, w, f)
			after := textAt(t, f, version, issue.Key)

			requireAudits(t, f, b, a)
			if n := number(t, f, `select count(*) from embedding_queue where kind = 'issue' and id = $1`, issue.Key); n != 0 {
				t.Errorf("%d queue rows are left, want none: the stored vector is of the final text", n)
			}
			if number(t, f, holdsText, issue.Key, original, hash(original)) != 1 {
				t.Error("the vector's row does not hold the final text and hash beside its first vector")
			}
			if n := number(t, f, `select count(*) from noted_vector_writes where item = 'issue/' || $1`, issue.Key); n != c.wantWrites {
				t.Errorf("the settled issue's vector row was written %d times, want %d", n, c.wantWrites)
			}
			if (before == after) != (c.wantWrites == 0) {
				t.Errorf("the version of the vector's row was %s and is %s, want it kept only where nothing is written", before, after)
			}
		})
	}
}
