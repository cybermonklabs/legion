//go:build testhooks

package pmdoc

import (
	"errors"
	"strings"
	"testing"
)

// plan_task's issue is read from version 17, N, and created only from the version after this
// build's: this build is not its writer, and a raise of the version by a change that is not an
// element's writer sets that element's creatable_since to the new version plus one.
func TestTheTaskIssueIsReadAtNAndCreatedFromALaterVersion(t *testing.T) {
	creates := SchemaVersion() + 1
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
