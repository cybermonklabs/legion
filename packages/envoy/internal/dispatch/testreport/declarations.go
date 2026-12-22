package testreport

import (
	"context"
	"fmt"
)

// A conflicting attempt is not evidence of a removal. Keep the declarations of all its
// payloads; Decide will prevent that attempt from supplying a pass.
const declarationInventory = `
with held as (
    select r.id, r.repository_id, r.repository_owner_id, r.run_id, r.run_attempt
    from test_reports r
    left join project_default_repo_ids pin on pin.project = r.project and pin.repo = lower(r.repository)
        and ($8::bigint, $9::bigint) = (0, 0)
    where lower(r.repository) = lower($1) and r.commit_sha = $2 and r.run_kind = $3
      and ($3 <> 'group' or (run_id = $4 and run_attempt = $5))
      and ($7 = '' or r.project = $7)
      and ($3 <> 'main' or dispatch_mode is distinct from 'labels')
      and (($8, $9) = (0, 0) or (r.repository_id, r.repository_owner_id) = ($8, $9))
      and (pin.repo_id is null or (r.repository_id, r.repository_owner_id) = (pin.repo_id, pin.owner_id))
), newest as (
    select repository_id, repository_owner_id, run_id, run_attempt
    from held order by run_id desc, run_attempt desc, id desc limit 1
)
select b.block_id, b.test_id, b.branch
from held join newest using (repository_id, repository_owner_id, run_id, run_attempt)
left join test_report_bindings b on b.report_id = held.id and b.issue_key = $6
order by b.block_id, b.test_id, b.branch`

// SelectDeclarations reads the newest attempt at the first candidate that has a report. The
// caller orders and scopes candidates by their attributed commits. An accepted empty inventory
// replaces an earlier list; a candidate with no report does not. Keys are check block IDs of
// issueKey, and values are sorted test IDs, regardless of outcome or freshness.
func SelectDeclarations(ctx context.Context, q Querier, issueKey string, candidates []Basis) (map[string][]string, error) {
	for _, basis := range candidates {
		inventory, err := readDeclarations(ctx, q, issueKey, basis)
		if err != nil {
			return nil, fmt.Errorf("read test declarations at %s: %w", basis.commit, err)
		}
		if inventory != nil {
			return inventory, nil
		}
	}
	return nil, nil
}

func readDeclarations(ctx context.Context, q Querier, issueKey string, basis Basis) (map[string][]string, error) {
	rows, err := q.Query(ctx, declarationInventory, basis.repository, basis.commit, basis.kind,
		basis.runID, basis.attempt, issueKey, basis.project, basis.repositoryID, basis.repositoryOwnerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var inventory map[string][]string
	for rows.Next() {
		var block, testID, branch *string
		if err := rows.Scan(&block, &testID, &branch); err != nil {
			return nil, err
		}
		if inventory == nil {
			inventory = map[string][]string{}
		}
		if block == nil || (basis.branchApplies != nil && !basis.branchApplies(*branch)) {
			continue
		}
		tests := inventory[*block]
		if len(tests) == 0 || tests[len(tests)-1] != *testID {
			inventory[*block] = append(tests, *testID)
		}
	}
	return inventory, rows.Err()
}
