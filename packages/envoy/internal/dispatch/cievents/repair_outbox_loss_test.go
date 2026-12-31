package cievents

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/testwait"
)

type outboxRig struct {
	*proofRig
	sha  string
	lost int64
	kept natsgo.StreamState
}

func newOutboxRig(t *testing.T, answers ...needAnswer) *outboxRig {
	t.Helper()
	rig := &outboxRig{proofRig: newProofRig(t), lost: 20011}
	rig.sha = rig.whole(2001)
	rig.showsCommit(rig.sha, gitHubRun{id: 20012, suite: 20010, app: testApp, attempt: 1, status: "completed", checks: []gitHubCheck{{rig.lost, "completed", 1}}})
	rig.exec(`update ci_check_suites set created_at = $1`, mins(0))
	rig.exec(`update ci_check_runs set status = 'in_progress', conclusion = '', completed_at = null, check_suite_created_at = $1`, mins(0))
	rig.loseCopies(2)
	rig.receipt(1, rig.sha, contracts.GithubCheckRun, rig.lost, "", 0)
	if answers == nil {
		answers = slices.Repeat([]needAnswer{rig.ends(rig.sha, rig.lost, 20010)}, 3)
	}
	rig.set(runRead(rig.lost), answers...)
	if _, err := rig.js.Publish("notifications.github.octo-org.octo-repo.pull_request.opened", []byte("{}")); err != nil {
		t.Fatal(err)
	}
	rig.kept = rig.stream()
	rig.applied = rig.kept.LastSeq
	return rig
}

func (rig *outboxRig) ends(sha string, id, suite int64) needAnswer {
	return needAnswer{status: http.StatusOK, body: runJSON(id, suite, testApp, sha, "completed", "success", mins(15))}
}

func (rig *outboxRig) stream() natsgo.StreamState {
	rig.t.Helper()
	info, err := rig.js.StreamInfo(lanerepair.AnswersStream)
	if err != nil {
		rig.t.Fatal(err)
	}
	return info.State
}

func (rig *outboxRig) streamLosesTheAnswers() {
	rig.t.Helper()
	rig.server.CutStream(rig.t, lanerepair.AnswersStream, func(int64) int64 { return int64(rig.kept.Bytes) })
	testwait.Eventually(rig.t, "the repair's client to reach the server again", func() bool {
		_, err := rig.js.StreamInfo(lanerepair.AnswersStream)
		return err == nil
	})
	if state := rig.stream(); state.Msgs != rig.kept.Msgs || state.LastSeq != rig.kept.LastSeq {
		rig.t.Fatalf("after the loss the stream holds %+v, want what it held before the answers, %+v", state, rig.kept)
	}
}

func (rig *outboxRig) wantPass(minute int, reads, answers int) {
	rig.t.Helper()
	before := rig.stream().Msgs
	var read int
	for _, key := range rig.passAt(mins(minute), time.Minute) {
		if key == runRead(rig.lost) {
			read++
		}
	}
	if published := int(rig.stream().Msgs - before); read != reads || published != answers {
		rig.t.Fatalf("the pass at %d minutes reads the lost object %d times and the stream takes %d answers, want %d and %d\n%s",
			minute, read, published, reads, answers, rig.logs)
	}
}

func (rig *outboxRig) intake() {
	rig.t.Helper()
	ctx := rig.t.Context()
	info, err := rig.js.StreamInfo(lanerepair.AnswersStream)
	if err != nil {
		rig.t.Fatal(err)
	}
	var raws []Raw
	for ; rig.applied < info.State.LastSeq; rig.applied++ {
		stored, err := rig.js.GetMsg(lanerepair.AnswersStream, rig.applied+1)
		if err != nil {
			rig.t.Fatalf("read message %d: %v", rig.applied+1, err)
		}
		raws = append(raws, Raw{Subject: stored.Subject, Data: stored.Data, StreamEpoch: envoybustest.StreamEpoch(info.Created), StreamSeq: stored.Sequence,
			PublishedAt: rig.clock(), CanHold: func() bool { return true }, Hold: func(string, string, func(HeldMessage)) {}})
	}
	if err := pgx.BeginFunc(ctx, rig.pool, func(tx pgx.Tx) error {
		results, err := ApplyBatch(ctx, tx, Default(), raws)
		if err != nil {
			return err
		}
		var applied []Applied
		for _, result := range results {
			applied = append(applied, result.Applied...)
		}
		return MarkOwed(ctx, tx, applied)
	}); err != nil {
		rig.t.Fatal(err)
	}
}

func (rig *outboxRig) wantWhole(reads int, lists ...lanerepair.List) {
	rig.t.Helper()
	head := readHead(rig.t, rig.pool, testRepo, rig.sha)
	var open int
	if err := rig.pool.QueryRow(rig.t.Context(), `select count(*) from ci_check_runs where head_sha = $1 and status <> 'completed'`, rig.sha).Scan(&open); err != nil {
		rig.t.Fatal(err)
	}
	if owed := rig.left(); owed != 0 || open != 0 || len(head.Missing) != 0 {
		rig.t.Errorf("%d receipts are owed, %d runs are open and the commit misses %+v, want nothing of these\n%s", owed, open, head.Missing, rig.logs)
	}
	var sent int
	for _, key := range rig.reads() {
		if key == runRead(rig.lost) {
			sent++
		}
	}
	if sent != reads || len(rig.reads()) != reads+len(lists) {
		rig.t.Errorf("GitHub saw the requests %v, want %d for the lost object and %d others", rig.reads(), reads, len(lists))
	}
}

func (rig *outboxRig) wantLostTwice(times int) {
	rig.t.Helper()
	if named := strings.Count(rig.logs.Lines("the stream lost an answer twice"), rig.sha); named != times {
		rig.t.Errorf("%d lines name the commit whose answer was lost twice, want %d\n%s", named, times, rig.logs)
	}
}

func (rig *outboxRig) rows() int { return rig.count(`select count(*) from ci_repair_outbox`) }

// The stream confirms the answer to a lost object and then loses it. The answer goes out once more when the
// intake is ten minutes past its publish, and after a second loss the object is read again. Controls: the row
// goes at the publish; the range finishes while its answer is stored; the wait counts from now and not from
// what the intake applied; the table has no stop; the second loss gives no claim back.
func TestAnAnswerThatTheStreamLosesIsPublishedAgain(t *testing.T) {
	t.Parallel()
	row := func(name string, run func(t *testing.T, rig *outboxRig), answers ...needAnswer) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t, newOutboxRig(t, answers...))
		})
	}
	row("the intake had not fetched the answer", func(t *testing.T, rig *outboxRig) {
		rig.wantPass(29, 1, 1)
		rig.streamLosesTheAnswers()
		rig.wantPass(34, 0, 0)
		rig.wantPass(40, 0, 1)
		rig.intake()
		rig.wantWhole(1)
		rig.wantPass(45, 0, 0)
		if rows := rig.rows(); rows != 0 {
			t.Errorf("%d answers are stored after the intake applied the last one, want none", rows)
		}
		rig.wantWhole(1)
		rig.wantLostTwice(0)
	})
	row("the intake had fetched the answer, so a gap follows", func(_ *testing.T, rig *outboxRig) {
		rig.wantPass(29, 1, 1)
		rig.streamLosesTheAnswers()
		rig.endsGap(gapEnd)
		rig.want("after the gap", rig.sha, true, 1)
		rig.wantPass(40, 0, 1+len(threeLists))
		rig.intake()
		rig.wantPass(45, 0, 0)
		rig.wantPass(50, 0, 0)
		rig.want("after the comparison", rig.sha, false, 0)
		rig.wantWhole(1, threeLists...)
	})
	row("the stream loses the second publish too", func(t *testing.T, rig *outboxRig) {
		rig.exec(`update ci_loss_recovery set observed_at = observed_at - $1::bigint * interval '1 second'`, int64(contracts.GitHubCIReceiptTTL.Seconds())+1)
		rig.wantPass(29, 1, 1)
		rig.streamLosesTheAnswers()
		rig.wantPass(40, 0, 1)
		rig.streamLosesTheAnswers()
		rig.wantPass(45, 0, 0)
		if ready := rig.count(`select count(*) from ci_loss_recovery where phase = 'ready'`); ready != 1 {
			t.Errorf("%d ranges are ready while an answer of the range is stored, want one", ready)
		}
		rig.wantPass(51, 1, 1)
		rig.wantLostTwice(1)
		rig.intake()
		rig.wantPass(56, 0, 0)
		if finished := rig.count(`select count(*) from ci_loss_recovery where phase = 'finished'`); finished != 1 {
			t.Errorf("%d ranges are finished once the answer is applied, want one", finished)
		}
		rig.wantWhole(2)
		rig.wantLostTwice(1)
	})
	row("the broker still knows the id of the message that is gone", func(t *testing.T, rig *outboxRig) {
		rig.wantPass(29, 1, 1)
		if err := rig.js.DeleteMsg(lanerepair.AnswersStream, rig.kept.LastSeq+1); err != nil {
			t.Fatal(err)
		}
		rig.applied++
		rig.wantPass(40, 0, 0)
		rig.wantPass(51, 1, 1)
		rig.intake()
		rig.wantPass(56, 0, 0)
		rig.wantWhole(2)
		rig.wantLostTwice(1)
	})
	row("a slow intake", func(_ *testing.T, rig *outboxRig) {
		rig.wantPass(29, 1, 1)
		rig.exec(`insert into ci_event_positions (durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at, oldest_open_published_at)
			values ($1, 0, 1, 1, $2, $2, $2)`, lanerepair.AnswersDurable, mins(29))
		for _, minute := range []int{40, 51, 89} {
			rig.wantPass(minute, 0, 0)
		}
		rig.intake()
		rig.exec(`update ci_event_positions set oldest_open_published_at = null where durable = $1`, lanerepair.AnswersDurable)
		rig.wantPass(94, 0, 0)
		rig.wantWhole(1)
		rig.wantLostTwice(0)
	})
	for _, end := range []struct {
		name   string
		answer []needAnswer
		take   func(rig *outboxRig)
	}{
		{"a parked answer", nil, func(rig *outboxRig) {
			rig.exec(`insert into ci_event_parked (stream_epoch, stream_seq, kind, subject, delivery, reason, payload, published_at)
				select 1, 2, 'repair', subject, message_id, 'poison', '{}', published_at from ci_repair_outbox`)
		}},
		{"GitHub does not know the object", []needAnswer{{status: http.StatusNotFound, body: `{"message":"Not Found"}`}}, (*outboxRig).intake},
	} {
		row(end.name, func(t *testing.T, rig *outboxRig) {
			rig.wantPass(29, 1, 1)
			end.take(rig)
			for _, minute := range []int{40, 51, 62} {
				rig.wantPass(minute, 0, 0)
			}
			if rows := rig.rows(); rows != 0 {
				t.Errorf("%d answers are stored, want none", rows)
			}
			rig.wantLostTwice(0)
		}, end.answer...)
	}
	row("a newer message came before the second publish", func(t *testing.T, rig *outboxRig) {
		rig.wantPass(29, 1, 1)
		rig.streamLosesTheAnswers()
		newer, err := rig.js.Publish(cievidence.CopiesSubjectPrefix+"octo-org.octo-repo.check_run.completed", []byte("copy"))
		if err != nil {
			t.Fatal(err)
		}
		rig.exec(`update ci_event_positions set last_applied_seq = $1 where durable = $2`, int64(newer.Sequence), copyPositionKey(cievidence.CopiesStream))
		rig.exec(`update ci_check_runs set status = 'completed', conclusion = 'failure', completed_at = $2, last_delivery_at = $2, last_message_at = $2,
			stream_epoch = $3, stream_seq = $4 where check_run_id = $1`, rig.lost, mins(35), rig.epoch, int64(newer.Sequence))
		conclusion := func(when string) {
			t.Helper()
			var stored string
			if err := rig.pool.QueryRow(t.Context(), `select conclusion from ci_check_runs where check_run_id = $1`, rig.lost).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if stored != "failure" {
				t.Errorf("%s the run is stored as %q, want the failure that came after the answer was read", when, stored)
			}
		}
		rig.wantPass(40, 0, 1)
		rig.intake()
		conclusion("after the older answer")
		rig.set(runRead(rig.lost), needAnswer{status: http.StatusOK, body: runJSON(rig.lost, 20010, testApp, rig.sha, "completed", "failure", mins(35))})
		rig.wantPass(55, 1, 1)
		rig.intake()
		conclusion("after a new read")
		rig.wantWhole(2)
	})
	row("the table is at its stop", func(t *testing.T, rig *outboxRig) {
		const need, second = 20021, 20031
		rig.wantPass(29, 1, 1)
		rig.streamLosesTheAnswers()
		incomplete, other := rig.head(2002), rig.head(2003)
		rig.doneSuite(20020, incomplete, 1, 1, mins(20))
		rig.unsettledRun(need, 20020, incomplete, mins(20))
		rig.set(runRead(need), rig.ends(incomplete, need, 20020))
		rig.receipt(2, other, contracts.GithubCheckRun, second, "", 0)
		rig.set(runRead(second), rig.ends(other, second, 20030))
		rig.step.outboxBytes = 1
		before := rig.stream().Msgs
		if read := rig.passAt(mins(40), time.Minute); !slices.Equal(read, []string{runRead(need)}) {
			t.Errorf("the pass reads %v, want the object that the record proves incomplete alone\n%s", read, rig.logs)
		}
		if published := rig.stream().Msgs - before; published != 2 {
			t.Errorf("the stream takes %d answers, want the lost one and that of the need\n%s", published, rig.logs)
		}
		if named := warnings(rig.logs, "the stored answers take too many bytes"); named != 1 {
			t.Errorf("%d lines name the stop, want one\n%s", named, rig.logs)
		}
		gauge := func(held int) {
			t.Helper()
			text := string(rig.metrics.Text("envoy_dispatch_ci_repair_stream_stop"))
			if line := fmt.Sprintf(`envoy_dispatch_ci_repair_stream_stop{reads="lost_stored"} %d`, held); !strings.Contains(text, line) {
				t.Errorf("the gauge reads\n%s\nwant %s", text, line)
			}
		}
		gauge(1)
		rig.intake()
		if read := rig.passAt(mins(45), time.Minute); !slices.Contains(read, runRead(second)) {
			t.Errorf("once the intake applied the answers the pass reads %v, want the second lost object\n%s", read, rig.logs)
		}
		gauge(0)
	})
}
