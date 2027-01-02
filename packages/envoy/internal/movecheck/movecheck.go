// Package movecheck says what stands in the way of a group of roles that goes to the role service, as far as the NATS servers
// show it: their builds, the connections of the listeners, and stores that have to be there or must not be.
//
// The questions are small and each alone: bus.ServerBuildAt, natscensus.ReadConnections and AskStores. Read asks all of
// them. Obstacles and Doubts judge what came back, without a connection. What the groups' records and the two sides show is
// package rolemove's to judge.
package movecheck

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natscensus"
	"github.com/sjawhar/envoy/natsversion"
)

// StoreState is what the servers say of a store.
type StoreState uint8

const (
	// StoreUnknown is a store of which no server said anything that can be read.
	StoreUnknown StoreState = iota
	// StoreForbidden is a store for which the servers do not let this login ask.
	StoreForbidden
	// StoreAbsent is a store that does not exist, by the word of the servers.
	StoreAbsent
	// StoreLeaderless is a store whose servers have chosen no leader.
	StoreLeaderless
	StoreReady
)

// Store is what the servers say of a store, by the name of its stream. Cause says in words why nothing is known.
type Store struct {
	Name  string
	State StoreState
	Cause string
}

// Server is a NATS server, by the name that it gives itself, with the address that leads to it and to no other.
type Server struct{ Name, Address string }

// Build is what the server at an address said of itself. Said is its name.
type Build struct {
	Server Server
	Said   string
	Build  natsversion.HubBuild
	Err    error
}

// Found is what the servers said. Connections are those on the servers of the notification log, and ConnectionsErr says why
// they are not all. Sessions is the store of the known sessions there, and Private the list of the private projects. Strays
// are the role service's own stores there, on a stack where they belong on other servers, and none on a stack with one set of
// servers. Rule is the one that says which build may hold the stores of a move.
type Found struct {
	Builds         []Build
	Rule           natsversion.HubRule
	Connections    []natscensus.Connection
	ConnectionsErr error
	Sessions       Store
	Private        Store
	Strays         []Store
}

// listenerRules is the role-rules from which on a listener knows the rules of a move.
const listenerRules = 2

const listenerName = "envoy-listener"

// Obstacles is everything that keeps a group from going to the role service, one sentence each, and nothing where it may go.
func Obstacles(found Found) []string {
	return slices.Concat(Doubts(found), strays(found.Strays), needed(found.Sessions, "The role service needs it to tell a known session from a wrong one"))
}

// Doubts is what also counts for a group that goes back to the listeners. It keeps none from that, but whoever moves it has to
// know.
func Doubts(found Found) []string {
	return slices.Concat(builds(found.Rule, found.Builds), listeners(found.Connections, found.ConnectionsErr),
		needed(found.Private, "Without it nobody knows which projects are private, and the notice that a message ended unread can miss its sender"))
}

// OnlySilence says that nothing but missing answers can keep a group from going to the role service. A server that starts anew
// gives none for a moment.
func OnlySilence(found Found) bool {
	heard := slices.DeleteFunc(slices.Clone(found.Builds), func(b Build) bool { return b.Err != nil })
	why := builds(found.Rule, heard)
	if !errors.Is(found.ConnectionsErr, natscensus.ErrServerSilent) {
		why = append(why, listeners(found.Connections, found.ConnectionsErr)...)
	}
	why = append(why, strays(slices.DeleteFunc(slices.Clone(found.Strays), func(s Store) bool { return s.State == StoreUnknown }))...)
	for _, s := range []Store{found.Sessions, found.Private} {
		if s.State == StoreAbsent || s.State == StoreForbidden {
			return false
		}
	}
	return len(why) == 0
}

func builds(rule natsversion.HubRule, all []Build) []string {
	var why []string
	for _, b := range all {
		switch {
		case b.Err != nil:
			why = append(why, fmt.Sprintf("the server %s does not say at %s which build it runs (%v). Look at that server, or correct its address in the setting", b.Server.Name, b.Server.Address, b.Err))
		case b.Said != b.Server.Name:
			why = append(why, fmt.Sprintf("the server at %s calls itself %q, and the setting calls it %s. Correct the setting", b.Server.Address, b.Said, b.Server.Name))
		case !rule.Passes(b.Build):
			why = append(why, fmt.Sprintf("the server %s runs nats-server %q at commit %q. This release does not know that build as one that refuses a write whose condition the server cannot check. Give the server a repaired build", b.Server.Name, b.Build.Version, b.Build.GitCommit))
		}
	}
	return why
}

func listeners(connections []natscensus.Connection, err error) []string {
	if err != nil {
		return []string{fmt.Sprintf("the list of connections is not whole, so an old listener can be missing in it (%v). Look at the server that it names, or correct the setting of the servers", err)}
	}
	var why []string
	count := 0
	for _, c := range connections {
		words := strings.Fields(c.ClientName)
		if len(words) == 0 || words[0] != listenerName {
			continue
		}
		count++
		instance, says := "without a name", map[string]string{}
		for i, word := range words[1:] {
			if key, value, isSaid := strings.Cut(word, "="); isSaid {
				says[key] = value
			} else if i == 0 {
				instance = word
			}
		}
		rules, notNumber := strconv.Atoi(says["role-rules"])
		said := fmt.Sprintf("the listener %s on the server %s", instance, c.Server)
		switch _, known := says["role-rules"]; {
		case !known:
			said += " does not say which rules for roles it knows, so its release is older than they are"
		case notNumber != nil || rules < listenerRules:
			said += fmt.Sprintf(" says role-rules=%s, and a move needs %d or more", says["role-rules"], listenerRules)
		case says["role-keys"] != "yes":
			said += fmt.Sprintf(" says role-keys=%s: it signs in without a service credential, and serves every role whatever the groups' records say", says["role-keys"])
		default:
			continue
		}
		if said += ". Replace it, or stop it"; !slices.Contains(why, said) {
			why = append(why, said)
		}
	}
	if count == 0 {
		return []string{fmt.Sprintf("none of the %d connections is one of a listener, and each stack has one. Look whether the settings name this stack's servers", len(connections))}
	}
	return why
}

func strays(stores []Store) []string {
	var why []string
	for _, s := range stores {
		switch s.State {
		case StoreAbsent:
		case StoreReady, StoreLeaderless:
			why = append(why, fmt.Sprintf("the store %s stands on the servers of the notification log, and belongs on the role service's own. A replica that does not know those would give out roles from it. Find out who made it, and take it away", s.Name))
		default:
			why = append(why, unsaid(s))
		}
	}
	return why
}

func needed(s Store, why string) []string {
	switch s.State {
	case StoreReady:
		return nil
	case StoreAbsent:
		return []string{fmt.Sprintf("the store %s does not exist. %s. Make it first", s.Name, why)}
	case StoreLeaderless:
		return []string{fmt.Sprintf("the store %s has no leader. Wait until its servers have one again", s.Name)}
	}
	return []string{unsaid(s)}
}

func unsaid(s Store) string {
	if s.State == StoreForbidden {
		return fmt.Sprintf("this login may not ask for the store %s, so nobody knows whether it stands there. Give the login the right to %s", s.Name, infoSubject(s.Name))
	}
	return fmt.Sprintf("no server says whether the store %s stands there (%s). No answer is no \"no\". Look at the servers", s.Name, s.Cause)
}

func infoSubject(stream string) string { return "$JS.API.STREAM.INFO." + stream }

// SessionStore is the stream of the store of the known sessions, and PrivateStore that of the list of the private projects.
const (
	SessionStore = "KV_" + bus.KnownSessionBucket
	PrivateStore = "KV_" + bus.PrivateProjectsBucket
)
