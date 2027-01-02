package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
)

func join(args []string) error {
	args, err := expandParams(args)
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("unusedcheck join", flag.ContinueOnError)
	goos := fs.String("goos", "linux", "GOOS of the build constraints")
	goarch := fs.String("goarch", "amd64", "GOARCH of the build constraints")
	out := fs.String("out", "", "the joined report")
	var trees, files, claimed, reports listFlag
	fs.Var(&trees, "tree", "a directory whose packages `go list <directory>/...` names; repeated")
	fs.Var(&files, "file", "a file below a tree; repeated")
	fs.Var(&claimed, "claimed", "a source file of an analyzed package; repeated")
	fs.Var(&reports, "report", "the report of one analyzed package; repeated")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *out == "" || len(trees) == 0 {
		return fmt.Errorf("join needs -out and -tree")
	}

	ctxt := buildContext(*goos, *goarch)
	analyzed := map[string]bool{}
	for _, file := range claimed {
		analyzed[file] = true
	}
	var unread []string
	for _, file := range files {
		if analyzed[file] || !listed(trees, file) {
			continue
		}
		ok, err := builds(&ctxt, file)
		if err != nil {
			return err
		}
		if ok {
			unread = append(unread, file)
		}
	}
	if len(unread) > 0 {
		slices.Sort(unread)
		return fmt.Errorf("go builds these files, and no go_library that the analysis reads holds them: %s", strings.Join(unread, ", "))
	}

	seen := map[string]bool{}
	var lines []string
	for _, report := range reports {
		data, err := os.ReadFile(report)
		if err != nil {
			return err
		}
		for line := range strings.Lines(string(data)) {
			line = strings.TrimSuffix(line, "\n")
			if line != "" && !seen[line] {
				seen[line] = true
				lines = append(lines, line)
			}
		}
	}
	slices.SortFunc(lines, compareFindings)
	f, err := os.Create(*out)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	for _, line := range lines {
		fmt.Fprintln(w, line)
	}
	if err := w.Flush(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func listed(trees []string, file string) bool {
	for _, tree := range trees {
		rest, ok := strings.CutPrefix(file, tree+"/")
		if !ok {
			continue
		}
		parts := strings.Split(rest, "/")
		for _, dir := range parts[:len(parts)-1] {
			if dir == "testdata" || dir == "vendor" || strings.HasPrefix(dir, ".") || strings.HasPrefix(dir, "_") {
				return false
			}
		}
		return true
	}
	return false
}

func compareFindings(a, b string) int {
	fileA, lineA, columnA := findingKey(a)
	fileB, lineB, columnB := findingKey(b)
	if c := strings.Compare(fileA, fileB); c != 0 {
		return c
	}
	if lineA != lineB {
		return lineA - lineB
	}
	if columnA != columnB {
		return columnA - columnB
	}
	return strings.Compare(a, b)
}

func findingKey(line string) (string, int, int) {
	parts := strings.SplitN(line, ":", 4)
	if len(parts) < 4 {
		return line, 0, 0
	}
	row, _ := strconv.Atoi(parts[1])
	column, _ := strconv.Atoi(parts[2])
	return parts[0], row, column
}
