package cievents

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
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
