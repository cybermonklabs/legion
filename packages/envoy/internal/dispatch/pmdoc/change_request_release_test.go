package pmdoc

import (
	"errors"
	"testing"
)

const (
	defectTask = ":::plan_task{#fix fixes_defect=\"13e783d2-b3d5-43cd-ba1d-a0f2c0fe434c\"}\nFix the defect.\n:::\n"
	roleTask   = ":::plan_task{#build role=\"builder\"}\nBuild it.\n:::\n"
)

func TestThisBuildReadsTheDefectReferenceAndTaskFormBeforeCreatingThem(t *testing.T) {
	t.Parallel()
	if version, creatable := SchemaVersion(), SchemaCreatable(); version != 26 || creatable != 26 {
		t.Errorf("this build serves schema version %d, creatable %d, want 26, 26", version, creatable)
	}
	for _, row := range []struct {
		document string
		version  int
	}{
		{defectTask, 24},
		{roleTask, 25},
	} {
		tree, err := Parse(row.document)
		if err != nil {
			t.Fatalf("read an existing task %q: %v", row.document, err)
		}
		if version := DocumentSince(tree); version != row.version {
			t.Errorf("a task %q declares schema version %d, want %d", row.document, version, row.version)
		}
		if _, err := ParseForWrite(row.document, nil); !errors.Is(err, ErrSchema) {
			t.Errorf("create a task %q: got %v, want schema refusal", row.document, err)
		}
	}
	for name, want := range map[string]BlockElementVersions{
		"fixes_defect": {Since: 24, CreatableSince: 27},
		"role":         {Since: 25, CreatableSince: 27},
		"agent":        {Since: 25, CreatableSince: 27},
		"model":        {Since: 25, CreatableSince: 27},
		"attests":      {Since: 20, CreatableSince: 27},
		"pull_request": {Since: 20, CreatableSince: 27},
		"workspace":    {Since: 22, CreatableSince: 27},
	} {
		versions, declared := Element{Kind: AttributeElement, Block: "plan_task", Name: name}.Versions()
		if !declared || versions != want {
			t.Errorf("plan_task.%s has versions %+v (declared %v), want %+v", name, versions, declared, want)
		}
	}
	const change = ":::conclusion{#outcome difference=\"check_wrong\"}\nThe expected output was wrong.\n:::\n"
	if _, err := Parse(change); err != nil {
		t.Fatalf("read a stored conclusion: %v", err)
	}
	if _, err := ParseForWrite(change, nil); !errors.Is(err, ErrSchema) {
		t.Errorf("create a staged conclusion: got %v, want schema refusal", err)
	}
	const task = ":::plan_task{#build pull_request=\"acme/widgets#41\"}\nBuild it.\n:::\n"
	if _, err := Parse(task); err != nil {
		t.Fatalf("read a task with a pull request: %v", err)
	}
	if _, err := ParseForWrite(task, nil); !errors.Is(err, ErrSchema) {
		t.Errorf("create the staged pull-request attribute: got %v, want schema refusal", err)
	}
}
