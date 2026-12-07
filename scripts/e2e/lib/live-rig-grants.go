//go:build ignore

// live-rig-grants prints, as one JSON object, the NATS grants the daemon's live-proof rig gives
// each user of its nats-server (packages/daemon/internal/daemon/RIG.md): the listener's own user, a
// session that presents no credential, and Dispatch's user, each with its allow and deny lists.
//
// lib/live-rig.sh copies this file into the packages/envoy/infra module of the tree of
// testenvoy.PinnedGrantsRevision, the envoy-infra release the deployment repository renders its
// hub's users with (envoy-cluster/Pulumi.yaml), and runs it there. That is not the listener's
// commit, testenvoy.PinnedRevision: production moves the two pins apart, and the grants changed
// between them (packages/daemon/internal/testenvoy/pinned.go says how each is read). So every set
// is that release's own code, read where the deployment repository reads it:
// core.ListenerHostPermissions is the set a listener's own user holds, which every listener but
// the one that takes GitHub's webhook carries; core.SessionPermissions the hub's no_auth_user,
// which the issue pods' sessions connect as, presenting nothing; core.DispatchPermissions
// Dispatch's one user. The daemon's own user is the head's, read by the driver itself
// (natsgrant.Daemon), because the daemon the rig runs is the head's.
//
// With webhook-listener after the machine id it also prints, as webhook_listener,
// core.WebhookListenerHostPermissions, the set of the user of the listener that takes GitHub's
// webhook: ListenerHostPermissions with GitHub's lane (notifications.github.>) taken off its
// publish deny. lib/live-rig.sh asks for it when the run names a candidate listener
// (LEGION_E2E_LISTENER_BIN), whose GitHub webhook route the rig mounts, and the rig's listener
// user then holds it in ListenerHostPermissions' place.
//
// Usage, from the infra module of that tree: go run ./live-rig-grants.go <machine id> [webhook-listener]
package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/sjawhar/envoy/infra/core"
)

// rules is one direction of a grant as nats-server's permissions block spells it.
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
	webhook := len(os.Args) == 3 && os.Args[2] == "webhook-listener"
	if (len(os.Args) != 2 && !webhook) || os.Args[1] == "" {
		fmt.Fprintln(os.Stderr, "usage: go run ./live-rig-grants.go <machine id> [webhook-listener]")
		os.Exit(2)
	}
	machine := os.Args[1]
	grants := map[string]any{
		"machine":  machine,
		"listener": of(core.ListenerHostPermissions(machine)),
		"sessions": of(core.SessionPermissions()),
		"dispatch": of(core.DispatchPermissions(machine)),
	}
	if webhook {
		grants["webhook_listener"] = of(core.WebhookListenerHostPermissions(machine))
	}
	encoder := json.NewEncoder(os.Stdout)
	// nats-server's configuration reads JSON, but not Go's HTML escaping of '>' as \u003e.
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(grants); err != nil {
		fmt.Fprintln(os.Stderr, "live-rig-grants:", err)
		os.Exit(1)
	}
}
