//go:build ignore

package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	root := os.Args[1]
	read := func(name string) string {
		text, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			log.Fatal(err)
		}
		return string(text)
	}

	var out strings.Builder
	out.WriteString("// Code generated from skills/plain-words by go generate. DO NOT EDIT.\n\npackage plainwords\n")
	write := func(name, text string) {
		fmt.Fprintf(&out, "\nconst %s = ", name)
		sep := ""
		for line := range strings.SplitAfterSeq(text, "\n") {
			if line != "" {
				fmt.Fprintf(&out, "%s%q", sep, line)
				sep = " +\n\t"
			}
		}
		if sep == "" {
			out.WriteString(`""`)
		}
		out.WriteByte('\n')
	}

	write("skillFile", read("SKILL.md"))
	write("patternReferences", strings.Join([]string{
		read("references/patterns.md"),
		read("references/presentation.md"),
		read("references/editing.md"),
	}, "\n"))
	write("terminologyReference", read("references/terminology.md"))
	if err := os.WriteFile("skill_generated.go", []byte(out.String()), 0644); err != nil {
		log.Fatal(err)
	}
}
