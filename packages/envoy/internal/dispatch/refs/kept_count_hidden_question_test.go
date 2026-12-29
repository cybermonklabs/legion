package refs

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// linkToTheHiddenQuestion is the request of bob, who does not see KR: a comment on SEEN-1 that names KR's question by the
// address that he typed.
func linkToTheHiddenQuestion(t *testing.T, f *keptRequestFixture) error {
	t.Helper()
	request := storetest.Request(t, f.database)
	ctx := store.WithViewer(t.Context(), store.Viewer{Sees: []string{"SEEN"}, Person: "bob", Open: true})
	return pgx.BeginFunc(ctx, request.Pool, func(tx pgx.Tx) error {
		var seen int
		if err := tx.QueryRow(ctx, `select count(*) from asks where id = $1::uuid`, f.ask).Scan(&seen); err != nil || seen != 0 {
			t.Fatalf("the writer sees the question he links to in %d rows (%v), want none", seen, err)
		}
		comment, body, origins := uuid.NewString(), "The answer to dispatch://KR-1/ask/"+f.ask+" decides this.", text.Origins{}
		if _, err := tx.Exec(ctx, `insert into comments (id, issue_key, author, body)
			values ($1::uuid, 'SEEN-1', '{"kind":"user","id":"bob"}', $2)`, comment, body); err != nil {
			return err
		}
		located := text.ExtractAt(body, origins)
		if _, err := IndexItem(ctx, tx, ItemComment, comment, body, origins, time.Now(), located, nil); err != nil {
			return err
		}
		_, err := replaceRefs(ctx, tx, string(ItemComment), comment, text.Refs(located), nil, true)
		return err
	})
}

func TestALinkFromAWriterWhoDoesNotSeeTheQuestionRaisesItsKeptCount(t *testing.T) {
	t.Parallel()
	open := func(t *testing.T, change string) *keptRequestFixture {
		t.Helper()
		f := newKeptRequestFixture(t)
		for _, statement := range []string{
			`insert into projects (key, name, default_assignee) values ('SEEN', 'Seen by the writer', 'alice@d.example')`,
			`insert into issues (key, project_key, number, title, created_by, rank) values ('SEEN-1', 'SEEN', 1, 'Source', '{"kind":"user","id":"alice"}', 'a')`,
			`update projects set visibility = 'private', owner = 'alice' where key = 'KR'`,
			change,
		} {
			if _, err := f.database.Pool.Exec(f.ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		return f
	}
	reads := func(t *testing.T, f *keptRequestFixture, tx pgx.Tx) int {
		t.Helper()
		f.viewer(tx, keptAlice.ID, "KR,SEEN", "true")
		return f.read(tx, keptAlice, []string{f.ask})[f.ask]
	}

	t.Run("the marks are the owner's", func(t *testing.T) {
		f := open(t, `select`)
		f.settle()
		if got := reads(t, f, f.begin()); got != 1 {
			t.Fatalf("a reader of the question counts %d before the link, want 1", got)
		}
		kept := f.begin()
		f.poison(kept, 99)
		if got := reads(t, f, kept); got != 99 {
			t.Fatalf("a reader of the question counts %d where the kept count is 99, so the kept count is not what she reads", got)
		}
		if err := kept.Rollback(f.ctx); err != nil {
			t.Fatal(err)
		}
		if err := linkToTheHiddenQuestion(t, f); err != nil {
			t.Fatalf("link to the hidden question: %v", err)
		}
		if got := reads(t, f, f.begin()); got != 2 {
			t.Errorf("a reader of the question counts %d after the link, want 2", got)
		}
		unmarked := f.begin()
		if _, err := unmarked.Exec(f.ctx, `set local dispatch.backlink_counts_worker = on; delete from backlink_marks; delete from backlink_pending`); err != nil {
			t.Fatal(err)
		}
		if got := reads(t, f, unmarked); got != 1 {
			t.Errorf("control, without the marks of the link: a reader of the question counts %d, want the kept 1", got)
		}
		if err := unmarked.Rollback(f.ctx); err != nil {
			t.Fatal(err)
		}
		f.settle()
		if got := reads(t, f, f.begin()); got != 2 {
			t.Errorf("a reader of the question counts %d after the recount, want 2", got)
		}
	})

	t.Run("control, the marks are the writer's", func(t *testing.T) {
		f := open(t, `do $$
			declare marking regprocedure;
			begin
				for marking in select p.oid from pg_proc p where p.pronamespace = 'public'::regnamespace and p.proname like 'backlink\_mark\_%' loop
					execute format('alter function %s security invoker', marking);
					execute format('grant execute on function %s to dispatch_app', marking);
				end loop;
			end $$`)
		if err := linkToTheHiddenQuestion(t, f); !store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Errorf("the link answers %v, want a refusal of its mark", err)
		}
		if got := reads(t, f, f.begin()); got != 1 {
			t.Errorf("a reader of the question counts %d after the refused link, want 1", got)
		}
	})
}
