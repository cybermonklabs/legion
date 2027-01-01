//go:build testhooks

package store

import (
	"strings"
	"testing"
)

func TestARowOfARepositoryHasNoMetadataWhileNoRelationRecordsItsProject(t *testing.T) {
	t.Parallel()
	refused := 0
	for name, entry := range RowSecurityClasses {
		if !entry.OfRepository || entry.sourceRuled() {
			continue
		}
		refused++
		if _, err := RowSecurityMetadataFor(RowSecurityClasses, name); err == nil || !strings.Contains(err.Error(), "no relation records that project") {
			t.Errorf("RowSecurityMetadataFor(%s) answers %v, want a refusal that says no relation records the project of its repository", name, err)
		}
	}
	if refused == 0 {
		t.Fatal("no entry of RowSecurityClasses belongs to its repository's project")
	}
}
