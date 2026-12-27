package rolelease_test

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/rolelease"
)

var (
	newMailbox = rolelease.StreamIdentities{Lease: leaseStream, Mailbox: rcNewStream}
	newBucket  = rolelease.StreamIdentities{Lease: rcNewStream, Mailbox: s3MailboxStream}
)

func replicaOver(w startWorld, s moveSteps, streams ...rolelease.StreamIdentities) *replica {
	r := newReplica(w.b, w.obj, s)
	r.streams = streams
	return r
}

func helperOver(w startWorld, s moveSteps, streams rolelease.StreamIdentities) *helper {
	h := newHelper(w.b, w.obj, s)
	h.streams = streams
	return h
}

// streamRaises are the raises for a replaced stream. One for a stamp that differs from the object's is
// lawful after two helpers ended one move, and is not among them.
func (w startWorld) streamRaises() []string {
	return slices.DeleteFunc(w.startRaises(), func(id string) bool { return !strings.HasPrefix(id, "stream-identity:") })
}

func (w startWorld) raisedOnce(streams rolelease.StreamIdentities, token string) error {
	want := "stream-identity:" + streams.Lease + ":" + streams.Mailbox + ":" + token
	if ids := w.streamRaises(); len(ids) != 1 || ids[0] != want {
		return fmt.Errorf("the replaced stream raises with %q, want once with %s", ids, want)
	}
	return nil
}

// moveServes ends the raised move over streams, and checks that a fresh start then serves generation
// and raises for no replaced stream again.
func (w startWorld) moveServes(ctx context.Context, s moveSteps, streams rolelease.StreamIdentities, generation, from uint64) error {
	h := helperOver(w, s, streams)
	if err := h.run(ctx, actID(41)); err != nil {
		return fmt.Errorf("the move over the new stream: %w", err)
	}
	if got := h.copy.Body; got.Generation != generation || got.From == nil || *got.From != from {
		return fmt.Errorf("the move over the new stream serves %+v, want generation %d from %d", got, generation, from)
	}
	raises := len(w.streamRaises())
	if err := replicaOver(w, s, streams).serve(ctx, generation); err != nil {
		return fmt.Errorf("a fresh start after the move: %w", err)
	}
	if ids := w.streamRaises(); len(ids) != raises {
		return fmt.Errorf("a fresh start after the move raises for a replaced stream: %q", ids)
	}
	return nil
}

func replacedWhileServing(streams rolelease.StreamIdentities) func(testing.TB, moveSteps) error {
	return func(t testing.TB, s moveSteps) error {
		ctx := context.Background()
		w := newStartWorld(t, 5)
		token := w.current().Token
		a, b := replicaOver(w, s, streams), replicaOver(w, s, streams)
		a.anchor, b.anchor = token, token
		da, errA := a.attempt(ctx)
		db, errB := b.attempt(ctx)
		if err := errors.Join(expectAnswer(da, errA, rolelease.StartRaise, 0), expectAnswer(db, errB, rolelease.StartRaise, 0)); err != nil {
			return err
		}
		if err := s.raiseStart(ctx, s.object(w.obj), da); err != nil {
			return err
		}
		if err := s.raiseStart(ctx, s.object(w.obj), db); !errors.Is(err, rolelease.ErrObjectConflict) {
			return fmt.Errorf("the second replica's raise answers %v, want its precondition failed", err)
		}
		for _, r := range []*replica{a, b} {
			d, err := r.start(ctx)
			if err := expectAnswer(d, err, rolelease.StartMove, 6); err != nil {
				return err
			}
		}
		return errors.Join(w.raisedOnce(streams, token), w.moveServes(ctx, s, streams, 6, 5))
	}
}

func replacedWhileMoving(completed bool) func(testing.TB, moveSteps) error {
	return func(t testing.TB, s moveSteps) error {
		ctx := context.Background()
		w := newStartWorld(t, 5)
		advanced(w.obj, 6)
		first := helperOver(w, s, testStreams)
		for _, step := range []func(context.Context) error{first.begin, first.markMoving, first.copyNow} {
			if err := step(ctx); err != nil {
				return err
			}
		}
		from := uint64(5)
		if completed {
			from = 6
			if err := first.complete(ctx); err != nil {
				return err
			}
		}
		token := w.current().Token
		if err := helperOver(w, s, newMailbox).begin(ctx); !errors.Is(err, rolelease.ErrStreamReplaced) {
			return fmt.Errorf("a helper over the new mailbox resumes the move with %v, want ErrStreamReplaced", err)
		}
		landed := len(w.journal.Landed())
		d, err := replicaOver(w, s, newMailbox).start(ctx)
		if err := expectAnswer(d, err, rolelease.StartMove, 7); err != nil {
			return err
		}
		if err := errors.Join(w.raisedOnce(newMailbox, token), w.moveServes(ctx, s, newMailbox, 7, from)); err != nil {
			return err
		}
		for _, write := range w.journal.Landed()[landed:] {
			for _, key := range write.Keys {
				if info, err := rolelease.ParseKey(key); err == nil && info.Generation == 6 {
					return fmt.Errorf("after the mailbox was replaced a write lands on %s of the generation that was given up", key)
				}
			}
		}
		return nil
	}
}

func identityReadOnce(once rolelease.StreamIdentities) func(testing.TB, moveSteps) error {
	return func(t testing.TB, s moveSteps) error {
		w := newStartWorld(t, 5)
		r := replicaOver(w, s, once, testStreams)
		r.anchor = w.current().Token
		d, err := r.start(context.Background())
		if err := expectAnswer(d, err, rolelease.StartServe, 5); err != nil {
			return err
		}
		if ids := w.startRaises(); len(ids) != 0 {
			return fmt.Errorf("the start raises with %q", ids)
		}
		if n := len(slices.DeleteFunc(r.trace, func(read string) bool { return read != "streams" })); n < 2 {
			return fmt.Errorf("the start serves after %d readings of the identities, want another one", n)
		}
		return nil
	}
}

// servingOverAnotherToken has the object written again under a helper that is ready to end its move, and
// another helper put the moving stamp of the new copy.
func servingOverAnotherToken(t testing.TB, s moveSteps) error {
	ctx := context.Background()
	w := newStartWorld(t, 5)
	advanced(w.obj, 6)
	late, next := helperOver(w, s, testStreams), helperOver(w, s, testStreams)
	for _, step := range []func(context.Context) error{late.begin, late.markMoving, late.copyNow, late.complete} {
		if err := step(ctx); err != nil {
			return err
		}
	}
	w.obj.Rollback(w.current().Body)
	for _, step := range []func(context.Context) error{next.begin, next.markMoving} {
		if err := step(ctx); err != nil {
			return err
		}
	}
	if _, err := late.servingStamp(ctx, actID(49)); !errors.Is(err, rolelease.ErrStampChanged) {
		return fmt.Errorf("the serving stamp of a copy whose moving stamp was replaced answers %v, want ErrStampChanged", err)
	}
	if held := mustPeek(w.b, rolelease.StampKey); !bytes.Equal(held.Value, next.stampValue()) {
		return fmt.Errorf("the stamp is %s, want the moving stamp of the later copy, %s", held.Value, next.stampValue())
	}
	return next.end(ctx, actID(48))
}

func (h *helper) stampValue() []byte {
	value, err := rolelease.EncodeStamp(rolelease.MovingStamp(h.copy.Body.Generation, h.copy.Token, h.streams))
	if err != nil {
		panic(err)
	}
	return value
}

// heldAttempt has one helper wait after its first put, or after its moving stamp, while another puts the
// stamp again with the same value and stops there. The first one's same attempt must end the move.
func heldAttempt(moving bool) func(testing.TB, moveSteps) error {
	return func(t testing.TB, s moveSteps) error {
		ctx := context.Background()
		w := newStartWorld(t, 5)
		advanced(w.obj, 6)
		held, other := helperOver(w, s, testStreams), helperOver(w, s, testStreams)
		before, after := []func(context.Context) error{held.begin}, []func(context.Context) error{held.markMoving, held.copyNow, held.complete}
		if moving {
			before, after = append(before, held.markMoving), after[1:]
		}
		for _, step := range before {
			if err := step(ctx); err != nil {
				return err
			}
		}
		stood := mustPeek(w.b, rolelease.StampKey)
		if err := other.begin(ctx); err != nil {
			return err
		}
		if again := mustPeek(w.b, rolelease.StampKey); !bytes.Equal(again.Value, stood.Value) || again.Revision == stood.Revision {
			return fmt.Errorf("the other helper leaves the stamp %s at %d, want %s again above %d", again.Value, again.Revision, stood.Value, stood.Revision)
		}
		for _, step := range after {
			if err := step(ctx); err != nil {
				return fmt.Errorf("the held attempt goes on with %w", err)
			}
		}
		stamp, err := held.servingStamp(ctx, actID(47))
		if err != nil {
			return fmt.Errorf("the held attempt goes on with %w", err)
		}
		if err := held.serve(ctx, stamp); err != nil {
			return err
		}
		if got := w.current().Body; got.Generation != 6 || got.Stamp == nil || *got.Stamp != stamp.String() {
			return fmt.Errorf("the object is %+v, want generation 6 under the held attempt's stamp %s", got, stamp)
		}
		if err := other.markMoving(ctx); !errors.Is(err, rolelease.ErrStampChanged) {
			return fmt.Errorf("the other helper goes on after the move with %v, want ErrStampChanged", err)
		}
		return replicaOver(w, s, testStreams).serve(ctx, 6)
	}
}

func replacedStreamRuns(t testing.TB, s moveSteps) error {
	runs := map[string]func(testing.TB, moveSteps) error{
		"mailbox restored while serving":                      replacedWhileServing(newMailbox),
		"lease bucket restored to the serving stamp":          replacedWhileServing(newBucket),
		"mailbox restored while the leases were copied":       replacedWhileMoving(false),
		"mailbox restored between complete and serving stamp": replacedWhileMoving(true),
		"other identity read once":                            identityReadOnce(newMailbox),
		"mailbox identity not read once":                      identityReadOnce(rolelease.StreamIdentities{Lease: leaseStream}),
		"bucket identity not read once":                       identityReadOnce(rolelease.StreamIdentities{Mailbox: s3MailboxStream}),
	}
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(runs)) {
		if err := runs[name](t, s); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

func replacedStreamFaults() []recFault[moveSteps] {
	stamped := func(read rolelease.KeyRead) rolelease.StreamIdentities {
		stamp, err := rolelease.DecodeStamp(rolelease.StampKey, read.Entry.Value)
		if err != nil {
			return rolelease.StreamIdentities{}
		}
		return stamp.Streams
	}
	judged := func(change func(present *rolelease.StreamIdentities, stamp rolelease.StreamIdentities)) moveSteps {
		return realMove.with(func(s *moveSteps) {
			s.start = func(reads rolelease.StartReads, anchor string) (rolelease.StartDecision, error) {
				change(&reads.Streams, stamped(reads.Stamp))
				return rolelease.DecideStart(reads, anchor)
			}
			s.fenced = func(f rolelease.FencedReads) (rolelease.StartDecision, error) {
				change(&f.Streams, stamped(f.Stamp))
				return rolelease.DecideFencedStart(f)
			}
		})
	}
	ownSequences := realMove.with(func(s *moveSteps) { s.ownSequences = true })
	return []recFault[moveSteps]{
		{"look-at-the-mailboxs-identity-alone", "replaced-stream", judged(func(present *rolelease.StreamIdentities, stamp rolelease.StreamIdentities) {
			present.Lease = stamp.Lease
		})},
		{"look-at-the-buckets-identity-alone", "replaced-stream", judged(func(present *rolelease.StreamIdentities, stamp rolelease.StreamIdentities) {
			present.Mailbox = stamp.Mailbox
		})},
		{"take-an-identity-that-was-not-read-for-the-stamps", "replaced-stream", judged(func(present *rolelease.StreamIdentities, stamp rolelease.StreamIdentities) {
			present.Lease, present.Mailbox = cmp.Or(present.Lease, stamp.Lease), cmp.Or(present.Mailbox, stamp.Mailbox)
		})},
		{"condition-steps-2-and-4-on-the-step-before", "attempt-held-after-its-first-put", ownSequences},
		{"condition-steps-2-and-4-on-the-step-before", "attempt-held-after-its-moving-stamp", ownSequences},
		{"raise-on-the-first-reading-of-another-identity", "replaced-stream", realMove.with(func(s *moveSteps) {
			s.start = func(reads rolelease.StartReads, anchor string) (rolelease.StartDecision, error) {
				d, err := rolelease.DecideStart(reads, anchor)
				if err != nil || d.Answer != rolelease.StartFence {
					return d, err
				}
				next := rolelease.GenerationBody{Generation: d.Copy.Body.Generation + 1, RecoveryID: strings.Join([]string{"stream-identity", reads.Streams.Lease, reads.Streams.Mailbox, d.Copy.Token}, ":"), State: rolelease.GenerationMoving}
				return rolelease.StartDecision{Answer: rolelease.StartRaise, Copy: d.Copy, Next: &next}, nil
			}
		})},
		{"raise-for-the-stamp-of-an-earlier-generation", "replaced-stream", realMove.with(func(s *moveSteps) {
			s.start = func(reads rolelease.StartReads, anchor string) (rolelease.StartDecision, error) {
				d, err := rolelease.DecideStart(reads, anchor)
				if err != nil || d.Answer != rolelease.StartMove || stamped(reads.Stamp) == reads.Streams {
					return d, err
				}
				next := rolelease.GenerationBody{Generation: d.Copy.Body.Generation + 1, RecoveryID: strings.Join([]string{"stream-identity", reads.Streams.Lease, reads.Streams.Mailbox, d.Copy.Token}, ":"), State: rolelease.GenerationMoving}
				return rolelease.StartDecision{Answer: rolelease.StartRaise, Copy: d.Copy, Next: &next}, nil
			}
		})},
	}
}
