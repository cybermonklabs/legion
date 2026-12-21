package store

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

// mergeBotRefusalsVersion is the migration that gives each row of the merge journal its refusal's
// kind, when the bot refused it and when its failure went out.
const mergeBotRefusalsVersion = 20261221010251

// The migration reads the kind of each row an earlier release refused from the words that release
// wrote, which three writers wrote, each its own way: GitHub's refusal of the merge as GitHub worded
// it, GitHub's failure of a stack merge after "GitHub failed the stack merge of #N: ", and a merge
// the bot found that is not its own after "merged outside the landing: ". A row no refusal stopped
// keeps no kind, and no row gains a time of refusal or of failure that no release recorded.
func TestMergeBotRefusalsMigrationReadsTheKindOfEachRowAnEarlierReleaseRefused(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openMigratedTestStore(t, migrationBefore(t, mergeBotRefusalsVersion))
	if _, err := db.Pool.Exec(ctx, `insert into merge_bot_merges(repo,action,refused_reason,layers) values
		('acme/widgets','failure_posted','Pull Request is not mergeable','[{"number":1,"head":"head-1","commit":""}]'),
		('acme/widgets','failure_posted','GitHub failed the stack merge of #3: Merge conflict','[{"number":2,"head":"head-2","commit":""},{"number":3,"head":"head-3","commit":""}]'),
		('acme/widgets','failure_posted','merged outside the landing: #4''s merge squash-4 is not one commit on main-1','[{"number":4,"head":"head-4","commit":"squash-4"}]'),
		('acme/widgets','merge','','[{"number":5,"head":"head-5","commit":""}]')`); err != nil {
		t.Fatalf("write the earlier release's rows: %v", err)
	}
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	type row struct {
		Number              int
		Kind                string
		Refused, FailedPost bool
	}
	rows, err := db.Pool.Query(ctx, `select (layers->0->>'number')::integer,refused_kind,refused_at is not null,failure_posted_at is not null
		from merge_bot_merges order by id`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
	if err != nil {
		t.Fatal(err)
	}
	want := []row{{Number: 1, Kind: "github_refused"}, {Number: 2, Kind: "stack_merge_failed"}, {Number: 4, Kind: "merged_outside_landing"}, {Number: 5}}
	if len(got) != len(want) {
		t.Fatalf("after the migration the journal holds %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("after the migration the journal holds %+v, want %+v", got, want)
			break
		}
	}
}
