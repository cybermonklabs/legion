//go:build ignore

package main

import (
	"fmt"
	"strings"
)

func main() { run("split", split) }

func split(input string, registry table) (string, error) {
	files, err := splitFiles(input, registry)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	for _, file := range files {
		fmt.Fprintf(&out, "%s\x00%s\x00", file.path, file.content)
	}
	return out.String(), nil
}
