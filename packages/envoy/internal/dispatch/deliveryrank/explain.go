package deliveryrank

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
)

type rankExplanation struct {
	inputs map[string]*rankInput
	done   map[string][]string
}

func (explanation *rankExplanation) readDone(ctx context.Context, tx pgx.Tx, readable Readable) error {
	keys := make([]string, 0, len(explanation.inputs))
	for key := range explanation.inputs {
		keys = append(keys, key)
	}
	rows, err := tx.Query(ctx, `
		with `+readableProjects+`
		select l.to_id, i.key
		from stated_links l
		join issues i on i.key = l.from_id and i.status = 'done'
		join readable_projects p on p.key = i.project_key
		where l.to_kind = 'issue' and l.to_id = any($3::text[]) and l.kind = 'needs' and l.from_kind = 'issue'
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
