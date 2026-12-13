package legionfacts

import (
	"testing"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAReferencesPublishedEventChangesNoFact(t *testing.T) {
	run := newConsumer(t, 2)
	run.pass(t)
	before, changes := run.rows(t), run.factsChanges(t)
	tx, err := run.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	written, err := events.NewBroker().Append(t.Context(), tx, model.Event{
		Type: "references.published", Actor: model.Actor{ActorRecord: dispatchwire.ActorRecord{Kind: "system", ID: "block-index"}},
		Payload: model.ReferencesPublishedEventPayload{ArtifactID: "00000000-0000-4000-8000-000000000001", Version: 1},
	})
	if err != nil {
		t.Fatalf("append publication: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if changed := run.pass(t); len(changed) != 0 {
		t.Fatalf("publication changed facts of %v", changed)
	}
	after := run.rows(t)
	for key, was := range before {
		if difference := rowDifference(after[key], was); difference != "" {
			t.Errorf("%s changed: %s", key, difference)
		}
	}
	if got := run.factsChanges(t); got != changes {
		t.Errorf("fact changes = %d, want %d", got, changes)
	}
	if got := run.cursors(t)[eventsCursor].position; got != written.ID {
		t.Fatalf("event cursor = %d, want publication %d", got, written.ID)
	}
}
