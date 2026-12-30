package testreportwire

import (
	"strings"
	"testing"
)

func TestADeclarationInventoryMustCoverItsTree(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(*TestReportInput)
	}{
		{"missing inventory", func(report *TestReportInput) { report.Inventory = nil }},
		{"missing tree", func(report *TestReportInput) { report.Inventory.Tree = "" }},
		{"missing file list", func(report *TestReportInput) { report.Inventory.Files = nil }},
		{"wrong file count", func(report *TestReportInput) { *report.Inventory.FileCount = 3 }},
		{"missing blob", func(report *TestReportInput) { report.Inventory.Files[0].Blob = "" }},
		{"missing declaration list", func(report *TestReportInput) { report.Inventory.Declarations = nil }},
		{"wrong declaration count", func(report *TestReportInput) { *report.Inventory.DeclarationCount = 3 }},
		{"declaration from an unread file", func(report *TestReportInput) {
			report.Inventory.Declarations[0].File = "other/BUILD.bazel"
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			report := coveredFixture()
			row.change(&report)
			if _, err := report.Tests(); err == nil {
				t.Fatal("accepted an incomplete inventory")
			}
		})
	}
}

func TestAnOmittedOutcomeReadsNotRun(t *testing.T) {
	t.Parallel()
	report := coveredFixture()
	got, err := report.Tests()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].TestID != "//a:a_test" || got[0].Outcome != "pass" ||
		got[1].TestID != "//b:b_test" || got[1].Outcome != "not_run" {
		t.Fatalf("tests = %+v, want a passed test and an unrun test", got)
	}
}

func TestAnExplicitlyEmptyInventoryIsComplete(t *testing.T) {
	t.Parallel()
	count := 0
	report := TestReportInput{Inventory: &DeclarationInventory{
		Tree: strings.Repeat("1", 40), FileCount: &count, DeclarationCount: &count,
		Files: []DeclarationFile{}, Declarations: []TestDeclaration{},
	}, Outcomes: []TestOutcome{}}
	if tests, err := report.Tests(); err != nil || len(tests) != 0 {
		t.Fatalf("empty inventory gave %+v, %v", tests, err)
	}
}

func coveredFixture() TestReportInput {
	fileCount, declarationCount := 2, 2
	check := TestReportCheck{Issue: "EXAMPLE-7", Block: "k2", Revision: 3}
	return TestReportInput{
		Inventory: &DeclarationInventory{
			Tree: strings.Repeat("1", 40), FileCount: &fileCount, DeclarationCount: &declarationCount,
			Files: []DeclarationFile{
				{Path: "a/BUILD.bazel", Blob: strings.Repeat("2", 40)},
				{Path: "b/BUILD.bazel", Blob: strings.Repeat("3", 40)},
			},
			Declarations: []TestDeclaration{
				{TestID: "//a:a_test", File: "a/BUILD.bazel", Checks: []TestReportCheck{check}},
				{TestID: "//b:b_test", File: "b/BUILD.bazel", Checks: []TestReportCheck{check}},
			},
		},
		Outcomes: []TestOutcome{{TestID: "//a:a_test", Outcome: "pass"}},
	}
}
