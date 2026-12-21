package storetest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// meaningVectorWriteTriggers is each trigger that writes meaning_vectors or queues an owner repair
// from a write to embeddings or an owner table (migrations 20261212052520, 20261212052521,
// 20261215213326): the sync of a vector written, cleared, relabelled or deleted, and the repair
// queue's owner triggers. The hiding triggers (20261221080935 to 20261221080940) are not among
// them: a test that stops the sync keeps a hide's delete of its owner's copies.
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
