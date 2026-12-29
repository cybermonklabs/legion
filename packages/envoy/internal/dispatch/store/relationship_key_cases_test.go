package store

import (
	"testing"
)

func relationshipSurfaceRelations(t *testing.T) []string {
	t.Helper()
	names := RowSecurityRelations("relationships")
	if len(names) == 0 {
		t.Fatal("the canonical inventory assigns no relation to relationships")
	}
	for _, name := range names {
		if _, found := RowSecurityClasses[name]; !found {
			t.Fatalf("allocated relation %s has no row-security class", name)
		}
	}
	return names
}
