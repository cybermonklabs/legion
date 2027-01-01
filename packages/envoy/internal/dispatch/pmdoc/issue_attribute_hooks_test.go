//go:build testhooks

package pmdoc

import (
	"errors"
	"strings"
	"testing"
)

func TestTheTaskIssueIsReadAtNAndCreatedFromALaterVersion(t *testing.T) {
	issue, versions := taskIssueVersions(t)
	requireReadFromAndWrittenFrom(t, issue, versions.Since, versions.CreatableSince,
		issueTask, strings.ReplaceAll(issueTask, "#child", "#another"))
	restore, err := UseManifestForTest(manifestAsOf(t, versions.CreatableSince))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	if _, err := ParseForWrite(issueTask, nil); err != nil {
		t.Fatalf("version %d creates issue: %v", versions.CreatableSince, err)
	}
}

func TestTheIssueAttributeIsUnknownToABuildOneVersionBack(t *testing.T) {
	_, versions := taskIssueVersions(t)
	restore, err := UseManifestForTest(manifestAsOf(t, versions.Since-1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	if _, err := VersionSource(issueTask); !errors.Is(err, ErrUnknownElement) {
		t.Fatalf("old version reader = %v", err)
	}
}

func taskIssueVersions(t *testing.T) (Element, BlockElementVersions) {
	t.Helper()
	issue := Element{Kind: AttributeElement, Block: "plan_task", Name: "issue"}
	versions, declared := issue.Versions()
	if !declared || versions.CreatableSince <= versions.Since {
		t.Fatalf("%s = %+v, %t; want a version that reads it before the one that creates it", issue, versions, declared)
	}
	return issue, versions
}
