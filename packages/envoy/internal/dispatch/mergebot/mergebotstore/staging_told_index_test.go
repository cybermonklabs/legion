package mergebotstore

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestUntoldReaderUsesSparseMarkersInsteadOfToldHistory(t *testing.T) {
	t.Parallel()
	p := storetest.Open(t).Pool
	parent := uuid.Must(uuid.NewV7())
	statements := []struct {
		sql  string
		args []any
	}{
		{`insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,verdict,ended_at) values('acme/widgets',$1,$1,'base','[]','[]','leaves',now())`, []any{parent}},
		{`insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test) select 'acme/widgets',$1,n,'head-'||n,'','own_failure',1,'//pkg:test' from generate_series(1,1000)n`, []any{parent}},
		{`insert into merge_bot_tells(repo,staging,number,head,comment_id) select repo,staging,number,head,'comment' from merge_bot_staging_left`, nil},
		{`insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,verdict,unknown_reason,ended_at) select 'acme/widgets',gen_random_uuid(),gen_random_uuid(),'base',jsonb_build_array(jsonb_build_object('number',n,'head','unit-'||n)),'[]','unknown','unreadable',now() from generate_series(2000,2999)n`, nil},
		{`insert into merge_bot_tells(repo,staging,number,head,comment_id) select s.repo,s.id,(m->>'number')::int,m->>'head','comment' from merge_bot_stagings s cross join lateral jsonb_array_elements(s.members)m where s.verdict='unknown'`, nil},
		{`insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test) values('acme/widgets',$1,5001,'pending','','conflict',0,'file')`, []any{parent}},
		{`insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,verdict,unknown_reason,ended_at) values('acme/widgets',gen_random_uuid(),gen_random_uuid(),'base','[{"number":6001,"head":"pending-unit"}]','[]','unknown','unreadable',now()),('acme/widgets',gen_random_uuid(),gen_random_uuid(),'base','[{"number":6002,"head":"pending-stall"}]','[]','stalled','worker unavailable',now())`, nil},
		{`analyze merge_bot_stagings`, nil}, {`analyze merge_bot_staging_left`, nil},
	}
	for _, statement := range statements {
		if _, err := p.Exec(t.Context(), statement.sql, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	notices, err := New(p).UntoldLeft(t.Context(), "acme/widgets", 10)
	if err != nil || len(notices) != 3 {
		t.Fatalf("sparse reader enumerated told history or no work: %+v %v", notices, err)
	}
	for _, notice := range notices {
		if notice.Number < 5000 {
			t.Fatalf("told history returned: %+v", notice)
		}
	}
	explain := func(q stagingQuerier) string {
		rows, err := q.Query(t.Context(), "explain "+untoldLeftQuery, "acme/widgets", 10)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || len(lines) == 0 {
			t.Fatalf("no untold query plan: %v", err)
		}
		return strings.Join(lines, "\n")
	}
	tx, err := p.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `drop index merge_bot_staging_left_untold,merge_bot_stagings_untold_members`); err != nil {
		_ = tx.Rollback(t.Context())
		t.Fatal(err)
	}
	without := explain(tx)
	if strings.Contains(without, "merge_bot_staging_left_untold") || strings.Contains(without, "merge_bot_stagings_untold_members") {
		_ = tx.Rollback(t.Context())
		t.Fatal("missing-marker-index control still saw an index")
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	plan := explain(p)
	for _, index := range []string{"merge_bot_staging_left_untold", "merge_bot_stagings_untold_members"} {
		if !strings.Contains(plan, index) {
			t.Fatalf("untold lookup did not use %s: %s", index, plan)
		}
	}
	t.Logf("actual untold marker plan:\n%s", plan)
}
