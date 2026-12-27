package pmdoc

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // It holds a process-wide schema transition while measuring shared facts.
func TestSchemaRetentionCountsSharedSourceAndPendingFacts(t *testing.T) {
	previous := active.Load()
	t.Cleanup(previous.install)
	var schema BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &schema); err != nil {
		t.Fatal(err)
	}
	for index := range schema.Types {
		if schema.Types[index].Name == "callout" {
			schema.Types[index].Content = BlockContentParagraphs
		}
	}
	text := strings.Clone(":::plan_task{#retained-task}\nWork.\n:::\n")
	cell := NewSchemaRendering(text, nil, StoredTaskIDsFromText(text))
	defer cell.Discard()
	one := SchemaRetentionBytesForTest([]*SchemaRendering{cell})
	if duplicate := SchemaRetentionBytesForTest([]*SchemaRendering{cell, cell}, text, text); duplicate != one {
		t.Fatalf("shared current owner counted %d bytes instead of %d", duplicate, one)
	}
	copied := strings.Clone(text)
	if separate := SchemaRetentionBytesForTest([]*SchemaRendering{cell}, copied); separate-one != len(copied) {
		t.Fatalf("copied source adds %d bytes, want %d", separate-one, len(copied))
	}
	use := BeginSchemaUse()
	defer use.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	installed := make(chan error, 1)
	go func() { installed <- InstallContext(ctx, schema) }()
	testwait.UntilBeforeAnswer(t, "the retained candidate", "schema installation", installed, func() (SchemaTransitionState, bool) {
		state, _ := SchemaTransitionStateForTest()
		return state, state.Announced && state.Cohort == 1
	})
	if err := AnnouncedSchemaTransition().PrepareRendering(t.Context(), cell, nil); err != nil {
		t.Fatal(err)
	}
	pending := SchemaRetentionBytesForTest([]*SchemaRendering{cell})
	if pending <= one {
		t.Fatalf("pending candidate adds no retained storage: current=%d pending=%d", one, pending)
	}
	if duplicate := SchemaRetentionBytesForTest([]*SchemaRendering{cell, cell}); duplicate != pending {
		t.Fatalf("shared pending owner counted %d bytes instead of %d", duplicate, pending)
	}
	cell.Discard()
	if discarded := SchemaRetentionBytesForTest([]*SchemaRendering{cell}); discarded != one {
		t.Fatalf("discard kept candidate storage: current=%d discarded=%d", one, discarded)
	}
	cancel()
	if err := testwait.Receive(t, "the canceled retained candidate", installed); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled install returned %v", err)
	}
	if canceled := SchemaRetentionBytesForTest([]*SchemaRendering{cell}); canceled != one {
		t.Fatalf("cancellation kept candidate storage: current=%d canceled=%d", one, canceled)
	}
}
