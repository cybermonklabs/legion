package main

import (
	mrand "math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

var neighbourTestColumns = neighbourColumns{
	"claims":                  {"token": true, "project": true, "issue": true, "tree": true, "session": true, "state": true, "role": true},
	"pending_task_deliveries": {"claim_token": true, "delivered_at": true, "confirmed_at": true},
	"pull_requests":           {"issue": true, "repo": true, "number": true},
	"phases":                  {"issue": true, "role": true},
	"issues":                  {"key": true, "project": true},
}

// TestEachParameterIsDrawnFromTheColumnItsStatementComparesItWith: in Query Insights' normalized
// texts of the daemon's statements, a parameter compared with an aliased or a bare column is that
// column's, one compared with = any() takes an array of its column's values, one inside a
// function's arguments or a select list is drawn by its type, and a limit is a limit.
func TestEachParameterIsDrawnFromTheColumnItsStatementComparesItWith(t *testing.T) {
	text, int8, bool8 := uint32(pgtype.TextOID), uint32(pgtype.Int8OID), uint32(pgtype.BoolOID)
	textArray := uint32(pgtype.TextArrayOID)
	for _, tc := range []struct {
		text string
		oids []uint32
		want []string
	}{
		{"select c.role, c.state from claims c left join pending_task_deliveries d on d.claim_token = c.token where c.project = $1 and c.issue = $2 order by c.token",
			[]uint32{text, text}, []string{"claims.project", "claims.issue"}},
		{"select exists (select $3 from claims where tree = $1 and session = $2 and session <> $4)",
			[]uint32{text, text, text, text}, []string{"claims.tree", "claims.session", "type", "claims.session"}},
		{"select issue, repo, number from pull_requests where issue = any($1)",
			[]uint32{textArray}, []string{"pull_requests.issue[]"}},
		{"select issue, role from phases where issue in (select key from issues where project = $1) order by issue, role",
			[]uint32{text}, []string{"issues.project"}},
		{"select claims.issue from claims join issues on issues.key = claims.issue where issues.project = $1",
			[]uint32{text}, []string{"issues.project"}},
		{"select pg_advisory_xact_lock(hashtext($1))", []uint32{text}, []string{"type"}},
		{"select token from claims where project = $1 limit $2", []uint32{text, int8}, []string{"claims.project", "limit"}},
		{"select token from claims where $1 = project and $2", []uint32{text, bool8}, []string{"claims.project", "type"}},
		{"delete from pending_task_deliveries d where d.claim_token = any($1) and coalesce(d.confirmed_at, $2) >= now()",
			[]uint32{textArray, uint32(pgtype.TimestamptzOID)}, []string{"pending_task_deliveries.claim_token[]", "never"}},
	} {
		params := inferNeighbourParams(tc.text, tc.oids, neighbourTestColumns)
		var got []string
		for _, p := range params {
			switch p.Kind {
			case paramColumn:
				s := p.Table + "." + p.Column
				if p.Array {
					s += "[]"
				}
				got = append(got, s)
			case paramNever:
				got = append(got, p.Kind)
				if at := (neighbourDraw{params: []neighbourParam{p}}).args(mrand.New(mrand.NewPCG(1, 1)))[0].(time.Time); !at.After(time.Now()) {
					t.Errorf("%s\n  draws %s for a null time that means never, want a time to come", tc.text, at)
				}
			default:
				got = append(got, p.Kind)
			}
		}
		want := tc.want
		if !slices.Equal(got, want) {
			t.Errorf("%s\n  draws %v, want %v", tc.text, got, want)
		}
	}
}

// TestACallsParametersOnOneTableComeFromOneRow: two parameters compared with columns of one table
// are drawn from one row of its pool, so a call asks for a pair that exists, as production's calls
// do; a draw skewed by Zipf's law takes the pool's first rows more often than its last.
func TestACallsParametersOnOneTableComeFromOneRow(t *testing.T) {
	pool := neighbourPool{columns: []string{"issue", "project"}}
	for i := range 100 {
		pool.rows = append(pool.rows, []any{"I-" + string(rune('a'+i%26)) + string(rune('a'+i/26)), "P-" + string(rune('a'+i%26)) + string(rune('a'+i/26))})
	}
	params := inferNeighbourParams("select token from claims c where c.project = $1 and c.issue = $2", []uint32{pgtype.TextOID, pgtype.TextOID}, neighbourTestColumns)
	params[0].Table, params[1].Table = "claims", "claims"
	d := neighbourDraw{params: params, pools: map[string]neighbourPool{"claims": pool}}
	r := mrand.New(mrand.NewPCG(1, 2))
	for range 200 {
		args := d.args(r)
		project, issue := args[0].(string), args[1].(string)
		if project[2:] != issue[2:] {
			t.Fatalf("one call drew project %s and issue %s, of two rows", project, issue)
		}
	}
	list := neighbourDraw{params: []neighbourParam{{Kind: paramColumn, Table: "claims", Column: "issue", Array: true}}, pools: d.pools, list: len(pool.rows)}
	if values := list.args(r)[0].([]string); len(slices.Compact(slices.Sorted(slices.Values(values)))) != len(pool.rows) {
		t.Errorf("a list as long as its pool names %d of its %d rows, want each once: a statement reads a row named twice once", len(slices.Compact(slices.Sorted(slices.Values(values)))), len(pool.rows))
	}
	skewed := pool
	skewed.skewed(1)
	d.pools["claims"] = skewed
	first, last := 0, 0
	for range 2000 {
		switch d.row(r, skewed)[0] {
		case pool.rows[0][0]:
			first++
		case pool.rows[99][0]:
			last++
		}
	}
	if first <= 10*max(last, 1) {
		t.Errorf("a draw of skew 1 took the first row %d times and the last %d, want the first far more often", first, last)
	}
}
