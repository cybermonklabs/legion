package store

import (
	"context"
	"testing"
)

func TestMeaningVectorReembedMovesExistingVectorToNamedPartition(t *testing.T) {
	t.Parallel()
	db := openProjectMoveTestStore(t)
	ctx := context.Background()
	execFixture(t, ctx, db, "create destination", `insert into projects(key,name,default_assignee) values ('MVTO','Destination','alice@example.test')`)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "store the first vector", storedVectors("issue", "0.25", "first", "LABL-1"))
	execFixture(t, ctx, db, "move owner", `update issues set project_key='MVTO' where key='LABL-1'`)
	execFixture(t, ctx, db, "re-embed after move", storedVectors("issue", "0.5", "second", "LABL-1"))
	require := func(stage, want string) {
		t.Helper()
		var held string
		if err := db.Pool.QueryRow(ctx, `select coalesce(string_agg(concat_ws(' ', project_key, model, (embedding::real[])[1], case when `+ownerInPartition+` then 'shown' else 'hidden' end), ', ' order by project_key), 'none')
			from meaning_vectors where kind='issue' and id='LABL-1'`).Scan(&held); err != nil {
			t.Fatal(err)
		}
		if held != want {
			t.Errorf("%s the vectors are %s, want %s", stage, held, want)
		}
	}
	require("before repair", "LABL first 0.25 hidden, MVTO second 0.5 shown")
	if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil {
		t.Fatal(err)
	}
	require("after repair", "MVTO second 0.5 shown")
}
