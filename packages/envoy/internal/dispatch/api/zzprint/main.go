//go:build testhooks

package main

import (
	"os"
	"path/filepath"

	"github.com/sjawhar/envoy/internal/dispatch/api/inbox"
)

func main() {
	for i, name := range []string{"every", "own", "known"} {
		if err := os.WriteFile(filepath.Join(os.Args[1], name+".sql"), []byte(inbox.AgentStatesSQLForTest[i]), 0o600); err != nil {
			panic(err)
		}
	}
	for i, name := range []string{"messages-every", "messages-seen", "messages-named-every", "messages-named-seen"} {
		if err := os.WriteFile(filepath.Join(os.Args[1], name+".sql"), []byte(inbox.MessageMarksSQLForTest()[i]), 0o600); err != nil {
			panic(err)
		}
	}
}
