//go:build testhooks

package pmdoc

import (
	"encoding/json"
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
	var file struct {
		Types []struct {
			Name       string `json:"name"`
			Attributes map[string]struct {
				Since          int `json:"since"`
				CreatableSince int `json:"creatable_since"`
			} `json:"attributes"`
		} `json:"types"`
	}
	if err := json.Unmarshal(blockSchemaJSON, &file); err != nil {
		t.Fatalf("decode schema/blocks.json: %v", err)
	}
	for _, typ := range file.Types {
		declared, held := typ.Attributes[issue.Name]
		if typ.Name != issue.Block || !held {
			continue
		}
		versions := BlockElementVersions{Since: declared.Since, CreatableSince: declared.CreatableSince}
		if versions.Since == 0 || versions.CreatableSince <= versions.Since {
			t.Fatalf("schema/blocks.json gives %s since %d and creatable_since %d; want a version that reads it before the one that creates it",
				issue, versions.Since, versions.CreatableSince)
		}
		return issue, versions
	}
	t.Fatalf("schema/blocks.json declares no %s", issue)
	return issue, BlockElementVersions{}
}
