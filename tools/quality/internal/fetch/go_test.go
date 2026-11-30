package fetch

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// goStub is a go command that answers `go env GOROOT` with the directory above its own bin
// directory, only when GOTOOLCHAIN asks for go<main.want>, and `go env GOVERSION` with
// main.report, only under GOTOOLCHAIN=local.
const goStub = `package main

import (
	"fmt"
	"os"
	"path/filepath"
)

var want, report string

func main() {
	exe, err := os.Executable()
	if err != nil || len(os.Args) != 3 || os.Args[1] != "env" {
		fmt.Fprintln(os.Stderr, "stub go: unexpected call", os.Args, err)
		os.Exit(2)
	}
	toolchain := os.Getenv("GOTOOLCHAIN")
	switch os.Args[2] {
	case "GOROOT":
		if toolchain != "go"+want {
			fmt.Fprintln(os.Stderr, "stub go: GOTOOLCHAIN is", toolchain)
			os.Exit(2)
		}
		fmt.Println(filepath.Dir(filepath.Dir(exe)))
	case "GOVERSION":
		if toolchain != "local" {
			fmt.Fprintln(os.Stderr, "stub go: GOTOOLCHAIN is", toolchain)
			os.Exit(2)
		}
		fmt.Println(report)
	default:
		os.Exit(2)
	}
}
`

// stubGo puts on PATH, alone, a go whose GOROOT is the directory it returns and which reports
// itself as report when asked for want.
func stubGo(t *testing.T, want, report string) string {
	t.Helper()
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	buildStub(t, bin, "go", goStub, map[string]string{"want": want, "report": report})
	t.Setenv("PATH", bin)
	return root
}

func TestExactGoAndBunMismatch(t *testing.T) {
	t.Run("go-version-file reads as setup-go reads it", func(t *testing.T) {
		cases := []struct{ name, mod, want string }{
			{"the go line alone", "module x\n\ngo 1.27.3\n", "1.27.3"},
			{"a toolchain line wins over the go line", "module x\n\ngo 1.27.3\n\ntoolchain go1.27.4\n", "1.27.4"},
			{"a toolchain line before the go line", "module x\ntoolchain go1.28rc1\ngo 1.27.3\n", "1.28rc1"},
			{"toolchain default is no release, so the go line", "module x\n\ngo 1.27.3\ntoolchain default\n", "1.27.3"},
			{"a go line without a patch reads as written", "module x\n\ngo 1.27\n", "1.27"},
		}
		for _, tc := range cases {
			got, err := GoVersionFromMod([]byte(tc.mod))
			if err != nil || got != tc.want {
				t.Errorf("%s: GoVersionFromMod = %q, %v; want %q", tc.name, got, err, tc.want)
			}
		}
		for name, mod := range map[string]string{
			"no go line":         "module x\n",
			"an indented go":     "module x\n  go 1.27.3\n",
			"a go without space": "module x\ngo1.27.3\n",
			"a commented go":     "module x\n// go 1.27.3\n",
			"empty":              "",
		} {
			if got, err := GoVersionFromMod([]byte(mod)); err == nil {
				t.Errorf("%s: GoVersionFromMod = %q, want an error", name, got)
			}
		}
	})

	t.Run("the exact Go is returned with GOTOOLCHAIN=local", func(t *testing.T) {
		root := stubGo(t, "1.27.3", "go1.27.3")
		tool, err := Cache{Dir: t.TempDir()}.Go(context.Background(), "1.27.3")
		if err != nil {
			t.Fatalf("Go: %v", err)
		}
		if tool.Bin != filepath.Join(root, "bin") || tool.Version != "1.27.3" || tool.Name != "go" {
			t.Fatalf("Go = %+v, want go 1.27.3 at %s", tool, filepath.Join(root, "bin"))
		}
		if !slices.Contains(tool.Env, "GOTOOLCHAIN=local") || !slices.Contains(tool.Env, "GOROOT="+root) {
			t.Fatalf("Go's Env is %q, want GOTOOLCHAIN=local and GOROOT=%s", tool.Env, root)
		}
	})

	for _, report := range []string{"go1.28.0", "go1.26.5", "go1.27.3-custom"} {
		t.Run("a Go that reports "+report+" is refused", func(t *testing.T) {
			stubGo(t, "1.27.3", report)
			_, err := Cache{Dir: t.TempDir()}.Go(context.Background(), "1.27.3")
			if err == nil || !strings.Contains(err.Error(), report) || !strings.Contains(err.Error(), "go1.27.3") {
				t.Fatalf("Go = %v, want a refusal naming %s and go1.27.3", err, report)
			}
		})
	}

	t.Run("no go on PATH is refused", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		_, err := Cache{Dir: t.TempDir()}.Go(context.Background(), "1.27.3")
		if err == nil || !strings.Contains(err.Error(), "no go") {
			t.Fatalf("Go = %v, want a refusal saying no go is on PATH", err)
		}
	})

	for _, version := range []string{"", "1.27", "1", "go1.27.3", "1.27.3 ", "latest", "1.27.x"} {
		t.Run("the unresolved version "+strconv.Quote(version)+" is refused", func(t *testing.T) {
			stubGo(t, version, "go"+version)
			if _, err := (Cache{Dir: t.TempDir()}).Go(context.Background(), version); err == nil {
				t.Fatalf("Go(%q) was accepted, want a refusal", version)
			}
		})
	}

	t.Run("bun", bunMismatch)
}
