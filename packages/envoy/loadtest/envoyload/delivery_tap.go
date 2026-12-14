package envoyload

// delivery_tap.go is the delivery tap (COUNTERS.md, "Open receipts" and "Bind records"): each
// pulled delivery with the process generation that pulled it, its consumer and that consumer's
// generation, its stream and consumer sequences and its delivery count. It opens no subscription
// of its own. A delivery is a message the reply tap (reply_tap.go) took whose reply is an
// acknowledgement subject; it comes on its stream subject, not on the inbox it was sent to, so
// the generation that pulled it is the one whose inbox prefix is the reply tap's subscription
// that took it (Via), and a map whose inbox prefixes nest is refused, since such a subscription
// takes the deliveries of two prefixes. The consumer's generation comes from the acknowledgement
// tap's CREATED and DELETED advisories of that consumer (ack_tap.go): generation n begins at its
// n-th CREATED and ends at the next DELETED or CREATED. The delivery is placed by the host clock
// when the reply tap took it (Taken) against the advisories' timestamps, never by its
// acknowledgement subject's time token, which is when the stream stored the message. Where the
// margin of Taken holds the end of one generation and the start of the next, the delivery's
// consumer sequence places it: each generation's sequences run 1, 2, 3 and so on, so a delivery
// that continues the sequences of exactly one of them is that one's. One that continues both or
// neither, one taken when no generation lives within the margin, and one with no time are
// refused, never guessed.

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// ErrDeliveryUnplaced is wrapped by the error of a pulled delivery that cannot be placed in one
// generation of its consumer: it has no time it was taken, or within the margin of that time no
// generation of its consumer lives, or two do and its consumer sequence continues both or neither.
var ErrDeliveryUnplaced = errors.New("a pulled delivery is placed in no one generation of its consumer")

// PulledDelivery is one delivery a consumer sent to a pull: the message as the reply tap took
// it; Listener, the process generation whose inbox prefix's subscription took it, which pulled it
// (a listener's, for a session's consumer); ConsumerGeneration, 1 for the first create of its
// consumer the advisories show; and what its acknowledgement subject says (its stream, consumer,
// delivery count, sequences and the stored message's time).
type PulledDelivery struct {
	Reply              ReplyObservation
	Listener           ProgramLifetime
	ConsumerGeneration int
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
	label   string
}

// consumerOf names a consumer of a stream.
type consumerOf struct{ stream, consumer string }

// ObservePulledDeliveries gives each delivery among replies, the reply tap's record in the order
// taken, its listener, its consumer's generation and its acknowledgement subject's fields, in that
// order, reading the generations' prefixes from lifetimes and each consumer's creates and deletes
// from advisories, the acknowledgement tap's. margin is the clock margin between the host clock
// Taken reads and the servers' clock the advisories carry: a delivery is given the one generation
// that lives within it of Taken, or, where more do, the one whose consumer sequences it continues
// among the deliveries placed before it in the order taken (placeDelivery). One that cannot be
// placed so, or has no Taken, is refused, each wrapping ErrDeliveryUnplaced. A
// delivery whose acknowledgement subject does not read, or that no generation's prefix took, is
// an error too; so are a negative margin and nested inbox prefixes in lifetimes, and a consumer
// generation whose consumer sequences the deliveries do not hold whole, which wraps
// ErrTapIncomplete. Any failure returns no delivery.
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
			actions[key] = append(actions[key], consumerAction{at: a.Timestamp, created: a.Event == AdvisoryCreated, label: a.label()})
		}
	}
	for _, list := range actions {
		slices.SortStableFunc(list, func(x, y consumerAction) int { return x.at.Compare(y.at) })
	}
	var deliveries []PulledDelivery
	highest := map[generationOf]uint64{}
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
		consumer := consumerOf{ack.Stream, ack.Consumer}
		generation, err := placeDelivery(actions[consumer], r.Taken, margin, consumer, ack.ConsumerSeq, highest)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s, a delivery of consumer %s of %s: %w", r.label(), ack.Consumer, ack.Stream, err))
			continue
		}
		key := generationOf{consumer, generation}
		highest[key] = max(highest[key], ack.ConsumerSeq)
		deliveries = append(deliveries, PulledDelivery{Reply: r, Listener: listener, ConsumerGeneration: generation, AckSubject: ack})
	}
	if len(problems) == 0 {
		problems = consumerSequenceGaps(deliveries)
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

// consumerSequenceGaps finds each consumer generation whose deliveries the tap did not take whole
// (COUNTERS.md, "Open receipts"): every placed delivery is of a generation whose create the tap
// saw, so that generation's consumer sequences, a redelivery's included, run 1, 2, 3 and so on,
// and a sequence missing below the highest one taken is a delivery the tap missed. Each gap wraps
// ErrTapIncomplete.
func consumerSequenceGaps(deliveries []PulledDelivery) []error {
	seen := map[generationOf][]uint64{}
	var order []generationOf
	for _, d := range deliveries {
		key := generationOf{consumerOf{d.Stream, d.Consumer}, d.ConsumerGeneration}
		if _, ok := seen[key]; !ok {
			order = append(order, key)
		}
		seen[key] = append(seen[key], d.ConsumerSeq)
	}
	var problems []error
	for _, key := range order {
		seqs := slices.Clone(seen[key])
		slices.Sort(seqs)
		seqs = slices.Compact(seqs)
		if last := seqs[len(seqs)-1]; uint64(len(seqs)) != last {
			problems = append(problems, fmt.Errorf("consumer %s of %s, generation %d: the tap took %d of its consumer sequences 1 to %d: %w", key.consumer, key.stream, key.generation, len(seqs), last, ErrTapIncomplete))
		}
	}
	return problems
}

// placeDelivery is the generation of consumer, whose creates and deletes are actions in time
// order, that took its delivery of consumer sequence seq taken at taken on the host clock, given
// the highest consumer sequence of each generation placed before it. Generation n lives from its
// n-th create to the next action. The delivery happened on the servers' clock within margin of
// taken, so it is given the one generation that lives at some time in that window: a delivery
// within margin of its consumer's first create, or of a delete no create follows, is that
// generation's. Where more live in the window it is the one whose sequences seq continues, one
// above the highest placed of it. It refuses, wrapping ErrDeliveryUnplaced, a zero taken, a window
// none lives in, and a window more live in where seq continues the sequences of none or of several.
func placeDelivery(actions []consumerAction, taken time.Time, margin time.Duration, consumer consumerOf, seq uint64, highest map[generationOf]uint64) (int, error) {
	if taken.IsZero() {
		return 0, fmt.Errorf("it carries no time it was taken: %w", ErrDeliveryUnplaced)
	}
	from, to := taken.Add(-margin), taken.Add(margin)
	generation := 0
	var lives, continued []int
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
			if highest[generationOf{consumer, generation}]+1 == seq {
				continued = append(continued, generation)
			}
		}
	}
	switch {
	case len(lives) == 1:
		return lives[0], nil
	case len(lives) == 0:
		return 0, fmt.Errorf("taken at %s, when no generation of its consumer lives within the margin %s (%d creates in all): %w", taken.Format(time.RFC3339Nano), margin, generation, ErrDeliveryUnplaced)
	case len(continued) == 1:
		return continued[0], nil
	}
	nearest := slices.MinFunc(actions, func(x, y consumerAction) int { return cmp.Compare(taken.Sub(x.at).Abs(), taken.Sub(y.at).Abs()) })
	return 0, fmt.Errorf("taken at %s, %s from %s, within the margin %s, in which %d generations of its consumer live, and its consumer sequence %d continues the sequences of %d of them: %w",
		taken.Format(time.RFC3339Nano), taken.Sub(nearest.at), nearest.label, margin, len(lives), seq, len(continued), ErrDeliveryUnplaced)
}
