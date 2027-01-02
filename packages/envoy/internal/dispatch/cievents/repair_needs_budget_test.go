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

const firstSilentRun = 80000

func (w *world) silentRun(id int64, at time.Time) {
	w.t.Helper()
	w.openHead("acme/app", int(id), headSHA(int(id)))
	w.run(runRow{ID: id, Repo: "acme/app", HeadSHA: headSHA(int(id)), runState: runState{AppID: otherApp, AppSlug: "app", CheckSuiteID: id,
		Status: "in_progress", StartedAt: &at}, FirstDeliveryAt: &at, LastDeliveryAt: &at})
}

// The question about a silent run goes last. Such a run has not ended, no message proves that it should
// have, and its head has been quiet for Waits.W. 60 of them, each at a commit of its own, are due before
// every other need, and more lost objects are owed than a pass can read. With 45 unresolved runs owed the
// needs' 40 requests of a pass go to these. With 20 others owed the pass sends these and then 10 for
// silent runs. One of the 20 is silent too, and by that need it was due before its suite's completion made
// it due by the other: it goes with the others. With nothing else owed the pass sends 10. Controls:
// silent runs go in the order of the other needs; an object goes by the need that was due first.
func TestAQuestionAboutASilentRunGoesLast(t *testing.T) {
	t.Parallel()
	const silent, both, lost = 60, firstSilentRun + 1000, 200
	for _, row := range []struct {
		name                             string
		others, lost                     int
		alsoSilent                       bool
		wantOthers, wantSilent, wantLost int
	}{
		{"with 45 others", 45, lost, false, 40, 0, 60},
		{"with 20 others, one of them silent too", 19, lost, true, 20, 10, 70},
		{"with nothing else owed", 0, 1, false, 0, 10, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			acme := &budgetAccount{name: "acme", id: 101, objects: row.lost, used: 1, reset: time.Now().Add(50 * time.Minute).Truncate(time.Second)}
			rig := newBudgetRig(t, budgetSetup{}, acme)
			rig.step.ReadPace = time.Millisecond
			w := rig.seedNeeds(0, row.others)
			ago := func(minutes int) time.Time {
				return time.Now().UTC().Truncate(time.Second).Add(-time.Duration(minutes) * time.Minute)
			}
			for n := range silent {
				w.silentRun(int64(firstSilentRun+n), ago(300-n))
			}
			if row.alsoSilent {
				w.silentRun(both, ago(200))
				w.doneSuite(both, headSHA(both), 1, 1, ago(150))
			}
			if row.lost == 1 {
				w.exec(`update ci_receipt_debts set recovery_checked = true`)
			}
			rig.seen(acme)
			var others, quiet, lost int
			var ofSilent []string
			for _, id := range rig.pass(t.Context()) {
				switch number, _ := strconv.Atoi(id); {
				case number >= firstNeed || number == both:
					others++
				case number >= firstSilentRun:
					quiet++
					ofSilent = append(ofSilent, id)
				default:
					lost++
				}
			}
			if others != row.wantOthers || quiet != row.wantSilent || lost != row.wantLost {
				t.Errorf("the pass read %d other needs, %d silent runs and %d lost objects, want %d, %d and %d\n%s",
					others, quiet, lost, row.wantOthers, row.wantSilent, row.wantLost, rig.logs)
			}
			for n, id := range ofSilent {
				if id != strconv.Itoa(firstSilentRun+n) {
					t.Errorf("the pass read the silent runs %v, want those that were due first", ofSilent)
					break
				}
			}
			if row.alsoSilent && rig.github.reads()[strconv.Itoa(both)] != 1 {
				t.Errorf("the run that is due by two needs was not read")
			}
		})
	}
}
