package storeaudit

import (
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/siterecord"
)

const (
	creationJoin = "creation"
	adoptJoin    = "adopt"
	nativeJoin   = "native"
)

// MergeEvidence applies a candidate's later evidence snapshot to its earlier one, nil at first. The
// recorder writes whole snapshots, so a later one can add records and withdraw a publication's match,
// and it refuses one that changes or loses a record, or restores a match that was withdrawn.
func MergeEvidence(previous, next *siterecord.Evidence) (*siterecord.Evidence, error) {
	if next == nil {
		return nil, fmt.Errorf("an evidence update holds no snapshot")
	}
	if previous == nil {
		return next, nil
	}
	if previous.Version != next.Version || previous.Root != next.Root || previous.Prelink != next.Prelink ||
		previous.Native != next.Native || previous.PreviousNative != next.PreviousNative || previous.Application != next.Application ||
		previous.Segment != next.Segment || previous.Attempt != next.Attempt || previous.Connection != next.Connection {
		return nil, fmt.Errorf("an evidence update names another build, request or activation")
	}
	if !previous.Valid && next.Valid {
		return nil, fmt.Errorf("an evidence update restores refused evidence")
	}
	if !retained(previous.Applications, next.Applications, applicationID, same) || !retained(previous.Joins, next.Joins, joinID, same) ||
		!retained(previous.Segments, next.Segments, segmentID, sameSegment) {
		return nil, fmt.Errorf("an evidence update changes or loses recorded ancestry")
	}
	if held := previous.Publication; held != nil {
		if next.Publication == nil {
			return nil, fmt.Errorf("an evidence update loses its publication")
		}
		before, after := *held, *next.Publication
		if !before.Matched && after.Matched || before.Refusal != "" && after.Refusal != before.Refusal {
			return nil, fmt.Errorf("an evidence update restores a refused publication")
		}
		before.Matched, after.Matched, before.Refusal, after.Refusal = false, false, "", ""
		if before != after {
			return nil, fmt.Errorf("an evidence update names another publication")
		}
	}
	return next, nil
}

func retained[T any](held, later []T, id func(T) uint64, equal func(T, T) bool) bool {
	byID := make(map[uint64]T, len(later))
	for _, record := range later {
		byID[id(record)] = record
	}
	return !slices.ContainsFunc(held, func(record T) bool {
		kept, ok := byID[id(record)]
		return !ok || !equal(record, kept)
	})
}

func applicationID(a siterecord.Application) uint64 { return a.ID }

func joinID(j siterecord.AncestryJoin) uint64 { return j.ID }

func segmentID(s siterecord.FrameSegment) uint64 { return s.ID }

func same[T comparable](a, b T) bool { return a == b }

func sameSegment(a, b siterecord.FrameSegment) bool {
	return a.Kind == b.Kind && a.Complete == b.Complete && slices.Equal(a.Frames, b.Frames)
}

// startRecords are the records that the requests of one process start name. A start numbers all of
// its records from one counter, so an identity that two requests name is one record.
type startRecords struct {
	applications map[uint64]siterecord.Application
	segments     map[uint64]siterecord.FrameSegment
	joins        map[uint64]siterecord.AncestryJoin
}

func (s startRecords) add(evidence *siterecord.Evidence) error {
	if !agree(s.applications, evidence.Applications, applicationID, same) || !agree(s.segments, evidence.Segments, segmentID, sameSegment) ||
		!agree(s.joins, evidence.Joins, joinID, same) {
		return fmt.Errorf("its evidence changes a record that another request names")
	}
	return nil
}

func agree[T any](held map[uint64]T, named []T, id func(T) uint64, equal func(T, T) bool) bool {
	for _, record := range named {
		if kept, ok := held[id(record)]; ok && !equal(kept, record) {
			return false
		}
		held[id(record)] = record
	}
	return true
}

// ancestry is the validated evidence of one candidate, by the recorder's identities.
type ancestry struct {
	*siterecord.Evidence
	applications map[uint64]*siterecord.Application
	segments     map[uint64]*siterecord.FrameSegment
	// joins is each application's join to the stack it was created on.
	joins map[uint64]*siterecord.AncestryJoin
	// detached is each stack's join to the call that nats.go sends its requests for from a goroutine
	// of its own.
	detached map[uint64]*siterecord.AncestryJoin
}

func (a *Attributor) ancestryOf(evidence *siterecord.Evidence) (*ancestry, error) {
	if evidence == nil {
		return nil, fmt.Errorf("the request has no generated evidence")
	}
	if evidence.Version != siterecord.EvidenceVersion || !evidence.Valid {
		return nil, fmt.Errorf("the request's evidence is refused or has version %d, need %d", evidence.Version, siterecord.EvidenceVersion)
	}
	if evidence.Root != a.root || evidence.Prelink != a.prelink {
		return nil, fmt.Errorf("the request's evidence is of root %q and another build, need %q", evidence.Root, a.root)
	}
	out := &ancestry{
		Evidence:     evidence,
		applications: make(map[uint64]*siterecord.Application, len(evidence.Applications)),
		segments:     make(map[uint64]*siterecord.FrameSegment, len(evidence.Segments)),
		joins:        make(map[uint64]*siterecord.AncestryJoin, len(evidence.Joins)),
		detached:     map[uint64]*siterecord.AncestryJoin{},
	}
	for i := range evidence.Segments {
		segment := &evidence.Segments[i]
		if segment.ID == 0 || out.segments[segment.ID] != nil {
			return nil, fmt.Errorf("frame segment %d is unidentified or repeated", segment.ID)
		}
		if !segment.Complete || len(segment.Frames) == 0 {
			return nil, fmt.Errorf("frame segment %d is incomplete", segment.ID)
		}
		for index, frame := range segment.Frames {
			if frame.Index != index || frame.Function == "" {
				return nil, fmt.Errorf("frame segment %d has a gap at frame %d", segment.ID, index)
			}
		}
		out.segments[segment.ID] = segment
	}
	for i := range evidence.Applications {
		application := &evidence.Applications[i]
		if application.ID == 0 || out.applications[application.ID] != nil {
			return nil, fmt.Errorf("application %d is unidentified or repeated", application.ID)
		}
		if application.Root != evidence.Root || application.Prelink != evidence.Prelink {
			return nil, fmt.Errorf("application %d is of another root or build", application.ID)
		}
		if out.segments[application.Segment] == nil {
			return nil, fmt.Errorf("application %d names absent frame segment %d", application.ID, application.Segment)
		}
		if (application.Entry == "") == (application.Origin == "") {
			return nil, fmt.Errorf("application %d names no single generated entry or origin", application.ID)
		}
		if application.Entry != "" && a.entries[application.Entry] == nil || application.Origin != "" && a.origins[application.Origin] == nil {
			return nil, fmt.Errorf("application %d of %q%q is not in the source map", application.ID, application.Entry, application.Origin)
		}
		out.applications[application.ID] = application
	}
	for _, application := range out.applications {
		// A parent is recorded before its child, so an order that holds also rules out a cycle.
		if application.Parent != 0 && (out.applications[application.Parent] == nil || application.Parent >= application.ID) {
			return nil, fmt.Errorf("application %d has absent or later parent %d", application.ID, application.Parent)
		}
	}
	known := func(id uint64) bool { return id == 0 || out.applications[id] != nil }
	joined := make(map[uint64]bool, len(evidence.Joins))
	for i := range evidence.Joins {
		join := &evidence.Joins[i]
		if join.ID == 0 || joined[join.ID] {
			return nil, fmt.Errorf("ancestry join %d is unidentified or repeated", join.ID)
		}
		joined[join.ID] = true
		if join.From == join.To || out.segments[join.From] == nil || out.segments[join.To] == nil || !known(join.Application) || !known(join.Ancestor) {
			return nil, fmt.Errorf("ancestry join %d names an absent segment or application", join.ID)
		}
		switch join.Kind {
		case creationJoin:
			if join.Application == 0 || out.joins[join.Application] != nil {
				return nil, fmt.Errorf("creation join %d is of no application or conflicts with another", join.ID)
			}
			out.joins[join.Application] = join
		case nativeJoin:
			if out.detached[join.From] != nil {
				return nil, fmt.Errorf("native join %d conflicts with another", join.ID)
			}
			out.detached[join.From] = join
		case adoptJoin:
		default:
			return nil, fmt.Errorf("ancestry join %d is of unknown kind %q", join.ID, join.Kind)
		}
	}
	if out.segments[evidence.Segment] == nil || !known(evidence.Application) {
		return nil, fmt.Errorf("the request names an absent frame segment or application")
	}
	return out, nil
}

// publication is the native publication that sent a Raw observation's subject. An observation alone
// proves no send, so a missing, refused or differing publication is refused and none is searched for
// further out.
func (n *ancestry) publication(subject string) (*siterecord.Publication, error) {
	published := n.Publication
	switch {
	case n.Attempt == 0 || n.Application == 0:
		return nil, fmt.Errorf("the raw request has no recorded attempt or activation")
	case published == nil:
		return nil, fmt.Errorf("raw attempt %d has no native publication", n.Attempt)
	case !published.Matched || published.Refusal != "":
		return nil, fmt.Errorf("raw attempt %d has a refused native publication %q", n.Attempt, published.Refusal)
	case published.ID == 0 || published.Attempt != n.Attempt || published.Connection == 0 || published.Connection != n.Connection || published.Subject != subject:
		return nil, fmt.Errorf("raw attempt %d has a publication of attempt %d, connection %d and subject %q", n.Attempt, published.Attempt, published.Connection, published.Subject)
	case published.Native == 0 || published.Native == n.PreviousNative:
		return nil, fmt.Errorf("raw attempt %d has a publication of native request %d", n.Attempt, published.Native)
	case n.segments[published.Segment] == nil || n.applications[published.Application] == nil:
		return nil, fmt.Errorf("raw attempt %d has a publication with no frames or activation", n.Attempt)
	}
	for at := n.applications[published.Application]; at.ID != n.Application; at = n.applications[at.Parent] {
		if at.Parent == 0 {
			return nil, fmt.Errorf("raw attempt %d and its publication are in unconnected activations", n.Attempt)
		}
	}
	return published, nil
}
