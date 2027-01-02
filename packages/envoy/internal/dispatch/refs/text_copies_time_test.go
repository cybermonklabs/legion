package refs

import (
	"slices"
	"testing"
	"time"
)

// TestBothTextCopiesShareTheHalfSecondOfACommit saves two questions, whose words text_editions copies, and the links of
// two comments as the release before does, which text_links copies. The first follow ends the time of the commit, and
// the other three copies are left to the jobs.
func TestBothTextCopiesShareTheHalfSecondOfACommit(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	links := linkWorldOn(t, w.database)
	cites := w.read(`insert into comments (issue_key, author, body) select 'EDN-1', '{"kind":"user","id":"alice"}', 'cites' from generate_series(1, 2) returning id::text`)
	links.mustRun(t)
	w.again()
	w.exec(`alter function text_links_follow(text, uuid, boolean) rename to text_links_follow_counted`)
	w.exec(`create function text_links_follow(of_kind text, of_id uuid, of_any_size boolean) returns boolean language plpgsql as $$
		begin perform nextval('follows'), pg_sleep(0.2); return text_links_follow_counted(of_kind, of_id, of_any_size); end $$`)
	follows := w.countFollows(200 * time.Millisecond)(func() {
		w.save(func(s *editionsSave) {
			s.spend("400")
			for _, text := range cites {
				s.exec(`insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', $1, 'issue', 'EDN-1')`, text)
			}
			s.open("Which one?", "a")
			s.open("And which one then?", "b")
		})
	})
	if follows != "1" {
		t.Errorf("the commit followed %s texts of the two tables, want 1", follows)
	}
	marks := w.read(`select concat_ws(' ', why, detail, count(*), count(distinct (copy, id))) from table_copy_open group by why, detail`)
	if !slices.Equal(marks, []string{"to_build commit 3 3"}) {
		t.Errorf("the commit left the marks %q to the jobs, want three of to_build commit", marks)
	}
	w.again()
	w.save(func(s *editionsSave) {
		s.exec(`update table_copies set copied_at = coalesce(copied_at, now()), place = place || jsonb_build_object('compare_ended_at', now()) where copy = $1`, TextLinksCopy)
	})
	links.mustRun(t)
	w.requireEqual("after the job of text_editions")
	links.requireEqual(t, "after the job of text_links")
}
