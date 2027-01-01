package store

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

const mergeBotTellsFoldVersion = 20270101021704

// TestTheTellsFoldMovesEachTryIntoMergeBotTellsAsUntold writes merge_bot_tell_attempts rows as
// the release of 20261231034229 does, then runs the fold: each try becomes a row of
// merge_bot_tells that leaves its departure or unit member untold, a departure told already keeps
// its tell, and merge_bot_tell_attempts is gone.
func TestTheTellsFoldMovesEachTryIntoMergeBotTellsAsUntold(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openMigratedTestStore(t, migrationBefore(t, mergeBotTellsFoldVersion))
	for _, seed := range []string{
		`insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,verdict,ended_at)
		values('acme/widgets','00000000-0000-7000-8000-000000000001','00000000-0000-7000-8000-000000000001','base','[]','[]','leaves',now())`,
		`insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,verdict,unknown_reason,ended_at)
		values('acme/widgets','00000000-0000-7000-8000-000000000002','00000000-0000-7000-8000-000000000002','base','[{"number":3,"head":"head-3"}]','[]','unknown','unreadable',now())`,
		`insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test) values
		('acme/widgets','00000000-0000-7000-8000-000000000001',1,'head-1','','own_failure',1,'//pkg:test'),
		('acme/widgets','00000000-0000-7000-8000-000000000001',2,'head-2','','own_failure',1,'//pkg:test')`,
		`insert into merge_bot_tells(repo,number,head,staging,comment_id) values('acme/widgets',2,'head-2','00000000-0000-7000-8000-000000000001','github:2')`,
		`insert into merge_bot_tell_attempts(repo,number,head,staging,attempted_at) values
		('acme/widgets',1,'head-1','00000000-0000-7000-8000-000000000001','2026-12-31 20:00:00+00'),
		('acme/widgets',2,'head-2','00000000-0000-7000-8000-000000000001','2026-12-31 20:01:00+00'),
		('acme/widgets',3,'head-3','00000000-0000-7000-8000-000000000002','2026-12-31 20:02:00+00')`,
	} {
		if _, err := db.Pool.Exec(ctx, seed); err != nil {
			t.Fatalf("write the rows of the release before the fold: %v", err)
		}
	}
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var gone bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('public.merge_bot_tell_attempts') is null`).Scan(&gone); err != nil || !gone {
		t.Fatalf("after the fold merge_bot_tell_attempts is gone: %t (%v); want it dropped", gone, err)
	}
	type tell struct {
		Number    int
		Attempted string
		Told      bool
		Comment   string
	}
	rows, err := db.Pool.Query(ctx, `select number,coalesce(to_char(attempted_at at time zone 'UTC','HH24:MI'),''),told_at is not null,coalesce(comment_id,'')
		from merge_bot_tells where repo='acme/widgets' order by number`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[tell])
	if err != nil {
		t.Fatal(err)
	}
	want := []tell{{Number: 1, Attempted: "20:00"}, {Number: 2, Told: true, Comment: "github:2"}, {Number: 3, Attempted: "20:02"}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("after the fold merge_bot_tells holds %+v, want %+v", got, want)
	}
	var firstUntold, secondTold, memberUntold bool
	if err := db.Pool.QueryRow(ctx, `select
		(select told_at is null from merge_bot_staging_left where repo='acme/widgets' and number=1),
		(select told_at is not null from merge_bot_staging_left where repo='acme/widgets' and number=2),
		(select not 3=any(told_members) from merge_bot_stagings where repo='acme/widgets' and id='00000000-0000-7000-8000-000000000002')`).Scan(&firstUntold, &secondTold, &memberUntold); err != nil {
		t.Fatal(err)
	}
	if !firstUntold || !secondTold || !memberUntold {
		t.Fatalf("after the fold #1 is untold: %t, #2 is told: %t, unit member #3 is untold: %t; want each", firstUntold, secondTold, memberUntold)
	}
}
