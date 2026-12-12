package seedissueshape

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

// TestASeedRefusesAShapeFileThatHoldsMoreThanTheShape holds readShape, the read of the shape file
// a seed makes before it opens the database, to refusing a file that holds anything after the
// shape: a file of two shapes, or of a shape and anything after it, would otherwise seed the first
// value and read nothing of the rest. It is refused a second value after the shape, and a stray
// `]`, which a read that asked only whether another value follows (json.Decoder.More) would take
// for the file's end. The control is the same shape alone, ending in a newline as an editor or jq
// writes one, so each refused file differs from it only by the value after the shape. It is read
// as the shape it was written from, so a refusal is told from a read that refuses every file.
func TestASeedRefusesAShapeFileThatHoldsMoreThanTheShape(t *testing.T) {
	t.Parallel()
	shape, err := json.Marshal(checkedShape())
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	// write is the path of a file of directory named name that holds content.
	write := func(name string, content []byte) string {
		t.Helper()
		path := filepath.Join(directory, name)
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	if read, err := readShape(write("alone.json", slices.Concat(shape, []byte("\n")))); err != nil || !reflect.DeepEqual(read, checkedShape()) {
		t.Fatalf("readShape of the shape alone = %+v, %v; want %+v and no error, so this test cannot tell a refused shape file from a read one",
			read, err, checkedShape())
	}
	for _, file := range []struct{ name, holds, after string }{
		{"second.json", "a second value", `{"docs": -1}`},
		{"bracket.json", "a stray ]", `]`},
	} {
		path := write(file.name, slices.Concat(shape, []byte("\n"+file.after+"\n")))
		if read, err := readShape(path); err == nil {
			t.Errorf("readShape of a shape file that holds %s after the shape = %+v and no error; want the file refused", file.holds, read)
		}
	}
}
