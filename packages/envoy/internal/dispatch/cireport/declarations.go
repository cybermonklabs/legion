package cireport

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
)

const declarationInventory = `
with held as (
    select r.id, r.repository_id, r.repository_owner_id, r.workflow, r.run_id, r.run_attempt, r.payload->'inventory' as inventory
    from test_reports r
    where lower(r.repository) = lower($1) and r.commit_sha = $2 and r.run_kind = $3
      and ($3 <> 'group' or (run_id = $4 and run_attempt = $5))
      and ($7 = '' or r.project = $7)
      and ($3 <> 'main' or dispatch_mode is distinct from 'labels')
      and ($8::bigint = 0 or r.repository_id = $8) and ($9::bigint = 0 or r.repository_owner_id = $9)
      and ($3 <> 'pull_request' or r.pull_request = $10)
), newest as (
    select repository_id, repository_owner_id, workflow, run_id, run_attempt
    from held order by run_id desc, run_attempt desc, id desc limit 1
)
select held.id,
       (held.repository_id, held.repository_owner_id, held.workflow, held.run_id, held.run_attempt)
           = (newest.repository_id, newest.repository_owner_id, newest.workflow, newest.run_id, newest.run_attempt),
       held.inventory, b.block_id, b.test_id, b.branch
from held cross join newest
left join test_report_bindings b on b.report_id = held.id and b.issue_key = $6
order by held.id, b.block_id, b.test_id, b.branch`

// SelectDeclarations reads the newest attempt at the first candidate that has a report. The
// caller orders and scopes candidates by their attributed commits. A later list replaces an
// earlier one only where it shows that the declaring file changed: a declaration that an earlier
// list held stays declared unless the newest attempt's list names another tree and holds the
// declaring file at another blob or not at all, since otherwise the two lists conflict there. An
// accepted empty inventory replaces an earlier list on those terms; a candidate with no report
// does not. A pull request's candidate reads only that pull request's reports. Keys are check
// block IDs of issueKey, and values are sorted test IDs, regardless of outcome or freshness.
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

type heldDeclaration struct{ block, testID string }

type heldReport struct {
	id       int64
	newest   bool
	files    declaringFiles
	declared []heldDeclaration
}

func readDeclarations(ctx context.Context, q Querier, issueKey string, basis Basis) (map[string][]string, error) {
	rows, err := q.Query(ctx, declarationInventory, basis.repository, basis.commit, basis.kind,
		basis.runID, basis.attempt, issueKey, basis.project, basis.repositoryID, basis.repositoryOwnerID, basis.pullRequest)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var reports []heldReport
	for rows.Next() {
		var id int64
		var newest bool
		var raw []byte
		var block, testID, branch *string
		if err := rows.Scan(&id, &newest, &raw, &block, &testID, &branch); err != nil {
			return nil, err
		}
		if len(reports) == 0 || reports[len(reports)-1].id != id {
			files, err := readDeclaringFiles(raw)
			if err != nil {
				return nil, fmt.Errorf("read the declaration list of test report %d: %w", id, err)
			}
			reports = append(reports, heldReport{id: id, newest: newest, files: files})
		}
		if block == nil || (basis.branchApplies != nil && !basis.branchApplies(*branch)) {
			continue
		}
		current := &reports[len(reports)-1]
		current.declared = append(current.declared, heldDeclaration{*block, *testID})
	}
	if err := rows.Err(); err != nil || len(reports) == 0 {
		return nil, err
	}
	inventory := map[string][]string{}
	newestDeclares := map[heldDeclaration]bool{}
	for _, report := range reports {
		if report.newest {
			for _, declaration := range report.declared {
				newestDeclares[declaration] = true
				inventory[declaration.block] = append(inventory[declaration.block], declaration.testID)
			}
		}
	}
	for _, earlier := range reports {
		if earlier.newest {
			continue
		}
		for _, declaration := range earlier.declared {
			if newestDeclares[declaration] {
				continue
			}
			for _, later := range reports {
				if later.newest && !fileChanged(earlier.files, later.files, declaration.testID) {
					inventory[declaration.block] = append(inventory[declaration.block], declaration.testID)
					break
				}
			}
		}
	}
	for block, tests := range inventory {
		slices.Sort(tests)
		inventory[block] = slices.Compact(tests)
	}
	return inventory, nil
}

// declaringFiles is the part of a stored report's declaration list that says which tree was
// tested, which file declared each test and which blob of that file the tree held.
type declaringFiles struct {
	tree  string
	blobs map[string]string
	files map[string]string
}

func readDeclaringFiles(raw []byte) (declaringFiles, error) {
	var inventory struct {
		Tree  string `json:"tree"`
		Files []struct {
			Path string `json:"path"`
			Blob string `json:"blob"`
		} `json:"files"`
		Declarations []struct {
			TestID string `json:"test_id"`
			File   string `json:"file"`
		} `json:"declarations"`
	}
	if len(raw) == 0 || string(raw) == "null" {
		return declaringFiles{}, nil
	}
	if err := json.Unmarshal(raw, &inventory); err != nil {
		return declaringFiles{}, err
	}
	out := declaringFiles{tree: inventory.Tree, blobs: map[string]string{}, files: map[string]string{}}
	for _, file := range inventory.Files {
		out.blobs[file.Path] = file.Blob
	}
	for _, declaration := range inventory.Declarations {
		out.files[declaration.TestID] = declaration.File
	}
	return out, nil
}

// blobOf answers the file that declared testID and its blob, or "" where the list does not say.
func (d declaringFiles) blobOf(testID string) (path, blob string) {
	path = d.files[testID]
	return path, d.blobs[path]
}

// fileChanged answers whether later's list shows that the file which declared testID in earlier's
// changed: both lists name their tree, the trees differ, and later holds that file at another blob
// or not at all. A list that does not say shows nothing.
func fileChanged(earlier, later declaringFiles, testID string) bool {
	path, blob := earlier.blobOf(testID)
	return blob != "" && earlier.tree != "" && later.tree != "" && later.tree != earlier.tree && later.blobs[path] != blob
}
