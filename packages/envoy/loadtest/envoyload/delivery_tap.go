package envoyload

// delivery_tap.go is the delivery tap (COUNTERS.md, "Open receipts" and "Bind records"): each
// pulled delivery with the process generation that pulled it, its consumer and the generations of
// that consumer it can be of, its stream and consumer sequences and its delivery count. It opens
// no subscription of its own. A delivery is a message the reply tap (reply_tap.go) took whose reply
// is an acknowledgement subject; it comes on its stream subject, not on the inbox it was sent to,
// so the generation that pulled it is the one whose inbox prefix is the reply tap's subscription
// that took it (Via), and a map whose inbox prefixes nest is refused, since such a subscription
// takes the deliveries of two prefixes. The consumer's generation comes from the acknowledgement
// tap's CREATED and DELETED advisories of that consumer (ack_tap.go): generation n begins at its
// n-th CREATED and ends at the next DELETED or CREATED. The delivery is placed by the host clock
// when the reply tap took it (Taken) against the advisories' timestamps, never by its
// acknowledgement subject's time token, which is when the stream stored the message. Where the
// margin of Taken holds the end of one generation and the start of the next, a generation that
// already holds the delivery's consumer sequence, or its stored sequence with its delivery count,
// is ruled out, since one consumer delivers neither twice. The consumer sequences themselves place
// nothing: a replicated consumer holds each delivery until its delivered state is replicated,
// keyed by stored sequence, and a redelivery of that message before then takes the held one's
// place and turn (nats-server's addReplicatedQueuedMsg), so a generation's sequences can skip and
// come out of order. A delivery still between generations keeps each, never a guess; one taken
// when no generation lives within the margin, and one with no time, are refused.

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// ErrDeliveryUnplaced is wrapped by the error of a pulled delivery that cannot be placed in a
// generation of its consumer: it has no time it was taken, or within the margin of that time no
// generation of its consumer lives, or each that does already holds a delivery it repeats.
var ErrDeliveryUnplaced = errors.New("a pulled delivery is placed in no generation of its consumer")

// PulledDelivery is one delivery a consumer sent to a pull: the message as the reply tap took
// it; Listener, the process generation whose inbox prefix's subscription took it, which pulled it
// (a listener's, for a session's consumer); Generations, the generations of its consumer it can be
// of, in order, 1 for the first create the advisories show: one where the tap placed it, more where
// it lies between them; and what its acknowledgement subject says (its stream, consumer, delivery
// count, sequences and the stored message's time).
type PulledDelivery struct {
	Reply       ReplyObservation
	Listener    ProgramLifetime
	Generations []int
	AckSubject
}

// generationOf names one generation of a consumer of a stream.
type generationOf struct {
	consumerOf
	generation int
}

// consumerAction is a create or delete of a consumer, at its advisory's timestamp.
type consumerAction struct {
	at      time.Time
	created bool
}

// consumerOf names a consumer of a stream.
type consumerOf struct{ stream, consumer string }

// ObservePulledDeliveries gives each delivery among replies, the reply tap's record in the order
// taken, its listener, the generations of its consumer it can be of and its acknowledgement
// subject's fields, in that order, reading the generations' prefixes from lifetimes and each
// consumer's creates and deletes from advisories, the acknowledgement tap's. margin is the clock
// margin between the host clock Taken reads and the servers' clock the advisories carry: a
// delivery can be of each generation that lives within it of Taken (generationsWithin), less each
// that settleGenerations rules out. One that no generation is left for, or that has no Taken, is
// refused, each wrapping ErrDeliveryUnplaced. A delivery whose acknowledgement subject does not
// read, or that no generation's prefix took, is an error too; so are a negative margin and nested
// inbox prefixes in lifetimes. Any failure returns no delivery.
func ObservePulledDeliveries(lifetimes *ProgramLifetimes, replies []ReplyObservation, advisories []AdvisoryObservation, margin time.Duration) ([]PulledDelivery, error) {
	if margin < 0 {
		return nil, fmt.Errorf("envoyload: the delivery tap: the clock margin %s is negative", margin)
	}
	var problems []error
	prefixes := lifetimes.Prefixes()
	for i, a := range prefixes {
		for _, b := range prefixes[i+1:] {
			if strings.HasPrefix(a, b+".") || strings.HasPrefix(b, a+".") {
				problems = append(problems, fmt.Errorf("the inbox prefixes %q and %q nest, so the deliveries the shorter one's subscription takes could be either's", b, a))
			}
		}
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("envoyload: the delivery tap: %w", firstProblems(problems))
	}
	listeners := map[string]ProgramLifetime{}
	for _, g := range lifetimes.Generations() {
		for _, prefix := range g.InboxPrefixes {
			listeners[prefix] = g
		}
	}
	actions := map[consumerOf][]consumerAction{}
	for _, a := range advisories {
		if a.Event == AdvisoryCreated || a.Event == AdvisoryDeleted {
			key := consumerOf{a.Stream, a.Consumer}
			actions[key] = append(actions[key], consumerAction{at: a.Timestamp, created: a.Event == AdvisoryCreated})
		}
	}
	for _, list := range actions {
		slices.SortStableFunc(list, func(x, y consumerAction) int { return x.at.Compare(y.at) })
	}
	var deliveries []PulledDelivery
	for _, r := range replies {
		if !strings.HasPrefix(r.Reply, ackSubjectPrefix) {
			continue
		}
		ack, err := ParseAckSubject(r.Reply)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %v", r.label(), err))
			continue
		}
		listener, ok := listeners[r.Via]
		if !ok {
			problems = append(problems, fmt.Errorf("%s: it was taken under %q, which is no generation's inbox prefix", r.label(), r.Via))
			continue
		}
		generations, err := generationsWithin(actions[consumerOf{ack.Stream, ack.Consumer}], r.Taken, margin)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s, a delivery of consumer %s of %s: %w", r.label(), ack.Consumer, ack.Stream, err))
			continue
		}
		deliveries = append(deliveries, PulledDelivery{Reply: r, Listener: listener, Generations: generations, AckSubject: ack})
	}
	if len(problems) == 0 {
		problems = settleGenerations(deliveries)
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("envoyload: the delivery tap: %w", firstProblems(problems))
	}
	return deliveries, nil
}

// firstProblems joins the first eight of problems and counts the rest. A tap that misses part of
// a run's thousands of messages fails each the same way, and every record that cites the joined
// error keeps its own copy of it.
func firstProblems(problems []error) error {
	const most = 8
	if len(problems) <= most {
		return errors.Join(problems...)
	}
	return errors.Join(append(slices.Clip(problems[:most]), fmt.Errorf("and %d more", len(problems)-most))...)
}

// settleGenerations rules out, for each delivery that lies between generations of its consumer,
// each of them that already holds a delivery of the same consumer sequence, or of the same stored
// sequence and delivery count, and repeats until it rules out no more: within one generation of a
// consumer neither repeats, in whatever order the server sent them. A delivery placed in one
// generation so is held by it from then on. Each delivery every generation is ruled out for is
// refused, wrapping ErrDeliveryUnplaced.
func settleGenerations(deliveries []PulledDelivery) []error {
	type stored struct{ streamSeq, delivered uint64 }
	type held struct {
		consumerSeqs map[uint64]bool
		stored       map[stored]bool
	}
	holds := map[generationOf]*held{}
	hold := func(d PulledDelivery) {
		key := generationOf{consumerOf{d.Stream, d.Consumer}, d.Generations[0]}
		h := holds[key]
		if h == nil {
			h = &held{consumerSeqs: map[uint64]bool{}, stored: map[stored]bool{}}
			holds[key] = h
		}
		h.consumerSeqs[d.ConsumerSeq], h.stored[stored{d.StreamSeq, d.Delivered}] = true, true
	}
	for _, d := range deliveries {
		if len(d.Generations) == 1 {
			hold(d)
		}
	}
	for ruled := true; ruled; {
		ruled = false
		for i := range deliveries {
			d := &deliveries[i]
			if len(d.Generations) < 2 {
				continue
			}
			left := slices.DeleteFunc(slices.Clone(d.Generations), func(generation int) bool {
				h := holds[generationOf{consumerOf{d.Stream, d.Consumer}, generation}]
				return h != nil && (h.consumerSeqs[d.ConsumerSeq] || h.stored[stored{d.StreamSeq, d.Delivered}])
			})
			if len(left) == len(d.Generations) {
				continue
			}
			ruled, d.Generations = true, left
			if len(left) == 1 {
				hold(*d)
			}
		}
	}
	var problems []error
	for _, d := range deliveries {
		if len(d.Generations) == 0 {
			problems = append(problems, fmt.Errorf("%s, a delivery of consumer %s of %s, repeats a delivery each generation within the margin of its time holds: %w", d.Reply.label(), d.Consumer, d.Stream, ErrDeliveryUnplaced))
		}
	}
	return problems
}

// generationsWithin is each generation of a consumer, whose creates and deletes are actions in
// time order, that lives within margin of taken, the time on the host clock its delivery was taken
// at. Generation n lives from its n-th create to the next action. The delivery happened on the
// servers' clock within margin of taken, so it is of one of them. It refuses, wrapping
// ErrDeliveryUnplaced, a zero taken and a window no generation lives in.
func generationsWithin(actions []consumerAction, taken time.Time, margin time.Duration) ([]int, error) {
	if taken.IsZero() {
		return nil, fmt.Errorf("it carries no time it was taken: %w", ErrDeliveryUnplaced)
	}
	from, to := taken.Add(-margin), taken.Add(margin)
	generation := 0
	var lives []int
	for i, a := range actions {
		if !a.created {
			continue
		}
		generation++
		ends := maxTime
		if i+1 < len(actions) {
			ends = actions[i+1].at
		}
		if !a.at.After(to) && !ends.Before(from) {
			lives = append(lives, generation)
		}
	}
	if len(lives) == 0 {
		return nil, fmt.Errorf("taken at %s, when no generation of its consumer lives within the margin %s (%d creates in all): %w", taken.Format(time.RFC3339Nano), margin, generation, ErrDeliveryUnplaced)
	}
	return lives, nil
}

// DeliveryAfterRelay is comparison.receipts.deliveries_after_relay's row: a delivery the tap took
// on a listener's inbox prefix from a session's consumer while that listener held no pull of the
// session. That is after its relay of the session wrote relay_end and before its next relay_start
// of the session, or after a forget of the relay and before the consumer_recreated the relay wrote
// next, whose restart deleted the consumer before it pulled again (cmd/listener's restart writes
// the record before its pull starts). The reply tap's own subscription to the prefix keeps the old
// pull request at the server after the listener has dropped its subscription, so the server
// delivers to it; in production nothing subscribes and the server drops the request. A forget the
// relay's restart follows by keeping the consumer writes no record before its new pull, so the
// deliveries after such a forget are not counted. Reported, never judged.
type DeliveryAfterRelay struct {
	SessionID   string    `json:"session_id"`
	Listener    string    `json:"listener"`
	RelayID     string    `json:"relay_id"`
	After       string    `json:"after"`
	AfterAt     time.Time `json:"after_at"`
	StreamSeq   uint64    `json:"stream_seq"`
	ConsumerSeq uint64    `json:"consumer_seq"`
	Delivered   uint64    `json:"delivered"`
	Taken       time.Time `json:"taken"`
}

// DeliveriesAfterRelay is each delivery among deliveries taken while its listener held no pull of
// its session, by that listener's relay log records among records (DeliveryAfterRelay).
func DeliveriesAfterRelay(records []RelayRecord, deliveries []PulledDelivery) []DeliveryAfterRelay {
	type pull struct{ listener, consumer string }
	type gap struct {
		sessionID, relayID, after string
		from, to                  time.Time
	}
	byPull := map[pull][]RelayRecord{}
	for _, r := range records {
		if name, ok := bus.SessionConsumerName(r.SessionID); ok && r.Event != relayEventBind {
			byPull[pull{r.Instance, name}] = append(byPull[pull{r.Instance, name}], r)
		}
	}
	gaps := map[pull][]gap{}
	for key, list := range byPull {
		slices.SortStableFunc(list, func(a, b RelayRecord) int { return a.At.Compare(b.At) })
		for i, r := range list {
			later := list[i+1:]
			switch r.Event {
			case relayEventEnd:
				to := maxTime
				if j := slices.IndexFunc(later, func(n RelayRecord) bool { return n.Event == relayEventStart }); j >= 0 {
					to = later[j].At
				}
				gaps[key] = append(gaps[key], gap{r.SessionID, r.RelayID, r.Event, r.At, to})
			case relayEventForget:
				if j := slices.IndexFunc(later, func(n RelayRecord) bool { return n.RelayID == r.RelayID }); j >= 0 && later[j].Event == relayEventConsumerRecreated {
					gaps[key] = append(gaps[key], gap{r.SessionID, r.RelayID, r.Event, r.At, later[j].At})
				}
			}
		}
	}
	out := []DeliveryAfterRelay{}
	for _, d := range deliveries {
		if d.Stream != bus.Stream {
			continue
		}
		for _, g := range gaps[pull{d.Listener.InstanceID, d.Consumer}] {
			if d.Reply.Taken.After(g.from) && d.Reply.Taken.Before(g.to) {
				out = append(out, DeliveryAfterRelay{SessionID: g.sessionID, Listener: d.Listener.InstanceID, RelayID: g.relayID, After: g.after, AfterAt: g.from,
					StreamSeq: d.StreamSeq, ConsumerSeq: d.ConsumerSeq, Delivered: d.Delivered, Taken: d.Reply.Taken})
				break
			}
		}
	}
	return out
}
