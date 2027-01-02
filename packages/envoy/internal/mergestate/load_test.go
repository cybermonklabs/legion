package mergestate

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
)

type loadFake int

const (
	loadAtOnce loadFake = iota
	loadMeasured
	loadLate
)

type loadLoss int

const (
	losesNothing loadLoss = iota
	losesInClaims
	losesAfterAnswers
	losesAfterSecond
)

const (
	loadLossLasts    = 5 * time.Second
	loadQueryLimit   = 10 * time.Second
	loadHour         = time.Hour
	loadHourlyLimit  = 1000
	loadFiveMinutes  = 5 * time.Minute
	loadFiveMinLimit = 76
	loadLeastSpacing = 4 * time.Second
	loadMostBusy     = 35 * time.Second
)

type loadBase struct{ owner, repo, name string }

type loadBranch struct {
	name  string
	pulls int
}

type loadRepo struct {
	owner, name string
	branches    []loadBranch
	closed      int
}

type loadPush struct {
	at        time.Duration
	base      loadBase
	conflicts int
}

type loadSpan struct{ from, until time.Duration }

func (s loadSpan) holds(at time.Duration) bool {
	return s.until > s.from && s.from <= at && at < s.until
}

const loadForever = 100 * time.Hour

type loadRow struct {
	repos    []loadRepo
	pushes   []loadPush
	fake     loadFake
	unknown  bool
	fails    func(pulls []PullRequest, since time.Duration) bool
	failTook time.Duration
	order    uint64
	conflict map[PullRequest]loadSpan
	refresh  time.Duration
	dies     time.Duration
	loses    loadLoss
	runs     time.Duration
	quiet    time.Duration
}

type loadRequest struct {
	process     int
	start, end  time.Duration
	pulls       []PullRequest
	conflicting []PullRequest
}

func (r loadRequest) names(p PullRequest) bool { return slices.Contains(r.pulls, p) }

type loadResult struct {
	requests map[string][]loadRequest
	tooLarge int
	began    map[PullRequest]time.Duration
	told     map[PullRequest]time.Duration
	repeated int
	refused  int
}

func (r loadResult) delays(of func(PullRequest) bool) []time.Duration {
	var delays []time.Duration
	for p, told := range r.told {
		if began, conflicts := r.began[p]; conflicts && of(p) {
			delays = append(delays, told-began)
		}
	}
	slices.Sort(delays)
	return delays
}

func (r loadResult) asked(p PullRequest) []time.Duration {
	var at []time.Duration
	for _, request := range r.requests[p.Owner] {
		if request.names(p) {
			at = append(at, request.start)
		}
	}
	return at
}

func everyPull(PullRequest) bool { return true }

func shareOf(delays []time.Duration, share float64) time.Duration {
	if len(delays) == 0 {
		return 0
	}
	return delays[int(share*float64(len(delays)-1))].Round(time.Second)
}

func mostIn(window time.Duration, requests []loadRequest) int {
	most, first := 0, 0
	for last, request := range requests {
		for request.start-requests[first].start > window {
			first++
		}
		most = max(most, last-first+1)
	}
	return most
}

func mostBusy(window time.Duration, requests []loadRequest) time.Duration {
	var most time.Duration
	for i, request := range requests {
		var after, before time.Duration
		for _, other := range requests[i:] {
			if other.start >= request.start+window {
				break
			}
			after += min(other.end, request.start+window) - other.start
		}
		for j := i; j >= 0 && requests[j].end > request.end-window; j-- {
			before += requests[j].end - max(requests[j].start, request.end-window)
		}
		most = max(most, after, before)
	}
	return most
}

type loadBucket struct {
	mu       sync.Mutex
	revision uint64
	keys     []string
	values   map[string]memValue
	writes   *Writes
}

func (b *loadBucket) wrote(key string, value []byte) {
	if b.writes != nil && wakes(key, value) {
		b.writes.Wrote()
	}
}

func (b *loadBucket) Get(key string) ([]byte, uint64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	kept, ok := b.values[key]
	if !ok {
		return nil, 0, nats.ErrKeyNotFound
	}
	return kept.value, kept.revision, nil
}

func (b *loadBucket) GetFromLeader(key string) ([]byte, uint64, error) { return b.Get(key) }

func (b *loadBucket) Create(key string, value []byte) (uint64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.values[key]; ok {
		return 0, nats.ErrKeyExists
	}
	at, _ := slices.BinarySearch(b.keys, key)
	b.keys = slices.Insert(b.keys, at, key)
	b.revision++
	b.values[key] = memValue{value, b.revision}
	b.wrote(key, value)
	return b.revision, nil
}

func (b *loadBucket) Update(key string, value []byte, last uint64) (uint64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if kept, ok := b.values[key]; !ok || kept.revision != last {
		return 0, nats.ErrKeyRevisionMismatch
	}
	b.revision++
	b.values[key] = memValue{value, b.revision}
	b.wrote(key, value)
	return b.revision, nil
}

func (b *loadBucket) Delete(key string, revision uint64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if kept, ok := b.values[key]; ok && kept.revision <= revision {
		at, _ := slices.BinarySearch(b.keys, key)
		b.keys = slices.Delete(b.keys, at, at+1)
		delete(b.values, key)
	}
	return nil
}

func (b *loadBucket) Scan(_ context.Context, filter string, visit func(string, []byte) error) error {
	prefix, _, _ := strings.Cut(strings.TrimSuffix(filter, AllKeys), "*")
	type entry struct {
		key   string
		value []byte
	}
	b.mu.Lock()
	first, _ := slices.BinarySearch(b.keys, prefix)
	var entries []entry
	for _, key := range b.keys[first:] {
		if !strings.HasPrefix(key, prefix) {
			break
		}
		entries = append(entries, entry{key, b.values[key].value})
	}
	b.mu.Unlock()
	for _, kept := range entries {
		if err := visit(kept.key, kept.value); err != nil {
			return err
		}
	}
	return nil
}

type loadPull struct {
	seed      uint64
	base      loadBase
	closed    bool
	conflicts loadSpan
	computed  int
	ready     time.Duration
}

type loadGitHub struct {
	row      loadRow
	began    time.Time
	slots    map[string]chan struct{}
	mu       sync.Mutex
	pulls    map[PullRequest]*loadPull
	pushed   map[loadBase]int
	computes time.Duration
	requests map[string][]loadRequest
	tooLarge int
	asker    int
}

func loadWait(ctx context.Context, wait time.Duration) error {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *loadGitHub) answer(ctx context.Context, process *loadProcess, pulls []PullRequest) (map[PullRequest]Answer, error) {
	slot := g.slots[pulls[0].Owner]
	select {
	case slot <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-slot }()
	if err := loadWait(ctx, process.untilItsPhase(time.Since(g.began))); err != nil {
		return nil, err
	}
	answers, request, took, refusal := g.read(process.number, pulls)
	err := errors.Join(loadWait(ctx, took), refusal)
	g.mu.Lock()
	defer g.mu.Unlock()
	request.end = time.Since(g.began)
	g.requests[pulls[0].Owner] = append(g.requests[pulls[0].Owner], request)
	if err != nil {
		return nil, err
	}
	return answers, nil
}

func (g *loadGitHub) read(process int, pulls []PullRequest) (map[PullRequest]Answer, loadRequest, time.Duration, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Since(g.began)
	g.asker = process
	request := loadRequest{process: process, start: now, pulls: slices.Clone(pulls)}
	answers := make(map[PullRequest]Answer, len(pulls))
	unknown := 0
	for _, p := range pulls {
		kept := g.pulls[p]
		answer := Answer{PullRequest: p, State: "OPEN", Head: "h" + p.Number, Base: kept.base.name, Mergeable: Mergeable}
		pushed := g.pushed[kept.base]
		switch {
		case kept.closed:
			answer.State = "CLOSED"
		case g.row.unknown || now < kept.ready && kept.computed == pushed:
			answer.Mergeable = Unknown
		case kept.computed != pushed:
			kept.computed, kept.ready = pushed, g.readyAt(kept.seed, pushed, now)
			answer.Mergeable = Unknown
		case kept.conflicts.holds(now):
			answer.Mergeable = Conflicting
		}
		switch answer.Mergeable {
		case Unknown:
			unknown++
		case Conflicting:
			request.conflicting = append(request.conflicting, p)
		}
		answers[p] = answer
	}
	fails := g.row.fails != nil && g.row.fails(pulls, now)
	var took time.Duration
	switch {
	case fails && g.row.failTook > 0:
		took = g.row.failTook
	case g.row.fake != loadAtOnce:
		took = 400*time.Millisecond + time.Duration(unknown)*45*time.Millisecond
	}
	if took > loadQueryLimit {
		g.tooLarge++
		return nil, request, loadQueryLimit, fmt.Errorf("HTTP 502: %d pull requests to compute take more than %s", unknown, loadQueryLimit)
	}
	if fails {
		request.conflicting = nil
		return nil, request, took, errors.New("HTTP 502")
	}
	return answers, request, took, nil
}

func (g *loadGitHub) readyAt(seed uint64, pushed int, now time.Duration) time.Duration {
	switch g.row.fake {
	case loadLate:
		return now + 12*time.Second
	case loadMeasured:
		g.computes = max(g.computes, now+2500*time.Millisecond) + time.Second/30
		var late time.Duration
		switch draw := rand.New(rand.NewPCG(seed, uint64(pushed))).IntN(100); {
		case draw < 13:
			late = 18 * time.Second
		case draw < 21:
			late = 28 * time.Second
		case draw < 25:
			late = 38 * time.Second
		}
		return max(g.computes, now+late)
	}
	return now
}

func (g *loadGitHub) push(base loadBase) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pushed[base]++
}

type loadProcess struct {
	number int
	starts time.Duration
	load   *loadSimulation
	stop   context.CancelFunc
	writes int
	dead   bool
	lost   time.Duration
}

const loadPhases = 5 * time.Millisecond

func (p *loadProcess) untilItsPhase(now time.Duration) time.Duration {
	return (p.starts%loadPhases + loadPhases - now%loadPhases) % loadPhases
}

var (
	errLoadLost = errors.New("nats: connection lost")
	errLoadDead = errors.New("the process is dead")
)

func (p *loadProcess) reach(write bool) error {
	l := p.load
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Since(l.began)
	if write && l.row.loses == losesInClaims && now >= l.row.pushes[0].at {
		p.writes++
		if p.writes == 51 {
			l.loseBucket(p, now)
		}
	}
	switch {
	case p.dead:
		return errLoadDead
	case now < p.lost:
		l.refused++
		return errLoadLost
	}
	return nil
}

func (p *loadProcess) Get(key string) ([]byte, uint64, error) {
	if err := p.reach(false); err != nil {
		return nil, 0, err
	}
	return p.load.bucket.Get(key)
}

func (p *loadProcess) GetFromLeader(key string) ([]byte, uint64, error) { return p.Get(key) }

func (p *loadProcess) Create(key string, value []byte) (uint64, error) {
	if err := p.reach(true); err != nil {
		return 0, err
	}
	return p.load.bucket.Create(key, value)
}

func (p *loadProcess) Update(key string, value []byte, last uint64) (uint64, error) {
	if err := p.reach(true); err != nil {
		return 0, err
	}
	return p.load.bucket.Update(key, value, last)
}

func (p *loadProcess) Delete(key string, revision uint64) error {
	if err := p.reach(true); err != nil {
		return err
	}
	return p.load.bucket.Delete(key, revision)
}

func (p *loadProcess) Scan(ctx context.Context, filter string, visit func(string, []byte) error) error {
	if err := p.reach(false); err != nil {
		return err
	}
	return p.load.bucket.Scan(ctx, filter, visit)
}

func (p *loadProcess) ask(ctx context.Context, pulls []PullRequest) (map[PullRequest]Answer, error) {
	sent := time.Since(p.load.began)
	answers, err := p.load.github.answer(ctx, p, pulls)
	if err == nil {
		p.load.answered(p, sent, answers)
	}
	return answers, err
}

type loadStream struct {
	mu       sync.Mutex
	began    time.Time
	first    map[string]time.Duration
	repeated int
}

func (s *loadStream) Publish(env contracts.Envelope) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, told := s.first[env.DedupeKey]; told {
		s.repeated++
		return nil
	}
	s.first[env.DedupeKey] = time.Since(s.began)
	return nil
}

type loadSubscribers struct {
	sessions map[PullRequest][]string
	list     []Subscription
}

func (s *loadSubscribers) Sessions(p PullRequest) []string { return s.sessions[p] }

func (s *loadSubscribers) Subscriptions() ([]Subscription, error) { return s.list, nil }

type loadSimulation struct {
	row       loadRow
	began     time.Time
	bucket    *loadBucket
	github    *loadGitHub
	stream    *loadStream
	sessions  *loadSubscribers
	listener  *Listener
	processes []*loadProcess

	mu       sync.Mutex
	hasLost  bool
	conflict map[PullRequest]time.Duration
	refused  int
}

func (l *loadSimulation) loseBucket(p *loadProcess, now time.Duration) {
	if !l.hasLost {
		l.hasLost, p.lost = true, now+loadLossLasts
	}
}

func (l *loadSimulation) answered(p *loadProcess, sent time.Duration, answers map[PullRequest]Answer) {
	if l.row.loses != losesAfterAnswers && l.row.loses != losesAfterSecond || sent < l.row.pushes[0].at {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Since(l.began)
	loses := l.row.loses == losesAfterAnswers
	for pull, answer := range answers {
		if answer.Mergeable != Conflicting {
			continue
		}
		if first, seen := l.conflict[pull]; !seen {
			l.conflict[pull] = now
		} else if now-first >= ConfirmWait {
			loses = true
		}
	}
	if loses {
		l.loseBucket(p, now)
	}
}

func newLoadSimulation(t *testing.T, row loadRow) *loadSimulation {
	t.Helper()
	began := time.Now()
	l := &loadSimulation{
		row: row, began: began,
		bucket:   &loadBucket{values: map[string]memValue{}, writes: &Writes{}},
		github:   &loadGitHub{row: row, began: began, slots: map[string]chan struct{}{}, pulls: map[PullRequest]*loadPull{}, pushed: map[loadBase]int{}, requests: map[string][]loadRequest{}},
		stream:   &loadStream{began: began, first: map[string]time.Duration{}},
		sessions: &loadSubscribers{sessions: map[PullRequest][]string{}},
		conflict: map[PullRequest]time.Duration{},
	}
	l.listener = &Listener{Bucket: l.bucket, Subscribers: l.sessions, Publisher: l.stream, Log: slog.New(slog.DiscardHandler)}
	for number, starts := range []time.Duration{1700300 * time.Microsecond, 4300700 * time.Microsecond} {
		l.processes = append(l.processes, &loadProcess{number: number, starts: starts, load: l})
	}
	for _, repo := range row.repos {
		l.github.slots[repo.owner] = make(chan struct{}, 1)
		number := 0
		add := func(base string, pulls int, closed bool) []PullRequest {
			var added []PullRequest
			for range pulls {
				number++
				added = append(added, l.add(t, PullRequest{Owner: repo.owner, Repo: repo.name, Number: strconv.Itoa(number)}, base, closed))
			}
			return added
		}
		for _, branch := range repo.branches {
			l.drawConflicts(t, loadBase{repo.owner, repo.name, branch.name}, add(branch.name, branch.pulls, false))
		}
		add(repo.branches[0].name, repo.closed, true)
	}
	for p, span := range row.conflict {
		l.github.pulls[p].conflicts = span
	}
	return l
}

func (l *loadSimulation) add(t *testing.T, p PullRequest, base string, closed bool) PullRequest {
	t.Helper()
	session := "s-" + p.Repo + "-" + p.Number
	l.github.pulls[p] = &loadPull{seed: uint64(len(l.github.pulls)), base: loadBase{p.Owner, p.Repo, base}, closed: closed}
	l.sessions.sessions[p] = []string{session}
	l.sessions.list = append(l.sessions.list, Subscription{PullRequest: p, Sessions: []string{session}})
	l.listener.scanned.Store(p, true)
	kept := Record{PullRequest: p, Base: base, Owed: l.row.unknown, OwedSeq: 1, Observed: []string{session}, InterestUntil: ms(l.began.Add(3 * time.Hour))}
	if closed {
		kept.Closed, kept.ClosedAt = true, ms(l.began)
	}
	value, err := encode(kept)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.bucket.Create(Key(p), value); err != nil {
		t.Fatal(err)
	}
	return p
}

func (l *loadSimulation) drawConflicts(t *testing.T, base loadBase, pulls []PullRequest) {
	t.Helper()
	pulls = slices.DeleteFunc(pulls, func(p PullRequest) bool { _, named := l.row.conflict[p]; return named })
	draw := rand.New(rand.NewPCG(l.row.order, 5))
	draw.Shuffle(len(pulls), func(i, j int) { pulls[i], pulls[j] = pulls[j], pulls[i] })
	for _, push := range l.row.pushes {
		if push.base != base {
			continue
		}
		if push.conflicts > len(pulls) {
			t.Fatalf("the pushes to %v begin more conflicts than it has pull requests", base)
		}
		for _, p := range pulls[:push.conflicts] {
			l.github.pulls[p].conflicts = loadSpan{push.at, loadForever}
		}
		pulls = pulls[push.conflicts:]
	}
}

func (l *loadSimulation) push(ctx context.Context, base loadBase) error {
	l.github.push(base)
	return l.listener.Observe(ctx, "push", map[string]any{
		"ref":        "refs/heads/" + base.name,
		"repository": map[string]any{"name": base.repo, "owner": map[string]any{"login": base.owner}},
	})
}

func (l *loadSimulation) killTheReadingProcess() {
	l.github.mu.Lock()
	reading := l.processes[l.github.asker]
	l.github.mu.Unlock()
	l.mu.Lock()
	reading.dead = true
	l.mu.Unlock()
	reading.stop()
}

func (l *loadSimulation) result() loadResult {
	result := loadResult{requests: l.github.requests, tooLarge: l.github.tooLarge, repeated: l.stream.repeated, refused: l.refused,
		began: map[PullRequest]time.Duration{}, told: map[PullRequest]time.Duration{}}
	for p, kept := range l.github.pulls {
		if kept.conflicts.until > kept.conflicts.from {
			result.began[p] = kept.conflicts.from
		}
		copied := Copy(p, Event{Head: "h" + p.Number, Base: kept.base.name}, l.sessions.sessions[p][0])
		if at, told := l.stream.first[copied.DedupeKey]; told {
			result.told[p] = at
		}
	}
	return result
}

func runLoad(t *testing.T, row loadRow) loadResult {
	t.Helper()
	defer debug.SetGCPercent(debug.SetGCPercent(500))
	row.pushes = slices.SortedStableFunc(slices.Values(row.pushes), func(a, b loadPush) int { return cmp.Compare(a.at, b.at) })
	var result loadResult
	synctest.Test(t, func(t *testing.T) {
		load := newLoadSimulation(t, row)
		var running sync.WaitGroup
		defer running.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		if !row.unknown {
			running.Go(func() { load.listener.Run(ctx) })
		}
		running.Go(func() { load.listener.RunPushes(ctx) })
		shared := &loadShared{}
		for _, process := range load.processes {
			ctx, stop := context.WithCancel(ctx)
			process.stop = stop
			running.Go(func() {
				if loadWait(ctx, process.starts) == nil {
					runLoadReader(ctx, process, shared)
				}
			})
		}
		type event struct {
			at     time.Duration
			happen func() error
		}
		var events []event
		for _, push := range row.pushes {
			events = append(events, event{push.at, func() error { return load.push(ctx, push.base) }})
		}
		if row.refresh > 0 {
			events = append(events, event{row.refresh, func() error { return load.listener.RefreshSubscribed(ctx) }})
		}
		if row.dies > 0 {
			events = append(events, event{row.dies, func() error { load.killTheReadingProcess(); return nil }})
		}
		slices.SortStableFunc(events, func(a, b event) int { return cmp.Compare(a.at, b.at) })
		for _, event := range events {
			synctest.Sleep(time.Until(load.began.Add(event.at)))
			if err := event.happen(); err != nil {
				t.Fatal(err)
			}
		}
		synctest.Sleep(time.Until(load.began.Add(row.runs + row.quiet)))
		cancel()
		running.Wait()
		result = load.result()
	})
	return result
}

func checkHourlyLimit(t *testing.T, row loadRow, result loadResult, owner string, least int) {
	t.Helper()
	requests := result.requests[owner]
	during := slices.DeleteFunc(slices.Clone(requests), func(r loadRequest) bool { return r.start >= row.runs })
	mostInHour, mostInFive := mostIn(loadHour, requests), mostIn(loadFiveMinutes, requests)
	t.Logf("%s: %d requests while the pushes came, at most %d in any hour and %d in any 5 minutes", owner, len(during), mostInHour, mostInFive)
	if mostInHour > loadHourlyLimit {
		t.Errorf("%d requests of one installation in an hour, over the limit of %d", mostInHour, loadHourlyLimit)
	}
	if mostInFive > loadFiveMinLimit {
		t.Errorf("%d requests of one installation in 5 minutes, over the %d that the pace gives", mostInFive, loadFiveMinLimit)
	}
	nearest := loadForever
	for i := 1; i < len(requests); i++ {
		nearest = min(nearest, requests[i].start-requests[i-1].start)
	}
	if nearest < loadLeastSpacing {
		t.Errorf("two requests of one installation started %s apart, under %s", nearest, loadLeastSpacing)
	}
	if len(during) < least {
		t.Errorf("%d requests while the pushes came, under the %d of a reader that always has something to ask", len(during), least)
	}
	if len(during) == 0 || during[len(during)-1].start < row.runs-30*time.Second {
		t.Errorf("no request came in the last 30 s of the pushes' %s", row.runs)
	}
}

func checkOneNoticeEach(t *testing.T, result loadResult) {
	t.Helper()
	var untold, wrong []string
	for p := range result.began {
		if _, told := result.told[p]; !told {
			untold = append(untold, p.Repo+"#"+p.Number)
		}
	}
	for p := range result.told {
		if _, conflicts := result.began[p]; !conflicts {
			wrong = append(wrong, p.Repo+"#"+p.Number)
		}
	}
	if len(untold) > 0 || len(wrong) > 0 || result.repeated > 0 {
		t.Errorf("of %d conflicting heads %d had no notice (%v), %d heads with no conflict had one (%v), and %d notices came again",
			len(result.began), len(untold), untold[:min(5, len(untold))], len(wrong), wrong[:min(5, len(wrong))], result.repeated)
	}
}

func checkQueryTime(t *testing.T, result loadResult) {
	t.Helper()
	for owner, requests := range result.requests {
		busy := mostBusy(time.Minute, requests)
		t.Logf("%s: %d requests, at most %d in any hour and %.1f s of query time in any 60 s", owner, len(requests), mostIn(loadHour, requests), busy.Seconds())
		if busy > loadMostBusy {
			t.Errorf("the queries of %s took %.1f s of some 60 s, over the limit of %.0f s", owner, busy.Seconds(), loadMostBusy.Seconds())
		}
	}
	if result.tooLarge > 0 {
		t.Errorf("GitHub ended %d queries because they were too large", result.tooLarge)
	}
}

var (
	loadMain  = loadBase{"cybermonklabs", "legion", "main"}
	loadSide  = loadBase{"cybermonklabs", "legion", "side"}
	loadOther = loadBase{"theorem-labs", "agent-infra", "main"}
)

func watchedToday() []loadRepo {
	return []loadRepo{{owner: loadMain.owner, name: loadMain.repo, branches: []loadBranch{{loadMain.name, 382}, {loadSide.name, 76}}}}
}

func watchedTenfold() []loadRepo {
	return []loadRepo{{owner: loadMain.owner, name: loadMain.repo, branches: []loadBranch{{loadMain.name, 4580}}}}
}

func legionPull(number int) PullRequest {
	return PullRequest{Owner: loadMain.owner, Repo: loadMain.repo, Number: strconv.Itoa(number)}
}

func pushesTo(base loadBase, conflicts int, at ...time.Duration) []loadPush {
	pushes := make([]loadPush, 0, len(at))
	for _, moment := range at {
		pushes = append(pushes, loadPush{at: moment, base: base, conflicts: conflicts})
	}
	return pushes
}

func randomSeconds(count int, within time.Duration) []time.Duration {
	draw := rand.New(rand.NewPCG(1, 7))
	at := make([]time.Duration, 0, count)
	for range count {
		at = append(at, time.Duration(draw.Int64N(int64(within/time.Second)))*time.Second)
	}
	slices.Sort(at)
	return at
}

const loadPushesTime = 5 * time.Minute

func tenTimesThePushes() loadRow {
	return loadRow{repos: watchedTenfold(), pushes: pushesTo(loadMain, 2, randomSeconds(129, loadPushesTime)...), runs: loadPushesTime}
}

//nolint:paralleltest // runLoad sets the process's garbage collector (debug.SetGCPercent).
func TestMergeStateReadsKeepTheirHourlyLimitWhenEachAnswerIsUnknown(t *testing.T) {
	row := loadRow{repos: watchedTenfold(), unknown: true, runs: time.Hour}
	result := runLoad(t, row)
	checkHourlyLimit(t, row, result, loadMain.owner, 450)
	var settling time.Duration
	for answers := 1; answers <= UnknownRereads; answers++ {
		settling += settleStep(answers)
	}
	most := UnknownRereads + 1 + int((row.runs-settling)/UnknownWait)
	reads := map[PullRequest][]time.Duration{}
	for _, request := range result.requests[loadMain.owner] {
		for _, p := range request.pulls {
			if request.start < row.runs {
				reads[p] = append(reads[p], request.start)
			}
		}
	}
	for p, at := range reads {
		if len(at) > most {
			t.Errorf("#%s was read %d times in %s of UNKNOWN answers, want at most %d", p.Number, len(at), row.runs, most)
		}
		for i := UnknownRereads; i+1 < len(at); i++ {
			if gap := at[i+1] - at[i]; gap < UnknownWait {
				t.Errorf("#%s was read again %s after its read %d, under the %s after its %d fast reads", p.Number, gap, i+1, UnknownWait, UnknownRereads+1)
				break
			}
		}
	}
}

//nolint:paralleltest // runLoad sets the process's garbage collector (debug.SetGCPercent).
func TestMergeStateReadsKeepTheirHourlyLimitAtTenTimesThePushes(t *testing.T) {
	row := tenTimesThePushes()
	row.quiet = 30 * time.Minute
	result := runLoad(t, row)
	checkHourlyLimit(t, row, result, loadMain.owner, 60)
	checkOneNoticeEach(t, result)
}

//nolint:paralleltest // runLoad sets the process's garbage collector (debug.SetGCPercent).
func TestMergeStateReadsKeepTheirHourlyLimitAtTwentyTimesThePushes(t *testing.T) {
	row := tenTimesThePushes()
	row.pushes = pushesTo(loadMain, 2, randomSeconds(258, loadPushesTime)...)
	checkHourlyLimit(t, row, runLoad(t, row), loadMain.owner, 60)
}

func overManyRepositories(pushes int) loadRow {
	row := loadRow{runs: loadPushesTime}
	at := randomSeconds(pushes, loadPushesTime)
	const repos, pulls = 190, 3410
	for i := range repos {
		size := pulls / repos
		if i < pulls%repos {
			size++
		}
		repo := loadRepo{owner: loadOther.owner, name: "repo-" + strconv.Itoa(i), branches: []loadBranch{{"main", size}}}
		row.repos = append(row.repos, repo)
	}
	for i, moment := range at {
		row.pushes = append(row.pushes, loadPush{at: moment, base: loadBase{loadOther.owner, "repo-" + strconv.Itoa(i*7%repos), "main"}})
	}
	return row
}

//nolint:paralleltest // runLoad sets the process's garbage collector (debug.SetGCPercent).
func TestMergeStateReadsKeepTheirHourlyLimitOverManyRepositories(t *testing.T) {
	row := overManyRepositories(129)
	checkHourlyLimit(t, row, runLoad(t, row), loadOther.owner, 60)
}

//nolint:paralleltest // runLoad sets the process's garbage collector (debug.SetGCPercent).
func TestMergeStateReadsKeepTheirHourlyLimitOverManyRepositoriesAtTwice(t *testing.T) {
	row := overManyRepositories(258)
	checkHourlyLimit(t, row, runLoad(t, row), loadOther.owner, 60)
}

//nolint:paralleltest // runLoad sets the process's garbage collector (debug.SetGCPercent).
func TestMergeStateReadsKeepTheirHourlyLimitWithAPullRequestThatAlwaysFails(t *testing.T) {
	row := tenTimesThePushes()
	bad := legionPull(57)
	row.fails = func(pulls []PullRequest, _ time.Duration) bool { return slices.Contains(pulls, bad) }
	result := runLoad(t, row)
	checkHourlyLimit(t, row, result, loadMain.owner, 60)
	if len(result.asked(bad)) == 0 {
		t.Errorf("no query named #%s, which always fails", bad.Number)
	}
}

//nolint:paralleltest // runLoad sets the process's garbage collector (debug.SetGCPercent).
func TestManyThatFailLeaveTheOthersTheirTurn(t *testing.T) {
	const least = 60
	fails := func(p PullRequest) bool {
		return p.Owner == loadMain.owner && (strings.HasSuffix(p.Number, "0") || strings.HasSuffix(p.Number, "5"))
	}
	row := recordedHour()
	row.order, row.failTook = 1, 10*time.Second
	row.fails = func(pulls []PullRequest, _ time.Duration) bool { return slices.ContainsFunc(pulls, fails) }
	told := runLoad(t, row).delays(func(p PullRequest) bool { return !fails(p) })
	t.Logf("%d conflicts told beside every fifth pull request that fails, half of them within %s", len(told), shareOf(told, 0.5))
	if len(told) < least {
		t.Errorf("%d conflicts were told, want at least %d", len(told), least)
	}
}

//nolint:paralleltest // runLoad sets the process's garbage collector (debug.SetGCPercent).
func TestMergeStateReadsKeepTheirHourlyLimitWhenEveryQueryFails(t *testing.T) {
	row := tenTimesThePushes()
	row.fails = func(_ []PullRequest, since time.Duration) bool { return since >= time.Minute && since < 4*time.Minute }
	checkHourlyLimit(t, row, runLoad(t, row), loadMain.owner, 55)
}

//nolint:paralleltest // runLoad sets the process's garbage collector (debug.SetGCPercent).
func TestMergeStateReadsKeepTheirHourlyLimitAtAListenerStart(t *testing.T) {
	row := tenTimesThePushes()
	row.repos[0].closed, row.refresh = 7430, 2*time.Minute
	checkHourlyLimit(t, row, runLoad(t, row), loadMain.owner, 60)
}

//nolint:paralleltest // runLoad sets the process's garbage collector (debug.SetGCPercent).
func TestMergeStateReadsKeepTheirHourlyLimitWhenTheReaderStops(t *testing.T) {
	row := tenTimesThePushes()
	row.dies, row.quiet = 2*time.Minute, 30*time.Minute
	result := runLoad(t, row)
	checkHourlyLimit(t, row, result, loadMain.owner, 50)
	checkOneNoticeEach(t, result)
	requests := result.requests[loadMain.owner]
	after := slices.IndexFunc(requests, func(r loadRequest) bool { return r.start >= row.dies })
	if after < 1 || requests[after].process == requests[after-1].process {
		t.Fatalf("request %d of %d is the first after the reader stopped, and the other process did not send it", after, len(requests))
	}
	if first := requests[after].start; first > row.dies+70*time.Second {
		t.Errorf("the other process asked first %s after the reader stopped, over 70 s", first-row.dies)
	}
}

func recordedPushes(until time.Duration) []time.Duration {
	var at []time.Duration
	for _, second := range recordedSeconds {
		if moment := time.Duration(second) * time.Second; moment < until {
			at = append(at, moment)
		}
	}
	return at
}

var recordedSeconds = []int{
	2, 16, 21, 32, 37, 49, 54, 62, 70, 76, 94, 101, 109, 118, 123, 137, 150, 173, 189, 208,
	331, 354, 370, 389, 405, 448, 465, 481, 499, 597, 626, 651, 671, 691, 708, 725, 748, 767, 787, 813,
	1006, 1087, 1103, 1120, 1138, 1153, 1171, 1189, 1205, 1221, 1237, 1252, 1267, 1283, 1299, 1317, 1333, 1349, 1439, 1458,
	1475, 1492, 1508, 1527, 1551, 1570, 1586, 1602, 1634, 1650, 1667, 1688, 1743, 1759, 1776, 1792, 1809, 1825, 1841, 1860,
	1881, 1897, 1922, 1940, 1959, 1977, 2001, 2018, 2113, 2130, 2159, 2179, 2196, 2215, 2234, 2249, 2265, 2283, 2300, 2318,
	2394, 2413, 2430, 2446, 2462, 2479, 2493, 2509, 2529, 2545, 2565, 2585, 2600, 2619, 2629, 2634, 2663, 2690, 2711, 2733,
	2757, 2777, 2797, 2833, 2851, 2870, 2890, 2908, 2926, 2946, 3051, 3071, 3089, 3110, 3130, 3155, 3172, 3190, 3208, 3227,
	3245, 3267, 3284, 3302, 3398, 3416, 3435, 3453, 3475, 3493, 3510, 3528, 3548, 3572, 3592,
}

func recordedHour() loadRow {
	return loadRow{repos: watchedToday(), pushes: pushesTo(loadMain, 1, recordedPushes(time.Hour)...), fake: loadMeasured, runs: time.Hour, quiet: 30 * time.Minute}
}

const (
	beforeMiddle            = 8*time.Minute + 56*time.Second
	beforeNineInTen         = 15*time.Minute + 41*time.Second
	beforeMiddleWhenLate    = 8*time.Minute + 36*time.Second
	beforeNineInTenWhenLate = 15*time.Minute + 18*time.Second
)

func checkRecordedHour(t *testing.T, fake loadFake, beforeMiddle, beforeNineInTen time.Duration) {
	t.Helper()
	var delays []time.Duration
	for order := range uint64(3) {
		row := recordedHour()
		row.fake, row.order = fake, order+1
		result := runLoad(t, row)
		checkQueryTime(t, result)
		checkOneNoticeEach(t, result)
		delays = append(delays, result.delays(everyPull)...)
	}
	slices.Sort(delays)
	middle, nineInTen := shareOf(delays, 0.5), shareOf(delays, 0.9)
	t.Logf("%d notices: middle %s, 9 of 10 within %s, longest %s", len(delays), middle, nineInTen, shareOf(delays, 1))
	if middle > beforeMiddle || nineInTen > beforeNineInTen {
		t.Errorf("the middle notice came after %s and 9 of 10 within %s, later than the %s and %s of the reader before the pace", middle, nineInTen, beforeMiddle, beforeNineInTen)
	}
}

//nolint:paralleltest // runLoad sets the process's garbage collector (debug.SetGCPercent).
func TestMergeStateNoticesComeInTimeInARecordedHour(t *testing.T) {
	checkRecordedHour(t, loadMeasured, beforeMiddle, beforeNineInTen)
}

//nolint:paralleltest // runLoad sets the process's garbage collector (debug.SetGCPercent).
func TestMergeStateNoticesComeInTimeInARecordedHourWhenGitHubIsLate(t *testing.T) {
	checkRecordedHour(t, loadLate, beforeMiddleWhenLate, beforeNineInTenWhenLate)
}

func checkDelays(t *testing.T, what string, delays []time.Duration, count int, within time.Duration) {
	t.Helper()
	t.Logf("%s: %d notices, middle %s, longest %s", what, len(delays), shareOf(delays, 0.5), shareOf(delays, 1))
	if len(delays) != count || delays[len(delays)-1] > within {
		t.Errorf("%s: %d notices, the longest after %s; want %d within %s", what, len(delays), shareOf(delays, 1), count, within)
	}
}

//nolint:paralleltest // runLoad sets the process's garbage collector (debug.SetGCPercent).
func TestMergeStateNoticesComeInTimeOnAQuietBase(t *testing.T) {
	row := recordedHour()
	row.repos = append(row.repos, loadRepo{owner: loadOther.owner, name: loadOther.repo, branches: []loadBranch{{loadOther.name, 213}}})
	row.pushes = append(row.pushes, slices.Concat(pushesTo(loadSide, 38, 30*time.Minute), pushesTo(loadOther, 50, 30*time.Minute))...)
	result := runLoad(t, row)
	checkQueryTime(t, result)
	checkOneNoticeEach(t, result)
	checkDelays(t, "the quiet base", result.delays(func(p PullRequest) bool {
		number, _ := strconv.Atoi(p.Number)
		return p.Owner == loadMain.owner && number > 382
	}), 38, 5*time.Minute)
	checkDelays(t, "the second installation", result.delays(func(p PullRequest) bool { return p.Owner == loadOther.owner }), 50, 5*time.Minute)
}

func saidConflicting(result loadResult, p PullRequest) []time.Duration {
	var at []time.Duration
	for _, request := range result.requests[p.Owner] {
		if slices.Contains(request.conflicting, p) {
			at = append(at, request.end)
		}
	}
	return at
}

//nolint:paralleltest // runLoad sets the process's garbage collector (debug.SetGCPercent).
func TestMergeStateNoticesComeInTimeInsideTheMinute(t *testing.T) {
	const push = 10 * time.Minute
	p := legionPull(406)
	row := loadRow{repos: watchedToday(), pushes: pushesTo(loadSide, 0, push), fake: loadMeasured, runs: push, quiet: 10 * time.Minute,
		conflict: map[PullRequest]loadSpan{p: {push, loadForever}}}
	alone := saidConflicting(runLoad(t, row), p)
	if len(alone) == 0 {
		t.Fatal("GitHub never answered CONFLICTING")
	}
	first := alone[0]
	again, ends := (first + 40*time.Second).Truncate(time.Second), (first + 58*time.Second).Truncate(time.Second)
	row.pushes = pushesTo(loadSide, 0, push, again, ends)
	row.conflict = map[PullRequest]loadSpan{p: {push, ends}}
	result := runLoad(t, row)
	checkQueryTime(t, result)
	said := saidConflicting(result, p)
	if len(said) != 2 || said[1]-said[0] >= ConfirmWait {
		t.Fatalf("GitHub answered CONFLICTING at %v, and the row needs two answers less than %s apart", said, ConfirmWait)
	}
	t.Logf("GitHub answered CONFLICTING twice, %s apart", said[1]-said[0])
	if asked := result.asked(p); asked[len(asked)-1] < ends {
		t.Errorf("the reader did not ask again after the conflict ended at %s: %v", ends, asked)
	}
	if len(result.told) != 0 {
		t.Errorf("a conflict that GitHub did not confirm for %s gave a notice: %v", ConfirmWait, result.told)
	}
}

func checkOneThatAlwaysFails(t *testing.T, repos []loadRepo, bad PullRequest, beside map[PullRequest]loadSpan, conflicts int) (third, next time.Duration, result loadResult) {
	t.Helper()
	const first, second, answersAt = 10 * time.Minute, 28 * time.Minute, 80 * time.Minute
	const end, longestGap, ownNotice = answersAt + FailedWait + 15*time.Minute, FailedWait + time.Minute, FailedWait + 5*time.Minute
	row := loadRow{repos: repos, fake: loadMeasured, failTook: loadQueryLimit, order: 1, runs: 50 * time.Minute, conflict: maps.Clone(beside)}
	row.conflict[bad] = loadSpan{first, loadForever}
	row.pushes = slices.Concat(pushesTo(loadMain, conflicts-len(beside), first), pushesTo(loadMain, conflicts, second))
	row.fails = func(pulls []PullRequest, since time.Duration) bool {
		return since < answersAt && slices.Contains(pulls, bad)
	}
	without := runLoad(t, row).asked(bad)
	third = 48 * time.Minute
	if i := slices.IndexFunc(without, func(at time.Duration) bool { return at > 40*time.Minute }); i >= 0 {
		third = (without[i] - 2*time.Second).Truncate(time.Second)
	}
	row.pushes = append(row.pushes, pushesTo(loadMain, conflicts, third)...)
	row.runs = end
	result = runLoad(t, row)
	checkQueryTime(t, result)
	checkOneNoticeEach(t, result)
	asked := result.asked(bad)
	before := func(at []time.Duration) []time.Duration {
		return slices.DeleteFunc(slices.Clone(at), func(at time.Duration) bool { return at >= third })
	}
	if !slices.Equal(before(asked), before(without)) {
		t.Errorf("up to the third push at %s the two runs asked for #%s at other times, so the push did not come at the worst moment:\n%v\n%v", third, bad.Number, before(without), before(asked))
	}
	var longest time.Duration
	for i := 0; i < len(asked) && asked[i] < answersAt; i++ {
		until := row.runs
		if i+1 < len(asked) {
			until = asked[i+1]
		}
		longest = max(longest, until-asked[i])
		if asked[i] < third && until >= third {
			next = until
		}
	}
	var others time.Duration
	for p, told := range result.told {
		if p != bad {
			others = max(others, told-result.began[p])
			if told >= answersAt {
				t.Errorf("#%s heard of its conflict at %s, only after #%s stopped failing", p.Number, told, bad.Number)
			}
		}
	}
	own := result.told[bad] - answersAt
	t.Logf("third push at %s, next ask %s after it; the others within %s; the longest gap between two asks %s; its own notice %s after its last failure", third, next-third, others, longest, own)
	if longest > longestGap {
		t.Errorf("#%s was not asked for %s, over %s", bad.Number, longest, longestGap)
	}
	checkParkedAsks(t, result.requests[loadMain.owner], bad, row.pushes, answersAt)
	if own < 0 || own > ownNotice {
		t.Errorf("#%s heard of its own conflict %s after its reads stopped failing, want within %s", bad.Number, own, ownNotice)
	}
	return third, next, result
}

func checkParkedAsks(t *testing.T, requests []loadRequest, bad PullRequest, pushes []loadPush, until time.Duration) {
	t.Helper()
	var asked []time.Duration
	var last time.Duration
	alone := 0
	for _, request := range requests {
		if !request.names(bad) || request.start >= until {
			continue
		}
		if alone >= FailedMost {
			asked = append(asked, request.start)
		}
		if len(request.pulls) == 1 {
			alone++
			if alone == FailedMost {
				last = request.start
			}
		}
	}
	if alone < FailedMost {
		t.Fatalf("#%s was asked alone %d times before %s, want %d or more", bad.Number, alone, until, FailedMost)
	}
	recovery, used := 1, 0
	for _, at := range asked {
		pushed := slices.ContainsFunc(pushes[used:], func(push loadPush) bool { return push.at > last && push.at <= at })
		switch {
		case at-last >= FailedWait:
		case pushed:
			used = slices.IndexFunc(pushes, func(push loadPush) bool { return push.at > at })
			if used < 0 {
				used = len(pushes)
			}
		case recovery > 0:
			recovery--
		default:
			t.Errorf("#%s was asked at %s, %s after its last ask, after its %d failures alone: no push came between, no hour passed, and its one try after an answer was spent",
				bad.Number, at, at-last, FailedMost)
		}
		last = at
	}
}

//nolint:paralleltest // runLoad sets the process's garbage collector (debug.SetGCPercent).
func TestMergeStateNoticesComeInTimeWithOneThatAlwaysFails(t *testing.T) {
	bad := legionPull(57)
	beside := map[PullRequest]loadSpan{legionPull(58): {10 * time.Minute, loadForever}}
	third, next, result := checkOneThatAlwaysFails(t, watchedToday(), bad, beside, 20)
	if !slices.ContainsFunc(result.requests[loadMain.owner], func(r loadRequest) bool { return r.start >= third && r.start < next && !r.names(bad) }) {
		t.Errorf("no query without #%s came between the third push at %s and its next ask at %s, so the push did not hold it back", bad.Number, third, next)
	}
}

//nolint:paralleltest // runLoad sets the process's garbage collector (debug.SetGCPercent).
func TestMergeStateNoticesComeInTimeWithOneThatAlwaysFailsAmongEight(t *testing.T) {
	repos := []loadRepo{{owner: loadMain.owner, name: loadMain.repo, branches: []loadBranch{{loadMain.name, 8}}}}
	checkOneThatAlwaysFails(t, repos, legionPull(7), map[PullRequest]loadSpan{}, 2)
}

//nolint:paralleltest // runLoad sets the process's garbage collector (debug.SetGCPercent).
func TestMergeStateNoticesComeInTimeAfterTenMinutesOfFailures(t *testing.T) {
	const from, until = 20 * time.Minute, 30 * time.Minute
	row := loadRow{repos: watchedToday(), pushes: pushesTo(loadMain, 2, recordedPushes(25*time.Minute)...), fake: loadMeasured, order: 1, runs: until, quiet: 30 * time.Minute,
		fails: func(_ []PullRequest, since time.Duration) bool { return since >= from && since < until }}
	result := runLoad(t, row)
	checkQueryTime(t, result)
	checkOneNoticeEach(t, result)
	var last time.Duration
	for _, told := range result.told {
		last = max(last, told)
	}
	t.Logf("%d notices, the last one %s after the failures ended", len(result.told), last-until)
}

func checkNATSLost(t *testing.T, loses loadLoss) {
	t.Helper()
	row := loadRow{repos: watchedToday(), pushes: pushesTo(loadMain, 40, 10*time.Minute), fake: loadMeasured, order: 1, loses: loses, runs: 10 * time.Minute, quiet: 20 * time.Minute}
	result := runLoad(t, row)
	checkQueryTime(t, result)
	checkOneNoticeEach(t, result)
	if result.refused == 0 {
		t.Fatal("the reading process lost no call to the bucket")
	}
	checkDelays(t, fmt.Sprintf("after %d refused calls", result.refused), result.delays(everyPull), 40, 5*time.Minute)
}

//nolint:paralleltest // runLoad sets the process's garbage collector (debug.SetGCPercent).
func TestMergeStateNoticesComeInTimeWhenNATSIsLostInTheClaims(t *testing.T) {
	checkNATSLost(t, losesInClaims)
}

//nolint:paralleltest // runLoad sets the process's garbage collector (debug.SetGCPercent).
func TestMergeStateNoticesComeInTimeWhenNATSIsLostAfterTheAnswers(t *testing.T) {
	checkNATSLost(t, losesAfterAnswers)
}

//nolint:paralleltest // runLoad sets the process's garbage collector (debug.SetGCPercent).
func TestMergeStateNoticesComeInTimeWhenNATSIsLostAfterTheSecondAnswers(t *testing.T) {
	checkNATSLost(t, losesAfterSecond)
}
