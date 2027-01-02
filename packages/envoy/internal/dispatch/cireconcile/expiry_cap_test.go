package cireconcile

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

const (
	expiryCallCap   = 1000
	expiryReadBound = 4 * time.Hour
)

var readRoutes = map[string]bool{
	checkRunsRoute: true, checkSuitesRoute: true, statusRoute: true, workflowRunsRoute: true, runJobsRoute: true, pullRoute: true,
}

func readsSince(h *harness, from int, first, last int64) (calls int, heads []int64) {
	h.t.Helper()
	for _, request := range h.github.received()[from:] {
		if !readRoutes[request.route] {
			continue
		}
		number, attributed := readHead(h, request)
		if attributed && (number < first || number > last) {
			continue
		}
		calls++
		if request.route == checkRunsRoute {
			heads = append(heads, number)
		}
	}
	return calls, heads
}

func dueForExpiry(h *harness, first, last int64) map[int64]bool {
	h.t.Helper()
	rows, err := h.pool.Query(h.ctx, `
		select number from pull_request_heads
		where repo = $1 and number between $2 and $3
		  and ci_record_expires_at <= now() and ci_record_expires_at > '-infinity'::timestamptz
	`, gitHubRepository, first, last)
	if err != nil {
		h.t.Fatalf("read the heads due for their expiry read: %v", err)
	}
	defer rows.Close()
	due := map[int64]bool{}
	for rows.Next() {
		var number int64
		if err := rows.Scan(&number); err != nil {
			h.t.Fatalf("read a head due for its expiry read: %v", err)
		}
		due[number] = true
	}
	if err := rows.Err(); err != nil {
		h.t.Fatalf("read the heads due for their expiry read: %v", err)
	}
	return due
}

func expiryReadsSince(h *harness, from int, due map[int64]bool) (calls int, heads []int64) {
	h.t.Helper()
	for _, request := range h.github.received()[from:] {
		if !readRoutes[request.route] {
			continue
		}
		if number, attributed := readHead(h, request); attributed && due[number] {
			calls++
			if request.route == checkRunsRoute {
				heads = append(heads, number)
			}
		}
	}
	return calls, heads
}

func readHead(h *harness, request fakeRequest) (int64, bool) {
	h.t.Helper()
	path, query, _ := strings.Cut(request.url, "?")
	parts := strings.Split(path, "/")
	var text string
	base := 16
	switch request.route {
	case checkRunsRoute, checkSuitesRoute, statusRoute:
		text = parts[len(parts)-2]
	case workflowRunsRoute:
		for _, pair := range strings.Split(query, "&") {
			if value, ok := strings.CutPrefix(pair, "head_sha="); ok {
				text = value
			}
		}
	case pullRoute:
		text, base = parts[len(parts)-1], 10
	default:
		return 0, false
	}
	number, err := strconv.ParseInt(text, base, 64)
	if err != nil {
		h.t.Fatalf("the request %s names no head this test stored: %v", request.url, err)
	}
	return number, true
}

func aPeriodPasses(h *harness, advance func(time.Duration)) {
	h.t.Helper()
	h.exec(`update pull_request_heads set ci_record_expires_at = ci_record_expires_at - make_interval(secs => $1)
		where ci_record_expires_at <= now() and ci_record_expires_at > '-infinity'::timestamptz`, Interval.Seconds())
	h.exec(`update ci_reconcile_passes set started_at = started_at - make_interval(secs => $1),
		ended_at = ended_at - make_interval(secs => $1)`, Interval.Seconds())
	if advance != nil {
		advance(Interval)
	}
}

func heldUnderTheCap(t *testing.T, perPass []int) (most int) {
	t.Helper()
	for start := range perPass {
		sum := 0
		for _, calls := range perPass[start:min(start+13, len(perPass))] {
			sum += calls
		}
		most = max(most, sum)
		if sum > expiryCallCap {
			t.Fatalf("the 13 passes from pass %d (one rolling hour) sent %d read calls, want at most %d: per pass %v", start, sum, expiryCallCap, perPass)
		}
	}
	return most
}

func awaitsItsRead(h *harness, repository string, number int64) (bool, pgtype.Timestamptz) {
	h.t.Helper()
	var awaits bool
	var deadline pgtype.Timestamptz
	if err := h.pool.QueryRow(h.ctx, `
		select not (ci_read_sha is not distinct from head_sha and ci_read_version is not distinct from ci_head_version
		  and coalesce(ci_read_version, 0) > 0), ci_record_expires_at
		from pull_request_heads where repo = $1 and number = $2
	`, repository, number).Scan(&awaits, &deadline); err != nil {
		h.t.Fatalf("read whether %s#%d awaits its read: %v", repository, number, err)
	}
	return awaits, deadline
}

func sameDeadline(a, b pgtype.Timestamptz) bool {
	return a.Valid == b.Valid && a.InfinityModifier == b.InfinityModifier && a.Time.Equal(b.Time)
}

// A cluster of expired heads larger than one hour's cap, whose records expire together as one
// burst of reads stamps them, is read again oldest first at no more than 1,000 calls in any
// rolling hour, every head within four hours of its deadline, so the reads -- and the deadlines
// they stamp, a week on -- spread over passes. The passes run beside a listener that marks
// records, a period apart on the database's clock (aPeriodPasses), so each one counts the passes
// that ended in the hour before it.
func TestAnExpiryClusterStaysUnderTheHourlyCapAndItsNextDeadlinesSpread(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.besideAListenerThatMarksRecords()
	recorded(t, h)
	const first, cluster = 3001, 520
	h.storeHeads(gitHubRepository, first, first+cluster-1, true, `now() - interval '1 second'`)
	for n := int64(first); n < first+cluster; n++ {
		pull := head(n)
		h.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, n, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"))
	}

	var perPass []int
	readIn := map[int64]int{}
	for pass := 0; len(readIn) < cluster && pass < 60; pass++ {
		due, sent := dueForExpiry(h, first, first+cluster-1), h.github.count()
		h.pass()
		if line := h.passLine(); line["listener_marks"] != true {
			t.Fatalf("pass %d says %v, want it beside a listener that marks records", pass, line)
		}
		calls, heads := expiryReadsSince(h, sent, due)
		perPass = append(perPass, calls)
		for _, number := range heads {
			if _, read := readIn[number]; read {
				t.Fatalf("pass %d read #%d again, which an earlier pass read", pass, number)
			}
			readIn[number] = pass
		}
		aPeriodPasses(h, nil)
	}

	if len(readIn) != cluster {
		t.Fatalf("%d passes read %d of the %d expired heads, want all: per pass %v", len(perPass), len(readIn), cluster, perPass)
	}
	most := heldUnderTheCap(t, perPass)
	last, inPass := 0, map[int]int{}
	for _, pass := range readIn {
		last = max(last, pass)
		inPass[pass]++
	}
	if bound := int(expiryReadBound / Interval); last >= bound {
		t.Fatalf("the last expired head was read in pass %d, %s after its deadline, want within %s", last, time.Duration(last)*Interval, expiryReadBound)
	}
	busiest := 0
	for _, read := range inPass {
		busiest = max(busiest, read)
	}
	if busiest > cluster/10 {
		t.Fatalf("one pass read %d of the cluster's heads, want them spread (at most %d a pass): heads by pass %v", busiest, cluster/10, inPass)
	}
	var restamped int
	if err := h.pool.QueryRow(h.ctx, `
		select count(*) from pull_request_heads
		where repo = $1 and number between $2 and $3 and ci_read_version is distinct from 0
		  and ci_record_expires_at > now()
	`, gitHubRepository, first, first+cluster-1).Scan(&restamped); err != nil {
		t.Fatalf("count the heads with a deadline ahead: %v", err)
	}
	if restamped != cluster {
		t.Fatalf("%d of the %d heads read again have their record's new deadline ahead and none left waiting, want all", restamped, cluster)
	}
	if len(perPass) <= 13 {
		t.Fatalf("the cluster was read in %d passes, want more than one rolling hour of 13: per pass %v", len(perPass), perPass)
	}
	rows, err := h.pool.Query(h.ctx, `select number, ci_record_expires_at from pull_request_heads where repo = $1 and number between $2 and $3`,
		gitHubRepository, first, first+cluster-1)
	if err != nil {
		t.Fatalf("read the new deadlines: %v", err)
	}
	earliest, latest := map[int]time.Time{}, map[int]time.Time{}
	for rows.Next() {
		var number int64
		var deadline time.Time
		if err := rows.Scan(&number, &deadline); err != nil {
			t.Fatalf("read a new deadline: %v", err)
		}
		pass := readIn[number]
		if at, ok := earliest[pass]; !ok || deadline.Before(at) {
			earliest[pass] = deadline
		}
		if deadline.After(latest[pass]) {
			latest[pass] = deadline
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the new deadlines: %v", err)
	}
	for pass := 1; pass <= last; pass++ {
		if _, read := earliest[pass]; read && earliest[pass].Before(latest[pass-1]) {
			t.Fatalf("a head read in pass %d has its new deadline %v before one read in pass %d (%v), want them in the order of the reads", pass, earliest[pass], pass-1, latest[pass-1])
		}
	}
	t.Logf("%d passes; read calls per pass %v; the busiest rolling hour sent %d; at most %d heads a pass; the last read in pass %d (%s after the deadline)",
		len(perPass), perPass, most, busiest, last, time.Duration(last)*Interval)
}

// A process that takes the lease over mid-wave adds no share of the cap: a pass counts the passes
// that ended in the last hour, its predecessor's included (ci_reconcile_passes), and spends nothing
// on expiry reads where 13 others did, so an extra pass in one period cannot push the hour past
// 1,000 calls. The heads it leaves keep their deadlines and are read once the hour has room again.
func TestARestartMidWaveAddsNoShareOfTheHourlyCap(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.besideAListenerThatMarksRecords()
	const first, wave = 4001, 100
	h.storeHeads(gitHubRepository, first, first+wave-1, true, `now() - interval '1 hour' + make_interval(secs => n - 4001)`)
	for n := int64(first); n < first+wave; n++ {
		pull := head(n)
		h.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, n, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"))
	}
	recorded(t, h)
	const older = "00000000-0000-4000-8000-0000000000a1"
	h.exec(`insert into ci_reconcile_passes (instance, started_at, ended_at, outcome)
		select $1::uuid, now() - make_interval(mins => 5 * i + 1), now() - make_interval(mins => 5 * i) - interval '30 seconds', 'complete'
		from generate_series(0, 10) i`, older)
	unreadWithTheirDeadline := func() int {
		t.Helper()
		var waiting int
		if err := h.pool.QueryRow(h.ctx, `
			select count(*) from pull_request_heads
			where repo = $1 and number between $2 and $3 and coalesce(ci_read_version, 0) = 0
			  and ci_record_expires_at <= now() and ci_record_expires_at > '-infinity'::timestamptz
		`, gitHubRepository, first, first+wave-1).Scan(&waiting); err != nil {
			t.Fatalf("count the heads waiting with their deadline: %v", err)
		}
		return waiting
	}

	due, sent := dueForExpiry(h, first, first+wave-1), h.github.count()
	h.pass()
	calls, heads := expiryReadsSince(h, sent, due)
	if len(heads) == 0 || calls > expiryCallCap/13 {
		t.Fatalf("the pass beside eleven of the hour read %d heads with %d calls, want some, within the share of one pass (%d)", len(heads), calls, expiryCallCap/13)
	}
	if waiting := unreadWithTheirDeadline(); waiting != wave-len(heads) {
		t.Fatalf("%d heads wait unread with their deadline after the first pass, want the %d it did not read", waiting, wave-len(heads))
	}

	h.restart()
	recorded(t, h)
	h.exec(`insert into ci_reconcile_passes (instance, started_at, ended_at, outcome)
		values ($1::uuid, now() - interval '58 minutes', now() - interval '57 minutes', 'complete')`, older)
	due, sent = dueForExpiry(h, first, first+wave-1), h.github.count()
	passesInTheHour := func() string {
		t.Helper()
		rows, err := h.pool.Query(h.ctx, `select id, instance::text, started_at, ended_at from ci_reconcile_passes order by id`)
		if err != nil {
			t.Fatalf("read the passes: %v", err)
		}
		defer rows.Close()
		var listed []string
		for rows.Next() {
			var id int64
			var instance string
			var started time.Time
			var ended pgtype.Timestamptz
			if err := rows.Scan(&id, &instance, &started, &ended); err != nil {
				t.Fatalf("read a pass: %v", err)
			}
			listed = append(listed, fmt.Sprintf("%d %s %s-%v", id, instance[len(instance)-4:], started.Format(time.TimeOnly), ended.Time.Format(time.TimeOnly)))
		}
		return strings.Join(listed, "; ")
	}
	var ofTheHour int
	if err := h.pool.QueryRow(h.ctx, `select count(*) from ci_reconcile_passes where ended_at >= now() - interval '1 hour'`).Scan(&ofTheHour); err != nil {
		t.Fatalf("count the passes of the hour: %v", err)
	}
	if ofTheHour != 13 {
		t.Fatalf("%d passes ended in the last hour before the restarted process's pass, want 13: %s", ofTheHour, passesInTheHour())
	}
	h.pass()
	if calls, heads := expiryReadsSince(h, sent, due); calls != 0 {
		t.Fatalf("the restarted process's pass beside 13 passes of the hour read %d heads with %d calls, want none: passes %s", len(heads), calls, passesInTheHour())
	}
	left := unreadWithTheirDeadline()
	if left != wave-len(heads) {
		t.Fatalf("%d heads wait unread with their deadline after the restarted pass, want %d", left, wave-len(heads))
	}

	h.exec(`update ci_reconcile_passes set started_at = started_at - interval '1 hour', ended_at = ended_at - interval '1 hour'
		where instance = $1::uuid and started_at < now() - interval '50 minutes'`, older)
	due, sent = dueForExpiry(h, first, first+wave-1), h.github.count()
	h.pass()
	if calls, heads := expiryReadsSince(h, sent, due); len(heads) == 0 || calls > expiryCallCap/13 {
		t.Fatalf("the pass after the hour made room read %d heads with %d calls, want some, within one pass's share (%d)", len(heads), calls, expiryCallCap/13)
	}
}

// An expired head that waits behind the cap stays due for its whole read when a webhook for
// another check makes its record again meanwhile, with only that check: the record lacks the
// failure whose completion no webhook brought, and only the whole read finds it. The pass marks
// the head's issue when it finds the record gone, stamps nothing from the partial record, and the
// whole read, within four hours of the deadline, writes the failure. The control is the tree
// before the cap, which reads the head at once.
func TestAWebhookThatRemakesAPartialRecordLeavesTheWaitingHeadDueForItsWholeRead(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.besideAListenerThatMarksRecords()
	advance := h.clockAt(h.ciClock.Now())
	pull := head(5100)
	h.listHeads(pull)
	issue := h.issueInRepository(gitHubRepository, pull.number)
	h.post("check_run", webhookFor("check_run", runAt(pull, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"), pull.number), "w1")
	h.pass()
	if row := h.ciRow(gitHubRepository, pull.number); row.read != pull.sha {
		t.Fatalf("the head its webhook recorded is %+v, want it stamped", row)
	}
	const first, ahead = 5001, 60
	h.storeHeads(gitHubRepository, first, first+ahead-1, true, `now() - interval '2 hours' + make_interval(secs => n - 5001)`)
	for n := int64(first); n < first+ahead; n++ {
		pull := head(n)
		h.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, n, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"))
	}
	h.expireRecord(gitHubRepository, pull.number, pull.sha)
	h.github.setCheckRuns(gitHubRepository, pull.sha,
		runAt(pull, 3, "ci-ok", "completed", "failure", "2026-11-05T03:20:00Z"),
		runAt(pull, 2, "unit", "completed", "success", "2026-11-05T03:30:00Z"))
	deadline := h.ciRow(gitHubRepository, pull.number).expires
	mark, sent := h.lastMark(), h.github.count()

	h.pass()

	if asked := h.github.sincePath(sent, runsOf(pull)); len(asked) != 0 {
		t.Fatalf("the first pass after the expiry read the head behind %d older expired heads %d times, want it left for a later pass", ahead, len(asked))
	}
	if marks := h.marksSince(mark); marks[issue] != 1 {
		t.Fatalf("the pass that left the head whose record is gone marked its issue %d times, want once", marks[issue])
	}
	if awaits, kept := awaitsItsRead(h, gitHubRepository, pull.number); !awaits || !sameDeadline(kept, deadline) {
		t.Fatalf("the head left for a later pass awaits its read: %t, with the deadline %v, want it to with its deadline %v kept", awaits, kept.Time, deadline.Time)
	}

	h.post("check_run", webhookFor("check_run", runAt(pull, 2, "unit", "completed", "success", "2026-11-05T03:30:00Z"), pull.number), "w2")
	if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || state.Checks["unit"].CheckRunID != 2 || state.Checks["ci-ok"].CheckRunID != 0 {
		t.Fatalf("the record the webhook made again is %+v, want unit alone", state)
	}

	reads, passes := 0, 1
	for ; passes < int(expiryReadBound/Interval) && reads == 0; passes++ {
		aPeriodPasses(h, advance)
		deadline.Time = deadline.Time.Add(-Interval)
		sent := h.github.count()
		h.pass()
		reads = len(h.github.sincePath(sent, runsOf(pull)))
		if awaits, kept := awaitsItsRead(h, gitHubRepository, pull.number); reads == 0 && (!awaits || !sameDeadline(kept, deadline)) {
			t.Fatalf("pass %d left the waiting head unread, awaiting its read: %t, with the deadline %v, want it to with its deadline %v kept", passes, awaits, kept.Time, deadline.Time)
		}
	}
	if reads != 1 {
		t.Fatalf("the passes within %s of the deadline read the waiting head %d times, want once", expiryReadBound, reads)
	}
	state := h.stateAt(gitHubRepository, pull.number, pull.sha)
	if state == nil || state.Checks["ci-ok"].CheckRunID != 3 || state.Checks["ci-ok"].Conclusion != "failure" || state.Checks["unit"].Conclusion != "success" {
		t.Fatalf("the record after the whole read is %+v, want ci-ok's failure beside unit's success", state)
	}
	if row := h.ciRow(gitHubRepository, pull.number); !row.expiresWithin(55*time.Minute, 65*time.Minute) {
		t.Fatalf("the head after its whole read is %+v, want the new record's expiry", row)
	}
	t.Logf("the waiting head was read in pass %d, %s after its deadline", passes, time.Duration(passes)*Interval)
}

// While an expired head waits behind the cap, its pull request can close or move to a new head.
// Its issue was marked when the pass found the record gone, so no state computed from the expired
// record stands meanwhile. A closed head stays in the expiry line and is read once in its turn, so
// its record holds what the tree before the cap read at the deadline, before the close; the read
// stamps the closed head where its record carries it, as one a webhook for another check made again
// while the head waited, or ends its wait where no webhook marked the record it wrote, so no later
// pass reads it again. A head pushed after the deadline passed is read as any new head is, without
// waiting behind the cap: the push clears the row's deadline (pull_request_heads_ci_record_expiry).
// The request census compares the reads with the tree before the cap (expiry_census_test.go).
func TestAHeadWaitingBehindTheCapThatClosesOrMovesOn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		move          string
		marks, remade bool
	}{
		{"closes", true, false},
		{"closes", false, false},
		{"closes", true, true},
		{"moves to a new head", true, false},
	} {
		move := tc.move
		name := "its pull request " + move
		if !tc.marks {
			name += " with no listener that marks records"
		}
		if tc.remade {
			name += " after a webhook makes its record again"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			if tc.marks {
				h.besideAListenerThatMarksRecords()
			}
			pull := head(6100)
			h.listHeads(pull)
			issue := h.issueInRepository(gitHubRepository, pull.number)
			h.post("check_run", webhookFor("check_run", runAt(pull, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"), pull.number), "m1")
			h.pass()
			const first, ahead = 6001, 60
			h.storeHeads(gitHubRepository, first, first+ahead-1, true, `now() - interval '2 hours' + make_interval(secs => n - 6001)`)
			for n := int64(first); n < first+ahead; n++ {
				pull := head(n)
				h.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, n, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"))
			}
			h.expireRecord(gitHubRepository, pull.number, pull.sha)
			h.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, 3, "ci-ok", "completed", "failure", "2026-11-05T03:20:00Z"))
			mark, sent := h.lastMark(), h.github.count()
			h.pass()
			if asked := h.github.sincePath(sent, runsOf(pull)); len(asked) != 0 {
				t.Fatalf("the first pass after the expiry read the waiting head %d times, want it left behind the older heads", len(asked))
			}
			if marks := h.marksSince(mark); marks[issue] != 1 {
				t.Fatalf("the pass that left the head whose record is gone marked its issue %d times, want once", marks[issue])
			}

			if tc.remade {
				h.github.setCheckRuns(gitHubRepository, pull.sha,
					runAt(pull, 3, "ci-ok", "completed", "failure", "2026-11-05T03:20:00Z"),
					runAt(pull, 2, "unit", "completed", "success", "2026-11-05T03:30:00Z"))
				h.post("check_run", webhookFor("check_run", runAt(pull, 2, "unit", "completed", "success", "2026-11-05T03:30:00Z"), pull.number), "m2")
				if awaits, _ := awaitsItsRead(h, gitHubRepository, pull.number); !awaits {
					t.Fatalf("the head whose record a webhook made again no longer awaits its read")
				}
			}
			moved := head(6200)
			if move == "closes" {
				h.exec(`update pull_request_heads set state = 'closed' where repo = $1 and number = $2`, gitHubRepository, pull.number)
			} else {
				if err := h.pushTo(gitHubRepository, pull.number, pull.sha, moved.sha); err != nil {
					t.Fatalf("push the new head: %v", err)
				}
				h.exec(`update pull_request_heads set event_at = now() - interval '11 minutes' where repo = $1 and number = $2`, gitHubRepository, pull.number)
				h.github.setCheckRuns(gitHubRepository, moved.sha, runAt(moved, 3, "ci-ok", "completed", "success", "2026-11-05T04:01:00Z"))
			}
			sent = h.github.count()
			if move == "closes" {
				for passes := 1; len(h.github.sincePath(sent, runsOf(pull))) == 0; passes++ {
					if passes == int(expiryReadBound/Interval) {
						t.Fatalf("%d passes after the close did not read the waiting head, want it read in its turn", passes)
					}
					h.pass()
				}
				h.pass()
				h.pass()
				if asked := h.github.sincePath(sent, runsOf(pull)); len(asked) != 1 {
					t.Fatalf("the passes after the pull request closed read its waiting head %d times, want once", len(asked))
				}
				if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || state.Checks["ci-ok"].CheckRunID != 3 || state.Checks["ci-ok"].Conclusion != "failure" {
					t.Fatalf("the closed head's record after its read is %+v, want ci-ok's failure, as the tree before the cap read it at the deadline", state)
				}
				if reads := len(h.github.sincePath(sent, runsOf(moved))); reads != 0 {
					t.Fatalf("the passes read a head the closed pull request never had")
				}
				if awaits, _ := awaitsItsRead(h, gitHubRepository, pull.number); tc.remade && (awaits || h.ciRow(gitHubRepository, pull.number).read != pull.sha) {
					t.Fatalf("the closed head whose record carries it is %+v after its read, want it stamped", h.ciRow(gitHubRepository, pull.number))
				}
				return
			}
			h.pass()
			if asked := h.github.sincePath(sent, runsOf(pull)); len(asked) != 0 {
				t.Fatalf("the pass after the pull request %s read its former head %d times, want none", move, len(asked))
			}
			movedReads := len(h.github.sincePath(sent, runsOf(moved)))
			if movedReads != 1 {
				t.Fatalf("the pass after the push read the new head %d times, want once, as any new head, not behind the cap", movedReads)
			}
			if row := h.ciRow(gitHubRepository, pull.number); row.read != "" || !row.expiresWithin(55*time.Minute, 65*time.Minute) {
				t.Fatalf("the new head after its read is %+v, want it unread (no webhook marked the record the read wrote) with its record's expiry", row)
			}
		})
	}
}

// While an expired head waits behind the cap with its record gone, the verify loop reads nothing
// of it from GitHub: no verify or read request names a head whose record is gone.
func TestAHeadWaitingBehindTheCapCostsTheVerifyLoopNoRead(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.besideAListenerThatMarksRecords()
	pull := head(7100)
	h.listHeads(pull)
	h.post("check_run", webhookFor("check_run", runAt(pull, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"), pull.number), "v1")
	h.pass()
	const first, ahead = 7001, 60
	h.storeHeads(gitHubRepository, first, first+ahead-1, true, `now() - interval '2 hours' + make_interval(secs => n - 7001)`)
	h.expireRecord(gitHubRepository, pull.number, pull.sha)
	h.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, 3, "ci-ok", "completed", "failure", "2026-11-05T03:20:00Z"))
	sent := h.github.count()
	h.pass()
	if asked := h.github.sincePath(sent, runsOf(pull)); len(asked) != 0 {
		t.Fatalf("the first pass after the expiry read the waiting head %d times, want it left behind the older heads", len(asked))
	}
	sent = h.github.count()

	h.verifyPass()

	for _, request := range h.github.received()[sent:] {
		if strings.Contains(request.url, pull.sha) || strings.HasSuffix(strings.SplitN(request.url, "?", 2)[0], "/pulls/"+strconv.FormatInt(pull.number, 10)) {
			t.Fatalf("the verify loop read the waiting head from GitHub: %+v", request)
		}
	}
}

// Only a head a pass left for later is spared the check of its record: an unstamped head whose
// deadline the check states settler set (check_states.go), and a head stamped with no deadline
// (from before deadlines), are checked when their deadline passes, as on the tree before the cap,
// and their issues marked once where their record is gone, behind older expiry reads that the pass
// cannot all take. A later pass marks neither again. Under a rate limit on the App, and after a
// pass cut short, main's own tests hold the same (pass_test.go, "a limit in force marks the expired
// heads ...", "a pass that ends after its check leaves a stamp kept with no deadline ...").
func TestHeadsNoPassLeftForLaterAreCheckedAndMarkedWhenTheirDeadlinePasses(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.besideAListenerThatMarksRecords()
	const first, ahead = 8001, 100
	h.storeHeads(gitHubRepository, first, first+ahead-1, true, `now() - interval '2 hours' + make_interval(secs => n - 8001)`)
	for n := int64(first); n < first+ahead; n++ {
		pull := head(n)
		h.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, n, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"))
	}
	settled, legacy := head(8201), head(8202)
	h.storeHeads(gitHubRepository, settled.number, settled.number, false, `now() - interval '1 minute'`)
	h.storeHeads(gitHubRepository, legacy.number, legacy.number, true, `null`)
	issues := map[int64]string{}
	for _, pull := range []fakePull{settled, legacy} {
		issues[pull.number] = h.issueInRepository(gitHubRepository, pull.number)
		h.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, 1, "ci-ok", "completed", "failure", "2026-11-05T03:20:00Z"))
	}
	probes := h.probeWrites()
	mark := h.lastMark()

	h.pass()

	looked := probes.looked()
	marks := h.marksSince(mark)
	for _, pull := range []fakePull{settled, legacy} {
		if looked[probeKey(gitHubRepository, pull.number, pull.sha)] == 0 {
			t.Fatalf("the pass did not check the record of #%d, whose deadline passed: looks %v", pull.number, looked)
		}
		read := len(h.github.sincePath(0, runsOf(pull))) > 0
		if !read && marks[issues[pull.number]] != 1 {
			t.Fatalf("the pass left #%d, whose record is gone, unread and marked its issue %d times, want once", pull.number, marks[issues[pull.number]])
		}
	}

	h.pass()

	marks = h.marksSince(mark)
	for _, pull := range []fakePull{settled, legacy} {
		if marks[issues[pull.number]] > 1 {
			t.Fatalf("the second pass marked the issue of #%d again: %d marks, want at most one", pull.number, marks[issues[pull.number]])
		}
	}
}

// A read of a head that waits behind the cap ends its wait, also where the read leaves the head
// unread, as beside a listener that marks records a read whose record no webhook marked does. So
// when its next deadline passes with its record gone, the pass checks it again and marks its
// issue, as the tree before the cap does for every head at its deadline.
func TestAReadThatLeavesAWaitingHeadUnreadEndsItsWait(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.besideAListenerThatMarksRecords()
	pull := head(9100)
	h.listHeads(pull)
	issue := h.issueInRepository(gitHubRepository, pull.number)
	h.post("check_run", webhookFor("check_run", runAt(pull, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"), pull.number), "e1")
	h.pass()
	olderHeads := func(first int64) {
		h.storeHeads(gitHubRepository, first, first+59, true, fmt.Sprintf(`now() - interval '2 hours' + make_interval(secs => n - %d)`, first))
		for n := first; n < first+60; n++ {
			older := head(n)
			h.github.setCheckRuns(gitHubRepository, older.sha, runAt(older, n, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"))
		}
	}
	olderHeads(9001)
	h.expireRecord(gitHubRepository, pull.number, pull.sha)
	h.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, 3, "ci-ok", "completed", "failure", "2026-11-05T03:20:00Z"))
	mark, sent := h.lastMark(), h.github.count()
	h.pass()
	if asked := h.github.sincePath(sent, runsOf(pull)); len(asked) != 0 {
		t.Fatalf("the first pass after the expiry read the waiting head %d times, want it left behind the older heads", len(asked))
	}
	if marks := h.marksSince(mark); marks[issue] != 1 {
		t.Fatalf("the pass that left the head whose record is gone marked its issue %d times, want once", marks[issue])
	}
	for passes := 1; len(h.github.sincePath(sent, runsOf(pull))) == 0; passes++ {
		if passes == int(expiryReadBound/Interval) {
			t.Fatalf("%d passes did not read the waiting head, want it read within %s", passes, expiryReadBound)
		}
		h.pass()
	}
	if row := h.ciRow(gitHubRepository, pull.number); row.read != "" || !row.expiresWithin(55*time.Minute, 65*time.Minute) {
		t.Fatalf("the waiting head after its read is %+v, want its wait ended: unread (no webhook marked the record the read wrote) with its record's expiry", row)
	}

	olderHeads(9201)
	h.expireRecord(gitHubRepository, pull.number, pull.sha)
	mark = h.lastMark()
	h.pass()
	if marks := h.marksSince(mark); marks[issue] != 1 {
		t.Fatalf("the pass after the head's next deadline passed with its record gone marked its issue %d times, want once", marks[issue])
	}
}

// Expired heads so near the four-hour bound that the passes left cannot read them at the base
// share are all read in one pass, which raises the installation's share for that pass alone.
func TestHeadsNearTheBoundAreReadInOnePassUnderARaisedShare(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.besideAListenerThatMarksRecords()
	const first, near = 9501, 60
	h.storeHeads(gitHubRepository, first, first+near-1, true, `now() - interval '3 hours 56 minutes' + make_interval(secs => n - 9501)`)
	for n := int64(first); n < first+near; n++ {
		pull := head(n)
		h.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, n, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"))
	}
	due, sent := dueForExpiry(h, first, first+near-1), h.github.count()
	h.pass()
	calls, heads := expiryReadsSince(h, sent, due)
	if len(heads) != near || calls > 244 {
		t.Fatalf("the pass read %d of the %d heads near the bound with %d calls, want all of them within the raised share of 244", len(heads), near, calls)
	}
	if !h.logged(`"raised":true`) {
		t.Fatalf("the pass did not say it raised the share:\n%s", h.logs.String())
	}
}

// Expired heads near the four-hour bound are all read in one pass whatever their reads cost: here
// each head's read takes 5 calls (3 pages of check runs, its suites and its status), more than the
// 4 calls a head that the raised share counts, and a head that the next pass would read past its
// bound is read in this pass beyond that share.
func TestHeadsNearTheBoundAreReadInOnePassWhateverTheirReadsCost(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.github.setGrant(map[string]string{
		"actions": "read", "checks": "read", "contents": "read", "metadata": "read",
		"pull_requests": "read", "statuses": "read",
	})
	h.besideAListenerThatMarksRecords()
	const first, near, runs = 9801, 60, 201
	last := int64(first + near - 1)
	h.storeHeads(gitHubRepository, first, last, true, `now() - interval '3 hours 56 minutes' + make_interval(secs => n - 9801)`)
	for n := int64(first); n <= last; n++ {
		pull := head(n)
		checks := make([]object, 0, runs)
		for i := range runs {
			checks = append(checks, runAt(pull, n*1000+int64(i), fmt.Sprintf("check-%03d", i), "completed", "success", "2026-11-05T03:01:00Z"))
		}
		h.github.setCheckRuns(gitHubRepository, pull.sha, checks...)
	}
	due, sent := dueForExpiry(h, first, last), h.github.count()
	if len(due) != near {
		t.Fatalf("%d heads are due before the pass, want all %d", len(due), near)
	}
	h.pass()
	calls, heads := expiryReadsSince(h, sent, due)
	read := map[int64]bool{}
	for _, number := range heads {
		read[number] = true
	}
	if len(read) != near || calls != 5*near {
		t.Fatalf("the pass read %d of the %d heads 3 h 56 min past their deadline with %d calls, want all of them, 5 calls each, before the next pass would pass their bound", len(read), near, calls)
	}
	if !h.logged(`"raised":true`) {
		t.Fatalf("the pass did not say it raised the share:\n%s", h.logs.String())
	}
}

// A head whose last read left it unread, on the wait of a record no webhook marked, is read again
// in the pass that finds its record gone, as on the tree before the cap: the record's expiry ends
// that wait, and the pass reads the head in its turn.
func TestAnExpiryEndsTheWaitOfARecordNoWebhookMarked(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.besideAListenerThatMarksRecords()
	pull := head(9700)
	h.listHeads(pull)
	h.post("check_run", webhookFor("check_run", runAt(pull, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"), pull.number), "u1")
	h.pass()
	h.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, 3, "ci-ok", "completed", "failure", "2026-11-05T03:20:00Z"))
	for expiry := 1; expiry <= 2; expiry++ {
		h.expireRecord(gitHubRepository, pull.number, pull.sha)
		sent := h.github.count()
		h.pass()
		if asked := h.github.sincePath(sent, runsOf(pull)); len(asked) != 1 {
			t.Fatalf("the pass after expiry %d read the head's check runs %d times, want once", expiry, len(asked))
		}
		if row := h.ciRow(gitHubRepository, pull.number); row.read != "" || !row.expiresWithin(55*time.Minute, 65*time.Minute) {
			t.Fatalf("the head after the read of expiry %d is %+v, want it unread (no webhook marked the record the read wrote) with its record's expiry", expiry, row)
		}
	}
}

const mintPath = "/app/installations/1/access_tokens"

func waitsBehindTheCap(h *harness, number int64) bool {
	h.t.Helper()
	var waits bool
	if err := h.pool.QueryRow(h.ctx, `
		select coalesce(ci_read_sha = head_sha and ci_read_version = `+ciReadLeftForLater+`, false)
		from pull_request_heads where repo = $1 and number = $2
	`, gitHubRepository, number).Scan(&waits); err != nil {
		h.t.Fatalf("read whether %s#%d waits behind the cap: %v", gitHubRepository, number, err)
	}
	return waits
}

func waitingHeadWithARecord(t *testing.T, h *harness, pull fakePull) {
	t.Helper()
	h.listHeads(pull)
	h.post("check_run", webhookFor("check_run", runAt(pull, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"), pull.number), "c1")
	h.pass()
	const first, ahead = 6401, 60
	h.storeHeads(gitHubRepository, first, first+ahead-1, true, `now() - interval '2 hours' + make_interval(secs => n - 6401)`)
	for n := int64(first); n < first+ahead; n++ {
		older := head(n)
		h.github.setCheckRuns(gitHubRepository, older.sha, runAt(older, n, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"))
	}
	h.expireRecord(gitHubRepository, pull.number, pull.sha)
	h.github.setCheckRuns(gitHubRepository, pull.sha,
		runAt(pull, 3, "ci-ok", "completed", "failure", "2026-11-05T03:20:00Z"),
		runAt(pull, 2, "unit", "completed", "success", "2026-11-05T03:30:00Z"))
	sent := h.github.count()
	h.pass()
	if asked := h.github.sincePath(sent, runsOf(pull)); len(asked) != 0 {
		t.Fatalf("the first pass after the expiry read the head %d times, want it left behind the older heads", len(asked))
	}
	h.post("check_run", webhookFor("check_run", runAt(pull, 2, "unit", "completed", "success", "2026-11-05T03:30:00Z"), pull.number), "c2")
	if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || state.Checks["unit"].CheckRunID != 2 {
		t.Fatalf("the record the webhook made again is %+v, want unit", state)
	}
	if !waitsBehindTheCap(h, pull.number) {
		t.Fatalf("the head whose record a webhook made again is %+v, want it waiting behind the cap", h.ciRow(gitHubRepository, pull.number))
	}
}

// A closed head that waits behind the cap is read once. Where that read fails, meets a rate limit
// or is cut short by the pass's bound, or where the pull request closes while GitHub answers the
// read, the head's wait ends, so no later pass reads it again: the tree before the cap reads no
// closed pull request's head. The bucket holds a record of each head here, which a webhook for
// another check made while the head waited, so no gone record ends the wait instead.
func TestAClosedHeadWaitingBehindTheCapIsNotReadAgain(t *testing.T) {
	t.Parallel()
	closeIt := func(h *harness, pull fakePull) error {
		_, err := h.pool.Exec(h.ctx, `update pull_request_heads set state = 'closed' where repo = $1 and number = $2`, gitHubRepository, pull.number)
		return err
	}
	for _, tc := range []struct {
		name         string
		closedBefore bool
		arrange      func(h *harness, pull fakePull)
	}{
		{"whose read GitHub answers with a 500", true, func(h *harness, pull fakePull) {
			h.github.answerStatus(runsOf(pull), http.StatusInternalServerError)
		}},
		{"whose read meets a rate limit", true, func(h *harness, pull fakePull) { h.github.rateLimitNext(runsOf(pull)) }},
		{"whose read the pass's bound cuts short", true, func(h *harness, pull fakePull) {
			h.reconciler.PassTimeout = Interval
			h.boundEndsAtTheStall()
			h.github.stall(runsOf(pull))
		}},
		{"whose pull request closes while GitHub answers its read", false, func(h *harness, pull fakePull) {
			h.github.onRequest(runsOf(pull), func() {
				if err := closeIt(h, pull); err != nil {
					h.t.Errorf("close the pull request while GitHub answers: %v", err)
				}
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			h.besideAListenerThatMarksRecords()
			advance := h.clockAt(h.ciClock.Now())
			pull := head(6400)
			waitingHeadWithARecord(t, h, pull)
			if tc.closedBefore {
				if err := closeIt(h, pull); err != nil {
					t.Fatalf("close the pull request: %v", err)
				}
			}
			tc.arrange(h, pull)
			sent := h.github.count()
			for passes := 1; len(h.github.sincePath(sent, runsOf(pull))) == 0; passes++ {
				if passes == int(expiryReadBound/Interval) {
					t.Fatalf("%d passes did not read the waiting head, want it read in its turn", passes)
				}
				aPeriodPasses(h, advance)
				h.pass()
			}
			h.github.clock.Advance(2 * time.Minute)
			for range 3 {
				aPeriodPasses(h, advance)
				h.pass()
			}
			if asked := h.github.sincePath(sent, runsOf(pull)); len(asked) != 1 {
				t.Fatalf("the passes read the closed head %d times, want once", len(asked))
			}
			if waitsBehindTheCap(h, pull.number) {
				t.Fatalf("the closed head after its read is %+v, want its wait ended", h.ciRow(gitHubRepository, pull.number))
			}
		})
	}
}

// Where GitHub fails the token mint, a request the pass does not count, a pass takes up no more
// waiting heads than the tree before the cap takes up in one pass (UnreadPerPass). A head whose
// read fails before any request the pass counts takes a head's 4 calls of the share, so the base
// share takes up 18 such heads. Heads near their bound are read whatever the share, and a pass
// takes up no head past UnreadPerPass in all.
func TestAPassTakesUpNoMoreHeadsThanTheTreeBeforeTheCapWhenGitHubFailsTheTokenMint(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		overdue string
		most    int
	}{
		{"of heads within their four hours", "30 minutes", (expiryShare-expiryHeadReserve)/expiryHeadCalls + 1},
		{"of heads at their four hours", "3 hours 56 minutes", UnreadPerPass},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			h.besideAListenerThatMarksRecords()
			const first, waiting = 8001, UnreadPerPass + 100
			last := int64(first + waiting - 1)
			h.storeHeads(gitHubRepository, first, last, true, `now() - interval '`+tc.overdue+`' - make_interval(secs => n - 8001)`)
			h.exec(`update pull_request_heads set ci_read_version = `+ciReadLeftForLater+` where repo = $1 and number between $2 and $3`, gitHubRepository, first, last)
			h.github.answerStatus(mintPath, http.StatusBadGateway)

			h.pass()

			sent := h.github.byRoute()
			if mints, lookups := sent[tokenRoute], sent[installationRoute]; mints == 0 || mints > tc.most || lookups > tc.most {
				t.Fatalf("the pass sent %d token mints and %d installation lookups for %d waiting heads, want at least one mint and at most %d of each (the tree before the cap takes up at most %d heads in a pass)",
					mints, lookups, waiting, tc.most, UnreadPerPass)
			}
			t.Logf("the pass sent %d token mints and %d installation lookups", sent[tokenRoute], sent[installationRoute])
		})
	}
}
