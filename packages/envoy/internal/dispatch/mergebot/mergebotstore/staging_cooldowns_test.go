package mergebotstore

import (
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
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

// Rule 10, case 9 of the review of d132bf00: each recorded group reads the wait of every open pull
// request (stagingMemberCooldownsQuery), which walks every ended staging of the repository without
// an index: 18 s for 1,200 open pull requests at 5,000 stagings, and 16 ms at 20,000 with a GIN
// index on members. The read takes that index, and does not once it is dropped.
func TestTheMemberWaitReadUsesTheMembersIndex(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	if _, err := pool.Exec(t.Context(), `insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,verdict,ended_at) select 'acme/widgets',gen_random_uuid(),gen_random_uuid(),'old',jsonb_build_array(jsonb_build_object('number',n,'head','other-'||n),jsonb_build_object('number',n+1,'head','other-'||(n+1))),'[]','stalled',now()-interval '2 days'+n*interval '1 second' from generate_series(100,20099)n`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `analyze merge_bot_stagings`); err != nil {
		t.Fatal(err)
	}
	explain := func(q stagingQuerier) string {
		rows, err := q.Query(t.Context(), "explain "+stagingMemberCooldownsQuery, "acme/widgets", []int{1, 2, 500}, []string{"one", "two", "other-500"})
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || len(lines) == 0 {
			t.Fatalf("no plan of the wait read: %v", err)
		}
		return strings.Join(lines, "\n")
	}
	if plan := explain(pool); !strings.Contains(plan, "merge_bot_stagings_members") {
		t.Fatalf("the wait read does not use the index on members:\n%s", plan)
	}
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if _, err := tx.Exec(t.Context(), `drop index merge_bot_stagings_members`); err != nil {
		t.Fatal(err)
	}
	if plan := explain(tx); strings.Contains(plan, "merge_bot_stagings_members") {
		t.Fatalf("control: with the index dropped the plan still names it:\n%s", plan)
	}
}
