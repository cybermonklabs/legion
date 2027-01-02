package refs

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestATextThatTheReleaseBeforeLeftToTheJobIsBuiltAfterTheMigration(t *testing.T) {
	t.Parallel()
	w := editionsWorldOn(t, storetest.OpenFrom(t, "this tree's runner before the gates of the copies", func(databaseURL string) error {
		ctx := context.Background()
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return err
		}
		defer database.Pool.Close()
		return storetest.MigrateToMovedPostsCopy(ctx, database)
	}))
	var comment, question string
	w.save(func(s *editionsSave) { comment = s.post("A\n\nB"); s.index(comment) })
	w.requireEqual("before a commit without time")
	w.commit(func(s *editionsSave) {
		s.spend("500.5")
		s.reword(comment, "A\n\nC")
		s.index(comment)
		question = s.open("Which one?", "a").ID
	})
	waits := w.read(`select kind || ' ' || why || ' ' || detail from table_copy_open where copy = 'text_editions' order by kind`)
	if want := "ask to_build commit, comment to_build commit"; strings.Join(waits, ", ") != want {
		t.Fatalf("the commit left the marks %q, want %q", waits, want)
	}
	if err := storetest.CopiesCompared(t.Context(), w.database); err != nil {
		t.Fatal(err)
	}
	if err := w.database.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate with two texts that wait: %v", err)
	}
	w.again()
	w.requireEqual("after the job of this release")
	for kind, id := range map[string]string{"comment": comment, "ask": question} {
		if present := w.read(`select number::text from text_editions where `+kind+`_id = $1 and words_in = 'item'`, id); len(present) != 1 {
			t.Errorf("the %s has %d present editions, want 1", kind, len(present))
		}
	}
}
