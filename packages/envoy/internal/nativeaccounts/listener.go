package nativeaccounts

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

// ListenerEntry is an entry of BROKER_NATS_SERVICES whose process is cmd/listener: a listener of
// machine MachineID, or, with Dispatch, Dispatch's entry, whose user the listener beside
// envoy-dispatch connects as. Cipher's callout admits either into ClientsAccount, where INFRA-7057
// spec v24 (line 207) keeps the retained listener and Dispatch until the serving-account step.
type ListenerEntry struct {
	MachineID string
	Dispatch  bool
}

// Name is the name Cipher's callout admits e under, its kind and its machine id
// (config.NATSService.Name): listener/<machine id>, or dispatch/<machine id>.
func (e ListenerEntry) Name() string {
	if e.Dispatch {
		return "dispatch/" + e.MachineID
	}
	return "listener/" + e.MachineID
}

// Grant is the grant Cipher's callout gives e (natscallout's serviceGrant): natsgrant.Listener with
// the private projects' reads, or, for Dispatch's entry, natsgrant.Dispatch, which holds no
// session consumer's call, with their writes.
func (e ListenerEntry) Grant() natsgrant.Permissions {
	grant, private := natsgrant.Listener(e.MachineID), natsgrant.PrivateProjectsRead()
	if e.Dispatch {
		grant, private = natsgrant.Dispatch(e.MachineID), natsgrant.PrivateProjectsWrite()
	}
	grant.Publish = append(grant.Publish, private...)
	return grant
}

// ListenerCrossings are ClientsAccount's imports of what entries' grants use of the stores, with
// each store in the account placement names, as INFRA-7057 spec v24 line 252 has CLIENTS import
// from the store account "exactly the services and streams that today's grants use", CLIENTS the
// requester of each: each subject a grant publishes into a store, a same-name service import from
// the account that holds the store (storeOf), streamed for a consumer's pulls; notifications.>,
// which the grants publish whole, as each of the listener's stream subjects
// (bus.StreamCarriedSubjects), where v24 names the kept and legion lanes one by one from a fixture
// the tree does not hold; and the push deliveries, each on one of nats.go's inboxes, a stream
// import from each account that holds a store a grant reaches. A subject a broader one covers
// crosses only as the broader one, since nats-server forwards a publish once for each of an
// account's imports it matches. The grants' subjects that reach no store stay inside
// ClientsAccount.
func ListenerCrossings(placement Placement, entries ...ListenerEntry) []Crossing {
	var crossings []Crossing
	add := func(stream, subject string) {
		if slices.ContainsFunc(crossings, func(c Crossing) bool { return c.Subject == subject }) {
			return
		}
		answers := OneAnswer
		if strings.HasPrefix(subject, jetStreamAPI+"CONSUMER.MSG.NEXT.") {
			answers = Streamed
		}
		crossings = append(crossings, Crossing{Into: ClientsAccount, From: placement.Of(stream), Subject: subject, Answers: answers})
	}
	for _, entry := range entries {
		for _, subject := range entry.Grant().Publish {
			if subject == bus.NotificationTopicPrefix+">" {
				for _, carried := range bus.StreamCarriedSubjects() {
					if subjectCovers(subject, carried) {
						add(bus.Stream, carried)
					}
				}
			} else if stream, ok := storeOf(subject); ok {
				add(stream, subject)
			}
		}
	}
	all := slices.Clone(crossings)
	crossings = slices.DeleteFunc(crossings, func(c Crossing) bool {
		return slices.ContainsFunc(all, func(other Crossing) bool {
			return other.Subject != c.Subject && subjectCovers(other.Subject, c.Subject)
		})
	})
	var accounts []string
	for _, c := range crossings {
		if !slices.Contains(accounts, c.From) {
			accounts = append(accounts, c.From)
		}
	}
	for _, account := range accounts {
		crossings = append(crossings, Crossing{Into: ClientsAccount, From: account, Subject: jetStreamInboxes, Delivered: true})
	}
	return crossings
}

// storeOf is the stream subject reaches, false for a subject no store answers: the stream a
// JetStream API request names, or ENVOY_NOTIFICATIONS for one of the account's own requests (its
// information and its stream names), which the account that holds the listener's stream answers;
// the stream whose acknowledgement or flow control it is; a bucket's stream for its keys; and
// ENVOY_NOTIFICATIONS for a subject one of the listener's stream subjects captures.
func storeOf(subject string) (string, bool) {
	tokens := strings.Split(subject, ".")
	switch {
	case strings.HasPrefix(subject, jetStreamAPI):
		at := 4
		if tokens[2] != "DIRECT" && len(tokens) > 3 && tokens[3] == "MSG" {
			at = 5
		}
		if len(tokens) <= at {
			return bus.Stream, true
		}
		return tokens[at], true
	case tokens[0] == "$JS" && (tokens[1] == "ACK" || tokens[1] == "FC"):
		return tokens[2], true
	case tokens[0] == "$KV":
		return "KV_" + tokens[1], true
	}
	return bus.Stream, slices.ContainsFunc(bus.StreamCarriedSubjects(), func(carried string) bool { return subjectCovers(carried, subject) })
}

// subjectCovers reports whether pattern a matches every subject pattern b matches.
func subjectCovers(a, b string) bool {
	at, bt := strings.Split(a, "."), strings.Split(b, ".")
	for i, token := range at {
		switch {
		case token == ">":
			return len(bt) > i
		case i >= len(bt) || bt[i] == ">":
			return false
		case token != "*" && bt[i] != token:
			return false
		}
	}
	return len(at) == len(bt)
}
