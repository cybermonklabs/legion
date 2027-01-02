package refstest

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/graphedges"
)

// NameEdgesOnce makes graph_edges answer each link by the name that stays: needs for a blocked_by
// and a depends_on, part_of for a child_of and an attached_to.
func NameEdgesOnce(t testing.TB, database *store.Store) {
	t.Helper()
	arms := graphedges.Arms(t, database.Pool)
	for old, name := range map[string]string{"blocked_by": "needs", "depends_on": "needs", "child_of": "part_of", "attached_to": "part_of"} {
		arm := graphEdgesArm(t, arms, `'`+old+`'::text AS kind`)
		arms[arm].Text = strings.Replace(arms[arm].Text, `'`+old+`'::text AS kind`, `'`+name+`'::text AS kind`, 1)
	}
	graphedges.Restate(t, database.Pool, arms)
}

// LinkRepliesDirectly makes graph_edges answer one link of a reply to a comment, a replies_to at
// the comment it answers, in place of one at the head of its thread and an answers beside it.
func LinkRepliesDirectly(t testing.TB, database *store.Store) {
	t.Helper()
	arms := graphedges.Arms(t, database.Pool)
	head := &arms[graphEdgesArm(t, arms, `comments.reply_to::text AS to_id`)]
	head.Text = strings.ReplaceAll(head.Text, `comments.reply_to`, `COALESCE(comments.answers, comments.reply_to)`)
	head.Text = strings.Replace(head.Text, `COALESCE(comments.answers, comments.reply_to)::text`, `(COALESCE(comments.answers, comments.reply_to))::text`, 1)
	answers := graphEdgesArm(t, arms, `'answers'::text AS kind`)
	graphedges.Restate(t, database.Pool, slices.Delete(arms, answers, answers+1))
}

func graphEdgesArm(t testing.TB, arms []graphedges.Arm, text string) int {
	t.Helper()
	found := -1
	for index, arm := range arms {
		if !strings.Contains(arm.Text, text) {
			continue
		}
		if found >= 0 {
			t.Fatalf("two arms of graph_edges hold %q:\n%s\n%s", text, arms[found].Text, arm.Text)
		}
		found = index
	}
	if found < 0 {
		t.Fatalf("no arm of graph_edges holds %q:\n%s", text, graphedges.Select(arms))
	}
	return found
}
