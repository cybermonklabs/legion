package pmdoc

import (
	"errors"
	"testing"
)

const (
	defectTask = ":::plan_task{#fix fixes_defect=\"13e783d2-b3d5-43cd-ba1d-a0f2c0fe434c\"}\nFix the defect.\n:::\n"
	roleTask   = ":::plan_task{#build role=\"builder\"}\nBuild it.\n:::\n"
)

// TestThisBuildCreatesTheDefectReferenceAndTheTaskForm pins what this build of schema version 26
// does with plan_task.fixes_defect, read from 24 and created from 25, and with role, agent and
// model, read and created from 25: version 24 (#13831's build) does not know those three
// (TestAServerOfAnEarlierVersionRefusesADocumentHoldingAFieldItDoesNotKnow). The image's link, read
// and created from 26, makes this build's SchemaCreatable 26.
func TestThisBuildCreatesTheDefectReferenceAndTheTaskForm(t *testing.T) {
	t.Parallel()
	if version, creatable := SchemaVersion(), SchemaCreatable(); version != 26 || creatable != 26 {
		t.Errorf("this build serves schema version %d, creatable %d, want 26, 26", version, creatable)
	}
	written, err := ParseForWrite(defectTask, nil)
	if err != nil {
		t.Errorf("write a task with a defect reference: %v", err)
	} else if version := DocumentSince(written); version != 24 {
		t.Errorf("a task with a defect reference declares schema version %d, want 24", version)
	}
	if written, err := ParseForWrite(roleTask, nil); err != nil {
		t.Errorf("write a task with a role: %v", err)
	} else if version := DocumentSince(written); version != 25 {
		t.Errorf("a task with a role declares schema version %d, want 25", version)
	}
	for name, want := range map[string]BlockElementVersions{
		"fixes_defect": {Since: 24, CreatableSince: 25},
		"role":         {Since: 25, CreatableSince: 25},
		"agent":        {Since: 25, CreatableSince: 25},
		"model":        {Since: 25, CreatableSince: 25},
		"attests":      {Since: 20, CreatableSince: 25},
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
