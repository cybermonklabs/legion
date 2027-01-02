package versions

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

// SetBeforeWriteForTest sets the hook Pass runs after a document's deltas are computed and before
// its transaction opens, and puts back the hook before it when t ends. A test that sets it does not
// call t.Parallel.
func SetBeforeWriteForTest(t testing.TB, hook func(artifactID string)) {
	before := beforeWrite
	beforeWrite = hook
	t.Cleanup(func() { beforeWrite = before })
}

// TakeIssueSlotForTest is takeIssueSlot for the package's external tests.
func TakeIssueSlotForTest(ctx context.Context, tx pgx.Tx, wait LockWait, artifactID string) error {
	return takeIssueSlot(ctx, tx, wait, artifactID)
}

// PlanRow is plan's planRow for the package's external tests. Form is "whole", "delta" or "file".
type PlanRow struct {
	Number     int
	Form       string
	Base       int
	EqualsNext bool
}

// Change is plan's change for the package's external tests: a repoint, which moves every delta
// member of the run from Number to Base−1 whose base is below Base onto Base, or else a demotion
// of Number onto Base.
type Change struct {
	Repoint      bool
	Number, Base int
}

func Plan(rows []PlanRow) []Change {
	in := make([]planRow, len(rows))
	for i, row := range rows {
		form := formWhole
		switch row.Form {
		case "delta":
			form = formDelta
		case "file":
			form = formFile
		}
		in[i] = planRow{number: row.Number, form: form, base: row.Base, equalsNext: row.EqualsNext}
	}
	var out []Change
	for _, c := range plan(in) {
		out = append(out, Change{Repoint: c.kind == repoint, Number: c.number, Base: c.base})
	}
	return out
}
