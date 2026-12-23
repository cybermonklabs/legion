//go:build testhooks

package pmdoc

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// plan_task's workspace, where the task works, is read from version 22 and created from 24, the
// provisional version of the writer raise that lands with its reader. Builds of 22 and 23 read a
// stored task that names one, edit beside it, and refuse a write that puts one into a document
// that holds none; a build of 24 writes one; a build of 21 does not know it (ErrUnknownElement,
// answered 409 DOC_NEWER_CONTENT).
//
//nolint:paralleltest // it installs the process-wide manifest at each version from 21 to 24.
func TestTheTaskWorkspaceIsReadAtNAndCreatedFromALaterVersion(t *testing.T) {
	const since, creates = 22, 24
	requireReadFromAndWrittenFrom(t, Element{Kind: AttributeElement, Block: "plan_task", Name: "workspace"}, since, creates,
		workspaceTask, strings.ReplaceAll(workspaceTask, "#build", "#review"))
}

// This build reads a task's workspace, one of issue, worktree and pod with no default, and refuses
// a write that puts one into a document that holds none: no build may create it before every Legion
// daemon that reads plans from this Dispatch places a task by it. A test process told to create
// what the manifest stages (CreateStagedForTest, DISPATCH_TEST_CREATE_STAGED=1) takes that write.
//
//nolint:paralleltest // it makes this process create the staged elements for a while.
func TestThisBuildReadsATasksWorkspaceAndRefusesToCreateIt(t *testing.T) {
	refusal := `this Dispatch build reads attribute "workspace" of typed block "plan_task" but cannot write it yet`
	if _, err := ParseForWrite(workspaceTask, nil); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), refusal) {
		t.Fatalf("this build writing a task whose workspace is \"worktree\" into no document = %v, want ErrSchema saying %q", err, refusal)
	}
	if _, err := ParseForWrite(workspaceTask, nil); !strings.Contains(err.Error(), "once Dispatch serves block schema version 24") {
		t.Errorf("the refusal of a task's workspace = %v, want it to name block schema version 24, the version that creates it", err)
	}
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
		if _, err := ParseForWrite(markdown, nil); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), refusal) {
			t.Errorf("this build writing a task whose workspace is %q into no document = %v, want ErrSchema saying %q", value, err, refusal)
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

	restore := CreateStagedForTest()
	t.Cleanup(restore)
	if _, err := ParseForWrite(workspaceTask, nil); err != nil {
		t.Errorf("a test process told to create staged elements writing a task's workspace into no document = %v, want it taken", err)
	}
	restore()
}

// workspaceTask is a plan task that asks for a working copy of its own.
const workspaceTask = ":::plan_task{#build steps=\"implementer\" workspace=\"worktree\"}\nBuild the parser.\n:::\n"
