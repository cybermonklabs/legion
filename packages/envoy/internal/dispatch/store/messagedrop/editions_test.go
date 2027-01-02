//go:build testhooks

package messagedrop_test

import (
	"log/slog"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/tablecopytest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
)

const editionsOfReworded = `select coalesce(string_agg(edition::text, E'\n' order by edition.comment_id, edition.place), '') from text_editions edition
	where edition.comment_id in (select post.id from comments post join post_body_history earlier on earlier.comment_id = post.id where post.moved)`

func TestTheEarlierWordingsOfAMessageKeepTheirEditions(t *testing.T) {
	t.Parallel()
	database := released(t, "release_one_rows.sql")
	quiet := slog.New(slog.DiscardHandler)
	steps := tablecopytest.Of(t, database.Pool, refs.TextEditionsCopy, func() tablecopytest.Job {
		return database.NewTableCopyJob(refs.TextEditionsCopy, &refs.TextEditions{}, quiet, clock.Real(), 0)
	})
	copyAndCompare := func(when string) {
		t.Helper()
		run(t, database, `update table_copies set compared_at = null, place = place - 'compare_ended_at' where copy = $1`, refs.TextEditionsCopy)
		if err := steps.Run(testwait.Context(t)); err != nil {
			t.Fatalf("copy the editions %s: %v", when, err)
		}
		if !read[bool](t, database, `select copied_at is not null and compared_at is not null from table_copies where copy = $1`, refs.TextEditionsCopy) {
			t.Errorf("%s the copy of the editions has not ended with both places equal", when)
		}
	}
	owed, err := refs.OwedItemBlocks(t.Context(), database.Pool, 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range owed {
		if _, err := refs.IndexOwedItemBlocks(t.Context(), database.Pool.Begin, item, text.NewOrigins("https://dispatch.example")); err != nil {
			t.Fatalf("index the parts of the %s %s: %v", item.Kind, item.ID, err)
		}
	}
	copyAndCompare("before the migration")
	reworded := read[int](t, database, `select count(distinct message.id) from messages message join post_body_history earlier on earlier.comment_id = message.id`)
	kept := read[int](t, database, `select count(distinct comment_id) from text_editions where words_in = 'here' and comment_id in (select id from messages)`)
	if reworded == 0 || kept != reworded {
		t.Fatalf("the editions keep the earlier words of %d old messages, want all %d that were reworded, and some", kept, reworded)
	}
	before := read[string](t, database, editionsOfReworded)

	if err := database.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	drop(t, database)
	if read[bool](t, database, tablesStand) {
		t.Fatal("the message tables still stand")
	}
	if after := read[string](t, database, editionsOfReworded); after != before {
		t.Errorf("the editions of the reworded messages are now\n%s\nwant as before\n%s", after, before)
	}
	copyAndCompare("once the tables are gone")
}
