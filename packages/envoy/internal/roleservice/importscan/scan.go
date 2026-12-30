// Package importscan collects the raw stored evidence of one role's legacy messages through a fixed
// boundary of the notification stream. It reads only: it selects, attributes, writes and deletes
// nothing.
package importscan

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/roleturn"
)

// Sources says whether a complete census holds any candidate copy in Kept, Agent or Unassigned.
// Presence proves no copy's role or eligibility. Its zero value is no census, not absence.
type Sources string

// SourcesAbsent proves all three candidate collections empty; SourcesPresent proves at least one
// holds a copy, even when the role cannot be read from its body.
const (
	SourcesAbsent  Sources = "absent"
	SourcesPresent Sources = "present"
)

// Census holds each retained copy through Boundary that can be a legacy message of one role, and
// the stored records that show which sessions could hold one. Every copy is as the stream leader
// stored it, a malformed body included, and each collection is in stream order.
type Census struct {
	// Sources says whether Kept, Agent or Unassigned holds a candidate copy.
	Sources       Sources
	Boundary      rolelease.StreamPosition
	Created       time.Time
	FirstSequence uint64
	// Sessions is each supplied or discovered session whose agent subjects Agent covers, sorted.
	Sessions []string
	// Kept is each copy on the role's default and keep-for lanes.
	Kept []rolelease.MailboxCopy
	// Agent is each copy on an agent subject of Sessions, in either form and under any project.
	// No copy is attributed to the role: a session's other messages are among them.
	Agent []rolelease.MailboxCopy
	// Unassigned holds every other copy under the agent subject prefix, whatever its form. A released
	// or reaped holder may have no membership record, so none of these copies can be ruled out.
	Unassigned []rolelease.MailboxCopy
	// Takeovers is each takeover and handover record of the role, and each handover record of
	// another role that names one of Sessions.
	Takeovers []rolelease.MailboxCopy
	// Control is each fence, drain cursor and expiry notice of the role. None is a message.
	Control []rolelease.MailboxCopy
}

// Reader reads the retained copies of the notification stream through a fixed sequence, as
// jsstore.Mailbox does at the stream's leader and a Snapshot does from memory.
type Reader interface {
	Range(ctx context.Context, through uint64, filters ...string) (jsstore.MailboxRange, error)
}

// Snapshot is one certified read of every subject that Collect and Assemble ask for, whatever the
// role. The read makes one request for each retained sequence, so the scans of many roles through
// one boundary share a Snapshot.
type Snapshot struct {
	filters []string
	read    jsstore.MailboxRange
}

// Read takes the Snapshot of mailbox through one fixed sequence.
func Read(ctx context.Context, mailbox Reader, through uint64) (*Snapshot, error) {
	filters := []string{
		bus.KeptTopicPrefix + ">", bus.TakeoverSubjectPrefix + ">", contracts.LegacyAgentSubject(">"), bus.LegionReportSubject("*"),
	}
	read, err := mailbox.Range(ctx, through, filters...)
	if err != nil {
		return nil, fmt.Errorf("importscan: read every role's sources through %d: %w", through, err)
	}
	return &Snapshot{filters: filters, read: read}, nil
}

// Range answers the copies of the Snapshot that filters match. It refuses another sequence than the
// one that the Snapshot was read through, and a filter that reaches past what it holds.
func (s *Snapshot) Range(_ context.Context, through uint64, filters ...string) (jsstore.MailboxRange, error) {
	if through != s.read.ThroughSequence {
		return jsstore.MailboxRange{}, fmt.Errorf("importscan: the snapshot is through %d, not %d", s.read.ThroughSequence, through)
	}
	if len(filters) == 0 {
		return jsstore.MailboxRange{}, fmt.Errorf("importscan: the snapshot does not hold every subject")
	}
	for _, filter := range filters {
		if !slices.ContainsFunc(s.filters, func(held string) bool { return bus.SubjectContains(held, filter) }) {
			return jsstore.MailboxRange{}, fmt.Errorf("importscan: the snapshot does not hold %s", filter)
		}
	}
	read := s.read
	read.Copies = nil
	for _, stored := range s.read.Copies {
		if slices.ContainsFunc(filters, func(filter string) bool { return bus.SubjectContains(filter, stored.Subject) }) {
			read.Copies = append(read.Copies, stored)
		}
	}
	return read, nil
}

// Collect reads role's legacy evidence through boundary in one certified range of mailbox, which
// must read the notification stream. role is a claim key, and holders are the session ids of the
// role's frozen claim. ctx bounds the whole read, which makes one request for each retained
// sequence.
//
// A handover copies the replaced session's messages of every role, so Collect follows handover
// records of any role from each known session, in both directions. Agent holds those sessions'
// copies; Unassigned preserves the remaining agent candidates without inferring membership.
//
// An error returns no census. Collect refuses a record it must follow that does not decode,
// disagrees with its subject or names an id no session can have, and any takeover subject that
// names no role.
func Collect(ctx context.Context, mailbox Reader, role string, boundary rolelease.StreamPosition, holders ...string) (Census, error) {
	if _, err := rolelease.LeaseKey(1, role); err != nil {
		return Census{}, fmt.Errorf("importscan: %q is no role key: %w", role, err)
	}
	sessions := make(map[string]bool, len(holders))
	for _, holder := range holders {
		if !isSession(holder) {
			return Census{}, fmt.Errorf("importscan: no session can hold the id %q", holder)
		}
		sessions[holder] = true
	}
	kept, control := laneFilters(role)
	read, err := mailbox.Range(ctx, boundary.Sequence, slices.Concat(kept, control, []string{
		bus.TakeoverSubjectPrefix + ">", contracts.LegacyAgentSubject(">"),
	})...)
	if err != nil {
		return Census{}, fmt.Errorf("importscan: read role %s's sources through %d: %w", role, boundary.Sequence, err)
	}
	if read.StreamID != boundary.StreamID {
		return Census{}, fmt.Errorf("importscan: the boundary is of stream %q, and the mailbox reads stream %s", boundary.StreamID, read.StreamID)
	}
	census := Census{Sources: SourcesAbsent, Boundary: boundary, Created: read.Created, FirstSequence: read.FirstSequence}
	var records []membership
	for _, stored := range read.Copies {
		switch {
		case strings.HasPrefix(stored.Subject, contracts.AgentTopicPrefix):
		case strings.HasPrefix(stored.Subject, bus.TakeoverSubjectPrefix):
			record, err := readMembership(stored)
			if err != nil {
				return Census{}, err
			}
			records = append(records, record)
		case slices.ContainsFunc(kept, func(lane string) bool { return bus.SubjectContains(lane, stored.Subject) }):
			census.Kept = append(census.Kept, stored)
		default:
			census.Control = append(census.Control, stored)
		}
	}
	if census.Takeovers, err = followMembership(role, records, sessions); err != nil {
		return Census{}, err
	}
	for _, stored := range read.Copies {
		name, onAgent := strings.CutPrefix(stored.Subject, contracts.AgentTopicPrefix)
		if !onAgent {
			continue
		}
		if _, session, qualified := strings.Cut(name, "."); qualified {
			name = session
		}
		if sessions[name] {
			census.Agent = append(census.Agent, stored)
		} else {
			census.Unassigned = append(census.Unassigned, stored)
		}
	}
	census.Sessions = slices.Sorted(maps.Keys(sessions))
	if len(census.Kept)+len(census.Agent)+len(census.Unassigned) > 0 {
		census.Sources = SourcesPresent
	}
	return census, nil
}

func laneFilters(role string) (kept, control []string) {
	spellings := []string{role}
	project, name := contracts.ParseRoleClaimKey(role)
	if qualified := project + "." + name; qualified != role {
		spellings = append(spellings, qualified)
	}
	for _, spelling := range spellings {
		kept = append(kept, bus.KeptRoleSubject(spelling), bus.KeptRoleForSubjects(spelling))
		control = append(control,
			roleturn.FenceSubject(spelling), bus.KeptExpiredSubject(spelling),
			bus.KeptRoleCursorSubject(spelling), bus.KeptRoleForPrefix+"*.cursor."+spelling)
	}
	return kept, control
}

type membership struct {
	stored    rolelease.MailboxCopy
	role      string
	previous  string
	successor string
	handover  bool
	body      bus.TakeoverRecord
	bodyErr   error
	followed  bool
}

func readMembership(stored rolelease.MailboxCopy) (membership, error) {
	tokens := strings.Split(strings.TrimPrefix(stored.Subject, bus.TakeoverSubjectPrefix), ".")
	previous := len(tokens) - 2
	if previous < 1 {
		return membership{}, fmt.Errorf("importscan: the takeover subject %s at %d names no role and previous session", stored.Subject, stored.Sequence)
	}
	record := membership{stored: stored, role: claimKey(strings.Join(tokens[:previous], ".")), previous: tokens[previous]}
	if _, err := rolelease.LeaseKey(1, record.role); err != nil {
		return membership{}, fmt.Errorf("importscan: the takeover subject %s at %d names no role: %w", stored.Subject, stored.Sequence, err)
	}
	record.successor, record.handover = bus.TakeoverSuccessor(stored.Subject)
	record.bodyErr = json.Unmarshal(stored.Body, &record.body)
	record.body.Role = claimKey(record.body.Role)
	return record, nil
}

func (m *membership) reaches(role string, sessions map[string]bool) bool {
	return m.role == role || m.body.Role == role || m.handover && (sessions[m.previous] || sessions[m.successor])
}

func (m *membership) check() error {
	unstated := m.handover && m.body.Role == ""
	unnamed := m.handover && m.body.Previous == ""
	switch {
	case m.bodyErr != nil:
		return fmt.Errorf("importscan: decode the takeover record %s at %d: %w", m.stored.Subject, m.stored.Sequence, m.bodyErr)
	case !unstated && m.body.Role != m.role, !unnamed && m.body.Previous != m.previous:
		return fmt.Errorf("importscan: the takeover record %s at %d names role %q and previous session %q, not its subject's",
			m.stored.Subject, m.stored.Sequence, m.body.Role, m.body.Previous)
	case !isSession(m.previous), m.handover && !isSession(m.successor):
		return fmt.Errorf("importscan: the takeover record %s at %d names an id no session can hold", m.stored.Subject, m.stored.Sequence)
	}
	return nil
}

func followMembership(role string, records []membership, sessions map[string]bool) ([]rolelease.MailboxCopy, error) {
	for grown := true; grown; {
		grown = false
		for i := range records {
			record := &records[i]
			if record.followed || !record.reaches(role, sessions) {
				continue
			}
			if err := record.check(); err != nil {
				return nil, err
			}
			record.followed, grown = true, true
			sessions[record.previous] = true
			if record.handover {
				sessions[record.successor] = true
			}
		}
	}
	var followed []rolelease.MailboxCopy
	for i := range records {
		if records[i].followed {
			followed = append(followed, records[i].stored)
		}
	}
	return followed, nil
}

func claimKey(role string) string {
	claim, err := contracts.RoleClaimOf(role)
	if err != nil {
		return role
	}
	return claim.Key
}

func isSession(id string) bool {
	_, ok := bus.SessionConsumerName(id)
	return ok
}
