package displaymodel_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// TestATypeThatWritesItsOwnJSONStatesItInAnOperationsDocument: Huma reads neither type's Go form, and states
// for each the schema that the route table's emitter does.
func TestATypeThatWritesItsOwnJSONStatesItInAnOperationsDocument(t *testing.T) {
	t.Parallel()
	for _, held := range []interface{ JSONSchemaBytes() ([]byte, error) }{displaymodel.DisplayTree(nil), model.TextScope{}} {
		tabled, err := held.JSONSchemaBytes()
		if err != nil {
			t.Fatal(err)
		}
		stated, err := json.Marshal(routing.NewRegistry(nil).Schema(reflect.TypeOf(held), true, ""))
		if err != nil {
			t.Fatal(err)
		}
		var want, got map[string]any
		if err := json.Unmarshal(tabled, &want); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(stated, &got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("Huma states %T as %s, want %s", held, stated, tabled)
		}
	}
}
