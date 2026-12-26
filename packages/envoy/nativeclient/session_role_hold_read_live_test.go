//go:build natslive

package nativeclient_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// The cases of an ordered role read that a hold owes, on real NATS, on the role cases' session and
// role service stand-in (session_roles_live_test.go): the role mailbox holds copy 10, at the
// handled position that the claim answer names, and role messages are stored after it in
// ENVOY_MAILBOXES and in the stand-in's mailbox before the holding context's live subscription; the
// stand-in pushes no live frame of them, and no later message comes. Only the hold's ordered role
// read can bring them. The first test holds by the library's HoldRole, with the session's page
// frame bound at 1, and calls nothing else that reads; the second holds from the session's start.

// startHolding starts a session of the live rig's context holding held from its start, with the
// page frame bound at 1, through a proxy that records the subjects it carries, once items are
// stored at their sequences and in the stand-in's mailbox. host, when not nil, makes the session's
// host from the rig in place of the durable host's run.
func startHolding(t *testing.T, held []nativeclient.HeldRole, host func(*roleLive) nativeclient.Host, items ...stored) *roleLive {
	t.Helper()
	lr := newLiveRig(t, true)
	lr.position()
	svc := newRoleService(lr)
	svc.position = 10
	r := &roleLive{liveRig: lr, svc: svc, host: lr.durableHost(),
		proxy: testnats.StartProxy(t, lr.cluster.Servers[0].URL(), testnats.ProxyRecordSubjects())}
	r.storeRoles(items...)
	h := nativeclient.Host(r.host.run(nil))
	if host != nil {
		h = host(r)
	}
	r.s = lr.startWith([]string{r.proxy.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		cfg.Host = h
		cfg.Roles = held
		cfg.RoleBuffer = nativeclient.RoleBuffer{PageFrames: 1}
	})
	return r
}

// storeRoles stores each of items in ENVOY_MAILBOXES at its sequence and in the stand-in's mailbox.
func (r *roleLive) storeRoles(items ...stored) {
	r.t.Helper()
	for _, item := range items {
		r.storeRoleAt(item)
	}
	r.svc.store(items...)
}

// roleReadSubject is the ordered role read subject of context ctx.
func roleReadSubject(t *testing.T, ctx string) string {
	t.Helper()
	subject, err := native.RoleCatchupSubject(liveSession, ctx)
	if err != nil {
		t.Fatal(err)
	}
	return subject
}

// sent returns the subject of each publish the session's connections made since the last call, once
// every byte the session handed them before this call is on the wire.
func (r *roleLive) sent() []string {
	r.t.Helper()
	r.flushed(r.s)
	return r.proxy.TakeSubjects(r.t)
}

// hold has the host call HoldRole in context ctx with held's claim answer, and returns how many
// ordered role reads of ctx the session sent from the call on, once every byte of the hold is on
// the wire.
func (r *roleLive) hold(ctx string, held nativeclient.HeldRole) int {
	r.t.Helper()
	r.sent()
	answer, err := json.Marshal(held.Claim)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.holdRole(r.s, ctx, held.Role, answer); err != nil {
		r.t.Fatalf("HoldRole in %s at (%d, %d): %v", ctx, held.Claim.HolderGeneration, held.Claim.HolderEpoch, err)
	}
	return publishedOf(r.sent(), roleReadSubject(r.t, ctx))
}

// roleViewIn is the session's view of context ctx's role mailbox.
func (r *roleLive) roleViewIn(ctx string) nativeclient.RoleView {
	r.t.Helper()
	v, ok, err := nativeclient.SessionRoleView(testwait.Context(r.t), r.s, ctx, roleProject, roleName)
	if err != nil || !ok {
		r.t.Fatalf("context %s's view of the role mailbox: held %t, %v", ctx, ok, err)
	}
	return v
}

// awaitRoleIn waits until holds reports true of context ctx's view of its role mailbox.
func (r *roleLive) awaitRoleIn(ctx, what string, holds func(nativeclient.RoleView) bool) nativeclient.RoleView {
	r.t.Helper()
	return testwait.Until(r.t, what, func() (nativeclient.RoleView, bool) {
		v := r.roleViewIn(ctx)
		return v, holds(v)
	})
}

// readsAfter requires svc's role reads after the first skip to ask from 10, 20 and 30, each page
// bringing the next copy and the last none.
func readsAfter(t *testing.T, svc *roleService, skip int) {
	t.Helper()
	if got := positionsOf(svc.requests()[skip:]); !slices.Equal(got, []uint64{10, 20, 30}) {
		t.Fatalf("the hold's read asked from %v, want 10, then each page's released head 20 and 30", got)
	}
	var seqs [][]uint64
	for _, p := range svc.servedPages(skip + 3)[skip:] {
		seqs = append(seqs, p.seqs)
	}
	if want := [][]uint64{{20}, {30}, nil}; !slices.EqualFunc(seqs, want, slices.Equal) {
		t.Fatalf("the hold's pages brought %v, want copy 20, copy 30, then no frame", seqs)
	}
}

// holdsAndReads has the host hold the role in the rig's context with held, at a pair at which the
// context does not hold the mailbox: the hold sends one ordered role read from the handled position
// 10, which goes on page by page until a page brings no frame, the host gets copies 20 and 30 once
// in stored order, their receipts commit at held's pair, and the same hold again sends no read.
func (r *roleLive) holdsAndReads(held nativeclient.HeldRole) {
	r.t.Helper()
	t := r.t
	before := len(r.svc.reads.all())
	if n := r.hold(r.ctx, held); n != 1 {
		t.Fatalf("the hold sent %d ordered role reads, want one", n)
	}
	if read := r.svc.read(before + 1); read.req.Position != 10 {
		t.Fatalf("the hold's role read %+v, want the mailbox from the handled position 10", read.req)
	}
	r.awaitRole("the hold's read ended", func(v nativeclient.RoleView) bool { return !v.Reading })
	if shown := r.lines(false); !slices.Equal(shown, []string{"copy 20", "copy 30"}) {
		t.Fatalf("the host was shown %q when the hold's read ended, want copy 20 and copy 30", shown)
	}
	generation, epoch := held.Claim.HolderGeneration, held.Claim.HolderEpoch
	r.svc.commit(r.wantReceipt(20, 1, generation, epoch))
	r.svc.commit(r.wantReceipt(30, 1, generation, epoch))
	r.awaitRole("receipts 20 and 30 committed", func(v nativeclient.RoleView) bool { return v.Committed == 30 && v.Pending == 0 })
	r.svc.wantWrites(20, 30)
	readsAfter(t, r.svc, before)
	if n := r.hold(r.ctx, held); n != 0 {
		t.Fatalf("the same hold again sent %d ordered role reads, want none", n)
	}
	if v := r.roleView(); v.Reading || v.Committed != 30 || v.Pending != 0 {
		t.Fatalf("role view %+v after the same hold again, want no read and the position at 30", v)
	}
	if shown, repeats := r.lines(false), r.lines(true); !slices.Equal(shown, []string{"copy 20", "copy 30"}) || len(repeats) != 0 {
		t.Fatalf("the host was shown %q and repeats %q, want copy 20 and copy 30 once", shown, repeats)
	}
}

// heldBack is a run of the durable host that holds back its answer for the role copy at seq until
// release closes: it has that copy, and answers it only once released.
type heldBack struct {
	*standIn
	subject string
	seq     uint64
	once    sync.Once
	held    chan struct{}
	release chan struct{}
}

func (h *heldBack) Handle(ctx context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, error) {
	if c.MailboxSubject == h.subject && c.MailboxSeq == h.seq {
		h.once.Do(func() { close(h.held) })
		select {
		case <-h.release:
		case <-ctx.Done():
			return nativeclient.HostWait, ctx.Err()
		}
	}
	return h.standIn.Handle(ctx, c)
}

func TestGoVRoleRetentionEachHoldReadsItsMailboxFromTheHandledPosition(t *testing.T) {
	t.Parallel()
	t.Run("a first hold", func(t *testing.T) {
		t.Parallel()
		var ownTail uint64
		r := startHolding(t, nil, func(r *roleLive) nativeclient.Host {
			mailboxes, err := r.operator.Stream(testwait.Context(t), native.MailboxStream)
			if err != nil {
				t.Fatal(err)
			}
			previous, err := mailboxes.GetMsg(testwait.Context(t), r.marker)
			if err != nil {
				t.Fatal(err)
			}
			ownTail = r.writer.TermMarker(liveSession, r.ctx, native.MailboxPredecessor{Seq: r.marker, UnixMs: previous.Time.UnixMilli()})
			return r.host.run(nil)
		}, roleCopy(10, 0), roleCopy(20, 10), roleCopy(30, 20))
		v := r.view(r.s, "the context's start read ended", func(v nativeclient.ContextView) bool {
			return v.Subscribed && v.Held != "" && !v.Reading
		})
		if ownTail <= 30 || v.ReadSeq != ownTail {
			t.Fatalf("the start read reached %d, want the own term marker %d above role copy 30", v.ReadSeq, ownTail)
		}
		r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, r.svc.live)
		r.holdsAndReads(liveHeldRole(1, 7, 10))
	})
	t.Run("a newer pair", func(t *testing.T) {
		t.Parallel()
		r := startHolding(t, []nativeclient.HeldRole{liveHeldRole(1, 7, 10)}, nil, roleCopy(10, 0))
		if read := r.svc.read(1); read.req.Position != 10 {
			t.Fatalf("the older pair's role read %+v, want the mailbox from 10", read.req)
		}
		r.awaitRole("the older pair's read ended", func(v nativeclient.RoleView) bool { return !v.Reading && v.MailboxStreamID != "" })
		if n := len(r.svc.reads.all()); n != 1 {
			t.Fatalf("the older pair's read of a mailbox with nothing above 10 took %d pages, want one", n)
		}
		r.storeRoles(roleCopy(20, 10), roleCopy(30, 20))
		r.view(r.s, "the start read ended", func(v nativeclient.ContextView) bool { return v.Subscribed && v.Held != "" && !v.Reading })
		live, _, _ := r.subjects()
		r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, live)
		lost := r.proxy.WithholdServerMessage(live, "\r\n"+native.HeaderNatsTTL+": ")
		mailboxes, err := r.operator.Stream(testwait.Context(t), native.MailboxStream)
		if err != nil {
			t.Fatal(err)
		}
		previous, err := mailboxes.GetMsg(testwait.Context(t), r.marker)
		if err != nil {
			t.Fatal(err)
		}
		ownTail := r.writer.TermMarker(liveSession, r.ctx, native.MailboxPredecessor{Seq: r.marker, UnixMs: previous.Time.UnixMilli()})
		testwait.Receive(t, "the own term marker's republish held", lost.Held())
		lost.Drop()
		if ownTail <= 30 {
			t.Fatalf("own term marker %d is not above role copy 30", ownTail)
		}
		r.settled()
		r.clock.Advance(sessionPeriods.Heartbeat)
		r.view(r.s, "the heartbeat's read reaches the own term marker", func(v nativeclient.ContextView) bool { return v.ReadSeq == ownTail && !v.Reading })
		r.svc.set(func(svc *roleService) { svc.epoch = 8 })
		r.holdsAndReads(liveHeldRole(1, 8, 10))
	})
	t.Run("a scope change's new context", func(t *testing.T) {
		t.Parallel()
		held := liveHeldRole(1, 7, 10)
		items := []stored{roleCopy(10, 0), roleCopy(15, 10), roleCopy(20, 15), roleCopy(30, 20)}
		var back *heldBack
		r := startHolding(t, []nativeclient.HeldRole{held}, func(r *roleLive) nativeclient.Host {
			back = &heldBack{standIn: r.host.run(nil), subject: r.svc.subject, seq: 15, held: make(chan struct{}), release: make(chan struct{})}
			return back
		}, items...)
		testwait.Receive(t, "the old context's role copy 15 with the host", back.held)
		live, _, _ := r.subjects()
		r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, live)
		lost := r.proxy.WithholdServerMessage(live, "\r\n"+native.HeaderNatsTTL+": ")
		mailboxes, err := r.operator.Stream(testwait.Context(t), native.MailboxStream)
		if err != nil {
			t.Fatal(err)
		}
		previous, err := mailboxes.GetMsg(testwait.Context(t), r.marker)
		if err != nil {
			t.Fatal(err)
		}
		ownTail := r.writer.TermMarker(liveSession, r.ctx, native.MailboxPredecessor{Seq: r.marker, UnixMs: previous.Time.UnixMilli()})
		testwait.Receive(t, "the own term marker's republish held", lost.Held())
		lost.Drop()
		if ownTail <= 30 {
			t.Fatalf("own term marker %d is not above role copy 30", ownTail)
		}
		o, n := r.ctx, contextOf(t, "DOCS", "INFRA")
		nr := *r.liveRig
		nr.ctx = n
		svcN := newRoleService(&nr)
		svcN.position = 10
		svcN.store(items...)
		register := r.proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbRegister, n), "")
		defer register.Release()
		if got := r.moveTo(r.s, "DOCS", "INFRA"); got != n {
			t.Fatalf("the scope change moved to %s, want %s", got, n)
		}
		testwait.Receive(t, "the new context's registration held", register.Held())
		nReads, oRetires := roleReadSubject(t, n), serviceSubject(t, listenerwire.CatchupVerbRetire, o)

		if sent := r.hold(n, held); sent != 0 {
			t.Fatalf("the new context sent %d ordered role reads at its hold, while the old context's copy 15 is with the host", sent)
		}
		if v := r.roleViewIn(n); v.HolderGeneration != 1 || v.HolderEpoch != 7 || v.Committed != 10 || !v.Reading {
			t.Fatalf("the new context's role view %+v, want the hold taken at (1, 7) from 10 with its read owed", v)
		}
		register.Release()
		testwait.Until(t, "the new context registered", func() (nativeclient.ContextView, bool) {
			v := r.views(r.s)[n]
			return v, v.Registered && v.Held != ""
		})
		if sent := r.sent(); publishedOf(sent, nReads) != 0 || publishedOf(sent, oRetires) != 0 {
			t.Fatalf("once the new context registered, the session sent %d role reads of it and %d retirements of the old context, want none while copy 15 is with the host", publishedOf(sent, nReads), publishedOf(sent, oRetires))
		}

		close(back.release)
		c15 := r.svc.receipt(15, 1)
		if want := request(15, 1, 7); !c15.req.Equal(want) {
			t.Fatalf("the old context's receipt %+v, want the handled receipt %+v", c15.req, want)
		}
		if sent := publishedOf(r.sent(), nReads); sent != 0 {
			t.Fatalf("the new context sent %d ordered role reads before the old context's receipt 15 committed", sent)
		}
		r.svc.commit(c15)
		// One role service holds the lease for both contexts: receipt 15 moved its position.
		svcN.set(func(svc *roleService) { svc.position = 15 })
		testwait.Until(t, "the old context retired", func() (int, bool) {
			views := r.views(r.s)
			return len(views), len(views) == 1
		})
		if sent := publishedOf(r.sent(), nReads); sent == 0 {
			t.Fatalf("the new context sent no ordered role read once the old context handed the mailbox over and retired")
		}
		if read := svcN.read(1); read.req.Position != 10 {
			t.Fatalf("the new context's role read %+v, want the mailbox from the handled position 10", read.req)
		}
		r.awaitRoleIn(n, "the new context's read ended", func(v nativeclient.RoleView) bool { return !v.Reading })
		if shown, repeats := r.lines(false), r.lines(true); !slices.Equal(shown, []string{"copy 15", "copy 20", "copy 30"}) || !slices.Equal(repeats, []string{"copy 15"}) {
			t.Fatalf("the host was shown %q and repeats %q when the new context's read ended, want copy 15 from the old context, then copies 20 and 30, and copy 15 again only as a repeat", shown, repeats)
		}
		for _, seq := range []uint64{15, 20, 30} {
			c := svcN.receipt(seq, 1)
			if want := request(seq, 1, 7); !c.req.Equal(want) {
				t.Fatalf("the new context's receipt %+v, want the handled receipt %+v", c.req, want)
			}
			svcN.commit(c)
		}
		r.awaitRoleIn(n, "the new context's receipts committed", func(v nativeclient.RoleView) bool { return v.Committed == 30 && v.Pending == 0 })
		svcN.wantWrites(20, 30)
		svcN.wantNoops(15)
		if got := positionsOf(svcN.requests()); !slices.Equal(got, []uint64{10, 15, 20, 30}) {
			t.Fatalf("the new context's read asked from %v, want 10, then each page's released head 15, 20 and 30", got)
		}
		if got := len(r.svc.reads.all()); got != 1 {
			t.Fatalf("the old context sent %d ordered role reads, want its start read's first page alone", got)
		}

		if sent := r.hold(n, held); sent != 0 {
			t.Fatalf("the same hold again sent %d ordered role reads, want none", sent)
		}
		if shown := r.lines(false); !slices.Equal(shown, []string{"copy 15", "copy 20", "copy 30"}) {
			t.Fatalf("the host was shown %q after the same hold again, want each copy once", shown)
		}
	})
}

// A role copy stored before a restarted session's live subscription reaches the host through a
// registration_moved recovery, with the real catch-up service and the role service stand-in on one
// cluster. The session starts at its stored position holding role architect from a claim at handled
// position 10. Role copy 15 is stored before the start, the stand-in sends no live frame of it, and
// nothing is stored later. The context's registration is ended at the service before the start
// (endRegistration), so the start's own tail check meets a retired or an unknown head, whose report
// the host holds. While it holds it, another instance of the session registers the context
// (registerElsewhere). Then the host answers, the service refuses the session's acknowledged
// registration registration_moved, and the tail check that refusal sends is the first the service
// answers registered. The role mailbox then reads from 10, the host gets copy 15 once, and its
// receipt commits. The refusal the session counted, and the answers its wire carried up to that
// first registered one, are the test's preconditions. Catches: a library that starts a
// connection's role reads only on the answer of the start's own tail check, or drops them at its
// challenge, so the copy waits for a later role frame.
func TestARoleCopyStoredBeforeAChallengedStartReachesTheHostAfterAnotherInstanceRegisters(t *testing.T) {
	t.Parallel()
	for _, code := range []listenerwire.CatchupRefusalCode{listenerwire.CatchupRefusalRetired, listenerwire.CatchupRefusalUnknown} {
		t.Run(string(code), func(t *testing.T) {
			t.Parallel()
			lr := newLiveRig(t, true)
			lr.position()
			r := &roleLive{liveRig: lr, svc: newRoleService(lr), host: lr.durableHost()}
			r.svc.position = 10
			r.storeRoles(roleCopy(10, 0), roleCopy(15, 10))
			r.endRegistration(code)

			lr.host.reportHold = make(chan struct{})
			lr.host.handle = r.host.run(nil).Handle
			tap := newWireTap()
			r.s = r.startWith([]string{r.cluster.Servers[0].URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
				tap.on(cfg)
				cfg.Roles = []nativeclient.HeldRole{liveHeldRole(1, 7, 10)}
			})
			r.until("the host holding the report of the challenge of context "+r.ctx, func() bool {
				return slices.ContainsFunc(lr.host.calls.all(), func(c hostCall) bool { return c.gap != nil && c.gap.Context == r.ctx && c.gap.RecordKey != "" })
			})
			r.registerElsewhere(r.ctx)
			close(lr.host.reportHold)
			r.awaitView(r.s, "the registration another instance put in force", func(v nativeclient.ContextView) bool {
				return v.Registered && v.RegistrationSeq != r.registration
			})

			var refusals []string
			for _, c := range r.counts.all() {
				if c.Context == r.ctx && c.Reason == nativeclient.CountRefusal {
					refusals = append(refusals, c.Detail)
				}
			}
			if !slices.Equal(refusals, []string{native.ContextRefusalRegistrationMoved}) {
				t.Fatalf("precondition: the session counted the refusals %q of context %s, want its acknowledged registration refused registration_moved, once", refusals, r.ctx)
			}
			r.flushed(r.s)
			want := []string{"tail " + string(code), native.ContextRefusalRegistrationMoved, "tail registered", "role read from 10", "role read from 15"}
			if got := r.recoveryWire(tap); !slices.Equal(got[:min(3, len(got))], want[:3]) {
				t.Fatalf("precondition: the session's wire carried %q, want it to start with %q: no tail check answered registered before registration_moved", got, want[:3])
			}

			r.awaitRole("no role read in progress", func(v nativeclient.RoleView) bool { return !v.Reading })
			if shown, repeats := r.lines(false), r.lines(true); !slices.Equal(shown, []string{"copy 15"}) || len(repeats) != 0 {
				t.Fatalf("the context is registered after registration_moved and reads its role mailbox no more, and the host was shown %q and repeats %q of it, want copy 15, stored before the live subscription, once", shown, repeats)
			}
			r.svc.commit(r.wantReceipt(15, 1, 1, 7))
			r.awaitRole("receipt 15 committed", func(v nativeclient.RoleView) bool { return v.Committed == 15 && v.Pending == 0 })
			r.awaitView(r.s, "the recovered context's merged read ended", func(v nativeclient.ContextView) bool {
				return v.Registered && !v.Reading
			})
			r.wantShown("copy 15")
			r.wantRepeats()
			r.flushed(r.s)
			got := r.recoveryWire(tap)
			if !slices.Equal(got[:min(3, len(got))], want[:3]) {
				t.Fatalf("the session's wire carried %q, want recovery prefix %q", got, want[:3])
			}
			next := 3
			for _, line := range got[3:] {
				switch {
				case line == "tail registered":
				case next < len(want) && line == want[next]:
					next++
				default:
					t.Fatalf("the session's wire carried %q, want %q with only registered tail checks allowed after recovery", got, want)
				}
			}
			if next != len(want) {
				t.Fatalf("the session's wire carried %q, want %q with only registered tail checks allowed after recovery", got, want)
			}
			receipt, err := native.RoleSessionSubject(native.RoleSessionVerbReceipt, liveSession, r.ctx)
			if err != nil {
				t.Fatal(err)
			}
			if sent := sentOn(tap.carried.all(), receipt); len(sent) != 1 {
				t.Fatalf("the session sent %d role receipts, want receipt 15 once", len(sent))
			}
			r.svc.wantWrites(15)
		})
	}
}

// recoveryWire is what tap's wire carried of the context's recovery and of its role mailbox, one
// line each, in order: an answer to a tail check, "tail registered" or "tail <the challenge's
// reason>"; a refusal registration_moved; an ordered role read the session sent, "role read from
// <its requested position>"; and a live role frame the session was sent. An answer that asks for
// the same request again has no line.
func (r *roleLive) recoveryWire(tap *wireTap) []string {
	r.t.Helper()
	all := tap.carried.all()
	tails := map[string]bool{}
	for _, m := range sentOn(all, serviceSubject(r.t, listenerwire.CatchupVerbTail, r.ctx)) {
		tails[m.reply] = true
	}
	reads := roleReadSubject(r.t, r.ctx)
	var registered *listenerwire.CatchupTailResult
	var lines []string
	for _, e := range wireOrder(all) {
		switch {
		case e.sent && e.subject == reads:
			req, err := native.DecodeRoleCatchupRequest(e.body)
			if err != nil {
				r.t.Fatalf("the session sent %q on %s: %v", e.body, reads, err)
			}
			lines = append(lines, fmt.Sprintf("role read from %d", req.Position))
		case e.sent:
			continue
		case tails[e.subject]:
			answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailAnswer](e.body)
			if err == nil && answer.Challenge != nil {
				lines = append(lines, "tail "+answer.Challenge.Challenge.Reason)
			} else if err == nil && answer.Result != nil {
				if registered != nil && (answer.Result.MailboxStreamID != registered.MailboxStreamID ||
					answer.Result.Registration.Change != registered.Registration.Change ||
					answer.Result.Registration.ContextRetirementPair != registered.Registration.ContextRetirementPair) {
					r.t.Fatalf("a later tail changed mailbox identity or registration: first %+v, later %+v", *registered, *answer.Result)
				}
				registered = answer.Result
				lines = append(lines, "tail registered")
			}
		case headerValue(e.header, native.HeaderFrame) == native.FrameKindRole:
			lines = append(lines, "live role frame")
		default:
			if ref, err := native.DecodeContextRefusal(e.body); err == nil && ref.Refused == native.ContextRefusalRegistrationMoved {
				lines = append(lines, ref.Refused)
			}
		}
	}
	return lines
}
