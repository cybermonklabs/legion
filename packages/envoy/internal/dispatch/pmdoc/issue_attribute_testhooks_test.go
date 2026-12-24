//go:build testhooks

package pmdoc

import (
	"errors"
	"strings"
	"testing"
)

// plan_task's issue is read from version 17, N, and created from version 19, the version that
// writes it. Builds of 17 and 18 read it and refuse to create it, and a build of 19 creates it
// (TestThisBuildCreatesTheDecisionGroupAndTheFiveElementsOf19 holds this build to that).
func TestTheTaskIssueIsReadAtNAndCreatedFromALaterVersion(t *testing.T) {
	const creates = 19
	requireReadFromAndWrittenFrom(t, Element{Kind: AttributeElement, Block: "plan_task", Name: "issue"}, 17, creates,
		issueTask, strings.ReplaceAll(issueTask, "#child", "#another"))
	restore, err := UseManifestForTest(manifestAsOf(t, creates))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	if _, err := ParseForWrite(issueTask, nil); err != nil {
		t.Fatalf("version %d creates issue: %v", creates, err)
	}
}

func TestTheIssueAttributeIsUnknownToABuildOneVersionBack(t *testing.T) {
	restore, err := UseManifestForTest(manifestAsOf(t, 16))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	if _, err := VersionSource(issueTask); !errors.Is(err, ErrUnknownElement) {
		t.Fatalf("old version reader = %v", err)
	}
}
