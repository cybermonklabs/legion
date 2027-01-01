//go:build testhooks

package main

import (
	"os"
	"path/filepath"

	"github.com/sjawhar/envoy/internal/dispatch/api/inbox"
)

func main() {
	for name, statement := range inbox.MarksSQLForTest() {
		if err := os.WriteFile(filepath.Join(os.Args[1], name+".sql"), []byte(statement), 0o600); err != nil {
			panic(err)
		}
	}
}
