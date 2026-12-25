package envoyload

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"
)

// offeredAckDeadline is how long a publish of an offered load waits for its PubAck, the JetStream
// client's default request timeout, made each publish's own deadline: the publish's ack deadline
// an offered load's in-flight bound is sized by (offeredBound).
const offeredAckDeadline = 5 * time.Second

// offeredBound is the in-flight bound of an offered load whose busiest second issues busiest
// publishes: that count times offeredAckDeadline in seconds, so that a cluster that answers each
// publish within its deadline never holds the load at its bound.
func offeredBound(busiest int) int {
	return max(1, int(math.Ceil(float64(busiest)*offeredAckDeadline.Seconds())))
}

// busiestSecond is the most of ats, offsets from a schedule's start, that fall in one second of it.
func busiestSecond(ats []time.Duration) int {
	counts := map[time.Duration]int{}
	most := 0
	for _, at := range ats {
		second := at.Truncate(time.Second)
		counts[second]++
		most = max(most, counts[second])
	}
	return most
}

// offeredLoop issues an offered load's publishes open loop (README "Offered load"): each at its
// instant, without waiting for the answers of those before it, at most bound at once. A publish
// due while bound are still awaited waits for a slot and is issued late; each such wait is a
// moment at the bound, kept with its duration and the publishes holding the slots as it began.
// Each publish runs under its own ack deadline (offeredAckDeadline), past the end of the load's
// context, so that ending the load cuts no publish it issued; the first publish error, named with
// its publish, is kept and refuses every later offer.
type offeredLoop struct {
	bound int
	slots chan struct{}
	wg    sync.WaitGroup

	mu          sync.Mutex
	err         error
	next        uint64
	inFlight    map[uint64]BoundHolder
	inFlightMax int
	atBound     []BoundWait
	issues      []offeredIssue
}

// boundHoldersKept is how many of the publishes holding an offered load's slots a moment at its
// bound names, the oldest by issue, so that a long stall cannot grow the record without limit; the
// moment counts the rest.
const boundHoldersKept = 3

// BoundWait is a moment an offered load was at its bound: when its wait for a slot began, how long
// in seconds it waited, the oldest boundHoldersKept publishes holding the slots as it began, and
// how many more held them.
type BoundWait struct {
	From        time.Time     `json:"from"`
	S           float64       `json:"s"`
	Holders     []BoundHolder `json:"holders"`
	MoreHolders int           `json:"more_holders"`
}

// BoundHolder is a publish holding one of an offered load's slots: its name, its instant, its
// issue, and, in a BoundWait, how long in seconds it had gone unanswered as the moment began.
type BoundHolder struct {
	Name        string    `json:"name"`
	Due         time.Time `json:"due"`
	Issued      time.Time `json:"issued"`
	UnansweredS float64   `json:"unanswered_s"`
}

// offeredIssue is one publish of an offered load: its instant and when it was issued.
type offeredIssue struct {
	due, issued time.Time
}

func newOfferedLoop(bound int) *offeredLoop {
	return &offeredLoop{bound: bound, slots: make(chan struct{}, bound), inFlight: map[uint64]BoundHolder{}}
}

// offer issues publish, named name and due at due: at once where fewer than the bound are awaited,
// else once one of them is answered. It answers a publish error from before it, and ctx's error
// where ctx ends while it waits for a slot.
func (o *offeredLoop) offer(ctx context.Context, due time.Time, name string, publish func(context.Context) error) error {
	if err := o.failed(); err != nil {
		return err
	}
	select {
	case o.slots <- struct{}{}:
	default:
		began := time.Now()
		holders, more := o.holders(began)
		var err error
		select {
		case o.slots <- struct{}{}:
		case <-ctx.Done():
			err = ctx.Err()
		}
		o.mu.Lock()
		o.atBound = append(o.atBound, BoundWait{From: began.UTC(), S: time.Since(began).Seconds(), Holders: holders, MoreHolders: more})
		o.mu.Unlock()
		if err != nil {
			return err
		}
	}
	issued := time.Now()
	o.mu.Lock()
	o.next++
	id := o.next
	o.inFlight[id] = BoundHolder{Name: name, Due: due.UTC(), Issued: issued.UTC()}
	o.inFlightMax = max(o.inFlightMax, len(o.inFlight))
	o.issues = append(o.issues, offeredIssue{due: due, issued: issued})
	o.mu.Unlock()
	o.wg.Go(func() {
		publishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), offeredAckDeadline)
		err := publish(publishCtx)
		cancel()
		o.mu.Lock()
		delete(o.inFlight, id)
		if err != nil && o.err == nil {
			o.err = fmt.Errorf("%s, due %s and issued %s: %w", name, due.UTC().Format(time.RFC3339Nano), issued.UTC().Format(time.RFC3339Nano), err)
		}
		o.mu.Unlock()
		<-o.slots
	})
	return nil
}

// holders is the oldest boundHoldersKept publishes in flight at at, by issue, each with how long
// it had gone unanswered then, and how many more were in flight.
func (o *offeredLoop) holders(at time.Time) ([]BoundHolder, int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	kept := make([]BoundHolder, 0, boundHoldersKept)
	for _, h := range o.inFlight {
		i, _ := slices.BinarySearchFunc(kept, h, func(a, b BoundHolder) int { return a.Issued.Compare(b.Issued) })
		if i == boundHoldersKept {
			continue
		}
		if len(kept) == boundHoldersKept {
			kept = kept[:boundHoldersKept-1]
		}
		kept = slices.Insert(kept, i, h)
	}
	for i := range kept {
		kept[i].UnansweredS = at.Sub(kept[i].Issued).Seconds()
	}
	return kept, len(o.inFlight) - len(kept)
}

func (o *offeredLoop) failed() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.err
}

// wait waits for every publish issued and answers the first error among them.
func (o *offeredLoop) wait() error {
	o.wg.Wait()
	return o.failed()
}

// atBoundIn is how long, in seconds, the load was at its bound from from to to.
func (o *offeredLoop) atBoundIn(from, to time.Time) float64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	total := 0.0
	for _, b := range o.atBound {
		end := b.From.Add(time.Duration(b.S * float64(time.Second)))
		if overlap := minTime(end, to).Sub(maxTime(b.From, from)); overlap > 0 {
			total += overlap.Seconds()
		}
	}
	return total
}

// maxTime is the later of a and b, as minTime is the earlier.
func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// OfferedLoad is an offered load's record (phases[].offered_load, margin.offered_load): every
// offered load is open loop with a bound (README "Offered load"). It holds the bound and its basis,
// the busiest second's publishes times the ack deadline; how many publishes it issued and the most
// in flight at once; each moment it was at its bound, with its duration, and their total; each
// publish's issue delay, from its instant to its issue, in milliseconds, which a publish that
// waited for a slot carries and every later timing of it starts after; and over its measured
// window, from from to to, the publishes due and issued there and whether it was driver-limited
// there: at its bound in the window, and issuing below marginLimitedShare of those due.
type OfferedLoad struct {
	Bound          int            `json:"bound"`
	BusiestPerS    int            `json:"busiest_per_s"`
	AckDeadlineS   float64        `json:"ack_deadline_s"`
	Issued         int            `json:"issued"`
	InFlightMax    int            `json:"in_flight_max"`
	AtBound        []BoundWait    `json:"at_bound"`
	AtBoundS       float64        `json:"at_bound_s"`
	IssueDelay     LatencySummary `json:"issue_delay"`
	From           time.Time      `json:"from"`
	To             time.Time      `json:"to"`
	DueInWindow    int            `json:"due_in_window"`
	IssuedInWindow int            `json:"issued_in_window"`
	DriverLimited  bool           `json:"driver_limited"`
}

// record is the load's record, its bound sized from busiest, measured over from to to.
func (o *offeredLoop) record(busiest int, from, to time.Time) OfferedLoad {
	issued, due := o.issuedIn(from, to)
	atBound := o.atBoundIn(from, to)
	o.mu.Lock()
	defer o.mu.Unlock()
	out := OfferedLoad{Bound: o.bound, BusiestPerS: busiest, AckDeadlineS: offeredAckDeadline.Seconds(), Issued: len(o.issues),
		InFlightMax: o.inFlightMax, AtBound: slices.Clone(o.atBound), From: from, To: to, DueInWindow: due, IssuedInWindow: issued,
		DriverLimited: driverLimited(atBound, float64(issued), float64(due))}
	if out.AtBound == nil {
		out.AtBound = []BoundWait{}
	}
	for _, b := range o.atBound {
		out.AtBoundS += b.S
	}
	delays := make([]float64, 0, len(o.issues))
	for _, issue := range o.issues {
		delays = append(delays, float64(max(issue.issued.Sub(issue.due), 0))/float64(time.Millisecond))
	}
	out.IssueDelay = latencySummary(delays)
	return out
}

// driverLimited is whether an offered load was driver-limited in a window: at its bound for
// atBound seconds of it, and offering offered against intended there. Only the bound limits the
// driver, so a window it never reached is not, whatever its offer.
func driverLimited(atBound, offered, intended float64) bool {
	return atBound > 0 && offered < marginLimitedShare*intended
}

// issuedIn is how many publishes the load issued from from to to, and how many were due then.
func (o *offeredLoop) issuedIn(from, to time.Time) (issued, due int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, issue := range o.issues {
		if !issue.issued.Before(from) && issue.issued.Before(to) {
			issued++
		}
		if !issue.due.Before(from) && issue.due.Before(to) {
			due++
		}
	}
	return issued, due
}

// offerNativeMessage issues a native step's message, due at due, through offered: the source of its
// family's body on its subject, named by its id and subject, published once offered has a slot,
// not awaited by the schedule.
func (w *loadWorkload) offerNativeMessage(ctx context.Context, offered *offeredLoop, due time.Time, message ProfileMessage) error {
	id := fmt.Sprintf("load-%d", w.readID.Add(1))
	source, err := w.native.source(id, message.Subject, nativeLoadSummary)
	if err != nil {
		return err
	}
	return offered.offer(ctx, due, id+" on "+message.Subject, func(ctx context.Context) error { return w.publishOffered(ctx, message.Subject, source) })
}
