package rtswitch

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteToolchain(t *testing.T) {
	file, err := os.OpenFile(filepath.Join(os.Getenv("RT_ROOT"), "go.work"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteString("\ntoolchain go1.28rc1\n"); err != nil {
		t.Fatal(err)
	}
	t.Log("rt-switch: wrote toolchain go1.28rc1 into go.work")
}
