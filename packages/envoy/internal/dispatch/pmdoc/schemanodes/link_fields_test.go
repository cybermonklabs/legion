package schemanodes

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestEachLinkFieldOfTheBlockSchemaIsADeclaredLink(t *testing.T) {
	fields := pmdoc.LinkKinds()
	if len(fields) == 0 {
		t.Fatal("the block schema has no field that makes links")
	}
	for _, field := range fields {
		if _, declared := graphstore.DeclaredLink(field); !declared {
			t.Errorf("the block schema's field %q makes links, and internal/dispatch/graphstore/kinds.go declares no link of that name", field)
		}
	}
}
