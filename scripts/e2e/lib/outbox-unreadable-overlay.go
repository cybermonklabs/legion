//go:build ignore

// outbox-unreadable-overlay rewrites daemon imports in a copied Go source file.
package main

import (
	"bytes"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
)

func main() {
	if len(os.Args) != 6 || os.Args[1] != "--" {
		fmt.Fprintln(os.Stderr, "usage: outbox-unreadable-overlay -- SOURCE DESTINATION HEAD_PREFIX BASE_PREFIX")
		os.Exit(2)
	}
	if err := rewrite(os.Args[2], os.Args[3], os.Args[4], os.Args[5]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func rewrite(source, destination, head, base string) error {
	text, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	if head != base {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, source, text, parser.ImportsOnly)
		if err != nil {
			return err
		}
		var out bytes.Buffer
		out.Grow(len(text))
		last := 0
		for _, entry := range file.Imports {
			path, err := strconv.Unquote(entry.Path.Value)
			if err != nil {
				return err
			}
			if !strings.HasPrefix(path, head+"/") {
				continue
			}
			start := fset.Position(entry.Path.Pos()).Offset
			end := fset.Position(entry.Path.End()).Offset
			rewritten := base + path[len(head):]
			literal := strconv.Quote(rewritten)
			if entry.Path.Value[0] == '`' {
				literal = "`" + rewritten + "`"
			}
			out.Write(text[last:start])
			out.WriteString(literal)
			last = end
		}
		out.Write(text[last:])
		text = out.Bytes()
	}
	return os.WriteFile(destination, text, 0o644)
}
