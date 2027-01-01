package cievents

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/testnatsstream"
)

const firstNeed = 90000

var needsSHA = headSHA(700)

func (rig *budgetRig) seedNeeds(statuses, runs int) *world {
	rig.t.Helper()
	ackCopies(rig.t, rig.jetStream())
	activatedLongAgo(rig.t, rig.pool)
	w := &world{t: rig.t, pool: rig.pool}
	w.openHead("acme/app", 1, needsSHA)
	began := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	for i := range statuses {
		w.exec(`insert into ci_commit_statuses (repo, repository_id, head_sha, context, body_omitted, first_stored_at, last_delivery_at,
			last_message_at, stream_seq, stream_epoch, delivery) values ('acme/app', $1, $2, $3, true, $4, $4, $4, 1, $5, 'marker')`,
			testRepoID, needsSHA, "ci/"+strconv.Itoa(firstNeed+i), began.Add(time.Duration(i)*time.Second), testEpoch)
	}
	for i := range runs {
		w.unresolvedRun(int64(firstNeed+statuses+i), began.Add(time.Hour+time.Duration(i)*time.Second))
	}
	return w
}

func (w *world) unresolvedRun(id int64, at time.Time) {
	w.t.Helper()
	w.unresolvedRunIn("acme/app", id, at)
}

func (w *world) unresolvedRunIn(repo string, id int64, at time.Time) {
	w.t.Helper()
	w.run(runRow{ID: id, Repo: repo, HeadSHA: needsSHA, runState: runState{AppID: otherApp, CheckSuiteID: 1, Status: "completed",
		Conclusion: "failure", CompletedAt: &at}, FirstDeliveryAt: &at, LastDeliveryAt: &at, Unresolved: true, UnresolvedAt: &at})
}

type passReads struct {
	statuses, runs, lost int
	twice                []string
}

func (rig *budgetRig) readSoFar(statuses int) passReads {
	rig.t.Helper()
	var got passReads
	for id, n := range rig.github.reads() {
		number, err := strconv.Atoi(id)
		if err != nil {
			rig.t.Fatal(err)
		}
		switch {
		case number < firstNeed:
			got.lost++
		case number < firstNeed+statuses:
			got.statuses++
		default:
			got.runs++
		}
		if n > 1 {
			got.twice = append(got.twice, id)
		}
	}
	return got
}

// The objects that the record proves incomplete and the lost objects share the CIRepairReadsPerPass
// requests that an installation has in a pass. The kinds take turns, a lost object first. While one is
// owed that the pass can read, the needs take at most NeedReadsPerPass, NeedGraphQLReadsPerPass of them
// by GraphQL, and the lost objects get the rest. acme owes 15 status contexts, due first, and 45
// unresolved runs, and has lost so many copies that all are read in three passes. With nothing lost one
// pass sends all needs but five of the statuses. In the last row more is owed of each kind on each limit
// than a pass may send, and passes are cut in the middle: no pass goes over a bound, the bound of 13
// queries for lost statuses among them, and nothing but the object that was on its way at a cut is read
// twice. Each row has its own rig. Controls, each a change of the rule and not of a constant: the needs
// take a whole pass; the needs get one request in a pass; the needs have a budget beside the pass's; the
// needs have no limit of their own for GraphQL; the needs go after the recovery; a pass past the hour's
// 17 still reads the needs (each fails).
func TestNeedsAndLostObjectsShareTheHundred(t *testing.T) {
	t.Parallel()
	const (
		statuses, runs = 15, 45
		credentials    = 2
		lost           = 2*CIRepairReadsPerPass - NeedReadsPerPass
	)
	owing := func(t *testing.T) (*budgetRig, *budgetAccount) {
		t.Helper()
		acme := &budgetAccount{name: "acme", id: 101, objects: lost, used: 1, reset: time.Now().Add(50 * time.Minute).Truncate(time.Second)}
		rig := newBudgetRig(t, budgetSetup{}, acme)
		rig.step.ReadPace = time.Millisecond
		rig.seedNeeds(statuses, runs)
		return rig, acme
	}
	check := func(t *testing.T, rig *budgetRig, when string, want passReads) {
		t.Helper()
		got := rig.readSoFar(statuses)
		if got.statuses != want.statuses || got.runs != want.runs || got.lost != want.lost || len(got.twice) != 0 {
			t.Errorf("%s GitHub was asked for %+v, want %+v and nothing twice\n%s", when, got, want, rig.logs)
		}
	}

	t.Run("a process with no token", func(t *testing.T) {
		t.Parallel()
		rig, acme := owing(t)
		rig.pass(t.Context())
		check(t, rig, "after one pass", passReads{statuses: NeedGraphQLReadsPerPass,
			runs: NeedReadsPerPass - NeedGraphQLReadsPerPass, lost: CIRepairReadsPerPass - NeedReadsPerPass - credentials})
		sent := rig.github.taken()[acme.name]
		if requests(sent) != CIRepairReadsPerPass || sent.lookups != 1 || sent.mints != 1 || sent.mostInFlight > 1 {
			t.Errorf("the pass sent %d requests (%+v), want %d with the one lookup and the one token among them, one at a time",
				requests(sent), sent, CIRepairReadsPerPass)
		}
		applied, _ := applyAnswers(t, rig.jetStream(), rig.pool, 0)
		rig.pass(t.Context())
		check(t, rig, "after two passes", passReads{statuses: statuses, runs: runs,
			lost: 2*CIRepairReadsPerPass - statuses - runs - credentials})
		if both := requests(rig.github.taken()[acme.name]); both != 2*CIRepairReadsPerPass {
			t.Errorf("two passes sent %d requests, want %d", both, 2*CIRepairReadsPerPass)
		}
		applyAnswers(t, rig.jetStream(), rig.pool, applied)
		rig.pass(t.Context())
		check(t, rig, "after three passes", passReads{statuses: statuses, runs: runs, lost: lost})
		if begun := rig.passesBegun(); begun != 3 {
			t.Errorf("%d passes are recorded, want 3", begun)
		}
	})

	t.Run("no need is owed", func(t *testing.T) {
		t.Parallel()
		acme := &budgetAccount{name: "acme", id: 101, objects: lost, used: 1, reset: time.Now().Add(50 * time.Minute).Truncate(time.Second)}
		rig := newBudgetRig(t, budgetSetup{}, acme)
		rig.step.ReadPace = time.Millisecond
		rig.seedNeeds(0, 0)
		rig.seen(acme)
		rig.pass(t.Context())
		check(t, rig, "with no need", passReads{lost: CIRepairReadsPerPass})
	})

	t.Run("17 passes began", func(t *testing.T) {
		t.Parallel()
		rig, acme := owing(t)
		rig.seen(acme)
		if _, err := rig.pool.Exec(t.Context(), `insert into ci_repair_passes (started_at)
			select clock_timestamp() - n * interval '1 minute' from generate_series(1, $1::integer) n`, CIRepairPassesPerHour); err != nil {
			t.Fatal(err)
		}
		rig.pass(t.Context())
		check(t, rig, "with 17 passes begun", passReads{})
		if sent := rig.github.taken()[acme.name]; sent != (budgetCounts{}) {
			t.Errorf("the 18th pass sent %+v, want nothing", sent)
		}
	})

	t.Run("at the ceiling, then under it", func(t *testing.T) {
		t.Parallel()
		rig, acme := owing(t)
		at := func(rest, graphQL int) {
			rig.use(acme, rest, graphQL)
			rig.step.ReadPace = time.Millisecond
			rig.seen(acme)
		}
		at(usedCeiling(gitHubLimit), usedCeiling(gitHubGraphQLLimit))
		rig.pass(t.Context())
		check(t, rig, "at 55% of both limits", passReads{})
		const byREST, needsByREST = 35, 14
		at(usedCeiling(gitHubLimit)-byREST, 1)
		rig.pass(t.Context())
		check(t, rig, "with 35 REST requests left under 55%",
			passReads{statuses: NeedGraphQLReadsPerPass, runs: needsByREST, lost: byREST - needsByREST})
	})

	t.Run("a pass cut after its first request", func(t *testing.T) {
		t.Parallel()
		rig, acme := owing(t)
		rig.seen(acme)
		ctx, cancel := context.WithCancel(t.Context())
		rig.step.turnTaken = cancel
		if got := rig.pass(ctx); !slices.Equal(got, budgetIDs(0, 1)) {
			t.Fatalf("the cut pass read %v, want the oldest lost object alone", got)
		}
		rig.step.turnTaken = nil
		applyAnswers(t, rig.jetStream(), rig.pool, 0)
		rig.pass(t.Context())
		check(t, rig, "after the repeated pass", passReads{statuses: NeedGraphQLReadsPerPass,
			runs: NeedReadsPerPass - NeedGraphQLReadsPerPass, lost: 1 + CIRepairReadsPerPass - NeedReadsPerPass})
	})

	t.Run("nothing is lost", func(t *testing.T) {
		t.Parallel()
		acme := &budgetAccount{name: "acme", id: 101, objects: 1, used: 1, reset: time.Now().Add(50 * time.Minute).Truncate(time.Second)}
		rig := newBudgetRig(t, budgetSetup{}, acme)
		rig.step.ReadPace = time.Millisecond
		rig.seedNeeds(statuses, runs)
		if _, err := rig.pool.Exec(t.Context(), `update ci_receipt_debts set recovery_checked = true`); err != nil {
			t.Fatal(err)
		}
		rig.pass(t.Context())
		check(t, rig, "with nothing lost", passReads{statuses: NeedGraphQLReadsPerPass, runs: runs})
	})

	t.Run("more of each kind than a pass may send, and passes that are cut", func(t *testing.T) {
		t.Parallel()
		const each, mostNeeds, mostNeedQueries, mostLostQueries = 300, 40, 10, 13
		acme := &budgetAccount{name: "acme", id: 101, objects: 2 * each, isStatus: func(n int) bool { return n%2 == 0 }, used: 1,
			reset: time.Now().Add(50 * time.Minute).Truncate(time.Second)}
		rig := newBudgetRig(t, budgetSetup{}, acme)
		rig.step.ReadPace = time.Millisecond
		rig.seedNeeds(statuses, runs)
		cuts := []string{"70011", "", "70161", "", "", "", ""}
		var applied uint64
		for n, cut := range cuts {
			before, sent, queries := rig.readSoFar(statuses), requests(rig.github.taken()[acme.name]), len(rig.queries())
			if cut == "" {
				rig.pass(t.Context())
			} else {
				rig.cutPassAt(cut, false)
			}
			after := rig.readSoFar(statuses)
			needQueries := after.statuses - before.statuses
			needs, took := needQueries+after.runs-before.runs, requests(rig.github.taken()[acme.name])-sent
			lostQueries := len(rig.queries()) - queries - needQueries
			if took > CIRepairReadsPerPass || needs > mostNeeds || needQueries > mostNeedQueries || lostQueries > mostLostQueries {
				t.Errorf("pass %d sent %d requests, %d for needs, %d of these by GraphQL, and %d queries for lost statuses, want at most %d, %d, %d and %d",
					n+1, took, needs, needQueries, lostQueries, CIRepairReadsPerPass, mostNeeds, mostNeedQueries, mostLostQueries)
			}
			applied, _ = applyAnswers(t, rig.jetStream(), rig.pool, applied)
		}
		got := rig.readSoFar(statuses)
		slices.Sort(got.twice)
		for _, id := range got.twice {
			if !slices.Contains(cuts, id) {
				t.Errorf("object %s was read twice", id)
			}
		}
		if got.statuses != statuses || got.runs != runs || got.lost < 2*each-2 {
			t.Errorf("after %d passes GitHub was asked for %+v, want all %d statuses, %d runs and %d lost objects but those on their way at a cut",
				len(cuts), got, statuses, runs, 2*each)
		}
	})
}

func TestARenamedRepositoryIsReadBesideAnUncoveredOne(t *testing.T) {
	t.Parallel()
	const renamed, renamedID, first, second, need = "acme/old", 77, firstNeed, firstNeed + 1, firstNeed + 2
	for _, row := range []struct {
		name       string
		owes       func(w *world, at time.Time)
		lost, want int
	}{
		{"with a check run", func(w *world, at time.Time) {
			w.unresolvedRunIn(renamed, need, at)
			w.exec(`update ci_check_runs set repository_id = $1 where repo = $2`, renamedID, renamed)
		}, 2, 12},
		{"with commit statuses only", func(w *world, at time.Time) {
			w.exec(`insert into ci_commit_statuses (repo, repository_id, head_sha, context, body_omitted, first_stored_at, last_delivery_at,
				last_message_at, stream_seq, stream_epoch, delivery) values ($1, $2, $3, $4, true, $5, $5, $5, 1, $6, 'marker')`,
				renamed, renamedID, needsSHA, "ci/"+strconv.Itoa(need), at, testEpoch)
			w.exec(`update ci_receipt_debts set recovery_checked = true`)
		}, 0, 7},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			acme := &budgetAccount{name: movedAccount, id: 101, objects: 2, used: 1, reset: time.Now().Add(50 * time.Minute).Truncate(time.Second),
				placeOf: func(n int) (repo, sha string) { return []string{"acme/app", renamed}[n], headSHA(70000 + n) }}
			rig := newBudgetRig(t, budgetSetup{}, acme)
			rig.step.ReadPace = time.Millisecond
			w := rig.seedNeeds(0, 0)
			w.exec(`update ci_receipt_debts set repository_id = $1 where repo = $2`, renamedID, renamed)
			began := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
			for i, repo := range []string{"acme/gone-1", "acme/gone-2"} {
				w.openHead(repo, 1, needsSHA)
				w.unresolvedRunIn(repo, int64(first+i), began.Add(time.Duration(i)*time.Second))
			}
			w.openHead(renamed, 1, needsSHA)
			row.owes(w, began.Add(time.Hour))
			rig.github.mu.Lock()
			rig.github.uncovered = func(repo string) bool { return strings.HasPrefix(repo, "acme/gone-") }
			rig.github.renamed = map[string]int64{renamed: renamedID}
			rig.github.mu.Unlock()
			rig.pass(t.Context())
			read := rig.github.reads()
			if lost := rig.readSoFar(0).lost; read[strconv.Itoa(need)] != 1 || lost != row.lost {
				t.Errorf("the pass read the renamed repository's need %d times, want once, and %d lost objects, want %d\n%s", read[strconv.Itoa(need)], lost, row.lost, rig.logs)
			}
			if read[strconv.Itoa(first)]+read[strconv.Itoa(second)] != 0 {
				t.Errorf("the pass read an object of an uncovered repository: %v", read)
			}
			if named := `"repos":"acme/gone-2","count":1`; strings.Count(rig.logs.String(), named) != 1 {
				t.Errorf("not one line says %s\n%s", named, rig.logs)
			}
			sent := rig.github.taken()[acme.name]
			if all := requests(sent) + rig.github.appLists; all != row.want {
				t.Errorf("the pass sent %d requests (%+v and %d lists of installations), want %d", all, sent, rig.github.appLists, row.want)
			}
		})
	}
}

func TestLookupsThatNameNoInstallationTakeNoPlaceOfAnotherAccount(t *testing.T) {
	t.Parallel()
	const gone, needs = 100, 30
	const firstLookups = 99
	reset := time.Now().Add(50 * time.Minute).Truncate(time.Second)
	pass := func(t *testing.T, hold func(rig *budgetRig), accounts ...*budgetAccount) (rig *budgetRig, needsRead, lostRead int) {
		rig = newBudgetRig(t, budgetSetup{}, accounts...)
		rig.step.ReadPace = time.Millisecond
		w := rig.seedNeeds(0, 0)
		began := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
		if len(accounts) > 1 {
			for n := range gone {
				repo := fmt.Sprintf("acme/gone-%d", n)
				w.openHead(repo, 1, needsSHA)
				w.unresolvedRunIn(repo, int64(firstNeed+needs+n), began.Add(time.Duration(n)*time.Second))
			}
		}
		w.openHead("widgets/app", 1, needsSHA)
		for n := range needs {
			w.unresolvedRunIn("widgets/app", int64(firstNeed+n), began.Add(time.Hour+time.Duration(n)*time.Second))
		}
		hold(rig)
		rig.pass(t.Context())
		read := rig.github.reads()
		for n := range needs {
			needsRead += read[strconv.Itoa(firstNeed+n)]
		}
		return rig, needsRead, rig.github.taken()["widgets"].reads - needsRead
	}
	widgets := func() *budgetAccount {
		return &budgetAccount{name: "widgets", id: 202, objects: 200, used: 1, reset: reset}
	}
	alone, needsAlone, lostAlone := pass(t, func(*budgetRig) {}, widgets())
	if needsAlone != needs || lostAlone == 0 {
		t.Fatalf("alone, the second account read %d needs and %d lost objects, want all %d needs and some lost objects\n%s", needsAlone, lostAlone, needs, alone.logs)
	}
	acme := &budgetAccount{name: "acme", id: 101, objects: 20, used: 1, reset: reset,
		placeOf: func(n int) (repo, sha string) { return "acme/gone-0", headSHA(70000 + n) }}
	rig, needsBeside, lostBeside := pass(t, func(rig *budgetRig) {
		rig.github.mu.Lock()
		defer rig.github.mu.Unlock()
		rig.github.failAppLists = true
		rig.github.uncovered = func(repo string) bool { return strings.HasPrefix(repo, "acme/gone-") }
		rig.github.beforeLookup = func(repo string) {
			const ended = `"msg":"dispatch ci repair: owed objects","account":"acme"`
			for end := time.Now().Add(20 * time.Second); repo == "widgets/app" && !strings.Contains(rig.logs.String(), ended); time.Sleep(10 * time.Millisecond) {
				if time.Now().After(end) {
					t.Errorf("the first account did not end its lookups in 20 s")
					return
				}
			}
		}
	}, acme, widgets())
	if needsBeside != needs || lostBeside != lostAlone-1 || rig.github.appLists != 1 {
		t.Errorf("beside the first account the second read %d needs and %d lost objects, with %d requests for the App's list, want all %d needs, %d lost objects and one request\n%s",
			needsBeside, lostBeside, rig.github.appLists, needs, lostAlone-1, rig.logs)
	}
	sent := rig.github.taken()["acme"]
	t.Logf("the first account sent %d lookups", sent.lookups)
	if sent.lookups != firstLookups {
		t.Errorf("the first account sent %d lookups, want %d", sent.lookups, firstLookups)
	}
}

// A repository that the App no longer covers takes no place of a need. acme owes a run in each of 45
// such repositories, due first, and 45 in the one that the App covers. The pass asks for the
// installation of the first repository, and names the other 44 from the App's own list. With more lost
// objects than a pass can read, 5 of its hundred requests go for credentials and lists, and of the other
// 95 the needs get their 4 of 10, all for runs that it can read. With nothing lost it reads all 45. Its
// log names the requests that it counts as those of the needs: the reads and, with nothing lost, the
// lookup of the covered repository. The rows store acme's name in its own case and as Acme. Where the
// App's own lists fail, the pass asks for each repository, and stops at the needs' share. The controls:
// a pass that asks for each repository reads no run in the first row; one that counts the lookup of the
// uncovered one, or the lists, names more; one that compares the case of the account's name leaves none
// out in the second row; one that gives the lookups back without the lists asks for all 45 in the last.
func TestRepositoriesThatTheAppDoesNotCoverTakeNoPlaceOfANeed(t *testing.T) {
	t.Parallel()
	const gone, covered, credentials = 45, 45, 5
	for _, row := range []struct {
		name, account                 string
		lost, listsFail               bool
		reads, needs, lookups, places int
	}{
		{"with lost objects", "acme", true, false, 38, 38, 2, CIRepairReadsPerPass},
		{"with lost objects, the account stored as Acme", "Acme", true, false, 38, 38, 2, CIRepairReadsPerPass},
		{"with nothing lost", "acme", false, false, covered, covered + 1, 2, covered + credentials},
		{"with lost objects, and the App's lists fail", "acme", true, true, 0, 40, 42, CIRepairReadsPerPass},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			acme := &budgetAccount{name: "acme", id: 101, objects: 200, used: 1, reset: time.Now().Add(50 * time.Minute).Truncate(time.Second)}
			rig := newBudgetRig(t, budgetSetup{}, acme)
			rig.step.ReadPace = time.Millisecond
			w := rig.seedNeeds(0, 0)
			if !row.lost {
				w.exec(`update ci_receipt_debts set recovery_checked = true`)
			}
			began := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
			for n := range gone {
				repo := fmt.Sprintf("%s/gone-%d", row.account, n)
				w.openHead(repo, 1, needsSHA)
				w.unresolvedRunIn(repo, int64(firstNeed+n), began.Add(time.Duration(n)*time.Second))
			}
			for n := range covered {
				w.unresolvedRun(int64(firstNeed+gone+n), began.Add(time.Hour+time.Duration(n)*time.Second))
			}
			rig.github.mu.Lock()
			rig.github.uncovered = func(repo string) bool { return strings.HasPrefix(repo, "acme/gone-") }
			rig.github.failAppLists = row.listsFail
			rig.github.mu.Unlock()
			rig.pass(t.Context())
			read, sent := rig.readSoFar(0), rig.github.taken()[acme.name]
			if read.runs != row.reads || sent.lookups != row.lookups {
				t.Errorf("the pass read %d runs and asked for %d installations, want %d and %d\n%s", read.runs, sent.lookups, row.reads, row.lookups, rig.logs)
			}
			if all := requests(sent) + rig.github.appLists; all != row.places {
				t.Errorf("the pass sent %d requests (%+v and %d lists of installations), want %d", all, sent, rig.github.appLists, row.places)
			}
			if counted := fmt.Sprintf(`"read":%d,"requests":%d,`, row.reads, row.needs); !strings.Contains(rig.logs.String(), counted) {
				t.Errorf("no line says %s\n%s", counted, rig.logs)
			}
			named := fmt.Sprintf(`"count":%d`, gone-1)
			if row.listsFail {
				named = "were not listed; each of them that owes an object is asked for"
			}
			if strings.Count(rig.logs.String(), named) != 1 {
				t.Errorf("not one line says %s\n%s", named, rig.logs)
			}
		})
	}
}

func (rig *needsRig) loseCopies(n int) {
	rig.t.Helper()
	for range n + 1 {
		if _, err := rig.js.Publish(cievidence.CopiesSubjectPrefix+"octo-org.octo-repo.check_run.completed", []byte("copy")); err != nil {
			rig.t.Fatal(err)
		}
	}
	if err := rig.js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Sequence: uint64(n + 1)}); err != nil {
		rig.t.Fatal(err)
	}
	applyCopies(rig.t, rig.step.Publisher.Bus, rig.pool)
	if _, err := rig.js.AddConsumer(cievidence.ReceiptsStream, &natsgo.ConsumerConfig{Durable: cievidence.ReceiptsDurable,
		FilterSubject: cievidence.ReceiptsSubjects, AckPolicy: natsgo.AckExplicitPolicy}); err != nil {
		rig.t.Fatal(err)
	}
	storeOneReceipt(rig.t, rig.js)
	hub := rig.step.Publisher.Bus
	stream, err := hub.CIStreamInfo(rig.t.Context(), cievidence.ReceiptsStream)
	if err != nil {
		rig.t.Fatal(err)
	}
	consumer, err := hub.CIConsumerInfoOn(rig.t.Context(), cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	if err != nil {
		rig.t.Fatal(err)
	}
	rig.exec(`insert into ci_event_positions (durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at,
			consumer_created, ledger_from, ledger_checked_epoch, ledger_checked_consumer_created, ledger_checked_seq)
		values ($1, 0, $2, 1, $3, $3, $4, 0, $2, $4, 1)`, cievidence.ReceiptsDurable, stream.Epoch, stream.Now, consumer.Created)
	rig.exec(`insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase)
		values ($1, 1, $2::bigint, $2::bigint + 1, $3, $3, 'waiting')`, rig.epoch, n, stream.Now)
}

func (rig *needsRig) receipt(seq int, sha, kind string, id int64, context string, attempt int) {
	rig.t.Helper()
	received := mins(15)
	if kind == contracts.GithubStatusKind {
		received = received.Add(-sameSecondWait)
	}
	rig.exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch,
			raw_seq, received_at, receipt_seq, raw_stream)
		values ($1, $2, $3, $4, $5, $6, $7, 'lost-' || $8::bigint, $9, $8::bigint, $10, $8::bigint, $11)`,
		testRepo, testRepoID, sha, kind, id, context, attempt, seq, rig.epoch, received, cievidence.CopiesStream)
}

func (rig *needsRig) applyWithReceipts() {
	rig.t.Helper()
	last, msgs := answersAfter(rig.t, rig.js, rig.applied)
	rig.applied = last
	for _, msg := range msgs {
		applyEach(rig.t, rig.pool, msg)
		if err := pgx.BeginFunc(rig.t.Context(), rig.pool, func(tx pgx.Tx) error {
			return finishReceipt(rig.t.Context(), tx, msg, []Applied{{Repo: testRepo, SHA: msg.Repair.HeadSHA}})
		}); err != nil {
			rig.t.Fatal(err)
		}
	}
	rig.exec(`insert into applied_deliveries (delivery_id, effect) select message_id, 'ci_' || kind from ci_repair_outbox
		where published_at is not null on conflict do nothing`)
}

func (w *world) unsettledRun(id, suite int64, sha string, at time.Time) {
	w.t.Helper()
	w.run(runRow{ID: id, HeadSHA: sha, runState: runState{AppID: testApp, CheckSuiteID: suite, Status: "completed", Conclusion: "failure",
		CompletedAt: &at}, FirstDeliveryAt: &at, LastDeliveryAt: &at, Unresolved: true, UnresolvedAt: &at})
}

// While the loss recovery owes a receipt at a head, the needs there wait, so that the two read no object
// twice: each need while a receipt of anything but a status is owed, and a status while its own context
// is. That holds whenever the receipt came, for a suite's runs and for a workflow run without an attempt,
// which no receipt names as the need does, and while a claim has no answer. The first pass comes nine
// minutes after the newest proof and the next ones five minutes apart; each row names what every pass
// asks GitHub for, and the answers are applied between them. Mutants, each with the row that fails: the
// need waits only where its proof is older than the receipt ("a run whose suite completed later"); only
// for its own object ("the runs of a suite", "a workflow run without an attempt"); not for a claim ("a
// read that failed"); not for a purge that no pass has captured (the purge); for any status, or for each
// status of the head ("a status").
func TestANeedWaitsWhileTheRecoveryOwesAReceiptAtItsHead(t *testing.T) {
	t.Parallel()
	sha := headSHA(701)
	const failed = "a read that failed"
	const attemptRead = "GET /repos/" + testRepo + "/actions/runs/7777/attempts/1"
	done := func(id, suite int64) needAnswer {
		return needAnswer{status: http.StatusOK, body: runJSON(id, suite, testApp, sha, "completed", "success", mins(18))}
	}
	completedLater := func(rig *needsRig) {
		rig.openRun(1, 101, sha, testApp, mins(10))
		rig.oneAttempt(101, sha, 1)
		rig.receipt(1, sha, contracts.GithubCheckRun, 1, "", 0)
		rig.set(runRead(1), done(1, 101))
	}
	for _, row := range []struct {
		name   string
		seed   func(t *testing.T, rig *needsRig)
		passes [][]string
	}{
		{"a run whose suite completed later", func(_ *testing.T, rig *needsRig) { completedLater(rig) }, [][]string{{runRead(1)}, nil}},
		{"a run whose suite completed later, lost in a purge", func(_ *testing.T, rig *needsRig) {
			completedLater(rig)
			rig.exec(`with lost as (delete from ci_loss_recovery returning *)
				insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, operator_purge)
				select stream_epoch, first_seq, last_seq, earliest_at, observed_at, observed_at, true from lost`)
		}, [][]string{{runRead(1)}, nil}},
		{"the runs of a suite", func(_ *testing.T, rig *needsRig) {
			rig.doneRun(1, 101, sha, testApp, mins(15))
			rig.oneAttempt(101, sha, 2)
			rig.receipt(1, sha, contracts.GithubCheckRun, 2, "", 0)
			rig.set(runRead(2), done(2, 101))
		}, [][]string{{runRead(2)}, nil}},
		{"a workflow run without an attempt", func(t *testing.T, rig *needsRig) {
			rig.run(runRow{ID: 1, HeadSHA: sha, runState: runState{AppID: testApp, CheckSuiteID: 101, Status: "completed", Conclusion: "success",
				HTMLURL: "https://github.com/" + testRepo + "/actions/runs/7777/job/1"}, FirstDeliveryAt: new(mins(10)), LastDeliveryAt: new(mins(10))})
			rig.doneSuite(101, sha, 1, 1, mins(20))
			rig.receipt(1, sha, contracts.GithubWorkflowRun, 7777, "", 1)
			rig.set(attemptRead, needAnswer{status: http.StatusOK, body: string(mustJSON(t, newTestAttempt(7777, 1, 101, sha, mins(10)).object(t)))})
		}, [][]string{{attemptRead}, nil}},
		{failed, func(_ *testing.T, rig *needsRig) {
			completedLater(rig)
			rig.set(runRead(1), needAnswer{status: http.StatusBadGateway, body: `{"message":"Server Error"}`}, done(1, 101))
		}, [][]string{{runRead(1)}, nil}},
		{"a status", func(_ *testing.T, rig *needsRig) {
			for _, context := range []string{"ci/lost", "ci/marked"} {
				rig.statusMarker(sha, context, mins(20))
				rig.set(statusRead(sha, context), needAnswer{status: http.StatusOK, body: statusContextAnswer(context)})
			}
			rig.unsettledRun(1, 101, sha, mins(20))
			rig.doneSuite(101, sha, 1, 1, mins(20))
			rig.set(runRead(1), done(1, 101))
			rig.receipt(1, sha, contracts.GithubStatusKind, 0, "ci/lost", 0)
		}, [][]string{{runRead(1), statusRead(sha, "ci/lost"), statusRead(sha, "ci/marked")}, nil}},
		{"a status at the head of a lost run", func(_ *testing.T, rig *needsRig) {
			rig.statusMarker(sha, "ci/marked", mins(20))
			rig.set(statusRead(sha, "ci/marked"), needAnswer{status: http.StatusOK, body: statusContextAnswer("ci/marked")})
			rig.receipt(1, sha, contracts.GithubCheckRun, 2, "", 0)
			rig.set(runRead(2), done(2, 101))
		}, [][]string{{runRead(2)}, {statusRead(sha, "ci/marked")}, nil}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newNeedsRig(t)
			rig.loseCopies(1)
			rig.openHead(testRepo, 701, sha)
			row.seed(t, rig)
			for i, want := range row.passes {
				got := rig.passAt(mins(29+5*i), time.Minute)
				slices.Sort(got)
				if !slices.Equal(got, want) {
					t.Errorf("pass %d read %q, want %q\n%s", i+1, got, want, rig.logs)
				}
				rig.applyWithReceipts()
				if row.name == failed {
					rig.exec(`update ci_receipt_debts set answer_after = $1`, mins(20))
				}
			}
			if row.name != failed {
				return
			}
			rig.exec(`update ci_receipt_debts set claimed_at = claimed_at - $1::bigint * interval '1 microsecond',
				answer_after = answer_after - $1::bigint * interval '1 microsecond'`, (CIRepairClaimLease + time.Minute).Microseconds())
			if got := rig.passAt(mins(39), time.Minute); !slices.Equal(got, []string{runRead(1)}) {
				t.Errorf("once the claim lapsed the pass read %q, want the run once more\n%s", got, rig.logs)
			}
		})
	}
}

// A receipt that the recovery will never read holds no need back, whatever its age. Six unresolved runs,
// each at a head of its own, have a receipt that came after the run fell due: one that is marked checked,
// one whose copy is parked, one in a range that is given up, one whose read ended Waits.W ago without an
// answer that settles it, one in no lost range, and one of a replaced stream in a purge. One pass reads each run once, as a need. Mutant: the recovery's condition loses one of its parts,
// each part in turn (the run with that receipt waits).
func TestAReceiptThatTheRecoveryNeverReadsHoldsNoNeedBack(t *testing.T) {
	t.Parallel()
	rig := newNeedsRig(t)
	rig.loseCopies(5)
	rig.exec(`insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase, unknown_reason)
		select stream_epoch, 3, 3, retained_through, earliest_at, observed_at, 'unknown', 'receipt_window_incomplete' from ci_loss_recovery`)
	rig.exec(`insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase)
		select stream_epoch, 4, 4, retained_through, earliest_at, observed_at, phase from ci_loss_recovery where phase = 'waiting'`)
	rig.exec(`update ci_loss_recovery set last_seq = 2 where first_seq = 1`)
	const replaced = 1
	rig.exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, operator_purge)
		values ($1, 6, 6, $2, $2, $2, true)`, replaced, mins(5))
	what := []string{"checked", "parked", "in a range that is given up", "read long ago without an answer that settles it", "in no lost range",
		"of a replaced stream"}
	var want []string
	for i := range what {
		seq, sha := i+1, headSHA(710+i)
		id := int64(seq)
		rig.openHead(testRepo, 710+i, sha)
		rig.unsettledRun(id, 100+id, sha, mins(10))
		rig.set(runRead(id), needAnswer{status: http.StatusOK, body: runJSON(id, 100+id, testApp, sha, "completed", "success", mins(18))})
		rig.receipt(seq, sha, contracts.GithubCheckRun, id, "", 0)
		want = append(want, runRead(id))
	}
	rig.exec(`update ci_receipt_debts set recovery_checked = true where raw_seq = 1`)
	rig.exec(`insert into ci_event_parked (stream_epoch, stream_seq, kind, subject, delivery, reason, payload, published_at)
		values ($1, 2, 'check_run', 'copies', 'lost-2', 'no_handler', '{}', $2)`, rig.epoch, mins(15))
	rig.exec(`update ci_receipt_debts set claimed_through = raw_seq, lease_through = raw_seq, claimed_at = 'infinity', answer_after = $1
		where raw_seq = 4`, mins(1))
	rig.exec(`update ci_receipt_debts set stream_epoch = $1 where raw_seq = 6`, replaced)
	got := rig.passAt(mins(12), time.Minute)
	slices.Sort(got)
	for i, read := range want {
		if n := len(slices.DeleteFunc(slices.Clone(got), func(r string) bool { return r != read })); n != 1 {
			t.Errorf("the run whose receipt is %s was read %d times, want once", what[i], n)
		}
	}
	if len(got) != len(want) || t.Failed() {
		t.Errorf("the pass read %q, want each run once\n%s", got, rig.logs)
	}
}

// The record is old until the intake has applied the recovery's answer, so the needs at its head wait that
// long too. GitHub answers a lost run with 404, which settles no receipt, so here the wait ends only once
// Waits.W has passed since the read began and the intake has taken every answer of that time. Another run
// of the head is unresolved. The second pass reads nothing: while the answer is in the table of the stored
// answers, which that pass publishes itself; while the intake has not fetched it; while a fetched answer
// is not acknowledged; while the hub has lost the durable that held it; while an answer is acknowledged
// and not applied; and inside Waits.W. In the last row the second pass publishes the answer, more than
// Waits.W after the read began, and a pass that runs while the intake holds that answer reads nothing
// either. With all answers applied the next pass reads the unresolved run, though the intake's place still
// names the last answer as open, as the intake leaves it. The release before deleted each answer from the
// table once it was published: only the first row, the fifth and the last keep one there. Mutants: the
// pass decides after it published the stored answers, or the table does not count (the first row); the
// intake's place does not count (the second to the fourth); an answer that is delivered and not
// acknowledged counts as taken (the third); a durable that is gone counts as empty (the fourth); an answer
// leaves the table once it is published (the fifth and the last); Waits.W does not count (the sixth); an
// open answer in the intake's place holds the needs without a backlog (every row with a third pass).
func TestANeedWaitsUntilTheIntakeHasTheRecoverysAnswer(t *testing.T) {
	t.Parallel()
	const wait = 10
	for _, row := range []struct {
		name          string
		refused       bool
		taken         bool
		second        int
		fetched, open int
		delivered     bool
		durableLost   bool
		stored        bool
		late          bool
	}{
		{name: "in the table of the stored answers", refused: true, second: wait + 5, fetched: wait + 4},
		{name: "not fetched", second: wait + 5, fetched: -1},
		{name: "fetched and open", second: wait + 5, fetched: wait + 4, open: 1, delivered: true},
		{name: "open in a durable that is gone", second: wait + 5, fetched: wait + 4, open: 1, durableLost: true},
		{name: "acknowledged and not applied", stored: true, taken: true, second: wait + 5, fetched: wait + 4},
		{name: "inside the wait", taken: true, second: wait - 5, fetched: wait - 6},
		{name: "published after the wait and open", refused: true, late: true, second: wait + 5, fetched: wait + 4},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newNeedsRig(t)
			addAnswersDurable(t, rig.js)
			start, sha := time.Now().UTC().Truncate(time.Second), headSHA(730)
			at := func(minute int) time.Time { return start.Add(time.Duration(minute) * time.Minute) }
			loop := func(fetched int, open *time.Time) {
				rig.exec(`insert into ci_event_positions (durable, worker, stream_epoch, last_applied_seq, last_applied_published_at,
						last_commit_at, fetched_published_at, oldest_open_published_at) values ($1, 0, $2, 0, $3, $3, $3, $4)
					on conflict (durable, worker) do update set fetched_published_at = excluded.fetched_published_at,
						oldest_open_published_at = excluded.oldest_open_published_at`, cievidence.NotificationsDurable, rig.epoch, at(fetched), open)
			}
			rig.loseCopies(1)
			rig.openHead(testRepo, 730, sha)
			rig.unsettledRun(1, 101, sha, at(-60))
			rig.doneSuite(101, sha, 1, 1, at(-60))
			rig.set(runRead(1), needAnswer{status: http.StatusOK, body: runJSON(1, 101, testApp, sha, "completed", "success", at(-60))})
			rig.receipt(1, sha, contracts.GithubCheckRun, 2, "", 0)
			pass := func(what string, minute int, want ...string) {
				t.Helper()
				if got := rig.passAt(at(minute), time.Minute); !slices.Equal(got, want) {
					t.Fatalf("%s read %q, want %q\n%s", what, got, want, rig.logs)
				}
			}
			if row.refused {
				rig.step.publishRefused = func() error { return errors.New("the broker takes no message") }
			}
			pass("the recovery's pass", 0, runRead(2))
			rig.step.publishRefused = nil
			if !row.refused && !row.stored {
				rig.exec(`delete from ci_repair_outbox`)
			}
			if row.taken {
				ackAnswers(t, rig.js)
			}
			var open *time.Time
			if row.open != 0 {
				open = new(at(row.open))
			}
			loop(row.fetched, open)
			var delivered []*natsgo.Msg
			if row.delivered {
				delivered = fetchOpen(t, rig.js, testnatsstream.NotificationsStream, cievidence.NotificationsDurable)
			}
			if row.durableLost {
				if err := rig.js.DeleteConsumer(testnatsstream.NotificationsStream, cievidence.NotificationsDurable); err != nil {
					t.Fatal(err)
				}
			}
			pass("the pass before the intake has the answer", row.second)
			if row.durableLost {
				return
			}
			if row.late {
				delivered = fetchOpen(t, rig.js, testnatsstream.NotificationsStream, cievidence.NotificationsDurable)
				loop(row.second+1, new(at(row.second)))
				pass("the pass while the intake holds the late answer", row.second+2)
			}
			settle(t, delivered, (*natsgo.Msg).AckSync)
			ackAnswers(t, rig.js)
			rig.exec(`insert into applied_deliveries (delivery_id, effect) select message_id, 'ci_check_run' from ci_repair_outbox`)
			loop(row.fetched, new(at(1)))
			pass("the pass after it", wait+10, runRead(1))
		})
	}
}

// A list of a suite's runs takes a request for each of its pages, so it starts only where the pass and
// GitHub's limit have room for all of them, and until then the needs behind it go. A suite of 300 runs is
// due first and an unresolved run after it, with room for one request: in the pass, and under 55% of the
// REST limit. Each time the pass reads the run alone. Mutants: the list ends the needs of the pass (both
// rows fail); the list goes whatever room the pass has (the first row); whatever room the limit has (the
// second).
func TestAListThatDoesNotFitLeavesItsPlaceToTheNextNeed(t *testing.T) {
	t.Parallel()
	const lookupAndToken = 2
	for _, row := range []struct {
		room string
		set  func(rig *needsRig)
	}{
		{"in the pass", func(rig *needsRig) { rig.step.ReadsPerPass = lookupAndToken + 1 }},
		{"under the limit", func(rig *needsRig) { rig.used = usedCeiling(needsRigLimit) - 1 }},
	} {
		t.Run(row.room, func(t *testing.T) {
			t.Parallel()
			rig := newNeedsRig(t)
			sha := headSHA(720)
			rig.openHead(testRepo, 720, sha)
			rig.doneRun(1, 101, sha, otherApp, mins(0))
			rig.doneSuite(101, sha, 300, 1, mins(0))
			rig.unsettledRun(2, 102, sha, mins(20))
			row.set(rig)
			if got, want := rig.passAt(mins(29), time.Minute), []string{runRead(2)}; !slices.Equal(got, want) {
				t.Errorf("with room for one request %s the pass read %q, want %q\n%s", row.room, got, want, rig.logs)
			}
		})
	}
}
