//go:build testhooks

package api

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestExportSharedBM25Read(t *testing.T) {
	directory := os.Getenv("FORMD_EXPORT_DIR")
	if directory == "" {
		t.Skip("FORMD_EXPORT_DIR is not set")
	}
	if err := os.MkdirAll(directory, 0755); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name  string
		scope searchProjectScope
		limit int
	}{
		{"all", searchOneProject, 32000},
		{"two", searchSeveralProjects, 80000},
		{"one", searchOneProject, 160000},
		{"nine", searchOneProject, 356000},
	} {
		p := searchParameters{}
		if row.scope == searchSeveralProjects {
			p.projects = []string{"ALPHA", "BRAVO"}
		}
		statement, _ := p.bm25SharedRead(row.limit)
		path := filepath.Join(directory, row.name+"-D-code.sql")
		if err := os.WriteFile(path, []byte(statement), 0644); err != nil {
			t.Fatal(err)
		}
		fmt.Printf("FORMD_EXPORT_BEGIN %s\n%s\nFORMD_EXPORT_END\n", row.name, statement)
	}
}
