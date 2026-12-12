package protocol

import (
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// The activation backfill of a moved session. Catch-up's registration record copies the transfer's
// start, floor_unknown and followed subjects from the transfer key, and fan-out reads no transfer
// record itself. The registration owes every retained source after the exclusive start that matches
// a followed subject after that subject's own interval start, up to the registration, and every
// retained agent-input family message of its session above the cut, whatever the start, in stored
// order, then its registration marker, before any later copy. Under floor_unknown the start is the
// stream's first sequence minus one, so the first retained source is copied.

// backfillPending is the read a registration of key that activates transfer waits for: the
// retained sources after the lower of the transfer's start and the cut, before the registration,
// on its followed subjects and its session's agent-input family.
func (p *Partition) backfillPending(src Source, key ContextKey, transfer native.TransferRegistration) Pending {
	after := transfer.Start
	if transfer.FloorUnknown {
		after = 0
	}
	if p.cfg.AgentInputAfter != nil {
		if cut, ok := MapCut(*p.cfg.AgentInputAfter, src.StreamID, p.cfg.Recovery); ok {
			after = min(after, cut.Seq)
		}
	}
	subjects := make([]string, 0, len(transfer.Followed)+1)
	for _, followed := range transfer.Followed {
		subjects = append(subjects, followed.Subject)
	}
	subjects = append(subjects, "notifications.legion.*."+native.AgentInputSegment+"."+native.AgentInputVersion+"."+key.Session+".*")
	return Pending{
		Kind: PendingBackfill, Source: src.Position(), After: after, Before: src.Seq,
		Subjects: subjects, Session: key.Session, Context: key.Context,
	}
}

// backfillFollowed reports whether a transfer of exclusive start copies src by a followed subject:
// one holds src's subject, and src is after that subject's interval start, which a subject followed
// from the transfer's start takes as start.
func backfillFollowed(transfer native.TransferRegistration, start uint64, src Source) bool {
	for _, followed := range transfer.Followed {
		after := followed.After
		if after <= transfer.Start {
			after = start
		}
		if src.Seq > after && follows([]string{followed.Subject}, src.Subject) {
			return true
		}
	}
	return false
}

// resumeBackfill decides the held registration with the retained sources read for it, then stores
// its context and owes its registration marker after the backfill's copies.
func (p *Partition) resumeBackfill(read Read) (Result, error) {
	h := p.held
	for i := 1; i < len(read.Sources); i++ {
		if read.Sources[i].Seq <= read.Sources[i-1].Seq {
			return Result{}, fmt.Errorf("%w: retained source %d after %d", errOrder, read.Sources[i].Seq, read.Sources[i-1].Seq)
		}
	}
	transfer := *h.source.Context.Transfer
	start := transfer.Start
	if transfer.FloorUnknown {
		start = 0
		if read.FirstSeq > 0 {
			start = read.FirstSeq - 1
		}
	}
	key, st := h.key, h.context
	result := Result{Source: h.source.Position(), Class: h.cls.Class}
	stamp := []string{key.Context}
	var wake []string
	for _, src := range read.Sources {
		if src.Seq >= h.source.Seq {
			continue
		}
		cls := Classify(src.Subject)
		project, copied := "", false
		switch {
		case cls.Class == ClassAgentInput:
			copied = cls.Session == key.Session && p.aboveCut(src) && p.permits(st, cls.Project, src.Subject)
			project = cls.Project
		case !backfillFollowed(transfer, start, src):
		case cls.Class == ClassTopic:
			copied, project = p.permits(st, cls.Project, src.Subject), cls.Project
		case cls.Class == ClassDirect || cls.Class == ClassProjectlessDirect:
			copied = cls.Session == key.Session && p.permits(st, cls.Project, src.Subject)
			project = cls.Project
		case cls.Class == ClassGitHub:
			// The partition holds the authority state at the registration, not at the source's
			// earlier position: no pass it holds was stored in the 60 seconds before the source, so
			// each project of the scope is stale for it.
			if len(st.Scope.Projects) > 0 {
				marker, err := withheldMarker(key, src)
				if err != nil {
					return Result{}, err
				}
				result.Writes = append(result.Writes, marker)
				result.Withheld = append(result.Withheld, Withheld{Session: key.Session, Context: key.Context, Reason: WithheldStale})
			}
		}
		if !copied {
			continue
		}
		mailbox, err := native.SessionMailboxSubject(key.Session, key.Context)
		if err != nil {
			return Result{}, err
		}
		result.Writes = append(result.Writes, Write{
			Kind: WriteCopy, Session: key.Session, Context: key.Context, Mailbox: mailbox,
			Source: src.Position(), OriginSubject: src.Subject, OriginProject: project, SessionContexts: stamp,
		})
		wake = append(wake, wakeProjects(project, st)...)
	}
	marker, err := registrationMarker(key, h.source)
	if err != nil {
		return Result{}, err
	}
	result.Writes = append(result.Writes, marker)
	if len(wake) > 0 && p.absent(key.Session, h.source) {
		result.Writes = append(result.Writes, Write{Kind: WriteWake, Session: key.Session, Source: h.source.Position(), Projects: slices.Compact(slices.Sorted(slices.Values(wake)))})
	}
	p.storeContext(key, st, false, h.source)
	p.held = nil
	p.state.Applied = h.source.Position()
	return result, nil
}
