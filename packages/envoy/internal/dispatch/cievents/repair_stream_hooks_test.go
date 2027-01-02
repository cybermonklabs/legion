//go:build testhooks

package cievents

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
)

const streamRigLimit = 128 << 10

type streamRig struct {
	*needsRig
	openedHead string
	start      time.Time
}

func newStreamRig(t *testing.T, lost, owing int) *streamRig {
	t.Helper()
	rig := &streamRig{needsRig: newNeedsRig(t), openedHead: headSHA(761), start: time.Now().UTC().Truncate(time.Second)}
	info, err := rig.js.StreamInfo(lanerepair.AnswersStream)
	if err != nil {
		t.Fatal(err)
	}
	config := info.Config
	config.MaxBytes, config.Discard = streamRigLimit, natsgo.DiscardNew
	if _, err := rig.js.UpdateStream(&config); err != nil {
		t.Fatal(err)
	}
	if lost > 0 {
		rig.loseCopies(lost)
	}
	for id := range lost {
		rig.receipt(id+1, headSHA(7600+id), contracts.GithubCheckRun, int64(id+1), "", 0)
		rig.set(runRead(int64(id+1)), rig.answer(int64(id+1), headSHA(7600+id)))
	}
	rig.openHead(testRepo, 761, rig.openedHead)
	if owing > 0 {
		rig.doneSuite(2000, rig.openedHead, owing, 1, rig.at(-60))
	}
	for _, id := range rig.owedRuns(owing) {
		rig.unsettledRun(id, 2000, rig.openedHead, rig.at(-60))
		rig.set(runRead(id), rig.answer(id, rig.openedHead), rig.answer(id, rig.openedHead))
	}
	return rig
}

func (rig *streamRig) owedRuns(n int) []int64 {
	ids := make([]int64, n)
	for i := range ids {
		ids[i] = int64(1001 + i)
	}
	return ids
}

func (rig *streamRig) answer(id int64, sha string) needAnswer {
	run := runJSON(id, 2000, testApp, sha, "completed", "success", rig.at(-60))
	return needAnswer{status: http.StatusOK, body: strings.TrimSuffix(run, "}") + fmt.Sprintf(`,"output":{"title":"done","summary":%q}}`,
		strings.Repeat("s", 1900))}
}

func (rig *streamRig) at(minute int) time.Time {
	return rig.start.Add(time.Duration(minute) * time.Minute)
}

func (rig *streamRig) state() natsgo.StreamState {
	rig.t.Helper()
	info, err := rig.js.StreamInfo(lanerepair.AnswersStream)
	if err != nil {
		rig.t.Fatal(err)
	}
	return info.State
}

func (rig *streamRig) percent() int { return int(rig.state().Bytes * 100 / streamRigLimit) }

func (rig *streamRig) webhook(size int) error {
	_, err := rig.js.Publish("notifications.github.octo-org.octo-repo.pull_request.opened", make([]byte, size))
	return err
}

func (rig *streamRig) fill(percent int) {
	rig.t.Helper()
	const envelope, over = 100, 300
	if err := rig.webhook(streamRigLimit*percent/100 + over - int(rig.state().Bytes) - envelope); err != nil {
		rig.t.Fatal(err)
	}
	if got := rig.percent(); got != percent {
		rig.t.Fatalf("the stream is filled to %d%%, want %d%%", got, percent)
	}
}

func (rig *streamRig) empty() {
	rig.t.Helper()
	rig.exec(`insert into applied_deliveries (delivery_id, effect) select message_id, 'ci_check_run' from ci_repair_outbox where published_at is not null`)
	if err := rig.js.PurgeStream(lanerepair.AnswersStream); err != nil {
		rig.t.Fatal(err)
	}
}

func (rig *streamRig) stored() int {
	rig.t.Helper()
	var n int
	if err := rig.pool.QueryRow(rig.t.Context(), `select count(*) from ci_repair_outbox where published_at is null`).Scan(&n); err != nil {
		rig.t.Fatal(err)
	}
	return n
}

func (rig *streamRig) stops() []string {
	var stops []string
	for line := range strings.Lines(rig.logs.String()) {
		if !strings.Contains(line, "so these reads stop") {
			continue
		}
		for _, reads := range []string{"lost", "owed"} {
			if strings.Contains(line, `"reads":"`+reads+`"`) {
				stops = append(stops, reads)
			}
		}
	}
	return stops
}

func runReads(ids ...int64) []string {
	var reads []string
	for _, id := range ids {
		reads = append(reads, runRead(id))
	}
	return reads
}

// The answers go to the stream that webhooks come in on. At 60% of its limit the repair reads no lost
// object any more, and at 65% no object that the record proves incomplete, so a webhook always gets in.
// At 57%, where a backfill has stopped, it reads both, the lost one first. Each stop is logged once with
// both numbers, and the gauge says which one holds.
func TestTheRepairStopsAtTwoSharesOfTheStreamsLimit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		percent int
		reads   []string
		stops   []string
	}{
		{57, runReads(1, 1001), nil},
		{62, runReads(1001), []string{"lost"}},
		{66, nil, []string{"owed", "lost"}},
	} {
		t.Run(fmt.Sprintf("%d%%", row.percent), func(t *testing.T) {
			t.Parallel()
			rig := newStreamRig(t, 1, 1)
			rig.fill(row.percent)
			if got := rig.passAt(rig.at(0), time.Minute); !slices.Equal(got, row.reads) {
				t.Fatalf("the pass read %q, want %q\n%s", got, row.reads, rig.logs)
			}
			stops := rig.stops()
			slices.Sort(stops)
			want := slices.Sorted(slices.Values(row.stops))
			if !slices.Equal(stops, want) {
				t.Errorf("the pass logged the stops %q, want %q\n%s", stops, want, rig.logs)
			}
			if len(want) != 0 && !strings.Contains(rig.logs.String(), fmt.Sprintf(`"stream_limit":%d`, streamRigLimit)) {
				t.Errorf("the stop does not name the stream's limit:\n%s", rig.logs)
			}
			text := string(rig.metrics.Text("envoy_dispatch_ci_repair_stream_stop"))
			for _, reads := range []string{"lost", "owed"} {
				holds := 0
				if slices.Contains(want, reads) {
					holds = 1
				}
				if line := fmt.Sprintf(`envoy_dispatch_ci_repair_stream_stop{reads=%q} %d`, reads, holds); !strings.Contains(text, line) {
					t.Errorf("the gauge reads\n%s\nwant %s", text, line)
				}
			}
			if err := rig.webhook(4 << 10); err != nil {
				t.Errorf("a webhook is refused: %v", err)
			}
		})
	}
}

// More is owed than the stream can hold: 60 lost objects from an empty stream, or 40 objects that the
// record proves incomplete from 62%. The pass stops in time, so a webhook gets in, nothing waits in the
// table of the stored answers, and the rest stays owed. A second pass sends nothing. Once old messages
// have left the stream the passes go on, and in the end each lost object was read once. Controls: with no
// first stop the first row's webhook is refused, as the stream is full, and with no second stop the
// second row's.
func TestARecoveryNeverFillsTheStream(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		lost, owing int
		from        int
	}{
		{name: "lost objects", lost: 60},
		{name: "objects that the record proves incomplete", owing: 40, from: 62},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newStreamRig(t, row.lost, row.owing)
			if row.from > 0 {
				rig.fill(row.from)
			}
			read := rig.passAt(rig.at(0), time.Minute)
			if len(read) == 0 || len(read) >= row.lost+row.owing {
				t.Fatalf("the first pass read %d objects, want some and not all\n%s", len(read), rig.logs)
			}
			if err := rig.webhook(8 << 10); err != nil {
				t.Fatalf("after %d reads a webhook is refused at %d%%: %v", len(read), rig.percent(), err)
			}
			if n := rig.stored(); n != 0 {
				t.Errorf("%d answers wait in the table, want none: the recovery's own publish crossed the line", n)
			}
			if again := rig.passAt(rig.at(5), time.Minute); len(again) != 0 {
				t.Fatalf("the pass over the line read %q, want nothing", again)
			}
			if row.lost == 0 {
				return
			}
			for minute := 10; len(read) < row.lost; minute += 5 {
				rig.empty()
				more := rig.passAt(rig.at(minute), time.Minute)
				if len(more) == 0 {
					t.Fatalf("the pass after the stream got room read nothing, with %d of %d read\n%s", len(read), row.lost, rig.logs)
				}
				read = append(read, more...)
			}
			slices.Sort(read)
			if twice := len(read) - len(slices.Compact(slices.Clone(read))); twice != 0 || len(read) != row.lost {
				t.Errorf("the passes read %d objects, %d of them twice, want each of %d once", len(read), twice, row.lost)
			}
		})
	}
}

// Another producer fills the stream while the read of the fourth of ten lost objects is out. Its answer
// waits in the table of the stored answers, no other request goes out, and nothing is published until the
// stream has room, neither by that pass nor by the next one, which finds the answer at its start. Then
// the answer goes out and the other six objects are read. Mutants, each seen here: the answers of a pass,
// or those of the table, are published without the question.
func TestAnAnswerOverTheLineWaitsInTheTable(t *testing.T) {
	t.Parallel()
	rig := newStreamRig(t, 10, 0)
	rig.during = func(key string) {
		if key == runRead(4) {
			rig.fill(61)
		}
	}
	if got, want := rig.passAt(rig.at(0), time.Minute), runReads(1, 2, 3, 4); !slices.Equal(got, want) {
		t.Fatalf("the pass read %q, want %q\n%s", got, want, rig.logs)
	}
	rig.during = nil
	const filler = 1
	for _, when := range []string{"after the pass that crossed the line", "after the next pass"} {
		if msgs := rig.state().Msgs; msgs != 3+filler {
			t.Fatalf("%s the stream holds %d messages, want 3 answers and the other producer's", when, msgs)
		}
		if n := rig.stored(); n != 1 {
			t.Fatalf("%s %d answers wait in the table, want the fourth", when, n)
		}
		if got := rig.passAt(rig.at(5), time.Minute); len(got) != 0 {
			t.Fatalf("the pass over the line read %q, want nothing", got)
		}
	}
	rig.empty()
	if got, want := rig.passAt(rig.at(15), time.Minute), runReads(5, 6, 7, 8, 9, 10); !slices.Equal(got, want) {
		t.Fatalf("the pass with room read %q, want %q\n%s", got, want, rig.logs)
	}
	if msgs, n := rig.state().Msgs, rig.stored(); msgs != 7 || n != 0 {
		t.Errorf("the stream holds %d answers and the table %d, want 7 and 0", msgs, n)
	}
}

// Another producer fills the stream while a list is out that answers ten lost objects of one head. All ten
// answers wait in the table of the stored answers, over the next pass too. Once the stream has room they
// go out, and no object is asked for again.
func TestAPageOfAnswersOverTheLineWaitsInTheTable(t *testing.T) {
	t.Parallel()
	const lost, filler = 10, 1
	rig, sha := newStreamRig(t, 0, 0), headSHA(760)
	rig.loseCopies(lost)
	var newest []githubObject
	for id := lost; id > 0; id-- {
		rig.receipt(id, sha, contracts.GithubCheckRun, int64(id), "", 0)
		newest = append(newest, checkAt(sha, int64(id)))
	}
	rig.set(checksPage(sha, 1), listOf("check_runs", newest, lost))
	rig.during = func(string) { rig.fill(61) }
	if got, want := rig.passAt(rig.at(0), time.Minute), []string{checksPage(sha, 1)}; !slices.Equal(got, want) {
		t.Fatalf("the pass read %q, want %q\n%s", got, want, rig.logs)
	}
	rig.during = nil
	for _, when := range []string{"after the pass that crossed the line", "after the next pass"} {
		if msgs, n := rig.state().Msgs, rig.stored(); msgs != filler || n != lost {
			t.Fatalf("%s the stream holds %d messages and the table %d answers, want the other producer's and %d", when, msgs, n, lost)
		}
		if got := rig.passAt(rig.at(5), time.Minute); len(got) != 0 {
			t.Fatalf("the pass over the line read %q, want nothing", got)
		}
	}
	rig.empty()
	if got := rig.passAt(rig.at(15), time.Minute); len(got) != 0 {
		t.Errorf("the pass with room read %q, want nothing", got)
	}
	if msgs, n := rig.state().Msgs, rig.stored(); msgs != lost || n != 0 {
		t.Errorf("the stream holds %d answers and the table %d, want %d and 0", msgs, n, lost)
	}
}

// Where NATS does not say how full the stream is, a publish would fail too, so the repair sends nothing.
// The need is due and the lost object owed before the stream goes away.
func TestTheRepairSendsNothingWhileTheStreamsFillIsUnknown(t *testing.T) {
	t.Parallel()
	rig := newStreamRig(t, 1, 1)
	rig.mu.Lock()
	rig.now = rig.at(0)
	rig.mu.Unlock()
	moment, err := rig.step.intakeMoment(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	due, err := rig.step.listNeeds(t.Context(), moment, rig.step.searchNeeds(t.Context(), moment))
	if err != nil || len(due) != 1 {
		t.Fatalf("listNeeds = %v, %v; want the unresolved run", due, err)
	}
	if err := rig.js.DeleteStream(lanerepair.AnswersStream); err != nil {
		t.Fatal(err)
	}
	pass := newRepairPass(time.Now(), time.Minute)
	pass.due = due
	if err := rig.step.recoverLoss(t.Context(), pass); err != nil {
		t.Fatal(err)
	}
	if got := rig.reads(); len(got) != 0 {
		t.Errorf("the pass read %q, want nothing", got)
	}
	if stops := rig.stops(); !slices.Equal(stops, []string{"owed", "lost"}) {
		t.Errorf("the pass logged the stops %q, want both\n%s", stops, rig.logs)
	}
}

// GitHub answers a lost object with a server error while another producer fills the stream. The answer is
// neither published nor stored, since a stored one would end the claim. The range is over 72 hours old,
// so it could end, and nobody would read the object again: a pass inside the claim's 30 minutes finds no
// receipt to read and leaves the range open. After the claim the object is read. Mutants: the error is
// published or stored; a range with an open claim ends.
func TestAServerErrorOverTheLineIsReadAgainAfterItsClaim(t *testing.T) {
	t.Parallel()
	rig := newStreamRig(t, 1, 0)
	rig.exec(`update ci_loss_recovery set earliest_at = earliest_at - interval '73 hours', observed_at = observed_at - interval '73 hours',
		receipt_covered_at = observed_at, receipt_covered_epoch = (select stream_epoch from ci_event_positions where durable = $1)`,
		cievidence.ReceiptsDurable)
	rig.set(runRead(1), needAnswer{status: http.StatusInternalServerError, body: `{"message":"Server Error"}`}, rig.answer(1, headSHA(7600)))
	rig.during = func(string) { rig.fill(61) }
	if got := rig.passAt(rig.at(0), time.Minute); !slices.Equal(got, runReads(1)) {
		t.Fatalf("the pass read %q, want the lost run\n%s", got, rig.logs)
	}
	rig.during = nil
	if msgs, n := rig.state().Msgs, rig.stored(); msgs != 1 || n != 0 {
		t.Fatalf("the stream holds %d messages and the table %d answers, want the other producer's message and none", msgs, n)
	}
	rig.empty()
	for _, minute := range []int{5, 10} {
		if got := rig.passAt(rig.at(minute), time.Minute); len(got) != 0 {
			t.Fatalf("a pass inside the claim read %q, want nothing", got)
		}
	}
	var phase string
	if err := rig.pool.QueryRow(t.Context(), `select phase from ci_loss_recovery`).Scan(&phase); err != nil || phase != "ready" {
		t.Fatalf("with an open claim the range is %q (%v), want it ready", phase, err)
	}
	rig.exec(`update ci_receipt_debts set claimed_at = claimed_at - interval '31 minutes', answer_after = answer_after - interval '31 minutes'`)
	if got := rig.passAt(rig.at(36), time.Minute); !slices.Equal(got, runReads(1)) {
		t.Fatalf("the pass after the claim read %q, want the lost run again\n%s", got, rig.logs)
	}
	if msgs := rig.state().Msgs; msgs != 1 {
		t.Errorf("the stream holds %d answers, want the second read's", msgs)
	}
}
