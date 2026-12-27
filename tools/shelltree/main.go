package main

import (
	"bytes"
	"fmt"
	"io"
	"os"

	"mvdan.cc/sh/v3/syntax"
	"mvdan.cc/sh/v3/syntax/typedjson"
)

func main() {
	if err := printTree(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func printTree(script io.Reader, tree io.Writer) error {
	text, err := io.ReadAll(script)
	if err != nil {
		return err
	}
	node, err := syntax.NewParser(syntax.KeepComments(true), syntax.Variant(syntax.LangBash)).Parse(bytes.NewReader(text), "")
	if err != nil {
		return err
	}
	return typedjson.Encode(tree, node)
}
