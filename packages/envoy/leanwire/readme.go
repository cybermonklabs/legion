package leanwire

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	rowCell   = regexp.MustCompile(`\s*\|\s*`)
	backquote = regexp.MustCompile("`([^`]+)`")
	leanDecl  = regexp.MustCompile(`(?m)^(?:@\[[^\]]*\]\s*)?(?:private\s+|partial\s+|noncomputable\s+)*(?:def|structure|inductive|abbrev|theorem)\s+([^\s(:{\[]+)`)
)

type coverage struct {
	functions map[string][3]string
	files     map[string]bool
}

func readCoverage(t testing.TB, readme string) coverage {
	t.Helper()
	text, err := os.ReadFile(readme)
	if err != nil {
		t.Fatal(err)
	}
	c := coverage{functions: map[string][3]string{}, files: map[string]bool{}}
	for _, line := range strings.Split(string(text), "\n") {
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cells := rowCell.Split(strings.Trim(strings.TrimSpace(line), "|"), -1)
		if len(cells) < 3 {
			continue
		}
		switch first := strings.TrimSpace(cells[0]); {
		case strings.HasPrefix(first, "`") && strings.HasSuffix(first, "`") && len(cells) >= 4:
			name := strings.Trim(first, "`")
			c.functions[name] = [3]string{strings.TrimSpace(cells[1]), strings.TrimSpace(cells[2]), strings.TrimSpace(cells[3])}
			c.files[strings.TrimSpace(cells[1])] = true
		case strings.HasSuffix(first, ".go"):
			c.files[first] = true
		}
	}
	return c
}

func leanDefinitions(t testing.TB, dir string) map[string]bool {
	t.Helper()
	defs := map[string]bool{}
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".lake" {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".lean") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range leanDecl.FindAllStringSubmatch(string(src), -1) {
			defs[m[1]] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return defs
}

// CheckCoverage fails t for each of functions the README at readme gives no row, each row whose
// Lean cell names a definition no Lean file under leanDir holds or is a gap with no reason, and
// each of files no row names.
func CheckCoverage(t testing.TB, readme, leanDir string, functions, files []string) {
	t.Helper()
	c := readCoverage(t, readme)
	defs := leanDefinitions(t, leanDir)
	if len(c.functions) == 0 {
		t.Fatalf("%s holds no row of a Go function; it is unreadable rather than empty", readme)
	}
	for _, fn := range functions {
		row, ok := c.functions[fn]
		if !ok {
			t.Errorf("%s names no row for %s: give it the Lean definition that copies it, or a gap and its reason", readme, fn)
			continue
		}
		if row[1] == "gap" {
			if row[2] == "" {
				t.Errorf("%s calls %s a gap and gives no reason", readme, fn)
			}
			continue
		}
		names := backquote.FindAllStringSubmatch(row[1], -1)
		if len(names) == 0 {
			t.Errorf("%s gives %s neither a Lean definition in backquotes nor gap", readme, fn)
		}
		for _, m := range names {
			if !defs[m[1]] {
				t.Errorf("%s copies %s as %s, which no Lean file under %s defines", readme, fn, m[1], leanDir)
			}
		}
	}
	for _, f := range files {
		if !c.files[f] {
			t.Errorf("%s names no row for the file %s: name it beside the functions it holds, or as a file outside the copy with its reason", readme, f)
		}
	}
}
