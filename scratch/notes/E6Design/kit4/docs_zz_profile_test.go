//go:build testhooks

package docs

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/pprof"
	"testing"
)

func zzHeapProfile(t *testing.T, document, when string) {
	dir := os.Getenv("ZZ_PROF")
	if dir == "" {
		return
	}
	runtime.GC()
	runtime.GC()
	name := regexp.MustCompile(`[^A-Za-z0-9]+`).ReplaceAllString(document+"--"+when, "_")
	out, err := os.Create(filepath.Join(dir, name+".pb.gz"))
	if err != nil {
		t.Fatal(err)
	}
	if err := pprof.WriteHeapProfile(out); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}
