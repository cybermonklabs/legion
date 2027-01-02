package mergestate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

func (r *pacedRig) asksOf(p PullRequest) []time.Duration {
	var at []time.Duration
	for _, q := range r.queries {
		if q.names(p) {
			at = append(at, q.at)
		}
	}
	return at
}

func failingUntilCleared(r *pacedRig, fails *bool) {
	r.answer = func(pulls []PullRequest) (Read, error) {
		if *fails {
			return Read{Sent: true}, errors.New("502")
		}
		return r.all(pulls, Mergeable), nil
	}
}

func requireRead(t *testing.T, r *pacedRig, p PullRequest) {
	t.Helper()
	if rec := r.record(p); rec.Owed || rec.Failed != 0 {
		t.Errorf("after GitHub answered, the record stays owed %t with %d failures, want read and none", rec.Owed, rec.Failed)
	}
}

func TestAFaultThatClearsAfterTheFastTriesIsReadAtTheHourlyTry(t *testing.T) {
	t.Parallel()
	p := pullsOf("acme", 1)[0]
	r := newPacedRig(t, p)
	fails := true
	failingUntilCleared(r, &fails)
	r.runUntil(time.Hour, nil)
	asked := r.asksOf(p)
	if len(asked) != FailedMost {
		t.Fatalf("a read that fails was asked %d times in its first hour, want %d", len(asked), FailedMost)
	}
	parked := asked[FailedMost-1]
	if rec := r.record(p); rec.Failed != FailedMost || rec.NextReadAt != ms(r.began.Add(parked+FailedWait)) {
		t.Errorf("after %d failures the record holds %d failures and its next read at %s, want the try %s after the last",
			FailedMost, rec.Failed, time.UnixMilli(rec.NextReadAt).Sub(r.began), FailedWait)
	}
	fails = false
	r.runUntil(parked+FailedWait+lookLate, nil)
	asked = r.asksOf(p)
	if len(asked) != FailedMost+1 {
		t.Fatalf("the read was asked %d times by the hourly try, want %d", len(asked), FailedMost+1)
	}
	requireBetween(t, "the hourly try", asked[FailedMost]-parked, FailedWait, FailedWait+lookLate)
	requireRead(t, r, p)
}

func TestAFaultThatOutlastsTheHourlyTriesIsReadOnItsNextEventOrTry(t *testing.T) {
	t.Parallel()
	const hourly = 24
	for _, event := range []bool{false, true} {
		t.Run(fmt.Sprintf("event %t", event), func(t *testing.T) {
			t.Parallel()
			p := pullsOf("acme", 1)[0]
			r := newPacedRig(t, p)
			fails := true
			failingUntilCleared(r, &fails)
			for len(r.asksOf(p)) < FailedMost+hourly && r.at() < (hourly+2)*FailedWait {
				r.pass()
			}
			asked := r.asksOf(p)
			if len(asked) != FailedMost+hourly {
				t.Fatalf("a read that fails was asked %d times in %s, want %d", len(asked), r.at(), FailedMost+hourly)
			}
			for i := FailedMost; i < len(asked); i++ {
				requireBetween(t, fmt.Sprintf("the wait before try %d", i+1), asked[i]-asked[i-1], FailedWait, FailedWait+lookLate)
			}
			last := asked[len(asked)-1]
			if event {
				for at := last + time.Minute; at <= last+2*FailedWait; at += time.Minute {
					r.now = r.began.Add(at)
					r.owe(p)
					r.reader.Pass(t.Context())
				}
				tries := r.asksOf(p)[FailedMost+hourly:]
				if len(tries) != 2 {
					t.Fatalf("past the %s window, an event each minute for %s asked the failing read at %v, want twice, an hour apart", FailedWindow, 2*FailedWait, tries)
				}
				requireBetween(t, "the first try past the window", tries[0]-last, FailedWait, FailedWait+lookLate)
				requireBetween(t, "the second try past the window", tries[1]-tries[0], FailedWait, FailedWait+lookLate)
				last = tries[1]
			}
			fails = false
			if event {
				r.now = r.began.Add(last + 10*time.Minute)
				r.owe(p)
			}
			r.runUntil(last+FailedWait+lookLate, nil)
			asked = r.asksOf(p)
			if event {
				asked = asked[2:]
			}
			if len(asked) != FailedMost+hourly+1 {
				t.Fatalf("the read was asked %d times by its next try, want %d", len(asked), FailedMost+hourly+1)
			}
			requireBetween(t, "the next try", asked[len(asked)-1]-last, FailedWait, FailedWait+lookLate)
			requireRead(t, r, p)
		})
	}
}

func TestUnknownThatGitHubSettlesWithoutAnEventIsReadWithinTenMinutes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		settles time.Duration
		renews  bool
	}{
		{"in 30 minutes", 30 * time.Minute, false},
		{"in 3 hours while its session renews", 3 * time.Hour, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := pullsOf("acme", 1)[0]
			r := newPacedRig(t, p)
			r.answer = func(pulls []PullRequest) (Read, error) {
				if r.at() < tc.settles {
					return r.all(pulls, Unknown), nil
				}
				return r.all(pulls, Mergeable), nil
			}
			until := tc.settles + UnknownWait + lookLate
			if tc.renews {
				r.scansUntil(rigListener(r, staticSubscribers{p: {"s1"}}), until)
			} else {
				r.runUntil(until, nil)
			}
			asked := r.asksOf(p)
			settled := slices.IndexFunc(asked, func(at time.Duration) bool { return at >= tc.settles })
			if settled < 0 {
				t.Fatalf("UNKNOWN that settled at %s was not read by %s: asked at %v", tc.settles, r.at(), asked)
			}
			if late := asked[settled] - tc.settles; late > UnknownWait+lookLate {
				t.Errorf("UNKNOWN that settled at %s was read %s later, want within %s", tc.settles, late, UnknownWait)
			}
			if most := 2*(UnknownRereads+1) + int(tc.settles/UnknownWait); settled > most {
				t.Errorf("the record was read %d times before it settled at %s, want at most %d", settled, tc.settles, most)
			}
			if rec := r.record(p); rec.Owed || rec.Unknown != 0 {
				t.Errorf("once read MERGEABLE the record stays owed %t at %d UNKNOWN answers, want read", rec.Owed, rec.Unknown)
			}
		})
	}
}

func TestAnEventWakesAnUnsettledRecordAtMainsNextRead(t *testing.T) {
	t.Parallel()
	settled := func() (Record, time.Time) {
		now := time.Unix(10_000, 0)
		r := Record{PullRequest: testPR}
		r.Owe("main")
		for range UnknownRereads + 1 {
			now = time.UnixMilli(max(ms(now), r.NextReadAt))
			r.Apply(Answer{State: "OPEN", Head: "h", Base: "main", Mergeable: Unknown, Seq: r.Take(now).Seq}, now)
		}
		return r, now
	}
	r, now := settled()
	if r.Due(now.Add(UnknownWait-time.Millisecond)) || !r.Due(now.Add(UnknownWait)) {
		t.Fatalf("after %d UNKNOWN answers the next read is due at %s, want %s later", UnknownRereads+1, time.UnixMilli(r.NextReadAt).Sub(now), UnknownWait)
	}
	for _, tc := range []struct {
		event, want time.Duration
	}{
		{LadderWait / 3, LadderWait},
		{LadderWait + time.Second, 2 * LadderWait},
		{3 * LadderWait, 3 * LadderWait},
	} {
		r, now := settled()
		r.oweAt("", now.Add(tc.event))
		if got := time.UnixMilli(r.NextReadAt).Sub(now); got != tc.want || r.Unknown != 0 {
			t.Errorf("an event %s after the last read leaves the next read %s after it at %d UNKNOWN answers, want %s, where main reads, and none",
				tc.event, got, r.Unknown, tc.want)
		}
	}
	for _, tc := range []struct {
		head string
		wait time.Duration
	}{{"h", UnknownWait}, {"h2", SettleWait}} {
		r, now := settled()
		r.oweAt("main", now.Add(time.Second))
		at := time.UnixMilli(r.NextReadAt)
		r.Apply(Answer{State: "OPEN", Head: tc.head, Base: "main", Mergeable: Unknown, Seq: r.Take(at).Seq}, at)
		if got := time.UnixMilli(r.NextReadAt).Sub(at); got != tc.wait {
			t.Errorf("an UNKNOWN answer at head %s after an event waits %s, want %s: each head has %d fast reads", tc.head, got, tc.wait, UnknownRereads)
		}
	}
}

func TestFailedAndUnsentQueriesMakeOneRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		run       []result
		recovered bool
	}{
		{[]result{failed, notSent, failed}, true},
		{[]result{notSent, notSent, failed}, true},
		{[]result{failed, notSent}, false},
		{[]result{failed, failed, answered, notSent}, false},
	} {
		r := &Reader{streak: map[int64]int{}, down: map[int64]int{}, rest: map[int64]time.Time{}}
		for _, res := range tc.run {
			r.settle(1, &query{result: res})
		}
		q := &query{result: answered}
		r.settle(1, q)
		if q.recovered != tc.recovered {
			t.Errorf("an answer after %v counts as recovery %t, want %t", tc.run, q.recovered, tc.recovered)
		}
	}
}

func TestAPullRequestEventWakesItsParkedTopic(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		number float64
		wakes  bool
	}{{6058, true}, {6059, false}} {
		l, b, _ := newTestListener(staticSubscribers{})
		now := time.Unix(10_000, 0)
		l.Now = func() time.Time { return now }
		topic := testPR
		topic.TopicOnly = true
		holdRecords(t, b, Record{PullRequest: topic, Owed: true, OwedSeq: 1, Failed: FailedMost,
			TriedAt: ms(now.Add(-5 * time.Minute)), NextReadAt: ms(now.Add(55 * time.Minute))})
		body := pullRequestBody("synchronize", "open", "main")
		body["pull_request"].(map[string]any)["number"] = tc.number
		if err := l.Observe(context.Background(), "pull_request", body); err != nil {
			t.Fatal(err)
		}
		if rec, _ := readRecord(t, b, topic); rec.Due(now) != tc.wakes {
			t.Errorf("a pull_request event for #%v left the parked topic's next try %s away, want due %t",
				tc.number, time.UnixMilli(rec.NextReadAt).Sub(now), tc.wakes)
		}
	}
}

func TestAnEventDuringAFailedReadKeepsItsTry(t *testing.T) {
	t.Parallel()
	now := time.Unix(10_000, 0)
	for _, during := range []bool{false, true} {
		r := Record{PullRequest: testPR, Failed: FailedMost - 1}
		r.Owe("main")
		claim := r.Take(now)
		if during {
			r.Owe("")
		}
		r.GiveBack()
		r.miss(now, claim.Seq)
		if r.Failed != FailedMost {
			t.Errorf("event during %t: %d failures, want %d", during, r.Failed, FailedMost)
		}
		if parked := !r.Due(now.Add(FailedWait - time.Millisecond)); parked == during || !r.Due(now.Add(FailedWait)) {
			t.Errorf("event during %t: the next read is due at %s, want an hour later only without the event", during, time.UnixMilli(r.NextReadAt).Sub(now))
		}
	}
}

func TestAbsenceAndFailureFollowTheirOwnPaths(t *testing.T) {
	t.Parallel()
	const runs = 2 * time.Hour
	gone, failing := PullRequest{Owner: "gone", Repo: "r", Number: "1"}, PullRequest{Owner: "failing", Repo: "r", Number: "1"}
	r := newPacedRig(t, gone, failing)
	r.answer = func(pulls []PullRequest) (Read, error) {
		if pulls[0].Owner == gone.Owner {
			return Read{}, fmt.Errorf("%w: 404", ErrNoInstalledRepository)
		}
		return Read{Sent: true}, errors.New("502")
	}
	r.runUntil(runs, nil)
	absent, failed := r.asksOf(gone), r.asksOf(failing)
	if len(absent) < int(runs/UnresolvedWait) {
		t.Errorf("the repository without the App was asked %d times in %s, want one every %s", len(absent), runs, UnresolvedWait)
	}
	for i := 1; i < len(absent); i++ {
		requireBetween(t, fmt.Sprintf("the wait before ask %d without the App", i+1), absent[i]-absent[i-1], UnresolvedWait, UnresolvedWait+lookLate)
	}
	if rec := r.record(gone); rec.Failed != 0 {
		t.Errorf("a missing App counts %d failures, want none", rec.Failed)
	}
	if len(failed) != FailedMost+1 {
		t.Fatalf("the failing read was asked %d times in %s, want %d and one hourly try", len(failed), runs, FailedMost)
	}
	requireBetween(t, "the hourly try of the failing read", failed[FailedMost]-failed[FailedMost-1], FailedWait, FailedWait+lookLate)
}

func TestATopicParksAfterSixFailedResolutions(t *testing.T) {
	t.Parallel()
	const runs = 2 * time.Hour
	subject := PullRequest{Owner: "acme", Repo: "site_io", Number: "1", TopicOnly: true}
	for _, tc := range []struct {
		name    string
		catalog *mergeCatalog
		least   int
		most    int
	}{
		{"failed", &mergeCatalog{err: errors.New("502")}, FailedMost + 1, FailedMost + 1},
		{"absent", &mergeCatalog{repositories: []string{"acme/other"}}, int(runs / UnresolvedWait), int(runs/UnresolvedWait) + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPacedRig(t)
			r.reader.NewResolver = func() RepositoryResolver { return NewRepositoryResolver(tc.catalog) }
			listener := rigListener(r, namespaceSubscribers{subject: subject})
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			r.scansUntil(listener, runs)
			if lists := tc.catalog.installationLists; lists < tc.least || lists > tc.most {
				t.Errorf("the topic was looked up %d times in %s, want %d to %d", lists, runs, tc.least, tc.most)
			}
			rec := r.record(subject)
			if parked := tc.catalog.err != nil; rec.parked() != parked {
				t.Errorf("the topic holds %d failures, want parked %t", rec.Failed, parked)
			}
		})
	}
}

func TestAnAnswerAfterFailedQueriesWakesParkedRecords(t *testing.T) {
	t.Parallel()
	t.Run("an outage", func(t *testing.T) {
		t.Parallel()
		parked, fresh := pullsOf("acme", 2)[0], pullsOf("acme", 2)[1]
		r := newPacedRig(t, parked)
		fails := true
		failingUntilCleared(r, &fails)
		r.runUntil(30*time.Minute, nil)
		if n := len(r.asksOf(parked)); n != FailedMost {
			t.Fatalf("the failing read was asked %d times in 30 minutes, want %d", n, FailedMost)
		}
		fails = false
		r.owe(fresh)
		r.runUntil(r.at()+time.Minute, nil)
		woken, answered := r.asksOf(parked), r.asksOf(fresh)
		if len(answered) != 1 || len(woken) != FailedMost+1 {
			t.Fatalf("after GitHub came back the new record was asked %d times and the parked one %d, want 1 and %d", len(answered), len(woken), FailedMost+1)
		}
		requireBetween(t, "the parked read after the first answer", woken[FailedMost]-answered[0], 0, QuerySpacing+lookLate)
		requireRead(t, r, parked)
	})
	t.Run("one pull request's fault", func(t *testing.T) {
		t.Parallel()
		const runs = 2 * time.Hour
		bad, good := pullsOf("acme", 2)[0], pullsOf("acme", 2)[1]
		r := newPacedRig(t, bad, good)
		r.answer = func(pulls []PullRequest) (Read, error) {
			if slices.Contains(pulls, bad) {
				return Read{Sent: true}, errors.New("502")
			}
			return r.all(pulls, Mergeable), nil
		}
		var owed time.Duration
		r.runUntil(runs, func() {
			if r.at()-owed >= 2*time.Minute {
				owed = r.at()
				r.owe(good)
			}
		})
		var alone []time.Duration
		for _, q := range r.queries {
			if q.names(bad) && len(q.pulls) == 1 {
				alone = append(alone, q.at)
			}
		}
		if len(alone) != FailedMost+1 {
			t.Fatalf("the pull request that fails was asked alone %d times in %s beside answered reads, want %d: the answers wake it no more",
				len(alone), runs, FailedMost+1)
		}
		requireBetween(t, "its hourly try", alone[FailedMost]-alone[FailedMost-1], FailedWait, FailedWait+lookLate)
	})
}

func TestAStartTriesEachWaitingRecordOnce(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T, ctx context.Context) {
		parked, unsettled := PullRequest{Owner: "acme", Repo: "r", Number: "1"}, PullRequest{Owner: "other", Repo: "r", Number: "1"}
		r := newRunRig(t)
		now := time.Now()
		holdRecords(t, r.bucket,
			Record{PullRequest: parked, Base: "main", Owed: true, OwedSeq: 3, Failed: FailedMost + 2,
				TriedAt: ms(now.Add(-10 * time.Minute)), NextReadAt: ms(now.Add(50 * time.Minute))},
			Record{PullRequest: unsettled, Base: "main", Owed: true, OwedSeq: 2, Unknown: UnknownRereads + 3,
				Unsettled: UnknownRereads + 3, UnsettledHead: "h",
				TriedAt: ms(now.Add(-2 * time.Minute)), NextReadAt: ms(now.Add(8 * time.Minute))})
		go r.run(ctx, 0, func(_ *Reader, g *runGitHub) {
			g.answer = func(pulls []PullRequest) (Read, error) {
				if slices.Contains(pulls, parked) {
					return Read{}, errors.New("502")
				}
				return readEach(pulls, Answer{State: "OPEN", Head: "h", Base: "main", Mergeable: Unknown}), nil
			}
		})
		_ = loadWait(ctx, 5*time.Minute)
		for _, p := range []PullRequest{parked, unsettled} {
			asked := r.queries(func(q runQuery) bool { return q.names(p) })
			if len(asked) != 1 || asked[0].start > QueryTimeout+lookLate {
				t.Errorf("a start asked for %s/%s#%s at %+v in 5 minutes, want once at the start", p.Owner, p.Repo, p.Number, asked)
			}
		}
	})
}

func TestANewSubscriberWakesAParkedRecord(t *testing.T) {
	t.Parallel()
	l, b, _ := newTestListener(staticSubscribers{testPR: {"s1", "s2"}})
	now := time.Unix(10_000, 0)
	l.Now = func() time.Time { return now }
	l.scanned.Store(testPR, true)
	parkedRecord := Record{PullRequest: testPR, Base: "main", Owed: true, OwedSeq: 2, Failed: FailedMost,
		TriedAt: ms(now.Add(-5 * time.Minute)), NextReadAt: ms(now.Add(55 * time.Minute)),
		Standing: &Event{Head: "h", Base: "main"}, Observed: []string{"s1"}}
	holdRecords(t, b, parkedRecord)
	if err := l.Scan(); err != nil {
		t.Fatal(err)
	}
	if rec, _ := readRecord(t, b, testPR); !rec.Due(now) {
		t.Errorf("a new subscriber left the parked record's next read at %s, want due", time.UnixMilli(rec.NextReadAt).Sub(now))
	}
	parkedRecord.Observed = []string{"s1", "s2"}
	holdRecords(t, b, parkedRecord)
	if err := l.Scan(); err != nil {
		t.Fatal(err)
	}
	if rec, _ := readRecord(t, b, testPR); rec.Due(now) {
		t.Error("a renewal by the same subscribers woke the parked record")
	}
}

func TestAWakeDuringAFailedTryKeepsItsTry(t *testing.T) {
	t.Parallel()
	t.Run("a pull request woken by a new subscriber", func(t *testing.T) {
		t.Parallel()
		began := time.Unix(100_000, 0)
		for _, woken := range []bool{false, true} {
			r := Record{PullRequest: testPR, Base: "main", Owed: true, OwedSeq: 1, Failed: FailedMost,
				TriedAt: ms(began.Add(-FailedWait)), ParkedAt: ms(began.Add(-2 * FailedWait))}
			claim := r.Take(began)
			if woken {
				r.wake(began.Add(time.Second))
			}
			ended := began.Add(2 * time.Second)
			r.GiveBack()
			r.miss(ended, claim.Seq)
			r.keepWake(began, ended)
			if due := r.Due(ended.Add(LadderWait)); due != woken {
				t.Errorf("woken %t during the try: the next try is %s after it failed, want due after %s only when woken",
					woken, time.UnixMilli(r.NextReadAt).Sub(ended), LadderWait)
			}
		}
	})
	t.Run("a topic's pull request event during its resolution", func(t *testing.T) {
		t.Parallel()
		for _, during := range []bool{false, true} {
			r := newPacedRig(t)
			listener := rigListener(r, staticSubscribers{})
			topic := testPR
			topic.TopicOnly = true
			holdRecords(t, r.bucket, Record{PullRequest: topic, Owed: true, OwedSeq: 1, Failed: FailedMost,
				TriedAt: ms(r.now.Add(-FailedWait)), ParkedAt: ms(r.now.Add(-2 * FailedWait)), NextReadAt: ms(r.now)})
			resolutions := 0
			r.reader.NewResolver = func() RepositoryResolver {
				return func(context.Context, PullRequest) ([]PullRequest, error) {
					resolutions++
					if during {
						if err := listener.Observe(context.Background(), "pull_request", pullRequestBody("synchronize", "open", "main")); err != nil {
							t.Fatal(err)
						}
					}
					r.now = r.now.Add(time.Second)
					return nil, errors.New("502")
				}
			}
			r.reader.ResolveTopics(t.Context())
			if resolutions != 1 {
				t.Fatalf("control: the parked topic was resolved %d times, want once", resolutions)
			}
			rec := r.record(topic)
			if due := rec.Due(r.now.Add(LadderWait)); due != during {
				t.Errorf("event during %t: the failed resolution left the next try %s away, want due after %s only with the event",
					during, time.UnixMilli(rec.NextReadAt).Sub(r.now), LadderWait)
			}
		}
	})
}

func TestANewBaseInAnAnswerStartsItsOwnFastReads(t *testing.T) {
	t.Parallel()
	now := time.Unix(100_000, 0)
	for _, base := range []string{"main", "release"} {
		r := Record{PullRequest: testPR, Base: "main", Owed: true, OwedSeq: 1,
			Unknown: UnknownRereads + 1, Unsettled: UnknownRereads + 1, UnsettledHead: "h"}
		r.Apply(Answer{PullRequest: testPR, State: "OPEN", Head: "h", Base: base, Mergeable: Unknown, Seq: 1}, now)
		wait := time.UnixMilli(r.NextReadAt).Sub(now)
		if fast := wait < UnknownWait; fast != (base == "release") {
			t.Errorf("an UNKNOWN answer naming base %s after the fast reads on main waits %s, want a fast read only for a new base", base, wait)
		}
	}
}

func TestTheCapsKeepTheRulingsValues(t *testing.T) {
	t.Parallel()
	if FailedMost != 6 || UnknownRereads != 6 {
		t.Errorf("FailedMost %d and UnknownRereads %d, want the rulings' 6 and 6", FailedMost, UnknownRereads)
	}
	for _, c := range []struct {
		name      string
		got, want time.Duration
	}{
		{"FailedWait", FailedWait, time.Hour},
		{"FailedWindow", FailedWindow, 24 * time.Hour},
		{"UnknownWait", UnknownWait, 10 * time.Minute},
		{"LadderWait", LadderWait, 30 * time.Second},
	} {
		if c.got != c.want {
			t.Errorf("%s is %s, want the rulings' %s", c.name, c.got, c.want)
		}
	}
}

func TestAPinnedMainRewriteOfAParkedRecordWaitsAtMostAnHour(t *testing.T) {
	t.Parallel()
	p := pullsOf("acme", 1)[0]
	r := newPacedRig(t, p)
	fails := true
	failingUntilCleared(r, &fails)
	r.runUntil(30*time.Minute, nil)
	asked := r.asksOf(p)
	if len(asked) != FailedMost || !r.record(p).parked() {
		t.Fatalf("control: the failing read was asked %d times, parked %t, want %d and parked", len(asked), r.record(p).parked(), FailedMost)
	}
	last := asked[FailedMost-1]
	dropped := rewriteKeeping(t, r.bucket, p, pinnedMainFields)
	if !slices.Contains(dropped, "failed") || !slices.Contains(dropped, "parked_at") || slices.Contains(dropped, "next_read_at") {
		t.Fatalf("control: the pinned main's rewrite dropped %v, want the failure count and the park time, and not the next read", dropped)
	}
	fails = false
	if _, _, err := update(r.bucket, p, false, func(rec *Record) error { rec.Owe("main"); return nil }); err != nil {
		t.Fatal(err)
	}
	r.runUntil(last+FailedWait+lookLate, nil)
	asked = r.asksOf(p)
	if len(asked) != FailedMost+1 || asked[FailedMost]-last > FailedWait+lookLate {
		t.Fatalf("after a pinned-main rewrite and a pinned-main event, the read was asked at %v, want once within %s of its last try", asked[FailedMost-1:], FailedWait+lookLate)
	}
	requireRead(t, r, p)
}

func TestARecoveredCatalogResolvesEachWokenTopicInItsPass(t *testing.T) {
	t.Parallel()
	one := PullRequest{Owner: "acme", Repo: "site_io", Number: "1", TopicOnly: true}
	two := PullRequest{Owner: "acme", Repo: "site_io", Number: "2", TopicOnly: true}
	canonicalOne := PullRequest{Owner: "acme", Repo: "site.io", Number: "1"}
	canonicalTwo := PullRequest{Owner: "acme", Repo: "site.io", Number: "2"}
	r := newPacedRig(t)
	catalog := &mergeCatalog{repositories: []string{"acme/site.io"}, err: errors.New("502")}
	r.reader.NewResolver = func() RepositoryResolver { return NewRepositoryResolver(catalog) }
	l := rigListener(r, staticSubscribers{one: {"s1"}, two: {"s2"}})
	for i := range FailedMost {
		r.now = r.began.Add(time.Duration(i) * LadderWait)
		if err := l.Scan(); err != nil {
			t.Fatal(err)
		}
		r.reader.ResolveTopics(t.Context())
	}
	if catalog.installationLists != FailedMost || len(r.queries) != 0 || !r.record(one).parked() || !r.record(two).parked() {
		t.Fatalf("control: the outage listed installations %d times and read %d times, want %d shared failed lists, no reads and both topics parked",
			catalog.installationLists, len(r.queries), FailedMost)
	}
	r.now = r.began.Add(5*LadderWait + time.Second)
	body := map[string]any{
		"action":       "synchronize",
		"repository":   map[string]any{"name": "site.io", "owner": map[string]any{"login": "acme"}},
		"pull_request": map[string]any{"number": float64(1), "state": "open", "base": map[string]any{"ref": "main"}},
	}
	if err := l.Observe(t.Context(), "pull_request", body); err != nil {
		t.Fatal(err)
	}
	catalog.err = nil
	r.now = r.began.Add(FailedMost * LadderWait)
	r.reader.ResolveTopics(t.Context())
	r.reader.Pass(t.Context())
	r.reader.ResolveTopics(t.Context())
	r.runUntil((FailedMost+1)*LadderWait, nil)
	if a, b := queriesNaming(r, canonicalOne), queriesNaming(r, canonicalTwo); a != 1 || b != 1 {
		t.Fatalf("after the catalog came back, #1 was read %d times and #2 %d times, want once each", a, b)
	}
	if catalog.installationLists > FailedMost+1 || len(catalog.installationsRead) > 1 || len(r.queries) > 1 {
		t.Errorf("the recovery listed installations %d times, read %d repository lists and sent %d queries, want at most main's %d, 1 and 1",
			catalog.installationLists, len(catalog.installationsRead), len(r.queries), FailedMost+1)
	}
}

// A wake that comes while a parked topic's try is in flight keeps its own try also when the
// topic's next try was already due, so the wake leaves its deadline as it was: whether the wake is
// an event of its pull request or an answer that wakes parked records.
func TestAWakeDuringATryThatWasAlreadyDueKeepsItsTry(t *testing.T) {
	t.Parallel()
	wakers := map[string]func(r *pacedRig, listener *Listener, topic PullRequest) error{
		"an event of its pull request": func(_ *pacedRig, listener *Listener, _ PullRequest) error {
			return listener.Observe(context.Background(), "pull_request", pullRequestBody("synchronize", "open", "main"))
		},
		"an answer that wakes parked records": func(r *pacedRig, _ *Listener, topic PullRequest) error {
			r.reader.wakeTopics(r.bucket, []Record{r.record(topic)})
			return nil
		},
	}
	for name, wake := range wakers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, during := range []bool{false, true} {
				r := newPacedRig(t)
				listener := rigListener(r, staticSubscribers{})
				topic := testPR
				topic.TopicOnly = true
				tried := r.now.Add(-FailedWait)
				holdRecords(t, r.bucket, Record{PullRequest: topic, Owed: true, OwedSeq: 1, Failed: FailedMost,
					TriedAt: ms(tried), ParkedAt: ms(tried.Add(-FailedWait)), NextReadAt: ms(tried.Add(LadderWait))})
				if !r.record(topic).Due(r.now) {
					t.Fatal("control: the held topic, woken before, is not due")
				}
				resolutions := 0
				r.reader.NewResolver = func() RepositoryResolver {
					return func(context.Context, PullRequest) ([]PullRequest, error) {
						resolutions++
						if during {
							if err := wake(r, listener, topic); err != nil {
								t.Fatal(err)
							}
						}
						r.now = r.now.Add(time.Second)
						return nil, errors.New("502")
					}
				}
				r.reader.ResolveTopics(t.Context())
				if resolutions != 1 {
					t.Fatalf("control: the parked topic was resolved %d times, want once", resolutions)
				}
				rec := r.record(topic)
				if due := rec.Due(r.now.Add(LadderWait)); due != during {
					t.Errorf("woken during the try %t: the failed resolution left the next try %s away, want due after %s only with the wake",
						during, time.UnixMilli(rec.NextReadAt).Sub(r.now), LadderWait)
				}
			}
		})
	}
}

// Past the window of hourly tries, a new subscriber of a parked topic wakes a try no sooner than
// an hour after its last one, as an event does, whether it comes between lookups or while a lookup
// that fails is in flight: a new subscriber each minute, or one in each lookup with the same
// subscribers renewing between them, tries the topic once an hour.
func TestNewSubscribersOfAParkedTopicPastTheWindowTryItOnceAnHour(t *testing.T) {
	t.Parallel()
	for _, during := range []bool{false, true} {
		t.Run(fmt.Sprintf("during a lookup %t", during), func(t *testing.T) {
			t.Parallel()
			r := newPacedRig(t)
			topic := testPR
			topic.TopicOnly = true
			tried := r.now.Add(-time.Minute)
			holdRecords(t, r.bucket, Record{PullRequest: topic, Owed: true, OwedSeq: 1, Failed: FailedMost, Observed: []string{"s0"},
				TriedAt: ms(tried), ParkedAt: ms(tried.Add(-FailedWindow)), NextReadAt: ms(tried.Add(FailedWait))})
			subscribers := staticSubscribers{topic: {"s0"}}
			l := rigListener(r, subscribers)
			scan := func(subscribe bool) {
				if subscribe {
					subscribers[topic] = append(slices.Clone(subscribers[topic]), fmt.Sprintf("s%d", len(subscribers[topic])))
				}
				if err := l.Scan(); err != nil {
					t.Fatal(err)
				}
			}
			var tries []time.Duration
			r.reader.NewResolver = func() RepositoryResolver {
				return func(context.Context, PullRequest) ([]PullRequest, error) {
					tries = append(tries, r.at())
					if during {
						scan(true)
					}
					return nil, errors.New("502")
				}
			}
			for r.at() < 2*FailedWait {
				r.now = r.now.Add(time.Minute)
				scan(!during)
				r.reader.ResolveTopics(t.Context())
			}
			if len(tries) != 2 {
				t.Fatalf("past the %s window, new subscribers for %s tried the parked topic at %v, want twice, an hour apart", FailedWindow, 2*FailedWait, tries)
			}
			requireBetween(t, "the wait between the tries", tries[1]-tries[0], FailedWait, FailedWait+time.Minute)
		})
	}
}
