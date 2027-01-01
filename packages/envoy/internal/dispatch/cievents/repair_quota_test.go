package cievents

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubreads"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/lanerepair"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func counterGroup(account string, now time.Time, counter *githubrate.Counter, between func(),
	reading func() (quotaReading, error)) *installationReads {
	var once sync.Once
	p := newRepairPass(now, time.Minute)
	r := &installationReads{account: account, allowance: CIRepairReadsPerPass, deadline: now.Add(time.Minute), pass: p,
		pace: time.Millisecond, seen: map[lanerepair.Object]bool{}, repos: map[string]repoState{},
		admit: func(id int64, resource string, ceiling func(githubrate.Window) int, freshFor time.Duration,
			probed bool) (*githubrate.Ticket, githubrate.AdmitResult) {
			defer func() {
				if between != nil {
					once.Do(between)
				}
			}()
			return counter.Admit(strconv.FormatInt(id, 10), resource, ceiling, freshFor, probed)
		}}
	if reading != nil {
		r.readQuota = func(id int64) (quotaReading, error) {
			return p.quota(id, func() (quotaReading, error) {
				read, err := reading()
				if err == nil {
					counter.ObserveReading(strconv.FormatInt(id, 10), githubrate.Core, read.core)
					counter.ObserveReading(strconv.FormatInt(id, 10), githubrate.GraphQL, read.graphql)
				}
				return read, err
			})
		}
	}
	return r
}

func permitOnce(ctx context.Context, r *installationReads) error {
	return permitFor(ctx, r, githubrate.Core)
}

func permitFor(ctx context.Context, r *installationReads, resource string) error {
	done, _, err := r.permit(ctx, githubapp.RequestAttempt{Installation: 101, Resource: resource}, func() error { return nil })
	if err == nil {
		done(false)
	}
	return err
}

type answerTransport func(*http.Request) (*http.Response, error)

func (f answerTransport) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

func answerThrough(t *testing.T, counter *githubrate.Counter, ticket *githubrate.Ticket, used int, reset time.Time) {
	t.Helper()
	counter.Register("ghs_101", "101")
	ctx := githubrate.WithRepairTicket(githubrate.WithCaller(t.Context(), RepairCaller), ticket)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.test/repos/acme/app/check-runs/70000", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer ghs_101")
	response, err := counter.CountingTransport("https://api.github.test", answerTransport(func(*http.Request) (*http.Response, error) {
		header := http.Header{}
		header.Set("X-RateLimit-Resource", githubrate.Core)
		header.Set("X-RateLimit-Used", strconv.Itoa(used))
		header.Set("X-RateLimit-Limit", strconv.Itoa(gitHubLimit))
		header.Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		return &http.Response{StatusCode: http.StatusOK, Header: header, Body: http.NoBody}, nil
	})).RoundTrip(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
}

// An answer that comes in between the permit's read of a count and its read of how fresh that count
// is does not vouch for the older count. Installation 101's REST core counter was named at 8,249 of
// 15,000 two minutes ago. Right after the permit reads that count, another caller's answer, not the
// repair's, names 8,250 at the same reset; GitHub's GET /rate_limit, from a lagging replica, answers
// 8,249. The read is refused at the ceiling. The control: a permit that takes the newer answer's
// time as the 8,249's skips GET /rate_limit and admits the read into 8,250.
func TestAnAnswerBetweenTheCountAndItsTimeDoesNotVouchForTheOlderCount(t *testing.T) {
	t.Parallel()
	t0 := time.Now()
	clock := t0.Add(-2 * time.Minute)
	counter := githubrate.NewCounterWithClock(func() time.Time { return clock })
	ceiling, reset := usedCeiling(gitHubLimit), t0.Add(30*time.Minute).Truncate(time.Second)
	if _, err := counter.Observe("101", githubrate.Core, githubrate.Bucket{Used: ceiling - 1, Limit: gitHubLimit, Reset: reset}); err != nil {
		t.Fatal(err)
	}
	clock = t0
	readings := 0
	r := counterGroup("acme", t0, counter, func() {
		if _, err := counter.Observe("101", githubrate.Core, githubrate.Bucket{Used: ceiling, Limit: gitHubLimit, Reset: reset}); err != nil {
			t.Errorf("another caller's answer of %d: %v", ceiling, err)
		}
	}, func() (quotaReading, error) {
		readings++
		lagging := githubrate.Bucket{Used: ceiling - 1, Limit: gitHubLimit, Reset: reset}
		_, _ = counter.Observe("101", githubrate.Core, lagging)
		return quotaReading{core: lagging}, nil
	})
	if err := permitOnce(t.Context(), r); !errors.Is(err, errAtCeiling) {
		t.Errorf("with 8,249 read 2 minutes ago and another caller's 8,250 arriving between the count and its time, the"+
			" permit answered %v after %d readings, want the ceiling", err, readings)
	}
}

// A fresh answer of a weaker count does not vouch for a stronger count another answer named earlier.
// Two minutes ago installation 101's REST core counter was named at 100 with a reset 20 minutes off,
// the window the Counter holds, and at 8,249 with a reset 50 minutes off, which conflicts with it;
// an answer now names 100 at the first reset again. GitHub's GET /rate_limit answers 8,250 at the
// second reset. The permit asks GitHub once and refuses the read at the ceiling. The control: a
// permit that takes the 100's time as the 8,249's asks GitHub nothing and admits the read.
func TestAFreshAnswerOfAWeakerCountDoesNotVouchForTheStrongerOne(t *testing.T) {
	t.Parallel()
	t0 := time.Now()
	clock := t0.Add(-2 * time.Minute)
	counter := githubrate.NewCounterWithClock(func() time.Time { return clock })
	ceiling := usedCeiling(gitHubLimit)
	r1, r2 := t0.Add(20*time.Minute).Truncate(time.Second), t0.Add(50*time.Minute).Truncate(time.Second)
	if _, err := counter.Observe("101", githubrate.Core, githubrate.Bucket{Used: 100, Limit: gitHubLimit, Reset: r1}); err != nil {
		t.Fatal(err)
	}
	_, _ = counter.Observe("101", githubrate.Core, githubrate.Bucket{Used: ceiling - 1, Limit: gitHubLimit, Reset: r2})
	clock = t0
	if _, err := counter.Observe("101", githubrate.Core, githubrate.Bucket{Used: 100, Limit: gitHubLimit, Reset: r1}); err != nil {
		t.Fatal(err)
	}
	readings := 0
	r := counterGroup("acme", t0, counter, nil, func() (quotaReading, error) {
		readings++
		read := githubrate.Bucket{Used: ceiling, Limit: gitHubLimit, Reset: r2}
		_, _ = counter.Observe("101", githubrate.Core, read)
		return quotaReading{core: read}, nil
	})
	if err := permitOnce(t.Context(), r); readings != 1 || !errors.Is(err, errAtCeiling) {
		t.Errorf("with 8,249 named 2 minutes ago at one reset and 100 named now at another, the permit asked GitHub %d"+
			" times and answered %v, want one reading and the ceiling", readings, err)
	}
}

// GitHub's count read for the pass outranks a lower count the process's Counter holds. The Counter
// names installation 101's REST window at 8,150 of 15,000, from an answer that came in two minutes
// before the pass; GitHub's GET /rate_limit answers 8,250, the count the repair stops at, with a
// reset the Counter's window does not take, more than five minutes from the one it holds. The read
// is refused at the ceiling. The control: a permit that keeps the Counter's window over GitHub's
// reading admits the read at 8,250.
func TestAReadingAboveTheCountersWindowRefusesTheRead(t *testing.T) {
	t.Parallel()
	now := time.Now()
	clock := now.Add(-2 * time.Minute)
	counter := githubrate.NewCounterWithClock(func() time.Time { return clock })
	held := githubrate.Bucket{Used: usedCeiling(gitHubLimit) - 100, Limit: gitHubLimit, Reset: now.Add(20 * time.Minute).Truncate(time.Second)}
	if _, err := counter.Observe("101", githubrate.Core, held); err != nil {
		t.Fatal(err)
	}
	clock = now
	read := githubrate.Bucket{Used: usedCeiling(gitHubLimit), Limit: gitHubLimit, Reset: now.Add(40 * time.Minute).Truncate(time.Second)}
	r := counterGroup("acme", now, counter, nil, func() (quotaReading, error) { return quotaReading{core: read}, nil })
	if err := permitOnce(t.Context(), r); !errors.Is(err, errAtCeiling) {
		t.Errorf("with the Counter at %d and GitHub's reading at %d of %d, the permit answered %v, want the ceiling",
			held.Used, read.Used, gitHubLimit, err)
	}
}

// A check compares with the highest count any owner group of the installation has seen. Installation
// 101's REST count is at 8,249 of 15,000; owner group B's read is admitted, and GitHub's answer to it,
// 8,250, reaches the process's Counter through the read's charge. Owner group A's check, after that,
// is refused at the ceiling. The control: a check that compares only with the count its own group
// read admits A's read at 8,250.
func TestACheckComparesWithTheHighestCountTheLedgerRead(t *testing.T) {
	t.Parallel()
	now := time.Now()
	reset := now.Add(30 * time.Minute).Truncate(time.Second)
	counter := githubrate.NewCounter()
	if _, err := counter.Observe("101", githubrate.Core, githubrate.Bucket{Used: usedCeiling(gitHubLimit) - 1, Limit: gitHubLimit, Reset: reset}); err != nil {
		t.Fatal(err)
	}
	attempt := githubapp.RequestAttempt{Installation: 101, Resource: githubrate.Core}
	held := func() error { return nil }
	done, ticket, err := counterGroup("ACME", now, counter, nil, nil).permit(t.Context(), attempt, held)
	if err != nil {
		t.Fatalf("ACME's permit at %d of %d answered %v, want its read admitted", usedCeiling(gitHubLimit)-1, gitHubLimit, err)
	}
	answerThrough(t, counter, ticket, usedCeiling(gitHubLimit), reset)
	done(true)
	if err := permitOnce(t.Context(), counterGroup("acme", now, counter, nil, nil)); !errors.Is(err, errAtCeiling) {
		t.Errorf("after ACME's read was answered at %d, acme's permit answered %v, want the ceiling", usedCeiling(gitHubLimit), err)
	}
}

// A hold recorded while the pass reads GitHub's count refuses the read the reading was for. The
// permit checks the recorded holds, then reads installation 101's count (GET /rate_limit); while
// that reading is out, another request records a secondary-limit hold, and the reading answers a
// low count. The read is refused with the hold. The control: a permit that checks the holds only
// before the reading admits the read under the hold.
func TestAHoldRecordedWhileThePassReadsTheCountRefusesTheRead(t *testing.T) {
	t.Parallel()
	now := time.Now()
	errHold := errors.New("a secondary limit holds installation 101")
	holding := false
	r := counterGroup("acme", now, githubrate.NewCounter(), nil,
		func() (quotaReading, error) {
			holding = true
			return quotaReading{core: githubrate.Bucket{Used: 1, Limit: gitHubLimit, Reset: now.Add(30 * time.Minute)}}, nil
		})
	attempt := githubapp.RequestAttempt{Installation: 101, Resource: githubrate.Core}
	done, _, err := r.permit(t.Context(), attempt, func() error {
		if holding {
			return errHold
		}
		return nil
	})
	if err == nil {
		done(false)
	}
	if !holding || !errors.Is(err, errHold) {
		t.Errorf("with a hold recorded while the reading was out (reading taken: %t), the permit answered %v, want the hold",
			holding, err)
	}
}

// A pass asks GitHub for no installation's count while the process's Counter holds a window an
// answer named within CIRepairQuotaAskAfter. acme's window is seen just before the pass, which then
// reads acme's object: it asks GET /rate_limit 0 times. The control: a pass that reads GitHub's
// count before every installation's first read asks it once.
func TestAPassAsksNoCountOfAnInstallationWhoseWindowIsFresh(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: "acme", id: 101, objects: 1, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.step.ReadPace = time.Millisecond
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if reads, probes := rig.github.reads()["70000"], rig.github.taken()[acme.name].rateLimits; reads != 1 || probes != 0 {
		t.Errorf("with acme's window seen just before the pass, the pass read the object %d times and asked GET /rate_limit"+
			" %d times, want one read and no reading", reads, probes)
	}
}

// The owner groups of one installation share one reading of its count a pass. Two of them ask the
// pass for installation 101's reading at once; the first one's GET /rate_limit is held until both
// have asked. GitHub is asked once and both groups get its reading. The control: a pass that read
// for each group asks twice.
func TestOwnerGroupsOfOneInstallationShareOneReadingAPass(t *testing.T) {
	t.Parallel()
	p := newRepairPass(time.Now(), reconcileInterval)
	reset := time.Now().Add(30 * time.Minute).Truncate(time.Second)
	var calls atomic.Int32
	entered, release := make(chan struct{}, 2), make(chan struct{})
	read := func() (quotaReading, error) {
		calls.Add(1)
		entered <- struct{}{}
		<-release
		return quotaReading{core: githubrate.Bucket{Used: 100, Limit: gitHubLimit, Reset: reset}}, nil
	}
	results := make(chan quotaReading, 2)
	for range 2 {
		go func() {
			got, _ := p.quota(101, read)
			results <- got
		}()
	}
	testwait.Receive(t, "the first owner group's GET /rate_limit of installation 101", entered)
	close(release)
	for i := range 2 {
		if got := testwait.Receive(t, fmt.Sprintf("owner group %d's reading", i+1), results); got.core.Used != 100 || !got.core.Reset.Equal(reset) {
			t.Errorf("owner group %d got the reading %+v, want GitHub's 100 used", i+1, got.core)
		}
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("two owner groups of installation 101 asked GitHub %d times in one pass, want once", n)
	}
}

// A count no answer named within CIRepairQuotaAskAfter costs one reading a pass and no token. acme has
// 3 objects and an allowance of 1 read a pass, and its token is minted before the passes; before
// each of 3 passes the process's clock moves past CIRepairQuotaAskAfter, so each pass finds acme's
// count stale. GitHub is asked GET /rate_limit 3 times, mints nothing, looks up nothing and is
// asked for 3 objects. The controls: a pass that read GitHub's count for each request, or that
// minted the token again to read it, asks more.
func TestAStaleWindowCostsOneReadingAPassAndNoMint(t *testing.T) {
	t.Parallel()
	holds := &budgetHolds{}
	acme := &budgetAccount{name: "acme", id: 101, objects: 3, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{limits: holds}, acme)
	rig.seen(acme)
	rig.step.ReadPace = time.Millisecond
	rig.step.ReadsPerPass = 1
	for range 3 {
		holds.mu.Lock()
		holds.ahead += 2 * CIRepairQuotaAskAfter
		holds.mu.Unlock()
		rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	}
	if got := rig.github.taken()[acme.name]; got.rateLimits != 3 || got.mints != 0 || got.lookups != 0 || got.reads != 3 {
		t.Errorf("over 3 passes that each found acme's count stale, GitHub was asked GET /rate_limit %d times, %d mints, %d lookups"+
			" and %d reads, want 3, none, none and 3", got.rateLimits, got.mints, got.lookups, got.reads)
	}
}

func countNamed(t *testing.T, now time.Time, ago time.Duration, used int) (*githubrate.Counter, time.Time) {
	t.Helper()
	clock, reset := now.Add(-ago), now.Add(50*time.Minute).Truncate(time.Second)
	counter := githubrate.NewCounterWithClock(func() time.Time { return clock })
	if _, err := counter.Observe("101", githubrate.Core, githubrate.Bucket{Used: used, Limit: gitHubLimit, Reset: reset}); err != nil {
		t.Fatal(err)
	}
	clock = now
	return counter, reset
}

// The highest count of a limit is good for five minutes. An answer named installation 101's REST core
// counter with a reset 50 minutes off, and GitHub's GET /rate_limit names 4,000 with a reset 20 minutes
// off, the other counter. With a count of 10 seconds and with one of 3 minutes a read goes at 8,249 of
// 15,000, one request under 55%, and is refused at 8,250. A count of 5 minutes is unknown: the read is
// refused and charges nothing, the one line of the pass names the limit, the count's reset and its age,
// and a read that draws on GraphQL goes in the same pass. The controls: a stop at 60% admits the read at
// 8,250, a count that is good for any time admits it after 5 minutes, and an unknown count that stops
// the installation refuses the one by GraphQL.
func TestAnOldCountIsGoodForFiveMinutes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		ago  time.Duration
		used int
		want error
	}{
		{10 * time.Second, ceilingUsed - 1, nil},
		{10 * time.Second, ceilingUsed, errAtCeiling},
		{3 * time.Minute, ceilingUsed - 1, nil},
		{3 * time.Minute, ceilingUsed, errAtCeiling},
		{5 * time.Minute, 5000, errStaleCount},
	} {
		t.Run(fmt.Sprintf("%d used, named %s ago", row.used, row.ago), func(t *testing.T) {
			t.Parallel()
			now := time.Now()
			counter, reset := countNamed(t, now, row.ago, row.used)
			other := now.Add(20 * time.Minute).Truncate(time.Second)
			logs := &logtest.Buffer{}
			r := counterGroup("acme", now, counter, nil, func() (quotaReading, error) {
				return quotaReading{core: githubrate.Bucket{Used: 4000, Limit: gitHubLimit, Reset: other},
					graphql: githubrate.Bucket{Used: 1, Limit: gitHubGraphQLLimit, Reset: other}}, nil
			})
			r.log, r.holds = slog.New(slog.NewJSONHandler(logs, nil)), &staleHolds{}
			if err := permitOnce(t.Context(), r); !errors.Is(err, row.want) {
				t.Fatalf("the permit answered %v, want %v", err, row.want)
			}
			if !errors.Is(row.want, errStaleCount) {
				if line := logs.String(); line != "" {
					t.Errorf("under a known count the pass logged %q", line)
				}
				return
			}
			if _, charges, _ := counter.RepairCount("101", githubrate.Core); charges != 0 {
				t.Errorf("the refused read left %d charges, want none", charges)
			}
			if err := permitOnce(t.Context(), r); err == nil {
				t.Error("a second read went in the same pass under the count that is too old")
			}
			lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
			if len(lines) != 1 || !strings.Contains(lines[0], `"installation":101`) || !strings.Contains(lines[0], `"resource":"core"`) ||
				!strings.Contains(lines[0], `"stale_reset":"`+reset.UTC().Format(time.RFC3339)+`"`) || !strings.Contains(lines[0], `"stale_age":"5m0s"`) ||
				!strings.Contains(lines[0], `"passes_held":1`) {
				t.Errorf("the pass logged %q, want one line with installation 101, the limit, the 5,000's reset, its age of 5m0s and 1 pass held", lines)
			}
			if err := permitFor(t.Context(), r, githubrate.GraphQL); err != nil {
				t.Errorf("with REST unknown the permit of a GraphQL query answered %v, want it admitted", err)
			}
		})
	}
}

// A reading of GitHub's count that fails leaves the count that an answer named good for its five
// minutes. An answer named installation 101's REST core counter at 5,000 of 15,000, and GET /rate_limit
// fails. With a count of 3 minutes the reads of the pass go, and GitHub is asked for its counts once.
// With a count of 5 minutes the read is refused in two passes in a row and charges nothing: the line of
// each has the 5,000's reset, its age, the reading's error and the passes held so far, 1 and then 2. An
// answer that names the count again ends that row. The control: a permit that refuses the read after any
// failed reading fails the first part.
func TestAFailedReadingLeavesAKnownCountGood(t *testing.T) {
	t.Parallel()
	failed := errors.New("GET /rate_limit answered 502")
	t.Run("named 3 minutes ago", func(t *testing.T) {
		t.Parallel()
		now := time.Now()
		counter, _ := countNamed(t, now, 3*time.Minute, 5000)
		readings := 0
		r := counterGroup("acme", now, counter, nil, func() (quotaReading, error) {
			readings++
			return quotaReading{}, failed
		})
		for n := 1; n <= 2; n++ {
			if err := permitOnce(t.Context(), r); err != nil {
				t.Errorf("read %d of the pass was answered %v, want it admitted", n, err)
			}
		}
		if readings != 1 {
			t.Errorf("the pass asked GitHub for its counts %d times, want once", readings)
		}
	})
	t.Run("named 5 minutes ago", func(t *testing.T) {
		t.Parallel()
		now := time.Now()
		counter, reset := countNamed(t, now, 5*time.Minute, 5000)
		logs, holds := &logtest.Buffer{}, &staleHolds{}
		inPass := func() error {
			r := counterGroup("acme", now, counter, nil, func() (quotaReading, error) { return quotaReading{}, failed })
			r.log, r.holds = slog.New(slog.NewJSONHandler(logs, nil)), holds
			return permitOnce(t.Context(), r)
		}
		for pass := 1; pass <= 2; pass++ {
			err := inPass()
			if _, charges, _ := counter.RepairCount("101", githubrate.Core); !errors.Is(err, errStaleCount) || !errors.Is(err, failed) || charges != 0 {
				t.Errorf("pass %d: the permit answered %v with %d charges, want the old count's refusal with the reading's error, and none", pass, err, charges)
			}
			line := logs.Lines(fmt.Sprintf(`"passes_held":%d`, pass))
			if !strings.Contains(line, `"installation":101`) || !strings.Contains(line, `"resource":"core"`) ||
				!strings.Contains(line, `"stale_reset":"`+reset.UTC().Format(time.RFC3339)+`"`) || !strings.Contains(line, `"stale_age":"5m0s"`) ||
				!strings.Contains(line, `"probe_error":"GET /rate_limit answered 502"`) {
				t.Errorf("pass %d logged %q, want installation 101, the limit, the 5,000's reset, its age of 5m0s, the reading's error and %d passes held", pass, line, pass)
			}
		}
		if _, err := counter.Observe("101", githubrate.Core, githubrate.Bucket{Used: 5000, Limit: gitHubLimit, Reset: reset}); err != nil {
			t.Fatal(err)
		}
		if err := inPass(); err != nil {
			t.Errorf("with 5,000 named again the next pass's permit answered %v, want the read admitted", err)
		}
		if held := len(holds.runs); held != 0 {
			t.Errorf("after an admitted read %d limits are held, want none", held)
		}
	})
}

// A list of several requests starts only where the count that its requests will leave under has room for
// all of them. An answer of 2 minutes ago named installation 101's REST core counter at 100 of 15,000, and
// GET /rate_limit now names 8,245, five requests under 55%. A list of five pages goes, and one of six
// waits. So does a list under a count of 5 minutes that no reading refreshes. The control: a repair that
// judges the room by the 100 starts the list of six, and GitHub's count refuses its last page.
func TestAListIsJudgedByTheCountItsRequestsLeaveUnder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		ago      time.Duration
		requests int
		fails    bool
		want     bool
	}{
		{name: "five pages", ago: 2 * time.Minute, requests: 5, want: true},
		{name: "six pages", ago: 2 * time.Minute, requests: 6},
		{name: "five pages under a count of 5 minutes", ago: 5 * time.Minute, requests: 5, fails: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			now := time.Now()
			counter, reset := countNamed(t, now, row.ago, 100)
			r := counterGroup("acme", now, counter, nil, func() (quotaReading, error) {
				if row.fails {
					return quotaReading{}, errors.New("GET /rate_limit answered 502")
				}
				return quotaReading{core: githubrate.Bucket{Used: ceilingUsed - 5, Limit: gitHubLimit, Reset: reset}}, nil
			})
			r.installation, r.counted, r.ctx = 101, map[string]bool{githubrate.Core: true}, githubreads.WithBudget(t.Context(), CIRepairReadsPerPass)
			r.lostStopped.Store(true)
			list := owed{object: lanerepair.Object{Kind: lanerepair.SuiteRuns, Repo: "acme/app", ID: 1}, requests: row.requests}
			offers := (&RepairStep{}).offersOf(t.Context(), &accountScan{reads: r, due: []owed{list}})
			if goes := offers.takes[forNeed][onREST] == row.requests; goes != row.want {
				t.Errorf("the list of %d requests goes: %t, want %t", row.requests, goes, row.want)
			}
		})
	}
}
