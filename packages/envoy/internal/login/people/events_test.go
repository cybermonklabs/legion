package people_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/login/people"
)

func TestApplyQueuesSemanticLossesWithoutScanningCommittedSessions(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, false)
	body, err := accesswire.Encode(accesswire.List{Projects: []accesswire.Project{
		{Key: "P", State: accesswire.Public}, {Key: "GONE", State: accesswire.Public},
		{Key: "NAMES-FEWER", State: accesswire.Private, Named: []string{"leaves@example.com", "stays@example.com"}},
		{Key: "NAMES-MORE", State: accesswire.Private, Named: []string{"stays@example.com"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	apply(t, a, 10, body)
	after := accesswire.List{
		Projects: []accesswire.Project{
			{Key: "P", State: accesswire.Preparing, Revision: 17, Named: []string{"named@example.com"}},
			{Key: "NAMES-FEWER", State: accesswire.Private, Named: []string{"stays@example.com"}},
			{Key: "NAMES-MORE", State: accesswire.Private, Named: []string{"comes@example.com", "stays@example.com"}},
		},
		OnHold: []string{"held@example.com"}, Limited: []string{"limited@example.com"},
	}
	body, err = accesswire.Encode(after)
	if err != nil {
		t.Fatal(err)
	}
	got := apply(t, a, 11, body)
	rows, err := a.store.Pool.Query(t.Context(), `select kind, record from nats_cuts where number = any($1) order by kind, record`, got.Cuts)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var kinds, records []string
	for rows.Next() {
		var kind, record string
		if err := rows.Scan(&kind, &record); err != nil {
			t.Fatal(err)
		}
		if natscallout.IsLabelKind(kind) {
			t.Fatalf("semantic event kind %q is a connection label kind", kind)
		}
		kinds, records = append(kinds, kind), append(records, record)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(kinds, []string{people.KindHold, people.KindMember, people.KindPreparation, people.KindProject, people.KindProject}) ||
		!slices.Equal(records, []string{"held@example.com", "limited@example.com", "P 17", "GONE", "NAMES-FEWER"}) {
		t.Fatalf("semantic events = %q %q", kinds, records)
	}
	if got := apply(t, a, 12, body); len(got.Cuts) != 0 {
		t.Fatalf("same-body higher position repeated events: %+v", got)
	}
	after.Projects[0].Revision = 18
	body, err = accesswire.Encode(after)
	if err != nil {
		t.Fatal(err)
	}
	got = apply(t, a, 13, body)
	if len(got.Cuts) != 1 {
		t.Fatalf("new preparation revision queued %v, want one distinct event", got.Cuts)
	}
	if record := scalar[string](t, a.store.Pool, `select record from nats_cuts where number = $1`, got.Cuts[0]); record != "P 18" {
		t.Fatalf("new preparation recorded %q", record)
	}
}
