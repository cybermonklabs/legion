package main

import (
	"errors"
	"fmt"
	"go/format"
	"go/types"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var issueDependencyOwner = regexp.MustCompile(`(?m)("[[:alpha:]_][[:alnum:]_]*")},$`)

func (rw *rewriter) rewriteIssueDependencyLabelNames(root string, out fileChanges) error {
	path := filepath.Join(root, "tests", "issues", "issue_relations_test.go")
	src, err := externalSource(path, out)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	const header = `for _, route := range []struct{ method, path, owner string }{`
	const expectation = `route.owner + ".labels of type []string"`
	before, tail, found := strings.Cut(string(src), header)
	rows, after, closed := strings.Cut(tail, "\n\t} {")
	if !found || !closed || strings.Count(after, expectation) != 2 {
		return fmt.Errorf("%s: expected the issue dependency route table and its two labels diagnostics", path)
	}
	matching := issueDependencyOwner.FindAllStringSubmatchIndex(rows, -1)
	if len(matching) == 0 || len(matching) != strings.Count(strings.TrimSpace(rows), "\n")+1 {
		return fmt.Errorf("%s: expected a Go type name at the end of each issue dependency route row", path)
	}
	var table strings.Builder
	end := 0
	changed := false
	for _, match := range matching {
		name, _ := strconv.Unquote(rows[match[2]:match[3]])
		obj, ok := rw.p.types.Scope().Lookup(name).(*types.TypeName)
		if !ok {
			return fmt.Errorf("%s: no request body type named %s", path, name)
		}
		final := rw.renamed(obj)
		changed = changed || final != name
		table.WriteString(rows[end:match[3]])
		table.WriteString(", " + strconv.Quote(final))
		end = match[3]
	}
	if !changed {
		return nil
	}
	table.WriteString(rows[end:])
	const translatedHeader = `for _, route := range []struct{ method, path, owner, decodedOwner string }{`
	after = strings.ReplaceAll(after, expectation, `route.decodedOwner + ".labels of type []string"`)
	updated, err := format.Source([]byte(before + translatedHeader + table.String() + "\n\t} {" + after))
	if err != nil {
		return fmt.Errorf("format translated diagnostics in %s: %w", path, err)
	}
	out[path] = updated
	return nil
}
