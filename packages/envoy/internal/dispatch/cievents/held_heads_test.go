package cievents_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestNoLateCompletionCountsForALaterAttempt(t *testing.T) {
	t.Parallel()
	const repo = "octo-org/widgets"
	for _, row := range cieventstest.LateCompletions(repo) {
		t.Run(row.Name+"/"+string(row.State), func(t *testing.T) {
			t.Parallel()
			pool := storetest.Open(t).Pool
			if _, err := pool.Exec(t.Context(), `insert into pull_request_heads (repo, number, head_sha, state) values ($1, $2, $3, 'open')`, repo, row.Number, row.SHA); err != nil {
				t.Fatal(err)
			}
			writer := cieventstest.New(t, pool)
			writer.Deliver(repo, row.Deliveries...)
			check := func(when string, current bool, needs []int) {
				t.Helper()
				head, err := cievents.StoreReader{Queryer: pool}.Read(t.Context(), repo, row.SHA)
				if err != nil {
					t.Fatal(err)
				}
				if len(head.Suites) != 1 || head.Suites[0].NewestAttempt != 2 {
					t.Fatalf("%s: the record holds the suites %+v, want one with attempt 2", when, head.Suites)
				}
				rows, err := pool.Query(t.Context(), `select need from ci_repair_needs where head_sha = $1 order by need`, row.SHA)
				if err != nil {
					t.Fatal(err)
				}
				due, err := pgx.CollectRows(rows, pgx.RowTo[int])
				if err != nil {
					t.Fatal(err)
				}
				if got := head.Suites[0].Current; got != current || !slices.Equal(due, needs) {
					t.Errorf("%s: the suite reads completed %t with the needs %v, want %t with %v; gaps: %s", when, got, due, current, needs, fmt.Sprint(head.Missing))
				}
			}
			check("before the lost messages", row.Current, row.Needs)
			writer.Deliver(repo, row.Finish...)
			check("with all messages of attempt 2", true, nil)
		})
	}
}
