//go:build testhooks

package search_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// If this test fails because it is brittle, delete it.
func TestMeaningVectorIndexPassBuildsAfterPartitionListFailure(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('VECT', 'Vector', 'alice')`); err != nil {
		t.Fatal(err)
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update meaning_vectors_fill set done=true, paused=false, backup_ref='test backup'`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `create or replace function public.meaning_vectors_partition_name(p_key text) returns text
		language plpgsql strict as $$
		begin
		  if current_query() like '%select p.key, public.meaning_vectors_partition_name(p.key)%' then
		    raise exception 'controlled partition list failure';
		  end if;
		  return 'meaning_vectors_p_' || pg_catalog.lower(p_key);
		end $$`); err != nil {
		t.Fatal(err)
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err == nil || !strings.Contains(err.Error(), "controlled partition list failure") {
		t.Fatalf("control: partition maintenance error = %v", err)
	}
	api.RunMeaningVectorIndexPassForTest(ctx, database, store.GraphBuildBudget{})
	for _, kind := range store.MeaningGraphKinds {
		name := store.MeaningGraphName("meaning_vectors_p_vect", kind.Key)
		var valid bool
		if err := database.Pool.QueryRow(ctx, `select coalesce((select indisvalid and indisready and indislive from pg_index
			where indexrelid=to_regclass('public.' || $1)), false)`, name).Scan(&valid); err != nil || !valid {
			t.Fatalf("%s after maintenance failure: valid=%t error=%v", name, valid, err)
		}
	}
}
