package modelpace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
)

type clock struct {
	now time.Time
}

func (c *clock) Now() time.Time { return c.now }

func (c *clock) Sleep(_ context.Context, d time.Duration) error {
	c.now = c.now.Add(d)
	return nil
}

func newClock() *clock {
	return &clock{now: time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)}
}

func (c *clock) config(quotas map[string]int) Config {
	return Config{Quotas: quotas, Now: c.Now, Sleep: c.Sleep}
}

const (
	sharedDeployment = "shared-deployment"
	quota            = 6000
	ceiling          = 4800
	callTokens       = 300
	span             = 10 * time.Minute
)

const (
	callerHeader = "X-Test-Caller"
	atHeader     = "X-Test-At"
)

func drive(t *testing.T, c *clock, stand *modeltest.Model, deployment string, callers ...*Caller) {
	t.Helper()
	start := c.now
	end := start.Add(span)
	next := make([]time.Time, len(callers))
	for i := range next {
		next[i] = start
	}
	words := strings.Repeat("w", callTokens*4)
	for {
		i := slices.IndexFunc(next, func(at time.Time) bool { return !at.IsZero() })
		if i < 0 {
			return
		}
		for j := range next {
			if !next[j].IsZero() && next[j].Before(next[i]) {
				i = j
			}
		}
		c.now = next[i]
		if _, err := callers[i].Reserve(t.Context(), 0, callTokens); err != nil {
			t.Fatalf("caller %d at %s: Reserve: %v", i, c.now.Sub(start), err)
		}
		at := c.now
		if !at.Before(end) {
			next[i] = time.Time{}
			continue
		}
		call(t, stand, deployment, i, at, words)
		next[i] = at
	}
}

func call(t *testing.T, stand *modeltest.Model, deployment string, caller int, at time.Time, words string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"model":    deployment,
		"messages": []any{map[string]any{"role": "user", "content": words}},
	})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, stand.URL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set(callerHeader, fmt.Sprint(caller))
	request.Header.Set(atHeader, at.Format(time.RFC3339Nano))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("the stand-in answered %d", response.StatusCode)
	}
}

func overspends(t *testing.T, stand *modeltest.Model, deployment string, callers int) []string {
	t.Helper()
	minutes := int(span / time.Minute)
	spent := make([]int, callers)
	total := 0
	for _, request := range stand.Requests() {
		if request.Model != deployment {
			t.Fatalf("a call named %q, want the one deployment %q", request.Model, deployment)
		}
		var caller int
		if _, err := fmt.Sscan(request.Header.Get(callerHeader), &caller); err != nil {
			t.Fatalf("a call with no caller: %v", err)
		}
		tokens := utf8.RuneCountInString(request.Text) / 4
		spent[caller] += tokens
		total += tokens
	}
	var broken []string
	if allowed := quota * (minutes + 1); total > allowed {
		broken = append(broken, fmt.Sprintf("the callers spent %d tokens of %s in %s, past its quota's %d", total, deployment, span, allowed))
	}
	for caller, tokens := range spent {
		if allowed := ceiling * (minutes + 1); tokens > allowed {
			broken = append(broken, fmt.Sprintf("caller %d spent %d tokens in %s, past its ceiling's %d", caller, tokens, span, allowed))
		}
		if tokens == 0 {
			broken = append(broken, fmt.Sprintf("caller %d made no call", caller))
		}
	}
	if total < quota*minutes {
		broken = append(broken, fmt.Sprintf("the callers spent %d tokens in %s, under the %d the quota allows: the run does not reach the bound", total, span, quota*minutes))
	}
	return broken
}

func TestTwoCallersOfOneDeploymentStayInsideItsQuota(t *testing.T) {
	stand := modeltest.New(t, modeltest.Rule{Model: sharedDeployment, Reply: modeltest.Reply{Text: "ok"}})
	c := newClock()
	pacer := New(c.config(map[string]int{sharedDeployment: quota}))
	deployment := Deployment{Kind: "azure", Host: hostOf(t, stand.URL), Name: sharedDeployment}
	first := pacer.Join(Share{Deployment: deployment, TokensPerMinute: ceiling})
	second := pacer.Join(Share{Deployment: deployment, TokensPerMinute: ceiling})
	drive(t, c, stand, sharedDeployment, first, second)
	for _, broken := range overspends(t, stand, sharedDeployment, 2) {
		t.Error(broken)
	}
}

func TestACallerWithALimiterOfItsOwnBreaksTheDeploymentsQuota(t *testing.T) {
	stand := modeltest.New(t, modeltest.Rule{Model: sharedDeployment, Reply: modeltest.Reply{Text: "ok"}})
	c := newClock()
	quotas := map[string]int{sharedDeployment: quota}
	deployment := Deployment{Kind: "azure", Host: hostOf(t, stand.URL), Name: sharedDeployment}
	shared := New(c.config(quotas)).Join(Share{Deployment: deployment, TokensPerMinute: ceiling})
	own := New(c.config(quotas)).Join(Share{Deployment: deployment, TokensPerMinute: ceiling})
	drive(t, c, stand, sharedDeployment, shared, own)
	broken := overspends(t, stand, sharedDeployment, 2)
	if !slices.ContainsFunc(broken, func(b string) bool { return strings.Contains(b, "past its quota") }) {
		t.Fatalf("with a limiter of its own for one caller, the check reads %q: it cannot tell a shared limiter from two", broken)
	}
}

func hostOf(t *testing.T, raw string) string {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.Host
}

func TestADeploymentsRateIsItsQuotaElseTheLargestCeiling(t *testing.T) {
	deployment := Deployment{Kind: "azure", Host: "models.example", Name: "chat"}
	for name, row := range map[string]struct {
		quotas map[string]int
		shares []Share
		want   int
	}{
		"the quota": {
			quotas: map[string]int{"chat": 6000},
			shares: []Share{{TokensPerMinute: 9000}, {TokensPerMinute: 12000}},
			want:   6000,
		},
		"the largest ceiling": {
			shares: []Share{{TokensPerMinute: 3000}, {TokensPerMinute: 6000}},
			want:   6000,
		},
		"a quota of another deployment": {
			quotas: map[string]int{"other": 60},
			shares: []Share{{TokensPerMinute: 6000}},
			want:   6000,
		},
		"nothing": {
			shares: []Share{{}},
			want:   0,
		},
	} {
		t.Run(name, func(t *testing.T) {
			pacer := New(newClock().config(row.quotas))
			for _, share := range row.shares {
				share.Deployment = deployment
				pacer.Join(share)
			}
			if got := pacer.deployments[deployment].bucket.perMinute; got != row.want {
				t.Errorf("rate = %d tokens a minute, want %d", got, row.want)
			}
			if len(pacer.deployments) != 1 {
				t.Errorf("%d limiters, want the deployment's one", len(pacer.deployments))
			}
		})
	}
}

func TestACallersTokensAMinuteAreTheSmallerOfItsDeploymentsAndItsCeiling(t *testing.T) {
	deployment := Deployment{Name: "chat"}
	for name, row := range map[string]struct {
		quotas map[string]int
		share  Share
		want   int
	}{
		"a ceiling under the quota":   {quotas: map[string]int{"chat": 6000}, share: Share{TokensPerMinute: 1500}, want: 1500},
		"a ceiling over the quota":    {quotas: map[string]int{"chat": 6000}, share: Share{TokensPerMinute: 9000}, want: 6000},
		"no ceiling, under a quota":   {quotas: map[string]int{"chat": 6000}, want: 6000},
		"a ceiling alone":             {share: Share{TokensPerMinute: 3000}, want: 3000},
		"neither a ceiling nor quota": {want: 0},
	} {
		t.Run(name, func(t *testing.T) {
			row.share.Deployment = deployment
			if got := New(newClock().config(row.quotas)).Join(row.share).PerMinute(); got != row.want {
				t.Errorf("PerMinute = %d, want %d", got, row.want)
			}
		})
	}
}

func TestEachDeploymentHasALimiterOfItsOwn(t *testing.T) {
	c := newClock()
	pacer := New(c.config(nil))
	one := pacer.Join(Share{Deployment: Deployment{Kind: "azure", Host: "models.example", Name: "chat"}, TokensPerMinute: 600})
	other := pacer.Join(Share{Deployment: Deployment{Kind: "anthropic", Host: "models.example", Name: "chat"}, TokensPerMinute: 600})
	if _, err := one.Reserve(t.Context(), 0, 600); err != nil {
		t.Fatal(err)
	}
	start := c.now
	if _, err := other.Reserve(t.Context(), 0, 600); err != nil || !c.now.Equal(start) {
		t.Errorf("a call to the other deployment: %v, waited %s on the first's spending, want served at once", err, c.now.Sub(start))
	}
}

func TestAReservationPastItsDeadlineIsRefusedAndTakesNoTokens(t *testing.T) {
	c := newClock()
	pacer := New(c.config(map[string]int{"chat": 600}))
	caller := pacer.Join(Share{Deployment: Deployment{Name: "chat"}, TokensPerMinute: 600})
	ask := func(ctx context.Context, tokens int) error {
		_, err := caller.Reserve(ctx, 0, tokens)
		return err
	}
	start := c.now
	if err := ask(t.Context(), 400); err != nil || !c.now.Equal(start) {
		t.Fatalf("the first call: %v, waited %s, want served at once from the burst", err, c.now.Sub(start))
	}
	ctx, cancel := context.WithDeadline(t.Context(), c.now.Add(time.Second))
	defer cancel()
	if err := ask(ctx, 400); !errors.Is(err, ErrPastDeadline) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a call that would wait 20s with 1s left: %v, want ErrPastDeadline", err)
	}
	if err := ask(t.Context(), 200); err != nil || !c.now.Equal(start) {
		t.Errorf("a call inside what is left: %v, waited %s, want served at once", err, c.now.Sub(start))
	}
	if err := ask(t.Context(), 601); !errors.Is(err, ErrPastDeadline) {
		t.Errorf("a call past a minute's quota: %v, want ErrPastDeadline", err)
	}
}

func TestAReservationIsWeighedAgainstTheEarlierOfItsDeadlines(t *testing.T) {
	c := newClock()
	pacer := New(c.config(map[string]int{"chat": 600}))
	caller := pacer.Join(Share{Deployment: Deployment{Name: "chat"}, TokensPerMinute: 600})
	if _, err := caller.Reserve(t.Context(), 0, 400); err != nil {
		t.Fatalf("the first call: %v, want served from the burst", err)
	}
	soon, late := c.now.Add(time.Second), c.now.Add(time.Minute)
	ctxSoon, cancelSoon := context.WithDeadline(t.Context(), soon)
	defer cancelSoon()
	ctxLate, cancelLate := context.WithDeadline(t.Context(), late)
	defer cancelLate()
	for _, row := range []struct {
		name     string
		ctx      context.Context
		deadline time.Time
	}{
		{"its own deadline sooner than its context's", ctxLate, soon},
		{"its context's deadline sooner than its own", ctxSoon, late},
		{"its own deadline and no context deadline", t.Context(), soon},
	} {
		if _, err := caller.ReserveBy(row.ctx, row.deadline, 0, 400); !errors.Is(err, ErrPastDeadline) {
			t.Errorf("%s: a call that would wait 20s with 1s left: %v, want ErrPastDeadline", row.name, err)
		}
	}
	start := c.now
	if _, err := caller.ReserveBy(ctxLate, late, 0, 400); err != nil || c.now.Sub(start) != 20*time.Second {
		t.Errorf("a call with a minute left on both: %v after %s, want served after its 20s wait", err, c.now.Sub(start))
	}
}

func chatCaller(quota, ceiling int) *Caller {
	return New(Config{Quotas: map[string]int{"chat": quota}}).Join(Share{Deployment: Deployment{Name: "chat"}, TokensPerMinute: ceiling})
}

func reserve(t *testing.T, c *Caller, tokens int) *Reservation {
	t.Helper()
	reservation, err := c.Reserve(t.Context(), 0, tokens)
	if err != nil {
		t.Fatalf("reserve %d tokens: %v", tokens, err)
	}
	return reservation
}

type later struct {
	done chan struct{}
	at   time.Time
	err  error
}

func reserveLater(ctx context.Context, c *Caller, tokens int) *later {
	l := &later{done: make(chan struct{})}
	go func() {
		defer close(l.done)
		_, l.err = c.Reserve(ctx, 0, tokens)
		l.at = time.Now()
	}()
	return l
}

func (l *later) returned() bool {
	select {
	case <-l.done:
		return true
	default:
		return false
	}
}

func (l *later) servedAt(want time.Time) bool {
	return l.returned() && l.err == nil && l.at.Equal(want)
}

func (l *later) since(start time.Time) string {
	if !l.returned() {
		return "still waits"
	}
	return fmt.Sprintf("returned %v after %s", l.err, l.at.Sub(start))
}

func tokensTime(tokens, perMinute int) time.Duration {
	return time.Duration(tokens) * time.Minute / time.Duration(perMinute)
}

func TestARefundServesAWaitingCall(t *testing.T) {
	for _, row := range []struct {
		name           string
		quota, ceiling int
		reserved       []int
		waiting        int
		after          time.Duration
		settledTo      int
	}{
		{name: "ASettledCallRefundsWhatItDidNotUse", quota: 100_000, reserved: []int{45_000, 45_000}, waiting: 45_000, settledTo: 20_000},
		{name: "ARefundReachesTheCallersCeilingToo", quota: 200_000, ceiling: 50_000, reserved: []int{45_000}, waiting: 45_000, settledTo: 2_000},
		{name: "AWaitingCallGoesWhenARefundComes", quota: 100_000, reserved: []int{90_000}, waiting: 50_000, after: 5 * time.Second, settledTo: 10_000},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				caller := chatCaller(row.quota, row.ceiling)
				var reservations []*Reservation
				for _, tokens := range row.reserved {
					reservations = append(reservations, reserve(t, caller, tokens))
				}
				start := time.Now()
				waiting := reserveLater(t.Context(), caller, row.waiting)
				time.Sleep(row.after)
				synctest.Wait()
				for i, reservation := range reservations {
					if waiting.returned() {
						t.Fatalf("the call of %d %s before settlement %d, want it to wait", row.waiting, waiting.since(start), i+1)
					}
					reservation.Settle(row.settledTo)
					synctest.Wait()
				}
				if !waiting.servedAt(start.Add(row.after)) {
					t.Fatalf("the call of %d %s, want served at the last settlement, after %s", row.waiting, waiting.since(start), row.after)
				}
			})
		})
	}
}

func TestASettledCallThatUsedMoreTakesTheRestAsDebt(t *testing.T) {
	for _, row := range []struct {
		name                 string
		reserved, used, next int
		wait                 time.Duration
	}{
		{"used its charge", 45_000, 45_000, 55_000, 0},
		{"used 15,000 more", 45_000, 60_000, 55_000, tokensTime(15_000, 100_000)},
		{"a debt below zero", 90_000, 130_000, 10_000, tokensTime(40_000, 100_000)},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				caller := chatCaller(100_000, 0)
				reserve(t, caller, row.reserved).Settle(row.used)
				start := time.Now()
				reserve(t, caller, row.next)
				if got := time.Since(start); got != row.wait {
					t.Errorf("a call of %d after a call of %d that used %d waited %s, want %s", row.next, row.reserved, row.used, got, row.wait)
				}
			})
		})
	}
}

func TestARefundStopsAtAMinutesTokens(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		caller := chatCaller(100_000, 0)
		first := reserve(t, caller, 45_000)
		time.Sleep(time.Minute)
		first.Settle(0)
		start := time.Now()
		reserve(t, caller, 60_000)
		second := reserveLater(t.Context(), caller, 60_000)
		synctest.Wait()
		if second.servedAt(start) {
			t.Fatal("a second call of 60,000 went at once after a refund on a full deployment of 100,000: the refund passed a minute's tokens")
		}
		<-second.done
	})
}

func TestARefundStopsAtExactlyAMinutesTokens(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		caller := chatCaller(100_000, 0)
		first := reserve(t, caller, 45_000)
		time.Sleep(time.Minute)
		first.Settle(0)
		start := time.Now()
		reserve(t, caller, 100_000)
		if waited := time.Since(start); waited != 0 {
			t.Fatalf("a call of 100,000 waited %s on a full deployment of 100,000", waited)
		}
		ctx, cancel := context.WithDeadline(t.Context(), time.Now())
		defer cancel()
		if _, err := caller.Reserve(ctx, 0, 1); !errors.Is(err, ErrPastDeadline) {
			t.Errorf("one more token after a call of a minute's whole quota: %v, want ErrPastDeadline: the refund lifted the deployment past a minute's tokens", err)
		}
	})
}

func TestAReservationNeverSettledKeepsItsCharge(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		caller := chatCaller(100_000, 0)
		reserve(t, caller, 45_000)
		reserve(t, caller, 45_000)
		start := time.Now()
		third := reserve(t, caller, 45_000)
		want := tokensTime(35_000, 100_000)
		if got := time.Since(start); got != want {
			t.Errorf("the third call waited %s, want %s", got, want)
		}
		if got := third.Waited(); got != want {
			t.Errorf("the third call says it waited %s, want %s", got, want)
		}
	})
}

func TestALaterCallWaitsBehindAnEarlierOneThatWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		caller := chatCaller(100_000, 0)
		start := time.Now()
		reserve(t, caller, 90_000)
		large := reserveLater(t.Context(), caller, 50_000)
		synctest.Wait()
		small := reserveLater(t.Context(), caller, 5_000)
		synctest.Wait()
		if small.returned() {
			t.Fatalf("a call of 5,000 went (%v) on the 10,000 an earlier waiting call of 50,000 needs", small.err)
		}
		<-large.done
		<-small.done
		if want := start.Add(tokensTime(40_000, 100_000)); large.err != nil || !large.at.Equal(want) {
			t.Errorf("the large call: %v after %s, want served after %s", large.err, large.at.Sub(start), want.Sub(start))
		}
		if want := start.Add(tokensTime(45_000, 100_000)); small.err != nil || !small.at.Equal(want) {
			t.Errorf("the small call: %v after %s, want served after %s, once the large one had its tokens", small.err, small.at.Sub(start), want.Sub(start))
		}
	})
}

func TestAnAbandonedWaitHoldsNoCallBehindIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		caller := chatCaller(100_000, 0)
		start := time.Now()
		reserve(t, caller, 90_000)
		ctx, cancel := context.WithCancel(t.Context())
		abandoned := reserveLater(ctx, caller, 50_000)
		synctest.Wait()
		behind := reserveLater(t.Context(), caller, 5_000)
		time.Sleep(time.Second)
		synctest.Wait()
		if behind.returned() {
			t.Fatalf("the call behind returned (%v) while the call ahead of it waited, want it to wait", behind.err)
		}
		cancel()
		synctest.Wait()
		var refused *ReserveError
		if !abandoned.returned() || !errors.Is(abandoned.err, context.Canceled) || !errors.As(abandoned.err, &refused) || refused.Waited != time.Second {
			t.Fatalf("the abandoned call %s, want it ended with context.Canceled after it waited 1s", abandoned.since(start))
		}
		if !behind.servedAt(start.Add(time.Second)) {
			t.Fatalf("the call behind %s, want served when the call ahead left, after 1s", behind.since(start))
		}
	})
}

func TestAnAbandonedCallGivesBackWhatItsDeploymentServed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pacer := New(Config{Quotas: map[string]int{"chat": 100_000}})
		deployment := Deployment{Kind: "azure", Host: "models.example", Name: "chat"}
		group := pacer.Join(Share{Deployment: deployment, TokensPerMinute: 40_000})
		other := pacer.Join(Share{Deployment: deployment})
		reserve(t, group, 35_000)
		ctx, cancel := context.WithCancel(t.Context())
		held := reserveLater(ctx, group, 35_000)
		synctest.Wait()
		if held.returned() {
			t.Fatalf("a call of 35,000 with 5,000 of its ceiling left returned (%v), want it to wait", held.err)
		}
		cancel()
		synctest.Wait()
		if !held.returned() || !errors.Is(held.err, context.Canceled) {
			t.Fatalf("the abandoned call %s, want it ended with context.Canceled", held.since(time.Now()))
		}
		start := time.Now()
		reserve(t, other, 65_000)
		if waited := time.Since(start); waited != 0 {
			t.Errorf("another caller's call of 65,000 waited %s after the abandoned call left: the deployment kept the 35,000 it had served it", waited)
		}
	})
}

func TestACallHeldByItsCeilingKeepsNoPlaceInItsDeploymentsLine(t *testing.T) {
	const groupCall, answererCall = 34_000, 10_000
	for _, row := range []struct {
		name                    string
		quota, ceiling, calls   int
		groupBound, answerBound time.Duration
		served                  time.Duration
		refused                 bool
	}{
		{name: "no deadlines", quota: 100_000, ceiling: 40_000, calls: 4, served: tokensTime(4*groupCall+answererCall-100_000, 100_000)},
		{name: "the answerer's run window", quota: 100_000, ceiling: 40_000, calls: 4, answerBound: 30 * time.Second, served: tokensTime(4*groupCall+answererCall-100_000, 100_000)},
		{name: "a larger quota", quota: 200_000, ceiling: 40_000, calls: 7, answerBound: 30 * time.Second, served: tokensTime(7*groupCall+answererCall-200_000, 200_000)},
		{name: "group calls bounded at 120 s", quota: 100_000, ceiling: 46_000, calls: 4, groupBound: 120 * time.Second, answerBound: 30 * time.Second, served: tokensTime(4*groupCall+answererCall-100_000, 100_000)},
		{name: "a higher ceiling", quota: 100_000, ceiling: 50_000, calls: 4, groupBound: 120 * time.Second, answerBound: 30 * time.Second, served: tokensTime(4*groupCall+answererCall-100_000, 100_000)},
		{name: "a deadline the deployment cannot meet", quota: 100_000, ceiling: 40_000, calls: 4, answerBound: 20 * time.Second, refused: true},
		{name: "a line past a minute's worth", quota: 100_000, ceiling: 40_000, calls: 5, served: tokensTime(5*groupCall+answererCall-100_000, 100_000)},
		{name: "a group call refused on its ceiling leaves the line", quota: 100_000, ceiling: 40_000, calls: 4, groupBound: 120 * time.Second, served: tokensTime(3*groupCall+answererCall-100_000, 100_000)},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pacer := New(Config{})
				deployment := Deployment{Kind: "azure", Host: "models.example", Name: "chat"}
				answerer := pacer.Join(Share{Deployment: deployment, TokensPerMinute: row.quota})
				group := pacer.Join(Share{Deployment: deployment, TokensPerMinute: row.ceiling})
				start := time.Now()
				for range row.calls {
					go func() {
						ctx := t.Context()
						if row.groupBound > 0 {
							var cancel context.CancelFunc
							ctx, cancel = context.WithTimeout(ctx, row.groupBound)
							defer cancel()
						}
						_, _ = group.Reserve(ctx, 0, groupCall)
					}()
					synctest.Wait()
				}
				ctx := t.Context()
				if row.answerBound > 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, row.answerBound)
					defer cancel()
				}
				_, err := answerer.Reserve(ctx, 0, answererCall)
				took := time.Since(start)
				switch {
				case row.refused && (!errors.Is(err, ErrPastDeadline) || took != 0):
					t.Errorf("the answerer's call ended with %v after %s, want ErrPastDeadline when it asked", err, took)
				case !row.refused && (err != nil || took != row.served):
					t.Errorf("the answerer's call ended with %v after %s, want served after %s, once the deployment refilled", err, took, row.served)
				}
			})
		})
	}
}
