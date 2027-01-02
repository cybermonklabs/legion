package nativeclient_test

import (
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

func receiptsAre(t testing.TB, r *rig, role nativeclient.Role, want ...string) {
	t.Helper()
	if got := readingEnds(r, native.RoleCallVerbReceipt, role); !slices.Equal(got, want) {
		t.Errorf("the receipts were for %q, want %q", got, want)
	}
}

func receiptHolder(t testing.TB, r *rig, role nativeclient.Role, want string) {
	t.Helper()
	r.host.mu.Lock()
	defer r.host.mu.Unlock()
	for _, w := range r.host.words {
		if w.Role == role && w.Kind == nativeclient.WordLost {
			if w.Holder == nil || w.Holder.Session != want {
				t.Errorf("the host was told of the holder %+v, want %s", w.Holder, want)
			}
			return
		}
	}
	t.Error("the host was not told that the role is lost")
}

func receiptCallsOf(r *rig, from time.Time, epoch uint64) (all []request) {
	r.svc.with(func() {
		for _, q := range r.svc.requests {
			if q.Epoch == epoch && q.At.After(from) {
				all = append(all, q)
			}
		}
	})
	return all
}

func receiptFree(r *rig, role nativeclient.Role) {
	r.svc.with(func() {
		if l := r.svc.leases[role]; l != nil {
			l.free = true
		}
	})
}

func TestCase_C1(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		record := map[string]bool{}
		var shown []string
		r.host.answers = func(g *given) *nativeclient.Answer {
			if record[g.Text] {
				return &nativeclient.Handled
			}
			record[g.Text] = true
			shown = append(shown, g.Text)
			return nil
		}
		one := r.svc.store(reviewer, "one")
		r.start(t)
		after(30 * time.Second)
		wantTexts(t, r, reviewer, "one")
		receiptsAre(t, r, reviewer)

		readingRestart(t, r)
		after(2 * time.Second)
		wantTexts(t, r, reviewer, "one", "one")
		if want := []string{"one"}; !slices.Equal(shown, want) {
			t.Errorf("the agent saw %q, want %q", shown, want)
		}
		receiptsAre(t, r, reviewer, one)
		readingUnread(t, r, reviewer, 0)
	})
}

func TestCase_C2(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		one := r.svc.store(reviewer, "one")
		r.svc.treat = func(q request, n int) *treatment {
			return &treatment{loseAnswer: q.Verb == native.RoleCallVerbReceipt && n == 1}
		}
		r.start(t)
		r.svc.pushEachMinute(t.Context(), reviewer)
		after(10 * time.Minute)
		receiptsAre(t, r, reviewer, one, one)
		if got := r.svc.sent(native.RoleCallVerbReceipt, reviewer); len(got) == 2 {
			if got[0].Body != got[1].Body {
				t.Errorf("the second receipt says %s, want the same as the first, %s", got[1].Body, got[0].Body)
			}
			if waited := got[1].At.Sub(got[0].At); waited < 5*time.Second || waited > 6250*time.Millisecond {
				t.Errorf("the receipt went again after %s, want 5s to 6.25s", waited)
			}
		}
		wantTexts(t, r, reviewer, "one")
	})
}

func TestCase_C3(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		var ids []string
		for _, text := range readingTexts(1, 5) {
			ids = append(ids, r.svc.store(reviewer, text))
		}
		lost := true
		r.svc.treat = func(q request, _ int) *treatment {
			return &treatment{loseRequest: q.Verb == native.RoleCallVerbReceipt && q.Copy == ids[0] && lost}
		}
		r.start(t)
		r.svc.pushEachMinute(t.Context(), reviewer)
		after(2 * time.Second)
		wantTexts(t, r, reviewer, readingTexts(1, 5)...)
		readingUnread(t, r, reviewer, 1)
		after(10 * time.Minute)
		readingUnread(t, r, reviewer, 1)

		r.svc.with(func() { lost = false })
		after(7 * time.Minute)
		readingUnread(t, r, reviewer, 0)
		wantTexts(t, r, reviewer, readingTexts(1, 5)...)
	})
}

func TestCase_C4(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (*rig, []string) {
		r := newRig(t, reviewer)
		r.host.answers = nil
		var ids []string
		for _, text := range []string{"one", "two", "three"} {
			ids = append(ids, r.svc.store(reviewer, text))
		}
		r.start(t)
		after(2 * time.Second)
		wantTexts(t, r, reviewer, "one", "two", "three")
		r.svc.with(func() { delete(r.svc.leases, reviewer) })
		return r, ids
	}
	handleAll := func(r *rig) {
		for _, g := range r.host.open(reviewer) {
			r.host.answer(g, nativeclient.Handled)
		}
	}

	t.Run("held", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r, ids := setup(t)
			handleAll(r)
			after(time.Minute)
			claims := r.svc.sent(native.RoleCallVerbClaim, reviewer)
			if len(claims) != 2 || claims[1].claim.Mode != native.RoleClaimModeSoft {
				t.Fatalf("the claims were %+v, want one soft claim after the start's", claims)
			}
			epoch := r.svc.leaseOf(reviewer).epoch
			receiptsAre(t, r, reviewer, slices.Concat(ids, ids)...)
			for i, q := range r.svc.sent(native.RoleCallVerbReceipt, reviewer) {
				if renewed := i >= 3; (q.Epoch == epoch) != renewed || q.At.After(claims[1].At) != renewed {
					t.Errorf("receipt %d named epoch %d at %s, and the claim at %s brought %d", i, q.Epoch, q.At, claims[1].At, epoch)
				}
			}
			if last := readingLast(r, reviewer); last.After != 0 || last.Epoch != epoch {
				t.Errorf("the last read was after %d with epoch %d, want one from the start with %d", last.After, last.Epoch, epoch)
			}
			wantTexts(t, r, reviewer, "one", "two", "three")
			readingUnread(t, r, reviewer, 0)
		})
	})
	t.Run("refused", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r, ids := setup(t)
			r.svc.with(func() {
				r.svc.treat = func(q request, _ int) *treatment {
					if q.Verb == native.RoleCallVerbClaim && r.svc.leases[reviewer] == nil {
						r.svc.grant(reviewer, otherSession, "other")
					}
					return nil
				}
			})
			handleAll(r)
			after(time.Minute)
			wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
			receiptHolder(t, r, reviewer, otherSession)
			receiptsAre(t, r, reviewer, ids...)
			if n := len(r.svc.sent(native.RoleCallVerbClaim, reviewer)); n != 2 {
				t.Errorf("%d claims went out, want one after the start's", n)
			}

			receiptFree(r, reviewer)
			if err := r.Claim(reviewer, false); err != nil {
				t.Fatal(err)
			}
			after(time.Minute)
			receiptsAre(t, r, reviewer, ids...)
			wantTexts(t, r, reviewer, "one", "two", "three", "one", "two", "three")
			readingUnread(t, r, reviewer, 3)
		})
	})
}

func TestCase_C5(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = nil
		one := r.svc.store(reviewer, "one")
		r.svc.store(reviewer, "two")
		r.svc.store(reviewer, "three")
		r.start(t)
		after(2 * time.Second)
		wantTexts(t, r, reviewer, "one", "two", "three")
		epoch := r.svc.leaseOf(reviewer).epoch
		r.svc.take(reviewer)

		r.host.answer(r.host.nth(reviewer, 1), nativeclient.Handled)
		after(time.Second)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
		receiptHolder(t, r, reviewer, otherSession)

		told := time.Now()
		r.host.answer(r.host.nth(reviewer, 2), nativeclient.Handled)
		after(time.Second)
		r.host.answer(r.host.nth(reviewer, 3), nativeclient.Never)
		after(10 * time.Minute)
		if late := receiptCallsOf(r, told, epoch); len(late) != 0 {
			t.Errorf("the lost epoch still went out: %+v", late)
		}
		receiptsAre(t, r, reviewer, one)
		if n := len(r.svc.sent(native.RoleCallVerbClaim, reviewer)); n != 1 {
			t.Errorf("%d claims went out, want the start's alone", n)
		}
		readingUnread(t, r, reviewer, 3)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)

		r.svc.with(func() { r.svc.leases[reviewer].free = true })
		tenureClaim(t, r, reviewer, false)
		after(2 * time.Second)
		wantTexts(t, r, reviewer, "one", "two", "three", "one", "two", "three")
	})
}

func TestALossIsToldAgainWhereItNamesAnotherHolder(t *testing.T) {
	t.Parallel()
	const third = "01a2a80a-e8ad-7241-9081-1218b905ccc0"
	for _, gives := range []bool{false, true} {
		t.Run(fmt.Sprintf("the host has let it go %t", gives), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.start(t)
				after(10 * time.Second)
				r.svc.take(reviewer)
				after(100 * time.Second)
				lost := wordsOf(r, reviewer, nativeclient.WordLost)
				if len(lost) != 1 || lost[0].Holder == nil || lost[0].Holder.Session != otherSession {
					t.Fatalf("the host hears %+v, want the loss with its holder", lost)
				}
				if gives {
					r.Release(reviewer)
				}
				r.svc.with(func() { r.svc.grant(reviewer, third, "third") })
				after(6 * time.Minute)
				lost = wordsOf(r, reviewer, nativeclient.WordLost)
				switch {
				case gives && len(lost) != 1:
					t.Errorf("the host has let the role go and hears %+v", lost)
				case !gives && (len(lost) != 2 || lost[1].Holder == nil || lost[1].Holder.Session != third):
					t.Errorf("the host hears %+v, want the loss once more with the new holder", lost)
				}
			})
		})
	}
}

func TestCase_C6(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = nil
		r.svc.store(reviewer, "one")
		r.start(t)
		after(2 * time.Second)
		wantTexts(t, r, reviewer, "one")
		r.svc.with(func() { r.svc.grant(reviewer, mySession, "process-2") })

		r.host.answer(r.host.nth(reviewer, 1), nativeclient.Handled)
		after(time.Second)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordPending)
		if n := len(r.svc.sent(native.RoleCallVerbRead, reviewer)); n != 1 {
			t.Errorf("the library read the holder %d times, want once", n)
		}
		after(time.Minute)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordPending)
	})
}

func TestCase_C7(t *testing.T) {
	t.Parallel()
	const behind = 20
	setup := func(t *testing.T, handledByOther bool) (r *rig, ids []string) {
		r = newRig(t, reviewer)
		r.host.answers = nil
		r.svc.store(reviewer, "zero")
		r.start(t)
		after(2 * time.Second)
		r.host.answer(r.host.nth(reviewer, 1), nativeclient.NotNow)
		after(6 * time.Second)
		r.host.answer(r.host.nth(reviewer, 2), nativeclient.Handled)
		ids = append(ids, r.svc.store(reviewer, "one"), r.svc.store(reviewer, "two"))
		after(2 * time.Second)
		wantTexts(t, r, reviewer, "zero", "zero", "one", "two")

		r.svc.take(reviewer)
		after(100 * time.Second)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
		if handledByOther {
			r.svc.with(func() { r.svc.mail[reviewer] = r.svc.mail[reviewer][1:] })
		}
		for _, text := range readingTexts(1, behind) {
			ids = append(ids, r.svc.store(reviewer, text))
		}
		receiptFree(r, reviewer)
		if err := r.Claim(reviewer, false); err != nil {
			t.Fatal(err)
		}
		return r, ids
	}
	beside := func(t *testing.T, r *rig) {
		t.Helper()
		after(2 * time.Second)
		wantTexts(t, r, reviewer, append([]string{"zero", "zero", "one", "two"}, readingTexts(1, 14)...)...)
		if n := len(r.host.open(reviewer)); n != 16 {
			t.Errorf("%d messages are open, want 16 with the two of the old hold", n)
		}
		for _, g := range r.host.of(reviewer)[1:] {
			if g.Item.PutOffs != 1 {
				t.Errorf("%s carries %d, want 1 as before the loss", g.Text, g.Item.PutOffs)
			}
		}
	}
	putOff := func(r *rig, items iter.Seq2[int, *given]) {
		for _, g := range items {
			r.host.answer(g, nativeclient.NotNow)
		}
	}
	ends := func(t *testing.T, r *rig, from int, number uint64, want ...string) {
		t.Helper()
		hostAnswers(r, handles)
		at := time.Now()
		after(20 * time.Second)
		all := r.host.of(reviewer)
		again := all[min(from, len(all)):]
		var texts []string
		for _, g := range again {
			texts = append(texts, g.Text)
			if g.Item.PutOffs != number {
				t.Errorf("%s carries %d, want %d", g.Text, g.Item.PutOffs, number)
			}
			if g.At.Sub(at) < 5*time.Second {
				t.Errorf("%s came %s after the last \"not now\"", g.Text, g.At.Sub(at))
			}
		}
		if !slices.Equal(texts, want) {
			t.Errorf("after the \"not now\" the host got %q, want %q", texts, want)
		}
		epoch := r.svc.leaseOf(reviewer).epoch
		if !slices.ContainsFunc(receiptCallsOf(r, at.Add(-time.Nanosecond), epoch), func(q request) bool {
			return q.Verb == native.RoleCallVerbCatchup && q.After == 0
		}) {
			t.Error("no read from the start followed the \"not now\"")
		}
		readingUnread(t, r, reviewer, 0)
	}

	t.Run("both handled", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r, ids := setup(t, false)
			beside(t, r)
			at := time.Now().Add(-time.Nanosecond)
			hostAnswers(r, handles)
			for _, g := range r.host.open(reviewer) {
				r.host.answer(g, nativeclient.Handled)
			}
			after(10 * time.Second)
			var confirmed []string
			for _, q := range receiptCallsOf(r, at, r.svc.leaseOf(reviewer).epoch) {
				if q.Verb == native.RoleCallVerbReceipt {
					confirmed = append(confirmed, q.Copy)
				}
			}
			slices.Sort(confirmed)
			if !slices.Equal(confirmed, ids) {
				t.Errorf("the receipts with the new epoch were for %q, want each once: %q", confirmed, ids)
			}
			wantTexts(t, r, reviewer, append([]string{"zero", "zero", "one", "two"}, readingTexts(1, behind)...)...)
			readingUnread(t, r, reviewer, 0)
		})
	})
	t.Run("the first is put off", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r, _ := setup(t, false)
			beside(t, r)
			putOff(r, slices.Backward(r.host.open(reviewer)))
			ends(t, r, 18, 17, append([]string{"one", "two"}, readingTexts(1, behind)...)...)
		})
	})
	t.Run("the first is put off and another session has handled it", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r, _ := setup(t, true)
			beside(t, r)
			putOff(r, slices.All(r.host.open(reviewer)))
			ends(t, r, 18, 17, append([]string{"two"}, readingTexts(1, behind)...)...)
		})
	})
	t.Run("the first is put off during the first read of the new hold", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r, _ := setup(t, false)
			after(150 * time.Millisecond)
			if held, last := r.svc.leaseOf(reviewer).epoch, readingLast(r, reviewer); last.Epoch != held {
				t.Fatalf("the last read names epoch %d, want one under way for %d", last.Epoch, held)
			}
			wantTexts(t, r, reviewer, "zero", "zero", "one", "two")
			putOff(r, slices.Backward(r.host.open(reviewer)))
			ends(t, r, 4, 3, append([]string{"one", "two"}, readingTexts(1, behind)...)...)
		})
	})
}

func TestCase_C8(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (r *rig, broken string, answers func()) {
		r = newRig(t, reviewer)
		broken = r.svc.storeCopy(reviewer, `{"format":1}`, readingOrigin, true)
		lost := true
		r.svc.treat = func(q request, _ int) *treatment {
			return &treatment{loseRequest: q.Verb == native.RoleCallVerbRefuse && lost}
		}
		r.start(t)
		after(2 * time.Second)
		if got, want := readingEnds(r, native.RoleCallVerbRefuse, reviewer), []string{broken}; !slices.Equal(got, want) {
			t.Fatalf("the refusals were for %q, want %q", got, want)
		}
		return r, broken, func() { r.svc.with(func() { lost = false }) }
	}
	counted := func(t *testing.T, r *rig, broken string, want int) {
		t.Helper()
		n := 0
		for _, line := range logOf(t, r, reviewer) {
			if line.Copy == broken {
				n++
			}
		}
		if n != want {
			t.Errorf("the log counts the refusal %d times, want %d", n, want)
		}
	}

	t.Run("the connection breaks", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r, broken, answers := setup(t)
			before := len(r.svc.sent(native.RoleCallVerbRefuse, reviewer))
			pushReconnect(r)
			up := time.Now()
			after(time.Second)
			refusals := r.svc.sent(native.RoleCallVerbRefuse, reviewer)
			if len(refusals) != before+1 || refusals[before].At.Sub(up) > 100*time.Millisecond {
				t.Errorf("the refusals were %+v, want one more at once on the new connection", refusals)
			}
			answers()
			after(13 * time.Second)
			readingUnread(t, r, reviewer, 0)
			ended := len(r.svc.sent(native.RoleCallVerbRefuse, reviewer))
			after(10 * time.Minute)
			if n := len(r.svc.sent(native.RoleCallVerbRefuse, reviewer)); n != ended {
				t.Errorf("%d refusals went out after the answer", n-ended)
			}
			counted(t, r, broken, 1)
			wantTexts(t, r, reviewer, "unreadable")
		})
	})
	t.Run("the role is lost", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r, broken, answers := setup(t)
			epoch := r.svc.leaseOf(reviewer).epoch
			r.svc.take(reviewer)
			after(100 * time.Second)
			wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
			answers()
			lost := time.Now()
			after(10 * time.Minute)
			if late := receiptCallsOf(r, lost, epoch); len(late) != 0 {
				t.Errorf("the lost epoch still went out: %+v", late)
			}
			readingUnread(t, r, reviewer, 1)

			receiptFree(r, reviewer)
			claimed := time.Now().Add(-time.Nanosecond)
			if err := r.Claim(reviewer, false); err != nil {
				t.Fatal(err)
			}
			after(2 * time.Second)
			var refused []string
			for _, q := range receiptCallsOf(r, claimed, r.svc.leaseOf(reviewer).epoch) {
				if q.Verb == native.RoleCallVerbRefuse {
					refused = append(refused, q.Copy)
				}
			}
			if want := []string{broken}; !slices.Equal(refused, want) {
				t.Errorf("the new hold refused %q, want %q", refused, want)
			}
			counted(t, r, broken, 2)
			readingUnread(t, r, reviewer, 0)
			wantTexts(t, r, reviewer, "unreadable", "unreadable")
		})
	})
}

func TestCase_C8_TheHostsOwnRefusal(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (*rig, func()) {
		r := newRig(t, reviewer)
		r.host.answers = func(*given) *nativeclient.Answer { return &nativeclient.Never }
		lost := true
		r.svc.treat = func(q request, _ int) *treatment {
			return &treatment{loseRequest: q.Verb == native.RoleCallVerbRefuse && lost}
		}
		r.svc.store(reviewer, "one")
		r.start(t)
		after(2 * time.Second)
		return r, func() { r.svc.with(func() { lost = false }) }
	}
	t.Run("the connection breaks", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r, answers := setup(t)
			before := len(r.svc.sent(native.RoleCallVerbRefuse, reviewer))
			pushReconnect(r)
			up := time.Now()
			after(time.Second)
			refusals := r.svc.sent(native.RoleCallVerbRefuse, reviewer)
			if len(refusals) != before+1 || refusals[before].At.Sub(up) > 100*time.Millisecond {
				t.Errorf("the refusals were %+v, want one more at once on the new connection", refusals)
			}
			answers()
			after(10 * time.Minute)
			readingUnread(t, r, reviewer, 0)
			wantTexts(t, r, reviewer, "one")
		})
	})
	t.Run("the role is lost", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r, answers := setup(t)
			epoch := r.svc.leaseOf(reviewer).epoch
			r.svc.take(reviewer)
			after(100 * time.Second)
			wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
			answers()
			lost := time.Now()
			receiptFree(r, reviewer)
			tenureClaim(t, r, reviewer, false)
			after(time.Minute)
			if late := receiptCallsOf(r, lost, epoch); len(late) != 0 {
				t.Errorf("the lost epoch still went out: %+v", late)
			}
			wantTexts(t, r, reviewer, "one", "one")
			readingUnread(t, r, reviewer, 0)
		})
	})
}

func TestCase_R15_TheWordsOfARefusal(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		answer nativeclient.Answer
		want   native.DeadLetterReason
	}{
		"a message": {nativeclient.Never, native.DeadLetterReason{Kind: "host_refused"}},
		"an instruction that the host may not run": {nativeclient.NeverRun(native.AgentInputRefusal{Case: native.AgentInputRefusalOtherSession}), native.DeadLetterReason{Kind: "agent_input_refused", Case: "other_session"}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.host.answers = func(*given) *nativeclient.Answer { return &run.answer }
				r.svc.store(reviewer, "one")
				r.start(t)
				after(time.Second)
				refusals := r.svc.sent(native.RoleCallVerbRefuse, reviewer)
				if len(refusals) != 1 || refusals[0].refuse.Reason != run.want {
					t.Fatalf("the refusals are %+v, want one for %+v", refusals, run.want)
				}
				if n := r.svc.unread(reviewer); n != 0 {
					t.Errorf("%d messages are still unread", n)
				}
			})
		})
	}
}

func TestCase_C9(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, role nativeclient.Role, lose func(*rig), word nativeclient.WordKind) {
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t, role)
			r.host.answers = nil
			r.svc.store(role, "one")
			r.svc.store(role, "two")
			r.svc.pushEachMinute(t.Context(), role)
			r.start(t)
			after(2 * time.Second)
			wantTexts(t, r, role, "one", "two")

			lose(r)
			after(100 * time.Second)
			wantHeard(t, r, role, nativeclient.WordHeld, word)
			if n := len(r.host.open(role)); n != 2 {
				t.Errorf("%d calls are open at the word, want 2", n)
			}
			for _, g := range slices.Backward(r.host.open(role)) {
				r.host.answer(g, nativeclient.NotNow)
			}
			after(10 * time.Minute)
			wantTexts(t, r, role, "one", "two")
			wantHeard(t, r, role, nativeclient.WordHeld, word)
			receiptsAre(t, r, role)
			readingUnread(t, r, role, 2)
		})
	}
	t.Run("to another session", func(t *testing.T) {
		run(t, reviewer, func(r *rig) { r.svc.take(reviewer) }, nativeclient.WordLost)
	})
	t.Run("a project was taken away", func(t *testing.T) {
		run(t, planner, func(r *rig) { r.SetRights(rights("narrow")) }, nativeclient.WordNotAllowed)
	})
}

func TestCase_C10(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		h := newNumberedHost(r)
		r.svc.store(reviewer, "one")
		r.svc.store(reviewer, "two")
		r.start(t)
		after(2 * time.Second)
		wantTexts(t, r, reviewer, "one", "two")

		r.svc.take(reviewer)
		after(100 * time.Second)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
		if n := len(r.host.open(reviewer)); n != 0 || h.lastNumber != 2 {
			t.Errorf("%d calls are open and the host was given back %d, want none and 2", n, h.lastNumber)
		}
		r.svc.with(func() { r.svc.mail[reviewer] = nil })
		receiptFree(r, reviewer)
		r.Release(reviewer)
		after(time.Second)
		if err := r.Claim(reviewer, false); err != nil {
			t.Fatal(err)
		}
		after(time.Second)

		r.svc.store(reviewer, "three")
		after(time.Second)
		wantTexts(t, r, reviewer, "one", "two", "three")
		if got := h.numbers(2); !slices.Equal(got, []uint64{2}) {
			t.Errorf("the message after the new claim carries %d, want 2", got)
		}
		h.step()
		h.wants(t, "three")
		after(time.Second)
		readingUnread(t, r, reviewer, 0)
	})
}

func TestTheNumberOutlivesNewRightsAndANewConnection(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = nil
		numbers := func() (all []uint64) {
			for _, g := range r.host.of(reviewer) {
				all = append(all, g.Item.PutOffs)
			}
			return all
		}
		failed := false
		r.host.fails = func(*given) error {
			if failed {
				return nil
			}
			failed = true
			return errors.New("the host cannot take it now")
		}
		r.svc.store(reviewer, "one")
		r.start(t)
		after(12 * time.Second)
		for _, change := range []func(){func() { r.SetRights(rights("other")) }, func() { pushReconnect(r) }} {
			r.host.answer(r.host.open(reviewer)[0], nativeclient.NotNow)
			change()
			after(12 * time.Second)
		}
		if got, want := numbers(), []uint64{0, 1, 2, 3}; !slices.Equal(got, want) {
			t.Errorf("the calls carry %v, want %v: a call that failed counts, and neither new rights nor a new connection begin anew", got, want)
		}
	})
}

func TestAnAnswerToAnEarlierCallChangesNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = func(*given) *nativeclient.Answer { return nil }
		r.svc.store(reviewer, "one")
		r.start(t)
		after(time.Second)
		first := r.host.of(reviewer)[0]
		first.answer(nativeclient.NotNow)
		after(6 * time.Second)
		if n := len(r.host.of(reviewer)); n != 2 {
			t.Fatalf("the host got the message %d times, want it again after the pause", n)
		}
		first.answer(nativeclient.Handled)
		after(time.Second)
		if n := len(r.svc.sent(native.RoleCallVerbReceipt, reviewer)); n != 0 {
			t.Errorf("%d receipts went out on a second answer to the first call, while the second call is open", n)
		}
	})
}

func TestCase_G4(t *testing.T) {
	t.Parallel()
	for _, breaks := range []bool{false, true} {
		t.Run(fmt.Sprintf("the connection breaks %t", breaks), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				toAGap := func(a nativeclient.Answer) {
					hostAnswers(r, func(g *given) *nativeclient.Answer {
						if g.Item.Copy != nil {
							return new(nativeclient.Handled)
						}
						return &a
					})
				}
				gaps := func() (all []*given) {
					return slices.DeleteFunc(r.host.of(reviewer), func(g *given) bool { return g.Item.Copy != nil })
				}
				toAGap(nativeclient.Never)
				r.svc.with(func() { r.svc.gaps[reviewer] = time.Now().Add(-time.Hour) })
				r.svc.store(reviewer, "behind the gap")
				r.start(t)
				after(7 * time.Second)
				if all := gaps(); len(all) != 2 || all[1].Item.PutOffs != 1 {
					t.Fatalf("the gap was given as %+v, want it a second time with one put off", all)
				}
				if lines := r.logs.lines("ERROR"); len(lines) != 1 {
					t.Errorf("the errors are %q, want one for the gap", lines)
				}
				if breaks {
					pushReconnect(r)
				}
				after(10 * time.Minute)
				lines := r.logs.lines("ERROR")
				if len(lines) != 2 || !strings.Contains(lines[0], `"gap"`) || !strings.Contains(lines[1], "stands still") {
					t.Errorf("the errors of ten minutes are %q, want one for the gap and one after two minutes", lines)
				}
				refused := len(gaps())
				if n := len(r.host.of(reviewer)) - refused; n != 0 {
					t.Errorf("the host got %d messages while it had not saved the gap before them", n)
				}
				toAGap(nativeclient.Handled)
				after(time.Minute)
				all := gaps()
				if len(all) != refused+1 {
					t.Fatalf("the gap was given %d times after its last refusal, want once and none after it was saved", len(all)-refused)
				}
				last := r.host.of(reviewer)[refused+1:]
				if len(last) != 1 || last[0].Text != "behind the gap" {
					t.Fatalf("after the gap the host got %+v, want the one message behind it", last)
				}
				pushWithin(t, "the message comes after the gap is saved", last[0].At.Sub(all[refused].At), 0, lag)
			})
		})
	}
}

func TestCase_G4_TheRoleIsLostSince(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		hostAnswers(r, func(g *given) *nativeclient.Answer {
			if g.Item.Copy != nil {
				return nil
			}
			return &nativeclient.Never
		})
		r.svc.store(reviewer, "one")
		r.start(t)
		after(20 * time.Second)
		r.svc.with(func() { r.svc.gaps[reviewer] = time.Now().Truncate(time.Millisecond) })
		r.svc.push(reviewer)
		after(2 * time.Second)
		r.svc.take(reviewer)
		pushRaw(r, reviewer.Name, r.svc.leaseOf(reviewer).epoch-1)
		after(5 * time.Minute)
		if lines := r.logs.lines("ERROR"); len(lines) != 1 || !strings.Contains(lines[0], `"gap"`) {
			t.Errorf("the errors are %q, want one for the refused gap: the host only takes long for a message, and nothing waits behind the gap", lines)
		}
		if lines := r.logs.lines("INFO"); !slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, "stands still") }) {
			t.Errorf("the lines are %q, want one that the role waits for the host", lines)
		}
	})
}

func TestCase_C5_TheConnectionIsDown(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = nil
		r.svc.store(reviewer, "one")
		r.svc.store(reviewer, "two")
		r.start(t)
		after(2 * time.Second)
		r.svc.treat = func(q request, _ int) *treatment {
			if q.Verb == native.RoleCallVerbRead {
				return &treatment{loseRequest: true}
			}
			return nil
		}
		r.svc.take(reviewer)
		r.host.answer(r.host.nth(reviewer, 1), nativeclient.Handled)
		after(time.Second)
		r.svc.lose(errors.New("the server is not there"))
		after(5 * time.Second)
		wantHeard(t, r, reviewer, nativeclient.WordHeld, nativeclient.WordLost)
	})
}

func TestCase_C5_TheHolderIsNotKnown(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = nil
		r.svc.treat = func(q request, _ int) *treatment {
			return &treatment{loseRequest: q.Verb == native.RoleCallVerbRead}
		}
		r.svc.store(reviewer, "one")
		r.start(t)
		after(time.Second)
		r.svc.take(reviewer)
		asked := time.Now()
		r.host.answer(r.host.nth(reviewer, 1), nativeclient.Handled)
		after(20 * time.Second)
		lost := wordsOf(r, reviewer, nativeclient.WordLost)
		if len(lost) != 1 || lost[0].Holder != nil {
			t.Fatalf("the host hears %+v, want one loss without a holder, since nobody could name one", lost)
		}
		pushWithin(t, "the word comes after the superseded", lost[0].At.Sub(asked), 5*time.Second, 5*time.Second+4*lag)
	})
}

func TestAReceiptWaitsFiveSecondsAfterAnAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = func(*given) *nativeclient.Answer { return nil }
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbReceipt && n == 2 {
				return &treatment{loseRequest: true}
			}
			return nil
		}
		r.svc.store(reviewer, "one")
		r.start(t)
		after(3 * time.Second)
		r.svc.with(func() { delete(r.svc.leases, reviewer) })
		r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
		after(30 * time.Second)
		sent := r.svc.sent(native.RoleCallVerbReceipt, reviewer)
		if len(sent) != 3 {
			t.Fatalf("%d receipts go out, want one under the lost lease and two under the next", len(sent))
		}
		pushWithin(t, "the receipt goes again", sent[2].At.Sub(sent[1].At), 5*time.Second, 6250*time.Millisecond)
	})
}

func TestALossWithoutAHolderDropsNothingThatIsOwed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.host.answers = func(*given) *nativeclient.Answer { return nil }
		r.svc.store(reviewer, "one")
		r.start(t)
		after(3 * time.Second)
		r.svc.with(func() {
			r.svc.treat = func(q request, _ int) *treatment {
				switch q.Verb {
				case native.RoleCallVerbCatchup:
					return &treatment{answer: catchupAnswer(native.RoleCatchupAnswer{Result: native.RoleCatchupResultSuperseded})}
				case native.RoleCallVerbReceipt:
					return &treatment{loseRequest: true}
				}
				return nil
			}
			delete(r.svc.leases, reviewer)
		})
		r.host.answer(r.host.open(reviewer)[0], nativeclient.Handled)
		pushRaw(r, reviewer.Name, 1001)
		after(time.Second)
		if lost := wordsOf(r, reviewer, nativeclient.WordLost); len(lost) != 1 || lost[0].Holder != nil {
			t.Fatalf("the host hears %+v, want one loss without a holder", lost)
		}
		r.svc.with(func() { r.svc.treat = nil })
		tenureClaim(t, r, reviewer, false)
		after(time.Minute)
		wantTexts(t, r, reviewer, "one")
		if n := r.svc.unread(reviewer); n != 0 {
			t.Errorf("%d messages that the host has handled are not confirmed", n)
		}
	})
}
