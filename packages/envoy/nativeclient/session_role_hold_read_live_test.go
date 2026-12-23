//go:build natslive

package nativeclient_test

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// The case of a hold's ordered role read on real NATS, on the role cases' session and role
// service stand-in (session_roles_live_test.go), with the session's page frame bound at 1: the
// role mailbox holds copy 10, at the handled position that the claim answer names, and role
// messages are stored after it in ENVOY_MAILBOXES and in the stand-in's mailbox before the holding
// context's live subscription; the stand-in pushes no live frame of them, and no later message
// comes. Only the hold's ordered role read can bring them. The test calls the library's HoldRole
// and nothing else that reads.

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

// go-v-role-retention, a hold's ordered role read on real NATS: two role messages, copies 20 and
// 30, are stored after the handled position 10 and before the holding context's live subscription,
// and no later message comes. The first run holds at a pair the context did not hold; the second at
// a newer pair than the one it holds, with the messages stored after the older pair's read ended;
// the third from a scope change's new context while the old context, not yet retired, holds the
// mailbox at the same pair and has role copy 15 of it with the host, which answers it only after
// the new context's hold. In each run the host gets both messages once, in stored order, from the
// holding context, their receipts commit, and the same hold again sends no role read. In the third
// the hold is taken at once, the old context sends receipt 15 once the host answers, the new
// context sends no role read before that receipt commits, and the old context retires only after
// it. Catches: a library that reads a mailbox only when a live frame waits or a frame was
// discarded, reads from the tail, ends a hold's read after its first page, reads at a first hold
// but not at a newer pair, refuses or drops the new context's hold, starts the new context's read
// before the old context hands over, retires the old context first, or reads again at a held pair.
func TestGoVRoleRetentionEachHoldReadsItsMailboxFromTheHandledPosition(t *testing.T) {
	t.Parallel()
	t.Run("a first hold", func(t *testing.T) {
		t.Parallel()
		r := startHolding(t, nil, nil, roleCopy(10, 0), roleCopy(20, 10), roleCopy(30, 20))
		r.view(r.s, "the context's start read ended", func(v nativeclient.ContextView) bool {
			return v.Subscribed && v.Held != "" && !v.Reading
		})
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
		r.settled()
		r.clock.Advance(sessionPeriods.Heartbeat)
		r.view(r.s, "the heartbeat's tail check and its read to the tail 30", func(v nativeclient.ContextView) bool { return v.ReadSeq >= 30 && !v.Reading })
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
