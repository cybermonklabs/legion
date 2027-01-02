//go:build testhooks

package cievents

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

func (rig *budgetRig) processWithRoom(a *budgetAccount, rest, graphQL int) {
	rig.t.Helper()
	rig.use(a, ceilingUsed-rest, gitHubGraphQLCeiling-graphQL)
	rig.step.ReadPace = time.Millisecond
}

// Where a pass may send one request, each kind of read still gets its turn, because the turns go on from
// pass to pass and from one server process to the next. Ten passes run, each in a new process.
//
//   - 20 old lost check runs, 10 at the heads of open pull requests and 10 unresolved runs are owed, and
//     the count leaves room for one REST request in each pass: 4 needs, 4 objects of open pull requests
//     and 2 of the oldest are read.
//   - The same with 600 lost statuses and room for three queries in each pass: the requests by REST are
//     the same, and 30 queries go.
//   - Each pass is cut after one request, and 200 lost statuses and 20 lost check runs are owed: 5
//     queries and 5 check runs go.
//   - A list of five pages is due before the other needs, and the pass has room for one request, then
//     one more, then twenty: the needs behind the list are read, and the list goes in the third pass.
//
// Control: no pass writes the row of its turns (the first three fail).
func TestAPassThatMaySendOneRequestStarvesNoKind(t *testing.T) {
	t.Parallel()
	const passes, old, young, needs = 10, 20, 10, 10
	reset := time.Now().Add(50 * time.Minute).Truncate(time.Second)
	for _, row := range []struct {
		name              string
		statuses, queries int
	}{
		{"one request by REST", 0, 0},
		{"one request by REST and three queries", 600, 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			acme := &budgetAccount{name: "acme", id: 101, objects: old + young, statuses: row.statuses, reset: reset}
			rig := newBudgetRig(t, budgetSetup{}, acme)
			w := rig.seedNeeds(0, needs)
			for n := range young {
				w.openHead("acme/app", 2+n, headSHA(70000+old+n))
			}
			var applied uint64
			for range passes {
				rig.processWithRoom(acme, 1, row.queries)
				rig.pass(t.Context())
				applied, _ = applyAnswers(t, rig.jetStream(), rig.pool, applied)
			}
			got := map[string]int{}
			for id, n := range rig.github.reads() {
				switch number, _ := strconv.Atoi(id); {
				case n != 1:
					t.Errorf("object %s was read %d times", id, n)
				case number >= firstNeed:
					got["needs"]++
				case number < 70000+old:
					got["the oldest"]++
				case number < 70000+old+young:
					got["open pull requests"]++
				}
			}
			if got["needs"] != 4 || got["open pull requests"] != 4 || got["the oldest"] != 2 {
				t.Errorf("ten passes read %v, want 4 needs, 4 objects of open pull requests and 2 of the oldest\n%s", got, rig.logs)
			}
			if queries := len(rig.queries()); queries != passes*row.queries {
				t.Errorf("ten passes sent %d queries, want %d", queries, passes*row.queries)
			}
		})
	}

	t.Run("each pass is cut after one request", func(t *testing.T) {
		t.Parallel()
		acme := &budgetAccount{name: "acme", id: 101, objects: 20, statuses: 200, reset: reset}
		rig := newBudgetRig(t, budgetSetup{}, acme)
		for range passes {
			rig.processWithRoom(acme, 1000, 1000)
			rig.seen(acme)
			ctx, cancel := context.WithCancel(t.Context())
			rig.step.turnTaken = cancel
			rig.pass(ctx)
			cancel()
		}
		checks := 0
		for id := range rig.github.reads() {
			if number, _ := strconv.Atoi(id); number < 70000+acme.objects {
				checks++
			}
		}
		if queries := len(rig.queries()); queries != passes/2 || checks != passes/2 {
			t.Errorf("ten cut passes sent %d queries and read %d check runs, want %d of each\n%s", queries, checks, passes/2, rig.logs)
		}
	})

	t.Run("a list of five pages is due first", func(t *testing.T) {
		t.Parallel()
		const pages = 5
		rig, sha := newNeedsRig(t), headSHA(721)
		rig.openHead(testRepo, 721, sha)
		rig.doneRun(1, 101, sha, otherApp, mins(0))
		rig.doneSuite(101, sha, pages*objectsPerPage, 1, mins(0))
		var listing []string
		for page := range pages {
			var runs []string
			for n := range objectsPerPage {
				runs = append(runs, runJSON(int64(1+page*objectsPerPage+n), 101, otherApp, sha, "completed", "success", mins(0)))
			}
			key := strings.Replace(suiteListing(101), "&page=1&", fmt.Sprintf("&page=%d&", 1+page), 1)
			answer := needAnswer{status: http.StatusOK, body: fmt.Sprintf(`{"total_count":%d,"check_runs":[%s]}`, pages*objectsPerPage, strings.Join(runs, ","))}
			if page < pages-1 {
				answer.next = page + 2
			}
			rig.set(key, answer)
			listing = append(listing, key)
		}
		var behind []string
		for id := int64(1001); id <= 1002; id++ {
			rig.unsettledRun(id, 102, sha, mins(20))
			rig.set(runRead(id), needAnswer{status: http.StatusOK, body: runJSON(id, 102, testApp, sha, "completed", "success", mins(20))})
			behind = append(behind, runRead(id))
		}
		const lookupAndToken = 2
		for i, pass := range []struct {
			mayTake int
			want    []string
		}{{lookupAndToken + 1, behind[:1]}, {1, behind[1:]}, {20, listing}} {
			rig.step.ReadsPerPass = pass.mayTake
			if got := rig.passAt(mins(29+i), time.Minute); !slices.Equal(got, pass.want) {
				t.Errorf("pass %d may send %d requests and read %q, want %q\n%s", i+1, pass.mayTake, got, pass.want, rig.logs)
			}
			rig.apply()
		}
	})
}

type rangePlace struct {
	storedPlace
	first, last int64
}

func (rig *budgetRig) rangePlaces() []rangePlace {
	rig.t.Helper()
	places, err := collect(rig.t.Context(), rig.pool, `select first_seq, last_seq, after_raw, after_receipt, after_guid, phase
		from ci_loss_recovery order by first_seq`, func(p *rangePlace) []any {
		return []any{&p.first, &p.last, &p.raw, &p.receipt, &p.guid, &p.phase}
	})
	if err != nil {
		rig.t.Fatal(err)
	}
	return places
}

func (rig *budgetRig) wantNothingPassed(when string) {
	rig.t.Helper()
	reads := rig.github.reads()
	for _, p := range rig.rangePlaces() {
		for seq := p.first; seq <= p.last; seq++ {
			id := strconv.FormatInt(70000+seq-1, 10)
			if reads[id] == 0 && (p.phase != "ready" || !p.before(seq)) {
				rig.t.Errorf("%s the range %d to %d stands at %+v, past object %s, which nobody read", when, p.first, p.last, p.storedPlace, id)
				break
			}
		}
	}
}

func (rig *budgetRig) wantEachReadOnce(when string, objects int, butTwice ...string) {
	rig.t.Helper()
	reads := rig.github.reads()
	for _, id := range budgetIDs(0, objects) {
		want := 1
		if slices.Contains(butTwice, id) {
			want = 2
		}
		if reads[id] != want {
			rig.t.Errorf("%s object %s was read %d times, want %d", when, id, reads[id], want)
		}
	}
}

// The stored place of a range stands before each object that nobody read, whichever loop reached the
// range and on whichever limit.
//
//   - Two ranges and two installations: acme's requests end in the first range, and beta's reads go on
//     into the second. Then acme's objects in the second are read by the next pass.
//   - The same where REST is full and GraphQL is not, and where a deploy cuts the pass. The read that was
//     on its way at the cut keeps its claim, and is repeated once the claim has lapsed.
//   - The list of an open pull request's check runs fails, and the pass has room for three of its five
//     objects alone.
//   - Nine ranges, of which the first eight have nothing to send: they wait for their 72 hours, or hold
//     only objects of an installation whose limit is full, or of a repository that the App is not on. The
//     ninth is read in the same pass.
//   - Two ranges are over 72 hours old, and the lookup of their repository fails once. Neither is
//     finished, and the next pass reads what they owe.
//
// Control: the place goes behind the last object that was read (the first four fail).
func TestAPlaceNeverPassesAnObjectThatNoLoopRead(t *testing.T) {
	t.Parallel()
	reset := time.Now().Add(50 * time.Minute).Truncate(time.Second)
	account := func(name string, id int64, objects int) *budgetAccount {
		return &budgetAccount{name: name, id: id, objects: objects, used: 1, reset: reset}
	}
	quick := func(rig *budgetRig) *budgetRig {
		rig.step.ReadPace = time.Millisecond
		return rig
	}

	t.Run("one installation goes further than the other", func(t *testing.T) {
		t.Parallel()
		const first, mine, others = 150, 5, 20
		acme, beta := account("acme", 101, first+mine), account("beta", 102, others)
		rig := quick(newBudgetRig(t, budgetSetup{cuts: []int{first}, order: append(slices.Repeat([]string{"acme"}, first+mine),
			slices.Repeat([]string{"beta"}, others)...)}, acme, beta))
		rig.pass(t.Context())
		if got := rig.github.taken(); got["beta"].reads != others || got["acme"].reads >= first {
			t.Fatalf("the pass read %d of beta's %d objects and %d of acme's, want beta's all and acme's requests to end in the first range",
				got["beta"].reads, others, got["acme"].reads)
		}
		rig.wantNothingPassed("after the first pass")
		rig.pass(t.Context())
		rig.wantEachReadOnce("after the second pass", first+mine+others)
	})

	const each = 40
	evenIsStatus := func(n int) bool { return n%2 == 0 }

	t.Run("REST is full and GraphQL is not", func(t *testing.T) {
		t.Parallel()
		acme := account("acme", 101, 2*each)
		acme.isStatus = evenIsStatus
		rig := newBudgetRig(t, budgetSetup{cuts: []int{each}}, acme)
		rig.use(acme, ceilingUsed, 1)
		quick(rig)
		if read := rig.pass(t.Context()); len(read) != each {
			t.Fatalf("the pass read %v, want the %d statuses", read, each)
		}
		rig.wantNothingPassed("with REST full")
		rig.use(acme, 1, 1)
		quick(rig).pass(t.Context())
		rig.wantEachReadOnce("once REST has room", 2*each)
	})

	t.Run("a deploy cuts the pass", func(t *testing.T) {
		t.Parallel()
		acme := account("acme", 101, 2*each)
		acme.isStatus = evenIsStatus
		rig := quick(newBudgetRig(t, budgetSetup{cuts: []int{each}}, acme))
		rig.seen(acme)
		const cut = "70005"
		rig.cutPassAt(cut, false)
		if queried := rig.queries(); len(queried) < 2 || queried[1][0] != strconv.Itoa(70000+each) {
			t.Fatalf("before the cut the pass sent the queries %v, want one in each range", queried)
		}
		rig.wantNothingPassed("after the cut")
		rig.ageClaims(CIRepairClaimLease + time.Minute)
		rig.pass(t.Context())
		rig.wantEachReadOnce("once the claim of the read that was cut has lapsed", 2*each, cut)
	})

	t.Run("the list of an open pull request fails", func(t *testing.T) {
		t.Parallel()
		const atOpenHead, others, lookupTokenAndList, alone = 5, 4, 3, 3
		rig, sha := newNeedsRig(t), headSHA(760)
		rig.loseCopies(atOpenHead + others)
		rig.openHead(testRepo, 760, sha)
		for seq := 1; seq <= atOpenHead+others; seq++ {
			at := sha
			if seq > atOpenHead {
				at = headSHA(760 + seq)
			}
			rig.receipt(seq, at, contracts.GithubCheckRun, int64(seq), "", 0)
			rig.set(runRead(int64(seq)), needAnswer{status: http.StatusOK, body: runJSON(int64(seq), 101, testApp, at, "completed", "success", mins(15))})
		}
		rig.set(checksPage(sha, 1), needAnswer{status: http.StatusBadGateway, body: `{"message":"Server Error"}`})
		rig.step.ReadsPerPass = lookupTokenAndList + alone
		read := rig.passAt(mins(29), time.Minute)
		if len(read) != 1+alone || read[0] != checksPage(sha, 1) {
			t.Fatalf("the pass read %q, want the list and then %d objects alone\n%s", read, alone, rig.logs)
		}
		var after int64
		if err := rig.pool.QueryRow(t.Context(), `select after_raw from ci_loss_recovery where phase = 'ready' and after_guid = ''`).Scan(&after); err != nil {
			t.Fatal(err)
		}
		for seq := int64(1); seq <= atOpenHead+others; seq++ {
			if !slices.Contains(read, runRead(seq)) {
				if after > seq {
					t.Errorf("the range stands at %d, past object %d, which nobody read", after, seq)
				}
				break
			}
		}
		rig.step.ReadsPerPass = 0
		read = append(read, rig.passAt(mins(30), time.Minute)...)
		for seq := int64(1); seq <= atOpenHead+others; seq++ {
			if n := len(slices.DeleteFunc(slices.Clone(read), func(key string) bool { return key != runRead(seq) })); n != 1 {
				t.Errorf("two passes read object %d %d times alone, want once: %q", seq, n, read)
			}
		}
	})

	const empty, behind = 8, 5
	var single []int
	for n := range empty {
		single = append(single, n+1)
	}
	for _, row := range []struct {
		name string
		rig  func(t *testing.T) *budgetRig
	}{
		{"eight ranges that wait for their 72 hours", func(t *testing.T) *budgetRig {
			rig := newBudgetRig(t, budgetSetup{cuts: single}, account("acme", 101, empty+behind))
			if _, err := rig.pool.Exec(t.Context(), `update ci_receipt_debts set recovery_checked = true where raw_seq <= $1`, empty); err != nil {
				t.Fatal(err)
			}
			return rig
		}},
		{"eight ranges of an installation whose limit is full", func(t *testing.T) *budgetRig {
			beta := account("beta", 102, empty)
			beta.used = ceilingUsed
			return newBudgetRig(t, budgetSetup{cuts: single, order: append(slices.Repeat([]string{"beta"}, empty),
				slices.Repeat([]string{"acme"}, behind)...)}, account("acme", 101, behind), beta)
		}},
		{"eight ranges of a repository without the App", func(t *testing.T) *budgetRig {
			acme := account("acme", 101, behind)
			acme.removed = empty
			return newBudgetRig(t, budgetSetup{cuts: single}, acme)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := quick(row.rig(t))
			if read, want := rig.pass(t.Context()), budgetIDs(empty, behind); !slices.Equal(read, want) {
				t.Errorf("the pass read %v, want the ninth range's %v\n%s", read, want, rig.logs)
			}
			for _, p := range rig.rangePlaces()[:empty] {
				if p.phase != "ready" {
					t.Errorf("the range at %d is %s, want it ready", p.first, p.phase)
				}
			}
		})
	}

	t.Run("a lookup fails once over two ranges older than 72 hours", func(t *testing.T) {
		t.Parallel()
		acme := account("acme", 101, 0)
		acme.flaky = 4
		rig := quick(newBudgetRig(t, budgetSetup{cuts: []int{2}}, acme))
		if _, err := rig.pool.Exec(t.Context(), `update ci_loss_recovery set observed_at = now() - interval '73 hours'`); err != nil {
			t.Fatal(err)
		}
		for i, pass := range []struct {
			failing bool
			read    int
			phase   string
		}{{true, 0, "ready"}, {false, 4, "ready"}, {false, 0, "finished"}} {
			rig.setGitHub(func(g *budgetGitHub) { g.failing = pass.failing })
			read := rig.pass(t.Context())
			for _, p := range rig.rangePlaces() {
				if len(read) != pass.read || p.phase != pass.phase {
					t.Errorf("pass %d read %v and left the range at %d %s, want %d objects and %s\n%s", i+1, read, p.first, p.phase, pass.read, pass.phase, rig.logs)
				}
			}
			if _, err := rig.pool.Exec(t.Context(), `insert into applied_deliveries (delivery_id, effect) select message_id, 'ci_' || kind from ci_repair_outbox on conflict do nothing`); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// The heads of open pull requests get four of each six requests for lost objects, and the object that is
// owed the longest gets the other two. 100 old check runs, each at a commit of its own, are lost before
// ten workflow runs at each of two open heads, more than a pass can read. The workflow runs were started
// again, so each is read alone, and those of the two heads alternate in time. Until both heads are
// complete the reads go open, oldest, open, and so on. The head whose first receipt came earlier is
// complete before the other begins, and nothing is read twice. Control: the reads go in the order of age
// alone.
func TestAnOpenPullRequestGetsItsTurnBesideTheOldest(t *testing.T) {
	t.Parallel()
	const old, atHead = 100, 10
	rig := newNeedsRig(t)
	rig.loseCopies(old + 2*atHead)
	kinds := map[string]string{}
	for seq := 1; seq <= old; seq++ {
		id, sha := int64(seq), headSHA(5000+seq)
		rig.receipt(seq, sha, contracts.GithubCheckRun, id, "", 0)
		rig.set(runRead(id), needAnswer{status: http.StatusOK, body: runJSON(id, 100+id, testApp, sha, "completed", "success", mins(15))})
		kinds[runRead(id)] = "oldest"
	}
	names := []string{"first head", "second head"}
	for head, name := range names {
		rig.openHead(testRepo, 780+head, headSHA(780+head))
		for n := range atHead {
			id := int64(9000 + 100*head + n)
			body, err := json.Marshal(newTestAttempt(id, 2, 100000+id, headSHA(780+head), mins(15)).object(t))
			if err != nil {
				t.Fatal(err)
			}
			key := fmt.Sprintf("GET /repos/%s/actions/runs/%d/attempts/2", testRepo, id)
			rig.receipt(old+1+2*n+head, headSHA(780+head), contracts.GithubWorkflowRun, id, "", 2)
			rig.set(key, needAnswer{status: http.StatusOK, body: string(body)})
			kinds[key] = name
		}
	}
	read := rig.passAt(mins(29), time.Minute)
	const lookupAndToken, forHeads = 2, 2 * atHead * 3 / 2
	if len(read) != CIRepairReadsPerPass-lookupAndToken {
		t.Errorf("the pass sent %d reads, want %d", len(read), CIRepairReadsPerPass-lookupAndToken)
	}
	var want, got []string
	for n := range forHeads {
		kind := names[n/(forHeads/2)]
		if n%3 == 1 {
			kind = "oldest"
		}
		want = append(want, kind)
	}
	times := map[string]int{}
	for _, key := range read {
		got = append(got, kinds[key])
		if times[key]++; times[key] == 2 {
			t.Errorf("the pass read %s twice", key)
		}
	}
	if len(got) < forHeads || !slices.Equal(got[:forHeads], want) || slices.ContainsFunc(got[forHeads:], func(kind string) bool { return kind != "oldest" }) {
		t.Errorf("the reads go to %q, want %q and then the oldest\n%s", got, want, rig.logs)
	}
}
