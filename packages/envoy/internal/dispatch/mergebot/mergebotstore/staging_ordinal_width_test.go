package mergebotstore_test

import (
	"strconv"
	"testing"
)

func TestStagingRecoveryOrdinalsOutgrowInt32(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		insert string
		read   string
	}{
		{
			"push",
			`insert into merge_bot_staging_pushes(repo,staging,n,ref,reason) values($1,$2,$3,$4,'first')`,
			`select n from merge_bot_staging_pushes where repo=$1 and staging=$2`,
		},
		{
			"cancellation",
			`insert into merge_bot_staging_cancels(repo,staging,n,run,work) values($1,$2,$3,101,$4)`,
			`select n from merge_bot_staging_cancels where repo=$1 and staging=$2`,
		},
	} {
		for _, ordinal := range []int64{1, 2147483648} {
			t.Run(row.name+"/"+strconv.FormatInt(ordinal, 10), func(t *testing.T) {
				t.Parallel()
				_, p, staging := builtStaging(t)
				ref := "automation/merge-bot/" + staging.ID.String() + "/" + strconv.FormatInt(ordinal, 10)
				if _, err := p.Exec(t.Context(), row.insert, staging.Repo, staging.ID, ordinal, ref); err != nil {
					t.Fatalf("record %s ordinal %d: %v", row.name, ordinal, err)
				}
				var got int64
				if err := p.QueryRow(t.Context(), row.read, staging.Repo, staging.ID).Scan(&got); err != nil || got != ordinal {
					t.Fatalf("%s ordinal = %d, want %d: %v", row.name, got, ordinal, err)
				}
			})
		}
	}
}
