package rolelease

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// PrincipalOf answers a session's current principal, or ErrNotFound when the session has none
// recorded. Any other error makes the decision that asked unavailable.
type PrincipalOf func(session string) (string, error)

// SessionMail answers the leader-stored copies of a session's mailboxes that the stream still
// holds.
type SessionMail func(session string) ([]MailboxCopy, error)

// PresenceStateOf answers a session's state as presence decides it: live, unresponsive or gone,
// or stopped for a session that ended.
type PresenceStateOf func(session string) (HolderState, error)

// ErrLinkRefused is the link check's refusal of a link that permits nothing: a link of a session
// to itself, or between sessions that have no one recorded current principal.
var ErrLinkRefused = errors.New("rolelease: the succession link check refuses the link")

// DecideSuccessionLink checks the link from successor back to predecessor before the role service
// writes it, and describes its write: the create of a link that ends at now plus SessionCopyTTL.
// The create lands only where no link holds the key, so a later registration keeps the link's
// creation baseline and never extends it. A principal read that fails is returned as it is.
func DecideSuccessionLink(successor, predecessor string, principal PrincipalOf, now time.Time) (Batch, error) {
	if successor == predecessor {
		return Batch{}, fmt.Errorf("%w: session %s cannot succeed itself", ErrLinkRefused, successor)
	}
	key, err := FormatKey(KeyInfo{Kind: KindSuccessionLink, Successor: successor, Predecessor: predecessor})
	if err != nil {
		return Batch{}, err
	}
	successorPrincipal, successorKnown, err := recordedPrincipal(principal, successor)
	if err != nil {
		return Batch{}, err
	}
	predecessorPrincipal, predecessorKnown, err := recordedPrincipal(principal, predecessor)
	switch {
	case err != nil:
		return Batch{}, err
	case !successorKnown || !predecessorKnown || successorPrincipal != predecessorPrincipal:
		return Batch{}, fmt.Errorf("%w: sessions %s and %s have no one recorded principal", ErrLinkRefused, successor, predecessor)
	}
	value, err := EncodeSuccessionLink(key, SuccessionLink{Successor: successor, Predecessor: predecessor, CreatedAt: now, End: now.Add(SessionCopyTTL)})
	if err != nil {
		return Batch{}, err
	}
	return NewBatch(SuccessionBucket, []WriteKind{WriteSuccessionLink}, CreateOp(key, value)), nil
}

func recordedPrincipal(principal PrincipalOf, session string) (string, bool, error) {
	recorded, err := principal(session)
	switch {
	case errors.Is(err, ErrNotFound):
		return "", false, nil
	case err != nil:
		return "", false, err
	}
	return recorded, recorded != "", nil
}

// SuccessionCoverage is the succession mode that a read of the checkpoint selects, with the
// checkpoint's coverage, zero when the checkpoint is missing or does not decode.
type SuccessionCoverage struct {
	Mode           SuccessionMode
	CoveredThrough time.Time
}

// ReadSuccessionCoverage reads the checkpoint at now as DecideSuccessionMode does, value with found
// false when it is absent, and keeps its coverage for the recovery data.
func ReadSuccessionCoverage(value []byte, found bool, now time.Time) SuccessionCoverage {
	coverage := SuccessionCoverage{Mode: DecideSuccessionMode(value, found, now)}
	if found {
		if checkpoint, err := DecodeSuccessionCheckpoint(SuccessionCheckpointKey, value); err == nil {
			coverage.CoveredThrough = checkpoint.CoveredThrough
		}
	}
	return coverage
}

// SuccessionRead is one read that the succession decisions take: the listing of the links of
// envoy_role_succession, delete markers included; the coverage that the checkpoint's read selects;
// each session's current principal and retained mail; and the read's instant.
type SuccessionRead struct {
	Links     []Entry
	Coverage  SuccessionCoverage
	Principal PrincipalOf
	Mail      SessionMail
	Now       time.Time
}

// LinkEnd is one link as read, with its key, the revision that a write-back or a delete conditions
// on, and its logical end at the read. The end starts at the recorded end and counts the eligible
// stored times of every same-principal predecessor that a walk from the link's predecessor
// reaches, the link's successor counted as visited. In exact mode a time counts only before the
// end of each link that reaches its mailbox, and the end is the fixed point of extending by each
// time before it to that time plus SessionCopyTTL, whatever the order of the times. In
// retained-only mode the end is the later of the recorded end and the latest time plus
// SessionCopyTTL. A registration, a sighting, a link rewrite and a marker, such as the gap of a
// copy dropped at the project cut, never extend it.
type LinkEnd struct {
	Key      string
	Link     SuccessionLink
	Revision uint64
	End      time.Time
}

// SuccessionRecovery is the evaluation data of one link that a retained-only read evaluated, for
// envoy_role_succession_recoveries_total and the link log: the link, its recorded and its computed
// end, and the unswept interval from the checkpoint's coverage, zero when it has none, to the
// read. It holds no message payload.
type SuccessionRecovery struct {
	Successor      string
	Predecessor    string
	RecordedEnd    time.Time
	End            time.Time
	UnsweptFrom    time.Time
	UnsweptThrough time.Time
}

// SuccessionChain is one complete walk of a successor's same-principal chain: each link in force
// at the read, once, in walk order from the successor backwards, and the evaluation data of a
// retained-only read.
type SuccessionChain struct {
	Successor  string
	Links      []LinkEnd
	Recoveries []SuccessionRecovery
}

// ReadSuccessionChain walks the same-principal chain of successor with a visited set and no length
// cap. It follows each link whose predecessor has the successor's current principal and whose
// logical end is after the read, and stops at a principal change, at a visited session and at an
// ended link. A link that does not decode on the walk makes the read fail, never a shorter chain.
func ReadSuccessionChain(successor string, read SuccessionRead) (SuccessionChain, error) {
	chain := SuccessionChain{Successor: successor}
	g, err := newSuccessionGraph(read)
	if err != nil {
		return chain, err
	}
	principal, ok, err := g.principal(successor)
	if err != nil || !ok {
		return chain, err
	}
	visited := map[string]bool{successor: true}
	for queue := []string{successor}; len(queue) > 0; queue = queue[1:] {
		if err := g.broken[queue[0]]; err != nil {
			return SuccessionChain{Successor: successor}, err
		}
		for _, link := range g.links[queue[0]] {
			predecessor := link.Link.Predecessor
			if visited[predecessor] {
				continue
			}
			same, err := g.hasPrincipal(predecessor, principal)
			if err != nil {
				return SuccessionChain{Successor: successor}, err
			}
			if !same {
				continue
			}
			end, err := g.end(link)
			if err != nil {
				return SuccessionChain{Successor: successor}, err
			}
			chain.Recoveries = g.recovery(chain.Recoveries, link, end)
			if !end.After(read.Now) {
				continue
			}
			visited[predecessor] = true
			link.End = end
			chain.Links = append(chain.Links, link)
			queue = append(queue, predecessor)
		}
	}
	return chain, nil
}

// SuccessionSweep is a sweep pass's decisions on every link: its logical end, the write-back of
// each end above the recorded one and the delete of each ended link, each conditioned on the
// revision read, and the evaluation data of a retained-only pass.
type SuccessionSweep struct {
	Ends       []LinkEnd
	WriteBacks []Batch
	Deletes    []Batch
	Recoveries []SuccessionRecovery
}

// SweepSuccession computes the logical end of every link of the read. It writes back each end that
// passes the recorded one and deletes each link that has ended, at the revision read. Each delete is
// outside the registry of write kinds: a refused one leaves the link to the next pass. It refuses a
// read that holds a link that does not decode.
func SweepSuccession(read SuccessionRead) (SuccessionSweep, error) {
	g, err := newSuccessionGraph(read)
	if err != nil {
		return SuccessionSweep{}, err
	}
	if len(g.broken) > 0 {
		return SuccessionSweep{}, g.broken[slices.Sorted(maps.Keys(g.broken))[0]]
	}
	var sweep SuccessionSweep
	for _, successor := range slices.Sorted(maps.Keys(g.links)) {
		for _, link := range g.links[successor] {
			end, err := g.end(link)
			if err != nil {
				return SuccessionSweep{}, err
			}
			sweep.Recoveries = g.recovery(sweep.Recoveries, link, end)
			switch {
			case !end.After(read.Now):
				sweep.Deletes = append(sweep.Deletes, NewBatch(SuccessionBucket, []WriteKind{WriteSuccessionDelete}, DeleteOp(link.Key, link.Revision)))
			case end.After(link.Link.End):
				extended := link.Link
				extended.End = end
				value, err := EncodeSuccessionLink(link.Key, extended)
				if err != nil {
					return SuccessionSweep{}, err
				}
				sweep.WriteBacks = append(sweep.WriteBacks, NewBatch(SuccessionBucket, []WriteKind{WriteSuccessionEnd}, UpdateOp(link.Key, value, link.Revision)))
			}
			link.End = end
			sweep.Ends = append(sweep.Ends, link)
		}
	}
	return sweep, nil
}

// SuccessionPass is one sweep pass as its driver ran it: when it read each source that it
// certifies, the link listing and each mailbox, when it completed, and whether it read every
// source and every write of it landed.
type SuccessionPass struct {
	SourceReads []time.Time
	CompletedAt time.Time
	Complete    bool
}

// DecideSuccessionCheckpoint decides the checkpoint write that ends a pass, from read, the
// checkpoint as the pass read it before its sources, with found false when it was absent. Only a
// complete pass writes, and only coverage past the checkpoint's: its coverage is its earliest source
// read, kept apart from its completion, and the write lands only at the revision read. The write is
// outside the registry of write kinds: a refused one leaves the earlier checkpoint to the next pass.
func DecideSuccessionCheckpoint(read Entry, found bool, pass SuccessionPass) (Batch, bool, error) {
	if found && read.Key != SuccessionCheckpointKey {
		return Batch{}, false, malformed(KindSuccessionCheckpoint, read.Key, "the checkpoint read names another key")
	}
	if !pass.Complete || len(pass.SourceReads) == 0 {
		return Batch{}, false, nil
	}
	coverage := slices.MinFunc(pass.SourceReads, time.Time.Compare)
	if found && !read.Deleted {
		if prior, err := DecodeSuccessionCheckpoint(SuccessionCheckpointKey, read.Value); err == nil && !coverage.After(prior.CoveredThrough) {
			return Batch{}, false, nil
		}
	}
	value, err := EncodeSuccessionCheckpoint(SuccessionCheckpointKey, SuccessionCheckpoint{CoveredThrough: coverage, CompletedAt: pass.CompletedAt})
	if err != nil {
		return Batch{}, false, err
	}
	op := CreateOp(SuccessionCheckpointKey, value)
	if found {
		op = UpdateOp(SuccessionCheckpointKey, value, read.Revision)
	}
	return NewBatch(SuccessionBucket, []WriteKind{WriteSuccessionCheckpoint}, op), true, nil
}

// ChainDelivery is one link of a chain with its predecessor's state, and whether the successor's
// read waits before it delivers that predecessor's mail.
type ChainDelivery struct {
	LinkEnd
	State HolderState
	Waits bool
}

// DecideSuccessionDelivery decides for each link of chain whether the successor's read delivers its
// predecessor's mail now. It waits while the predecessor is live, or in any state but unresponsive,
// gone or stopped, and while any session between the successor and it waits, since a live session
// still reads the mail that reaches it.
func DecideSuccessionDelivery(chain SuccessionChain, state PresenceStateOf) ([]ChainDelivery, error) {
	waits := map[string]bool{}
	delivery := make([]ChainDelivery, 0, len(chain.Links))
	for _, link := range chain.Links {
		predecessor, err := state(link.Link.Predecessor)
		if err != nil {
			return nil, err
		}
		ended := predecessor == HolderUnresponsive || predecessor == HolderGone || predecessor == HolderStopped
		wait := !ended || waits[link.Link.Successor]
		waits[link.Link.Predecessor] = wait
		delivery = append(delivery, ChainDelivery{LinkEnd: link, State: predecessor, Waits: wait})
	}
	return delivery, nil
}

// PredecessorMail is the mail of one predecessor that a succession read shows, and the copies that
// it withholds from the successor's token.
type PredecessorMail struct {
	Predecessor string
	Copies      []MailboxCopy
	Withheld    []MailboxCopy
}

// ReadSuccessionMail reads the mail that a successor's read delivers: for each predecessor whose
// delivery does not wait, its retained mail filtered by scope, the projects that the successor's
// token currently sees, never the predecessor's. Each copy keeps its original subject, sequence and
// identity, and the read makes no copy.
func ReadSuccessionMail(delivery []ChainDelivery, scope ReadScope, mail SessionMail) ([]PredecessorMail, error) {
	var read []PredecessorMail
	for _, d := range delivery {
		if d.Waits {
			continue
		}
		copies, err := mail(d.Link.Predecessor)
		if err != nil {
			return nil, err
		}
		eligible := slices.DeleteFunc(slices.Clone(copies), func(c MailboxCopy) bool { return !successionMail(d.Link.Predecessor, c) })
		filtered, err := FilterRead(ReadPathSuccession, scope, Read{Copies: eligible})
		if err != nil {
			return nil, err
		}
		read = append(read, PredecessorMail{Predecessor: d.Link.Predecessor, Copies: filtered.Copies, Withheld: filtered.Withheld})
	}
	return read, nil
}

// SessionPositionRetained reports whether a session's position record, last written at
// lastWrite, is retained at now: for SessionCopyTTL after its last write, whatever the session's
// presence.
func SessionPositionRetained(lastWrite, now time.Time) bool {
	return now.Before(lastWrite.Add(SessionCopyTTL))
}

func successionMail(session string, c MailboxCopy) bool {
	contextID, ok := strings.CutPrefix(c.Subject, native.SessionMailboxPrefix+session+".")
	return ok && native.ValidContextID(contextID) &&
		!slices.ContainsFunc(c.Headers, func(h native.HeaderField) bool { return h.Name == native.HeaderMarker })
}

type successionGraph struct {
	read       SuccessionRead
	links      map[string][]LinkEnd
	broken     map[string]error
	principals map[string]string
	times      map[string][]time.Time
}

func newSuccessionGraph(read SuccessionRead) (*successionGraph, error) {
	g := &successionGraph{read: read, links: map[string][]LinkEnd{}, broken: map[string]error{}, principals: map[string]string{}, times: map[string][]time.Time{}}
	for _, e := range read.Links {
		info, err := ParseKey(e.Key)
		if err != nil {
			return nil, err
		}
		if info.Kind != KindSuccessionLink || e.Deleted {
			continue
		}
		link, err := DecodeSuccessionLink(e.Key, e.Value)
		if err != nil {
			if g.broken[info.Successor] == nil {
				g.broken[info.Successor] = err
			}
			continue
		}
		g.links[link.Successor] = append(g.links[link.Successor], LinkEnd{Key: e.Key, Link: link, Revision: e.Revision, End: link.End})
	}
	for _, links := range g.links {
		slices.SortFunc(links, func(x, y LinkEnd) int { return strings.Compare(x.Link.Predecessor, y.Link.Predecessor) })
	}
	return g, nil
}

func (g *successionGraph) principal(session string) (string, bool, error) {
	if principal, ok := g.principals[session]; ok {
		return principal, principal != "", nil
	}
	principal, ok, err := recordedPrincipal(g.read.Principal, session)
	if err != nil {
		return "", false, err
	}
	g.principals[session] = principal
	return principal, ok, nil
}

func (g *successionGraph) hasPrincipal(session, principal string) (bool, error) {
	recorded, ok, err := g.principal(session)
	return ok && recorded == principal, err
}

func (g *successionGraph) eligibleTimes(session string) ([]time.Time, error) {
	if times, ok := g.times[session]; ok {
		return times, nil
	}
	copies, err := g.read.Mail(session)
	if err != nil {
		return nil, err
	}
	times := []time.Time{}
	for _, c := range copies {
		if successionMail(session, c) {
			times = append(times, c.StoredAt)
		}
	}
	slices.SortFunc(times, time.Time.Compare)
	g.times[session] = times
	return times, nil
}

func (g *successionGraph) end(link LinkEnd) (time.Time, error) {
	principal, ok, err := g.principal(link.Link.Successor)
	if err != nil || !ok {
		return link.Link.End, err
	}
	if same, err := g.hasPrincipal(link.Link.Predecessor, principal); err != nil || !same {
		return link.Link.End, err
	}
	type node struct {
		session string
		parent  int
		via     LinkEnd
	}
	nodes := []node{{session: link.Link.Predecessor, parent: -1}}
	visited := map[string]bool{link.Link.Successor: true, link.Link.Predecessor: true}
	for i := 0; i < len(nodes); i++ {
		if err := g.broken[nodes[i].session]; err != nil {
			return time.Time{}, err
		}
		for _, next := range g.links[nodes[i].session] {
			predecessor := next.Link.Predecessor
			if visited[predecessor] {
				continue
			}
			same, err := g.hasPrincipal(predecessor, principal)
			if err != nil {
				return time.Time{}, err
			}
			if same {
				visited[predecessor] = true
				nodes = append(nodes, node{session: predecessor, parent: i, via: next})
			}
		}
	}
	reached := make([][]time.Time, len(nodes))
	for i := len(nodes) - 1; i >= 0; i-- {
		own, err := g.eligibleTimes(nodes[i].session)
		if err != nil {
			return time.Time{}, err
		}
		reached[i] = append(reached[i], own...)
		slices.SortFunc(reached[i], time.Time.Compare)
		if i == 0 {
			break
		}
		times := reached[i]
		if g.read.Coverage.Mode == SuccessionExact {
			cut, _ := slices.BinarySearchFunc(times, g.extend(nodes[i].via.Link.End, times), time.Time.Compare)
			times = times[:cut]
		}
		reached[nodes[i].parent] = append(reached[nodes[i].parent], times...)
	}
	return g.extend(link.Link.End, reached[0]), nil
}

func (g *successionGraph) extend(end time.Time, times []time.Time) time.Time {
	if g.read.Coverage.Mode != SuccessionExact {
		if n := len(times); n > 0 && times[n-1].Add(SessionCopyTTL).After(end) {
			return times[n-1].Add(SessionCopyTTL)
		}
		return end
	}
	for _, t := range times {
		if !t.Before(end) {
			break
		}
		if next := t.Add(SessionCopyTTL); next.After(end) {
			end = next
		}
	}
	return end
}

func (g *successionGraph) recovery(recoveries []SuccessionRecovery, link LinkEnd, end time.Time) []SuccessionRecovery {
	if g.read.Coverage.Mode == SuccessionExact {
		return recoveries
	}
	return append(recoveries, SuccessionRecovery{
		Successor: link.Link.Successor, Predecessor: link.Link.Predecessor, RecordedEnd: link.Link.End, End: end,
		UnsweptFrom: g.read.Coverage.CoveredThrough, UnsweptThrough: g.read.Now,
	})
}
