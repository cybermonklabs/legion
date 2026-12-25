package protocol

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/githubevent"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Repository authority: partition 0's key and pass records, applied at their sequences into each
// project's state, and the freshness rule each GitHub source is decided by, under the set in force
// of the repository its event names. Each record names the message stored before it on its subject
// (listenerwire.DecodeCatchupChained), and a validation record among them decides nothing: it is a
// position a reader passes over to the record it names.

// AuthorityRepository is a repository as its key's authority record names it, and as a project's
// authority state lists it: its owner and name, each lower-cased as the record holds them, joined
// by a dot. GitHub compares owners and names ignoring case, and an owner holds no dot, so the first
// dot ends the owner and the form names one repository alone, a dot of its name kept.
func AuthorityRepository(owner, name string) string {
	return strings.ToLower(owner) + "." + strings.ToLower(name)
}

// authorityKey is the key repository (AuthorityRepository) is recorded under, its authority
// subject's tokens after native.AuthorityRecordPrefix, or "" for a repository no key names.
func authorityKey(repository string) string {
	owner, name, _ := strings.Cut(repository, ".")
	subject, err := native.RepositoryAuthoritySubject(owner, name)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(subject, native.AuthorityRecordPrefix)
}

// chainLink is one message of an authority chain, of a key's authority subject or of the pass
// subject, as the core reads it: its subject, whether it is a validation record, the sequence it
// names, and for a key's record the set of each repository it lists (AuthorityRepository), in
// ascending order. A repository of the key that a record does not list has no set.
type chainLink struct {
	subject    string
	validation bool
	names      uint64
	sets       map[string][]string
}

// keyLinkOf reads src, a message of a key's authority subject, as a link of that key's chain: a
// validation record, which decides nothing, or a record, with the set of each repository it lists.
// A record that lists a repository of another key is refused.
func keyLinkOf(src Source) (chainLink, error) {
	link, err := listenerwire.DecodeCatchupChained[listenerwire.CatchupRepositoryAuthorityRecord](src.Seq, src.Header[listenerwire.CatchupAuthorityValidationHeader], src.Data)
	if err != nil {
		return chainLink{}, err
	}
	out := chainLink{subject: src.Subject, validation: link.Validation, names: link.Names}
	if link.Validation {
		return out, nil
	}
	out.sets = make(map[string][]string, len(link.Record.Repositories))
	for _, repository := range link.Record.Repositories {
		if subject, err := native.RepositoryAuthoritySubject(repository.Owner, repository.Repo); err != nil || subject != src.Subject {
			return chainLink{}, fmt.Errorf("protocol: the authority record on %s lists %s/%s, which is no repository of its key", src.Subject, repository.Owner, repository.Repo)
		}
		out.sets[AuthorityRepository(repository.Owner, repository.Repo)] = repository.Projects
	}
	return out, nil
}

// key is the key of a link of a key's chain, its subject's tokens after
// native.AuthorityRecordPrefix.
func (l chainLink) key() string {
	return strings.TrimPrefix(l.subject, native.AuthorityRecordPrefix)
}

// passOf reads src, a message of the pass subject, as a link of the pass chain: a validation record
// answers validation and is no pass.
func passOf(src Source) (rec listenerwire.CatchupPassRecord, validation bool, err error) {
	link, err := listenerwire.DecodeCatchupChained[listenerwire.CatchupPassRecord](src.Seq, src.Header[listenerwire.CatchupAuthorityValidationHeader], src.Data)
	return link.Record, link.Validation, err
}

// passRead is each project of rec and whether its read succeeded.
func passRead(rec listenerwire.CatchupPassRecord) map[string]bool {
	read := make(map[string]bool, len(rec.Projects))
	for _, line := range rec.Projects {
		read[line.Project] = line.Outcome == listenerwire.CatchupPassSucceeded
	}
	return read
}

// eventRepo is the repository a GitHub source's event names (eventRepository), its owner and name
// as the event writes them.
type eventRepo struct{ owner, name string }

// key is the authority key the repository is recorded under (authorityKey).
func (r eventRepo) key() string {
	return authorityKey(AuthorityRepository(r.owner, r.name))
}

// namedBy reports whether repository, as a key's record and a project's authority state name it
// (AuthorityRepository), is r by githubevent.NamedOne: owner and name each compared ignoring case
// and nothing else, the rule the edge relay and catch-up's stored read decide a GitHub event by.
// An owner holds no dot, so the first dot ends it.
func (r eventRepo) namedBy(repository string) bool {
	owner, name, _ := strings.Cut(repository, ".")
	return githubevent.NamedOne(owner, name, r.owner, r.name)
}

// eventRepository is the repository a GitHub source's event itself names, read from its stored
// envelope's payload by the exact keys the session's plugin reads, the CI kind's by GitHub's own
// repository object (githubevent.Repository), never from its subject: a subject writes a dot in a
// name as an underscore, so acme/a.b and acme/a_b publish on one subject and share its key. Where
// it reads none, it answers why the source is withheld from every context that follows it, with no
// marker: not_in_project for an event that names no repository, or one whose key is not the
// subject's, so that no record of the subject's key can list it; ambiguous_key or prototype_key
// for one that names its payload or repository under keys its readers disagree on.
func eventRepository(src Source, cls Classification) (eventRepo, WithheldReason) {
	owner, name, named, err := githubevent.Repository(src.Subject, src.Data)
	switch {
	case errors.Is(err, githubevent.ErrPrototypeKey):
		return eventRepo{}, WithheldPrototypeKey
	case err != nil:
		return eventRepo{}, WithheldAmbiguousKey
	case !named:
		return eventRepo{}, WithheldNotInProject
	}
	subject, err := native.RepositoryAuthoritySubject(owner, name)
	if err != nil || strings.TrimPrefix(subject, native.AuthorityRecordPrefix) != cls.Key {
		return eventRepo{}, WithheldNotInProject
	}
	return eventRepo{owner: owner, name: name}, ""
}

// applyChange applies a key's authority record: the sets in force of the key's repositories are the
// record's, so a repository of the key that it does not list has no set. A validation record
// applies nothing.
func (p *Partition) applyChange(src Source) error {
	link, err := keyLinkOf(src)
	if err != nil || link.validation {
		return err
	}
	key := link.key()
	if p.state.Authority == nil {
		p.state.Authority = map[string]listenerwire.FanoutAuthorityState{}
	}
	for project, state := range p.state.Authority {
		kept := slices.DeleteFunc(slices.Clone(state.Keys), func(repository string) bool { return authorityKey(repository) == key })
		if len(kept) != len(state.Keys) {
			state.Keys = kept
			p.state.Authority[project] = state
		}
	}
	for _, repository := range slices.Sorted(maps.Keys(link.sets)) {
		for _, project := range link.sets[repository] {
			state, ok := p.state.Authority[project]
			if !ok {
				state = listenerwire.FanoutAuthorityState{Project: project, Keys: []string{}}
			}
			if at, found := slices.BinarySearch(state.Keys, repository); !found {
				state.Keys = slices.Insert(state.Keys, at, repository)
			}
			p.state.Authority[project] = state
		}
	}
	return nil
}

// applyPass applies a pass record that decides at its own position (decides): the partition's
// newest deciding pass, the last successful pass of each project it read, and the line of each
// project it names, each at its covered time. A line's visibility replaces the project's visibility
// in force, and a line with none clears it, whatever the line's read of the project's
// repositories. A pass that names other identities than the source's of ENVOY_CONTROL or
// ENVOY_NOTIFICATIONS applies nothing, and one under new identities clears every project's last
// successful pass and visibility, which were under earlier ones. A validation record of the pass
// subject is no pass and applies nothing.
func (p *Partition) applyPass(src Source) error {
	rec, validation, err := passOf(src)
	if err != nil || validation || !decides(rec, src.StreamID, src.ControlStreamID) {
		return err
	}
	if p.state.Authority == nil {
		p.state.Authority = map[string]listenerwire.FanoutAuthorityState{}
	}
	last := p.state.LastPass
	if last != nil && !current(*last, rec.NotificationsStreamID, rec.ControlStreamID) {
		for project, state := range p.state.Authority {
			state.PassSeq, state.PassAt = nil, time.Time{}
			state.PassVisibility, state.PassVisibilityRevision, state.PassVisibilityAt = "", nil, time.Time{}
			p.state.Authority[project] = state
		}
		last = nil
	}
	covered := rec.CoveredAt
	if last != nil && last.At.After(covered) {
		covered = last.At
	}
	p.state.LastPass = &Pass{Seq: src.Seq, At: covered, Control: rec.ControlStreamID, Notifications: rec.NotificationsStreamID}
	for _, line := range rec.Projects {
		read := line.Outcome == listenerwire.CatchupPassSucceeded
		visible := line.Visibility != native.ProjectVisibilityUnknown && line.VisibilityRevision != nil
		state, ok := p.state.Authority[line.Project]
		if !ok && !read && !visible {
			continue
		}
		if !ok {
			state = listenerwire.FanoutAuthorityState{Project: line.Project, Keys: []string{}}
		}
		if read {
			seq := src.Seq
			state.PassSeq, state.PassAt = &seq, rec.CoveredAt
		}
		state.PassVisibility, state.PassVisibilityRevision, state.PassVisibilityAt = "", nil, time.Time{}
		if visible {
			revision := *line.VisibilityRevision
			state.PassVisibility, state.PassVisibilityRevision, state.PassVisibilityAt = listenerwire.FanoutProjectVisibility(line.Visibility), &revision, rec.CoveredAt
		}
		p.state.Authority[line.Project] = state
	}
	return nil
}

// decides reports whether rec, a pass record, names notifications and control, the identities of
// ENVOY_NOTIFICATIONS and ENVOY_CONTROL a source was read under: a pass of an earlier identity of
// either store decides nothing.
func decides(rec listenerwire.CatchupPassRecord, notifications, control string) bool {
	return rec.NotificationsStreamID == notifications && rec.ControlStreamID == control
}

// current reports whether pass, the partition's newest deciding pass, names notifications and
// control. A pass recovered from a checkpoint that holds no identity of ENVOY_CONTROL, one written
// before FanoutCheckpoint declared it, names none and is current under no identity.
func current(pass Pass, notifications, control string) bool {
	return pass.Notifications == notifications && pass.Control == control
}

// decidesAt reports whether pass decides src: it names src's ENVOY_NOTIFICATIONS identity and
// control, the ENVOY_CONTROL identity src was read under, and covers a position stored at most the
// freshness window before src, or after it.
func (p *Partition) decidesAt(pass chainPass, src Source, control string) bool {
	return decides(pass.rec, src.StreamID, control) && p.within(pass.rec.CoveredAt, src.StoredAt)
}

// setInForce is the projects whose repositories name r (eventRepo.namedBy), in ascending order: the
// set in force of the repository the event names.
func (p *Partition) setInForce(r eventRepo) []string {
	var set []string
	for project, state := range p.state.Authority {
		if slices.ContainsFunc(state.Keys, r.namedBy) {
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

// VisibilityAt is the project's newest applied pass line's visibility within the freshness
// window before at, or unknown where that line gives no visibility or is stale.
func (p *Partition) VisibilityAt(project string, at time.Time) native.ProjectVisibility {
	return p.visibilityAt(project, Source{StoredAt: at})
}

func (p *Partition) visibilityAt(project string, src Source) native.ProjectVisibility {
	state, ok := p.state.Authority[project]
	if !ok || state.PassVisibilityRevision == nil || !p.within(state.PassVisibilityAt, src.StoredAt) {
		return native.ProjectVisibilityUnknown
	}
	return native.ProjectVisibility(state.PassVisibility)
}

func newestLineVisibility(passes []chainPass) func(project string) native.ProjectVisibility {
	return func(project string) native.ProjectVisibility {
		for _, pass := range slices.Backward(passes) {
			at := slices.IndexFunc(pass.rec.Projects, func(line listenerwire.CatchupPassProject) bool { return line.Project == project })
			switch {
			case at < 0:
				continue
			case pass.rec.Projects[at].VisibilityRevision == nil:
				return native.ProjectVisibilityUnknown
			}
			return pass.rec.Projects[at].Visibility
		}
		return native.ProjectVisibilityUnknown
	}
}

// github decides a GitHub source by the authority rule for each context it would reach: each that
// follows its subject, or for a merge-state copy each registered context of the session it names.
// A source the source check withholds (sourceWithheld) is withheld from all of them at once. The
// rule takes the set in force of the repository its event names (eventRepository): a source that
// names none of its subject's key, or names it under keys its readers disagree on, is withheld from
// every such context at once. Only a pass that names the source's identities decides, and a pass
// counts by its covered time, not its stored time. A project is fresh when a pass naming it read
// covered a position stored within the freshness window before the source; when no deciding pass
// covered one in that window, the source is held until the first pass after it that decides it,
// which decides it with the set in force there, as the index that pass names gives it.
func (p *Partition) github(src Source, cls Classification, result Result) (Result, error) {
	var followers []ContextKey
	switch {
	case cls.Class == ClassMergeState && p.sessionPartition(cls.Session):
		for _, key := range p.sessionContexts(cls.Session) {
			if registered(p.state.Contexts[key], src.Seq) {
				followers = append(followers, key)
			}
		}
	case cls.Class == ClassGitHub:
		for _, key := range p.order {
			if st := p.state.Contexts[key]; registered(st, src.Seq) && follows(st.Topics, src.Subject) {
				followers = append(followers, key)
			}
		}
	}
	if len(followers) == 0 {
		p.state.Applied = src.Position()
		return result, nil
	}
	if reason := p.sourceWithheld(src); reason != "" {
		result.Withheld = append(result.Withheld, sourceWithholding(src, reason))
		p.state.Applied = src.Position()
		return result, nil
	}
	repository, reason := eventRepository(src, cls)
	if reason != "" {
		for _, key := range followers {
			result.Withheld = append(result.Withheld, Withheld{Source: src.Position(), Session: key.Session, Context: key.Context, Reason: reason})
		}
		p.state.Applied = src.Position()
		return result, nil
	}
	if last := p.state.LastPass; last == nil || !current(*last, src.StreamID, src.ControlStreamID) || !p.within(last.At, src.StoredAt) {
		pending := Pending{Kind: PendingPass, Source: src.Position(), After: src.Seq, Keys: []string{repository.key()}}
		p.held = &held{pending: pending, source: src, cls: cls, followers: followers, repository: repository}
		result.Pending = &pending
		return result, nil
	}
	fresh := func(project string) bool {
		state, ok := p.state.Authority[project]
		return ok && state.PassSeq != nil && p.within(state.PassAt, src.StoredAt)
	}
	visibility := func(project string) native.ProjectVisibility { return p.visibilityAt(project, src) }
	if err := p.decideGitHub(src, followers, p.setInForce(repository), fresh, visibility, &result); err != nil {
		return Result{}, err
	}
	p.state.Applied = src.Position()
	return result, nil
}

// resumePass decides the held GitHub source with what was read for it: the first pass record after
// it that decides it (decidesAt) decides it, with the set in force of its event's repository as the
// index that pass names gives it. A key the index does not list has no set; a key it lists at or
// before the source has the set the partition applied there, and one it lists after the source the
// set of the record there, which the read holds. The records are applied to the state only when the
// partition reaches them in order. A read that holds no deciding pass record after the source
// leaves it held, and the next read starts after the newest pass record this one holds.
func (p *Partition) resumePass(read Read) (Result, error) {
	h := p.held
	result := Result{Source: h.source.Position(), Class: h.cls.Class}
	c, err := readChains(read.Sources, read.RaceWrites)
	if err != nil {
		return Result{}, err
	}
	at := slices.IndexFunc(c.passes, func(pass chainPass) bool {
		return pass.src.Seq > h.source.Seq && p.decidesAt(pass, h.source, h.source.ControlStreamID)
	})
	if at < 0 {
		if n := len(c.passes); n > 0 && c.passes[n-1].src.Seq > h.source.Seq {
			h.pending.PassAfter = max(h.pending.PassAfter, c.passes[n-1].src.Seq)
		}
		pending := h.pending
		result.Pending = &pending
		return result, nil
	}
	deciding := c.passes[at]
	index, err := c.indexOf(deciding)
	if err != nil {
		return Result{}, err
	}
	key := h.repository.key()
	set := p.setInForce(h.repository)
	switch seq, listed := index[key]; {
	case !listed:
		set = nil
	case seq > h.source.Seq:
		var whole bool
		if set, whole, err = c.setAt(key, h.repository, seq, seq); err != nil {
			return Result{}, err
		}
		if !whole {
			return Result{}, fmt.Errorf("protocol: the index at %d names %s's record at %d, which the pass read does not hold", deciding.rec.AuthorityIndexSeq, key, seq)
		}
	}
	fresh := func(project string) bool { return deciding.read[project] }
	if err := p.decideGitHub(h.source, h.followers, set, fresh, newestLineVisibility([]chainPass{deciding}), &result); err != nil {
		return Result{}, err
	}
	p.held = nil
	p.state.Applied = h.source.Position()
	return result, nil
}

// chains is a read of authority messages by sequence: each message of a key's authority subject
// or of the pass subject, a record or a validation record, as a link of its subject's chain; each
// pass record, in stored order; and each authority index, the record sequence of each key it
// lists.
type chains struct {
	links   map[uint64]chainLink
	passes  []chainPass
	indexes map[uint64]map[string]uint64
}

// chainPass is a pass record of a read, and each project it read.
type chainPass struct {
	src  Source
	rec  listenerwire.CatchupPassRecord
	read map[string]bool
}

// readChains reads sources, authority messages in stored order, each once: key records, pass
// records, validation records of either subject and authority indexes. A validation record among
// raceWrites (Read.RaceWrites) links to its subject's last real message before it, which its reader
// found, not to the message it expects. Another message, one out of order and one a decoder
// refuses are refused.
func readChains(sources []Source, raceWrites map[uint64]uint64) (chains, error) {
	c := chains{links: map[uint64]chainLink{}, indexes: map[uint64]map[string]uint64{}}
	if err := inStoredOrder(sources); err != nil {
		return chains{}, err
	}
	for _, src := range sources {
		switch cls := Classify(src.Subject); {
		case cls.Class == ClassAuthorityChange:
			link, err := keyLinkOf(src)
			if err != nil {
				return chains{}, fmt.Errorf("protocol: the authority record at %d: %w", src.Seq, err)
			}
			if predecessor, raced := raceWrites[src.Seq]; raced && link.validation {
				link.names = predecessor
			}
			c.links[src.Seq] = link
		case cls.Class == ClassAuthorityPass:
			link, err := listenerwire.DecodeCatchupChained[listenerwire.CatchupPassRecord](src.Seq, src.Header[listenerwire.CatchupAuthorityValidationHeader], src.Data)
			if err != nil {
				return chains{}, fmt.Errorf("protocol: the pass record at %d: %w", src.Seq, err)
			}
			c.links[src.Seq] = chainLink{subject: src.Subject, validation: link.Validation, names: link.Names}
			if predecessor, raced := raceWrites[src.Seq]; raced && link.Validation {
				c.links[src.Seq] = chainLink{subject: src.Subject, validation: true, names: predecessor}
			}
			if !link.Validation {
				c.passes = append(c.passes, chainPass{src: src, rec: link.Record, read: passRead(link.Record)})
			}
		case src.Subject == native.AuthorityIndexSubject:
			index, err := listenerwire.DecodeCatchup[listenerwire.CatchupAuthorityIndex](src.Data)
			if err != nil {
				return chains{}, fmt.Errorf("protocol: the authority index at %d: %w", src.Seq, err)
			}
			keys := make(map[string]uint64, len(index.Keys))
			for _, key := range index.Keys {
				keys[key.Key] = key.Seq
			}
			c.indexes[src.Seq] = keys
		default:
			return chains{}, fmt.Errorf("protocol: an authority read holds %s, which is no authority message", src.Subject)
		}
	}
	return c, nil
}

// indexOf is the authority index pass names, which the read must hold.
func (c chains) indexOf(pass chainPass) (map[string]uint64, error) {
	index, ok := c.indexes[pass.rec.AuthorityIndexSeq]
	if !ok {
		return nil, fmt.Errorf("protocol: the pass record at %d names the authority index at %d, which the read does not hold", pass.src.Seq, pass.rec.AuthorityIndexSeq)
	}
	return index, nil
}

// setAt is the set r has at sequence at (chainLink.setOf), walking key's chain back by the
// sequences its links name from its record at from, which is at or after at, past every validation
// record, to the newest record at or before at; nil where the chain ends first, since the key held
// no record there. whole is false where a message the walk reaches is not in the read: its reader
// proved it aged out of the stream. A link that is no message of key's subject is refused.
func (c chains) setAt(key string, r eventRepo, from, at uint64) (set []string, whole bool, err error) {
	subject := native.AuthorityRecordPrefix + key
	for seq := from; seq != 0; {
		link, ok := c.links[seq]
		switch {
		case !ok:
			return nil, false, nil
		case link.subject != subject:
			return nil, false, fmt.Errorf("protocol: %s's chain reaches the message at %d, which is on %s", key, seq, link.subject)
		case seq <= at && !link.validation:
			return link.setOf(r), true, nil
		}
		seq = link.names
	}
	return nil, true, nil
}

// setOf is the set l's record gives r: the projects of the repository it lists that names r
// (eventRepo.namedBy), nil where it lists none. A record's repositories are GitHub's names, ASCII
// and lower-cased (AuthorityRepository), and no two of those fold to one name, so at most one of
// them names r.
func (l chainLink) setOf(r eventRepo) []string {
	for repository, set := range l.sets {
		if r.namedBy(repository) {
			return set
		}
	}
	return nil
}

// decideGitHub decides src for each following context by authorityFor: a copy, or a withholding
// with its repository_withheld marker where it owes one.
func (p *Partition) decideGitHub(src Source, followers []ContextKey, set []string, fresh func(string) bool, visibility func(string) native.ProjectVisibility, result *Result) error {
	var recipients []recipient
	var markers []Write
	for _, key := range followers {
		admitted, reason, marked := p.authorityFor(p.state.Contexts[key], src, set, fresh, visibility)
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

// authorityFor decides a GitHub source src for a context of state st, under the set in force of the
// repository its event names and the projects fresh for the source: the projects of set that are
// fresh and that the context's scope permits, asked with each one's visibility, which admit a copy;
// else why it is withheld, and whether it owes a repository_withheld marker, which it does when a
// project of the context's scope is stale.
func (p *Partition) authorityFor(st ContextState, src Source, set []string, fresh func(string) bool, visibility func(string) native.ProjectVisibility) (admitted []string, reason WithheldReason, marked bool) {
	for _, project := range set {
		if fresh(project) && p.permitsScope(st.Scope, project, src.Subject, visibility(project)) {
			admitted = append(admitted, project)
		}
	}
	if len(admitted) > 0 {
		return admitted, "", false
	}
	stale := slices.ContainsFunc(st.Scope.Projects, func(project string) bool { return !fresh(project) })
	switch {
	case len(set) == 0:
		return nil, WithheldNotInProject, stale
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
