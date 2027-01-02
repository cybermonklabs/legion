package pmdoc

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestATableCellsColspanHasOneTypeInEveryTree(t *testing.T) {
	t.Parallel()
	read, decoded := readAndDecodedTable(t)
	a := cellColspan(t, firstTableCell(read))
	b := cellColspan(t, firstTableCell(decoded))
	if reflect.TypeOf(a) != reflect.TypeOf(b) {
		t.Errorf("colspan types: read %T, decoded %T; want the same Go type", a, b)
	}
	if number := reflect.TypeFor[float64](); !reflect.TypeOf(a).ConvertibleTo(number) || !reflect.TypeOf(b).ConvertibleTo(number) ||
		reflect.ValueOf(a).Convert(number).Float() != 1 || reflect.ValueOf(b).Convert(number).Float() != 1 {
		t.Errorf("colspan values: read %v, decoded %v; want 1 in both trees", a, b)
	}
}

func TestTheParsedAndTheDecodedTableTreesAreEqual(t *testing.T) {
	t.Parallel()
	read, decoded := readAndDecodedTable(t)
	if !read.Equal(decoded) {
		t.Error("Equal: read and decoded table trees differ")
	}
	if !read.EqualWithBlockIDs(decoded) {
		t.Error("EqualWithBlockIDs: read and decoded table trees differ")
	}
}

func readAndDecodedTable(t *testing.T) (*Node, *Node) {
	t.Helper()
	_, fragment := writeTree(t, recorded(t, "| a | b |\n| - | - |\n| 1 | 2 |\n"), crdt.WithClientID(1))
	read, err := Read(fragment)
	if err != nil {
		t.Fatalf("read the tree from Yjs: %v", err)
	}
	wire, err := json.Marshal(read.toDisplayJSON())
	if err != nil {
		t.Fatalf("encode the display tree: %v", err)
	}
	decoded, err := FromJSON(wire)
	if err != nil {
		t.Fatalf("decode the display tree: %v", err)
	}
	fillSchemaDefaults(decoded)
	return read, decoded
}

func firstTableCell(node *Node) *Node {
	if node.Type == "table_cell" {
		return node
	}
	for _, child := range node.Children {
		if cell := firstTableCell(child); cell != nil {
			return cell
		}
	}
	return nil
}

func cellColspan(t *testing.T, cell *Node) any {
	t.Helper()
	if cell == nil {
		t.Fatal("the tree has no table_cell")
	}
	attrs := reflect.ValueOf(cell.Attrs)
	switch attrs.Kind() {
	case reflect.Map:
		if value := attrs.MapIndex(reflect.ValueOf("colspan")); value.IsValid() && !value.IsNil() {
			return value.Interface()
		}
	case reflect.Struct:
		core := attrs.FieldByName("Core")
		if core.Kind() == reflect.Interface && !core.IsNil() {
			core = core.Elem()
			for index := range core.NumField() {
				if core.Type().Field(index).Tag.Get("attr") == "colspan" {
					values := core.Field(index).MethodByName("Get").Call(nil)
					if values[1].Bool() {
						return values[0].Interface()
					}
					break
				}
			}
		}
	}
	t.Fatalf("table_cell in attribute shape %v does not hold colspan", attrs.Type())
	return nil
}
