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

// TestThisBuildReadsTheDefectReferenceAndTheTaskFormAndCreatesNeither pins what this build of
// schema version 26 does with plan_task.fixes_defect, read from 24, and with role, agent and
// model, read from 25. It creates none of them, nor attests, read from 20.
// Its SchemaCreatable is 18, what legion-envoy-v59.3.0 creates: the image's link, created from 26,
// is left out of it (contracts.UncountedImageAttributes). So an open page of that release goes on
// writing beside this build and after it, in each document that held no linked picture when it
// connected.
func TestThisBuildReadsTheDefectReferenceAndTheTaskFormAndCreatesNeither(t *testing.T) {
	t.Parallel()
	if version, creatable := SchemaVersion(), SchemaCreatable(); version != 26 || creatable != 18 {
		t.Errorf("this build serves schema version %d, creatable %d, want 26, 18", version, creatable)
	}
	for _, field := range []struct {
		name, markdown string
		since          int
	}{{"a defect reference", defectTask, 24}, {"a role", roleTask, 25}} {
		held, err := Parse(field.markdown)
		if err != nil {
			t.Errorf("read a task with %s: %v", field.name, err)
		} else if version := DocumentSince(held); version != field.since {
			t.Errorf("a task with %s declares schema version %d, want %d", field.name, version, field.since)
		}
		if _, err := ParseForWrite(field.markdown, nil); !errors.Is(err, ErrSchema) {
			t.Errorf("create a task with %s: got %v, want schema refusal", field.name, err)
		}
		if _, err := ParseForWrite(field.markdown, held); err != nil {
			t.Errorf("write a task that holds %s again: %v", field.name, err)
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
