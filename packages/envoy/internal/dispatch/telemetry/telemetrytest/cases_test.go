package telemetrytest

import "testing"

// topLevelSelect finds the query's own SELECT, past a WITH clause, and not one in a subquery, a
// string, a quoted name or a comment.
func TestTopLevelSelectFindsTheQuerysOwnSelect(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		query string
		want  int
	}{
		{"SELECT 1", 0},
		{"WITH (SELECT 1) AS x\nselect x", 21},
		{"WITH 'SELECT' AS x SELECT x", 19},
		{"WITH `SELECT` AS x SELECT x", 19},
		{"-- SELECT\nSELECT 1", 10},
		{"/* SELECT */ SELECT 1", 13},
		{"WITH selection AS x SELECT x", 20},
		{"WITH 'it\\'s' AS x SELECT x", 18},
		{"INSERT INTO t VALUES (1)", -1},
	} {
		if got := topLevelSelect(row.query); got != row.want {
			t.Errorf("topLevelSelect(%q) = %d, want %d", row.query, got, row.want)
		}
	}
}
