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

// SessionMail answers one read of a session's mailboxes. Any error makes the decision that asked
// unavailable.
type SessionMail func(session string) (SessionCopies, error)

// SessionCopies is one read of a session's mailboxes: the leader-stored copies that the stream still
// holds, the last stream sequence that the read reached, and Tail, the last position that the stream's
// leader answered after the read was asked for. A copy between the two is missing from Copies, so a
// read that ends before Tail shows no session without later mail.
type SessionCopies struct {
	Copies  []MailboxCopy
	Through uint64
	Tail    StreamPosition
}

func (c SessionCopies) whole(session string) error {
	if !isStreamID(c.Tail.StreamID) || c.Through < c.Tail.Sequence {
		return fmt.Errorf("%w: the mail of session %s was read up to %d, and its stream's tail is %+v", ErrReadBehind, session, c.Through, c.Tail)
	}
	return nil
}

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
	key, err := checkSuccessionLink(successor, predecessor, principal)
	if err != nil {
		return Batch{}, err
	}
	value, err := EncodeSuccessionLink(key, SuccessionLink{Successor: successor, Predecessor: predecessor, CreatedAt: now, End: now.Add(SessionCopyTTL)})
	if err != nil {
		return Batch{}, err
	}
	return NewBatch(SuccessionBucket, []WriteKind{WriteSuccessionLink}, CreateOp(key, value)), nil
}

func checkSuccessionLink(successor, predecessor string, principal PrincipalOf) (string, error) {
	if successor == predecessor {
		return "", fmt.Errorf("%w: session %s cannot succeed itself", ErrLinkRefused, successor)
	}
	key, err := FormatKey(KeyInfo{Kind: KindSuccessionLink, Successor: successor, Predecessor: predecessor})
	if err != nil {
		return "", err
	}
	successorPrincipal, successorKnown, err := recordedPrincipal(principal, successor)
	if err != nil {
		return "", err
	}
	predecessorPrincipal, predecessorKnown, err := recordedPrincipal(principal, predecessor)
	switch {
	case err != nil:
		return "", err
	case !successorKnown || !predecessorKnown || successorPrincipal != predecessorPrincipal:
		return "", fmt.Errorf("%w: sessions %s and %s have no one recorded principal", ErrLinkRefused, successor, predecessor)
	}
	return key, nil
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

// SuccessionRead is one read that the succession decisions take: the whole listing of the links of
// envoy_role_succession; the coverage that the checkpoint's read selects; each session's current
// principal and retained mail; the owed links that the leases note, which a sweep and the decision of an
// owed link need; and the read's instant, no later than the first of its reads, since a message stored
// between the two would be missing from an end that is already past. Every decision refuses a listing
// that is not whole and a session's mail that ends before its stream's tail: a missing link hides a live
// session, and missing mail ends a link early.
type SuccessionRead struct {
	Links     Listing
	Coverage  SuccessionCoverage
	Principal PrincipalOf
	Mail      SessionMail
	Leases    LeaseNotes
	Now       time.Time
}

// FirstMade is when the first of the links was made that this one continues or took the place of while
// the ended one's row was there. No rewrite and no sweep changes it.
func (l SuccessionLink) FirstMade() time.Time {
	if l.FirstCreatedAt.IsZero() {
		return l.CreatedAt
	}
	return l.FirstCreatedAt
}

// LinkEnd is one link as read, with its key, the revision that a write-back or a delete conditions
// on, and its logical end at the read. The end starts at the recorded end. What extends it is a time
// below it, on a walk from the link's predecessor over same-principal links that counts the link's
// successor as visited: a message or a gap marker stored in a mailbox there, since the successor has to be
// told of the gap, and the creation of a link there, since its successor reads the same predecessors. In
// exact mode a time counts only before the end of each link above it, and the ends of all links are one
// fixed point: from the recorded ends, each time before an end extends it to that time plus
// SessionCopyTTL until no end changes, whatever the order of the times or of the walk, and where two
// paths reach one mailbox the path that stays in force longer decides. In retained-only mode each time
// counts, but for a link whose recorded end the checkpoint's coverage reached: that one has ended. A link
// in place of an ended one counts the times before its creation only up to that one's end. A
// registration, a sighting, a link rewrite and the gap of a copy dropped at the project cut never extend
// an end, and nothing moves one that the sweep wrote as final.
//
// Ended says that the end is not after the read. RowUntil is until when the row of an ended link stays in
// a catch-up's chain read, zero for a link in force: for SessionCopyTTL after its end, or for twice that
// after the last gap marker that was stored, while the row stood, in the mailbox of its predecessor or of
// one below it, whichever is later. In retained-only mode it stays for SessionCopyTTL after the read, since
// that read cannot see what has expired, unless the checkpoint's coverage reached the time at which it
// left.
type LinkEnd struct {
	Key      string
	Link     SuccessionLink
	Revision uint64
	End      time.Time
	RowUntil time.Time
	Ended    bool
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
// at the read by which the walk first reached a session, in walk order from the successor backwards;
// in Joins each other link in force, by which the walk reached a session again; in Ended the ended rows,
// in walk order; and the evaluation data of a retained-only read. A session's mail comes once, by its
// link in Links, and Joins shows who else reads it.
//
// Links alone name whom the successor can reply for. Ended is for a catch-up's read: the rows that an
// ended link leads to, itself included, each with the end that the successor's way over it has. The walk
// goes on below an ended row only to a link that was made before that row's end, and through a link that
// took an ended one's place after that end it takes the ended one's end.
type SuccessionChain struct {
	Successor  string
	Links      []LinkEnd
	Joins      []LinkEnd
	Ended      []LinkEnd
	Recoveries []SuccessionRecovery
}

// ReadSuccessionChain walks the same-principal chain of successor with a visited set and no length
// cap. It follows each link whose predecessor has the successor's current principal and whose
// logical end is after the read, and stops at a principal change and at a visited session. Then it
// follows the ended rows that still stand, each way by itself, so an ended way hides no way in force to the
// same mailbox. A link that does not decode on the walk makes the read fail, never a shorter chain.
func ReadSuccessionChain(successor string, read SuccessionRead) (SuccessionChain, error) {
	chain := SuccessionChain{Successor: successor}
	g, err := newSuccessionGraph(read)
	if err != nil {
		return chain, err
	}
	if _, ok, err := g.principal(successor); err != nil || !ok {
		return chain, err
	}
	if err := g.settle(successor); err != nil {
		return chain, err
	}
	via, reached := map[string]string{successor: ""}, []string{successor}
	for n := 0; n < len(reached); n++ {
		for _, link := range g.joined[reached[n]] {
			predecessor := link.Link.Predecessor
			if _, visited := via[predecessor]; visited {
				if !link.Ended {
					chain.Joins = append(chain.Joins, *link)
				}
				continue
			}
			chain.Recoveries = g.recovery(chain.Recoveries, *link)
			if link.Ended {
				continue
			}
			via[predecessor] = reached[n]
			chain.Links = append(chain.Links, *link)
			reached = append(reached, predecessor)
		}
	}
	g.endedRows(&chain, reached, via)
	return chain, nil
}

// SuccessionSweep is a sweep pass's decisions on every link: its logical end, the write-back of
// each end and each row's time that passed the recorded one, and the delete of each ended link whose row
// may leave, each conditioned on the revision read, and the evaluation data of a retained-only pass.
type SuccessionSweep struct {
	Ends       []LinkEnd
	WriteBacks []Batch
	Deletes    []Batch
	Recoveries []SuccessionRecovery
}

// SweepSuccession computes the logical end of every link of the read. It writes back each end that
// passes the recorded one. It writes the end of an ended link as final, so that a lost checkpoint revives
// none, with the time until which its row stays, which has to stand before the gap marker that moved it
// expires; and it deletes the link once its row may leave. While a lease notes a link owed from a claim
// before an end, that link can still move the end: it is not final. A row that an owed link takes the place
// of stays until that link is decided. Each write is at the revision read. Each delete is outside the
// registry of write kinds: a refused one leaves the link to the next pass. It refuses a read that holds a
// link or a lease that does not decode.
func SweepSuccession(read SuccessionRead) (SuccessionSweep, error) {
	g, err := newSuccessionGraph(read)
	if err != nil {
		return SuccessionSweep{}, err
	}
	if len(g.broken) > 0 {
		return SuccessionSweep{}, g.broken[slices.Sorted(maps.Keys(g.broken))[0]]
	}
	successors := slices.Sorted(maps.Keys(g.links))
	if err := g.settle(successors...); err != nil {
		return SuccessionSweep{}, err
	}
	owed, err := read.Leases.owed()
	if err != nil {
		return SuccessionSweep{}, err
	}
	var sweep SuccessionSweep
	for _, successor := range successors {
		for _, link := range g.links[successor] {
			sweep.Recoveries = g.recovery(sweep.Recoveries, link)
			final := link.Ended && !slices.ContainsFunc(owed, func(o OwedLink) bool { return time.Time(o.ClaimedAt).Before(link.End) })
			replaced := slices.ContainsFunc(owed, func(o OwedLink) bool {
				return o.Successor == link.Link.Successor && o.Predecessor == link.Link.Predecessor
			})
			if final && !replaced && !read.Now.Before(link.RowUntil) {
				sweep.Deletes = append(sweep.Deletes, NewBatch(SuccessionBucket, []WriteKind{WriteSuccessionDelete}, DeleteOp(link.Key, link.Revision)))
			} else if write, err := link.writeBack(final); err != nil {
				return SuccessionSweep{}, err
			} else if write != nil {
				sweep.WriteBacks = append(sweep.WriteBacks, *write)
			}
			sweep.Ends = append(sweep.Ends, link)
		}
	}
	return sweep, nil
}

func (l LinkEnd) writeBack(final bool) (*Batch, error) {
	next := l.Link
	next.End, next.RowUntil, next.Final = l.End, l.RowUntil, l.Link.Final || final
	if next == l.Link {
		return nil, nil
	}
	value, err := EncodeSuccessionLink(l.Key, next)
	if err != nil {
		return nil, err
	}
	write := NewBatch(SuccessionBucket, []WriteKind{WriteSuccessionEnd}, UpdateOp(l.Key, value, l.Revision))
	return &write, nil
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

// DecideSuccessionDelivery decides for each link and each ended row of chain whether the successor's
// read delivers its predecessor's mail now. It waits while the predecessor is live, or in any state but
// unresponsive, gone or stopped, and while a session that waits reaches it by any link in force, since a
// live session still reads the mail that reaches it. The waiting of every session is settled before the
// first delivery is listed. An ended row makes no session below it wait.
func DecideSuccessionDelivery(chain SuccessionChain, state PresenceStateOf) ([]ChainDelivery, error) {
	reads := map[string][]string{}
	for _, link := range slices.Concat(chain.Links, chain.Joins) {
		reads[link.Link.Successor] = append(reads[link.Link.Successor], link.Link.Predecessor)
	}
	delivery := make([]ChainDelivery, 0, len(chain.Links))
	waits := map[string]bool{}
	var queue []string
	for _, link := range slices.Concat(chain.Links, chain.Ended) {
		session := link.Link.Predecessor
		predecessor, err := state(session)
		if err != nil {
			return nil, err
		}
		if predecessor != HolderUnresponsive && predecessor != HolderGone && predecessor != HolderStopped {
			waits[session] = true
			queue = append(queue, session)
		}
		delivery = append(delivery, ChainDelivery{LinkEnd: link, State: predecessor})
	}
	for ; len(queue) > 0; queue = queue[1:] {
		for _, session := range reads[queue[0]] {
			if session != chain.Successor && !waits[session] {
				waits[session] = true
				queue = append(queue, session)
			}
		}
	}
	for n := range delivery {
		delivery[n].Waits = waits[delivery[n].Link.Predecessor]
	}
	return delivery, nil
}

// PredecessorMail is the mail of one predecessor that a succession read shows, the copies that
// it withholds from the successor's token, and the gap markers of the predecessor's mailbox, of which the
// successor has to be told.
type PredecessorMail struct {
	Predecessor string
	Copies      []MailboxCopy
	Withheld    []MailboxCopy
	Gaps        []MailboxCopy
}

// ReadSuccessionMail reads the mail that a successor's read delivers: for each predecessor whose
// delivery does not wait, its retained mail filtered by scope, the projects that the successor's
// token currently sees, never the predecessor's. Each copy keeps its original subject, sequence and
// identity, and the read makes no copy. An ended row gives no copy stored at or after its end. A
// predecessor's mail comes once, by the link in force or else by the row that ended last.
func ReadSuccessionMail(delivery []ChainDelivery, scope ReadScope, mail SessionMail) ([]PredecessorMail, error) {
	gives := map[string]int{}
	for n, d := range delivery {
		if best, ok := gives[d.Link.Predecessor]; !ok || delivery[best].Ended && (!d.Ended || d.End.After(delivery[best].End)) {
			gives[d.Link.Predecessor] = n
		}
	}
	var predecessors []PredecessorMail
	for n, d := range delivery {
		session := d.Link.Predecessor
		if d.Waits || gives[session] != n {
			continue
		}
		read, err := mail(session)
		if err != nil {
			return nil, err
		}
		if err := read.whole(session); err != nil {
			return nil, err
		}
		var eligible, gaps []MailboxCopy
		for _, c := range read.Copies {
			switch {
			case successionGap(session, c):
				gaps = append(gaps, c)
			case successionMail(session, c) && (!d.Ended || c.StoredAt.Before(d.End)):
				eligible = append(eligible, c)
			}
		}
		filtered, err := FilterRead(ReadPathSuccession, scope, Read{Copies: eligible})
		if err != nil {
			return nil, err
		}
		predecessors = append(predecessors, PredecessorMail{Predecessor: session, Copies: filtered.Copies, Withheld: filtered.Withheld, Gaps: gaps})
	}
	return predecessors, nil
}

// SessionPositionRetained reports whether a session's position record, last written at
// lastWrite, is retained at now: for SessionCopyTTL after its last write, whatever the session's
// presence.
func SessionPositionRetained(lastWrite, now time.Time) bool {
	return now.Before(lastWrite.Add(SessionCopyTTL))
}

func successionMail(session string, c MailboxCopy) bool {
	return inSessionMailbox(session, c) && len(headerValues(c, native.HeaderMarker)) == 0
}

// successionGap reports whether c is a gap marker that fan-out stores in a session's mailbox, which a
// successor has to be told of. The gap of a copy withheld at the project cut is none.
func successionGap(session string, c MailboxCopy) bool {
	if !inSessionMailbox(session, c) || !slices.Equal(headerValues(c, native.HeaderMarker), []string{native.MarkerGap}) {
		return false
	}
	kinds := headerValues(c, native.HeaderGapKind)
	return len(kinds) == 1 && slices.Contains([]string{native.GapKindRetention, native.GapKindStreamReplaced, native.GapKindRepositoryWithheld, native.GapKindContextUnknown}, kinds[0])
}

func inSessionMailbox(session string, c MailboxCopy) bool {
	contextID, ok := strings.CutPrefix(c.Subject, native.SessionMailboxPrefix+session+".")
	return ok && native.ValidContextID(contextID)
}

func headerValues(c MailboxCopy, name string) []string {
	var values []string
	for _, h := range c.Headers {
		if h.Name == name {
			values = append(values, h.Value)
		}
	}
	return values
}

type successionGraph struct {
	read       SuccessionRead
	links      map[string][]LinkEnd
	joined     map[string][]*LinkEnd
	joining    map[string][]*LinkEnd
	broken     map[string]error
	principals map[string]string
	events     []successionEvent
}

// successionEvent is a time that can extend each link that reaches session: a message or a gap marker
// stored in its mailbox, or the creation of its link to barred. No way of a link from barred itself leads
// over that link, since a walk stops at a session on its way.
type successionEvent struct {
	session string
	barred  string
	at      time.Time
	gap     bool
}

const successionLinks = "link.>"

func newSuccessionGraph(read SuccessionRead) (*successionGraph, error) {
	if err := read.Links.whole(successionLinks); err != nil {
		return nil, err
	}
	g := &successionGraph{read: read, links: map[string][]LinkEnd{}, joined: map[string][]*LinkEnd{}, joining: map[string][]*LinkEnd{}, broken: map[string]error{}, principals: map[string]string{}}
	for _, e := range read.Links.Entries {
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

func (g *successionGraph) readMail(session string) error {
	mail, err := g.read.Mail(session)
	if err != nil {
		return err
	}
	if err := mail.whole(session); err != nil {
		return err
	}
	for _, c := range mail.Copies {
		if gap := successionGap(session, c); gap || successionMail(session, c) {
			g.events = append(g.events, successionEvent{session: session, at: c.StoredAt, gap: gap})
		}
	}
	return nil
}

func (t successionEvent) compare(other successionEvent) int { return t.at.Compare(other.at) }

func (g *successionGraph) settle(roots ...string) error {
	seen := map[string]bool{}
	for queue := slices.Clone(roots); len(queue) > 0; queue = queue[1:] {
		session := queue[0]
		if seen[session] {
			continue
		}
		seen[session] = true
		if err := g.broken[session]; err != nil {
			return err
		}
		principal, ok, err := g.principal(session)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		for i := range g.links[session] {
			link := &g.links[session][i]
			predecessor := link.Link.Predecessor
			recorded, ok, err := g.principal(predecessor)
			if err != nil {
				return err
			}
			if !ok || recorded != principal {
				continue
			}
			if len(g.joining[predecessor]) == 0 {
				if err := g.readMail(predecessor); err != nil {
					return err
				}
			}
			g.events = append(g.events, successionEvent{session: session, barred: predecessor, at: link.Link.CreatedAt})
			if first := link.Link.FirstCreatedAt; !first.IsZero() {
				g.events = append(g.events, successionEvent{session: session, barred: predecessor, at: first})
			}
			g.joined[session] = append(g.joined[session], link)
			g.joining[predecessor] = append(g.joining[predecessor], link)
			queue = append(queue, predecessor)
		}
	}
	slices.SortFunc(g.events, successionEvent.compare)
	for _, t := range g.events {
		g.extend(t)
	}
	g.settleRows()
	return nil
}

func (g *successionGraph) settleRows() {
	now, coverage := g.read.Now, g.read.Coverage
	for _, links := range g.links {
		for i := range links {
			link := &links[i]
			if link.Ended = !link.End.After(now); !link.Ended {
				continue
			}
			recorded := link.Link.RowUntil
			link.RowUntil = later(recorded, link.End.Add(SessionCopyTTL))
			if coverage.Mode != SuccessionExact && (recorded.IsZero() || recorded.After(coverage.CoveredThrough)) {
				link.RowUntil = later(link.RowUntil, now.Add(SessionCopyTTL))
			}
		}
	}
	for _, t := range g.events {
		if t.gap {
			g.keepRows(t)
		}
	}
}

// keepRows keeps each ended row by which a successor hears of the gap marker t: every row on the way stood
// when the marker was stored, and each link below an ended one was first made before that one's end. made
// holds, for each session, the first making of the newest link on its best way down to the marker.
func (g *successionGraph) keepRows(t successionEvent) {
	made := map[string]time.Time{t.session: {}}
	for queue := []string{t.session}; len(queue) > 0; queue = queue[1:] {
		below := made[queue[0]]
		for _, link := range g.joining[queue[0]] {
			successor := link.Link.Successor
			if successor == t.session || link.Ended && !(t.at.Before(link.RowUntil) && below.Before(link.End)) {
				continue
			}
			if link.Ended {
				link.RowUntil = later(link.RowUntil, t.at.Add(2*SessionCopyTTL))
			}
			newest := later(below, link.Link.FirstMade())
			if known, reached := made[successor]; !reached || newest.Before(known) {
				made[successor] = newest
				queue = append(queue, successor)
			}
		}
	}
}

// over is the end that a way over link has, zero while it is in force, where above is the earliest end of
// the rows above link on that way, zero where each of them is in force. It is false where the way does not
// lead over link.
func (g *successionGraph) over(above time.Time, link *LinkEnd) (time.Time, bool) {
	switch {
	case link.Ended && !g.read.Now.Before(link.RowUntil):
		return time.Time{}, false
	case above.IsZero() && !link.Ended:
		return time.Time{}, true
	case above.IsZero():
		return link.End, true
	case !link.Link.FirstMade().Before(above):
		return time.Time{}, false
	}
	end := link.End
	if !link.Link.PriorEnd.IsZero() && !link.Link.CreatedAt.Before(above) {
		end = link.Link.PriorEnd
	}
	if above.Before(end) {
		end = above
	}
	return end, true
}

// endedRows adds the ended rows to chain, whose walk in force reached the sessions of reached in order, each
// by way of via. Of the ways to one session the one that ended last decides, since it gives all that the
// others give.
func (g *successionGraph) endedRows(chain *SuccessionChain, reached []string, via map[string]string) {
	ends := map[string]time.Time{}
	for _, session := range reached {
		ends[session] = time.Time{}
	}
	for queue := slices.Clone(reached); len(queue) > 0; queue = queue[1:] {
		for _, link := range g.joined[queue[0]] {
			predecessor := link.Link.Predecessor
			end, ok := g.over(ends[queue[0]], link)
			known, seen := ends[predecessor]
			if !ok || end.IsZero() || seen && (known.IsZero() || !end.After(known)) {
				continue
			}
			if !seen {
				reached = append(reached, predecessor)
			}
			ends[predecessor], via[predecessor] = end, queue[0]
			queue = append(queue, predecessor)
		}
	}
	onWay := func(session, to string) bool {
		for ; session != "" && session != to; session = via[session] {
		}
		return session == to
	}
	for _, session := range reached {
		for _, link := range g.joined[session] {
			if !ends[session].IsZero() {
				chain.Recoveries = g.recovery(chain.Recoveries, *link)
			}
			if end, ok := g.over(ends[session], link); ok && !end.IsZero() && !onWay(session, link.Link.Predecessor) {
				row := *link
				row.End, row.Ended = end, true
				chain.Ended = append(chain.Ended, row)
			}
		}
	}
}

func later(t, other time.Time) time.Time {
	if other.After(t) {
		return other
	}
	return t
}

func (g *successionGraph) extend(t successionEvent) {
	end := t.at.Add(SessionCopyTTL)
	next := map[string]string{t.session: ""}
	for queue := []string{t.session}; len(queue) > 0; queue = queue[1:] {
		for _, link := range g.joining[queue[0]] {
			successor := link.Link.Successor
			if successor == t.barred || !g.counts(link, t.at) {
				continue
			}
			if _, reached := next[successor]; !reached {
				next[successor] = queue[0]
				queue = append(queue, successor)
			} else if !g.reachesAround(queue[0], successor, t, next) {
				continue
			}
			if !link.Link.Final && end.After(link.End) {
				link.End = end
			}
		}
	}
}

func (g *successionGraph) counts(link *LinkEnd, at time.Time) bool {
	stored, coverage := link.Link, g.read.Coverage
	if !stored.PriorEnd.IsZero() && at.Before(stored.CreatedAt) {
		return at.Before(stored.PriorEnd)
	}
	if coverage.Mode == SuccessionExact || stored.Final || !stored.End.After(coverage.CoveredThrough) {
		return at.Before(link.End)
	}
	return true
}

func (g *successionGraph) reachesAround(from, around string, t successionEvent, next map[string]string) bool {
	for session := from; session != around; session = next[session] {
		if session == t.session {
			return true
		}
	}
	seen := map[string]bool{from: true, around: true, t.barred: true}
	for queue := []string{from}; len(queue) > 0; queue = queue[1:] {
		if queue[0] == t.session {
			return true
		}
		for _, link := range g.joined[queue[0]] {
			if predecessor := link.Link.Predecessor; !seen[predecessor] && g.counts(link, t.at) {
				seen[predecessor] = true
				queue = append(queue, predecessor)
			}
		}
	}
	return false
}

func (g *successionGraph) recovery(recoveries []SuccessionRecovery, link LinkEnd) []SuccessionRecovery {
	if g.read.Coverage.Mode == SuccessionExact {
		return recoveries
	}
	return append(recoveries, SuccessionRecovery{
		Successor: link.Link.Successor, Predecessor: link.Link.Predecessor, RecordedEnd: link.Link.End, End: link.End,
		UnsweptFrom: g.read.Coverage.CoveredThrough, UnsweptThrough: g.read.Now,
	})
}
