// Command check-comment-citations reads a JSON array of Go sources, each {"path", "text"}, on
// stdin, and prints as JSON each path's comment text by line number, as go/scanner finds it, for
// check-comment-citations.ts. Run it alone: GOWORK=off go run scripts/check-comment-citations.go.
package main

import (
	"encoding/json"
	"fmt"
	"go/scanner"
	"go/token"
	"os"
	"strings"
)

type source struct {
	Path string `json:"path"`
	Text string `json:"text"`
}

func main() {
	var sources []source
	if err := json.NewDecoder(os.Stdin).Decode(&sources); err != nil {
		fmt.Fprintf(os.Stderr, "check-comment-citations.go: reading stdin: %v\n", err)
		os.Exit(2)
	}
	files := token.NewFileSet()
	comments := make(map[string]map[int]string, len(sources))
	for _, src := range sources {
		lines := map[int]string{}
		file := files.AddFile(src.Path, -1, len(src.Text))
		var s scanner.Scanner
		s.Init(file, []byte(src.Text), nil, scanner.ScanComments)
		for {
			pos, tok, lit := s.Scan()
			if tok == token.EOF {
				break
			}
			if tok != token.COMMENT {
				continue
			}
			first := file.PositionFor(pos, false).Line
			for offset, part := range strings.Split(lit, "\n") {
				lines[first+offset] += part
			}
		}
		comments[src.Path] = lines
	}
	if err := json.NewEncoder(os.Stdout).Encode(comments); err != nil {
		fmt.Fprintf(os.Stderr, "check-comment-citations.go: writing stdout: %v\n", err)
		os.Exit(2)
	}
}
