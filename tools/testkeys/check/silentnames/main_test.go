package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const source = `package p

import "testing"

const (
	prefix = "of a "
	whole  = prefix + "constant"
)

func TestA(t *testing.T) {
	t.Run("plain name", one)
	t.Run(whole, one)
	t.Run("", one)
	t.Run("a/b", func(t *testing.T) { t.Run("inner", one) })
	wrap(t, "wrapped", func(t *testing.T) {})
	for _, name := range []string{"computed"} {
		t.Run(name, one)
	}
}

func TestB(t *testing.T) { t.Run("only in B", one) }

func helper(t *testing.T) { t.Run("helped", one) }

func BenchmarkA(b *testing.B) { b.Run("a benchmark", nil) }

func TestLocal(t *testing.T) {
	const name = "a constant of TestLocal alone"
	t.Log(name)
}
`

const all = `TestA	0
TestA/plain_name	0
TestA/of_a_constant	not reusable: a reason
TestA/#00	0
TestA/a/b	0
TestA/a/b/inner	0
?example.com/p/p_test.go:15/wrapped	not reusable: a reason
TestB/only_in_B	0
TestB/helped	0
group not a name
`

// Each line that is taken away leaves its name without one, and the check says which.
func TestANameWithoutALineIsListed(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "p_test.go"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tagged_test.go"), []byte("//go:build special\n\npackage p\n\nimport \"testing\"\n\nfunc TestC(t *testing.T) { t.Run(\"tagged\", one) }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		without, instead, tags, want string
		silent                       int
	}{
		{"", "", "", "8 constant names", 0},
		{"", "", "special", "tagged_test.go:7\ttagged\n", 1},
		{"TestA/plain_name", "", "", "p_test.go:11\tplain name\n", 1},
		{"TestA/of_a_constant", "", "", "p_test.go:12\tof a constant\n", 1},
		{"TestA/#00", "", "", "p_test.go:13\t\n", 1},
		{"TestA/a/b/inner", "", "", "p_test.go:14\tinner\n", 1},
		{"?example.com/p/p_test.go:15/wrapped", "?example.com/p/p_test.go:16/wrapped", "", "p_test.go:15\twrapped\n", 1},
		{"TestB/only_in_B", "TestA/only_in_B", "", "p_test.go:21\tonly in B\n", 1},
		{"TestB/helped", "", "", "p_test.go:23\thelped\n", 1},
	} {
		keys := all
		if tc.without != "" {
			keys = strings.Replace(all, tc.without+"\t", tc.instead+"\t", 1)
		}
		var out strings.Builder
		silent, err := run(&out, strings.NewReader(keys), dir, strings.Split(tc.tags, ","))
		if err != nil {
			t.Fatal(err)
		}
		if silent != tc.silent || !strings.Contains(out.String(), tc.want) {
			t.Errorf("without %q and with the tags %q it lists %d names: %q, want %d with %q", tc.without, tc.tags, silent, out.String(), tc.silent, tc.want)
		}
	}
	if _, err := run(&strings.Builder{}, strings.NewReader(""), dir, nil); err == nil {
		t.Error("an empty input passes, want an error")
	}
}
