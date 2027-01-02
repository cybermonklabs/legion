// Package issuetext writes who holds an issue's claim and whether that holder runs, as today's
// dispatch prints it in a read, a list and the priority list: the actor's label, the claim's
// liveness and the priorities an issue advances.
package issuetext

import (
	"context"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

// ListAgentState is the name of the step that reads the states of named sessions, GET
// /api/v2/agents/states. Each tool whose leaf calls LiveAgents declares it.
const ListAgentState = "list-agent-state"

// Liveness is what is known of the holder of a claim: its state, when it was last seen and when
// another session may take the claim, each "" where it is not known.
type Liveness struct {
	HolderState string
	LastSeen    string
	TakeableAt  string
}

// Holding is whether the holder of a claim holds it now.
type Holding string

// The holdings of a claim.
const (
	Holds        Holding = "holds"
	Unresponsive Holding = "unresponsive"
	Lapsed       Holding = "lapsed"
	Unknown      Holding = "unknown"
)

// Agents is what the listener says of the sessions that hold claims: the title and the liveness
// of each session it lists.
type Agents struct {
	Titles   map[string]string
	Liveness map[string]Liveness
}

// ClaimOptions changes ClaimText.
type ClaimOptions struct {
	Read Liveness
	Name func(label string) string
	AsOf string
}

// LivenessOf is the liveness that a read says of the holder of its claim.
func LivenessOf(read *issues.ClaimLiveness) Liveness { return Liveness{} }

// LiveAgents reads the states of sessions.
func LiveAgents(ctx context.Context, x dispatchcli.Exec, sessions []string) *Agents { return nil }

// SessionsOf returns the ids of the actors that are sessions.
func SessionsOf(actors ...*issues.Actor) []string { return nil }

// ActorLabel is the name of an actor.
func ActorLabel(actor issues.Actor, titles map[string]string) string { return "" }

// ClaimHolds says whether the holder of claim holds it now.
func ClaimHolds(claim issues.Claim, titles map[string]string, liveness Liveness) Holding {
	return ""
}

// ClaimTakeableAt is when another session may take a claim.
func ClaimTakeableAt(liveness Liveness) string { return "" }

// ClaimText is the claim's holder, since when, and its liveness.
func ClaimText(claim issues.Claim, agents *Agents, opts ClaimOptions) string { return "" }

// AdvanceText is one priority that an issue advances.
func AdvanceText(advance issues.Advance) string { return "" }
