package versions

import (
	"context"

	"github.com/jackc/pgx/v5"
)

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

func Match(ctx context.Context, q Querier, artifactID, text string) (matched, newest *int, err error) {
	err = q.QueryRow(ctx, MatchStatement, artifactID, text).Scan(&matched, &newest)
	if err != nil {
		return nil, nil, wrapReadError(err)
	}
	return matched, newest, nil
}
