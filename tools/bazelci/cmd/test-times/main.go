package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

const usage = "usage: test-times table --pack-runs <ids> --artifacts <dir> [flags]\n" +
	"       test-times supplement --runs <ids> --artifacts <dir> [--root <checkout>] [--out <file>]\n" +
	"       test-times reach --labels <file> --times <test-times.json>\n"

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	switch {
	case len(args) > 0 && args[0] == "table":
		return runTable(args[1:], stdout, stderr)
	case len(args) > 0 && args[0] == "supplement":
		return runSupplement(args[1:], stdout, stderr)
	case len(args) > 0 && args[0] == "reach":
		return runReach(args[1:], stdout, stderr)
	}
	fmt.Fprint(stderr, usage)
	return 2
}

func defaultRoot() string {
	if root := os.Getenv("BUILD_WORKSPACE_DIRECTORY"); root != "" {
		return root
	}
	root, _ := os.Getwd()
	return root
}

func fromWorkingDirectory(path string) string {
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	if dir := os.Getenv("BUILD_WORKING_DIRECTORY"); dir != "" {
		return filepath.Join(dir, path)
	}
	return path
}

var runID = regexp.MustCompile(`^[1-9][0-9]*$`)

type runIDs []string

func (r *runIDs) String() string { return strings.Join(*r, ",") }

func (r *runIDs) Set(value string) error {
	for _, field := range strings.FieldsFunc(value, func(c rune) bool { return c == ',' || unicode.IsSpace(c) }) {
		if !runID.MatchString(field) {
			return fmt.Errorf("%q is not a run id", field)
		}
		*r = append(*r, field)
	}
	return nil
}
