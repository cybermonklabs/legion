package roleservice_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/holdermail"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type countedCalls struct {
	listenerCalls
	mu       *sync.Mutex
	down     *bool
	receipts *int
}

func (c countedCalls) Catchup(ctx context.Context, by native.VerifiedDelegatedCaller, ask native.RoleCatchupRequest) (native.RoleCatchupAnswer, error) {
	if _, err := native.EncodeRoleCatchupRequest(ask); err != nil {
		return native.RoleCatchupAnswer{}, err
	}
	return c.listenerCalls.Catchup(ctx, by, ask)
}

func (c countedCalls) Receipt(ctx context.Context, by native.VerifiedDelegatedCaller, ask native.RoleReceiptRequest) (native.RoleEndAnswer, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if *c.down {
		return native.RoleEndAnswer{}, errors.New("no answer")
	}
	*c.receipts++
	return c.listenerCalls.Receipt(ctx, by, ask)
}

type scopedHost struct {
	listenerLog
	mu       sync.Mutex
	projects []string
}

func (h *scopedHost) Caller(session string) (native.VerifiedDelegatedCaller, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return native.VerifiedDelegatedCaller{Session: session, Scope: native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: h.projects}}, true
}

func (h *scopedHost) sees(projects ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.projects = projects
}

type receiptRig struct {
	*scene
	a        rolelease.Caller
	held     native.HeldRole
	host     *scopedHost
	mu       sync.Mutex
	down     bool
	receipts int
}

func receiptRigOn(t *testing.T, sends ...func(*receiptRig)) (*receiptRig, *holdermail.Reader) {
	rig := &receiptRig{scene: plainScene(t), a: agent(sessionA), host: &scopedHost{projects: []string{"ACME", "CORE"}}}
	rig.a.Context, rig.a.Projects = "", []string{"ACME", "CORE"}
	rig.holds(rig.a)
	rig.held = rig.epochOf(rig.a)
	for _, send := range sends {
		send(rig)
	}
	r := rig.reader()
	r.Push(native.RolePassMail{HeldRole: rig.held, Session: rig.a.Session})
	synctest.Wait()
	return rig, r
}

func (rig *receiptRig) reader() *holdermail.Reader {
	r := holdermail.New(countedCalls{listenerCalls{rig.scene}, &rig.mu, &rig.down, &rig.receipts}, rig.host, holdermail.Options{Clock: clock.Real(), Logger: slog.New(slog.DiscardHandler)})
	rig.Cleanup(r.Stop)
	return r
}

func plain(id string) func(*receiptRig) { return func(rig *receiptRig) { rig.send(sender, id, nil) } }

func word(v holdermail.Verdict) string { return []string{"WAIT", "GIVE", "PASS OVER", "RECEIPTED"}[v] }

func TestASessionThatLostAProjectGetsNoStoredMessageOfIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig, r := receiptRigOn(t, func(rig *receiptRig) {
			rig.send(dispatch, "m-1", func(ask *roleservice.SendRequest) { protectedEventIn(t, "m-1", `["login:CORE"]`)(ask) })
		})
		if len(rig.host.copies) != 1 {
			t.Fatalf("stored %q", rig.host.copies)
		}
		asked := rig.host.copies[0]
		if got := word(r.Judge(t.Context(), sessionA, rig.held, asked, 1)); got != "GIVE" {
			t.Fatalf("with CORE the verdict is %s", got)
		}
		rig.host.sees("ACME")
		if got := word(r.Judge(t.Context(), sessionA, rig.held, asked, 1)); got == "GIVE" {
			t.Errorf("at once after the session lost CORE the verdict is %s", got)
		}
		for range 60 {
			time.Sleep(time.Minute)
			rig.world.Seen(sessionA, "p")
		}
		if got := word(r.Judge(t.Context(), sessionA, rig.held, asked, 1)); got != "PASS OVER" {
			t.Errorf("an hour after the session lost CORE the verdict is %s", got)
		}
		r.Push(native.RolePassMail{HeldRole: rig.held, Session: sessionA})
		synctest.Wait()
		if got := word(r.Judge(t.Context(), sessionA, rig.held, asked, 1)); got != "PASS OVER" {
			t.Errorf("after a push the verdict is %s", got)
		}
	})
}

func TestAReceiptGoesOutAfterTheSessionHasClaimedTheRoleItself(t *testing.T) {
	for _, row := range []struct {
		name    string
		between func(rig *receiptRig, r *holdermail.Reader)
	}{
		{"control: nothing between the claim and the answer", func(*receiptRig, *holdermail.Reader) {}},
		{"the listener reads the mailbox between them", func(_ *receiptRig, r *holdermail.Reader) { r.Reconnected(); synctest.Wait() }},
		{"the relay asks about the next message between them", func(rig *receiptRig, r *holdermail.Reader) {
			r.Judge(rig.Context(), sessionA, rig.held, rig.host.copies[1], 1)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rig, r := receiptRigOn(t, plain("m-1"), plain("m-2"))
				if len(rig.host.copies) != 2 {
					t.Fatalf("stored %q", rig.host.copies)
				}
				first := rig.host.copies[0]
				r.Judge(t.Context(), sessionA, rig.held, first, 1)
				itself := rig.a
				itself.Context = strings.Repeat("c", 64)
				rig.holds(itself)
				if rig.epochOf(itself) != rig.held {
					t.Fatalf("another epoch %+v", rig.epochOf(itself))
				}
				row.between(rig, r)
				done := r.Done(t.Context(), sessionA, rig.held, first, rig.host.places[first])
				rig.read(itself)
				again := false
				for _, c := range rig.copies {
					again = again || c.Copy == first
				}
				if !done || rig.receipts != 1 || again {
					t.Errorf("Done says %t, receipts sent %d, the client reads the first message again: %t", done, rig.receipts, again)
				}
			})
		})
	}
}

func TestAReceiptRepeatedJustBeforeTheAgeEndsGoesOut(t *testing.T) {
	for _, left := range []time.Duration{5 * time.Minute, 15 * time.Second} {
		t.Run(left.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rig, r := receiptRigOn(t, plain("m-1"))
				first := rig.host.copies[0]
				for range 71 {
					rig.world.Pass(time.Hour)
					rig.world.Seen(sessionA, "p")
				}
				rig.world.Pass(time.Hour - left - 30*time.Second)
				rig.world.Seen(sessionA, "p")
				r.Judge(t.Context(), sessionA, rig.held, first, 1)
				rig.down = true
				if r.Done(t.Context(), sessionA, rig.held, first, rig.host.places[first]) {
					t.Fatal("a receipt without an answer counts as sent")
				}
				rig.down = false
				rig.world.Pass(30 * time.Second)
				r.Done(t.Context(), sessionA, rig.held, first, rig.host.places[first])
				rig.world.Pass(left + time.Minute)
				rig.world.Seen(sessionA, "p")
				if err := rig.engine.Pass(t.Context()); err != nil {
					t.Fatal(err)
				}
				if len(notices(rig.scene)) != 0 || rig.receipts != 1 {
					t.Errorf("with %s left at the repeat: the sender has %d notices, receipts sent %d", left, len(notices(rig.scene)), rig.receipts)
				}
			})
		})
	}
}
