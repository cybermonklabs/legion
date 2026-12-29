//go:build ignore

package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
)

type rules struct {
	Allow []string `json:"allow"`
	Deny  []string `json:"deny,omitempty"`
}

type grant struct {
	Publish   rules `json:"publish"`
	Subscribe rules `json:"subscribe"`
}

func of(p core.Permissions) grant {
	return grant{
		Publish:   rules{Allow: p.Publish.Allow, Deny: p.Publish.Deny},
		Subscribe: rules{Allow: p.Subscribe.Allow, Deny: p.Subscribe.Deny},
	}
}

func main() {
	if len(os.Args) != 2 || os.Args[1] == "" {
		fmt.Fprintln(os.Stderr, "usage: go run ./live-rig-grants.go <machine id>")
		os.Exit(2)
	}
	machine := os.Args[1]
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(map[string]any{
		"machine":  machine,
		"listener": of(core.ListenerHostPermissions(machine)),
		"sessions": of(core.SessionPermissions()),
		"dispatch": of(core.DispatchPermissions(machine)),
	}); err != nil {
		fmt.Fprintln(os.Stderr, "live-rig-grants:", err)
		os.Exit(1)
	}
}
