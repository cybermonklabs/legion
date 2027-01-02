package legionagents_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/legionagents"
)

func TestAProjectRecordIsStoredUnderItsOneKey(t *testing.T) {
	r := openRegistry(t)
	ctx := context.Background()
	first := legionagents.Project{Answering: true, UpdatedAt: "2026-10-26T04:00:00.000Z"}
	if stored, err := r.store.PutProject(ctx, "infra", first); err != nil || stored != first {
		t.Fatalf("PutProject = %#v, %v; want %#v", stored, err, first)
	}
	next := legionagents.Project{Answering: false, UpdatedAt: "2026-10-26T04:01:00Z"}
	if _, err := r.store.PutProject(ctx, "infra", next); err != nil {
		t.Fatalf("rewrite the record: %v", err)
	}
	if held := r.contents(t); held["project.infra"] != `{"answering":false,"updated_at":"2026-10-26T04:01:00Z"}` || len(held) != 1 {
		t.Fatalf("the bucket holds %v, want the one project key", held)
	}
}

func TestProjectRecordRefusesWhatTheRegistryDoesNotTake(t *testing.T) {
	r := openRegistry(t)
	ctx := context.Background()
	valid := legionagents.Project{Answering: true, UpdatedAt: "2026-10-26T04:00:00Z"}
	for _, tc := range []struct {
		name    string
		project string
		record  legionagents.Project
	}{
		{"upper-case project", "Infra", valid},
		{"dotted project", "in.fra", valid},
		{"empty project", "", valid},
		{"project past 64 bytes", "a123456789012345678901234567890123456789012345678901234567890123x", valid},
		{"local time", "infra", legionagents.Project{Answering: true, UpdatedAt: "2026-10-26T04:00:00+01:00"}},
		{"no time", "infra", legionagents.Project{Answering: true}},
		{"not a time", "infra", legionagents.Project{Answering: true, UpdatedAt: "yesterday"}},
	} {
		if _, err := r.store.PutProject(ctx, tc.project, tc.record); !errors.Is(err, legionagents.ErrInvalid) {
			t.Errorf("%s: PutProject = %v, want ErrInvalid", tc.name, err)
		}
	}
	if held := r.contents(t); len(held) != 0 {
		t.Fatalf("the refusals wrote %v", held)
	}
}
