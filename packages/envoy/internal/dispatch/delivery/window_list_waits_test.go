package delivery

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

const secondCallsRepo = "acme/gadgets"

func (rig *partsRig) seedRead(t *testing.T, repo string, numbers ...int) {
	t.Helper()
	seedHeads(t, t.Context(), rig.r.pool, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state)
		select $1, n, 'head-' || n, 'branch-' || n, 'main', 'open' from unnest($2::integer[]) n`, repo, numbers)
	rig.exec(t, `
		insert into pull_request_window_facts (repo, number, head_sha, stack_head, stack_base, mergeable_head, mergeable_base_ref, mergeable_read_at, updated_at)
		select $1, n, 'head-' || n, 'head-' || n, 'main', 'head-' || n, 'main', clock_timestamp() - interval '1 hour', clock_timestamp() - interval '1 hour'
		from unnest($2::integer[]) n`, repo, numbers)
	rig.exec(t, `
		insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at, write_access)
		select $1, n, 'alice', n, 'APPROVED', 'head-' || n, '2026-01-01T00:00:00Z', true from unnest($2::integer[]) n`, repo, numbers)
}

func numbersTo(first, last int) []int {
	numbers := make([]int, 0, last-first+1)
	for number := first; number <= last; number++ {
		numbers = append(numbers, number)
	}
	return numbers
}

func (rig *partsRig) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var count int
	if err := rig.r.pool.QueryRow(t.Context(), query, args...).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestAnApprovalCountsInAPassInPartsOrRightAfterIt(t *testing.T) {
	t.Parallel()
	t.Run("before and during the pass", func(t *testing.T) {
		t.Parallel()
		rig := newPartsRig(t, 1, 2, 3, 4, 5, 6)
		rig.review(1, "", 0)
		rig.review(6, "", 0)
		rig.round(t, 3)
		rig.pushLost("base-2")
		rig.pass(t)
		rig.approve(t, 6, 600)
		pages := 0
		rig.fake.beforeList = func() {
			if pages++; pages == 2 {
				rig.approve(t, 1, 601)
			}
		}
		rig.clock.Advance(WindowReconcileInterval)
		whole, err := rig.r.sweep(t.Context(), false)
		if err != nil || whole {
			t.Fatalf("the pass = %t, %v; want a part, which a refresh follows", whole, err)
		}
		if !rig.ready(t, 6) || rig.ready(t, 1) {
			t.Fatalf("after the pass #6 is ready: %t, and #1: %t; want the approval from before the pass alone to count", rig.ready(t, 6), rig.ready(t, 1))
		}
		if err := rig.r.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !rig.ready(t, 1) {
			t.Error("the approval that came during the part does not count after the refresh")
		}
	})
	t.Run("more than the share allows", func(t *testing.T) {
		t.Parallel()
		rig := newPartsRig(t)
		rig.r.list.pages, rig.fake.perPage = 1, 10
		for number := 1; number <= 140; number++ {
			rig.open(number)
		}
		rig.seedRead(t, callsRepo, numbersTo(1, 140)...)
		rig.exec(t, `update pull_request_reviews set write_access = false`)
		rig.fake.beforeDirect = func() { rig.clock.Advance(40 * time.Second) }
		start := rig.clock.Now()
		rig.pass(t)
		counted := func() int {
			return rig.count(t, `select count(*) from pull_request_reviews where write_access`)
		}
		if got := counted(); got < 100 || got > 110 || len(rig.lists) != 1 {
			t.Errorf("%d approvals count after the pass and it read %d pages, want 100 to 110 and one page", got, len(rig.lists))
		}
		if err := rig.r.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got, took := counted(), rig.clock.Now().Sub(start); got != 140 || took > 15*time.Minute {
			t.Errorf("%d approvals count %s after their events, want all 140 within 15 minutes", got, took)
		}
	})
}

func TestARoundMendsTheCIViewInEachPass(t *testing.T) {
	t.Parallel()
	views := func(t *testing.T, rig *partsRig) string {
		t.Helper()
		var views string
		if err := rig.r.pool.QueryRow(t.Context(), `select coalesce(string_agg(number::text, ' ' order by number), '') from pull_request_event_window_checks where not unread`).Scan(&views); err != nil {
			t.Fatal(err)
		}
		return views
	}
	forget := func(t *testing.T, rig *partsRig) { rig.exec(t, `delete from pull_request_event_window_checks`) }

	t.Run("one that RecordHead did not write", func(t *testing.T) {
		t.Parallel()
		rig := newPartsRig(t, 1, 2, 3, 4, 5, 6)
		rig.round(t, 3)
		rig.pushLost("base-2")
		rig.pass(t)
		recordWindowView(t, t.Context(), rig.r.pool, 1, "head-1", windowRecord(2, windowRecordRun{"ci-ok", 9, "failure"}))
		if rig.ready(t, 1) {
			t.Fatal("control: #1 is ready with a failed check")
		}
		rig.pass(t)
		rig.requireLists(t, "the pass", "2", "3")
		if !rig.ready(t, 1) {
			t.Error("#1 is not ready in the pass after its check passed")
		}
	})
	t.Run("all after an activation, and one that only the approval check approves", func(t *testing.T) {
		t.Parallel()
		rig := newPartsRig(t, 1, 2, 3, 4, 5, 6)
		rig.r.WithApprovalCheck(windowTestApprovalCheck)
		for number := 1; number <= 6; number++ {
			rig.fake.direct[number]["commits"] = approvalCheckAnswer(fmt.Sprintf("head-%d", number))
		}
		rig.review(1, "", 0)
		rig.review(2, "", 0)
		rig.fake.direct[1]["commits"] = approvalCheckAnswer("head-1", approvalCheckSuite(windowTestApprovalCheck.AppID, "head-1", approvalCheckRun(1, "success")))
		rig.round(t, 3)
		rig.pushLost("base-2")
		rig.pass(t)
		forget(t, rig)
		rig.pass(t)
		if got := views(t, rig); got != "1 3 4 5 6" {
			t.Errorf("the pass left the views of %s, want those of each approved pull request, and none of #2", got)
		}
	})
	t.Run("a pass whose time ends goes on in the next one", func(t *testing.T) {
		t.Parallel()
		rig := newPartsRig(t, 1, 2, 3, 4, 5, 6, 7, 8)
		rig.round(t, 4)
		rig.pushLost("base-2")
		rig.pass(t)
		rig.r.checksAfter = nil
		forget(t, rig)
		ci := rig.r.ci.(*windowTestCI)
		ci.during = func() { rig.clock.Advance(45 * time.Second) }
		rig.pass(t)
		if got := views(t, rig); got != "1 2 3 4 5" {
			t.Errorf("the first pass made the views of %s, want the part's #3 and #4, and #1, #2 and #5 in the time that was left", got)
		}
		forget(t, rig)
		rig.pass(t)
		if got := views(t, rig); got != "1 5 6 7 8" {
			t.Errorf("the second pass made the views of %s, want the part's #5 and #6, and #7, #8 and #1 after the last one before", got)
		}
	})
}

func (rig *partsRig) ownCode(t *testing.T, refused func() bool) {
	rig.fake.readinessBranchRules = []any{windowCodeOwnersRule}
	for _, pull := range rig.fake.direct {
		rig.fake.listFiles(pull, "MODIFIED", "a.go")
	}
	rig.fake.reply = func(w http.ResponseWriter, _, query string) bool {
		if !strings.Contains(query, "object(expression:") {
			return false
		}
		if refused() {
			mustEncode(t, w, map[string]any{"data": nil, "errors": []any{map[string]any{"type": "FORBIDDEN", "message": "Resource not accessible by integration"}}})
			return true
		}
		mustEncode(t, w, map[string]any{"data": map[string]any{"rateLimit": map[string]any{"cost": 1}, "repository": map[string]any{
			"root": map[string]any{"oid": rig.fake.base}, "b": map[string]any{"__typename": "Blob", "text": "* @alice\n"}}}})
		return true
	}
}

func (g *windowTestGitHub) listFiles(pull map[string]any, changeType, path string) {
	pull["changedFiles"], pull["additions"], pull["deletions"] = 1, 1, 0
	pull["files"] = map[string]any{"totalCount": 1, "pageInfo": map[string]any{"hasNextPage": false},
		"nodes": []any{map[string]any{"path": path, "changeType": changeType}}}
}

func TestAFailedReadOfCodeOwnersIsRepeatedInTheNextPass(t *testing.T) {
	t.Parallel()
	rig := newPartsRig(t, 1, 2, 3, 4)
	refused := false
	rig.ownCode(t, func() bool { return refused })
	rig.fake.base = "base-1"
	rig.round(t, 2)
	rig.pushLost("base-2")
	rig.pass(t)
	if !rig.ready(t, 1) {
		t.Fatal("control: #1 is not ready although its code owner approved it")
	}
	rig.pushLost("base-3")
	refused = true
	rig.round(t, 1)
	if rig.ready(t, 1) {
		t.Fatal("control: #1 is ready although the file of its code owners is not read")
	}
	refused = false
	rig.pass(t)
	if !rig.ready(t, 1) {
		t.Error("#1 is not ready after the pass that follows the failed read of CODEOWNERS")
	}
}

func newTwoLargeRig(t *testing.T, repos []string, open int) *partsRig {
	t.Helper()
	rig := newPartsRig(t)
	rig.r.repos, rig.r.every = repos, repos
	rig.r.attributor = NewAttributor().WithMergeWindow(repos)
	rig.r.list = windowListLimits{whole: 100, pages: windowListPages, conflicts: windowApprovedMergeableReads, points: windowListPoints, time: windowListTime}
	rig.fake.perPage = 5
	for number := 1; number <= open; number++ {
		rig.open(number)
	}
	for _, repo := range repos {
		rig.seedRead(t, repo, numbersTo(1, open)...)
	}
	return rig
}

type partsPasses struct {
	*partsRig
	begin time.Time
	read  map[string]time.Time
}

func newPartsPasses(rig *partsRig) *partsPasses {
	p := &partsPasses{partsRig: rig, begin: rig.clock.Now(), read: map[string]time.Time{}}
	for _, repo := range rig.r.repos {
		p.read[repo] = p.begin
	}
	return p
}

func (p *partsPasses) run(t *testing.T) (map[string]time.Duration, error) {
	t.Helper()
	p.clock.Advance(max(0, p.begin.Add(WindowReconcileInterval).Sub(p.clock.Now())))
	p.begin = p.clock.Now()
	before := map[string]time.Time{}
	for repo := range p.read {
		before[repo] = p.stateOf(t, repo).readAt
	}
	err := p.r.Repair(t.Context())
	ages := map[string]time.Duration{}
	for repo, read := range p.read {
		ages[repo] = p.clock.Now().Sub(read)
		if !p.stateOf(t, repo).readAt.Equal(before[repo]) {
			p.read[repo] = p.begin
		}
	}
	return ages, err
}

func TestTwoLargeRepositoriesShareAPass(t *testing.T) {
	t.Parallel()
	t.Run("both rounds end", func(t *testing.T) {
		t.Parallel()
		repos := []string{callsRepo, secondCallsRepo}
		rig := newTwoLargeRig(t, repos, 200)
		lists := map[string][]string{}
		rig.fake.asked = func(query string, variables map[string]any) {
			if strings.Contains(query, "pullRequests(states:OPEN") {
				cursor, _ := variables["cursor"].(string)
				repo := fmt.Sprintf("%v/%v", variables["owner"], variables["name"])
				lists[repo] = append(lists[repo], cursor)
			}
		}
		rig.fake.beforeList = func() { rig.clock.Advance(6 * time.Second) }
		stateOf := func(repo string) partsState {
			t.Helper()
			return rig.stateOf(t, repo)
		}
		passes := newPartsPasses(rig)
		for range 8 {
			if _, err := passes.run(t); err != nil {
				t.Fatal(err)
			}
			if rig.count(t, `select count(*) from merge_window_repositories where complete_read_at is not null`) == 2 {
				break
			}
		}
		first := map[string]partsState{}
		for _, repo := range repos {
			first[repo] = stateOf(repo)
		}

		rig.pushLost("base-2")
		pass := func(moves ...string) {
			t.Helper()
			before := map[string]partsState{}
			for _, repo := range repos {
				before[repo] = stateOf(repo)
			}
			clear(lists)
			ages, err := passes.run(t)
			if err != nil {
				t.Fatal(err)
			}
			if took := rig.clock.Now().Sub(passes.begin); took > windowPassTimeout {
				t.Errorf("a pass took %s", took)
			}
			for _, repo := range repos {
				after := stateOf(repo)
				if len(lists[repo]) < 5 && after.cursor != "" {
					t.Errorf("a pass read %d pages of %s and its round goes on behind %s, want at least 5", len(lists[repo]), repo, after.cursor)
				}
				if slices.Contains(moves, repo) && !after.readAt.After(before[repo].readAt) {
					t.Errorf("read_at of %s stays at %s", repo, after.readAt)
				}
				if ages[repo] >= mergewindow.GitHubReadBound {
					t.Errorf("read_at of %s was %s old when a pass ended", repo, ages[repo])
				}
			}
		}
		for i := range 5 {
			rig.pushLost(fmt.Sprintf("base-2-%d", i))
			pass(repos...)
		}
		for _, repo := range repos {
			if state := stateOf(repo); !state.complete.After(first[repo].complete) {
				t.Errorf("the round of %s did not end in 5 passes: %+v", repo, state)
			}
		}

		rig.pushLost("base-4")
		pass(repos...)
		recorded := 0
		rig.feed.recording = func() {
			if recorded++; recorded == 2 {
				rig.clock.Advance(passes.begin.Add(windowPassTimeout).Sub(rig.clock.Now()))
			}
		}
		clear(lists)
		if _, err := passes.run(t); err == nil {
			t.Fatal("control: the pass that ended before its last record succeeded")
		}
		rig.feed.recording = nil
		var second string
		if err := rig.r.pool.QueryRow(t.Context(), `select repo from merge_window_reconcile_attempts order by first_at limit 1`).Scan(&second); err != nil {
			t.Fatal(err)
		}
		place := stateOf(second)
		var order []string
		rig.fake.beforeQueueOf = func(_ context.Context, repo string) { order = append(order, repo) }
		pass(repos...)
		if len(order) == 0 || order[0] != second || lists[second][0] != place.cursor {
			t.Errorf("the pass after it read %v and began behind %q, want %s first and its place %q", order, lists[second], second, place.cursor)
		}
	})

	const open, query, page = 480, 12 * time.Second, 18 * time.Second
	for name, c := range map[string]struct {
		once, more, passes int
		left               int
		approval, young    bool
	}{
		"400 repairs at once": {once: 400, passes: 5, left: 240},
		"180 repairs at once, and 72 and an approval before each pass": {once: 180, more: 72, passes: 5, left: 60, approval: true, young: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repos := []string{callsRepo, secondCallsRepo}
			rig := newTwoLargeRig(t, repos, open)
			for _, repo := range repos {
				rig.exec(t, `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at, complete_read_at)
					values ($1, 'main', 'base', '{}', clock_timestamp(), clock_timestamp())`, repo)
			}
			pages := map[string]int{}
			rig.fake.asked = func(query string, variables map[string]any) {
				if strings.Contains(query, "pullRequests(states:OPEN") {
					pages[fmt.Sprintf("%v/%v", variables["owner"], variables["name"])]++
				}
			}
			rig.fake.beforeList = func() { rig.clock.Advance(page) }
			rig.fake.beforeDirect = func() { rig.clock.Advance(query) }
			owed := func() int {
				return rig.count(t, `select count(*) from merge_window_repairs where repo = $1`, callsRepo)
			}
			owe := func(first, count int) {
				rig.exec(t, `insert into merge_window_repairs (repo, number, reason, owed_at) select $1, n, 'marker', clock_timestamp()
					from generate_series($2::integer, $3::integer) n on conflict do nothing`, callsRepo, first, first+count-1)
			}
			owe(1, c.once)
			rig.pushLost("base-2")
			passes := newPartsPasses(rig)
			for pass := 1; pass <= c.passes; pass++ {
				if pass > 1 && c.more != 0 {
					owe(c.once+(pass-2)*c.more+1, c.more)
				}
				if c.approval {
					rig.approve(t, open-pass, int64(1_000_000+pass))
				}
				unread := func() int {
					return rig.count(t, `select count(*) from pull_request_reviews where repo = $1 and not write_access`, callsRepo)
				}
				if waits := unread(); c.approval != (waits == 1) {
					t.Fatalf("control: %d approvals wait before pass %d", waits, pass)
				}
				before, left := map[string]partsState{}, owed()
				for _, repo := range repos {
					before[repo] = rig.stateOf(t, repo)
				}
				clear(pages)
				ages, err := passes.run(t)
				if err != nil {
					t.Fatal(err)
				}
				now, age := owed(), ages[callsRepo]
				t.Logf("pass %d read %d pages, and %d of the other repository, and left %d of %d repairs; read_at was %s old when it ended", pass, pages[callsRepo], pages[secondCallsRepo], now, left, age)
				if pass == 1 && now > c.left {
					t.Errorf("the first pass left %d of %d repairs, want at most %d", now, left, c.left)
				}
				for _, repo := range repos {
					after := rig.stateOf(t, repo)
					least := 1
					if left == 0 || left <= c.more && repo != callsRepo {
						least = 5
					}
					if pages[repo] < least || after.cursor == before[repo].cursor {
						t.Errorf("pass %d read %d pages of %s, from the place %q to %q, want at least %d", pass, pages[repo], repo, before[repo].cursor, after.cursor, least)
					}
					if repo != callsRepo && !after.readAt.After(before[repo].readAt) {
						t.Errorf("pass %d left read_at of %s at %s", pass, repo, after.readAt)
					}
				}
				if left != 0 && now >= left {
					t.Errorf("pass %d left %d of %d repairs", pass, now, left)
				}
				if waits := unread(); waits != 0 {
					t.Errorf("%d approvals wait after pass %d", waits, pass)
				}
				if c.young && age >= mergewindow.GitHubReadBound {
					t.Errorf("read_at was %s old when pass %d ended", age, pass)
				}
			}
			if left := owed(); left != 0 {
				t.Errorf("%d repairs are owed after %d passes", left, c.passes)
			}
		})
	}
}

func TestTheRepairLimitRisesOnlyInARound(t *testing.T) {
	t.Parallel()
	const open = 120
	rig := newPartsRig(t)
	rig.r.list = windowListLimits{whole: 2 * open, pages: 1, conflicts: windowApprovedMergeableReads, points: windowListPoints, time: windowListTime}
	rig.fake.perPage = 100
	for number := 1; number <= open; number++ {
		rig.open(number)
	}
	rig.seedRead(t, callsRepo, numbersTo(1, open)...)
	before := rig.pass(t)
	owe := func() {
		rig.exec(t, `insert into merge_window_repairs (repo, number, reason, owed_at) select $1, n, 'marker', clock_timestamp() from generate_series(1, $2::integer) n
			on conflict (repo, number) do nothing`, callsRepo, open)
	}
	owe()
	after := rig.pass(t)
	if left := len(windowRepairNumbers(t, rig.r)); left != open-windowRepairReads || !after.readAt.Equal(before.readAt) {
		t.Errorf("a repair pass left %d repairs and moved read_at: %t; want %d, and read_at to stand", left, !after.readAt.Equal(before.readAt), open-windowRepairReads)
	}
	owe()
	rig.r.list.whole = 0
	rig.fake.perPage = 1
	rig.pushLost("base-2")
	before, after = after, rig.pass(t)
	if left := len(windowRepairNumbers(t, rig.r)); left != 0 || !after.readAt.After(before.readAt) || after.cursor == "" {
		t.Errorf("a part of a round left %d repairs, with %+v before and %+v after; want none, and read_at to move", left, before, after)
	}
}

// TestAFailedQueryOfRepairsGoesOnInSmallerGroups: a pull request that fails each query which asks for it
// holds back no more repairs in a round than outside of one.
func TestAFailedQueryOfRepairsGoesOnInSmallerGroups(t *testing.T) {
	t.Parallel()
	const open, broken = 120, 60
	for name, whole := range map[string]bool{"the whole query": true, "the pull request alone": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newPartsRig(t)
			rig.r.list.pages = 1
			for number := 1; number <= open; number++ {
				rig.open(number)
			}
			rig.seedRead(t, callsRepo, numbersTo(1, open)...)
			rig.exec(t, `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at, complete_read_at)
				values ($1, 'main', 'base', '{}', clock_timestamp(), clock_timestamp())`, callsRepo)
			rig.pushLost("base-2")
			rig.pass(t)
			rig.requireLists(t, "the pass that begins the round", "")
			var asked []int
			var listed, fails, late, healed bool
			rig.fake.asked = func(query string, variables map[string]any) {
				listed = listed || strings.Contains(query, "pullRequests(states:OPEN")
				fails = false
				if !listed && strings.Contains(query, "pullRequest(number:$n0)") && strings.Contains(query, "latestOpinionatedReviews(") {
					numbers := windowAliasNumbers(variables)
					asked = append(asked, len(numbers))
					fails = whole && !healed && slices.Contains(numbers, broken)
				}
			}
			rig.fake.reply = func(w http.ResponseWriter, _, _ string) bool {
				if fails {
					w.WriteHeader(http.StatusBadGateway)
				}
				return fails
			}
			rig.fake.beforeDirect = func() {
				if fails && late {
					late = false
					rig.clock.Advance(windowPassTimeout - windowAfterParts - windowBeforePart)
				}
			}
			if !whole {
				rig.refuse(broken)
			}
			pass := func(what string, moves bool, left []int, unread int, want ...int) {
				t.Helper()
				rig.exec(t, `insert into merge_window_repairs (repo, number, reason, owed_at) select $1, n, 'marker', clock_timestamp() from generate_series(1, $2::integer) n
					on conflict (repo, number) do nothing`, callsRepo, open)
				asked, listed = nil, false
				before := rig.state(t)
				var retries []time.Duration
				if whole && !healed && !late {
					retries = []time.Duration{githubPageBackoff.Ceiling(1), githubPageBackoff.Ceiling(2)}
				}
				rig.clock.Advance(WindowReconcileInterval)
				if err := callPastPageRetries(t, rig.r, func() error { return rig.r.Repair(t.Context()) }, retries...); err != nil {
					t.Fatalf("%s: %v", what, err)
				}
				after := rig.state(t)
				if !slices.Equal(asked, want) {
					t.Errorf("%s asked for %v pull requests, want %v", what, asked, want)
				}
				owed := windowRepairNumbers(t, rig.r)
				slices.Sort(owed)
				if !slices.Equal(owed, left) {
					t.Errorf("%s left the repairs of %v, want %v", what, owed, left)
				}
				if marked := rig.count(t, `select count(*) from pull_request_window_facts where repo = $1 and $2 = any(unread)`, callsRepo, mergewindow.UnreadReviews); marked != unread {
					t.Errorf("%s left the reviews of %d pull requests unread, want %d", what, marked, unread)
				}
				if moved := after.readAt.After(before.readAt); moved != moves {
					t.Errorf("%s moved read_at: %t, want %t", what, moved, moves)
				}
			}
			if !whole {
				pass("a pass", false, []int{broken}, 1, 50, 50, 20)
				rig.refuse(0)
				pass("the pass after GitHub answers", true, nil, 0, 50, 50, 20)
				return
			}
			held := numbersTo(51, 70)
			pass("the first pass", false, held, len(held), 50, 50, 20, 20, 20, 20, 20, 10)
			pass("the second pass", false, held, len(held), 20, 20, 20, 20, 20, 20, 20, 20)
			healed = true
			pass("the pass after GitHub answers", true, nil, 0, 20, 20, 20, 20, 20, 20)
			pass("the pass after that", true, nil, 0, 50, 50, 20)
			healed, late = false, true
			pass("a pass whose time ends at the failure", false, numbersTo(51, open), 0, 50, 50)
		})
	}
}

// TestARepairPassThatIsBehindBeginsARound: what leaves a repair pass behind, more repairs than it reads
// or late events, begins a round in the next pass, and does not begin it again while it lasts.
func TestARepairPassThatIsBehindBeginsARound(t *testing.T) {
	t.Parallel()
	const open = windowRoundRepairs + 5
	for name, late := range map[string]bool{"more repairs than a pass reads": false, "late events": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newPartsRig(t)
			rig.r.list.pages, rig.fake.perPage = 1, 100
			for number := 1; number <= open; number++ {
				rig.open(number)
			}
			rig.seedRead(t, callsRepo, numbersTo(1, open)...)
			rig.exec(t, `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at, complete_read_at)
				values ($1, 'main', 'base', '{}', clock_timestamp(), clock_timestamp())`, callsRepo)
			behind := func() {
				if late {
					rig.feed.late = true
					return
				}
				rig.exec(t, `insert into merge_window_repairs (repo, number, reason, owed_at) select $1, n, 'marker', clock_timestamp() from generate_series(1, $2::integer) n
					on conflict (repo, number) do nothing`, callsRepo, open)
			}
			before := rig.state(t)
			behind()
			rig.pass(t)
			rig.requireLists(t, "the pass that is behind")
			behind()
			after := rig.pass(t)
			rig.requireLists(t, "the pass after it", "")
			if !after.readAt.Equal(before.readAt) {
				t.Errorf("read_at moved from %s to %s in a pass that is behind", before.readAt, after.readAt)
			}
			begun := after.started
			rig.feed.late = false
			after = rig.pass(t)
			rig.requireLists(t, "the pass that is not behind", "100")
			if !after.readAt.After(before.readAt) || !after.started.Equal(begun) {
				t.Errorf("the pass that is not behind left %+v, want a later read_at than %s, in the round that began at %s", after, before.readAt, begun)
			}
		})
	}
}

func TestARepairThatComesDuringAPartWaitsForTheNextPass(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		owe  func(t *testing.T, rig *partsRig, pass int)
		left int
	}{
		{"one from an event in each pass", func(t *testing.T, rig *partsRig, pass int) {
			if left := windowRepairNumbers(t, rig.r); pass > 1 && slices.Contains(left, 10+pass-2) {
				t.Errorf("pass %d left the repair that came in the pass before it: %v", pass-1, left)
			}
			rig.fake.beforeList = func() {
				if err := oweWindowRepair(t.Context(), rig.r.pool, callsRepo, 10+pass, windowRepairMarker); err != nil {
					t.Error(err)
				}
			}
		}, 1},
		{"a conflict that stays UNKNOWN", func(t *testing.T, rig *partsRig, _ int) {
			rig.fake.direct[8]["mergeable"] = "UNKNOWN"
			if err := oweWindowRepair(t.Context(), rig.r.pool, callsRepo, 8, windowRepairMergeable); err != nil {
				t.Fatal(err)
			}
		}, 1},
		{"a pull request that GitHub does not answer", func(t *testing.T, rig *partsRig, _ int) {
			if err := oweWindowRepair(t.Context(), rig.r.pool, callsRepo, 99, windowRepairMarker); err != nil {
				t.Fatal(err)
			}
		}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPartsRig(t, numbersTo(1, 20)...)
			rig.round(t, 10)
			rig.r.list.pages = 1
			rig.pushLost("base-2")
			before := rig.pass(t)
			for pass := range 5 {
				row.owe(t, rig, pass)
				after := rig.pass(t)
				rig.fake.beforeList = nil
				if !after.readAt.After(before.readAt) || after.cursor == "" {
					t.Fatalf("in pass %d of the round read_at went from %s to %s, with the place %q", pass+1, before.readAt, after.readAt, after.cursor)
				}
				if left := windowRepairNumbers(t, rig.r); len(left) != row.left {
					t.Errorf("pass %d left the repairs %v, want %d", pass+1, left, row.left)
				}
				before = after
			}
			rig.refuse(19)
			if err := oweWindowRepair(t.Context(), rig.r.pool, callsRepo, 19, windowRepairMarker); err != nil {
				t.Fatal(err)
			}
			if after := rig.pass(t); !after.readAt.Equal(before.readAt) {
				t.Errorf("read_at moved from %s to %s although the read of an owed repair failed", before.readAt, after.readAt)
			}
		})
	}
}

func TestAPartEndsTheRepairsThatItsPagesAnswer(t *testing.T) {
	t.Parallel()
	const untilNoRepairs = windowPassTimeout - windowAfterParts - windowBeforePart
	t.Run("a pass that fails after its part", func(t *testing.T) {
		t.Parallel()
		rig := newPartsRig(t, 1, 2, 3, 4)
		rig.review(1, "", 0)
		rig.round(t, 2)
		rig.r.WithEveryPullRequest(nil)
		rig.pushLost("base-2")
		if err := oweWindowRepair(t.Context(), rig.r.pool, callsRepo, 1, windowRepairMergeable); err != nil {
			t.Fatal(err)
		}
		rig.fake.beforeQueue = func() { rig.clock.Advance(untilNoRepairs) }
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		pages, direct := 0, 0
		rig.fake.beforeDirect = func() { direct++ }
		rig.r.ci.(*windowTestCI).during = func() {
			if pages++; pages == 1 {
				cancel()
			}
		}
		if err := rig.r.Repair(ctx); err == nil {
			t.Fatal("control: the pass succeeded")
		}
		if left := windowRepairNumbers(t, rig.r); len(left) != 0 || direct != 0 {
			t.Errorf("the pass left the repairs %v and sent %d reads by number, want the page's answer to end #1's", left, direct)
		}
	})
	t.Run("a repair of a later part, and one that is owed again", func(t *testing.T) {
		t.Parallel()
		rig := newPartsRig(t, 1, 2, 3, 4, 5, 6)
		rig.round(t, 3)
		rig.pushLost("base-2")
		owe := func(number int) {
			if err := oweWindowRepair(t.Context(), rig.r.pool, callsRepo, number, windowRepairMarker); err != nil {
				t.Error(err)
			}
		}
		for _, number := range []int{1, 2, 5} {
			owe(number)
		}
		rig.fake.beforeQueue = func() { rig.clock.Advance(untilNoRepairs) }
		pages := 0
		rig.fake.beforeList = func() {
			if pages++; pages == 2 {
				owe(2)
			}
		}
		for part, want := range [][]int{{2, 5}, {2, 5}, {2}} {
			rig.pass(t)
			if left := windowRepairNumbers(t, rig.r); !slices.Equal(left, want) {
				t.Errorf("part %d left the repairs %v, want %v", part+1, left, want)
			}
		}
	})
	t.Run("a read_at of seven minutes", func(t *testing.T) {
		t.Parallel()
		rig := newPartsRig(t, 1, 2, 3, 4, 5, 6)
		rig.round(t, 3)
		rig.pushLost("base-2")
		place := rig.pass(t)
		rig.exec(t, `update merge_window_repositories set read_at = clock_timestamp() - interval '7 minutes'`)
		rig.pass(t)
		rig.requireLists(t, "the pass", place.cursor, "3")
	})
}

func (rig *partsRig) mergeables(t *testing.T, numbers ...int) string {
	t.Helper()
	var stored string
	if err := rig.r.pool.QueryRow(t.Context(), `
		select string_agg(case when conflicting_head = head_sha then '-' when mergeable_head = head_sha then '+' else '?' end, '' order by number)
		from pull_request_window_facts where repo = $1 and number = any($2)`, callsRepo, numbers).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	return stored
}

func (rig *partsRig) answerConflicts(answer string, numbers ...int) {
	rig.fake.mu.Lock()
	defer rig.fake.mu.Unlock()
	for _, number := range numbers {
		rig.fake.direct[number]["mergeable"] = answer
	}
}

func TestAnApprovedPullRequestWithoutAnAnswerIsAskedInEachPass(t *testing.T) {
	t.Parallel()
	rig := newPartsRig(t, numbersTo(1, 10)...)
	rig.review(9, "", 0)
	rig.round(t, 5)
	rig.exec(t, `insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at, write_access)
		values ($1, 10, 'bob', 1000, 'CHANGES_REQUESTED', 'head-10', '2026-01-02T00:00:00Z', true)`, callsRepo)
	rig.r.list.pages = 1
	rig.pushLost("base-2")
	rig.answerConflicts("UNKNOWN", 8, 9, 10)
	rig.exec(t, `update pull_request_window_facts set mergeable_head = null, mergeable_base_ref = null where number > 7`)
	for range 2 {
		rig.pass(t)
		if got := rig.mergeables(t, 7, 8, 9, 10); got != "+???" {
			t.Fatalf("while GitHub answers UNKNOWN the stored conflicts are %s", got)
		}
	}
	rig.answerConflicts("MERGEABLE", 8, 9, 10)
	rig.pass(t)
	if got := rig.mergeables(t, 8, 9, 10); got != "+?+" {
		t.Errorf("in the first pass after GitHub's answer the stored conflicts of #8, #9 and #10 are %s, want +?+: #9 has no approval and waits for its part", got)
	}
}

func TestTheConflictOfAnApprovedPullRequestIsAskedAgainAfterAPush(t *testing.T) {
	t.Parallel()
	const most = windowApprovedMergeableReads * windowApprovedMergeableQueries
	const approved = most + 100
	rig := newPartsRig(t)
	rig.r.list.pages = 1
	for number := 1; number <= approved; number++ {
		rig.open(number)
	}
	rig.seedRead(t, callsRepo, numbersTo(1, approved)...)
	rig.exec(t, `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at, complete_read_at)
		values ($1, 'main', 'base', '{}', clock_timestamp(), clock_timestamp())`, callsRepo)
	rig.pushLost("base-2")
	rig.route(t, windowBodyEnvelope(t, "push-2", "push.branch.main", "push", windowPushBody("base", "base-2", "a.go")))
	rig.answerConflicts("CONFLICTING", approved)
	rig.answerConflicts("UNKNOWN", 500)
	asked := map[int]int{}
	queries := 0
	list := rig.fake.asked
	rig.fake.asked = func(query string, variables map[string]any) {
		list(query, variables)
		if strings.Contains(query, "baseRefName mergeable}") {
			queries++
			for _, number := range windowAliasNumbers(variables) {
				asked[number]++
			}
		}
	}
	rig.pass(t)
	if got := rig.mergeables(t, 500, approved); got != "++" || queries != windowApprovedMergeableQueries {
		t.Errorf("after one pass with %d queries the stored conflicts of #500 and #%d are %s, want %d queries, and ++: the last one waits for its turn",
			queries, approved, got, windowApprovedMergeableQueries)
	}
	rig.pass(t)
	if got := rig.mergeables(t, 500, approved); got != "+-" || asked[500] != 2 || asked[approved] != 1 {
		t.Errorf("after one turn the stored conflicts of #500 and #%d are %s, asked %d and %d times; want +-, and #500 asked again for its UNKNOWN",
			approved, got, asked[500], asked[approved])
	}
}

func TestAStartAsksTwoHundredAboveTheBound(t *testing.T) {
	t.Parallel()
	const open = 250
	rigOf := func(t *testing.T) (*partsRig, *[]string) {
		rig := newPartsRig(t)
		repos := []string{callsRepo, secondCallsRepo}
		rig.r.repos, rig.r.list.whole = repos, 100
		for number := 1; number <= open; number++ {
			rig.open(number)
		}
		rig.seedRead(t, callsRepo, numbersTo(1, open)...)
		rig.seedRead(t, secondCallsRepo, numbersTo(1, 3)...)
		rig.exec(t, `update pull_request_window_facts set mergeable_read_at = null, mergeable_head = null, mergeable_base_ref = null where repo = $1 and number = 3`, secondCallsRepo)
		rig.exec(t, `update pull_request_window_facts set mergeable_read_at = mergeable_read_at - interval '1 minute' where repo = $1 and number < 3`, secondCallsRepo)
		rig.r.WithMergeableReadSince(rig.now(t), rig.r.mergeableLiveWindow)
		asked := []string{}
		rig.fake.asked = func(query string, variables map[string]any) {
			if strings.Contains(query, "baseRefName mergeable}") {
				asked = append(asked, fmt.Sprintf("%v %d", variables["name"], len(windowAliasNumbers(variables))))
			}
		}
		return rig, &asked
	}
	stale := func(t *testing.T, rig *partsRig) int {
		return rig.count(t, `select count(*) from pull_request_window_facts where mergeable_read_at is null or mergeable_read_at < $1`, rig.r.mergeableReadSince)
	}
	t.Run("one repository above the bound and one below it", func(t *testing.T) {
		t.Parallel()
		rig, asked := rigOf(t)
		refreshes := 0
		for ; stale(t, rig) != 0 && refreshes < 5; refreshes++ {
			if err := rig.r.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			if refreshes == 0 && !slices.Equal(*asked, []string{"gadgets 3", "widgets 200"}) {
				t.Errorf("the first refresh asked %v, want the three of the short list first, and then a filled query", *asked)
			}
		}
		if refreshes != 2 {
			t.Errorf("%d refreshes read every old answer, want 2", refreshes)
		}
		*asked = nil
		if err := rig.r.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(*asked) != 0 || rig.r.mergeableMore {
			t.Errorf("the refresh after them asked %v, and more wait: %t; want nothing, and none", *asked, rig.r.mergeableMore)
		}
	})
	for name, slow := range map[string]bool{"a filled query that fails": false, "a filled query that takes too long": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, asked := rigOf(t)
			if slow {
				rig.fake.hold = func(query string) bool {
					filled := strings.Contains(query, "p100:")
					if filled {
						rig.clock.Advance(windowFillTimeout + time.Second)
					}
					return filled
				}
			} else {
				rig.fake.reply = func(w http.ResponseWriter, _, query string) bool {
					if !strings.Contains(query, "p100:") {
						return false
					}
					w.WriteHeader(http.StatusBadGateway)
					return true
				}
			}
			for range 3 {
				before := stale(t, rig)
				if err := rig.r.Refresh(t.Context()); err != nil {
					t.Fatal(err)
				}
				if after := stale(t, rig); before-after != windowMergeableReads || !rig.r.mergeableMore {
					t.Errorf("a refresh read %d old answers, and more wait: %t; want the %d of a read that is not filled, and more", before-after, rig.r.mergeableMore, windowMergeableReads)
				}
			}
			if want := []string{"gadgets 3", "widgets 200", "widgets 17", "widgets 200", "widgets 20", "widgets 20"}; !slices.Equal(*asked, want) {
				t.Errorf("the refreshes asked %v, want %v", *asked, want)
			}
		})
	}
}
