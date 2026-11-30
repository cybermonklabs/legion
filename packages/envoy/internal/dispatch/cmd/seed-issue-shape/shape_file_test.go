package seedissueshape

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestASeedRefusesAShapeFileThatHoldsMoreThanTheShape runs TestSeedIssueShape as a person runs
// it, with a shape file that holds a second value after the shape, and wants the seed refused
// before it opens the database: a file of two shapes, or of a shape and anything after it, would
// otherwise seed the first value and read nothing of the rest. The database the run names answers
// nothing, so a run that reads the shape file and passes it fails at the open; the control, the
// same shape alone, shows that the run reaches the open, so a refusal is told from a pass.
func TestASeedRefusesAShapeFileThatHoldsMoreThanTheShape(t *testing.T) {
	shape, err := json.Marshal(checkedShape())
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	alone, trailing := filepath.Join(directory, "alone.json"), filepath.Join(directory, "trailing.json")
	if err := os.WriteFile(alone, shape, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(trailing, append(append(shape, '\n'), `{"docs": -1}`+"\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	seed := func(file string) string {
		child := exec.Command(os.Args[0], "-test.run=^TestSeedIssueShape$", "-test.count=1", "-test.v")
		child.Env = append(os.Environ(),
			databaseURLEnv+"=postgres://shape@127.0.0.1:1/none?sslmode=disable&connect_timeout=3",
			shapeFileEnv+"="+file)
		output, _ := child.CombinedOutput()
		return string(output)
	}
	if output := seed(alone); !strings.Contains(output, "open the database") {
		t.Fatalf("the shape alone, seeded into a database that answers nothing, did not fail at the open, so this test cannot tell a refused shape file from a passed one:\n%s", output)
	}
	output := seed(trailing)
	if !strings.Contains(output, "--- FAIL: TestSeedIssueShape") || strings.Contains(output, "open the database") {
		t.Errorf("a shape file that holds a second value after the shape was not refused before the seed opened the database:\n%s", output)
	}
}
