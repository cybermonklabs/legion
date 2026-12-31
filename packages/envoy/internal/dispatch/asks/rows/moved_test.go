package rows

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// The rule holds for every shape that an approval column or an older payload can have.
func TestAnApprovalRequestMovedWhereADocumentChangedAfterItWasAskedFor(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	yes, no := new(true), new(false)
	for _, row := range []struct {
		name, kind string
		approval   *string
		want       *bool
	}{
		{"SQL null", "approval", nil, nil},
		{"JSON null", "approval", new(`null`), no},
		{"an empty array", "approval", new(`[]`), no},
		{"an array that holds a moved pair", "approval", new(`[{"version": 2, "requested_version": 1}]`), yes},
		{"an array that holds the word documents", "approval", new(`["documents"]`), no},
		{"no documents key, moved", "approval", new(`{"version": 2, "requested_version": 1}`), yes},
		{"no documents key, not moved", "approval", new(`{"version": 2, "requested_version": 2}`), no},
		{"no documents key and no requested version", "approval", new(`{"version": 2}`), no},
		{"documents null", "approval", new(`{"documents": null, "version": 2, "requested_version": 1}`), no},
		{"documents empty", "approval", new(`{"documents": [], "version": 2, "requested_version": 1}`), no},
		{"the second document moved", "approval", new(`{"documents": [{"version": 1, "requested_version": 1}, {"version": 3, "requested_version": 2}], "version": 1, "requested_version": 1}`), yes},
		{"no document moved", "approval", new(`{"documents": [{"version": 1, "requested_version": 1}], "version": 2, "requested_version": 1}`), no},
		{"a question", "question", new(`{"version": 2, "requested_version": 1}`), no},
	} {
		var got *bool
		if err := database.Pool.QueryRow(t.Context(), `select `+moved+` from (values ($1::text, $2::jsonb)) as a(kind, approval)`,
			row.kind, row.approval).Scan(&got); err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		if (got == nil) != (row.want == nil) || got != nil && *got != *row.want {
			t.Errorf("%s: moved = %s, want %s", row.name, describeBool(got), describeBool(row.want))
		}
	}
}

func describeBool(value *bool) string {
	switch {
	case value == nil:
		return "null"
	case *value:
		return "true"
	}
	return "false"
}
