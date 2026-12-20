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
// authority in force at its own position, which the core rebuilds from the authority records the
// stream keeps, under the live path's rule.

// backfillItem is one retained source a backfill owes: a copy of origin project, or a repository's
// event that the authority at its position decides for the repository the event names, or that
// event withholds, under withheld, whatever the authority (eventRepository).
type backfillItem struct {
	src        Source
	cls        Classification
	project    string
	github     bool
	repository string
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
	var since time.Time
	var through uint64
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
			if cls.Session != key.Session || !p.permits(st, cls.Project, src.Subject) {
				continue
			}
		case cls.Class == ClassGitHub:
			item.github = true
			if item.repository, item.withheld = eventRepository(src, cls); item.withheld != "" {
				break
			}
			if from := src.StoredAt.Add(-AuthorityRewriteInterval); since.IsZero() || from.Before(since) {
				since = from
			}
			through = max(through, src.Seq)
		default:
			continue
		}
		items = append(items, item)
	}
	h.items = items
	if through == 0 {
		return p.finishBackfill(nil)
	}
	h.pending = Pending{
		Kind: PendingBackfillAuthority, Source: h.source.Position(), Since: since, Through: through,
		Session: key.Session, Context: key.Context,
		Subjects: []string{AuthorityRecords},
	}
	pending := h.pending
	return Result{Source: h.source.Position(), Class: h.cls.Class, Pending: &pending}, nil
}

// authorityRecord is an authority change or pass record of a backfill's authority read, decoded.
type authorityRecord struct {
	src Source
	// repository and set are a change record's repository and its set; read is a pass record's
	// projects read.
	repository string
	set        []string
	pass       bool
	read       map[string]bool
}

// githubDecision is how the authority at a backfilled repository's event's position decides it.
type githubDecision struct {
	admitted []string
	reason   WithheldReason
	marked   bool
}

// resumeBackfillAuthority decides the held backfill's repository events with the authority records
// read for them, then finishes the backfill. A source with no pass in the freshness window before
// it whose first pass after it the read does not hold leaves the backfill held.
func (p *Partition) resumeBackfillAuthority(read Read) (Result, error) {
	h := p.held
	if err := inStoredOrder(read.Sources); err != nil {
		return Result{}, err
	}
	records := make([]authorityRecord, 0, len(read.Sources))
	for _, src := range read.Sources {
		switch Classify(src.Subject).Class {
		case ClassAuthorityChange:
			repository, set, err := authorityChangeOf(src)
			if err != nil {
				return Result{}, fmt.Errorf("protocol: the authority change at %d: %w", src.Seq, err)
			}
			records = append(records, authorityRecord{src: src, repository: repository, set: set})
		case ClassAuthorityPass:
			rec, err := listenerwire.DecodeCatchup[listenerwire.CatchupPassRecord](src.Data)
			if err != nil {
				return Result{}, fmt.Errorf("protocol: the pass record at %d: %w", src.Seq, err)
			}
			read := map[string]bool{}
			for _, line := range rec.Projects {
				read[line.Project] = line.Outcome == listenerwire.CatchupPassSucceeded
			}
			records = append(records, authorityRecord{src: src, pass: true, read: read})
		default:
			return Result{}, fmt.Errorf("protocol: an authority read holds %s, which is no authority record", src.Subject)
		}
	}
	decisions := make(map[uint64]githubDecision, len(h.items))
	for _, item := range h.items {
		if !item.github || item.withheld != "" {
			continue
		}
		decision, decided := p.authorityAt(item, records, read)
		if !decided {
			pending := h.pending
			return Result{Source: h.source.Position(), Class: h.cls.Class, Pending: &pending}, nil
		}
		decisions[item.src.Seq] = decision
	}
	return p.finishBackfill(decisions)
}

// authorityAt decides a backfilled repository's event by the authority at its own position, from
// records: the set the newest record of its event's repository at or before it names, and the
// passes stored in the freshness window before it, or, with none there, the first pass after it
// and the set in force there. A record the decision needs that read proves the stream no longer
// keeps (Read.FirstStoredAt, Read.ReadAt) withholds the source with a marker. It is false while
// the read holds no first pass after a source that needs one.
func (p *Partition) authorityAt(item backfillItem, records []authorityRecord, read Read) (githubDecision, bool) {
	src := item.src
	// retained reports whether the records stored from before ahead of src may still be kept: a
	// "no message" proves nothing, so only the first sequence's stored time after them, or their
	// age past the stream's by fan-out's clock and the shared skew bound, proves them gone.
	retained := func(before time.Duration) bool {
		from := src.StoredAt.Add(-before)
		aged := !read.ReadAt.IsZero() && from.Before(read.ReadAt.Add(-(RetentionAge + contracts.ClockSkewBound)))
		return !read.FirstStoredAt.After(from) && !aged
	}
	setBefore := func(seq uint64) ([]string, bool) {
		var set []string
		found := false
		for _, rec := range records {
			if rec.src.Seq < seq && !rec.pass && rec.repository == item.repository {
				set, found = rec.set, true
			}
		}
		return set, found
	}
	notRetained := githubDecision{reason: WithheldAuthorityNotRetained, marked: true}
	set, found := setBefore(src.Seq)
	if !found && !retained(AuthorityRewriteInterval) {
		return notRetained, true
	}
	var window []authorityRecord
	for _, rec := range records {
		if rec.pass && rec.src.Seq < src.Seq && p.within(rec.src.StoredAt, src.StoredAt) {
			window = append(window, rec)
		}
	}
	fresh := func(project string) bool {
		return slices.ContainsFunc(window, func(rec authorityRecord) bool { return rec.read[project] })
	}
	if len(window) == 0 {
		if !retained(p.freshnessWindow()) {
			return notRetained, true
		}
		at := slices.IndexFunc(records, func(rec authorityRecord) bool { return rec.pass && rec.src.Seq > src.Seq })
		if at < 0 {
			return githubDecision{}, false
		}
		deciding := records[at]
		if set, found = setBefore(deciding.src.Seq); !found && !retained(AuthorityRewriteInterval) {
			return notRetained, true
		}
		fresh = func(project string) bool { return deciding.read[project] }
	}
	admitted, reason, marked := p.authorityFor(p.held.context, src, set, fresh)
	return githubDecision{admitted: admitted, reason: reason, marked: marked}, true
}

// finishBackfill owes the held backfill's writes in stored order, each repository's event as
// decisions decide it, then the registration's marker and one wake of an absent session, and
// stores the registration's context.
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
		if item.github {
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
