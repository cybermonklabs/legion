package refs

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestTheMarksOfAnItemStandInBothPlaces lets this release and the one before mark and settle the same
// comment and question, and says which marks each place has.
func TestTheMarksOfAnItemStandInBothPlaces(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	var id string
	var ask *model.Ask
	marks := func(what string, want ...string) {
		t.Helper()
		got := w.read(`
			select kind from refs_forms_owed where id in ($1, $2)
			union all select 'old comment' from comment_block_state where owed_at is not null
			union all select 'old comment_windows' from comment_block_state where windows_owed_at is not null
			union all select 'old ask' from ask_block_state where owed_at is not null
			union all select 'old ask_windows' from ask_block_state where windows_owed_at is not null
			order by 1`, id, ask.ID)
		if !slices.Equal(got, want) {
			t.Errorf("%s: the marks are %q, want %q", what, got, want)
		}
	}
	window := func(kind ItemKind, item string) {
		t.Helper()
		w.save(func(s *editionsSave) {
			if written, err := WriteItemWindows(t.Context(), s.tx, kind, item); err != nil || !written {
				t.Fatalf("write the windows of %s %s: %v, %v", kind, item, written, err)
			}
		})
	}
	w.writes = true
	w.save(func(s *editionsSave) { id = s.post("A\n\nB"); s.index(id); ask = s.open("Which?", "yes") })
	marks("this release saves both", "ask_windows", "comment_windows", "old ask_windows", "old comment_windows")
	window(ItemComment, id)
	window(ItemAsk, ask.ID)
	marks("this release writes their windows")
	w.save(func(s *editionsSave) { s.reword(id, "A\n\nB") })
	marks("this release saves the same words again", "comment_windows", "old comment_windows")
	window(ItemComment, id)
	w.writes = false
	w.save(func(s *editionsSave) {
		s.reword(id, "A\n\nC")
		s.index(id)
		s.rewordAsk(ask, "Which one?", "yes")
	})
	marks("the release before saves both", "ask_windows", "comment_windows", "old ask_windows", "old comment_windows")
	w.exec(`update comment_block_state set windows_owed_at = null`)
	w.exec(`update ask_block_state set windows_owed_at = null`)
	marks("the release before writes their windows")
	w.exec(`update comments set body = 'D' where id = $1`, id)
	w.exec(`update asks set question = 'Which two?' where id = $1`, ask.ID)
	marks("a statement changes their words", "ask", "ask_windows", "comment", "comment_windows", "old ask", "old ask_windows", "old comment", "old comment_windows")
	w.writes = true
	for _, item := range []struct {
		kind ItemKind
		id   string
	}{{ItemComment, id}, {ItemAsk, ask.ID}} {
		w.save(func(s *editionsSave) {
			if owed, err := IndexItemIfOwed(t.Context(), s.tx, item.kind, item.id, testOrigins); err != nil || !owed {
				t.Fatalf("index %s %s: %v, %v", item.kind, item.id, owed, err)
			}
		})
	}
	marks("this release indexes them", "ask_windows", "comment_windows", "old ask_windows", "old comment_windows")
	w.requireEqual("after all of it")
}
