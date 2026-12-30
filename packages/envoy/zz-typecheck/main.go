package main

import (
	"fmt"
	"os"

	"golang.org/x/tools/go/packages"
)

func main() {
	cfg := &packages.Config{Tests: true, BuildFlags: os.Args[2:], Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedImports | packages.NeedTypes | packages.NeedSyntax | packages.NeedTypesInfo | packages.NeedDeps}
	found, err := packages.Load(cfg, os.Args[1])
	if err != nil {
		fmt.Println(err)
		os.Exit(2)
	}
	bad := 0
	for _, p := range found {
		fmt.Println(p.ID, len(p.Syntax), "files", len(p.Errors), "errors")
		for i, e := range p.Errors {
			if i < 12 {
				fmt.Println("  ", e)
			}
			bad++
		}
	}
	if bad > 0 {
		os.Exit(1)
	}
}
