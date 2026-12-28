package outbox

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestZZPlan(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	run := func(sql string) {
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	run(`set statement_timeout = 0`)
	add := func(state string, count int) {
		run(fmt.Sprintf(`insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, state, next_attempt_at, created_at, settled_at)
			select 'message', gen_random_uuid(), 'session:' || n %% 500, 1, 'session:' || n %% 500, 'direct', 'steer', gen_random_uuid()::text, '%s', case when '%s' = 'pending' then now() + interval '30 seconds' end, now() - make_interval(secs => n %% 80000), now() from generate_series(1, %d) n`, state, state, count))
	}
	add("sent", 1000000)
	for _, load := range []int{0, 1000, 99000} {
		if load > 0 {
			add("pending", load)
		}
		run(`vacuum analyze delivery_intents`)
		for range 2 {
			rows, err := conn.Query(ctx, `explain (analyze, buffers) `+readOldestUnsentSQL)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var line string
				if err := rows.Scan(&line); err != nil {
					t.Fatal(err)
				}
				fmt.Fprintf(os.Stderr, "PLAN +%d | %s\n", load, line)
			}
			rows.Close()
		}
	}
}
