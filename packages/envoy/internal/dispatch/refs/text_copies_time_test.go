package refs

import (
	"slices"
	"testing"
	"time"
)

// TestBothTextCopiesShareTheHalfSecondOfACommit saves texts that both tables copy. The first follow ends the
// time of the commit, whichever table it is for, so every other text of both tables is left to the jobs.
func TestBothTextCopiesShareTheHalfSecondOfACommit(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	links := linkWorldOn(t, w.database)
	links.mustRun(t)
	w.again()
	w.exec(`alter function text_links_follow(text, uuid, boolean) rename to text_links_follow_counted`)
	w.exec(`create function text_links_follow(of_kind text, of_id uuid, of_any_size boolean) returns boolean language plpgsql as $$
		begin perform nextval('follows'), pg_sleep(0.2); return text_links_follow_counted(of_kind, of_id, of_any_size); end $$`)
	follows := w.countFollows(200 * time.Millisecond)(func(s *editionsSave) {
		s.spend("400")
		s.open("See dispatch://LNK-1.", "a")
		s.index(s.post("See dispatch://LNK-2."))
	})
	if follows != "1" {
		t.Errorf("the commit followed %s texts of the two tables, want 1", follows)
	}
	marks := w.read(`select concat_ws(' ', copy, kind, why, detail) from table_copy_open order by 1`)
	all := []string{"text_editions ask to_build commit", "text_editions comment to_build commit", "text_links ask to_build commit", "text_links comment to_build commit"}
	if left := slices.DeleteFunc(slices.Clone(all), func(mark string) bool { return slices.Contains(marks, mark) }); len(marks) != 3 || len(left) != 1 {
		t.Errorf("the commit left %q to the jobs, want three of %q", marks, all)
	}
	w.again()
	w.save(func(s *editionsSave) {
		s.exec(`update table_copies set copied_at = coalesce(copied_at, now()), place = place || jsonb_build_object('compare_ended_at', now()) where copy = $1`, TextLinksCopy)
	})
	links.mustRun(t)
	w.requireEqual("after the job of text_editions")
	links.requireEqual(t, "after the job of text_links")
}
