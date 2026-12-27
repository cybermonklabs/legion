package rolelease_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

type pairOrderRow struct {
	name      string
	low, high rolelease.Pair
}

var pairOrderRows = []pairOrderRow{
	{"a higher generation orders above a higher count", rolelease.Pair{Generation: 1, Count: rolelease.MinLegacyCount + 9}, leasetest.Pair(2, 0)},
	{"a higher generation orders above the largest count", rolelease.Pair{Generation: 3, Count: rolelease.MaxCounter}, leasetest.Pair(4, 1)},
	{"within one generation the count orders", leasetest.Pair(3, 3), leasetest.Pair(3, 4)},
	{"a legacy epoch orders below generation 1", rolelease.Pair{Generation: 0, Count: rolelease.MaxCounter}, leasetest.Pair(1, 0)},
}

func misorderedPairRows(compare func(a, b rolelease.Pair) int) map[string]bool {
	failed := map[string]bool{}
	for _, row := range pairOrderRows {
		if compare(row.low, row.high) >= 0 || compare(row.high, row.low) <= 0 {
			failed[row.name] = true
		}
	}
	return failed
}

func TestAnEpochPairOrdersByGenerationThenCount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		if failed := misorderedPairRows(rolelease.Pair.Compare); len(failed) > 0 {
			t.Fatalf("Pair.Compare misorders the rows %v", failed)
		}
		for _, row := range pairOrderRows {
			if !row.low.Less(row.high) || row.high.Less(row.low) {
				t.Errorf("%s: Less does not put %+v below %+v", row.name, row.low, row.high)
			}
		}
		for _, pair := range []rolelease.Pair{{}, leasetest.Pair(5, 7), leasetest.Pair(rolelease.MaxGeneration, rolelease.CountsPerGeneration-1)} {
			if c := pair.Compare(pair); c != 0 || pair.Less(pair) {
				t.Errorf("%+v compares %d with itself, or orders below itself", pair, c)
			}
		}

		countFirst := func(a, b rolelease.Pair) int {
			if c := cmp.Compare(a.Count, b.Count); c != 0 {
				return c
			}
			return cmp.Compare(a.Generation, b.Generation)
		}
		if failed := misorderedPairRows(countFirst); !failed["a higher generation orders above a higher count"] {
			t.Errorf("the fault that compares the count before the generation passes the higher-generation row; it fails only %v", failed)
		}
	})
}

func TestTheFirstLeaseEpochIsAboveTodaysClaimEpoch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, g := range []uint64{1, 3, rolelease.MaxGeneration} {
			vacant := rolelease.FirstPair(g, false)
			held := rolelease.FirstPair(g, true)
			if vacant != leasetest.Pair(g, 0) || held != leasetest.Pair(g, 1) {
				t.Fatalf("FirstPair(%d): vacant=%+v held=%+v, want %+v and %+v", g, vacant, held, leasetest.Pair(g, 0), leasetest.Pair(g, 1))
			}
			for _, epoch := range []uint64{rolelease.MinLegacyCount, rolelease.MinLegacyCount + 1, rolelease.MaxCounter} {
				legacy, err := rolelease.LegacyPair(g, epoch)
				if err != nil {
					t.Fatalf("LegacyPair(%d, %d): %v", g, epoch, err)
				}
				if legacy.Generation != g-1 || legacy.Count != epoch {
					t.Fatalf("LegacyPair(%d, %d) = %+v, want (%d, %d)", g, epoch, legacy, g-1, epoch)
				}
				if !legacy.Less(vacant) {
					t.Errorf("old claim %+v in generation %d is not below first lease pair %+v", legacy, g, vacant)
				}
				if g > 1 {
					lastPrev := leasetest.Pair(g-1, rolelease.CountsPerGeneration-1)
					if !lastPrev.Less(legacy) {
						t.Errorf("last lease %+v of generation %d is not below old claim %+v in generation %d", lastPrev, g-1, legacy, g)
					}
				}
			}
			for _, low := range []uint64{0, 1, rolelease.MinLegacyCount - 1} {
				if p, err := rolelease.LegacyPair(g, low); err == nil {
					t.Errorf("LegacyPair(%d, %d) = %+v, want refusal below 2^50", g, low, p)
				}
			}
		}
		if _, err := rolelease.LegacyPair(0, rolelease.MinLegacyCount); err == nil {
			t.Errorf("LegacyPair(0, 2^50) succeeded, want refusal")
		}
		if _, err := rolelease.LegacyPair(rolelease.MaxGeneration+1, rolelease.MinLegacyCount); err == nil {
			t.Errorf("LegacyPair(MaxGeneration+1, 2^50) succeeded, want refusal")
		}
		if _, err := rolelease.LegacyPair(1, rolelease.MaxCounter+1); err == nil {
			t.Errorf("LegacyPair(1, MaxCounter+1) succeeded, want refusal")
		}

		key, value := firstActiveLeaseVector(t)
		lease, err := rolelease.DecodeLease(key, value)
		if err != nil {
			t.Fatalf("the first Active lease does not decode: %v", err)
		}
		if lease.Active.Pair != leasetest.Pair(1, 0) {
			t.Fatalf("the first Active lease pair is %+v, want %+v", lease.Active.Pair, leasetest.Pair(1, 0))
		}
		var refused *rolelease.DecodeError
		_, err = rolelease.DecodeLease(key, setLeaseMember(t, value, "/active/holder_generation", 0))
		if !errors.As(err, &refused) || refused.Kind != rolelease.KindLease {
			t.Fatalf("an Active lease whose pair has generation 0 decodes, or refuses with another kind: %v", err)
		}
		lease.Active.Pair.Generation = 0
		if _, err := rolelease.EncodeLease(lease); !errors.Is(err, rolelease.ErrMalformed) {
			t.Fatalf("an Active lease whose pair has generation 0 encodes: %v", err)
		}
	})
}

type countRangeOps struct {
	moveCopy        func(copy rolelease.GenerationCopy, movingAck uint64, listing rolelease.Listing, basis rolelease.RecoveryBasis) (rolelease.CopyPlan, error)
	decodeLease     func(key string, value []byte) (rolelease.Lease, error)
	decodeAdmission func(key string, value []byte) (rolelease.AdmissionRecord, error)
	decodeWrapper   func(data []byte) ([]byte, rolelease.StoredRoleWrapper, error)
	findDeadLetter  func(in rolelease.DeadLetterInput, start rolelease.NoticeStart, found []rolelease.MailboxCopy) (*rolelease.MailboxCopy, error)
	decideClaim     func(ctx context.Context, read rolelease.LeaseRead, req rolelease.ClaimRequest, presence rolelease.Presence, mark rolelease.MarkEvidence, now time.Time, firstUseMoves bool) (rolelease.ClaimDecision, error)
	decideRelease   func(ctx context.Context, read rolelease.LeaseRead, req rolelease.ReleaseRequest, presence rolelease.Presence) (rolelease.ReleaseDecision, error)
	decideReap      func(ctx context.Context, read rolelease.LeaseRead, presence rolelease.Presence, mark rolelease.MarkEvidence, now time.Time) (rolelease.ReapDecision, error)
	decideCommit    func(r rolelease.CommitRequest) (rolelease.Committed, error)
	fencedStart     func(f rolelease.FencedReads) (rolelease.StartDecision, error)
	moveRaise       func(ctx context.Context, object rolelease.Object, read rolelease.GenerationCopy, putAck uint64, listing rolelease.Listing) (rolelease.GenerationCopy, error)
}

func realCountRangeOps() countRangeOps {
	return countRangeOps{
		moveCopy:        rolelease.MoveCopy,
		decodeLease:     rolelease.DecodeLease,
		decodeAdmission: rolelease.DecodeAdmissionRecord,
		decodeWrapper:   rolelease.DecodeStoredRoleCopy,
		findDeadLetter:  rolelease.FindDeadLetter,
		decideClaim: func(ctx context.Context, read rolelease.LeaseRead, req rolelease.ClaimRequest, presence rolelease.Presence, mark rolelease.MarkEvidence, now time.Time, firstUseMoves bool) (rolelease.ClaimDecision, error) {
			return rolelease.DecideClaim(ctx, read, req, presence, mark, noSuspendRecord(read), rolelease.ProjectUnread, now, firstUseMoves)
		},
		decideRelease: func(ctx context.Context, read rolelease.LeaseRead, req rolelease.ReleaseRequest, presence rolelease.Presence) (rolelease.ReleaseDecision, error) {
			return rolelease.DecideRelease(ctx, read, req, presence, noSuspendRecord(read))
		},
		decideReap: func(ctx context.Context, read rolelease.LeaseRead, presence rolelease.Presence, mark rolelease.MarkEvidence, now time.Time) (rolelease.ReapDecision, error) {
			return rolelease.DecideReap(ctx, read, presence, mark, noSuspendRecord(read), now)
		},
		decideCommit: rolelease.DecideCommit,
		fencedStart:  rolelease.DecideFencedStart,
		moveRaise:    rolelease.MoveRaise,
	}
}

func withCountRangeOps(change func(*countRangeOps)) countRangeOps {
	o := realCountRangeOps()
	change(&o)
	return o
}

func TestCountRangesAndGenerationBounds(t *testing.T) {
	const (
		genFrom uint64 = 3
		genTo   uint64 = 4
	)

	makeMoveSource := func() (rolelease.GenerationCopy, rolelease.Listing, rolelease.RecoveryBasis) {
		b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
		held := fullActive(genFrom)
		held.Pair = leasetest.Pair(genFrom, 41)
		held.Projects[recProject].Owner.Pair = held.Pair
		held.Projects["OTHER"].Pending.Refusal.Pair = leasetest.Pair(genFrom-1, 40)
		putLease(t, b, rolelease.Lease{Generation: genFrom, Role: recRole, Active: held})

		vacant := vacantActive(genFrom)
		vacant.Pair = leasetest.Pair(genFrom, 19)
		putLease(t, b, rolelease.Lease{Generation: genFrom, Role: "INFRA.vacant", Active: vacant})

		listing, err := b.List(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		from := genFrom
		copy := rolelease.GenerationCopy{
			Body:  rolelease.GenerationBody{Generation: genTo, RecoveryID: "advance-4", State: rolelease.GenerationMoving, From: &from},
			Token: "tok-4",
		}
		basis := rolelease.RecoveryBasis{Generation: genTo, RecoveryID: "advance-4", StreamID: leaseStream, Lossy: true, Start: recNow}
		return copy, listing, basis
	}

	makeFullRangeLease := func(held bool) (string, rolelease.Lease, rolelease.LeaseRead) {
		lastPair := leasetest.Pair(genTo, rolelease.CountsPerGeneration-1)
		active := &rolelease.Active{
			Pair:     lastPair,
			Side:     rolelease.SideRoleService,
			Projects: map[string]rolelease.ProjectState{recProject: {StreamID: leaseStream}},
		}
		if held {
			h := clHolder(recSession, "proc-1", 1, recNow)
			active.Holder = &h
		}
		lease := rolelease.Lease{Generation: genTo, Role: recRole, Active: active}
		key, err := lease.Key()
		if err != nil {
			t.Fatal(err)
		}
		raw, err := rolelease.EncodeLease(lease)
		if err != nil {
			t.Fatal(err)
		}
		read := rolelease.LeaseRead{Key: key, Found: true, Entry: rolelease.Entry{Key: key, Value: raw, Revision: 7, UpTo: 7}}
		return key, lease, read
	}

	makeCommitInput := func(holder *rolelease.ClaimHolder) rolelease.CommitRequest {
		w := newActWorld(t, nil, recRole)
		w.gen = genTo
		if err := w.move(realActivation, recActivation, rolelease.MoverFirstUse, drainEvidence()); err != nil {
			t.Fatal(err)
		}
		req := w.commitRequest(realActivation, recActivation, rolelease.MoverFirstUse)
		req.Claim.Holder = holder
		return req
	}

	rows := []recRow[countRangeOps]{
		{"move-rebases-present-pairs-and-keeps-past-pairs", func(ops countRangeOps) error {
			copy, listing, basis := makeMoveSource()
			plan, err := ops.moveCopy(copy, listing.LastSequence, listing, basis)
			if err != nil {
				return err
			}
			b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
			for _, batch := range plan.Batches {
				if _, err := b.Apply(context.Background(), batch); err != nil {
					return err
				}
			}
			heldKey, _ := rolelease.LeaseKey(genTo, recRole)
			heldEntry, ok := b.Peek(heldKey)
			if !ok {
				return fmt.Errorf("missing copied held lease %s", heldKey)
			}
			heldLease, err := rolelease.DecodeLease(heldKey, heldEntry.Value)
			if err != nil {
				return fmt.Errorf("copied held lease fails decode: %w", err)
			}
			if heldLease.Active.Pair != leasetest.Pair(genTo, 1) {
				return fmt.Errorf("held lease rebased to %+v, want %+v", heldLease.Active.Pair, leasetest.Pair(genTo, 1))
			}
			if owner := heldLease.Active.Projects[recProject].Owner; owner == nil || owner.Pair != leasetest.Pair(genTo, 1) {
				return fmt.Errorf("held lease input owner pair is %+v, want %+v", owner, leasetest.Pair(genTo, 1))
			}
			wantPast := leasetest.Pair(genFrom-1, 40)
			if refusal := heldLease.Active.Projects["OTHER"].Pending.Refusal; refusal == nil || refusal.Pair != wantPast {
				return fmt.Errorf("past pending refusal pair changed to %+v, want %+v", refusal, wantPast)
			}
			vacantKey, _ := rolelease.LeaseKey(genTo, "INFRA.vacant")
			vacantEntry, ok := b.Peek(vacantKey)
			if !ok {
				return fmt.Errorf("missing copied vacant lease %s", vacantKey)
			}
			vacantLease, err := rolelease.DecodeLease(vacantKey, vacantEntry.Value)
			if err != nil {
				return fmt.Errorf("copied vacant lease fails decode: %w", err)
			}
			if vacantLease.Active.Pair != leasetest.Pair(genTo, 0) {
				return fmt.Errorf("vacant lease rebased to %+v, want %+v", vacantLease.Active.Pair, leasetest.Pair(genTo, 0))
			}
			return nil
		}},
		{"past-pairs-checked-against-own-generation", func(ops countRangeOps) error {
			// 1. Lease PendingRefusal: valid in gen 2 carried by gen 4 lease; refused if count is in gen 4's range or gen 3's range.
			lease := fullActive(genTo)
			lease.Pair = leasetest.Pair(genTo, 5)
			lease.Projects[recProject].Owner.Pair = lease.Pair
			lease.Projects["OTHER"].Pending.Refusal.Pair = leasetest.Pair(2, 9)
			key, _ := rolelease.LeaseKey(genTo, recRole)
			rawLease, err := rolelease.EncodeLease(rolelease.Lease{Generation: genTo, Role: recRole, Active: lease})
			if err != nil {
				return fmt.Errorf("valid lease with gen-2 refusal does not encode: %w", err)
			}
			if _, err := ops.decodeLease(key, rawLease); err != nil {
				return fmt.Errorf("valid lease with gen-2 refusal refused: %w", err)
			}
			wrongRefusal := setLeaseMember(t, rawLease, "/active/projects/OTHER/pending/refusal/holder_epoch", leasetest.Count(genTo, 1))
			if _, err := ops.decodeLease(key, wrongRefusal); !errors.Is(err, rolelease.ErrMalformed) {
				return fmt.Errorf("gen-2 refusal with gen-4 count decoded, want ErrMalformed: %v", err)
			}

			// 2. SendRecord.Answer.Holder.Pair (gen 2 carried in adm.4.*) and SendDecision.Refusal.Pair (gen 2 carried in adm.4.*).
			send := rolelease.SendRecord{
				State: rolelease.SendSettled, PublicationID: "pub-past", OriginSubject: "notifications.role.INFRA.reviewer",
				StatedSender: recSender, SenderKind: rolelease.CallerSession, Route: rolelease.RouteListener,
				Caller: &rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: "agent-1", Session: recSender},
				Role:   recRole, Project: recProject, Path: rolelease.PathCanonical, CreatedAt: recNow,
				Copy:   &rolelease.StoredCopy{StreamID: leaseStream, Sequence: 12, StoredAt: recNow},
				Answer: &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeDelivered, Holder: &rolelease.HolderSnapshot{Session: recSession, Process: "proc-1", State: rolelease.HolderLive, Pair: leasetest.Pair(2, 7)}},
				Source: &rolelease.NoticeSource{EventID: "e-1", Source: "agent", SourceSession: recSender, Naming: contracts.NoticeNaming{Form: contracts.NoticeNamingSummary, Summary: "hi"}},
				Decision: &rolelease.SendDecision{
					Reason: rolelease.NoticeRefused, Nonce: leaseNonce,
					Refusal: &rolelease.RefusalFacts{Reason: "not_mine", Holder: recSession, Pair: leasetest.Pair(2, 8)},
				},
			}
			admKey := recKey(genTo, send)
			rawAdm, err := rolelease.EncodeAdmissionRecord(admKey, rolelease.AdmissionRecord{Send: &send})
			if err != nil {
				return fmt.Errorf("valid adm.4 with gen-2 pairs does not encode: %w", err)
			}
			if _, err := ops.decodeAdmission(admKey, rawAdm); err != nil {
				return fmt.Errorf("valid adm.4 with gen-2 pairs refused: %w", err)
			}
			badAnswer := recSet(t, rawAdm, "send.answer.holder.holder_epoch", leasetest.Count(genTo, 1))
			if _, err := ops.decodeAdmission(admKey, badAnswer); !errors.Is(err, rolelease.ErrMalformed) {
				return fmt.Errorf("adm.4 answer holder gen-2 with gen-4 count decoded, want ErrMalformed: %v", err)
			}
			badDecision := recSet(t, rawAdm, "send.decision.refusal.holder_epoch", leasetest.Count(genTo, 1))
			if _, err := ops.decodeAdmission(admKey, badDecision); !errors.Is(err, rolelease.ErrMalformed) {
				return fmt.Errorf("adm.4 decision refusal gen-2 with gen-4 count decoded, want ErrMalformed: %v", err)
			}

			// 3. StoredRoleWrapper.Answer.Holder.Pair: valid in gen 2, refused when count is in gen 4.
			w := sessionWrapper()
			w.Answer.Holder.Pair = leasetest.Pair(2, 7)
			rawWrap, err := rolelease.EncodeStoredRoleCopy([]byte(wrapperEnvelope), w)
			if err != nil {
				return fmt.Errorf("valid wrapper with gen-2 pair does not encode: %w", err)
			}
			if _, _, err := ops.decodeWrapper(rawWrap); err != nil {
				return fmt.Errorf("valid wrapper with gen-2 pair refused: %w", err)
			}
			badWrapRec := recSet(t, recovery(t, w), "answer.holder.holder_epoch", leasetest.Count(genTo, 1))
			if _, _, err := ops.decodeWrapper(storedCopy(badWrapRec)); !errors.Is(err, rolelease.ErrMalformed) {
				return fmt.Errorf("wrapper gen-2 holder with gen-4 count decoded, want ErrMalformed: %v", err)
			}

			// 4. DeadLetter read: valid gen-2 pair found; gen-2 with gen-4 count ignored/refused by FindDeadLetter.
			subject, _ := native.RoleDeadLetterSubject(recProject, "reviewer")
			mailbox, _ := native.RoleMailboxSubject(recProject, "reviewer")
			mkLetter := func(gen, count uint64) rolelease.MailboxCopy {
				body, err := native.EncodeDeadLetter(native.DeadLetter{
					Form:             native.DeadLetterFormRole,
					Identity:         native.DeadLetterCopyIdentity{MailboxSubject: mailbox, MailboxSeq: 4},
					Recipient:        native.DeadLetterRecipient{Project: recProject, Role: "reviewer"},
					DeadLetterHolder: &native.DeadLetterHolder{Holder: recSession, HolderGeneration: gen, HolderEpoch: count},
					MailboxStreamID:  leaseStream,
					Reason:           native.DeadLetterReason{Kind: "not_mine"},
					SenderRouting:    native.DeadLetterSenderRouting{SessionID: recSender, Subject: "notifications.agent." + recSender},
				})
				if err != nil {
					t.Fatal(err)
				}
				return rolelease.MailboxCopy{StreamID: leaseStream, Sequence: 1, Subject: subject, Body: body}
			}
			dlIn := rolelease.DeadLetterInput{
				Role: recRole, Project: recProject,
				Refusal: rolelease.PendingRefusal{StreamID: leaseStream, Subject: mailbox, Sequence: 4, Holder: recSession, Pair: leasetest.Pair(2, 8)},
			}
			if found, err := ops.findDeadLetter(dlIn, rolelease.NoticeStart{}, []rolelease.MailboxCopy{mkLetter(2, leasetest.Count(2, 8))}); err != nil || found == nil {
				return fmt.Errorf("valid gen-2 dead letter not found: %v, %v", found, err)
			}
			if found, err := ops.findDeadLetter(dlIn, rolelease.NoticeStart{}, []rolelease.MailboxCopy{mkLetter(2, leasetest.Count(genTo, 1))}); err == nil && found != nil {
				return fmt.Errorf("dead letter with gen-2 and gen-4 count was accepted as valid: %+v", found)
			}
			return nil
		}},
		{"full-range-refuses-write", func(ops countRangeOps) error {
			// Vacant at end of gen 4: claim must refuse with ErrCountExhausted.
			_, _, vacantRead := makeFullRangeLease(false)
			claimReq := softClaim(recSession, "proc-1", 1)
			claimReq.Projects = []string{recProject}
			if d, err := ops.decideClaim(context.Background(), vacantRead, claimReq, leasetest.NewPresence(), leasetest.NoMarkOf(vacantRead), recNow, false); !errors.Is(err, rolelease.ErrCountExhausted) || d.Write != nil {
				return fmt.Errorf("claim at end of generation range returned (%+v, %v), want ErrCountExhausted and no write", d, err)
			}

			// Held at end of gen 4: hard takeover, release, and reap must each refuse with ErrCountExhausted.
			_, heldLease, heldRead := makeFullRangeLease(true)
			hardReq := hardClaim("ses-other", "proc-2", 2)
			hardReq.Projects = []string{recProject}
			if d, err := ops.decideClaim(context.Background(), heldRead, hardReq, leasetest.NewPresence(), leasetest.NoMarkOf(heldRead), recNow, false); !errors.Is(err, rolelease.ErrCountExhausted) || d.Write != nil {
				return fmt.Errorf("hard claim at end of generation range returned (%+v, %v), want ErrCountExhausted and no write", d, err)
			}
			pair := heldLease.Active.Pair
			relReq := rolelease.ReleaseRequest{Session: recSession, ClientInstanceID: "proc-1", Pair: &pair}
			if d, err := ops.decideRelease(context.Background(), heldRead, relReq, leasetest.NewPresence()); !errors.Is(err, rolelease.ErrCountExhausted) || d.Write != nil {
				return fmt.Errorf("release at end of generation range returned (%+v, %v), want ErrCountExhausted and no write", d, err)
			}
			if d, err := ops.decideReap(context.Background(), heldRead, leasetest.NewPresence(), leasetest.NoMarkOf(heldRead), recNow.Add(rolelease.PresenceExpiry)); !errors.Is(err, rolelease.ErrCountExhausted) || d.Write != nil {
				return fmt.Errorf("reap at end of generation range returned (%+v, %v), want ErrCountExhausted and no write", d, err)
			}

			// Same-holder context move does not change count and still succeeds at the last count.
			sameReq := softClaim(recSession, "proc-1", 2)
			sameReq.Projects = []string{recProject}
			if d, err := ops.decideClaim(context.Background(), heldRead, sameReq, leasetest.NewPresence(), leasetest.NoMarkOf(heldRead), recNow, false); err != nil || d.Outcome != rolelease.ClaimGranted || d.Lease.Active.Pair != pair {
				return fmt.Errorf("same-holder context move at last count returned (%+v, %v), want granted keeping %+v", d, err, pair)
			}
			return nil
		}},
		{"old-claim-below-2^50-refused", func(ops countRangeOps) error {
			for _, bad := range []uint64{0, 1, leasetest.Count(genTo-1, 1), rolelease.MinLegacyCount - 1} {
				req := makeCommitInput(&rolelease.ClaimHolder{
					Session: recSession, ClientInstanceID: "proc-1",
					Pair: rolelease.Pair{Generation: genTo - 1, Count: bad},
				})
				if committed, err := ops.decideCommit(req); !errors.Is(err, rolelease.ErrInvalidRequest) {
					return fmt.Errorf("commit with old claim count %d (< 2^50) answered (%+v, %v), want ErrInvalidRequest", bad, committed.Lease, err)
				}
			}
			// Generation >= g on an old claim is also refused.
			req := makeCommitInput(&rolelease.ClaimHolder{
				Session: recSession, ClientInstanceID: "proc-1",
				Pair: rolelease.Pair{Generation: genTo, Count: rolelease.MinLegacyCount},
			})
			if committed, err := ops.decideCommit(req); !errors.Is(err, rolelease.ErrInvalidRequest) {
				return fmt.Errorf("commit with old claim generation %d (>= %d) answered (%+v, %v), want ErrInvalidRequest", genTo, genTo, committed.Lease, err)
			}
			return nil
		}},
		{"old-claim-lower-generation-is-no-holder", func(ops countRangeOps) error {
			// In gen 4, old path writes gen 3. A claim from gen 2 (or gen 0) with count >= 2^50 counts as no holder -> vacant at (4, 4*2^24).
			for _, oldGen := range []uint64{0, 1, genTo - 2} {
				req := makeCommitInput(&rolelease.ClaimHolder{
					Session: recSession, ClientInstanceID: "proc-1",
					Pair: rolelease.Pair{Generation: oldGen, Count: rolelease.MinLegacyCount + 5},
				})
				committed, err := ops.decideCommit(req)
				if err != nil {
					return fmt.Errorf("commit with lower-generation old claim gen %d failed: %w", oldGen, err)
				}
				if committed.Lease.Active.Holder != nil {
					return fmt.Errorf("lower-generation old claim gen %d was taken as holder %+v, want vacant", oldGen, committed.Lease.Active.Holder)
				}
				if committed.Lease.Active.Pair != leasetest.Pair(genTo, 0) {
					return fmt.Errorf("vacant commit from lower-generation claim got pair %+v, want %+v", committed.Lease.Active.Pair, leasetest.Pair(genTo, 0))
				}
			}
			// A claim from gen 3 (g-1) with count >= 2^50 IS taken as holder -> held at (4, 4*2^24+1).
			req := makeCommitInput(&rolelease.ClaimHolder{
				Session: recSession, ClientInstanceID: "proc-1",
				Pair: rolelease.Pair{Generation: genTo - 1, Count: rolelease.MinLegacyCount + 5},
			})
			committed, err := ops.decideCommit(req)
			if err != nil {
				return fmt.Errorf("commit with current-generation old claim failed: %w", err)
			}
			if committed.Lease.Active.Holder == nil || committed.Lease.Active.Holder.Session != recSession {
				return fmt.Errorf("current-generation old claim did not install holder: %+v", committed.Lease.Active)
			}
			if committed.Lease.Active.Pair != leasetest.Pair(genTo, 1) {
				return fmt.Errorf("held commit got pair %+v, want %+v", committed.Lease.Active.Pair, leasetest.Pair(genTo, 1))
			}
			return nil
		}},
		{"generation-exhausted-at-max", func(ops countRangeOps) error {
			stamp := rolelease.ServingStamp(rolelease.MaxGeneration, "tok-max", leaseNonce, testStreams).String()
			from := rolelease.MaxGeneration - 1
			atMax := rolelease.GenerationCopy{
				Body:  rolelease.GenerationBody{Generation: rolelease.MaxGeneration, RecoveryID: "r-max", State: rolelease.GenerationServing, From: &from, Stamp: &stamp},
				Token: "tok-max",
			}
			decision, err := ops.fencedStart(rolelease.FencedReads{
				First:   atMax,
				Probe:   1,
				Absence: rolelease.LeaderRead{LastSequence: 1, StampAbsent: true},
				Streams: testStreams,
				Again:   &atMax,
			})
			if !errors.Is(err, rolelease.ErrGenerationExhausted) || decision.Next != nil {
				return fmt.Errorf("DecideFencedStart at MaxGeneration answered (%+v, %v), want ErrGenerationExhausted and no Next", decision, err)
			}

			obj := leasetest.NewGenerationObject()
			movingAtBelow, err := obj.Create(rolelease.GenerationBody{Generation: rolelease.MaxGeneration - 1, RecoveryID: "r-prev", State: rolelease.GenerationMoving})
			if err != nil {
				return err
			}
			b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
			maxStamp, err := rolelease.EncodeStamp(rolelease.ServingStamp(rolelease.MaxGeneration, "tok-other", leaseNonce, testStreams))
			if err != nil {
				return err
			}
			b.Put(rolelease.StampKey, maxStamp)
			listing, err := b.List(context.Background())
			if err != nil {
				return err
			}
			callsBefore := len(obj.Calls())
			if _, err := ops.moveRaise(context.Background(), obj, movingAtBelow, listing.LastSequence, listing); !errors.Is(err, rolelease.ErrGenerationExhausted) {
				return fmt.Errorf("MoveRaise past MaxGeneration answered %v, want ErrGenerationExhausted", err)
			}
			if len(obj.Calls()) != callsBefore {
				return fmt.Errorf("MoveRaise past MaxGeneration wrote to the object (%d calls)", len(obj.Calls())-callsBefore)
			}
			if err := rolelease.RaiseStart(context.Background(), obj, rolelease.StartDecision{
				Answer: rolelease.StartRaise, Copy: atMax,
				Next: &rolelease.GenerationBody{Generation: rolelease.MaxGeneration + 1, RecoveryID: "r-over", State: rolelease.GenerationMoving},
			}); !errors.Is(err, rolelease.ErrGenerationExhausted) {
				return fmt.Errorf("RaiseStart at MaxGeneration answered %v, want ErrGenerationExhausted", err)
			}
			if len(obj.Calls()) != callsBefore {
				return fmt.Errorf("RaiseStart at MaxGeneration wrote to the object (%d calls)", len(obj.Calls())-callsBefore)
			}
			return nil
		}},
	}

	faults := []recFault[countRangeOps]{
		{"keep-count-instead-of-rebasing", "move-rebases-present-pairs-and-keeps-past-pairs", withCountRangeOps(func(o *countRangeOps) {
			o.moveCopy = func(copy rolelease.GenerationCopy, movingAck uint64, listing rolelease.Listing, basis rolelease.RecoveryBasis) (rolelease.CopyPlan, error) {
				plan, err := rolelease.MoveCopy(copy, movingAck, listing, basis)
				if err != nil {
					return plan, err
				}
				for bi := range plan.Batches {
					for oi, op := range plan.Batches[bi].Ops {
						lease, err := rolelease.DecodeLease(op.Key, op.Value)
						if err != nil || lease.Active == nil || lease.Role != recRole {
							continue
						}
						lease.Active.Pair = leasetest.Pair(copy.Body.Generation, 41)
						lease.Active.Projects[recProject].Owner.Pair = lease.Active.Pair
						plan.Batches[bi].Ops[oi].Value, _ = rolelease.EncodeLease(lease)
					}
				}
				return plan, nil
			}
		})},
		{"rebase-past-pending-refusal", "move-rebases-present-pairs-and-keeps-past-pairs", withCountRangeOps(func(o *countRangeOps) {
			o.moveCopy = func(copy rolelease.GenerationCopy, movingAck uint64, listing rolelease.Listing, basis rolelease.RecoveryBasis) (rolelease.CopyPlan, error) {
				plan, err := rolelease.MoveCopy(copy, movingAck, listing, basis)
				if err != nil {
					return plan, err
				}
				for bi := range plan.Batches {
					for oi, op := range plan.Batches[bi].Ops {
						lease, err := rolelease.DecodeLease(op.Key, op.Value)
						if err != nil || lease.Active == nil || lease.Role != recRole {
							continue
						}
						lease.Active.Projects["OTHER"].Pending.Refusal.Pair = lease.Active.Pair
						plan.Batches[bi].Ops[oi].Value, _ = rolelease.EncodeLease(lease)
					}
				}
				return plan, nil
			}
		})},
		{"check-past-pair-against-wrong-generation", "past-pairs-checked-against-own-generation", withCountRangeOps(func(o *countRangeOps) {
			o.decodeLease = func(key string, value []byte) (rolelease.Lease, error) {
				// Pretend a gen-2 refusal with gen-4 count is valid (checking against lease gen 4 instead of refusal gen 2).
				if strings.Contains(string(value), fmt.Sprintf(`"holder_epoch":%d`, leasetest.Count(genTo, 1))) {
					value = setLeaseMember(t, value, "/active/projects/OTHER/pending/refusal/holder_epoch", leasetest.Count(2, 1))
				}
				return rolelease.DecodeLease(key, value)
			}
		})},
		{"check-admission-past-pair-against-key-generation", "past-pairs-checked-against-own-generation", withCountRangeOps(func(o *countRangeOps) {
			o.decodeAdmission = func(key string, value []byte) (rolelease.AdmissionRecord, error) {
				if strings.Contains(string(value), fmt.Sprintf(`"holder_epoch":%d`, leasetest.Count(genTo, 1))) {
					value = []byte(strings.ReplaceAll(string(value), fmt.Sprintf(`"holder_epoch":%d`, leasetest.Count(genTo, 1)), fmt.Sprintf(`"holder_epoch":%d`, leasetest.Count(2, 7))))
				}
				return rolelease.DecodeAdmissionRecord(key, value)
			}
		})},
		{"accept-out-of-range-dead-letter-pair", "past-pairs-checked-against-own-generation", withCountRangeOps(func(o *countRangeOps) {
			o.findDeadLetter = func(in rolelease.DeadLetterInput, start rolelease.NoticeStart, found []rolelease.MailboxCopy) (*rolelease.MailboxCopy, error) {
				if len(found) > 0 {
					c := found[0]
					return &c, nil
				}
				return nil, nil
			}
		})},
		{"full-range-wraps-to-generation-start", "full-range-refuses-write", withCountRangeOps(func(o *countRangeOps) {
			o.decideClaim = func(ctx context.Context, read rolelease.LeaseRead, req rolelease.ClaimRequest, presence rolelease.Presence, mark rolelease.MarkEvidence, now time.Time, firstUseMoves bool) (rolelease.ClaimDecision, error) {
				lease, err := rolelease.DecodeLease(read.Key, read.Entry.Value)
				if err == nil && lease.Active != nil && lease.Active.Holder == nil && lease.Active.Pair == leasetest.Pair(lease.Generation, rolelease.CountsPerGeneration-1) {
					lease.Active.Pair = leasetest.Pair(lease.Generation, 0)
					read.Entry.Value, _ = rolelease.EncodeLease(lease)
				}
				return rolelease.DecideClaim(ctx, read, req, presence, mark, noSuspendRecord(read), rolelease.ProjectUnread, now, firstUseMoves)
			}
		})},
		{"full-range-passes-without-increment", "full-range-refuses-write", withCountRangeOps(func(o *countRangeOps) {
			o.decideRelease = func(ctx context.Context, read rolelease.LeaseRead, req rolelease.ReleaseRequest, presence rolelease.Presence) (rolelease.ReleaseDecision, error) {
				d, err := rolelease.DecideRelease(ctx, read, req, presence, noSuspendRecord(read))
				if errors.Is(err, rolelease.ErrCountExhausted) {
					lease, _ := rolelease.DecodeLease(read.Key, read.Entry.Value)
					lease.Active.Holder = nil
					return rolelease.ReleaseDecision{Outcome: rolelease.ReleaseReleased, Lease: &lease}, nil
				}
				return d, err
			}
		})},
		{"accept-old-claim-below-2^50", "old-claim-below-2^50-refused", withCountRangeOps(func(o *countRangeOps) {
			o.decideCommit = func(r rolelease.CommitRequest) (rolelease.Committed, error) {
				if r.Claim.Holder != nil && r.Claim.Holder.Pair.Count < rolelease.MinLegacyCount {
					h := *r.Claim.Holder
					h.Pair.Count = rolelease.MinLegacyCount
					r.Claim.Holder = &h
				}
				return rolelease.DecideCommit(r)
			}
		})},
		{"take-lower-generation-old-claim-as-holder", "old-claim-lower-generation-is-no-holder", withCountRangeOps(func(o *countRangeOps) {
			o.decideCommit = func(r rolelease.CommitRequest) (rolelease.Committed, error) {
				if r.Claim.Holder != nil && r.Claim.Holder.Pair.Generation < r.Lease.Lease.Generation-1 {
					h := *r.Claim.Holder
					h.Pair.Generation = r.Lease.Lease.Generation - 1
					r.Claim.Holder = &h
				}
				return rolelease.DecideCommit(r)
			}
		})},
		{"raise-past-max-generation", "generation-exhausted-at-max", withCountRangeOps(func(o *countRangeOps) {
			o.fencedStart = func(f rolelease.FencedReads) (rolelease.StartDecision, error) {
				next := rolelease.GenerationBody{Generation: f.First.Body.Generation + 1, RecoveryID: "lease-bucket:none:" + f.First.Token, State: rolelease.GenerationMoving}
				return rolelease.StartDecision{Answer: rolelease.StartRaise, Copy: f.First, Next: &next}, nil
			}
		})},
	}
	recRunRows(t, realCountRangeOps(), rows, faults)
}
