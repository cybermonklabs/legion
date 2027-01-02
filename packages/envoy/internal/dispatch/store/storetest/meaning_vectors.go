package storetest

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

var meaningVectorWriteTriggers = []struct{ table, trigger string }{
	{"embeddings", "meaning_vectors_insert"},
	{"embeddings", "meaning_vectors_update"},
	{"embeddings", "meaning_vectors_clear"},
	{"embeddings", "meaning_vectors_relabel"},
	{"embeddings", "meaning_vectors_delete"},
	{"issues", "meaning_vectors_issue_changed"},
	{"issues", "meaning_vectors_issue_insert"},
	{"artifacts", "meaning_vectors_artifact_changed"},
	{"artifacts", "meaning_vectors_artifact_insert"},
	{"comments", "meaning_vectors_comment_changed"},
	{"comments", "meaning_vectors_comment_insert"},
	{"messages", "meaning_vectors_message_changed"},
	{"messages", "meaning_vectors_message_insert"},
	{"asks", "meaning_vectors_ask_changed"},
	{"asks", "meaning_vectors_ask_insert"},
	{"artifact_deletions", "meaning_vectors_document_unmarked"},
}

// BuildMeaningGraphs builds every graph that the partitions of meaning_vectors lack, and fails naming those
// that stay missing. One build of the store leaves a graph out, and returns no error, where another write
// keeps the graph's project busy or no pooled connection comes for a second, so it builds until none is
// missing. Like the store, it builds nothing while the fill is not done or is paused.
func BuildMeaningGraphs(t testing.TB, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	suffixes := make([]string, len(store.MeaningGraphKinds))
	for index, kind := range store.MeaningGraphKinds {
		suffixes[index] = store.MeaningGraphName("", kind.Key)
	}
	testwait.Until(t, "no graph of meaning_vectors to be missing (those missing)", func() (string, bool) {
		if _, err := database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{}); err != nil {
			t.Fatalf("build the graphs of meaning_vectors: %v", err)
		}
		var missing []string
		if err := database.Pool.QueryRow(ctx, `
			select coalesce(array_agg(c.relname || s.suffix order by c.relname, s.suffix), '{}')
			  from public.meaning_vectors_fill f
			  cross join pg_inherits h
			  join pg_class c on c.oid = h.inhrelid
			  join public.projects p on c.relname = public.meaning_vectors_partition_name(p.key)
			  cross join unnest($1::text[]) s(suffix)
			 where f.singleton and f.done and not f.paused
			   and h.inhparent = 'public.meaning_vectors'::regclass and not `+store.HiddenProjectSQL+`
			   and not exists (select from pg_index i
			                    where i.indexrelid = to_regclass('public.' || c.relname || s.suffix)
			                      and i.indisvalid and i.indisready and i.indislive)`, suffixes).Scan(&missing); err != nil {
			t.Fatalf("read which graphs of meaning_vectors are missing: %v", err)
		}
		return strings.Join(missing, ", "), len(missing) == 0
	})
}

// StopMeaningVectorSync stops, on database, every write to meaning_vectors that a write to
// embeddings or an owner table makes, and every owner repair such a write queues
// (meaningVectorWriteTriggers), until t ends, when it starts them again. The owner repair itself
// runs only where a test calls store.RepairMeaningVectorOwners or a maintenance pass. A test of the
// meaning arms holds the copies it seeded fixed with it while it writes their sources.
func StopMeaningVectorSync(t testing.TB, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	alter := func(action string) error {
		for _, each := range meaningVectorWriteTriggers {
			if _, err := database.Pool.Exec(ctx, `alter table public.`+each.table+` `+action+` trigger `+each.trigger); err != nil {
				return err
			}
		}
		return nil
	}
	if err := alter("disable"); err != nil {
		t.Fatalf("stop the meaning vector sync: %v", err)
	}
	testcleanup.Add(t, func() {
		if err := alter("enable"); err != nil {
			t.Errorf("start the meaning vector sync again: %v", err)
		}
	})
}
