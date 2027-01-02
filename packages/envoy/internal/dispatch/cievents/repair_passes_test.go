package cievents

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubsend"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const gitHubGraphQLCeiling = 6875

type storedPlace struct {
	raw, receipt int64
	guid, phase  string
}

func (p storedPlace) before(raw int64) bool {
	return p.raw < raw || p.raw == raw && p.guid == ""
}

func (rig *budgetRig) place() storedPlace {
	rig.t.Helper()
	var p storedPlace
	if err := rig.pool.QueryRow(rig.t.Context(), `select after_raw, after_receipt, after_guid, phase from ci_loss_recovery`).
		Scan(&p.raw, &p.receipt, &p.guid, &p.phase); err != nil {
		rig.t.Fatal(err)
	}
	return p
}

func (rig *budgetRig) passesBegun() int {
	rig.t.Helper()
	var n int
	if err := rig.pool.QueryRow(rig.t.Context(), `select count(*) from ci_repair_passes`).Scan(&n); err != nil {
		rig.t.Fatal(err)
	}
	return n
}

func (rig *budgetRig) oldestPassBegan(ago time.Duration) {
	rig.t.Helper()
	ctx := rig.t.Context()
	if err := pgx.BeginFunc(ctx, rig.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update ci_repair_passes
			set started_at = clock_timestamp() - $1::bigint * interval '1 microsecond'
			where started_at = (select min(started_at) from ci_repair_passes)`, ago.Microseconds()); err != nil {
			return err
		}
		var oldest, now time.Time
		if err := tx.QueryRow(ctx, `select min(minute), date_trunc('minute', clock_timestamp()) from github_send_allowances where share = $1`,
			passShare.Key).Scan(&oldest, &now); err != nil {
			return err
		}
		if err := githubsend.GiveBack(ctx, tx, lockSendShares, oldest, passShare); err != nil {
			return err
		}
		return githubsend.Count(ctx, tx, lockSendShares, now.Add(-ago), passShare)
	}); err != nil {
		rig.t.Fatal(err)
	}
}

func (rig *budgetRig) usesOf(share githubsend.Share) (uses int) {
	rig.t.Helper()
	if err := rig.pool.QueryRow(rig.t.Context(), `select coalesce(sum(used), 0) from github_send_allowances where share = $1`, share.Key).
		Scan(&uses); err != nil {
		rig.t.Fatal(err)
	}
	return uses
}

func (rig *budgetRig) pass(ctx context.Context) []string {
	rig.t.Helper()
	before := rig.github.reads()
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	var read []string
	for id, n := range rig.github.reads() {
		if n > before[id] {
			read = append(read, id)
		}
	}
	slices.Sort(read)
	return read
}

func (rig *budgetRig) oldestUnread(objects, n int, eligible func(n int) bool) []string {
	reads := rig.github.reads()
	var ids []string
	for i := 0; i < objects && len(ids) < n; i++ {
		if id := strconv.Itoa(70000 + i); reads[id] == 0 && (eligible == nil || eligible(i)) {
			ids = append(ids, id)
		}
	}
	return ids
}

func (rig *budgetRig) use(a *budgetAccount, rest, graphQL int) {
	rig.github.mu.Lock()
	a.used, a.graphQLUsed = rest, graphQL
	rig.github.mu.Unlock()
	rig.startProcess()
}

// One pass sends at most CIRepairReadsPerPass requests for each installation, REST and GraphQL
// together, its credentials included, one read at a time, and none at 55% of the limit that it draws
// on. Each row has its own rig. With 45% used and the reset ten minutes away the pass sends that many
// and no more, though the window has room for 1,500. With 30 requests left under 55% of REST it sends
// those 30, and with 3 points under 55% of GraphQL it sends 3 queries for 20 statuses each. Where REST
// objects stand between the statuses, the pass reads them once GraphQL is full, and sends as many as
// any other. At 55% of both it sends nothing at all and records no pass. Of 300 statuses in a row, 260
// go in 13 queries, and the other 40 take a request each. Two installations that both owe send a whole
// pass each, side by side.
func TestAPassSendsItsHundredAndStopsAtTheCeiling(t *testing.T) {
	t.Parallel()
	reset := time.Now().Add(10 * time.Minute).Truncate(time.Second)
	status := func(int) bool { return true }
	for _, row := range []struct {
		name     string
		accounts []*budgetAccount
		sends    int
		together int
	}{
		{name: "at 45 percent of REST", sends: CIRepairReadsPerPass,
			accounts: []*budgetAccount{{name: "acme", id: 101, objects: 600, used: gitHubLimit * 45 / 100}}},
		{name: "30 under 55 percent of REST", sends: 30,
			accounts: []*budgetAccount{{name: "acme", id: 101, objects: 150, used: ceilingUsed - 30}}},
		{name: "3 under 55 percent of GraphQL", sends: 3, together: 3,
			accounts: []*budgetAccount{{name: "acme", id: 101, objects: 150, isStatus: status, graphQLUsed: gitHubGraphQLCeiling - 3}}},
		{name: "3 under 55 percent of GraphQL, statuses between REST objects", sends: CIRepairReadsPerPass, together: 3,
			accounts: []*budgetAccount{{name: "acme", id: 101, objects: 400, isStatus: func(n int) bool { return n%2 == 0 },
				graphQLUsed: gitHubGraphQLCeiling - 3}}},
		{name: "at 55 percent of both", sends: 0,
			accounts: []*budgetAccount{{name: "acme", id: 101, objects: 150, isStatus: func(n int) bool { return n%2 == 0 },
				used: ceilingUsed, graphQLUsed: gitHubGraphQLCeiling}}},
		{name: "300 statuses in a row", sends: CIRepairReadsPerPass, together: statusQueriesPerPass,
			accounts: []*budgetAccount{{name: "acme", id: 101, objects: 400, isStatus: func(n int) bool { return n < 300 }}}},
		{name: "two installations", sends: CIRepairReadsPerPass,
			accounts: []*budgetAccount{{name: "acme", id: 101, objects: 150}, {name: "widgets", id: 202, objects: 150}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newBudgetRig(t, budgetSetup{latency: 2 * time.Millisecond}, row.accounts...)
			for _, a := range row.accounts {
				a.reset, a.used = reset, max(a.used, 1)
				rig.seen(a)
				if _, _, err := rig.client.ReadRateLimit(t.Context(), a.id); err != nil {
					t.Fatal(err)
				}
			}
			rig.step.ReadPace = time.Millisecond
			rig.pass(t.Context())
			for _, a := range row.accounts {
				got := rig.github.taken()[a.name]
				if requests(got) != row.sends {
					t.Errorf("%s: the pass sent %d requests (%+v), want %d", a.name, requests(got), got, row.sends)
				}
				if got.mostInFlight > 1 {
					t.Errorf("%s: %d reads were in flight at once, want one", a.name, got.mostInFlight)
				}
				if owed, want := rig.owed(a.name, 0), a.objects-row.sends-row.together*(statusesPerQuery-1); owed != want {
					t.Errorf("%s owes %d receipts after the pass, want %d", a.name, owed, want)
				}
			}
			if begun, want := rig.passesBegun(), min(row.sends, 1); begun != want {
				t.Errorf("%d passes are recorded, want %d", begun, want)
			}
		})
	}
}

// A pass that cannot record its start sends nothing. The table is away for one pass. That pass sends
// no request, logs the error, and leaves every receipt owed and the range at its start. With the
// table back the next pass sends all its requests.
func TestAPassThatCannotRecordItsStartSendsNothing(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: "acme", id: 101, objects: 150, used: 1, reset: time.Now().Add(50 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.step.ReadPace = time.Millisecond
	rename := func(from, to string) {
		t.Helper()
		if _, err := rig.pool.Exec(t.Context(), "alter table "+from+" rename to "+to); err != nil {
			t.Fatal(err)
		}
	}
	rename("ci_repair_passes", "ci_repair_passes_away")
	rig.pass(t.Context())
	if got := rig.github.taken()[acme.name]; got != (budgetCounts{}) || rig.owed(acme.name, 0) != acme.objects || rig.place().raw != 0 {
		t.Errorf("with no table to record the pass in, it sent %+v, owes %d of %d and left the place at %+v, want nothing sent and all owed",
			got, rig.owed(acme.name, 0), acme.objects, rig.place())
	}
	if rig.logs.Lines("record the pass before its first request; it sends none") == "" {
		t.Error("the pass that could not record its start logged no error")
	}
	rename("ci_repair_passes_away", "ci_repair_passes")
	rig.pass(t.Context())
	if got := rig.github.taken()[acme.name]; requests(got) != CIRepairReadsPerPass {
		t.Errorf("with the table back the pass sent %d requests (%+v), want %d", requests(got), got, CIRepairReadsPerPass)
	}
}

// Two owner names whose repositories one installation signs share its requests of a pass, the
// credentials among them. Each owes 150 objects, and each pass runs in a new process, which knows the
// installation of neither. GitHub answers the second name's lookup only once the first name sends
// nothing more. Together they send CIRepairReadsPerPass requests a pass, and the objects that were not
// read stay owed. The control: a lookup that counts from its answer on makes 101.
func TestTheOwnerGroupsOfOneInstallationShareItsHundred(t *testing.T) {
	t.Parallel()
	reset := time.Now().Add(50 * time.Minute).Truncate(time.Second)
	groups := []*budgetAccount{{name: "acme", id: 101, objects: 150, used: 1, reset: reset},
		{name: "acme-tools", id: 101, objects: 150, used: 1, reset: reset}}
	rig := newBudgetRig(t, budgetSetup{latency: 2 * time.Millisecond}, groups...)
	rig.github.mu.Lock()
	rig.github.beforeLookup = func(repo string) {
		for before, polls := 0, 0; repo == "acme-tools/app" && polls < 20; polls++ {
			sent := requests(rig.github.taken()["acme"])
			if sent > 1 && sent == before {
				return
			}
			before = sent
			time.Sleep(time.Second)
		}
	}
	rig.github.mu.Unlock()
	for n := 1; n <= 2; n++ {
		rig.startProcess()
		rig.step.ReadPace = time.Millisecond
		rig.pass(t.Context())
		sent, credentials, owed := 0, 0, 0
		for _, a := range groups {
			got := rig.github.taken()[a.name]
			sent, credentials, owed = sent+requests(got), credentials+got.lookups+got.mints, owed+rig.owed(a.name, 0)
		}
		if want := n * CIRepairReadsPerPass; sent != want || owed != 300-want+credentials {
			t.Errorf("after pass %d the two names sent %d requests, %d of them for credentials, and owe %d objects, want %d and %d",
				n, sent, credentials, owed, want, 300-want+credentials)
		}
	}
}

// Two owner names whose repositories one installation signs also share its pace: of the reads of both,
// any 10 in a row take at least 8 paces to arrive. The control: a pace for each name lets twice as many
// go.
func TestTheOwnerGroupsOfOneInstallationShareOnePace(t *testing.T) {
	t.Parallel()
	const objects, window = 20, 10
	reset := time.Now().Add(50 * time.Minute).Truncate(time.Second)
	groups := []*budgetAccount{{name: "acme", id: 101, objects: objects, used: 1, reset: reset},
		{name: "acme-tools", id: 101, objects: objects, used: 1, reset: reset}}
	rig := newBudgetRig(t, budgetSetup{}, groups...)
	for _, a := range groups {
		rig.seen(a)
	}
	rig.step.ReadPace = 100 * time.Millisecond
	rig.pass(t.Context())
	arrived := slices.SortedFunc(slices.Values(slices.Concat(rig.github.arrived("acme"), rig.github.arrived("acme-tools"))), time.Time.Compare)
	if len(arrived) != 2*objects {
		t.Fatalf("%d reads arrived, want %d", len(arrived), 2*objects)
	}
	for i := window; i < len(arrived); i++ {
		if span, least := arrived[i].Sub(arrived[i-window+1]), (window-2)*rig.step.ReadPace; span < least {
			t.Errorf("reads %d to %d of the installation arrived within %s, under the %s that its pace allows", i-window+2, i+1, span, least)
		}
	}
}

// The requests for a token that the reading of GitHub's counts starts take places of the installation's
// hundred: the grant's and the token's. With 98 places taken both go and the pass sends nothing more.
// With 99 only the grant's goes, and the counts stay unread. GET /rate_limit takes none. The control: a
// reading outside the count leaves the pass 2 places, so the installation gets 102 requests.
func TestATokenForTheReadingOfTheCountsTakesPlaces(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ taken, sent, readings int }{{98, 2, 1}, {99, 1, 0}} {
		t.Run(fmt.Sprintf("%d places taken", row.taken), func(t *testing.T) {
			t.Parallel()
			acme := &budgetAccount{name: "acme", id: 101, objects: 1, used: 1, reset: time.Now().Add(50 * time.Minute).Truncate(time.Second)}
			rig := newBudgetRig(t, budgetSetup{}, acme)
			rig.step.ReadPace = time.Millisecond
			p := newRepairPass(time.Now(), reconcileInterval)
			r := rig.step.installationOf(t.Context(), p, acme.name)
			rig.step.settle(p, r, acme.id)
			permit := func() error {
				_, _, err := r.permit(t.Context(), githubapp.RequestAttempt{}, func() error { return nil })
				return err
			}
			for n := range row.taken {
				if err := permit(); err != nil {
					t.Fatalf("request %d was refused: %v", n+1, err)
				}
			}
			_, err := r.readQuota(acme.id)
			if got := rig.github.taken()[acme.name]; requests(got) != row.sent || got.rateLimits != row.readings || (err == nil) != (row.readings == 1) {
				t.Errorf("the reading sent %+v and answered %v, want %d requests for the token and %d readings", got, err, row.sent, row.readings)
			}
			if err := permit(); err == nil {
				t.Error("a request after the installation's hundredth was admitted")
			}
		})
	}
}

// Passes count in two tables while two releases of Dispatch serve side by side: an older process writes
// ci_repair_passes alone. With 17 passes in either table alone the next pass sends nothing, and it adds
// no use to the other. With 4 passes in either table alone that read statuses one by one, the next pass
// asks for several and, once that fails, for none alone. A pass that sends is counted in both tables.
func TestAPassCountsForTheOldAndTheNewProcess(t *testing.T) {
	t.Parallel()
	const installation = 101
	old := func(passes int, alone ...int64) func(*testing.T, *budgetRig) {
		return func(t *testing.T, rig *budgetRig) {
			t.Helper()
			if _, err := rig.pool.Exec(t.Context(), `insert into ci_repair_passes (started_at, statuses_alone)
				select clock_timestamp() - n * interval '1 minute', coalesce($2::bigint[], '{}') from generate_series(1, $1::integer) n`,
				passes, alone); err != nil {
				t.Fatal(err)
			}
		}
	}
	shared := func(share githubsend.Share) func(*testing.T, *budgetRig) {
		return func(t *testing.T, rig *budgetRig) {
			t.Helper()
			if _, err := rig.pool.Exec(t.Context(), `insert into github_send_allowances (share, minute, used)
				select $1, date_trunc('minute', clock_timestamp()) - n * interval '1 minute', 1 from generate_series(1, $2::bigint) n`,
				share.Key, share.Limit); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, row := range []struct {
		name                       string
		before                     func(*testing.T, *budgetRig)
		together, alone            int
		old, passes, statusesAlone int
	}{
		{name: "no pass before", before: old(0), together: 1, alone: CIRepairReadsPerPass - 1, old: 1, passes: 1, statusesAlone: 1},
		{name: "17 passes of an older process", before: old(CIRepairPassesPerHour), old: CIRepairPassesPerHour},
		{name: "17 passes in the shared table", before: shared(passShare), passes: CIRepairPassesPerHour},
		{name: "4 passes of an older process with statuses alone", before: old(passesWithStatusesAlone, installation),
			together: 1, old: passesWithStatusesAlone + 1, passes: 1},
		{name: "4 passes in the shared table with statuses alone", before: shared(statusesAloneShare(installation)),
			together: 1, old: 1, passes: 1, statusesAlone: passesWithStatusesAlone},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, _ := newBatchRig(t, 2*CIRepairReadsPerPass, everyStatus, nil, nil)
			rig.setGitHub(func(g *budgetGitHub) { g.failQuery = func([]string) bool { return true } })
			row.before(t, rig)
			rig.pass(t.Context())
			var together, alone int
			for _, asked := range rig.queries() {
				if len(asked) == 1 {
					alone++
				} else {
					together++
				}
			}
			if together != row.together || alone != row.alone {
				t.Errorf("the pass sent %d queries for several statuses and %d for one, want %d and %d", together, alone, row.together, row.alone)
			}
			if got := rig.passesBegun(); got != row.old {
				t.Errorf("ci_repair_passes holds %d passes, want %d", got, row.old)
			}
			if got := rig.usesOf(passShare); got != row.passes {
				t.Errorf("github_send_allowances holds %d passes, want %d", got, row.passes)
			}
			if got := rig.usesOf(statusesAloneShare(installation)); got != row.statusesAlone {
				t.Errorf("github_send_allowances holds %d passes that read statuses alone, want %d", got, row.statusesAlone)
			}
		})
	}
}

// A pass for the commits of opened pull requests counts in both tables as a pass of the repair does. With 17
// passes in either table alone there is none, and the other gets no use.
func TestAPassForOpeningsCountsForTheOldAndTheNewProcess(t *testing.T) {
	t.Parallel()
	const (
		older  = `insert into ci_repair_passes (started_at) select clock_timestamp() - n * interval '1 minute' from generate_series(1, $1::integer) n`
		shared = `insert into github_send_allowances (share, minute, used) values ('ci-repair-passes', date_trunc('minute', clock_timestamp()), $1)`
	)
	for _, row := range []struct {
		name, insert string
		before       int
		taken        bool
		old, passes  int
	}{
		{name: "16 passes of an older process", insert: older, before: CIRepairPassesPerHour - 1, taken: true, old: CIRepairPassesPerHour, passes: 1},
		{name: "17 passes of an older process", insert: older, before: CIRepairPassesPerHour, old: CIRepairPassesPerHour},
		{name: "16 passes in the shared table", insert: shared, before: CIRepairPassesPerHour - 1, taken: true, old: 1, passes: CIRepairPassesPerHour},
		{name: "17 passes in the shared table", insert: shared, before: CIRepairPassesPerHour, passes: CIRepairPassesPerHour},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool := storetest.Open(t).Pool
			if _, err := pool.Exec(t.Context(), row.insert, row.before); err != nil {
				t.Fatal(err)
			}
			taken, err := TakeOpeningPass(t.Context(), pool)
			if err != nil || taken != row.taken {
				t.Errorf("the pass was taken: %t (%v), want %t", taken, err, row.taken)
			}
			var old, passes int
			if err := pool.QueryRow(t.Context(), `select (select count(*) from ci_repair_passes),
				(select coalesce(sum(used), 0) from github_send_allowances where share = $1)`, passShare.Key).Scan(&old, &passes); err != nil {
				t.Fatal(err)
			}
			if old != row.old || passes != row.passes {
				t.Errorf("ci_repair_passes holds %d passes and github_send_allowances %d, want %d and %d", old, passes, row.old, row.passes)
			}
		})
	}
}

// No 65 minutes hold more than 17 passes that send. 17 passes run, three of them cut in the middle
// of a read and repeated at once by a new process. Each pass that is not cut sends all its requests, and
// each reads the oldest objects that were not read. The 18th sends nothing of any kind, says so, and
// leaves the stored place. While the oldest pass is 64 minutes old the next one is refused too. Once
// it is past 66, one pass goes on at the stored place, and the one after it is refused again. The
// objects that were on their way at a cut are read a second time once their claims lapse, and no
// other object is read twice.
func TestNoHourHoldsMoreThanSeventeenPasses(t *testing.T) {
	t.Parallel()
	const cutAt = 40
	acme := &budgetAccount{name: "acme", id: 101, objects: (CIRepairPassesPerHour + 2) * CIRepairReadsPerPass, used: 1,
		reset: time.Now().Add(50 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.step.ReadPace = time.Millisecond
	sent := func() int { return requests(rig.github.taken()[acme.name]) }
	var cut []string
	for n := 1; n <= CIRepairPassesPerHour; n++ {
		before, want := sent(), rig.oldestUnread(acme.objects, CIRepairReadsPerPass, nil)
		ctx, cancel := context.WithCancel(t.Context())
		if n == 3 || n == 8 || n == 13 {
			arrived := 0
			rig.github.mu.Lock()
			rig.github.cutAt = func(id string) bool {
				if arrived++; arrived < cutAt {
					return false
				}
				cut = append(cut, id)
				cancel()
				return true
			}
			rig.github.mu.Unlock()
		}
		read := rig.pass(ctx)
		wasCut := ctx.Err() != nil
		cancel()
		rig.github.mu.Lock()
		rig.github.cutAt = nil
		rig.github.mu.Unlock()
		if wasCut {
			rig.startProcess()
			rig.step.ReadPace = time.Millisecond
			if len(read) != cutAt {
				t.Fatalf("the cut pass %d read %d objects, want %d", n, len(read), cutAt)
			}
		} else if got := sent() - before; got != CIRepairReadsPerPass {
			t.Fatalf("pass %d sent %d requests, want %d", n, got, CIRepairReadsPerPass)
		}
		if !slices.Equal(read, want[:len(read)]) {
			t.Fatalf("pass %d read %v, want the oldest that were not read, %v", n, read, want[:len(read)])
		}
	}
	refused := func(when string) {
		t.Helper()
		before, place, lines := rig.github.taken()[acme.name], rig.place(), len(rig.logs.Lines(`"passes":17`))
		if read := rig.pass(t.Context()); len(read) != 0 || rig.github.taken()[acme.name] != before {
			t.Fatalf("%s the pass read %v and GitHub counts %+v, want nothing sent after %+v", when, read, rig.github.taken()[acme.name], before)
		}
		if got := rig.place(); got != place {
			t.Errorf("%s the refused pass moved the stored place from %+v to %+v", when, place, got)
		}
		if len(rig.logs.Lines(`"passes":17`)) == lines {
			t.Errorf("%s the refused pass logged no line that names the 17 passes", when)
		}
		if begun := rig.passesBegun(); begun != CIRepairPassesPerHour {
			t.Errorf("%s %d passes are recorded, want %d", when, begun, CIRepairPassesPerHour)
		}
	}
	refused("as the 18th")
	rig.oldestPassBegan(64 * time.Minute)
	refused("with the oldest pass 64 minutes old")
	rig.oldestPassBegan(passShareWindow)
	want := rig.oldestUnread(acme.objects, CIRepairReadsPerPass, nil)
	if read := rig.pass(t.Context()); len(read) == 0 || !slices.Equal(read, want[:len(read)]) {
		t.Fatalf("once the oldest pass is past 66 minutes the next one read %v, want the oldest that were not read, %v", read, want)
	}
	refused("right after it")
	rig.ageClaims(CIRepairClaimLease)
	rig.oldestPassBegan(passShareWindow)
	read := rig.pass(t.Context())
	if len(read) < len(cut) || !slices.Equal(read[:len(cut)], cut) {
		t.Errorf("once the claims lapsed the next pass read %v, want first %v, which were on their way at a cut", read, cut)
	}
	for id, n := range rig.github.reads() {
		want := 1
		if slices.Contains(cut, id) {
			want = 2
		}
		if n != want {
			t.Errorf("object %s was read %d times, want %d", id, n, want)
		}
	}
}

func (rig *budgetRig) fill(a *budgetAccount, resource string) {
	rig.github.mu.Lock()
	defer rig.github.mu.Unlock()
	if resource == githubrate.GraphQL {
		a.graphQLUsed = gitHubGraphQLCeiling
	} else {
		a.used = ceilingUsed
	}
}

func (rig *budgetRig) forgetCount(a *budgetAccount, resource string) {
	higher := githubrate.Bucket{Used: 5000, Limit: gitHubLimit, Reset: a.reset.Add(-20 * time.Minute)}
	if resource == githubrate.GraphQL {
		higher.Limit = gitHubGraphQLLimit
	}
	_, _ = rig.client.RateBucket(a.id, resource, higher)
	holds := rig.limits.(*budgetHolds)
	holds.mu.Lock()
	holds.ahead += CIRepairQuotaFresh + time.Minute
	holds.mu.Unlock()
}

// A limit at 55% stops only the reads that draw on it, and the pass goes on with the reads of the
// other. In the first two rows 1,000 receipts of the stopped limit, more than a pass may look at,
// stand before those of the other one, ten fewer than a pass may send. The pass reads all of these,
// and once the limit is free the next pass reads the oldest of the 1,000. In the third row 400
// statuses and 400 other receipts alternate, and GraphQL is stopped for two passes. Once it is free
// each pass reads the oldest objects that were not read, so no status waits for the range to start
// again. In the fourth row a repository that the App is not on has more receipts behind the first
// status than a pass may look at, and the objects behind them are read. A new process, which reads
// GitHub's counts anew, stands for a window that was reset.
func TestAFullLimitStopsOnlyItsOwnReads(t *testing.T) {
	t.Parallel()
	limitStopsOnlyItsOwnReads(t, "full", (*budgetRig).fill)
}

// A limit whose count is unknown stops only the reads that draw on it, as a full one does, in the same
// histories. An answer of six minutes ago named the higher counter of the limit, and GET /rate_limit
// names the lower one. In the last two rows needs are owed on both limits too: those on the other limit
// are read with its lost objects, and those on the unknown one wait. The pass says once that the count is
// unknown, though the needs and the lost objects both meet it. The control: an unknown count that stops
// the installation's reads fails each row.
func TestAnUnknownCountStopsOnlyItsOwnReads(t *testing.T) {
	t.Parallel()
	limitStopsOnlyItsOwnReads(t, "unknown", (*budgetRig).forgetCount)
	const statuses, runs, lost = 5, 7, 40
	for _, row := range []struct {
		name, unknown string
		want          passReads
	}{
		{"needs on both limits and GraphQL is unknown", githubrate.GraphQL, passReads{runs: runs, lost: lost}},
		{"needs on both limits and REST is unknown", githubrate.Core, passReads{statuses: statuses, lost: lost}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			acme := &budgetAccount{name: "acme", id: 101, objects: 2 * lost, used: 100, graphQLUsed: 100,
				isStatus: func(n int) bool { return (n < lost) == (row.unknown == githubrate.GraphQL) },
				reset:    time.Now().Add(50 * time.Minute).Truncate(time.Second)}
			rig := newBudgetRig(t, budgetSetup{limits: &budgetHolds{}}, acme)
			rig.step.ReadPace = time.Millisecond
			rig.seedNeeds(statuses, runs)
			rig.forgetCount(acme, row.unknown)
			rig.pass(t.Context())
			if got := rig.readSoFar(statuses); got.statuses != row.want.statuses || got.runs != row.want.runs || got.lost != row.want.lost || len(got.twice) != 0 {
				t.Errorf("GitHub was asked for %+v, want %+v and nothing twice\n%s", got, row.want, rig.logs)
			}
			if place := rig.place(); !place.before(1) {
				t.Errorf("the stored place is %+v, want it before the first object of the unknown limit", place)
			}
			if lines := strings.Count(rig.logs.String(), "names the highest count of this limit"); lines != 1 ||
				rig.logs.Lines(`"resource":"`+row.unknown+`"`) == "" {
				t.Errorf("the pass logged %d lines of an unknown count, want one that names %s\n%s", lines, row.unknown, rig.logs)
			}
		})
	}
}

func limitStopsOnlyItsOwnReads(t *testing.T, stopped string, stop func(*budgetRig, *budgetAccount, string)) {
	const room = 100
	const others = CIRepairReadsPerPass - 10
	reset := time.Now().Add(50 * time.Minute).Truncate(time.Second)
	for _, row := range []struct {
		name, limit string
		isStatus    func(n int) bool
	}{
		{"GraphQL is " + stopped + " before REST objects", githubrate.GraphQL, func(n int) bool { return n < 1000 }},
		{"REST is " + stopped + " before statuses", githubrate.Core, func(n int) bool { return n >= 1000 }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			acme := &budgetAccount{name: "acme", id: 101, objects: 1000 + others, isStatus: row.isStatus,
				used: gitHubLimit * 30 / 100, graphQLUsed: gitHubGraphQLLimit * 30 / 100, reset: reset}
			rig := newBudgetRig(t, budgetSetup{limits: &budgetHolds{}}, acme)
			rig.step.ReadPace = time.Millisecond
			stop(rig, acme, row.limit)
			want := rig.oldestUnread(acme.objects, others, func(n int) bool { return n >= 1000 })
			if read := rig.pass(t.Context()); !slices.Equal(read, want) {
				t.Fatalf("the pass read %v, want the %d objects of the other limit", read, others)
			}
			rig.use(acme, room, room)
			rig.step.ReadPace = time.Millisecond
			want = rig.oldestUnread(acme.objects, acme.objects, nil)
			if read := rig.pass(t.Context()); len(read) < CIRepairReadsPerPass-2 || !slices.Equal(read, want[:len(read)]) {
				t.Errorf("once the limit had room the pass read %v, want the oldest that were not read, %v", read, want)
			}
		})
	}

	t.Run("statuses all through a range of several passes", func(t *testing.T) {
		t.Parallel()
		isStatus := func(n int) bool { return n%2 == 0 }
		acme := &budgetAccount{name: "acme", id: 101, objects: 800, isStatus: isStatus, used: room, graphQLUsed: room, reset: reset}
		rig := newBudgetRig(t, budgetSetup{limits: &budgetHolds{}}, acme)
		rig.step.ReadPace = time.Millisecond
		stop(rig, acme, githubrate.GraphQL)
		for n := 1; n <= 2; n++ {
			want := rig.oldestUnread(acme.objects, CIRepairReadsPerPass, func(n int) bool { return !isStatus(n) })
			if read := rig.pass(t.Context()); len(read) < CIRepairReadsPerPass-2 || !slices.Equal(read, want[:len(read)]) {
				t.Fatalf("with GraphQL %s pass %d read %v, want the oldest REST objects, %v", stopped, n, read, want)
			}
		}
		rig.use(acme, room, room)
		rig.step.ReadPace = time.Millisecond
		for len(rig.github.reads()) < acme.objects {
			statuses := rig.oldestUnread(acme.objects, acme.objects, isStatus)
			others := rig.oldestUnread(acme.objects, acme.objects, func(n int) bool { return !isStatus(n) })
			queries := len(rig.queries())
			var ofStatuses, ofOthers []string
			for _, id := range rig.pass(t.Context()) {
				if slices.Contains(statuses, id) {
					ofStatuses = append(ofStatuses, id)
				} else {
					ofOthers = append(ofOthers, id)
				}
			}
			if !slices.Equal(ofStatuses, statuses[:len(ofStatuses)]) || !slices.Equal(ofOthers, others[:len(ofOthers)]) {
				t.Fatalf("once GraphQL had room a pass read %v and %v, want the oldest of each limit that were not read, %v and %v",
					ofStatuses, ofOthers, statuses, others)
			}
			sent := len(rig.queries()) - queries + len(ofOthers)
			if left := len(statuses) - len(ofStatuses) + len(others) - len(ofOthers); left > 0 && sent < CIRepairReadsPerPass-2 {
				t.Fatalf("once GraphQL had room a pass sent %d requests and left %d objects, want it to send its hundred", sent, left)
			}
		}
	})

	t.Run("a repository without the App behind the first status", func(t *testing.T) {
		t.Parallel()
		statuses := &budgetAccount{name: "acme", id: 101, objects: 41, removed: 500, used: room, graphQLUsed: room, reset: reset}
		rig := newBudgetRig(t, budgetSetup{limits: &budgetHolds{}}, statuses)
		rig.step.ReadPace = time.Millisecond
		stop(rig, statuses, githubrate.GraphQL)
		if _, err := rig.pool.Exec(t.Context(), `update ci_receipt_debts set repo = 'acme/app', kind = 'status', context = 'ci/70000' where raw_seq = 1`); err != nil {
			t.Fatal(err)
		}
		if read := rig.pass(t.Context()); len(read) != statuses.objects {
			t.Errorf("the pass read %v, want the %d objects behind the repository that the App is not on", read, statuses.objects)
		}
		if place := rig.place(); !place.before(1) {
			t.Errorf("the stored place is %+v, want it before the first status", place)
		}
	})
}

// A range that holds only receipts of a full limit is not finished, however old it is. Two ranges
// with five statuses each were found 73 hours ago, past the 72 hours after which a range with no
// receipt left is finished, and GraphQL is at 55%. A pass learns that at the first range, so it asks
// for the second one's receipts without the statuses and gets none. Two passes leave both ranges
// ready, each with its place before its first status. Control: once GraphQL has room a pass reads the
// ten, and the next pass finishes both ranges.
func TestARangeOfAFullLimitIsNotFinished(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: "acme", id: 101, statuses: 10, used: 100, graphQLUsed: gitHubGraphQLCeiling,
		reset: time.Now().Add(50 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{cuts: []int{5}}, acme)
	rig.step.ReadPace = time.Millisecond
	if _, err := rig.pool.Exec(t.Context(), `update ci_loss_recovery set observed_at = now() - interval '73 hours'`); err != nil {
		t.Fatal(err)
	}
	places := func() [2]storedPlace {
		t.Helper()
		found, err := collect(t.Context(), rig.pool, `select after_raw, after_receipt, after_guid, phase from ci_loss_recovery order by first_seq`,
			func(p *storedPlace) []any { return []any{&p.raw, &p.receipt, &p.guid, &p.phase} })
		if err != nil || len(found) != 2 {
			t.Fatalf("read the two ranges: %+v, %v", found, err)
		}
		return [2]storedPlace(found)
	}
	for n := 1; n <= 2; n++ {
		read, at := rig.pass(t.Context()), places()
		if len(read) != 0 || at[0].phase != "ready" || at[1].phase != "ready" || !at[0].before(1) || !at[1].before(6) {
			t.Fatalf("with GraphQL full pass %d read %v and left the ranges at %+v, want nothing read and both ready before their first status", n, read, at)
		}
	}
	rig.use(acme, 100, 100)
	rig.step.ReadPace = time.Millisecond
	if read := rig.pass(t.Context()); len(read) != acme.statuses {
		t.Fatalf("once GraphQL had room the pass read %v, want all %d", read, acme.statuses)
	}
	rig.pass(t.Context())
	if at := places(); at[0].phase != "finished" || at[1].phase != "finished" {
		t.Errorf("control: with every status read the ranges are %+v, want both finished", at)
	}
}

// A reading of GitHub's count that fails is tried again for the time that the step gives it. The
// process knows no count of acme, and GET /rate_limit fails before it answers. Where it fails once,
// the pass tries again and sends all its requests. Control: a step that never tries again sends nothing. Where
// it fails for the whole time, the pass sends no read, the receipts stay owed, the stored place stays
// before the first of them, and the tries end. The needs take the count the same way, and their reading serves the recovery too: with
// five of them the pass sends the token and those five, and reads lost objects with the rest.
func TestAFailedReadingOfTheCountIsTriedAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		fails    int
		pace     time.Duration
		tryFor   time.Duration
		needs    int
		sends    int
		readings int
	}{
		{name: "fails once", fails: 1, pace: time.Millisecond, tryFor: time.Minute, sends: CIRepairReadsPerPass, readings: 2},
		{name: "fails once, with needs before the lost objects", fails: 1, pace: time.Millisecond, tryFor: time.Minute, needs: 5,
			sends: CIRepairReadsPerPass, readings: 2},
		{name: "control: fails once and is not tried again", fails: 1, pace: time.Minute, tryFor: time.Millisecond, sends: 1, readings: 1},
		{name: "fails for the whole time", fails: 1 << 30, pace: 20 * time.Millisecond, tryFor: 100 * time.Millisecond, sends: 1, readings: 5},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			acme := &budgetAccount{name: "acme", id: 101, objects: 150, used: 1, reset: time.Now().Add(50 * time.Minute).Truncate(time.Second)}
			rig := newBudgetRig(t, budgetSetup{}, acme)
			rig.github.readingsToFail = row.fails
			if row.needs > 0 {
				rig.seedNeeds(0, row.needs)
			}
			if _, err := rig.client.RepositoryInstallation(t.Context(), acme.name, "app"); err != nil {
				t.Fatal(err)
			}
			rig.github.mu.Lock()
			*rig.github.counts[acme.name] = budgetCounts{}
			rig.github.mu.Unlock()
			rig.step.ReadPace, rig.step.CountRetryPace, rig.step.CountRetryFor = time.Millisecond, row.pace, row.tryFor
			rig.pass(t.Context())
			got := rig.github.taken()[acme.name]
			if requests(got) != row.sends || got.rateLimits > row.readings || got.rateLimits < min(row.readings, 2) {
				t.Errorf("the pass sent %d requests (%+v), want %d after at most %d readings", requests(got), got, row.sends, row.readings)
			}
			if read := rig.readSoFar(0); read.runs != row.needs {
				t.Errorf("the pass read %+v, want %d needs", read, row.needs)
			}
			if row.sends == 1 && (got.reads != 0 || rig.owed(acme.name, 0) != acme.objects || !rig.place().before(1)) {
				t.Errorf("with no count the pass read %d objects, owes %d of %d and left the place at %+v, want it before the first of them", got.reads,
					rig.owed(acme.name, 0), acme.objects, rig.place())
			}
		})
	}
}

// A failed reading is tried again only while a limit has no count of the last five minutes, and one
// reading serves both limits. acme owes three check runs and then three statuses, so REST asks first. An
// answer named its count three minutes ago, and GET /rate_limit fails once. Where no answer named GraphQL's
// count, the pass asks again and reads the statuses too. Where one named it at the same moment as REST's,
// the pass reads both under those counts and does not ask again. The control: a step that asks again only
// for the limit of the read that asked leaves the statuses owed in the first row.
func TestAFailedReadingIsTriedAgainForALimitWithoutACount(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		graphQL  bool
		readings int
	}{
		{"GraphQL has no count", false, 2},
		{"both limits have a count of three minutes", true, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			holds := &budgetHolds{}
			acme := &budgetAccount{name: "acme", id: 101, objects: 6, isStatus: func(n int) bool { return n >= 3 }, used: 100, graphQLUsed: 100,
				reset: time.Now().Add(50 * time.Minute).Truncate(time.Second)}
			rig := newBudgetRig(t, budgetSetup{limits: holds}, acme)
			rig.seen(acme)
			if row.graphQL {
				if _, err := rig.client.RateBucket(acme.id, githubrate.GraphQL, githubrate.Bucket{Used: 100, Limit: gitHubGraphQLLimit, Reset: acme.reset}); err != nil {
					t.Fatal(err)
				}
			}
			holds.mu.Lock()
			holds.ahead = 3 * time.Minute
			holds.mu.Unlock()
			rig.github.mu.Lock()
			rig.github.readingsToFail = 1
			rig.github.mu.Unlock()
			rig.step.ReadPace, rig.step.CountRetryPace, rig.step.CountRetryFor = time.Millisecond, time.Millisecond, time.Minute
			read := rig.pass(t.Context())
			if got := rig.github.taken()[acme.name]; len(read) != acme.objects || got.rateLimits != row.readings {
				t.Errorf("the pass read %v after %d readings of GitHub's counts, want all %d after %d\n%s", read, got.rateLimits, acme.objects, row.readings, rig.logs)
			}
		})
	}
}
