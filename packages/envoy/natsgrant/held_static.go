package natsgrant

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// HeldNoPublish is the one subject a held grant left with no publish entry publishes: nothing uses
// it, and an empty publish allow would let its holder publish every subject (OpenDirection).
const HeldNoPublish = "_ENVOY_HELD.none"

// The held grants replace, for a hold's length, the grant of each static writer that no hold
// stops (the hub's held render): a JetStream API request, or an acknowledgement sent with a reply
// subject, can have the server store an answer on a captured reply subject whatever the publish
// deny says, so a held grant holds neither, and the release render, the step's ordinary render,
// gives the replaced grant back.

// HeldDaemon is Daemon() with no JetStream API request, no acknowledgement and no github_rate
// publish (heldCut): the grant of the static user of a Legion daemon in the held render. It
// publishes HeldNoPublish alone and keeps Daemon()'s subscribe.
func HeldDaemon() Permissions {
	grant := Daemon()
	grant.Publish = heldPublish(grant.Publish, heldCut)
	return built(grant)
}

// HeldSession is SessionPattern() with no publish of a reply inbox, neither _INBOX.> nor the
// replies under Dispatch's inbox prefixes: the session user's grant in the held render. It keeps
// the agent stream frames' publish, which no stream captures, and SessionPattern()'s subscribe.
func HeldSession() Permissions {
	grant := SessionPattern()
	prefixed := bus.PrefixedSessionReplies(dispatchReplyPrefixes, "*")
	grant.Publish = heldPublish(grant.Publish, func(entry string) bool { return entry == inboxes || entry == prefixed })
	return built(grant)
}

// HeldAPI is p with each publish allow entry under the JetStream API ($JS.API.), the
// acknowledgements ($JS.ACK.) or the github_rate lane removed (heldCut) and the publish denies
// $JS.API.> and $JS.ACK.> added after its own: the held render's grant of a static user configured
// through explicit permissions that holds a JetStream request, the daemon configured so among them.
// The denies cut both routes also where an allow covers them without naming them, such as a
// publish of >. Every other entry of p stays as it was, so the release render, which renders p,
// restores it exactly. A grant left with no publish entry publishes HeldNoPublish. It returns lists
// of its own, so p is never changed.
func HeldAPI(p Permissions) Permissions {
	return Permissions{
		Publish:       heldPublish(p.Publish, heldCut),
		PublishDeny:   union(slices.Clone(p.PublishDeny), []string{jsAPI + ">", jsAck + ">"}),
		Subscribe:     slices.Clone(p.Subscribe),
		SubscribeDeny: slices.Clone(p.SubscribeDeny),
	}
}

// heldPublish is publish without each entry dropped matches, a list of its own, or HeldNoPublish
// alone when that leaves none.
func heldPublish(publish []string, dropped func(string) bool) []string {
	kept := slices.DeleteFunc(slices.Clone(publish), dropped)
	if len(kept) == 0 {
		return []string{HeldNoPublish}
	}
	return kept
}

// heldCut reports whether a held grant leaves entry out of its publish allow: a JetStream API
// request or an acknowledgement, by its prefix, or an entry of the github_rate lane, whose
// messages the notification stream stores, so a held daemon publishes none until the release
// render gives its grant back.
func heldCut(entry string) bool {
	return strings.HasPrefix(entry, jsAPI) || strings.HasPrefix(entry, jsAck) || strings.HasPrefix(entry, contracts.GithubRateTopicPrefix)
}
