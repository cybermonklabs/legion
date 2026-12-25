package protocol

import (
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The activation backfill of a moved session. The registration's head names the transfer it
// activates (registration.transfer: its id, start and floor_unknown) and its accepted set, the
// subjects the transfer follows, and fan-out reads no transfer record itself. The registration owes
// every retained source after the exclusive start that matches a subject of its accepted set, up to
// the registration, and every retained agent-input family message of its session above the cut,
// whatever the start, in stored order, then its registration marker, before any later copy. Under
// floor_unknown the start is the stream's first sequence minus one, so the first retained source
// is copied. A backfilled repository's event is decided for the repository it names by the
// authority in force at its own position, which the core rebuilds by walking the chains the
// authority records keep back from a pass record after the source, under the live path's rule.

// backfillItem is one retained source a backfill owes: a copy of origin project, or a repository's
// event that the authority at its position decides for the repository the event names; or a source
// withheld, under withheld, whatever the authority: one the source check withholds (sourceWithheld),
// or a repository's event whose repository its readers disagree on (eventRepository).
type backfillItem struct {
	src        Source
	cls        Classification
	project    string
	github     bool
	repository eventRepo
	withheld   WithheldReason
}

// backfillPending is the read a registration of key that activates transfer waits for: the
// retained sources after the lower of the transfer's start and the cut, before the registration,
// on the subjects of its accepted set and its session's agent-input family.
func (p *Partition) backfillPending(src Source, key ContextKey, transfer listenerwire.CatchupHeadTransfer) Pending {
	after := transfer.Start
	if transfer.FloorUnknown {
		after = 0
	}
	if p.cfg.AgentInputAfter != nil {
		if cut, ok := mapCut(*p.cfg.AgentInputAfter, src.StreamID, p.cfg.Recovery); ok {
			after = min(after, cut.Seq)
		}
	}
	subjects := append(acceptedSubjects(*src.Context), "notifications.legion.*."+native.AgentInputSegment+"."+native.AgentInputVersion+"."+key.Session+".*")
	return Pending{
		Kind: PendingBackfill, Source: src.Position(), After: after, Before: src.Seq,
		Subjects: subjects, Session: key.Session, Context: key.Context,
	}
}

// acceptedSubjects is the text of each topic of rec's registration's accepted set that rec holds,
// in the order of the set's digests: the subjects a transfer the registration activates follows.
func acceptedSubjects(rec ContextRecord) []string {
	var subjects []string
	for _, digest := range slices.Sorted(slices.Values(rec.Head.Registration.Accepted)) {
		if text, ok := rec.Texts[digest]; ok {
			subjects = append(subjects, text)
		}
	}
	return subjects
}

// backfillFollowed reports whether a backfill of exclusive start copies src by one of followed:
// src is after the start and a subject of followed holds its subject.
func backfillFollowed(followed []string, start uint64, src Source) bool {
	return src.Seq > start && follows(followed, src.Subject)
}

// resumeBackfill plans the held registration's backfill from the retained sources read for it. A
// backfill with a repository's event among them waits for the authority read; any other is decided
// at once.
func (p *Partition) resumeBackfill(read Read) (Result, error) {
	h := p.held
	if err := inStoredOrder(read.Sources); err != nil {
		return Result{}, err
	}
	transfer := *h.source.Context.Head.Registration.Transfer
	followed := acceptedSubjects(*h.source.Context)
	start := transfer.Start
	if transfer.FloorUnknown {
		start = 0
		if read.FirstSeq > 0 {
			start = read.FirstSeq - 1
		}
	}
	key, st := h.key, h.context
	var items []backfillItem
	var keys []string
	var since time.Time
	var first, through uint64
	for _, src := range read.Sources {
		if src.Seq >= h.source.Seq {
			continue
		}
		cls := Classify(src.Subject)
		item := backfillItem{src: src, cls: cls, project: cls.Project}
		switch {
		case cls.Class == ClassAgentInput:
			if cls.Session != key.Session || !p.aboveCut(src) || !p.permits(st, cls.Project, src.Subject) {
				continue
			}
		case !backfillFollowed(followed, start, src):
			continue
		case cls.Class == ClassTopic:
			if !p.permits(st, cls.Project, src.Subject) {
				continue
			}
		case cls.Class == ClassDirect || cls.Class == ClassProjectlessDirect:
			if cls.Session != key.Session || laneRefusal(src, cls) != nil || !p.permits(st, cls.Project, src.Subject) {
				continue
			}
		case cls.Class == ClassGitHub:
			item.github = true
			if item.withheld = p.sourceWithheld(src); item.withheld != "" {
				break
			}
			if item.repository, item.withheld = eventRepository(src, cls); item.withheld != "" {
				break
			}
			if from := src.StoredAt.Add(-p.freshnessWindow()); since.IsZero() || from.Before(since) {
				since = from
			}
			if first == 0 {
				first = src.Seq
			}
			through = src.Seq
			keys = append(keys, item.repository.key())
		default:
			continue
		}
		if !item.github {
			item.withheld = p.sourceWithheld(src)
		}
		items = append(items, item)
	}
	h.items = items
	if through == 0 {
		return p.finishBackfill(nil)
	}
	h.pending = Pending{
		Kind: PendingBackfillAuthority, Source: h.source.Position(), After: first, Since: since, Through: through,
		Session: key.Session, Context: key.Context, Keys: slices.Compact(slices.Sorted(slices.Values(keys))),
	}
	pending := h.pending
	return Result{Source: h.source.Position(), Class: h.cls.Class, Pending: &pending}, nil
}

// githubDecision is how the authority at a backfilled repository's event's position decides it.
type githubDecision struct {
	admitted []string
	reason   WithheldReason
	marked   bool
}

// resumeBackfillAuthority decides the held backfill's repository events with the authority read
// for them, then finishes the backfill. A source whose first deciding pass after it the read does
// not hold leaves the backfill held, and the next read goes through the first pass record after
// the newest one this read holds.
func (p *Partition) resumeBackfillAuthority(read Read) (Result, error) {
	h := p.held
	c, err := readChains(read.Sources, read.RaceWrites)
	if err != nil {
		return Result{}, err
	}
	decisions := make(map[uint64]githubDecision, len(h.items))
	for _, item := range h.items {
		if !item.github || item.withheld != "" {
			continue
		}
		decision, decided, err := p.authorityAt(item, c, read)
		if err != nil {
			return Result{}, err
		}
		if !decided {
			if n := len(c.passes); n > 0 && c.passes[n-1].src.Seq > item.src.Seq {
				h.pending.PassAfter = max(h.pending.PassAfter, c.passes[n-1].src.Seq)
			}
			pending := h.pending
			return Result{Source: h.source.Position(), Class: h.cls.Class, Pending: &pending}, nil
		}
		decisions[item.src.Seq] = decision
	}
	return p.finishBackfill(decisions)
}

// authorityAt decides a backfilled repository's event by the authority at its own position, from
// the chains read for it, beginning at the first pass record after it that decides it (decidesAt,
// under the registration's ENVOY_CONTROL identity) and the index that pass names. With deciding
// passes covering positions in the freshness window before it, it decides by their reads and by
// the set of its event's repository at its position, which the walk of its key's chain back from
// the index's record reaches; a key the index does not list has no set. With none there, the first
// deciding pass after it decides it, by that pass's read and the set the index gives. A record the
// walk needs that the read does not hold, which its reader proved aged out, and a window before the
// source that read proves the stream no longer keeps (Read.FirstStoredAt, Read.ReadAt), withhold
// the source with a marker. It is false while the read holds no deciding pass after the source.
func (p *Partition) authorityAt(item backfillItem, c chains, read Read) (githubDecision, bool, error) {
	src := item.src
	control := p.held.source.ControlStreamID
	notRetained := githubDecision{reason: WithheldAuthorityNotRetained, marked: true}
	at := slices.IndexFunc(c.passes, func(pass chainPass) bool { return pass.src.Seq > src.Seq && p.decidesAt(pass, src, control) })
	if at < 0 {
		return githubDecision{}, false, nil
	}
	deciding := c.passes[at]
	index, err := c.indexOf(deciding)
	if err != nil {
		return githubDecision{}, false, err
	}
	var window []chainPass
	for _, pass := range c.passes[:at] {
		if pass.src.Seq < src.Seq && p.decidesAt(pass, src, control) {
			window = append(window, pass)
		}
	}
	fresh := func(project string) bool {
		return slices.ContainsFunc(window, func(pass chainPass) bool { return pass.read[project] })
	}
	setAt := src.Seq
	if len(window) == 0 {
		// A "no message" proves nothing, so only the first sequence's stored time after the
		// window, or the window's age past the stream's by fan-out's clock and the shared skew
		// bound, proves its passes gone.
		from := src.StoredAt.Add(-p.freshnessWindow())
		aged := !read.ReadAt.IsZero() && from.Before(read.ReadAt.Add(-(RetentionAge + contracts.ClockSkewBound)))
		if read.FirstStoredAt.After(from) || aged {
			return notRetained, true, nil
		}
		setAt = deciding.src.Seq
		fresh = func(project string) bool { return deciding.read[project] }
	}
	var set []string
	key := item.repository.key()
	if seq, listed := index[key]; listed {
		var whole bool
		if set, whole, err = c.setAt(key, item.repository, seq, setAt); err != nil {
			return githubDecision{}, false, err
		}
		if !whole {
			return notRetained, true, nil
		}
	}
	admitted, reason, marked := p.authorityFor(p.held.context, src, set, fresh)
	return githubDecision{admitted: admitted, reason: reason, marked: marked}, true, nil
}

// finishBackfill owes the held backfill's writes in stored order, each repository's event as
// decisions decide it, then the registration's marker, one wake of an absent session and a copy
// wake of a marked one, and stores the registration's context.
func (p *Partition) finishBackfill(decisions map[uint64]githubDecision) (Result, error) {
	h := p.held
	key, st := h.key, h.context
	result := Result{Source: h.source.Position(), Class: h.cls.Class}
	mailbox, err := native.SessionMailboxSubject(key.Session, key.Context)
	if err != nil {
		return Result{}, err
	}
	stamp := []string{key.Context}
	var wake []string
	for _, item := range h.items {
		projects := wakeProjects(item.project, st)
		if item.github || item.withheld != "" {
			decision := decisions[item.src.Seq]
			if item.withheld != "" {
				decision = githubDecision{reason: item.withheld}
			}
			if len(decision.admitted) == 0 {
				result.Withheld = append(result.Withheld, Withheld{Source: item.src.Position(), Session: key.Session, Context: key.Context, Reason: decision.reason})
				if decision.marked {
					result.Writes = append(result.Writes, Write{
						Kind: WriteMarker, Marker: native.GapKindRepositoryWithheld, Session: key.Session, Context: key.Context,
						Mailbox: mailbox, Source: item.src.Position(),
					})
				}
				continue
			}
			projects = decision.admitted
		}
		result.Writes = append(result.Writes, Write{
			Kind: WriteCopy, Session: key.Session, Context: key.Context, Mailbox: mailbox,
			Source: item.src.Position(), OriginSubject: item.src.Subject, OriginProject: item.project, SessionContexts: stamp,
		})
		wake = append(wake, projects...)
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
	if p.ages[key.Session] != nil {
		sources := make(map[uint64]Source, len(h.items))
		for _, item := range h.items {
			sources[item.src.Seq] = item.src
		}
		result.Writes = append(result.Writes, p.copyWakes(result.Writes, func(w Write) Source { return sources[w.Source.Seq] }, h.source.StoredAt)...)
	}
	p.held = nil
	p.state.Applied = h.source.Position()
	return result, nil
}

// inStoredOrder refuses sources whose sequences do not rise.
func inStoredOrder(sources []Source) error {
	for i := 1; i < len(sources); i++ {
		if sources[i].Seq <= sources[i-1].Seq {
			return fmt.Errorf("%w: read source %d after %d", errOrder, sources[i].Seq, sources[i-1].Seq)
		}
	}
	return nil
}
