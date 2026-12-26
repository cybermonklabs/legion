package pmdoc

import (
	"errors"
	"testing"
)

func TestThisBuildCreatesTheDefectReferenceAndKeepsOtherFieldsStaged(t *testing.T) {
	t.Parallel()
	const defect = ":::plan_task{#fix fixes_defect=\"13e783d2-b3d5-43cd-ba1d-a0f2c0fe434c\"}\nFix the defect.\n:::\n"
	written, err := ParseForWrite(defect, nil)
	if err != nil {
		t.Errorf("write a task with a defect reference: %v", err)
	} else if version := DocumentSince(written); version != 23 {
		t.Errorf("a task with a defect reference declares schema version %d, want 23", version)
	}
	for name, want := range map[string]int{"fixes_defect": 24, "pull_request": 25, "attests": 25, "workspace": 25} {
		versions, declared := Element{Kind: AttributeElement, Block: "plan_task", Name: name}.Versions()
		if !declared || versions.CreatableSince != want {
			t.Errorf("plan_task.%s is creatable from %+v (declared %v), want %d", name, versions, declared, want)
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
