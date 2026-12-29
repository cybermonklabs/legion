package nativeclient_test

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

type owedStep struct {
	what byte
	gap  time.Duration
}

func owedName(steps []owedStep) string {
	var b strings.Builder
	for _, s := range steps {
		fmt.Fprintf(&b, "%c+%s ", s.what, s.gap)
	}
	return strings.TrimSpace(b.String())
}

// owedPlay: L leases lost, T another session takes, G it frees, S F claim softly or by force, R H release or hand back,
// 1 2 the host is done with that message, B the connection breaks, P a push. X the next claim's answer is lost, Y the
// V the project turns private or public, Q the next claim or look is lost on its way, K the next page and D the next
// claim's or look's answer comes 3 s late, A a gap in the mail with a push, N the host puts off all that it has, M 13
// minutes pass.
// next receipt reaches the service 3 s late, Z the next look takes 2 s, W the next release's answer is lost.
func owedPlay(t *testing.T, steps []owedStep, show bool) (bad []string, faults int) {
	r := newRig(t, reviewer)
	r.host.answers = hiKeeps
	r.svc.store(reviewer, "one")
	r.svc.store(reviewer, "two")
	var mu sync.Mutex
	armed, effective, private := map[byte]int{}, []time.Time{}, false
	forbidden := func(verb string) []byte {
		switch verb {
		case native.RoleCallVerbClaim:
			return claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalNotAllowed})
		case native.RoleCallVerbRead:
			return leaseAnswer(native.RoleLeaseRead{Result: native.LeaseResultNotAllowed})
		case native.RoleCallVerbCatchup:
			return catchupAnswer(native.RoleCatchupAnswer{Result: native.RoleCatchupResultNotAllowed})
		}
		return nil
	}
	r.svc.treat = func(q request, _ int) *treatment {
		mu.Lock()
		defer mu.Unlock()
		use := func(k byte) bool {
			if armed[k] > 0 {
				armed[k]--
				return true
			}
			return false
		}
		l := r.svc.leases[reviewer]
		who := q.Verb == native.RoleCallVerbClaim || q.Verb == native.RoleCallVerbRead
		if who && use('Q') {
			return &treatment{loseRequest: true}
		}
		if raw := forbidden(q.Verb); raw != nil && private {
			switch {
			case who && use('D') || !who && use('K'):
				return &treatment{delay: 3 * time.Second, answer: raw}
			case q.Verb == native.RoleCallVerbClaim && use('X'):
				return &treatment{loseAnswer: true, answer: raw}
			}
			return &treatment{answer: raw}
		}
		if who && use('D') || q.Verb == native.RoleCallVerbCatchup && use('K') {
			return &treatment{delay: 3 * time.Second, answer: r.svc.serve(q)}
		}
		switch q.Verb {
		case native.RoleCallVerbRelease:
			if l != nil && !l.free && l.session == mySession && l.epoch == q.Epoch {
				effective = append(effective, time.Now())
			}
			if use('W') {
				return &treatment{loseAnswer: true}
			}
		case native.RoleCallVerbClaim:
			if use('X') {
				return &treatment{loseAnswer: true}
			}
		case native.RoleCallVerbReceipt:
			if use('Y') {
				return &treatment{delay: 3 * time.Second}
			}
		case native.RoleCallVerbRead:
			if use('Z') {
				return &treatment{delay: 2 * time.Second}
			}
		}
		return nil
	}
	r.start(t)
	from := time.Now()
	after(2 * time.Second)
	handled, others, wants := map[string]time.Time{}, false, true
	done := func(text string) {
		for _, g := range r.host.open(reviewer) {
			if g.Text == text {
				if handled[text].IsZero() {
					handled[text] = time.Now()
				}
				r.host.answer(g, nativeclient.Handled)
			}
		}
	}
	for _, s := range steps {
		switch s.what {
		case 'L':
			r.svc.with(func() { delete(r.svc.leases, reviewer) })
		case 'T':
			others = true
			r.svc.take(reviewer)
		case 'G':
			r.svc.with(func() {
				if l := r.svc.leases[reviewer]; l != nil && l.session != mySession {
					l.free = true
				}
			})
		case 'S', 'F':
			wants = true
			_ = r.Claim(reviewer, s.what == 'F')
		case 'R':
			wants = false
			r.Release(reviewer)
		case 'H':
			wants = false
			r.HandBack(reviewer)
		case '1':
			done("one")
		case '2':
			done("two")
		case 'B':
			faults++
			r.svc.lose(nil)
		case 'P':
			r.svc.push(reviewer)
		case 'V':
			mu.Lock()
			private = !private
			mu.Unlock()
		case 'A':
			r.svc.with(func() { r.svc.gaps[reviewer] = time.Now().Truncate(time.Millisecond) })
			r.svc.push(reviewer)
		case 'N':
			for _, g := range r.host.open(reviewer) {
				r.host.answer(g, nativeclient.NotNow)
			}
		case 'M':
			after(13 * time.Minute)
		default:
			faults++
			mu.Lock()
			armed[s.what]++
			mu.Unlock()
		}
		if s.gap > 0 {
			after(s.gap)
		}
	}
	after(3 * time.Minute)
	mu.Lock()
	private = false
	mu.Unlock()
	reads := len(r.svc.sent(native.RoleCallVerbCatchup, reviewer))
	after(10 * time.Minute)
	if n := len(r.svc.sent(native.RoleCallVerbCatchup, reviewer)) - reads; n > 12 {
		bad = append(bad, fmt.Sprintf("%d reads of the mail in ten quiet minutes", n/50*50))
	}
	r.host.mu.Lock()
	r.host.answers = func(*given) *nativeclient.Answer { return &nativeclient.Handled }
	r.host.mu.Unlock()
	done("one")
	done("two")
	after(15 * time.Minute)
	l := r.svc.leaseOf(reviewer)
	ours := hiHolds(l)
	note := func(s string) { bad = append(bad, s) }
	if !wants && ours {
		note("the host gave the role up, and the session still holds it")
	}
	if wants && !ours && !others {
		heard := r.host.heard(reviewer)
		if n := len(heard); n == 0 || heard[n-1] == nativeclient.WordHeld {
			note("the host wants the role and takes it for held, and nobody holds it")
		} else {
			note("INFO the role is with nobody, and the host heard " + string(heard[n-1]))
		}
	}
	left := map[string]bool{}
	r.svc.with(func() {
		for _, m := range r.svc.mail[reviewer] {
			for _, g := range r.host.items {
				if g.Item.Copy != nil && g.Item.Copy.ID == m.copy.Copy {
					left[g.Text] = true
				}
			}
		}
	})
	mu.Lock()
	defer mu.Unlock()
	for text, at := range handled {
		if others {
			continue
		}
		var first time.Time
		before, later := false, false
		for _, g := range r.host.of(reviewer) {
			if g.Text != text {
				continue
			}
			if first.IsZero() {
				first = g.At
			}
			if g.At.After(at) {
				later = true
			}
		}
		releasedOwing := false
		for _, e := range effective {
			before = before || e.After(first) && !e.After(at)
			releasedOwing = releasedOwing || e.After(at)
		}
		if before {
			continue
		}
		if later {
			note("a handled message comes to the host again")
		}
		if left[text] && ours {
			note("a handled message stays in the mailbox of a role that the session holds")
		}
		if left[text] && releasedOwing {
			note("the role is released, and a handled message is not confirmed")
		}
	}
	quiet, end := 0, time.Now()
	for _, q := range r.svc.requests {
		if q.Role == reviewer && end.Sub(q.At) < 10*time.Minute {
			quiet++
		}
	}
	if quiet > 25 {
		note(fmt.Sprintf("%d role calls in the last ten minutes", quiet/10*10))
	}
	if show {
		t.Logf("SHOW %s: bad %q, lease ours %t, left %v | %s", owedName(steps), bad, ours, left, hiTrace(r, reviewer, from.Add(-time.Second)))
	}
	return bad, faults
}

func TestHiOwed(t *testing.T) {
	gaps := []time.Duration{0, 60 * time.Millisecond, 110 * time.Millisecond, 700 * time.Millisecond, 3 * time.Second, 6 * time.Second, 95 * time.Second}
	if show := os.Getenv("OWED"); show != "" {
		var steps []owedStep
		for _, f := range strings.Fields(show) {
			d, _ := time.ParseDuration(f[2:])
			steps = append(steps, owedStep{f[0], d})
		}
		hi(t, func(t *testing.T) { owedPlay(t, steps, true) })
		return
	}
	n, _ := strconv.Atoi(cmp.Or(os.Getenv("RUNS"), "3000"))
	if n == 0 {
		t.Skip()
	}
	seed, _ := strconv.Atoi(os.Getenv("SEED"))
	alphabet := os.Getenv("OWEDSET")
	if alphabet == "" {
		alphabet = "LLSFRRH1122BPPXXYZWTG"
	}
	var mu sync.Mutex
	kinds, first := map[string]int{}, map[string]string{}
	t.Run("x", func(t *testing.T) {
		for i := range n {
			t.Run("y", func(t *testing.T) {
				t.Parallel()
				rnd := rand.New(rand.NewPCG(uint64(seed), uint64(i)))
				steps := make([]owedStep, 3+rnd.IntN(6))
				for k := range steps {
					steps[k] = owedStep{alphabet[rnd.IntN(len(alphabet))], gaps[rnd.IntN(len(gaps))]}
				}
				var bad []string
				faults := 0
				synctest.Test(t, func(t *testing.T) { bad, faults = owedPlay(t, steps, false) })
				mu.Lock()
				defer mu.Unlock()
				for _, b := range bad {
					k := fmt.Sprintf("%d faults: %s", faults, b)
					kinds[k]++
					if name := owedName(steps); first[k] == "" || len(name) < len(first[k]) {
						first[k] = name
					}
				}
			})
		}
	})
	all := make([]string, 0, len(kinds))
	for k := range kinds {
		all = append(all, k)
	}
	sort.Strings(all)
	fmt.Println("OWED", n, "plays")
	for _, k := range all {
		fmt.Printf("OWED %d x %s <= %s\n", kinds[k], k, first[k])
	}
}
