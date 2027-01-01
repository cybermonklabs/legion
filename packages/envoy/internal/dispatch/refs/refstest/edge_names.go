package refstest

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const graphEdgesArms = "\nUNION ALL\n"

// NameEdgesOnce makes graph_edges answer each link by the name that stays: needs for a blocked_by
// and a depends_on, part_of for a child_of and an attached_to.
func NameEdgesOnce(t testing.TB, database *store.Store) {
	t.Helper()
	restateGraphEdges(t, database, func(arms []string) []string {
		for old, name := range map[string]string{"blocked_by": "needs", "depends_on": "needs", "child_of": "part_of", "attached_to": "part_of"} {
			index := graphEdgesArm(t, arms, `'`+old+`'::text AS kind`)
			arms[index] = strings.Replace(arms[index], `'`+old+`'::text AS kind`, `'`+name+`'::text AS kind`, 1)
		}
		return arms
	})
}

// LinkRepliesDirectly makes graph_edges answer one link of a reply to a comment, a replies_to at
// the comment it answers, in place of one at the head of its thread and an answers beside it.
func LinkRepliesDirectly(t testing.TB, database *store.Store) {
	t.Helper()
	restateGraphEdges(t, database, func(arms []string) []string {
		head := graphEdgesArm(t, arms, `comments.reply_to::text AS to_id`)
		arms[head] = strings.ReplaceAll(arms[head], `comments.reply_to`, `COALESCE(comments.answers, comments.reply_to)`)
		arms[head] = strings.Replace(arms[head], `COALESCE(comments.answers, comments.reply_to)::text`, `(COALESCE(comments.answers, comments.reply_to))::text`, 1)
		answers := graphEdgesArm(t, arms, `'answers'::text AS kind`)
		return append(arms[:answers:answers], arms[answers+1:]...)
	})
}

func graphEdgesArm(t testing.TB, arms []string, text string) int {
	t.Helper()
	found := -1
	for index, arm := range arms {
		if !strings.Contains(arm, text) {
			continue
		}
		if found >= 0 {
			t.Fatalf("two arms of graph_edges hold %q:\n%s\n%s", text, arms[found], arm)
		}
		found = index
	}
	if found < 0 {
		t.Fatalf("no arm of graph_edges holds %q:\n%s", text, strings.Join(arms, graphEdgesArms))
	}
	return found
}

func restateGraphEdges(t testing.TB, database *store.Store, restate func(arms []string) []string) {
	t.Helper()
	var definition string
	if err := database.Pool.QueryRow(context.Background(), `select pg_get_viewdef('graph_edges'::regclass, true)`).Scan(&definition); err != nil {
		t.Fatalf("read the definition of graph_edges: %v", err)
	}
	arms := restate(strings.Split(strings.TrimSuffix(strings.TrimSpace(definition), ";"), graphEdgesArms))
	if _, err := database.Pool.Exec(context.Background(), "create or replace view graph_edges as "+strings.Join(arms, graphEdgesArms)); err != nil {
		t.Fatalf("restate graph_edges: %v", err)
	}
}
