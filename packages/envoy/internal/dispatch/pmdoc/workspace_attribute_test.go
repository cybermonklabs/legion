//go:build testhooks

package pmdoc

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

const workspaceTask = ":::plan_task{#build steps=\"implementer\" workspace=\"worktree\"}\nBuild the parser.\n:::\n"

//nolint:paralleltest // it installs a process-wide manifest at each tested schema version.
func TestTheTaskWorkspaceIsReadAtNAndCreatedFromALaterVersion(t *testing.T) {
	const since, creates = 22, 27
	requireReadFromAndWrittenFrom(t, Element{Kind: AttributeElement, Block: "plan_task", Name: "workspace"}, since, creates,
		workspaceTask, strings.ReplaceAll(workspaceTask, "#build", "#review"))
}

func TestThisBuildReadsAndCreatesATasksWorkspace(t *testing.T) {
	t.Parallel()
	attribute, declared := embedded.types["plan_task"].Attributes.Lookup("workspace")
	if !declared || attribute.Kind != BlockAttributeEnum || !slices.Equal(attribute.Choices, []string{"issue", "worktree", "pod"}) || attribute.Default != nil {
		t.Fatalf("attribute workspace of plan_task = %+v, %t; want an enum of issue, worktree and pod with no default", attribute, declared)
	}
	for _, value := range attribute.Choices {
		markdown := strings.Replace(workspaceTask, `"worktree"`, `"`+value+`"`, 1)
		stored, err := Parse(markdown)
		if err != nil {
			t.Fatalf("this build reading a stored task whose workspace is %q: %v", value, err)
		}
		if got := stored.Children[0].Attrs.Block["workspace"]; got != value {
			t.Errorf("a stored task whose workspace is %q reads %v", value, got)
		}
		if _, err := ParseForWrite(markdown, nil); err != nil {
			t.Errorf("create a task with workspace %q: %v", value, err)
		}
		if _, err := ParseForWrite(strings.Replace(markdown, "Build the parser.", "Build and test the parser.", 1), stored); err != nil {
			t.Errorf("this build editing a document whose task's workspace is %q: %v", value, err)
		}
	}
	plain, err := Parse(":::plan_task{#build}\nBuild the parser.\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	if value, present := plain.Children[0].Attrs.Block["workspace"]; present {
		t.Errorf("a task that names no workspace reads one: %v", value)
	}
	if _, err := Parse(strings.Replace(workspaceTask, `"worktree"`, `"home"`, 1)); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), "must be one of issue, worktree, pod") {
		t.Errorf("reading workspace=\"home\" = %v, want ErrSchema naming the choices issue, worktree and pod", err)
	}
}
