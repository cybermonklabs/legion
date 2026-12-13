package protocol

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Repository authority: partition 0's change and pass records, applied at their sequences into
// each project's state, and the freshness rule each GitHub source is decided by.

// applyChange applies an authority change record: the key's set in force is the record's
// projects, and an empty set is no set.
func (p *Partition) applyChange(src Source, cls Classification) error {
	rec, err := listenerwire.DecodeCatchup[listenerwire.CatchupRepositoryAuthorityRecord](src.Data)
	if err != nil {
		return err
	}
	if key := rec.Owner + "." + rec.Repo; key != cls.Key {
		return fmt.Errorf("protocol: the authority change of %s names %s", cls.Key, key)
	}
	if p.state.Authority == nil {
		p.state.Authority = map[string]listenerwire.FanoutAuthorityState{}
	}
	for project, state := range p.state.Authority {
		at, found := slices.BinarySearch(state.Keys, cls.Key)
		switch named := slices.Contains(rec.Projects, project); {
		case named && !found:
			state.Keys = slices.Insert(state.Keys, at, cls.Key)
		case !named && found:
			state.Keys = slices.Delete(state.Keys, at, at+1)
		default:
			continue
		}
		p.state.Authority[project] = state
	}
	for _, project := range rec.Projects {
		if _, ok := p.state.Authority[project]; !ok {
			p.state.Authority[project] = listenerwire.FanoutAuthorityState{Project: project, Keys: []string{cls.Key}}
		}
	}
	return nil
}

// applyPass applies a pass record: the partition's newest pass, and the last successful pass of
// each project it read.
func (p *Partition) applyPass(src Source) error {
	rec, err := listenerwire.DecodeCatchup[listenerwire.CatchupPassRecord](src.Data)
	if err != nil {
		return err
	}
	p.state.LastPass = &Pass{Seq: src.Seq, At: src.StoredAt}
	if p.state.Authority == nil {
		p.state.Authority = map[string]listenerwire.FanoutAuthorityState{}
	}
	for _, line := range rec.Projects {
		if line.Outcome != listenerwire.CatchupPassSucceeded {
			continue
		}
		state, ok := p.state.Authority[line.Project]
		if !ok {
			state = listenerwire.FanoutAuthorityState{Project: line.Project, Keys: []string{}}
		}
		seq := src.Seq
		state.PassSeq, state.PassAt = &seq, src.StoredAt
		p.state.Authority[line.Project] = state
	}
	return nil
}

// setInForce is the projects whose keys name key, in ascending order: the key's set in force.
func (p *Partition) setInForce(key string) []string {
	var set []string
	for project, state := range p.state.Authority {
		if _, found := slices.BinarySearch(state.Keys, key); found {
			set = append(set, project)
		}
	}
	slices.Sort(set)
	return set
}

// within reports whether a record stored at stored is at most the partition's freshness window
// before a source stored at source. Stored times are the server's and may run backwards against
// sequences, so a record stored after the source counts as within.
func (p *Partition) within(stored, source time.Time) bool {
	return source.Sub(stored) <= p.freshnessWindow()
}

// freshnessWindow is the configuration's freshness window, or the spec's FreshnessWindow where it
// names none.
func (p *Partition) freshnessWindow() time.Duration {
	return cmp.Or(p.cfg.FreshnessWindow, FreshnessWindow)
}

// github decides a GitHub source by the authority rule. A project is fresh when a pass naming it
// read was stored within the freshness window before the source; when no pass record at all was
// stored in that window, the writer was not running, and the source is held until the first pass
// after it, which decides it with the set in force there.
func (p *Partition) github(src Source, cls Classification, result Result) (Result, error) {
	var followers []ContextKey
	for _, key := range p.order {
		if st := p.state.Contexts[key]; registered(st, src.Seq) && follows(st.Topics, src.Subject) {
			followers = append(followers, key)
		}
	}
	if len(followers) == 0 {
		p.state.Applied = src.Position()
		return result, nil
	}
	if p.state.LastPass == nil || !p.within(p.state.LastPass.At, src.StoredAt) {
		pending := Pending{Kind: PendingPass, Source: src.Position(), After: src.Seq}
		p.held = &held{pending: pending, source: src, cls: cls, followers: followers}
		result.Pending = &pending
		return result, nil
	}
	fresh := func(project string) bool {
		state, ok := p.state.Authority[project]
		return ok && state.PassSeq != nil && p.within(state.PassAt, src.StoredAt)
	}
	if err := p.decideGitHub(src, followers, p.setInForce(cls.Key), fresh, &result); err != nil {
		return Result{}, err
	}
	p.state.Applied = src.Position()
	return result, nil
}

// resumePass decides the held GitHub source with the authority records read after it: the first
// pass record among them decides it, with the set in force at that pass. The records are applied
// to the state only when the partition reaches them in order.
func (p *Partition) resumePass(read Read) (Result, error) {
	h := p.held
	result := Result{Source: h.source.Position(), Class: h.cls.Class}
	set := p.setInForce(h.cls.Key)
	last := h.source.Seq
	for _, src := range read.Sources {
		if src.Seq <= last {
			return Result{}, fmt.Errorf("%w: authority record %d after %d", errOrder, src.Seq, last)
		}
		last = src.Seq
		switch cls := Classify(src.Subject); cls.Class {
		case ClassAuthorityChange:
			rec, err := listenerwire.DecodeCatchup[listenerwire.CatchupRepositoryAuthorityRecord](src.Data)
			if err != nil {
				return Result{}, fmt.Errorf("protocol: the authority change at %d: %w", src.Seq, err)
			}
			if cls.Key == h.cls.Key {
				set = slices.Sorted(slices.Values(rec.Projects))
			}
		case ClassAuthorityPass:
			rec, err := listenerwire.DecodeCatchup[listenerwire.CatchupPassRecord](src.Data)
			if err != nil {
				return Result{}, fmt.Errorf("protocol: the pass record at %d: %w", src.Seq, err)
			}
			read := map[string]bool{}
			for _, line := range rec.Projects {
				read[line.Project] = line.Outcome == listenerwire.CatchupPassSucceeded
			}
			fresh := func(project string) bool { return read[project] }
			if err := p.decideGitHub(h.source, h.followers, set, fresh, &result); err != nil {
				return Result{}, err
			}
			p.held = nil
			p.state.Applied = h.source.Position()
			return result, nil
		default:
			return Result{}, fmt.Errorf("protocol: a pass read holds %s, which is no authority record", src.Subject)
		}
	}
	pending := h.pending
	result.Pending = &pending
	return result, nil
}

// decideGitHub decides src for each following context by authorityFor: a copy, or a withholding
// with its repository_withheld marker where it owes one.
func (p *Partition) decideGitHub(src Source, followers []ContextKey, set []string, fresh func(string) bool, result *Result) error {
	var recipients []recipient
	var markers []Write
	for _, key := range followers {
		admitted, reason, marked := p.authorityFor(p.state.Contexts[key], src, set, fresh)
		if len(admitted) > 0 {
			recipients = append(recipients, recipient{key: key, wake: admitted})
			continue
		}
		result.Withheld = append(result.Withheld, Withheld{Source: src.Position(), Session: key.Session, Context: key.Context, Reason: reason})
		if marked {
			marker, err := withheldMarker(key, src)
			if err != nil {
				return err
			}
			markers = append(markers, marker)
		}
	}
	writes, err := p.copies(src, recipients, markers)
	if err != nil {
		return err
	}
	result.Writes = writes
	return nil
}

// authorityFor decides a GitHub source src for a context of state st, under the key's set in
// force and the projects fresh for the source: the projects of set that are fresh and that the
// context's scope permits, which admit a copy; else why it is withheld, and whether it owes a
// repository_withheld marker, which it does when a project of the context's scope is stale.
func (p *Partition) authorityFor(st ContextState, src Source, set []string, fresh func(string) bool) (admitted []string, reason WithheldReason, marked bool) {
	for _, project := range set {
		if fresh(project) && p.permits(st, project, src.Subject) {
			admitted = append(admitted, project)
		}
	}
	if len(admitted) > 0 {
		return admitted, "", false
	}
	stale := slices.ContainsFunc(st.Scope.Projects, func(project string) bool { return !fresh(project) })
	switch {
	case len(set) == 0:
		return nil, WithheldUnknownRepository, stale
	case stale:
		return nil, WithheldStale, true
	}
	return nil, WithheldOutsideProjects, false
}

// withheldMarker is the repository_withheld gap marker of src in key's mailbox.
func withheldMarker(key ContextKey, src Source) (Write, error) {
	mailbox, err := native.SessionMailboxSubject(key.Session, key.Context)
	if err != nil {
		return Write{}, err
	}
	return Write{
		Kind: WriteMarker, Marker: native.GapKindRepositoryWithheld, Session: key.Session, Context: key.Context,
		Mailbox: mailbox, Source: src.Position(),
	}, nil
}
