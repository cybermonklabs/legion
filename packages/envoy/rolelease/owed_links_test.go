package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

// withOwedRead changes the reads that the decision of an owed link rests on.
func (i succImpl) withOwedRead(change func(note rolelease.OwedLink, read *rolelease.SuccessionRead)) succImpl {
	real := i.owed
	return i.with(func(v *succImpl) {
		v.owed = func(w *succWorld, read rolelease.LeaseRead, note rolelease.OwedLink, links rolelease.SuccessionRead) (rolelease.OwedLinkDecision, error) {
			change(note, &links)
			return real(w, read, note, links)
		}
	})
}

// withWritten changes the link that the decision of an owed link writes.
func (i succImpl) withWritten(change func(w *succWorld, link *rolelease.SuccessionLink)) succImpl {
	real := i.owed
	return i.with(func(v *succImpl) {
		v.owed = func(w *succWorld, read rolelease.LeaseRead, note rolelease.OwedLink, links rolelease.SuccessionRead) (rolelease.OwedLinkDecision, error) {
			d, err := real(w, read, note, links)
			if err != nil || d.Step != rolelease.OwedLinkWrite {
				return d, err
			}
			op := &d.Writes[0].Ops[0]
			link, err := rolelease.DecodeSuccessionLink(op.Key, op.Value)
			if err != nil {
				return d, err
			}
			change(w, &link)
			op.Value, err = rolelease.EncodeSuccessionLink(op.Key, link)
			return d, err
		}
	})
}

func succOnlyPair(note rolelease.OwedLink, read *rolelease.SuccessionRead) {
	read.Links.Entries = slices.DeleteFunc(slices.Clone(read.Links.Entries), func(e rolelease.Entry) bool {
		return e.Key != rolelease.SuccessionLinkKey(note.Successor, note.Predecessor)
	})
}

func succWithoutNotes(read rolelease.SuccessionRead) rolelease.SuccessionRead {
	read.Leases.Listing.Entries = nil
	return read
}

func (w *succWorld) leaseRead(key string) (rolelease.LeaseRead, rolelease.Lease, error) {
	entry, err := w.leases.Get(context.Background(), key)
	if err != nil {
		return rolelease.LeaseRead{}, rolelease.Lease{}, err
	}
	lease, err := rolelease.DecodeLease(key, entry.Value)
	return rolelease.LeaseRead{Key: key, Found: true, Entry: entry}, lease, err
}

// held stores the lease of a new role that session holds, and returns its key.
func (w *succWorld) held(session string, at time.Time) (string, error) {
	role := fmt.Sprintf("taken-%d", len(w.roles))
	key, err := rolelease.LeaseKey(s3Gen, role)
	if err != nil {
		return "", err
	}
	holder := clHolder(session, "proc-1", 1, at)
	value, err := rolelease.EncodeLease(rolelease.Lease{Generation: s3Gen, Role: role, Active: &rolelease.Active{
		Holder: &holder, Pair: leasetest.Pair(s3Gen, 1), Side: rolelease.SideRoleService, Projects: map[string]rolelease.ProjectState{},
	}})
	if err != nil {
		return "", err
	}
	w.roles = append(w.roles, key)
	w.leases.Put(key, value)
	return key, nil
}

// commitTake is the compare-and-set of a claim by which session takes the role from its holder.
func (w *succWorld) commitTake(impl succImpl, key, session string, at time.Time) error {
	read, lease, err := w.leaseRead(key)
	if err != nil {
		return err
	}
	from, next, holder := lease.Active.Holder, *lease.Active, clHolder(session, "proc-1", 1, at)
	next.Holder, next.Pair = &holder, leasetest.Pair(s3Gen, lease.Active.Pair.Count-leasetest.Count(s3Gen, 0)+1)
	lease.Active = &next
	if lease, err = impl.note(lease, from, at); err != nil {
		return err
	}
	value, err := rolelease.EncodeLease(lease)
	if err != nil {
		return err
	}
	_, err = w.leases.Apply(context.Background(), rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteClaim}, rolelease.UpdateOp(key, value, read.Entry.Revision)))
	return err
}

// claim commits a take and writes no link, as a service that stops right after the claim does.
func (w *succWorld) claim(impl succImpl, successor, predecessor string, hour float64) (string, error) {
	key, err := w.held(predecessor, w.at(hour-1))
	if err != nil {
		return "", err
	}
	return key, w.commitTake(impl, key, successor, w.at(hour))
}

// settleOwed is a start's or a minute's pass over the owed links, the newest role first.
func (w *succWorld) settleOwed(impl succImpl, now time.Time) error {
	for range 100 {
		moved := false
		for _, key := range slices.Backward(w.roles) {
			read, lease, err := w.leaseRead(key)
			if err != nil {
				return err
			}
			for _, note := range lease.Active.OwedLinks {
				links, err := w.read(impl, now)
				if err != nil {
					return err
				}
				d, err := impl.owed(w, read, note, links)
				if err != nil {
					return err
				}
				if d.Step == rolelease.OwedLinkWait {
					continue
				}
				for _, batch := range d.Writes {
					bucket := w.links
					if batch.Bucket == rolelease.LeaseBucket {
						bucket = w.leases
					}
					if _, err := bucket.Apply(context.Background(), batch); err != nil {
						return err
					}
				}
				moved = true
				break
			}
		}
		if !moved {
			return nil
		}
	}
	return errors.New("the owed links do not settle in 100 passes")
}

func (w *succWorld) take(impl succImpl, successor, predecessor string, hour float64) error {
	if _, err := w.claim(impl, successor, predecessor, hour); err != nil {
		return err
	}
	return w.settleOwed(impl, w.at(hour))
}

func (w *succWorld) wantNotes(key string, want int) error {
	_, lease, err := w.leaseRead(key)
	if err != nil {
		return err
	}
	return s2Expect(len(lease.Active.OwedLinks) == want, "the lease %s notes %+v, want %d owed links", key, lease.Active.OwedLinks, want)
}

func (w *succWorld) noted(key string) (rolelease.LeaseRead, rolelease.OwedLink, error) {
	read, lease, err := w.leaseRead(key)
	if err == nil && len(lease.Active.OwedLinks) == 0 {
		err = fmt.Errorf("the lease %s notes no owed link", key)
	}
	if err != nil {
		return read, rolelease.OwedLink{}, err
	}
	return read, lease.Active.OwedLinks[0], nil
}

func TestALeaseNotesTheLinkThatATakeOwesUntilItIsDecided(t *testing.T) {
	const b, c, d, x = "ses_b", "ses_c", "ses_d", "ses_x"
	world := func(links ...[2]string) (*succWorld, error) {
		w := newSuccWorld()
		w.principal(succPrincipal, b, c, d, x)
		return w, w.linked(links...)
	}
	rows := []recRow[succImpl]{
		{"a-stop-after-the-claim-loses-no-link", func(impl succImpl) error {
			w, err := world()
			if err != nil {
				return err
			}
			first, err := w.claim(impl, c, b, 5)
			if err != nil {
				return err
			}
			if err := errors.Join(w.covered(impl, w.at(9)), w.settleOwed(impl, w.at(10)), w.wantNotes(first, 0),
				w.wantLink(c, b, rolelease.SuccessionLink{CreatedAt: w.at(5), End: w.at(77)}), w.sweepAt(impl, 76, 99)); err != nil {
				return err
			}
			second, err := w.claim(impl, c, b, 100)
			if err != nil {
				return err
			}
			return errors.Join(w.settleOwed(impl, w.at(110)), w.wantNotes(second, 0),
				w.wantLink(c, b, rolelease.SuccessionLink{CreatedAt: w.at(100), End: w.at(172), FirstCreatedAt: w.at(5), PriorEnd: w.at(77)}))
		}},
		{"only-a-take-from-another-session-owes", func(impl succImpl) error {
			holder, other := clHolder(b, "proc-1", 1, time.Now()), clHolder(b, "proc-2", 1, time.Now())
			full := make([]rolelease.OwedLink, rolelease.MaxOwedLinks)
			for name, lease := range map[string]struct {
				next *rolelease.Holder
				from *rolelease.Holder
			}{
				"a claim of a vacant role": {next: &holder},
				"a release":                {from: &holder},
				"a claim by another process of the session": {next: &other, from: &holder},
			} {
				got, err := impl.note(rolelease.Lease{Role: "role", Active: &rolelease.Active{Holder: lease.next, OwedLinks: full}}, lease.from, time.Now())
				if err != nil {
					return fmt.Errorf("%s on a lease with %d notes answers %w, want no bound", name, len(full), err)
				}
				if len(got.Active.OwedLinks) != len(full) {
					return fmt.Errorf("%s leaves %d notes, want the %d that stood", name, len(got.Active.OwedLinks), len(full))
				}
			}
			return nil
		}},
		{"a-later-write-keeps-the-note", func(impl succImpl) error {
			w, err := world()
			if err != nil {
				return err
			}
			key, err := w.claim(impl, c, b, 5)
			if err != nil {
				return err
			}
			read, lease, err := w.leaseRead(key)
			if err != nil {
				return err
			}
			release, err := impl.later(read, rolelease.ReleaseRequest{Session: c, ClientInstanceID: "proc-1", Pair: &lease.Active.Pair, NamesLaneTopic: true}, w.presence)
			if err != nil || release == nil {
				return fmt.Errorf("the release writes %v, %v", release, err)
			}
			if _, err := w.leases.Apply(context.Background(), *release); err != nil {
				return err
			}
			return errors.Join(w.wantNotes(key, 1), w.settleOwed(impl, w.at(6)), w.wantNotes(key, 0), w.wantLink(c, b, rolelease.SuccessionLink{CreatedAt: w.at(5), End: w.at(77)}))
		}},
		{"an-undecided-role-keeps-its-note", func(impl succImpl) error {
			w, err := world()
			if err != nil {
				return err
			}
			key, err := w.claim(impl, c, b, 5)
			if err != nil {
				return err
			}
			mark := func(undecided *rolelease.Undecided) error {
				_, lease, err := w.leaseRead(key)
				if err != nil {
					return err
				}
				lease.Undecided = undecided
				value, err := rolelease.EncodeLease(lease)
				w.leases.Put(key, value)
				return err
			}
			return errors.Join(
				mark(&rolelease.Undecided{StreamID: succStreamID, Sequence: 7}), w.settleOwed(impl, w.at(6)), w.wantNotes(key, 1),
				w.wantLink(c, b, rolelease.SuccessionLink{CreatedAt: w.at(5), End: w.at(77)}),
				mark(nil), w.settleOwed(impl, w.at(7)), w.wantNotes(key, 0))
		}},
		{"a-refused-link-clears-its-note", func(impl succImpl) error {
			w, err := world()
			if err != nil {
				return err
			}
			w.principal(succOther, b)
			key, err := w.claim(impl, c, b, 5)
			if err != nil {
				return err
			}
			read, note, err := w.noted(key)
			if err != nil {
				return err
			}
			links, err := w.read(impl, w.at(6))
			if err != nil {
				return err
			}
			unread := links
			unanswered := errors.New("the known-session read got no answer")
			unread.Principal = func(string) (string, error) { return "", unanswered }
			if d, err := impl.owed(w, read, note, unread); !errors.Is(err, unanswered) || len(d.Writes) != 0 {
				return fmt.Errorf("with an unanswered principal read the note's decision writes %d batches, %v; want that error and no write", len(d.Writes), err)
			}
			refused, err := impl.owed(w, read, note, links)
			if err != nil {
				return err
			}
			if refused.Step != rolelease.OwedLinkClear || !errors.Is(refused.Refused, rolelease.ErrLinkRefused) {
				return fmt.Errorf("the link between two principals decides %s, refused %v; want its note cleared with ErrLinkRefused", refused.Step, refused.Refused)
			}
			_, stored := w.links.Peek(rolelease.SuccessionLinkKey(c, b))
			return errors.Join(w.settleOwed(impl, w.at(6)), w.wantNotes(key, 0), s2Expect(!stored, "a refused link was stored"))
		}},
		{"no-end-is-final-behind-an-owed-link", func(impl succImpl) error {
			w, err := world([2]string{c, b})
			if err != nil {
				return err
			}
			if err := w.sweepAt(impl, 60); err != nil {
				return err
			}
			if _, err := w.claim(impl, b, d, 71); err != nil {
				return err
			}
			if err := w.sweepAt(impl, 75); err != nil {
				return err
			}
			held, err := w.storedLink(c, b)
			if err != nil {
				return err
			}
			if err := w.settleOwed(impl, w.at(80)); err != nil {
				return err
			}
			chain, err := w.chain(impl, c, w.at(100))
			if err != nil {
				return err
			}
			return errors.Join(w.wantEnd(chain, c, b, w.at(143)), w.wantEnd(chain, b, d, w.at(143)), s2Expect(!held.Final, "the pass at hour 75 marks the end final while B's lease owes a link of hour 71"))
		}},
		{"the-sweep-keeps-a-row-that-an-owed-link-replaces", func(impl succImpl) error {
			w, err := world([2]string{c, b})
			if err != nil {
				return err
			}
			if err := w.sweepAt(impl, 71, 100); err != nil {
				return err
			}
			if _, err := w.claim(impl, c, b, 143); err != nil {
				return err
			}
			return errors.Join(w.sweepAt(impl, 150), w.settleOwed(impl, w.at(151)),
				w.wantLink(c, b, rolelease.SuccessionLink{CreatedAt: w.at(143), End: w.at(215), FirstCreatedAt: w.t0, PriorEnd: w.at(72)}))
		}},
		{"takes-between-two-sweeps-carry-the-links-above", func(impl succImpl) error {
			w, err := world([2]string{x, c})
			if err != nil {
				return err
			}
			if err := errors.Join(w.link(c, b, w.at(30)), w.sweepAt(impl, 75), w.take(impl, c, b, 80), w.take(impl, c, b, 140)); err != nil {
				return err
			}
			chain, err := w.chain(impl, x, w.at(141))
			if err != nil {
				return err
			}
			return errors.Join(w.wantEnd(chain, x, c, w.at(212)), w.wantEnd(chain, c, b, w.at(212)))
		}},
		{"owed-links-are-made-in-the-order-of-their-claims", func(impl succImpl) error {
			w, err := world()
			if err != nil {
				return err
			}
			if err := w.covered(impl, w.at(49)); err != nil {
				return err
			}
			if _, err := w.claim(impl, c, b, 50); err != nil {
				return err
			}
			if _, err := w.claim(impl, c, b, 130); err != nil {
				return err
			}
			return errors.Join(w.covered(impl, w.at(130)), w.settleOwed(impl, w.at(131)),
				w.wantLink(c, b, rolelease.SuccessionLink{CreatedAt: w.at(130), End: w.at(202), FirstCreatedAt: w.at(50), PriorEnd: w.at(122)}))
		}},
		{"a-lease-owes-no-more-than-its-bound", func(impl succImpl) error {
			w, err := world()
			if err != nil {
				return err
			}
			sessions := make([]string, rolelease.MaxOwedLinks+3)
			for n := range sessions {
				sessions[n] = fmt.Sprintf("ses_%02d", n)
			}
			w.principal(succPrincipal, sessions...)
			key, err := w.held(sessions[0], w.t0)
			if err != nil {
				return err
			}
			w.links.SetMaxBytes(1)
			for n := 1; n <= rolelease.MaxOwedLinks; n++ {
				if err := w.commitTake(impl, key, sessions[n], w.at(float64(n))); err != nil {
					return fmt.Errorf("take %d of %d: %w", n, rolelease.MaxOwedLinks, err)
				}
				if err := w.settleOwed(impl, w.at(float64(n))); !errors.Is(err, rolelease.ErrStoreFull) {
					return fmt.Errorf("a link's write at a full store answers %v", err)
				}
			}
			before, _ := w.leases.Peek(key)
			past := rolelease.MaxOwedLinks + 1
			err = w.commitTake(impl, key, sessions[past], w.at(float64(past)))
			after, _ := w.leases.Peek(key)
			var errs []error
			errs = append(errs, s2Expect(errors.Is(err, rolelease.ErrOwedLinksFull) && err.Error() != rolelease.ErrOwedLinksFull.Error() && after.Revision == before.Revision,
				"take %d answers %v and moves the lease from revision %d to %d; want ErrOwedLinksFull with the role, and no write", past, err, before.Revision, after.Revision))
			w.links.SetMaxBytes(0)
			errs = append(errs, w.settleOwed(impl, w.at(20)))
			for n := 1; n <= rolelease.MaxOwedLinks; n++ {
				link, err := w.storedLink(sessions[n], sessions[n-1])
				errs = append(errs, err, s2Expect(err != nil || link.CreatedAt.Equal(w.at(float64(n))), "the link of take %d is made at %s", n, w.hours(link.CreatedAt)))
			}
			return errors.Join(append(errs, w.wantNotes(key, 0), w.commitTake(impl, key, sessions[past], w.at(21)), w.wantNotes(key, 1))...)
		}},
		{"notes-of-an-old-read-decide-nothing", func(impl succImpl) error {
			w, err := world([2]string{c, b})
			if err != nil {
				return err
			}
			key, err := w.claim(impl, b, d, 71)
			if err != nil {
				return err
			}
			read, note, err := w.noted(key)
			if err != nil {
				return err
			}
			var errs []error
			for name, bad := range map[string]struct {
				change func(l *rolelease.Listing)
				want   error
			}{
				"a listing from before the claim": {func(l *rolelease.Listing) { l.Entries, l.LastSequence = nil, l.LastSequence-1 }, rolelease.ErrReadBehind},
				"a listing of another generation": {func(l *rolelease.Listing) {
					l.Entries, l.Filters = nil, []string{rolelease.LeaseNotesFilter(s3Gen + 1)}
				}, rolelease.ErrIncompleteEvidence},
				"a listing that nobody asked a tail of": {func(l *rolelease.Listing) { *l = rolelease.Listing{} }, rolelease.ErrReadBehind},
			} {
				links, err := w.read(impl, w.at(75))
				if err != nil {
					return err
				}
				bad.change(&links.Leases.Listing)
				sweep, err := impl.sweep(w, links)
				errs = append(errs, s2Expect(errors.Is(err, bad.want) && len(sweep.WriteBacks) == 0, "the sweep over %s writes %d links and answers %v, want %v", name, len(sweep.WriteBacks), err, bad.want))
				d, err := impl.owed(w, read, note, links)
				errs = append(errs, s2Expect(errors.Is(err, bad.want) && len(d.Writes) == 0, "the owed link over %s writes %d batches and answers %v, want %v", name, len(d.Writes), err, bad.want))
			}
			return errors.Join(errs...)
		}},
	}
	faults := []recFault[succImpl]{
		{"write-the-link-with-no-note", "a-stop-after-the-claim-loses-no-link", succReal.with(func(i *succImpl) {
			i.note = func(next rolelease.Lease, _ *rolelease.Holder, _ time.Time) (rolelease.Lease, error) {
				return next, nil
			}
		})},
		{"every-claim-owes", "only-a-take-from-another-session-owes", succReal.with(func(i *succImpl) {
			i.note = func(next rolelease.Lease, from *rolelease.Holder, at time.Time) (rolelease.Lease, error) {
				if from != nil && next.Active.Holder != nil && from.Session == next.Active.Holder.Session {
					stranger := *from
					stranger.Session = "ses_stranger"
					from = &stranger
				}
				return rolelease.OweLink(next, from, at)
			}
		})},
		{"a-later-write-drops-the-note", "a-later-write-keeps-the-note", succReal.with(func(i *succImpl) {
			i.later = func(read rolelease.LeaseRead, req rolelease.ReleaseRequest, presence rolelease.Presence) (*rolelease.Batch, error) {
				batch, err := succReal.later(read, req, presence)
				if err != nil || batch == nil {
					return batch, err
				}
				lease, err := rolelease.DecodeLease(read.Key, batch.Ops[0].Value)
				if err != nil {
					return nil, err
				}
				lease.Active.OwedLinks = nil
				batch.Ops[0].Value, err = rolelease.EncodeLease(lease)
				return batch, err
			}
		})},
		{"clear-the-note-past-the-mark", "an-undecided-role-keeps-its-note", succReal.with(func(i *succImpl) {
			i.owed = func(_ *succWorld, read rolelease.LeaseRead, note rolelease.OwedLink, links rolelease.SuccessionRead) (rolelease.OwedLinkDecision, error) {
				lease, err := rolelease.DecodeLease(read.Key, read.Entry.Value)
				if err != nil {
					return rolelease.OwedLinkDecision{}, err
				}
				lease.Undecided = nil
				if read.Entry.Value, err = rolelease.EncodeLease(lease); err != nil {
					return rolelease.OwedLinkDecision{}, err
				}
				return rolelease.DecideOwedLink(read, note, links)
			}
		})},
		{"keep-the-note-of-a-refused-link", "a-refused-link-clears-its-note", succReal.with(func(i *succImpl) {
			i.owed = func(w *succWorld, read rolelease.LeaseRead, note rolelease.OwedLink, links rolelease.SuccessionRead) (rolelease.OwedLinkDecision, error) {
				d, err := rolelease.DecideOwedLink(read, note, links)
				if d.Refused != nil {
					return rolelease.OwedLinkDecision{Step: rolelease.OwedLinkWait}, nil
				}
				return d, err
			}
		})},
		{"mark-the-end-final-past-the-note", "no-end-is-final-behind-an-owed-link", succReal.with(func(i *succImpl) {
			i.sweep = func(_ *succWorld, read rolelease.SuccessionRead) (rolelease.SuccessionSweep, error) {
				return rolelease.SweepSuccession(succWithoutNotes(read))
			}
		})},
		{"delete-the-row-past-the-note", "the-sweep-keeps-a-row-that-an-owed-link-replaces", succReal.with(func(i *succImpl) {
			i.sweep = func(_ *succWorld, read rolelease.SuccessionRead) (rolelease.SuccessionSweep, error) {
				return rolelease.SweepSuccession(succWithoutNotes(read))
			}
		})},
		{"write-only-the-taken-link", "takes-between-two-sweeps-carry-the-links-above", succReal.withOwedRead(succOnlyPair)},
		{"make-the-newest-link-first", "owed-links-are-made-in-the-order-of-their-claims", succReal.withOwedRead(func(_ rolelease.OwedLink, read *rolelease.SuccessionRead) {
			*read = succWithoutNotes(*read)
		})},
		{"drop-the-oldest-note-for-room", "a-lease-owes-no-more-than-its-bound", succReal.with(func(i *succImpl) {
			i.note = func(next rolelease.Lease, from *rolelease.Holder, at time.Time) (rolelease.Lease, error) {
				if a := *next.Active; len(a.OwedLinks) == rolelease.MaxOwedLinks {
					a.OwedLinks = a.OwedLinks[1:]
					next.Active = &a
				}
				return rolelease.OweLink(next, from, at)
			}
		})},
		{"take-an-old-listing-for-whole", "notes-of-an-old-read-decide-nothing", succReal.with(func(i *succImpl) {
			i.sweep = func(_ *succWorld, read rolelease.SuccessionRead) (rolelease.SuccessionSweep, error) {
				read.Leases.Listing.Tail, read.Leases.Listing.Filters = read.Leases.Listing.LastSequence, []string{rolelease.LeaseNotesFilter(s3Gen)}
				return rolelease.SweepSuccession(read)
			}
		})},
	}
	recRunRows(t, succReal, rows, faults)
}
