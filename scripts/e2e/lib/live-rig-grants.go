//go:build ignore

package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/sjawhar/envoy/infra/core"
)

type rules struct {
	Allow []string `json:"allow"`
	Deny  []string `json:"deny,omitempty"`
}

type grant struct {
	Publish   rules `json:"publish"`
	Subscribe rules `json:"subscribe"`
}

type engineCredential struct {
	Session string `json:"session,omitempty"`
	Scope   string `json:"scope,omitempty"`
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
		"engine_monitor": grant{
			Publish:   rules{Deny: []string{">"}},
			Subscribe: rules{Allow: []string{"notifications.dispatch.>"}},
		},
		"engine_credentials": map[string]engineCredential{
			"person":    {Scope: "person"},
			"daemon":    {Session: "legion-daemon:", Scope: "legion-status"},
			"architect": {Session: "00000000-0000-4000-8000-000000000051"},
			"worker":    {Session: "00000000-0000-4000-8000-000000000052"},
			"runtime":   {Session: "legion-runtime:", Scope: "legion-runtime"},
		},
	}); err != nil {
		fmt.Fprintln(os.Stderr, "live-rig-grants:", err)
		os.Exit(1)
	}
}
