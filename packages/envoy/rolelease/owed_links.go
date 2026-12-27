package rolelease

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

// LeaseNotes is the read of the owed links that leases note: the whole listing of the leases of
// Generation, the generation that serves. The leases of an earlier generation keep the notes that a move
// carried on, and those say nothing any more.
type LeaseNotes struct {
	Generation uint64
	Listing    Listing
}

// LeaseNotesFilter is the filter of the listing that LeaseNotes needs.
func LeaseNotesFilter(generation uint64) string { return "lease." + generationToken(generation) + ".>" }

func (n LeaseNotes) owed() ([]OwedLink, error) {
	if err := n.Listing.whole(LeaseNotesFilter(n.Generation)); err != nil {
		return nil, err
	}
	var owed []OwedLink
	for _, e := range n.Listing.Entries {
		info, err := ParseKey(e.Key)
		if err != nil {
			return nil, err
		}
		if e.Deleted || info.Kind != KindLease || info.Generation != n.Generation {
			continue
		}
		lease, err := DecodeLease(e.Key, e.Value)
		if err != nil {
			return nil, err
		}
		if lease.Active != nil {
			owed = append(owed, lease.Active.OwedLinks...)
		}
	}
	return owed, nil
}

// OweLink notes in next, the lease that a claim commits, the succession link that the claim owes from its
// holder back to from, the holder that the claim read: the claim's own commit has to name the link, since
// the link is another write, and a service that stops between the two would lose it. Only a take from
// another session owes one. A take on a lease that holds MaxOwedLinks notes is ErrOwedLinksFull with the
// role's name, and nothing of it may be written.
func OweLink(next Lease, from *Holder, claimedAt time.Time) (Lease, error) {
	if from == nil || next.Active == nil || next.Active.Holder == nil || next.Active.Holder.Session == from.Session {
		return next, nil
	}
	if err := next.Active.RoomForOwedLink(); err != nil {
		return Lease{}, fmt.Errorf("role %s: %w", next.Role, err)
	}
	active := *next.Active
	active.OwedLinks = append(slices.Clone(active.OwedLinks), OwedLink{Successor: active.Holder.Session, Predecessor: from.Session, ClaimedAt: RecordTime(claimedAt)})
	next.Active = &active
	return next, nil
}

// OwedLinkStep is what a pass does next with a link that a lease notes as owed.
type OwedLinkStep string

// The steps of an owed link. Wait writes nothing now: an earlier claim's link comes first, or a recovery's
// undecided mark closes the lease to the clear of the note. Extend writes the ends of the links above the
// owed one, Write the link itself, and Clear takes the note off the lease.
const (
	OwedLinkWait   OwedLinkStep = "wait"
	OwedLinkExtend OwedLinkStep = "extend"
	OwedLinkWrite  OwedLinkStep = "write"
	OwedLinkClear  OwedLinkStep = "clear"
)

// OwedLinkDecision is the next step of an owed link: the note that it waits behind, or the writes of the
// step, each a batch of its own on the revision read. A Clear carries the lease that it commits, and the
// link check's refusal where the link permits nothing.
type OwedLinkDecision struct {
	Step    OwedLinkStep
	Behind  *OwedLink
	Writes  []Batch
	Lease   *Lease
	Refused error
}

// DecideOwedLink decides the next step of the owed link note, which the lease of read notes. The claim, each
// start and each minute's pass call it until the note is gone, each time with new reads, and links holds
// the notes of every lease.
//
// The claim counts as a creation of the link at the claim's time, however late the link is written. Before
// the link's end the link then ends no earlier than SessionCopyTTL after the claim. After its end a new link
// takes the ended one's place, and where the ended one's row was still there at the claim it keeps when the
// first of these links was made and the end of the ended one. The creation also extends the links above. A
// record keeps the first and the last creation alone, so the ends above that rest on this one are written
// first, and a claim waits for an earlier one of the same two sessions or of the link right above it.
//
// The note is cleared once the read shows a link that holds the claim, or where the link check refuses the
// link. A principal read that fails is returned as it is and clears nothing.
func DecideOwedLink(read LeaseRead, note OwedLink, links SuccessionRead) (OwedLinkDecision, error) {
	r, err := read.activeRecord()
	if err != nil {
		return OwedLinkDecision{}, err
	}
	at := slices.IndexFunc(r.Lease.Active.OwedLinks, note.is)
	if at < 0 {
		return OwedLinkDecision{}, fmt.Errorf("%w: %s notes no owed link %+v", ErrInvalidRequest, r.Key, note)
	}
	owed, err := links.Leases.owed()
	if err != nil {
		return OwedLinkDecision{}, err
	}
	if n := slices.IndexFunc(owed, note.waitsFor); n >= 0 {
		return OwedLinkDecision{Step: OwedLinkWait, Behind: &owed[n]}, nil
	}
	key, refused := checkSuccessionLink(note.Successor, note.Predecessor, links.Principal)
	switch {
	case refused == nil:
		d, err := decideTake(key, note, links)
		if err != nil || len(d.Writes) > 0 {
			return d, err
		}
	case !errors.Is(refused, ErrLinkRefused):
		return OwedLinkDecision{}, refused
	}
	if r.Lease.Undecided != nil {
		return OwedLinkDecision{Step: OwedLinkWait}, nil
	}
	active := r.Lease.Active.clone()
	active.OwedLinks = slices.Delete(slices.Clone(active.OwedLinks), at, at+1)
	if len(active.OwedLinks) == 0 {
		active.OwedLinks = nil
	}
	lease := r.with(active)
	write, err := r.write(WriteOwedLinkClear, lease)
	if err != nil {
		return OwedLinkDecision{}, err
	}
	return OwedLinkDecision{Step: OwedLinkClear, Writes: []Batch{*write}, Lease: &lease, Refused: refused}, nil
}

func (o OwedLink) is(other OwedLink) bool {
	return o.Successor == other.Successor && o.Predecessor == other.Predecessor && time.Time(o.ClaimedAt).Equal(time.Time(other.ClaimedAt))
}

func (o OwedLink) waitsFor(other OwedLink) bool {
	samePair := other.Successor == o.Successor && other.Predecessor == o.Predecessor
	return time.Time(other.ClaimedAt).Before(time.Time(o.ClaimedAt)) && (samePair || other.Predecessor == o.Successor)
}

func decideTake(key string, note OwedLink, links SuccessionRead) (OwedLinkDecision, error) {
	g, err := newSuccessionGraph(links)
	if err != nil {
		return OwedLinkDecision{}, err
	}
	claimed := time.Time(note.ClaimedAt)
	above := g.above(note.Successor)
	g.events = append(g.events, successionEvent{session: note.Successor, barred: note.Predecessor, at: claimed})
	if err := g.settle(above...); err != nil {
		return OwedLinkDecision{}, err
	}
	extend := OwedLinkDecision{Step: OwedLinkExtend}
	var stands *LinkEnd
	for _, successor := range above {
		for i := range g.links[successor] {
			link := &g.links[successor][i]
			if link.Key == key {
				stands = link
				continue
			}
			if !slices.Contains(above, link.Link.Predecessor) || !link.End.After(link.Link.End) {
				continue
			}
			write, err := link.writeBack(false)
			if err != nil {
				return OwedLinkDecision{}, err
			}
			extend.Writes = append(extend.Writes, *write)
		}
	}
	if len(extend.Writes) > 0 {
		return extend, nil
	}
	taken := SuccessionLink{Successor: note.Successor, Predecessor: note.Predecessor, CreatedAt: claimed, End: claimed.Add(SessionCopyTTL)}
	if stands != nil {
		taken = stands.taken(claimed)
		if taken == stands.Link {
			return OwedLinkDecision{}, nil
		}
	}
	value, err := EncodeSuccessionLink(key, taken)
	if err != nil {
		return OwedLinkDecision{}, err
	}
	op := CreateOp(key, value)
	if stands != nil {
		op = UpdateOp(key, value, stands.Revision)
	}
	return OwedLinkDecision{Step: OwedLinkWrite, Writes: []Batch{NewBatch(SuccessionBucket, []WriteKind{WriteSuccessionLink}, op)}}, nil
}

// above lists session and each session with a way down to it.
func (g *successionGraph) above(session string) []string {
	successors := map[string][]string{}
	for successor, links := range g.links {
		for _, link := range links {
			successors[link.Link.Predecessor] = append(successors[link.Link.Predecessor], successor)
		}
	}
	above, seen := []string{session}, map[string]bool{session: true}
	for n := 0; n < len(above); n++ {
		for _, successor := range successors[above[n]] {
			if !seen[successor] {
				seen[successor] = true
				above = append(above, successor)
			}
		}
	}
	return above
}

// taken is the link after a claim at claimed took a role from its predecessor again. A link that already
// took an ended one's place keeps its creation at a claim before its end: that creation and the prior end
// bound the time in which there was no link.
func (l LinkEnd) taken(claimed time.Time) SuccessionLink {
	next, end := l.Link, claimed.Add(SessionCopyTTL)
	switch {
	case !claimed.Before(l.End):
		next = SuccessionLink{Successor: next.Successor, Predecessor: next.Predecessor, CreatedAt: claimed, End: end}
		if claimed.Before(later(l.RowUntil, l.End.Add(SessionCopyTTL))) {
			next.FirstCreatedAt, next.PriorEnd = l.Link.FirstMade(), l.End
		}
		return next
	case claimed.After(next.CreatedAt):
		next.End = later(next.End, end)
		if next.PriorEnd.IsZero() || next.PriorEnd.Equal(next.CreatedAt) {
			next.FirstCreatedAt, next.CreatedAt, next.PriorEnd = next.FirstMade(), claimed, claimed
		}
	case claimed.Before(next.CreatedAt) && next.PriorEnd.IsZero() && next.CreatedAt.Before(end):
		next.CreatedAt = claimed
	}
	if next != l.Link {
		next.RowUntil, next.Final = time.Time{}, false
	}
	return next
}
