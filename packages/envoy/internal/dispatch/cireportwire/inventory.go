package cireportwire

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/sjawhar/envoy/commitid"
)

// maxNameBytes is the longest test id, issue or check name a report may hold. A receipt repeats
// each name it refuses and a stored binding's key holds them, so a longer one is refused, by its
// length alone.
const maxNameBytes = 1024

type ReportedTest struct {
	TestDeclaration
	Outcome string
}

// Tests validates the inventory before pairing declarations with outcomes.
func (report TestReportInput) Tests() ([]ReportedTest, error) {
	files, err := report.Inventory.readFiles()
	if err != nil {
		return nil, err
	}
	outcomes, err := readOutcomes(report.Outcomes)
	if err != nil {
		return nil, err
	}
	tests := make([]ReportedTest, 0, len(report.Inventory.Declarations))
	seen := make(map[string]struct{}, len(report.Inventory.Declarations))
	var count int
	for _, declaration := range report.Inventory.Declarations {
		if err := declaration.validate(files, seen); err != nil {
			return nil, err
		}
		count += len(declaration.Checks)
		outcome := outcomes[declaration.TestID]
		delete(outcomes, declaration.TestID)
		if outcome == "" {
			outcome = "not_run"
		}
		tests = append(tests, ReportedTest{TestDeclaration: declaration, Outcome: outcome})
	}
	if count != *report.Inventory.DeclarationCount {
		return nil, errors.New("inventory declaration count does not match the list")
	}
	if len(outcomes) != 0 {
		return nil, errors.New("an outcome names a test outside the declaration inventory")
	}
	return tests, nil
}

func (inventory *DeclarationInventory) readFiles() (map[string]struct{}, error) {
	if inventory == nil || inventory.Declarations == nil || inventory.DeclarationCount == nil ||
		inventory.Files == nil || inventory.FileCount == nil {
		return nil, errors.New("the declaration inventory must contain both lists and their counts")
	}
	if !commitid.Valid(inventory.Tree) || commitid.Zero(inventory.Tree) {
		return nil, errors.New("the declaration inventory must name the tested Git tree")
	}
	if len(inventory.Files) != *inventory.FileCount {
		return nil, errors.New("inventory file count does not match the list")
	}
	files := make(map[string]struct{}, len(inventory.Files))
	for _, file := range inventory.Files {
		if !fs.ValidPath(file.Path) || file.Path == "." || !commitid.Valid(file.Blob) ||
			commitid.Zero(file.Blob) || len(file.Blob) != len(inventory.Tree) {
			return nil, fmt.Errorf("inventory file %q must name a repository path and its Git blob", file.Path)
		}
		if _, duplicate := files[file.Path]; duplicate {
			return nil, fmt.Errorf("inventory repeats file %q", file.Path)
		}
		files[file.Path] = struct{}{}
	}
	return files, nil
}

func readOutcomes(rows []TestOutcome) (map[string]string, error) {
	if rows == nil {
		return nil, errors.New("the report must contain an outcome list")
	}
	outcomes := make(map[string]string, len(rows))
	for _, row := range rows {
		if len(row.TestID) > maxNameBytes {
			return nil, fmt.Errorf("an outcome names a test id of %d bytes, longer than %d", len(row.TestID), maxNameBytes)
		}
		switch row.Outcome {
		case "pass", "fail", "not_run":
		default:
			return nil, fmt.Errorf("test %q has an invalid outcome", row.TestID)
		}
		if _, duplicate := outcomes[row.TestID]; duplicate {
			return nil, fmt.Errorf("the report repeats the outcome of test %q", row.TestID)
		}
		outcomes[row.TestID] = row.Outcome
	}
	return outcomes, nil
}

func (d TestDeclaration) validate(files, seen map[string]struct{}) error {
	if strings.TrimSpace(d.TestID) == "" || len(d.Checks) == 0 {
		return errors.New("each declaration must name a test and its checks")
	}
	if len(d.TestID) > maxNameBytes {
		return fmt.Errorf("a declaration names a test id of %d bytes, longer than %d", len(d.TestID), maxNameBytes)
	}
	if _, duplicate := seen[d.TestID]; duplicate {
		return fmt.Errorf("inventory repeats test %q", d.TestID)
	}
	if _, read := files[d.File]; !read {
		return fmt.Errorf("test %q declares checks in a file outside the inventory", d.TestID)
	}
	checks := make(map[TestReportCheck]struct{}, len(d.Checks))
	for _, binding := range d.Checks {
		if binding.Revision <= 0 || binding.Issue == "" || binding.Block == "" {
			return fmt.Errorf("test %q must name the issue, check and revision of each binding", d.TestID)
		}
		if len(binding.Issue) > maxNameBytes || len(binding.Block) > maxNameBytes {
			return fmt.Errorf("test %q names an issue of %d bytes and a check of %d, and neither may be longer than %d",
				d.TestID, len(binding.Issue), len(binding.Block), maxNameBytes)
		}
		if _, duplicate := checks[binding]; duplicate {
			return fmt.Errorf("inventory repeats a check binding for test %q", d.TestID)
		}
		checks[binding] = struct{}{}
	}
	seen[d.TestID] = struct{}{}
	return nil
}
