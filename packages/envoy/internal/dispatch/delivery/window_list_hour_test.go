package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

const hourPage = 3

const (
	hourOpen        = 10 * openPulls * hourPage / 100
	hourApproved    = 4060 * hourPage / 100
	hourSecondOpen  = 2100 * hourPage / 100
	hourApprovals   = 1020
	hourRepairs     = 72
	hourMostRepairs = 180

	hourReadBound = 20 * time.Minute
)

var hourFigures = map[string]int{"part": 560, "repairs and conflicts": 112, "queue and CODEOWNERS": 28, "start": 86, "approval check asks": 60}

type hourCase struct {
	approvalCheck bool
	mergeState    bool
	page          time.Duration
	from          time.Duration
	bursts        []int
	both          bool
	otherFirst    bool
	hours         int
}

func (c hourCase) second() int {
	if c.both {
		return max(hourSecondOpen, hourMostRepairs)
	}
	return hourSecondOpen
}

type hourRecord struct {
	readAt, complete, started time.Time
	cursor                    string
}

type hourEvent struct {
	at    time.Time
	apply func()
}

type hourCalls struct{ queries, points int }

type hourRig struct {
	*partsRig
	hourCase
	pulls  map[string][]map[string]any
	events []hourEvent
	due    time.Time
	begin  time.Time
	woken  bool
	base   int

	running      bool
	inPass       bool
	cutting      bool
	logged       *hourLog
	cut          int
	stop         context.CancelFunc
	conflicts    int
	asked        bool
	calls        map[string]hourCalls
	passes       int
	serving      sync.Mutex
	startQueries int

	lastBulk  time.Duration
	sweepLeft int
	sweepAt   time.Time
	minute    time.Time
	minuteUse time.Duration

	began     time.Time
	seen      map[string]hourRecord
	readAt    map[string]time.Time
	oldest    map[string]time.Duration
	approvals []int
	asks      []int
	stale     []int
	round     map[string]time.Time
	ended     map[string][]time.Duration
}

var gitHubCostTokens = regexp.MustCompile(`\([^()]*\b(?:first|last):(\d+)[^()]*\)|[{}]`)

func gitHubCost(query string) int {
	requests, next, nodes := 0, 0, []int{1}
	for _, token := range gitHubCostTokens.FindAllStringSubmatch(query, -1) {
		above := nodes[len(nodes)-1]
		switch token[0] {
		case "{":
			nodes, next = append(nodes, cmp.Or(next, above)), 0
		case "}":
			nodes = nodes[:len(nodes)-1]
		default:
			size, _ := strconv.Atoi(token[1])
			requests, next = requests+above, above*size
		}
	}
	return max(1, (requests+50)/100)
}

func newHourRig(t *testing.T, c hourCase) *hourRig {
	t.Helper()
	h := &hourRig{partsRig: newPartsRig(t), hourCase: c, pulls: map[string][]map[string]any{}, calls: map[string]hourCalls{},
		seen: map[string]hourRecord{}, readAt: map[string]time.Time{}, oldest: map[string]time.Duration{}, round: map[string]time.Time{}, ended: map[string][]time.Duration{}}
	repos := []string{callsRepo, secondCallsRepo}
	if c.otherFirst {
		slices.Reverse(repos)
	}
	h.in.windowRepos = repos
	h.r.attributor = NewAttributor().WithMergeWindow(repos)
	h.r.github = h.fake.app.newHoldingClient(githubapp.WithLimits(hourSlots{ratelimit.New(h.r.pool), h, t}))
	h.in.github = h.r.github
	h.r.repos, h.r.every = repos, repos
	h.logged = &hourLog{}
	h.feed.starting = func() { h.beginPass(t) }
	h.r.logger = slog.New(h.logged)
	h.r.list.whole, h.r.list.pages = windowListWhole*hourPage/100, windowListPages
	h.r.list.conflicts = windowApprovedMergeableReads * hourPage / 100
	if c.approvalCheck {
		h.r.WithApprovalCheck(windowTestApprovalCheck)
	}
	for number := 1; number <= hourOpen; number++ {
		pull := h.open(number)
		pull["changedFiles"], pull["additions"], pull["deletions"] = 1, 1, 0
		pull["files"] = map[string]any{"totalCount": 1, "pageInfo": map[string]any{"hasNextPage": false},
			"nodes": []any{map[string]any{"path": "a.go", "changeType": "MODIFIED"}}}
		if c.approvalCheck {
			pull["commits"] = approvalCheckAnswer(fmt.Sprintf("head-%d", number))
		}
		if !hourApprovedPull(number) {
			h.review(number, "", 0)
		}
	}
	fake := h.fake
	h.pulls[callsRepo], h.pulls[secondCallsRepo] = fake.pulls, fake.pulls[:c.second()]
	fake.perPage, fake.listOrder, fake.base = hourPage, nil, "base"
	fake.readinessBranchRules = []any{windowCodeOwnersRule}
	fake.cost = gitHubCost
	fake.reply = func(w http.ResponseWriter, _, query string) bool {
		if !strings.Contains(query, "object(expression:") {
			return false
		}
		mustEncode(t, w, map[string]any{"data": map[string]any{"rateLimit": map[string]any{"cost": 1}, "repository": map[string]any{
			"root": map[string]any{"oid": fake.base}, "b": map[string]any{"__typename": "Blob", "text": "* @alice\n"}}}})
		return true
	}
	fake.asked = func(_ string, variables map[string]any) {
		fake.pulls = h.pulls[fmt.Sprintf("%v/%v", variables["owner"], variables["name"])]
	}
	fake.readinessQueryTime = func(repo, query string) { h.query(t, repo, query) }

	for _, repo := range repos {
		var approved, others []int
		for number := 1; number <= len(h.pulls[repo]); number++ {
			if hourApprovedPull(number) {
				approved = append(approved, number)
			} else {
				others = append(others, number)
			}
		}
		h.seedRead(t, repo, slices.Concat(approved, others)...)
		h.exec(t, `delete from pull_request_reviews where repo = $1 and number = any($2)`, repo, others)
		h.exec(t, `
			insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at, changed_files, additions, deletions)
			select $1, n, 'head-' || n, 'main', '{a.go}', '', clock_timestamp() - $2::interval * place / cardinality($3::integer[]), 1, 1, 0
			from unnest($3::integer[]) with ordinality listed(n, place)`, repo, windowFileMaxAge, approved)
		h.exec(t, `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at, complete_read_at)
			values ($1, 'main', 'base', '{}', clock_timestamp(), clock_timestamp())`, repo)
	}
	h.exec(t, `analyze`)
	h.begin = h.clock.Now()
	h.due, h.sweepAt, h.minute = h.begin, h.begin, h.begin
	for _, repo := range repos {
		h.readAt[repo] = h.begin
	}
	return h
}

func hourApprovedPull(number int) bool { return number*hourApproved%hourOpen < hourApproved }

func (h *hourRig) at(after time.Duration, apply func()) {
	if after < h.from {
		return
	}
	h.events = append(h.events, hourEvent{at: h.begin.Add(after - h.from), apply: apply})
	slices.SortStableFunc(h.events, func(a, b hourEvent) int { return a.at.Compare(b.at) })
}

func (h *hourRig) deliver() {
	for len(h.events) != 0 && !h.events[0].at.After(h.clock.Now()) {
		event := h.events[0]
		h.events = h.events[1:]
		event.apply()
	}
}

type hourSlots struct {
	*ratelimit.Store
	h *hourRig
	t *testing.T
}

func (s hourSlots) TakeGraphQLSlot(ctx context.Context, installation int64, bulk bool) (func(), error) {
	if bulk {
		s.h.waitForTurn(s.t)
	}
	return s.Store.TakeGraphQLSlot(ctx, installation, bulk)
}

func (h *hourRig) waitForTurn(t *testing.T) {
	h.serving.Lock()
	defer h.serving.Unlock()
	if h.inPass {
		h.observe(t)
	}
	if h.mergeState {
		h.clock.Advance(h.lastBulk)
	}
	h.sweepQuery()
}

func (h *hourRig) observe(t *testing.T) {
	t.Helper()
	now, stored := h.clock.Now(), h.stored(t)
	for _, repo := range h.r.repos {
		before, after := h.seen[repo], stored[repo]
		h.seen[repo] = after
		if !after.readAt.Equal(before.readAt) {
			h.requireYoung(t, repo)
			h.readAt[repo] = h.began
		}
		if before.cursor == "" || after.cursor != "" && !after.started.Equal(before.started) {
			h.round[repo] = h.began
		}
		if !after.complete.Equal(before.complete) {
			h.ended[repo] = append(h.ended[repo], now.Sub(h.round[repo]))
		}
	}
}

func (h *hourRig) stored(t *testing.T) map[string]hourRecord {
	t.Helper()
	rows, err := h.r.pool.Query(t.Context(), `
		select w.repo, w.read_at, coalesce(w.complete_read_at, 'epoch'), coalesce(a.list_started_at, 'epoch'), coalesce(a.list_cursor, '')
		from merge_window_repositories w left join merge_window_reconcile_attempts a on a.repo = w.repo`)
	if err != nil {
		t.Fatal(err)
	}
	stored := map[string]hourRecord{}
	var repo string
	var record hourRecord
	if _, err := pgx.ForEachRow(rows, []any{&repo, &record.readAt, &record.complete, &record.started, &record.cursor}, func() error {
		stored[repo] = record
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return stored
}

func (h *hourRig) requireYoung(t *testing.T, repo string) {
	t.Helper()
	age := h.clock.Now().Sub(h.readAt[repo])
	h.oldest[repo] = max(h.oldest[repo], age)
	if age > hourReadBound {
		t.Errorf("read_at of %s is %s old in pass %d, and %d repairs are owed", repo, age, h.passes,
			h.count(t, `select count(*) from merge_window_repairs where repo = $1`, repo))
	}
}

func (h *hourRig) query(t *testing.T, repo, query string) {
	h.serving.Lock()
	defer h.serving.Unlock()
	row, took := h.rowOf(t, query)
	if h.inPass && row != "file names" {
		h.lastBulk = took
	}
	h.clock.Advance(took)
	if row == "start" && repo == callsRepo {
		h.startQueries++
	}
	if repo == callsRepo && h.clock.Now().Sub(h.begin) <= time.Hour {
		calls := h.calls[row]
		h.calls[row] = hourCalls{calls.queries + 1, calls.points + gitHubCost(query)}
	}
	if row == "part" && h.cut > 0 {
		if h.cut--; h.cut == 0 {
			h.cutting = true
			h.stop()
		}
	}
	h.deliver()
}

func (h *hourRig) rowOf(t *testing.T, query string) (string, time.Duration) {
	inRefresh := func(row string) (string, time.Duration) { return row, time.Second }
	switch {
	case strings.Contains(query, "pullRequests(states:OPEN"):
		return "part", h.page
	case strings.Contains(query, "baseRefName mergeable}"):
		h.conflicts++
		if h.inPass && h.conflicts <= windowApprovedMergeableQueries {
			return "repairs and conflicts", 7400 * time.Millisecond
		}
		return "start", 7400 * time.Millisecond
	case strings.Contains(query, "mergeQueue"), strings.Contains(query, "object(expression:"):
		if h.inPass {
			return "queue and CODEOWNERS", time.Second
		}
		return inRefresh("queue move")
	case strings.Contains(query, "latestOpinionatedReviews("):
		switch {
		case h.inPass:
			return "repairs and conflicts", 4 * time.Second
		case h.asked:
			return inRefresh("approval check asks")
		}
		return inRefresh("approval")
	case strings.Contains(query, "files(first:"):
		return "file names", 3300 * time.Millisecond
	}
	t.Errorf("a query that no part of the budget names: %.300s", query)
	return "", 0
}

func (h *hourRig) sweepQuery() {
	const took = 4 * time.Second
	now := h.clock.Now()
	for !h.sweepAt.After(now) {
		h.sweepAt, h.sweepLeft = h.sweepAt.Add(windowReadinessSweepInterval), windowReadinessSweepQueries
	}
	if now.Sub(h.minute) >= time.Minute {
		h.minute, h.minuteUse = now, 0
	}
	if h.sweepLeft > 0 && h.minuteUse+took <= windowReadinessSweepShare {
		h.sweepLeft, h.minuteUse = h.sweepLeft-1, h.minuteUse+took
		h.clock.Advance(took)
	}
}

func (h *hourRig) settle() {
	h.serving.Lock()
	defer h.serving.Unlock()
}

func (h *hourRig) run(t *testing.T, steps ...func() bool) {
	t.Helper()
	lease := windowReconcileLeaseOf(t, h.r)
	for len(steps) != 0 {
		ctx, stop := context.WithCancel(t.Context())
		wake := make(chan struct{}, 1)
		h.stop = stop
		h.r.waiting = func(at time.Time, _ bool) {
			if ctx.Err() != nil {
				return
			}
			h.finish(t)
			for now := h.clock.Now(); at.After(now); now = h.clock.Now() {
				for len(steps) != 0 && steps[0]() {
					steps = steps[1:]
				}
				if len(steps) == 0 {
					stop()
					return
				}
				if h.woken {
					h.woken = false
					wake <- struct{}{}
					return
				}
				next := at
				if len(h.events) != 0 && h.events[0].at.Before(next) {
					next = h.events[0].at
				}
				h.clock.Advance(next.Sub(now))
				h.deliver()
			}
			h.start(t)
		}
		h.r.Run(ctx, lease, nil, nil, wake, 0)
		stop()
		if len(steps) != 0 {
			h.finish(t)
			h.restart(t)
		}
	}
}

func (h *hourRig) refresh(t *testing.T) {
	t.Helper()
	err := h.r.Refresh(t.Context())
	h.settle()
	if err != nil {
		t.Fatalf("a refresh: %v", err)
	}
}

func (h *hourRig) start(t *testing.T) {
	t.Helper()
	h.running, h.conflicts = true, 0
	if h.clock.Now().Before(h.due) {
		return
	}
	for !h.due.After(h.clock.Now()) {
		h.due = h.due.Add(WindowReconcileInterval)
	}
	h.base++
	from, to := h.fake.base, fmt.Sprintf("base-%d", h.base)
	h.pushLost(to)
	h.route(t, windowBodyEnvelope(t, "push-"+to, "push.branch.main", "push", windowPushBody(from, to, "a.go")))
	for _, repo := range h.r.repos {
		h.exec(t, `
			update pull_request_window_facts f set head_sha = 'before' where repo = $1 and number > $2 and number <= $2 + $3
				and not exists (select from merge_window_repairs d where d.repo = f.repo and d.number = f.number)`, repo, windowPullsPerQuery, windowRepairReads)
		if h.approvalCheck {
			h.exec(t, `update pull_request_window_facts set approval_check_asked = 1, approval_check_asked_at = clock_timestamp() where repo = $1 and number <= $2`, repo, windowPullsPerQuery)
		}
	}
}

func (h *hourRig) beginPass(t *testing.T) {
	t.Helper()
	h.seen = h.stored(t)
	h.countWaiting(t)
	h.began = h.clock.Now()
	h.passes++
	h.inPass, h.cutting = true, false
}

func (h *hourRig) finish(t *testing.T) {
	t.Helper()
	if !h.running {
		return
	}
	h.settle()
	h.running = false
	err := h.logged.take()
	if !h.inPass {
		h.asked = false
		if err != nil {
			t.Fatalf("a refresh: %v", err)
		}
		return
	}
	h.observe(t)
	h.inPass = false
	switch {
	case h.cutting && err == nil:
		t.Fatalf("control: the end of the process did not cut pass %d", h.passes)
	case h.cutting:
	case errors.Is(err, context.DeadlineExceeded):
		t.Logf("the time of pass %d ended: %v", h.passes, err)
	case err != nil:
		t.Fatalf("pass %d: %v", h.passes, err)
	}
	for _, repo := range h.r.repos {
		h.requireYoung(t, repo)
	}
}

func (h *hourRig) countWaiting(t *testing.T) {
	t.Helper()
	repo, err := settingRepo(callsRepo)
	if err != nil {
		t.Fatal(err)
	}
	owed, _, err := h.r.roundRepairsDue(t.Context(), repo, h.approvalCheck)
	if err != nil {
		t.Fatal(err)
	}
	approvals := h.count(t, `select cardinality(array(`+windowApprovalsDue+`))`, callsRepo, mergewindow.UnreadReviews)
	h.approvals = append(h.approvals, (approvals+windowPullsPerQuery-1)/windowPullsPerQuery)
	h.asks = append(h.asks, h.count(t, `select count(*) from pull_request_window_facts where repo = $1 and approval_check_asked_at is not null`, callsRepo))
	h.stale = append(h.stale, len(owed)-min(windowRoundRepairs+1, h.count(t, `select count(*) from merge_window_repairs where repo = $1`, callsRepo)))
}

type hourLog struct {
	mu  sync.Mutex
	err error
}

func (l *hourLog) Enabled(_ context.Context, level slog.Level) bool { return level >= slog.LevelError }
func (l *hourLog) WithAttrs([]slog.Attr) slog.Handler               { return l }
func (l *hourLog) WithGroup(string) slog.Handler                    { return l }

func (l *hourLog) Handle(_ context.Context, record slog.Record) error {
	if record.Message != "dispatch: merge window reconcile" && record.Message != "dispatch: merge window refresh" {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	record.Attrs(func(a slog.Attr) bool {
		if err, ok := a.Value.Any().(error); ok {
			l.err = err
		}
		return true
	})
	return nil
}

func (l *hourLog) take() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	err := l.err
	l.err = nil
	return err
}

func (h *hourRig) restart(t *testing.T) {
	t.Helper()
	old := h.r
	next := NewWindowReconcile(old.pool, old.github, old.ci, old.repos, old.logger).WithEventFeed(h.feed).WithEveryPullRequest(old.every).
		WithMergeableReadSince(h.now(t), old.mergeableLiveWindow)
	next.clock, next.attributor, next.list = old.clock, old.attributor, old.list
	if h.approvalCheck {
		next.WithApprovalCheck(windowTestApprovalCheck)
	}
	h.r, h.due = next, h.clock.Now()
}

func (h *hourRig) owe(t *testing.T, repo string, first, count int) {
	t.Helper()
	h.exec(t, `insert into merge_window_repairs (repo, number, reason, owed_at) select $1, $4::integer - (n - 1) % $4::integer, 'marker', clock_timestamp() from generate_series($2::integer, $3::integer) n on conflict do nothing`,
		repo, first, first+count-1, len(h.pulls[repo]))
}

func (h *hourRig) answerAll(answer string) {
	h.fake.mu.Lock()
	defer h.fake.mu.Unlock()
	for _, pull := range h.pulls[callsRepo] {
		pull["mergeable"] = answer
	}
}

func (h *hourRig) fill(t *testing.T) {
	t.Helper()
	var approved, others []int
	for number := hourOpen; number > h.second(); number-- {
		if hourApprovedPull(number) {
			approved = append(approved, number)
		} else {
			others = append(others, number)
		}
	}
	hours := max(1, h.hours)
	for i := range hours * hourApprovals {
		after := time.Duration(i) * time.Hour / hourApprovals
		if after < h.from {
			continue
		}
		next, lost := others[0], approved[0]
		approved, others = append(approved[1:], next), append(others[1:], lost)
		h.at(after, func() {
			h.review(lost, "", 0)
			h.exec(t, `delete from pull_request_reviews where repo = $1 and number = $2`, callsRepo, lost)
			h.exec(t, `delete from pull_request_window_files where repo = $1 and number = $2`, callsRepo, lost)
			h.approve(t, next, int64(1_000_000+i))
			h.woken = true
		})
	}
	first := 1
	for i := range hours * 12 {
		from, count := first, hourRepairs
		if slices.Contains(h.bursts, i%12) {
			count = hourMostRepairs
		}
		first += count
		h.at(time.Duration(i)*WindowReconcileInterval+4*time.Minute, func() {
			h.owe(t, callsRepo, from, count)
			if h.both && count == hourMostRepairs {
				h.owe(t, secondCallsRepo, 1, count)
			}
		})
	}
	h.at(17*time.Minute, func() { h.answerAll("UNKNOWN") })
	h.at(23*time.Minute, func() { h.answerAll("MERGEABLE") })
	h.at(28*time.Minute, func() { h.cut = 4 })
	if h.hours == 0 {
		h.at(42*time.Minute, func() {
			if err := recordWindowGap(t.Context(), h.r.pool, callsRepo, "a test"); err != nil {
				t.Error(err)
			}
		})
	}
	if h.approvalCheck {
		for i := range 60 {
			h.at(time.Duration(i)*time.Minute+30*time.Second, func() {
				h.exec(t, `update pull_request_window_facts set approval_check_asked = 1, approval_check_asked_at = clock_timestamp() where repo = $1 and number = $2`, callsRepo, 200+i)
				h.woken, h.asked = true, true
			})
		}
	}
}

func (h *hourRig) moveQueue(t *testing.T, number int) {
	t.Helper()
	head := fmt.Sprintf("head-%d", number)
	h.fake.mu.Lock()
	h.fake.queue = []any{windowQueueEntryNode("group", number, head, "AWAITING_CHECKS", 1)}
	h.fake.mu.Unlock()
	recordWindowPayload(t, t.Context(), h.r.pool, map[string]any{"kind": "pr", "action": "enqueued", "number": fmt.Sprint(number), "head_sha": head})
	h.woken = true
}

func (h *hourRig) log(t *testing.T, unit string, rows ...string) {
	t.Helper()
	for _, row := range rows {
		caller := mergewindow.GitHubCaller
		if row == "part" {
			caller = mergewindow.GitHubListCaller
		}
		line, err := json.Marshal(struct {
			Caller  string `json:"caller"`
			Row     string `json:"row"`
			Unit    string `json:"unit"`
			Open    int    `json:"open"`
			REST    int    `json:"rest"`
			GraphQL int    `json:"graphql"`
			Points  int    `json:"points"`
		}{caller, row, unit, hourOpen, 0, h.calls[row].queries, h.calls[row].points})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s", line)
	}
}

func (h *hourRig) hourSteps(t *testing.T) []func() bool {
	t.Helper()
	return []func() bool{func() bool {
		if h.clock.Now().Sub(h.begin) <= time.Hour {
			return false
		}
		t.Logf("%d passes began in the hour", h.passes)
		if h.cut != 0 {
			t.Error("control: no pass was cut")
		}
		h.log(t, "hour", slices.Sorted(maps.Keys(h.calls))...)
		for row, most := range hourFigures {
			if row == "repairs and conflicts" && h.approvalCheck {
				most = 140
			}
			if calls := h.calls[row]; calls.points > most {
				t.Errorf("%s: %d points in the hour, and the budget has %d", row, calls.points, most)
			}
		}
		return true
	}, func() bool {
		if h.r.mergeableMore && h.clock.Now().Sub(h.begin) <= 5*time.Hour {
			return false
		}
		t.Logf("the process start took %d queries, and more wait: %t", h.startQueries, h.r.mergeableMore)
		if h.startQueries > hourFigures["start"] || h.r.mergeableMore {
			t.Errorf("the process start took %d queries, want at most %d, and none left", h.startQueries, hourFigures["start"])
		}
		return true
	}}
}

// TestTheMergeWindowStaysInItsHourlyBoundAtTenTimes runs an hour of the window at ten times today's load,
// with a push to the base before each pass, and compares its queries with the budget.
func TestTheMergeWindowStaysInItsHourlyBoundAtTenTimes(t *testing.T) {
	t.Parallel()
	const afterPush, slowest = 6100 * time.Millisecond, 7100 * time.Millisecond
	burst := []int{7}
	for name, c := range map[string]hourCase{
		"without the approval check":          {page: afterPush, bursts: burst},
		"with the approval check":             {page: afterPush, approvalCheck: true, bursts: burst},
		"merge_state takes half of the slot":  {page: slowest, mergeState: true, bursts: burst},
		"a round to its end":                  {page: slowest, mergeState: true, from: 35 * time.Minute, bursts: burst},
		"the load of a whole round":           {page: slowest, mergeState: true, bursts: burst, hours: 5},
		"a whole round with the check":        {page: slowest, approvalCheck: true, mergeState: true, bursts: burst, hours: 5},
		"bursts before three passes in a row": {page: slowest, mergeState: true, bursts: []int{5, 6, 7}},
		"a burst in both repositories":        {page: slowest, mergeState: true, bursts: burst, both: true, otherFirst: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHourRig(t, c)
			h.fill(t)
			var steps []func() bool
			if c.from == 0 {
				steps = h.hourSteps(t)
			}
			if c.from != 0 || c.hours != 0 {
				steps = append(steps, func() bool { return len(h.ended[callsRepo]) != 0 || h.clock.Now().Sub(h.begin) > 5*time.Hour })
			}
			h.run(t, steps...)
			t.Logf("queries for approvals that waited before each pass: %v; asks of the approval check: %v; pull requests with old facts and no stored repair: %v", h.approvals, h.asks, h.stale)
			for repo, pulls := range h.pulls {
				most := 10*time.Minute + time.Duration(len(pulls))*time.Minute/hourPage
				t.Logf("%s, %d open: read_at got at most %s old, and the rounds that ended took %s", repo, len(pulls), h.oldest[repo], h.ended[repo])
				if len(h.ended[repo]) == 0 && (repo == secondCallsRepo && !c.both || c.from != 0 || c.hours != 0) {
					t.Errorf("no round of %s ended", repo)
				}
				for _, took := range h.ended[repo] {
					if took > most {
						t.Errorf("a round of %s took %s, want at most %s", repo, took, most)
					}
				}
			}

			h.refresh(t)
			for unit, event := range map[string]func(){
				"approval":   func() { h.approve(t, 2, 2_000_000) },
				"queue move": func() { h.moveQueue(t, 2) },
			} {
				h.begin, h.calls, h.conflicts = h.clock.Now(), map[string]hourCalls{}, 0
				event()
				h.refresh(t)
				h.log(t, "event", unit)
				if calls := h.calls[unit]; calls != (hourCalls{1, 1}) {
					t.Errorf("one %s alone took %+v, want one query of one point", unit, calls)
				}
			}
		})
	}
}
