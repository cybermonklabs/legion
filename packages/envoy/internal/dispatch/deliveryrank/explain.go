package deliveryrank

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
)

// rankExplanation retains the solver's graph only for an across-project answer. Paths and
// transitive input sets are materialized directly into that answer, not for Load or LoadEach.
type rankExplanation struct {
	inputs map[string]*rankInput
	done   map[string][]string // Readable done dependents of each input, one stored link away.
}

func (explanation *rankExplanation) readDone(ctx context.Context, tx pgx.Tx, readable Readable) error {
	keys := make([]string, 0, len(explanation.inputs))
	for key := range explanation.inputs {
		keys = append(keys, key)
	}
	rows, err := tx.Query(ctx, `
		with `+readableProjects+`
		select l.target_key, i.key
		from issue_links l
		join issues i on i.key = l.issue_key and i.status = 'done'
		join readable_projects p on p.key = i.project_key
		where l.kind = 'blocked_by' and l.target_key = any($3::text[])
	`, readable.args(keys)...)
	if err != nil {
		return readFailure(ctx, "read delivery rank done boundary", err)
	}
	defer rows.Close()
	explanation.done = make(map[string][]string)
	for rows.Next() {
		var prerequisite, dependent string
		if err := rows.Scan(&prerequisite, &dependent); err != nil {
			return readFailure(ctx, "scan delivery rank done boundary", err)
		}
		explanation.done[prerequisite] = append(explanation.done[prerequisite], dependent)
	}
	if err := rows.Err(); err != nil {
		return readFailure(ctx, "read delivery rank done boundary", err)
	}
	return nil
}

func (explanation *rankExplanation) describe(entry *OrderEntry) {
	root := explanation.inputs[entry.Issue]
	seen := map[*rankInput]bool{root: true}
	boundary := map[string]bool{}
	pending := []*rankInput{root}
	for len(pending) != 0 {
		input := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		for _, key := range explanation.done[input.base.Issue] {
			if !boundary[key] {
				boundary[key] = true
				entry.DoneBoundary = append(entry.DoneBoundary, key)
			}
		}
		for _, lender := range input.lenders {
			if !seen[lender] {
				seen[lender] = true
				entry.RankInputs = append(entry.RankInputs, lender.base.Issue)
				pending = append(pending, lender)
			}
		}
	}
	slices.Sort(entry.RankInputs)
	slices.Sort(entry.DoneBoundary)
	if !entry.Inherits {
		return
	}
	// The solver has already chosen the ultimate source. Among lenders that pass that same
	// source, key bytes choose a stable explanation only; they never affect rank comparison.
	for input := root; input.base.Issue != entry.RankSource; {
		var next *rankInput
		for _, lender := range input.lenders {
			if lender.effective.Issue == entry.RankSource && (next == nil || lender.base.Issue < next.base.Issue) {
				next = lender
			}
		}
		entry.RankChain = append(entry.RankChain, RankLink{Issue: next.base.Issue, BlockedBy: input.base.Issue})
		input = next
	}
	slices.Reverse(entry.RankChain)
}
