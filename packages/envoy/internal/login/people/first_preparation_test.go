package people_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/login/people"
)

func TestFirstSnapshotKeepsItsPreparationRevision(t *testing.T) {
	t.Parallel()
	a := applyFixture(t, false)
	body, err := accesswire.Encode(accesswire.List{Projects: []accesswire.Project{{Key: "P", State: accesswire.Preparing, Revision: 23}}})
	if err != nil {
		t.Fatal(err)
	}
	got := apply(t, a, 10, body)
	if len(got.Cuts) != 2 {
		t.Fatalf("first snapshot queued %v, want reconciliation and preparation revision 23", got.Cuts)
	}
	var kinds, records []string
	rows, err := a.store.Pool.Query(t.Context(), `select kind, record from nats_cuts where number = any($1) order by kind`, got.Cuts)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind, record string
		if err := rows.Scan(&kind, &record); err != nil {
			t.Fatal(err)
		}
		kinds, records = append(kinds, kind), append(records, record)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(kinds, []string{people.KindPreparation, people.KindReconcile}) || !slices.Equal(records, []string{"P 23", accesswire.Hash(body)}) {
		t.Fatalf("first snapshot events = %q %q", kinds, records)
	}
}
