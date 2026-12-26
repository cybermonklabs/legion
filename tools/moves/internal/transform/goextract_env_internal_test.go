package transform

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestStandardExportsEnvKeepsTheCacheHelperOnlyOnTheFirstTry(t *testing.T) {
	environ := []string{"GOCACHEPROG='seedcache' '/seed'", "GOOS=plan9", "GOROOT=/elsewhere", "PATH=/bin"}
	for _, tc := range []struct {
		cacheProg bool
		want      string
	}{
		{true, "GOCACHEPROG='seedcache' '/seed'"},
		{false, ""},
	} {
		env := standardExportsEnv(environ, tc.cacheProg)
		var got string
		for _, setting := range env {
			if strings.HasPrefix(setting, "GOCACHEPROG=") {
				got = setting
			}
			if strings.HasPrefix(setting, "GOOS=") || strings.HasPrefix(setting, "GOROOT=") {
				t.Errorf("cacheProg %v: kept %q", tc.cacheProg, setting)
			}
		}
		if got != tc.want {
			t.Errorf("cacheProg %v: GOCACHEPROG kept %q, want %q", tc.cacheProg, got, tc.want)
		}
		if !slices.Contains(env, "PATH=/bin") || !slices.Contains(env, "GOFLAGS=") || !slices.Contains(env, "CGO_ENABLED=0") {
			t.Errorf("cacheProg %v: %q", tc.cacheProg, env)
		}
	}
}

func TestStandardExportsKeepOnlyTheSeedcacheHelper(t *testing.T) {
	ours := "'/runfiles/seedcache' '/runfiles/go_stdlib_cache'"
	for _, tc := range []struct {
		name    string
		environ []string
		want    string
	}{
		{"the seedcache helper with-tools.sh set is kept",
			[]string{"GOCACHEPROG=" + ours, "SEEDCACHE_GOCACHEPROG=" + ours}, "GOCACHEPROG=" + ours},
		{"a foreign inherited helper is stripped",
			[]string{"GOCACHEPROG=/usr/local/bin/remote-cache"}, ""},
		{"a foreign helper is stripped even beside the seedcache name",
			[]string{"GOCACHEPROG=/usr/local/bin/remote-cache", "SEEDCACHE_GOCACHEPROG=" + ours}, ""},
		{"an empty name trusts nothing",
			[]string{"GOCACHEPROG=", "SEEDCACHE_GOCACHEPROG="}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			for _, setting := range standardExportsEnv(tc.environ, seedcacheHelper(tc.environ)) {
				if strings.HasPrefix(setting, "GOCACHEPROG=") {
					got = setting
				}
			}
			if got != tc.want {
				t.Errorf("GOCACHEPROG kept %q, want %q", got, tc.want)
			}
		})
	}
}

func TestExportsOnDiskNeedsEveryExportFile(t *testing.T) {
	dir := t.TempDir()
	present := filepath.Join(dir, "io.a")
	if err := os.WriteFile(present, []byte("export data"), 0o444); err != nil {
		t.Fatal(err)
	}
	if !exportsOnDisk(map[string]string{"io": present}) {
		t.Error("an export file that exists: want true")
	}
	if exportsOnDisk(map[string]string{"io": present, "fmt": filepath.Join(dir, "gone.a")}) {
		t.Error("an export file a cache helper no longer keeps: want false, so go list runs again without the helper")
	}
	if exportsOnDisk(map[string]string{"io": dir}) {
		t.Error("a directory where an export file should be: want false")
	}
}

func TestDecodeStandardExportsReportsAPackageError(t *testing.T) {
	out := []byte(`{"ImportPath":"io","Export":"/cache/io.a","Standard":true}
{"ImportPath":"unsafe","Standard":true}
{"ImportPath":"fmt","Standard":true,"Error":{"Err":"GOCACHEPROG: put failed"}}
`)
	exports, failed, err := decodeStandardExports(out)
	if err != nil {
		t.Fatal(err)
	}
	if !failed {
		t.Error("a package record with an Error: want failed, so go list runs again without the helper")
	}
	if len(exports) != 1 || exports["io"] != "/cache/io.a" {
		t.Errorf("exports: %v", exports)
	}
	_, failed, err = decodeStandardExports([]byte(`{"ImportPath":"unsafe","Standard":true}`))
	if err != nil || failed {
		t.Errorf("unsafe, which has no export file and no error: failed %v, %v", failed, err)
	}
}
