//go:build testhooks

package pmdoc

import (
	"errors"
	"testing"
)

const (
	defectTask = ":::plan_task{#fix fixes_defect=\"13e783d2-b3d5-43cd-ba1d-a0f2c0fe434c\"}\nFix the defect.\n:::\n"
	roleTask   = ":::plan_task{#build role=\"builder\"}\nBuild it.\n:::\n"
)

func TestTheNamedMergeReleaseKeepsDefectReferencesStaged(t *testing.T) {
	t.Parallel()
	if version, creatable := SchemaVersion(), SchemaCreatable(); version != 28 || creatable != 27 {
		t.Errorf("this build serves schema version %d, creatable %d, want 28, 27", version, creatable)
	}
	for _, field := range []struct {
		name, markdown string
		since          int
		creatable      bool
	}{{"a defect reference", defectTask, 24, false}, {"a role", roleTask, 25, true}} {
		held, err := Parse(field.markdown)
		if err != nil {
			t.Errorf("read a task with %s: %v", field.name, err)
		} else if version := DocumentSince(held); version != field.since {
			t.Errorf("a task with %s declares schema version %d, want %d", field.name, version, field.since)
		}
		if _, err := ParseForWrite(field.markdown, nil); field.creatable && err != nil || !field.creatable && !errors.Is(err, ErrSchema) {
			t.Errorf("create a task with %s: got %v, want field creatable %t", field.name, err, field.creatable)
		}
		if _, err := ParseForWrite(field.markdown, held); err != nil {
			t.Errorf("write a task that holds %s again: %v", field.name, err)
		}
	}
	for name, want := range map[string]BlockElementVersions{
		"fixes_defect": {Since: 24, CreatableSince: 29},
		"role":         {Since: 25, CreatableSince: 27},
		"agent":        {Since: 25, CreatableSince: 27},
		"model":        {Since: 25, CreatableSince: 27},
		"attests":      {Since: 20, CreatableSince: 27},
		"pull_request": {Since: 20, CreatableSince: 27},
		"workspace":    {Since: 22, CreatableSince: 27},
		"merge_of":     {Since: 27, CreatableSince: 27},
	} {
		versions, declared := Element{Kind: AttributeElement, Block: "plan_task", Name: name}.Versions()
		if !declared || versions != want {
			t.Errorf("plan_task.%s has versions %+v (declared %v), want %+v", name, versions, declared, want)
		}
	}
	const merge = ":::plan_task{#deliver role=\"merger\" merge_of=\"build\"}\nDeliver the work.\n:::\n"
	if written, err := ParseForWrite(merge, nil); err != nil {
		t.Errorf("write an explicit merge task: %v", err)
	} else if version := DocumentSince(written); version != 27 {
		t.Errorf("an explicit merge task declares schema version %d, want 27", version)
	}
	const change = ":::conclusion{#outcome difference=\"check_wrong\"}\nThe expected output was wrong.\n:::\n"
	if _, err := Parse(change); err != nil {
		t.Fatalf("read a stored conclusion: %v", err)
	}
	if _, err := ParseForWrite(change, nil); !errors.Is(err, ErrSchema) {
		t.Errorf("create a staged conclusion: got %v, want schema refusal", err)
	}
	const task = ":::plan_task{#build pull_request=\"https://github.com/acme/widgets/pull/41\"}\nBuild it.\n:::\n"
	if _, err := Parse(task); err != nil {
		t.Fatalf("read a task with a pull request: %v", err)
	}
	if _, err := ParseForWrite(task, nil); err != nil {
		t.Errorf("create the pull-request attribute: %v", err)
	}
}
