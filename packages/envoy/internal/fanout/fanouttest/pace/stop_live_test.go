//go:build natslive

package pace

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/fanouttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func (p *livePlay) ofManyMessages(t *testing.T) {
	t.Helper()
	const subject = "notifications.agent.a"
	p.cfg.Arrangement.Span, p.cfg.Arrangement.Bars = time.Minute, fanouttest.BurstBars
	records := []fanouttest.ReplayRecord{{List: &fanouttest.ReplayList{Time: stagedFrom, Session: "a", Kind: fanouttest.ListKind, Topics: []string{subject}}}}
	for i := range 600 {
		at := p.cfg.Arrangement.From + time.Duration(i)*100*time.Millisecond
		records = append(records, fanouttest.ReplayRecord{Message: &fanouttest.ReplayMessage{Seq: uint64(7 + i), Time: stagedFrom.Add(at), Subject: subject, Source: "agent", DataBytes: 600, To: []int32{0}}})
	}
	p.cfg.Replay = stagedDay(t, []string{"a"}, records...)
}

func awaitLogged(ctx context.Context, urls []string, seq uint64) error {
	conn, err := nats.Connect(strings.Join(urls, ","))
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		return err
	}
	for {
		info, err := js.StreamInfo(bus.Stream, nats.MaxWait(time.Second))
		if err == nil && info.State.LastSeq >= seq {
			return nil
		}
		select {
		case <-time.After(50 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func TestARunThatASignalStopsKeepsItsWholeRecord(t *testing.T) {
	t.Parallel()
	p := newPlay(t)
	p.ofManyMessages(t)
	ctx, end := context.WithCancelCause(testnats.Context(t))
	defer end(nil)
	p.before = func(_ context.Context, plan fanouttest.ReplicaConfig) error {
		go func() {
			if awaitLogged(ctx, plan.URLs, plan.TimesFrom+50) == nil {
				end(Signal{Name: "terminated", At: time.Now()})
			}
		}()
		return nil
	}
	rec := p.runUntil(ctx, t)
	r := rec.Result
	if r.Ended != "" || r.NotPlayed || !rec.Read || r.Signal == nil || r.Signal.Name != "terminated" || !strings.HasPrefix(r.Run.Stopped, "stopped by hand, by the signal") {
		t.Fatalf("a signal in the play: the run ended with %q, was read %v, holds the signal %+v and stopped for %q; want a record that was read, and the signal", r.Ended, rec.Read, r.Signal, r.Run.Stopped)
	}
	if after := r.Run.StoppedOutside.Sub(r.Signal.At); after < 0 || after > 10*time.Second {
		t.Errorf("the replica ended %s after the signal, want it within 10 s", after)
	}
	if !rec.LogRead || int64(len(r.Run.LogTimes)) < rec.Loaded.Messages || r.Run.LogTimes[0] <= 0 {
		t.Errorf("the record has the stored times of %d messages of %d, whole %v; want them all", len(r.Run.LogTimes), rec.Loaded.Messages, rec.LogRead)
	}
	for _, s := range r.Run.Slices {
		if s.Err != "" && s.Read == 0 || len(s.Reads) < 40 {
			t.Errorf("slice %d has the times of %d reads (%s), want those of the 5 s before the signal", s.Slice, len(s.Reads), s.Err)
		}
	}
	summary, err := rec.Judge(runProcesses, p.cfg.Out)
	if err == nil || !strings.HasPrefix(summary, "D, by which") || !strings.Contains(summary, "STOPPED BY HAND, BY THE SIGNAL") || !strings.Contains(summary, "up to the stop: 0 of ") {
		t.Errorf("the run's summary, with %v, does not say what stopped it and what it is judged by:\n%s", err, summary)
	}
	judged, _ := fanouttest.Judge(rec.window, rec.Loaded, r.Run, rec.Stored, rec.Known, fanouttest.Terms{ByHand: r.Signal.At, LogRead: rec.LogRead})
	if up := judged.Slices[0].UpToStop; up == nil || up.Messages < 20 || up.MessagesLate != 0 || len(judged.Lost)+len(judged.Failures) != 0 || judged.LoggedLate != "" {
		t.Errorf("up to the stop: %+v, lost %q, failures %q, stored late %q; want at least 20 messages of two seconds before it, and nothing missed", up, judged.Lost, judged.Failures, judged.LoggedLate)
	}
	if err := rec.Write(p.cfg.Out); err != nil {
		t.Fatal(err)
	}
	var back Record
	if err := json.Unmarshal([]byte(unpacked(t, filepath.Join(p.cfg.Out, recordName))), &back); err != nil {
		t.Fatal(err)
	}
	if back.Result.Signal == nil || !back.Result.Signal.At.Equal(r.Signal.At) || !back.LogRead {
		t.Errorf("the record read back holds the signal %+v and the log's times whole %v", back.Result.Signal, back.LogRead)
	}
}

func TestARunPlaysNothingOnMailboxesThatHoldACopy(t *testing.T) {
	t.Parallel()
	p := newPlay(t)
	p.before = func(ctx context.Context, plan fanouttest.ReplicaConfig) error {
		conn, err := nats.Connect(strings.Join(plan.URLs, ","))
		if err != nil {
			return err
		}
		defer conn.Close()
		js, err := conn.JetStream()
		if err != nil {
			return err
		}
		subject, err := native.SessionMailboxSubject("b", strings.Repeat("0", 64))
		if err != nil {
			return err
		}
		_, err = js.Publish(subject, []byte("{}"), nats.Context(ctx), nats.RetryAttempts(-1))
		return err
	}
	rec := p.run(t)
	if r := rec.Result; !r.NotPlayed || rec.Loaded != nil || !strings.Contains(r.Ended, "nothing is played: "+native.MailboxStream+" has taken 1 entries") {
		t.Fatalf("the mailboxes held a copy before the first message: ended with %q, played nothing: %v; want no play", r.Ended, r.NotPlayed)
	}
}
