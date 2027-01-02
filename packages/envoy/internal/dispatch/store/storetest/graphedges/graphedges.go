// Package graphedges gives a test the selects of the view graph_edges, its arms. The view itself only lists small views,
// its parts, and the arms stand in these. The package imports nothing of Dispatch, so that the tests of the package store
// can use it.
package graphedges

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Database is a pool or a transaction.
type Database interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

const union = "\nUNION ALL\n"

// Arm is one select of the part Part, as pg_get_viewdef prints it.
type Arm struct{ Part, Text string }

// Arms reads every arm, in the order in which graph_edges lists the parts.
func Arms(t testing.TB, database Database) []Arm {
	t.Helper()
	rows, err := database.Query(t.Context(), `
		select listed.part[1], rtrim(pg_get_viewdef(listed.part[1]::regclass, true), ';')
		from regexp_matches(pg_get_viewdef('graph_edges'::regclass, true), '\n   FROM (\w+)', 'g') with ordinality listed (part, place)
		order by listed.place`)
	if err != nil {
		t.Fatalf("read the parts of graph_edges: %v", err)
	}
	var arms []Arm
	var part, text string
	if _, err := pgx.ForEachRow(rows, []any{&part, &text}, func() error {
		for arm := range strings.SplitSeq(text, union) {
			arms = append(arms, Arm{Part: part, Text: arm})
		}
		return nil
	}); err != nil {
		t.Fatalf("read the parts of graph_edges: %v", err)
	}
	if len(arms) == 0 {
		t.Fatal("graph_edges lists no part")
	}
	return arms
}

// Select is one select over all the arms, with the rows of graph_edges.
func Select(arms []Arm) string {
	texts := make([]string, len(arms))
	for index, arm := range arms {
		texts[index] = arm.Text
	}
	return strings.Join(texts, union)
}

// Restate writes each part that arms names again, with the arms that arms gives it.
func Restate(t testing.TB, database Database, arms []Arm) {
	t.Helper()
	parts := map[string][]Arm{}
	for _, arm := range arms {
		parts[arm.Part] = append(parts[arm.Part], arm)
	}
	for part, held := range parts {
		if _, err := database.Exec(t.Context(), "create or replace view "+part+" with (security_invoker = on) as "+Select(held)); err != nil {
			t.Fatalf("restate %s: %v", part, err)
		}
	}
}
