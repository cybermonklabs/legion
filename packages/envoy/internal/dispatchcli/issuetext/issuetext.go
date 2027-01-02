// Package issuetext writes who holds an issue's claim and whether that holder runs, as today's
// dispatch prints it in a read, a list and the priority list: the actor's label, the claim's
// liveness and the priorities an issue advances. It reads the listener's view of sessions only
// through the step ListAgentState, which each tool that prints the text declares.
package issuetext

import (
	"cmp"
	"context"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

// ListAgentState is the name of the step that reads the states of named sessions, GET
// /api/v2/agents/states with one id parameter for each session. Each tool whose leaf calls
// LiveAgents declares it.
const ListAgentState = "list-agent-state"

const maxTargetBytes = 2048

const isoMillis = "2006-01-02T15:04:05.000Z"

// Liveness is what is known of the holder of a claim: its state (live, unresponsive, gone or
// unknown), when it was last seen and when another session may take the claim, each "" where it
// is not known. Times are written as Dispatch or the listener gave them.
type Liveness struct {
	HolderState string
	LastSeen    string
	TakeableAt  string
}

// Holding is whether the holder of a claim holds it now.
type Holding string

// The holdings of a claim: a live holder or a person holds it, an unresponsive session holds it
// until its grace ends, a gone session no longer runs, and a session the listener does not know
// of is unknown.
const (
	Holds        Holding = "holds"
	Unresponsive Holding = "unresponsive"
	Lapsed       Holding = "lapsed"
	Unknown      Holding = "unknown"
)

// Agents is what the listener says of the sessions that hold claims: the title and the liveness
// of each session it lists. A nil *Agents knows no session.
type Agents struct {
	Titles   map[string]string
	Liveness map[string]Liveness
}

// ClaimOptions changes ClaimText. Read is the liveness that the issue's read gives, which wins
// over the listener's field by field. Name, when set, writes the holder's label, for example as a
// link. AsOf, when set, is the past time of a read, which reads no liveness.
type ClaimOptions struct {
	Read Liveness
	Name func(label string) string
	AsOf string
}

// LivenessOf is the liveness that a read says of the holder of its claim; a nil read says nothing.
func LivenessOf(read *issues.ClaimLiveness) Liveness {
	if read == nil {
		return Liveness{}
	}
	var l Liveness
	if read.HolderState != nil {
		l.HolderState = *read.HolderState
	}
	if read.LastSeen != nil {
		l.LastSeen = read.LastSeen.Format(time.RFC3339Nano)
	}
	if read.TakeableAt != nil {
		l.TakeableAt = read.TakeableAt.Format(time.RFC3339Nano)
	}
	return l
}

// LiveAgents reads the title and liveness of each session through the step ListAgentState: each
// id once, in pages of at most contracts.KnownSessionsMax ids, leaving out an id longer than any
// reference names. It returns nil for no session, and nil when a read fails, so that no holder is
// called gone on a failed read. A read at a past time reads no liveness, so its caller does not
// call LiveAgents.
func LiveAgents(ctx context.Context, x dispatchcli.Exec, sessions []string) *Agents {
	if len(sessions) == 0 {
		return nil
	}
	var named []string
	for _, id := range sessions {
		if len(id) <= maxTargetBytes && !slices.Contains(named, id) {
			named = append(named, id)
		}
	}
	agents := &Agents{Titles: map[string]string{}, Liveness: map[string]Liveness{}}
	for page := range slices.Chunk(named, contracts.KnownSessionsMax) {
		var answer issues.AgentStatePage
		in := dispatchcli.StepInput{Query: url.Values{"id": slices.Clone(page)}}
		if _, err := x.Step(ctx, ListAgentState, in, &answer); err != nil {
			return nil
		}
		for _, agent := range answer.Items {
			agents.Titles[agent.SessionID] = agent.Title
			l := Liveness{HolderState: agent.State}
			if agent.LastSeen != nil && *agent.LastSeen != 0 {
				l.LastSeen = time.UnixMilli(*agent.LastSeen).UTC().Format(isoMillis)
			}
			agents.Liveness[agent.SessionID] = l
		}
	}
	return agents
}

// SessionsOf returns the id of each actor that is a session, in order; a nil actor is left out.
func SessionsOf(actors ...*issues.Actor) []string {
	var ids []string
	for _, actor := range actors {
		if actor != nil && actor.Kind == "session" {
			ids = append(ids, actor.ID)
		}
	}
	return ids
}

// ActorLabel is the name of an actor and for whom it acts. A person or token is its id. A session
// is its live title from titles, else the title it wrote at the time, else its short id, followed
// by " (for OWNER)" or " (as SERVICE)".
func ActorLabel(actor issues.Actor, titles map[string]string) string {
	return actorName(actor, titles) + actorAttribution(actor)
}

func actorName(actor issues.Actor, titles map[string]string) string {
	if actor.Kind != "session" {
		return actor.ID
	}
	title := strings.TrimSpace(titles[actor.ID])
	if title == "" && actor.Origin != nil {
		title = actor.Origin.SessionTitle
	}
	if trimmed := strings.TrimSpace(title); trimmed != "" {
		return trimmed
	}
	if strings.HasPrefix(actor.ID, "legion-daemon:") {
		return actor.ID
	}
	return "session:" + prefix(actor.ID, 8) + "…"
}

func prefix(s string, units int) string {
	n := 0
	for i, r := range s {
		w := 1
		if r > 0xFFFF {
			w = 2
		}
		if n+w > units {
			return s[:i]
		}
		n += w
	}
	return s
}

func actorAttribution(actor issues.Actor) string {
	if actor.Kind != "session" {
		return ""
	}
	if actor.Owner != nil {
		return " (for " + *actor.Owner + ")"
	}
	if actor.Service == nil {
		return ""
	}
	return " (as " + serviceLabel(*actor.Service) + ")"
}

func serviceLabel(subject string) string {
	parts := strings.Split(subject, ":")
	if len(parts) == 4 && parts[0] == "system" && parts[1] == "serviceaccount" && parts[2] != "" && parts[3] != "" {
		return parts[2] + "/" + parts[3]
	}
	return subject
}

// ClaimHolds says whether the holder of claim holds it now. A person always holds it. A session
// holds it as its holder state says; with no state it holds it when titles lists it, and else it
// is unknown.
func ClaimHolds(claim issues.Claim, titles map[string]string, liveness Liveness) Holding {
	if claim.Actor.Kind != "session" {
		return Holds
	}
	switch liveness.HolderState {
	case "gone":
		return Lapsed
	case "live":
		return Holds
	case "unknown":
		return Unknown
	case "unresponsive":
		return Unresponsive
	}
	if _, listed := titles[claim.Actor.ID]; listed {
		return Holds
	}
	return Unknown
}

// ClaimTakeableAt is when another session may take a claim: the time the liveness gives, else
// for an unresponsive holder its last sight plus contracts.IssueClaimUnresponsiveGrace, with
// milliseconds, else "".
func ClaimTakeableAt(liveness Liveness) string {
	if liveness.TakeableAt != "" {
		return liveness.TakeableAt
	}
	if liveness.HolderState != "unresponsive" || liveness.LastSeen == "" {
		return ""
	}
	seen, err := time.Parse(time.RFC3339Nano, liveness.LastSeen)
	if err != nil || seen.UnixMilli() <= 0 {
		return ""
	}
	return time.UnixMilli(seen.UnixMilli()).Add(contracts.IssueClaimUnresponsiveGrace).UTC().Format(isoMillis)
}

// ClaimText is the claim's holder, since when, and a mark of its liveness: " · liveness unknown",
// " · not running", " · unresponsive" with when it was last seen and when the claim is takeable,
// or none for a holder that holds it. At a past time a session's mark says that its liveness is
// left out.
func ClaimText(claim issues.Claim, agents *Agents, opts ClaimOptions) string {
	var titles map[string]string
	if agents != nil {
		titles = agents.Titles
	}
	name := opts.Name
	if name == nil {
		name = func(label string) string { return label }
	}
	head := name(ActorLabel(claim.Actor, titles)) + " since " + claim.At.Format(time.RFC3339Nano)
	if opts.AsOf != "" {
		if claim.Actor.Kind == "session" {
			return head + " · liveness left out at " + opts.AsOf
		}
		return head
	}
	liveness := holderLiveness(claim, agents, opts.Read)
	switch ClaimHolds(claim, titles, liveness) {
	case Unknown:
		return head + " · liveness unknown"
	case Lapsed:
		return head + " · not running"
	case Unresponsive:
		if liveness.LastSeen == "" {
			return head + " · unresponsive"
		}
		mark := " · unresponsive since " + liveness.LastSeen
		if takeable := ClaimTakeableAt(liveness); takeable != "" {
			mark += ", takeable at " + takeable
		}
		return head + mark
	}
	return head
}

func holderLiveness(claim issues.Claim, agents *Agents, read Liveness) Liveness {
	if claim.Actor.Kind != "session" || agents == nil {
		return read
	}
	row, listed := agents.Liveness[claim.Actor.ID]
	if !listed {
		return read
	}
	return Liveness{
		HolderState: cmp.Or(read.HolderState, row.HolderState),
		LastSeen:    cmp.Or(read.LastSeen, row.LastSeen),
		TakeableAt:  cmp.Or(read.TakeableAt, row.TakeableAt),
	}
}

// AdvanceText is one priority that an issue advances, and whether the issue states it ("own") or
// inherits it ("inherited").
func AdvanceText(advance issues.Advance) string {
	how := "own"
	if advance.Inherited {
		how = "inherited"
	}
	return advance.ID + " (" + how + ")"
}
