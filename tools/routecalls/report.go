package main

import (
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strings"
)

const countHead = "folder\tversion\tsetup\tmoved\ttests\tunjudged\tnamed\thelper"

func report(out io.Writer, sites []*site) {
	type row struct{ folder, version string }
	type count struct{ setup, moved, tests, unjudged, named, held int }
	rows := map[row]*count{}
	for _, s := range sites {
		key := row{path.Dir(s.file.name), s.version}
		if rows[key] == nil {
			rows[key] = &count{}
		}
		c := rows[key]
		verdict, reason := "left", s.reason
		switch s.kind {
		case setup:
			c.setup++
			if s.helper != "" {
				c.moved++
				verdict, reason = "moved", s.helper
			}
		case tests:
			c.tests++
		case unjudged:
			c.unjudged++
		case named:
			c.named++
			continue
		case held:
			c.held++
			continue
		}
		fmt.Fprintf(out, "%s %s:%d %s %s: %s\n", verdict, s.file.name, s.line(), s.kind, s.route, reason)
	}
	fmt.Fprintln(out, countHead)
	keys := slices.SortedFunc(maps.Keys(rows), func(a, b row) int {
		return strings.Compare(a.folder+"\t"+a.version, b.folder+"\t"+b.version)
	})
	for _, key := range keys {
		c := rows[key]
		fmt.Fprintf(out, "%s\t%s\t%d\t%d\t%d\t%d\t%d\t%d\n", key.folder, key.version, c.setup, c.moved, c.tests, c.unjudged, c.named, c.held)
	}
}

func (s *site) line() int { return s.file.pkg.Fset.Position(s.pos).Line }
