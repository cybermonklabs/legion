package mergebotstore

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestInfrastructureCooldownIsKeyedAndResetsAfterOtherEndings(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	id := uuid.Must(uuid.NewV7())
	if _, err := pool.Exec(t.Context(), `insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,verdict,cooldown_count,ended_at) select 'acme/widgets',gen_random_uuid(),gen_random_uuid(),'old',jsonb_build_array(jsonb_build_object('number',n,'head','other-'||n)),'[]','stalled',4,now()-interval '2 days' from generate_series(100,1099)n`); err != nil {
		t.Fatal(err)
	}
	var ended time.Time
	if err := pool.QueryRow(t.Context(), `insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,verdict,cooldown_count,ended_at) values('acme/widgets',$1,$1,'base','[{"number":1,"head":"one"}]','[]','stalled',2,now()-interval '1 minute') returning ended_at`, id).Scan(&ended); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `analyze merge_bot_stagings`); err != nil {
		t.Fatal(err)
	}
	s := New(pool)
	members := []mergebot.Member{{Number: 1, Head: "one"}}
	cooldowns, err := s.StagingMemberCooldowns(t.Context(), "acme/widgets", members)
	if cooldown := cooldowns[1]; err != nil || !cooldown.Active || cooldown.Until.Sub(ended) != 30*time.Minute {
		t.Fatalf("database cooldown = %+v %v; want 30 minutes from the member's one such ending, whatever count the ending stored", cooldowns, err)
	}
	h, err := s.StagingHold(t.Context(), "acme/widgets", members)
	if err != nil || h.Count != 0 {
		t.Fatalf("infrastructure outcome remained an unknown hold: %+v %v", h, err)
	}
	changed, err := s.StagingMemberCooldowns(t.Context(), "acme/widgets", []mergebot.Member{{Number: 1, Head: "new"}})
	if err != nil || changed[1].Active {
		t.Fatal(changed, err)
	}
	explain := func(q stagingQuerier) string {
		rows, err := q.Query(t.Context(), "explain "+stagingCooldownCountQuery, "acme/widgets", []int{1}, []string{"one"})
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || len(lines) == 0 {
			t.Fatalf("no cooldown plan: %v", err)
		}
		return strings.Join(lines, "\n")
	}
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `drop index merge_bot_stagings_cooldown`); err != nil {
		_ = tx.Rollback(t.Context())
		t.Fatal(err)
	}
	if strings.Contains(explain(tx), "merge_bot_stagings_cooldown") {
		_ = tx.Rollback(t.Context())
		t.Fatal("missing-index control still saw cooldown index")
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if plan := explain(pool); !strings.Contains(plan, "merge_bot_stagings_cooldown") {
		t.Fatalf("cooldown lookup did not use its keyed index: %s", plan)
	}
	next := uuid.Must(uuid.NewV7())
	if _, err := pool.Exec(t.Context(), `insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,verdict,ended_at) values('acme/widgets',$1,$1,'base','[{"number":1,"head":"one"}]','[]','passed',now())`, next); err != nil {
		t.Fatal(err)
	}
	reset, err := s.StagingMemberCooldowns(t.Context(), "acme/widgets", members)
	if err != nil || reset[1].Active || !reset[1].Until.IsZero() {
		t.Fatalf("a success did not clear cooldown authority: %+v %v", reset, err)
	}
}
