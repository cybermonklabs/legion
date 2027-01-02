//go:build testhooks

package cievents

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/metrics"
)

func (rig *needsRig) restart() {
	before := rig.step
	rig.step = NewRepairStep(rig.pool, before.Publisher, before.Waits, slog.New(slog.NewJSONHandler(rig.logs, nil)), metrics.New())
	rig.step.Now, rig.step.ReadPace, rig.step.ListenerRequests = before.Now, before.ReadPace, before.ListenerRequests
}

func (rig *needsRig) deliver(sha, context string, created, at time.Time) {
	rig.t.Helper()
	seq := rig.nextSeq()
	msg := testStatus{sha: sha, context: context, state: "success", id: 1000 + seq, created: created, by: botA}.delivery(rig.t, uint64(seq))
	msg.PublishedAt = at
	applyEach(rig.t, rig.pool, msg)
}

func (rig *needsRig) gap(epoch int64, to time.Time, closed bool) {
	rig.t.Helper()
	if rig.suitesOf == nil {
		rig.suitesOf = noSuites
	}
	rig.exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at)
		values ($1, 1, 1, $2::timestamptz - interval '10 minutes', $2::timestamptz, case when $3 then $2::timestamptz end)`, epoch, to, closed)
}

func noSuites(query []byte) (status int, answer []byte) {
	commits := map[string]any{}
	for _, asked := range askedCommits.FindAllSubmatch(query, -1) {
		commits["h"+string(asked[1])] = map[string]any{"checkSuites": map[string]any{"nodes": []any{}, "pageInfo": map[string]any{"hasNextPage": false}}}
	}
	answer, err := json.Marshal(map[string]any{"data": map[string]any{"r0": commits, "rateLimit": map[string]any{"cost": 1}}})
	if err != nil {
		return http.StatusInternalServerError, nil
	}
	return http.StatusOK, answer
}

func (rig *needsRig) intakeAt(applied, behindSince time.Time) {
	rig.t.Helper()
	rig.exec(`update ci_event_positions set last_applied_published_at = $1, behind_since = $2 where durable = $3 and worker = 0`,
		applied, behindSince, copyPositionKey(cievidence.CopiesStream))
}

func (rig *needsRig) heldByGap(sha, context string) bool {
	rig.t.Helper()
	return slices.ContainsFunc(readHead(rig.t, rig.pool, testRepo, sha).Touching(context), byLaneGap)
}

func (rig *needsRig) gapLines() []string {
	rig.t.Helper()
	var lines []string
	for line := range strings.Lines(rig.logs.Lines(`dispatch ci repair: the reads after a gap `)) {
		var entry struct {
			Level, Msg string
			Heads      *int
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil || entry.Heads == nil {
			rig.t.Fatalf("a line of the reads after a gap gives no number of heads: %q: %v", line, err)
		}
		lines = append(lines, fmt.Sprintf("%s %s %d", entry.Level, entry.Msg[strings.LastIndexByte(entry.Msg, ' ')+1:], *entry.Heads))
	}
	return lines
}

func (rig *needsRig) wantPass(when string, at time.Time, reads, lines []string) {
	rig.t.Helper()
	got := rig.passAt(at, time.Minute)
	slices.Sort(got)
	slices.Sort(reads)
	if !slices.Equal(got, reads) {
		rig.t.Errorf("%s: the pass read %v, want %v", when, got, reads)
	}
	if got := rig.gapLines(); !slices.Equal(got, lines) {
		rig.t.Errorf("%s: the passes logged %q, want %q", when, got, lines)
	}
	if rig.t.Failed() {
		rig.t.Fatalf("%s", rig.logs)
	}
}

func githubFailure(context string) needAnswer {
	return needAnswer{status: http.StatusOK, body: statusContextAnswer(context)}
}

// After a recorded gap of the lane, the repair asks GitHub once for each status that the gap holds at
// an open pull request's head, by its context's name. Two of three contexts at open heads are older
// than the gap. A status at a merge-group head comes with a read of the whole commit, and one at a closed
// pull request's head stays unread.
// Nothing starts until the intake has applied a copy from after the gap's end: one from that very moment
// is not enough, a copy from before it that is handed back and stays open changes nothing, and an open
// gap of an older epoch stops nothing. A server error and an answer without the context are asked again, and the status stays held until GitHub
// answers it. A new process goes on with what is left. One line says that the reads started and one that
// they ended, each with its number of heads. A second gap asks each context again, and one line ends
// the reads of both, also where the second holds no status. The reads end once each open head was
// compared with GitHub too.
func TestAGapStartsOneReadOfEachOlderStatusAtAnOpenHead(t *testing.T) {
	t.Parallel()
	first, second := headSHA(401), headSHA(402)
	firstRead, secondRead := statusRead(first, "ci/old"), statusRead(second, "ci/old")
	serverError := needAnswer{status: http.StatusBadGateway, body: `{"message":"Server Error"}`}
	open := func(t *testing.T, shas ...string) *needsRig {
		t.Helper()
		rig := newNeedsRig(t)
		for i, sha := range shas {
			rig.openHead(testRepo, 401+i, sha)
			rig.deliver(sha, "ci/old", testStart, mins(10))
		}
		return rig
	}

	t.Run("one gap", func(t *testing.T) {
		t.Parallel()
		rig := open(t, first, second)
		queued, closed := headSHA(403), headSHA(404)
		rig.attempt(attemptSeed{run: 1403, attempt: 1, suite: 403, sha: queued, status: "completed", event: "merge_group", startedAt: new(mins(1)),
			updatedAt: mins(5), firstStored: mins(1), firstDelivery: new(mins(1)), lastDeliv: new(mins(5))})
		insertPullRequest(t, rig.pool, 404, closed, "closed")
		rig.deliver(queued, "ci/old", testStart, mins(10))
		rig.deliver(closed, "ci/old", testStart, mins(10))
		rig.moved(queued)
		rig.showsCommit(queued, gitHubRun{id: 1403, suite: 403, app: testApp, attempt: 1, status: "completed", event: "merge_group"})
		rig.showsStatuses(queued, nil)
		rig.deliver(second, "ci/new", mins(31), mins(31))
		rig.gap(rig.epoch-1, mins(5), false)
		rig.gap(rig.epoch, mins(30), false)
		rig.set(firstRead, serverError, needAnswer{status: http.StatusOK, body: statusContextAnswer("")}, githubFailure("ci/old"))
		rig.set(secondRead, githubFailure("ci/old"))

		rig.intakeAt(mins(30), mins(30))
		rig.wantPass("while the intake is at the gap's end", mins(32), nil, nil)
		rig.intakeAt(mins(31), mins(31))
		started := []string{"INFO started 2"}
		rig.wantPass("once the intake is past the gap's end", mins(33), append(threeListReads(queued), firstRead, secondRead,
			listRead(lanerepair.Statuses(), queued, 1)), started)
		rig.apply()
		if !rig.heldByGap(first, "ci/old") || rig.heldByGap(second, "ci/old") {
			t.Fatal("after an error for the first head and GitHub's status for the second, want the first held alone")
		}
		if rig.heldByGap(queued, "ci/old") {
			t.Error("after the read of the merge-group head its status is still held")
		}
		rig.restart()
		rig.wantPass("a new process, inside the wait", mins(38), nil, started)
		rig.wantPass("after the wait", mins(44), []string{firstRead}, started)
		rig.apply()
		if !rig.heldByGap(first, "ci/old") {
			t.Fatal("an answer without the context ended the hold")
		}
		rig.wantPass("after the next wait", mins(56), []string{firstRead}, started)
		rig.apply()
		if got := statusesOf(readHead(t, rig.pool, testRepo, first), "ci/old"); rig.heldByGap(first, "ci/old") || len(got) != 1 || got[0].State != "failure" {
			t.Fatalf("GitHub's failure left the context as %+v, want it whole", got)
		}
		ended := append(started, "INFO ended 0")
		rig.wantPass("with nothing owed", mins(61), nil, ended)
		rig.restart()
		rig.wantPass("a new process after the end", mins(66), nil, ended)
		var from, to time.Time
		if err := rig.pool.QueryRow(t.Context(), `select reads_started_at, reads_ended_at from ci_event_gaps where stream_epoch = $1`,
			rig.epoch).Scan(&from, &to); err != nil || !from.Equal(mins(33)) || !to.Equal(mins(61)) {
			t.Errorf("the gap's reads stand from %s to %s (%v), want %s to %s", from, to, err, mins(33), mins(61))
		}
	})

	t.Run("a copy from before the gap's end stays open", func(t *testing.T) {
		t.Parallel()
		rig := open(t, first)
		rig.gap(rig.epoch, mins(30), false)
		rig.set(firstRead, githubFailure("ci/old"))
		if _, err := rig.js.Publish(cievidence.CopiesSubjectPrefix+"octo-org.octo-repo.check_run.completed", []byte("copy")); err != nil {
			t.Fatal(err)
		}
		rig.position(0, mins(32), mins(33))
		rig.intakeAt(mins(32), mins(20))
		rig.wantPass("while later copies are applied", mins(33), []string{firstRead}, []string{"INFO started 1"})
	})

	ends := func(t *testing.T, rig *needsRig, want ...bool) {
		t.Helper()
		got, err := collect(t.Context(), rig.pool, `select reads_ended_at is not null from ci_event_gaps order by id`,
			func(ended *bool) []any { return []any{ended} })
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("the gaps' reads ended: %v (%v), want %v", got, err, want)
		}
	}

	t.Run("a second gap during the reads", func(t *testing.T) {
		t.Parallel()
		rig := open(t, first, second)
		rig.gap(rig.epoch, mins(30), true)
		rig.set(firstRead, githubFailure("ci/old"), githubFailure("ci/old"))
		rig.set(secondRead, serverError, githubFailure("ci/old"))
		both := []string{firstRead, secondRead}
		rig.wantPass("after the first gap", mins(33), both, []string{"INFO started 2"})
		rig.apply()
		rig.gap(rig.epoch, mins(36), true)
		rig.wantPass("after the second gap", mins(37), both, []string{"INFO started 2", "INFO started 2"})
		rig.apply()
		rig.wantPass("with the comparison owed alone", mins(42), nil, []string{"INFO started 2", "INFO started 2"})
		rig.wantPass("with nothing owed", mins(47), nil, []string{"INFO started 2", "INFO started 2", "INFO ended 0"})
		ends(t, rig, true, true)
	})

	t.Run("a second gap that holds no status", func(t *testing.T) {
		t.Parallel()
		rig := open(t, first)
		rig.gap(rig.epoch, mins(30), true)
		rig.set(firstRead, githubFailure("ci/old"))
		rig.wantPass("after the first gap", mins(33), []string{firstRead}, []string{"INFO started 1"})
		rig.apply()
		rig.gap(rig.epoch, mins(36), true)
		rig.deliver(first, "ci/old", mins(37), mins(37))
		rig.wantPass("after the second gap", mins(42), nil, []string{"INFO started 1", "INFO started 1"})
		rig.wantPass("once the head was compared", mins(47), nil, []string{"INFO started 1", "INFO started 1", "INFO ended 0"})
		ends(t, rig, true, true)
	})
}

type lossSeed struct {
	*needsRig
	sha, read string
	now       time.Time
	receipts  int64
}

func newLossSeed(t *testing.T) *lossSeed {
	t.Helper()
	rig := newNeedsRig(t)
	s := &lossSeed{needsRig: rig, sha: headSHA(411), read: statusRead(headSHA(411), "ci/lost"), now: time.Now().UTC().Truncate(time.Second)}
	rig.openHead(testRepo, 411, s.sha)
	rig.deliver(s.sha, "ci/lost", testStart, s.now.Add(-2*time.Hour))
	rig.loseCopies(1)
	return s
}

func (s *lossSeed) loseStatus() {
	s.t.Helper()
	s.receipt(1, s.sha, contracts.GithubStatusKind, 0, "ci/lost", 0)
}

func (s *lossSeed) receiptsWait() {
	s.t.Helper()
	ack, err := s.js.Publish(cievidence.ReceiptsSubjectPrefix+"octo-org.octo-repo.status", []byte("receipt"))
	if err != nil {
		s.t.Fatal(err)
	}
	s.receipts = int64(ack.Sequence)
}

func (s *lossSeed) receiptsArrive() {
	s.t.Helper()
	sub, err := s.js.PullSubscribe(cievidence.ReceiptsSubjects, "", natsgo.Bind(cievidence.ReceiptsStream, cievidence.ReceiptsDurable))
	if err != nil {
		s.t.Fatal(err)
	}
	msgs, err := sub.Fetch(1, natsgo.Context(s.t.Context()))
	if err != nil {
		s.t.Fatal(err)
	}
	if err := msgs[0].AckSync(natsgo.Context(s.t.Context())); err != nil {
		s.t.Fatal(err)
	}
	s.exec(`update ci_event_positions set last_applied_seq = $1 where durable = $2`, s.receipts, cievidence.ReceiptsDurable)
}

func (s *lossSeed) after(minutes int) time.Time {
	return s.now.Add(time.Duration(minutes) * time.Minute)
}

// A status whose newer copy was lost in a gap, and whose receipt stands, is read once: by the loss
// recovery, whether the receipts are matched to the lost range in the first pass, before it or after
// it. The reads end only once that answer is applied and the head was compared with GitHub, and not while a claim that GitHub answered with
// a server error stands, nor while the intake has a copy of the status still to apply. A receipt that
// the recovery cannot read gets no read, and the last line is an ERROR. A second gap whose receipts are
// not matched yet keeps the end back, whether it holds the status or not. Control: with the condition on
// the receipts taken out of need 12, the start and the recovery each read the status.
func TestAStatusLostWithItsReceiptIsReadOnceAfterAGap(t *testing.T) {
	t.Parallel()
	started, ended := []string{"INFO started 1"}, []string{"INFO started 1", "INFO ended 0"}

	t.Run("the receipts are matched in the first pass", func(t *testing.T) {
		t.Parallel()
		s := newLossSeed(t)
		s.gap(s.epoch, s.after(-30), true)
		s.loseStatus()
		s.set(s.read, githubFailure("ci/lost"))
		s.wantPass("the first pass", s.after(0), []string{s.read}, started)
		s.wantPass("before the answer is applied", s.after(5), nil, started)
		s.applyWithReceipts()
		s.wantPass("after the answer is applied", s.after(10), nil, ended)
		if s.heldByGap(s.sha, "ci/lost") {
			t.Error("the recovery's answer left the status held")
		}
	})

	t.Run("the receipts are matched before the first pass", func(t *testing.T) {
		t.Parallel()
		s := newLossSeed(t)
		s.gap(s.epoch, s.after(-30), true)
		s.loseStatus()
		s.exec(`update ci_loss_recovery set phase = 'ready'`)
		s.set(s.read, githubFailure("ci/lost"))
		s.wantPass("the first pass", s.after(0), []string{s.read}, started)
		s.applyWithReceipts()
		s.wantPass("after the answer is applied", s.after(5), nil, ended)
	})

	t.Run("the receipt arrives after the first pass", func(t *testing.T) {
		t.Parallel()
		s := newLossSeed(t)
		s.gap(s.epoch, s.after(-30), true)
		s.receiptsWait()
		s.set(s.read, githubFailure("ci/lost"))
		s.wantPass("before the receipt", s.after(0), nil, started)
		s.loseStatus()
		s.receiptsArrive()
		s.wantPass("after the receipt", s.after(5), []string{s.read}, started)
		s.applyWithReceipts()
		s.wantPass("after the answer is applied", s.after(10), nil, started)
		s.wantPass("once the head was compared", s.after(15), nil, ended)
	})

	t.Run("a server error first", func(t *testing.T) {
		t.Parallel()
		s := newLossSeed(t)
		s.gap(s.epoch, s.after(-30), true)
		s.loseStatus()
		s.set(s.read, needAnswer{status: http.StatusBadGateway, body: `{"message":"Server Error"}`}, githubFailure("ci/lost"))
		s.wantPass("the first pass", s.after(0), []string{s.read}, started)
		s.applyWithReceipts()
		s.wantPass("while the claim stands", s.after(5), nil, started)
		s.exec(`update ci_receipt_debts set claimed_at = claimed_at - interval '31 minutes', answer_after = answer_after - interval '31 minutes'`)
		s.wantPass("once the claim has lapsed", s.after(35), []string{s.read}, started)
		s.applyWithReceipts()
		s.wantPass("after the answer is applied", s.after(40), nil, ended)
	})

	t.Run("a receipt that the recovery cannot read", func(t *testing.T) {
		t.Parallel()
		s := newLossSeed(t)
		s.gap(s.epoch, s.after(-30), true)
		s.loseStatus()
		s.exec(`update ci_loss_recovery set phase = 'unknown', unknown_reason = $1`, CIReceiptWindowIncomplete)
		s.wantPass("the first pass", s.after(0), nil, started)
		s.wantPass("the next pass", s.after(5), nil, []string{"INFO started 1", "ERROR ended 1"})
	})

	t.Run("a copy that the intake has not reached", func(t *testing.T) {
		t.Parallel()
		s := newLossSeed(t)
		s.gap(s.epoch, s.after(-30), true)
		s.loseStatus()
		s.exec(`delete from ci_loss_recovery`)
		s.exec(`update ci_event_positions set last_applied_seq = 0 where durable = $1`, copyPositionKey(cievidence.CopiesStream))
		s.wantPass("the first pass", s.after(0), nil, started)
		s.wantPass("the next pass", s.after(5), nil, started)
		s.deliver(s.sha, "ci/lost", s.now, s.after(6))
		s.exec(`insert into applied_deliveries (delivery_id, effect) values ('lost-1', $1)`, statusEffect)
		s.wantPass("after the copy is applied", s.after(10), nil, ended)
	})

	for _, holds := range []bool{true, false} {
		t.Run(fmt.Sprintf("a second gap whose receipts are not matched, holds=%t", holds), func(t *testing.T) {
			t.Parallel()
			s := newLossSeed(t)
			s.gap(s.epoch, s.after(-30), true)
			s.exec(`update ci_loss_recovery set phase = 'finished'`)
			s.set(s.read, githubFailure("ci/lost"), githubFailure("ci/lost"))
			s.wantPass("after the first gap", s.after(0), []string{s.read}, started)
			s.applyWithReceipts()
			s.gap(s.epoch, s.after(2), true)
			s.exec(`update ci_loss_recovery set phase = 'waiting'`)
			s.receiptsWait()
			want, reads := append(slices.Clone(started), "INFO started 1"), []string{s.read}
			if !holds {
				s.deliver(s.sha, "ci/lost", s.after(3), s.after(3))
				reads = nil
			}
			s.wantPass("the pass after the second gap", s.after(5), nil, want)
			s.wantPass("while the receipts are not matched", s.after(10), nil, want)
			s.receiptsArrive()
			s.wantPass("the pass that matches them", s.after(15), nil, want)
			s.wantPass("the reads of the second gap", s.after(20), reads, want)
			if holds {
				s.applyWithReceipts()
			}
			s.wantPass("after them", s.after(25), nil, append(want, "INFO ended 0"))
		})
	}
}

// The reads after a gap end 24 hours after they started, with an ERROR that gives the number of open
// heads still held. GitHub answers the first head's reads with a server error all that time. A pull
// request that opens a week later at a head with an old status starts the reads again, for each held
// status and with 24 hours of their own. They end with INFO once only a merge-group head is held, whose
// status GitHub's list leaves out, and which is in neither number. That head is silent and was not compared
// with GitHub either, and each pass reads it at most once. Control: the comparison after a gap asks again
// about a commit that the pass asks about as a silent one.
func TestTheReadsAfterAGapEndWithAnErrorWhereAHeadIsStillHeld(t *testing.T) {
	t.Parallel()
	rig := newNeedsRig(t)
	failing, late, queued := headSHA(421), headSHA(422), headSHA(423)
	rig.openHead(testRepo, 421, failing)
	rig.attempt(attemptSeed{run: 1423, attempt: 1, suite: 423, sha: queued, status: "completed", event: "merge_group", startedAt: new(mins(1)),
		updatedAt: mins(5), firstStored: mins(1), firstDelivery: new(mins(1)), lastDeliv: new(mins(5))})
	for _, sha := range []string{failing, late, queued} {
		rig.deliver(sha, "ci/old", testStart, mins(10))
	}
	rig.moved(queued)
	rig.showsCommit(queued, gitHubRun{id: 1423, suite: 423, app: testApp, attempt: 1, status: "completed", event: "merge_group"})
	rig.set(listRead(lanerepair.Statuses(), queued, 1), slices.Repeat([]needAnswer{{status: http.StatusOK, body: `{"statuses":[]}`}}, 30)...)
	rig.gap(rig.epoch, mins(30), true)
	failingRead, lateRead := statusRead(failing, "ci/old"), statusRead(late, "ci/old")
	failures := make([]needAnswer, 24)
	for i := range failures {
		failures[i] = needAnswer{status: http.StatusBadGateway, body: `{"message":"Server Error"}`}
	}
	rig.set(failingRead, failures...)
	const start, day = 33, 24 * 60
	started := []string{"INFO started 1"}
	queuedRead := listRead(lanerepair.Statuses(), queued, 1)
	for minute := start; minute < start+day; minute += 30 {
		read := rig.passAt(mins(minute), time.Minute)
		if at := slices.Index(read, queuedRead); at >= 0 && slices.Contains(read[at+1:], queuedRead) {
			t.Errorf("%d minutes after the start one pass read the merge-group head twice: %v", minute-start, read)
		}
		rig.apply()
		if got := rig.gapLines(); !slices.Equal(got, started) {
			t.Fatalf("%d minutes after the start the passes logged %q, want %q", minute-start, got, started)
		}
	}
	reads := map[string]int{}
	for _, read := range rig.reads() {
		reads[read]++
	}
	if n := reads[queuedRead]; n != wholeReadsPerMessage {
		t.Errorf("a day of passes read the merge-group head %d times, want %d", n, wholeReadsPerMessage)
	}
	if n := reads[failingRead]; n < 5 {
		t.Fatalf("a day of passes read the status %d times, want it asked again and again", n)
	}
	lines := append(started, "ERROR ended 1")
	rig.wantPass("24 hours after the start", mins(start+day), nil, lines)
	rig.wantPass("the pass after the end", mins(start+day+5), nil, lines)

	const week = 7 * day
	rig.openHead(testRepo, 422, late)
	rig.set(failingRead, githubFailure("ci/old"))
	rig.set(lateRead, githubFailure("ci/old"))
	lines = append(lines, "INFO started 2")
	rig.wantPass("a pull request opens a week later", mins(week), []string{lateRead}, lines)
	rig.apply()
	rig.wantPass("the status that was given up", mins(week+5), []string{failingRead}, lines)
	rig.apply()
	rig.wantPass("with a merge-group head held alone", mins(week+10), nil, append(lines, "INFO ended 0"))
	if !rig.heldByGap(queued, "ci/old") {
		t.Error("the merge-group head's status is no longer held")
	}
}
