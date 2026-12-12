package envoyload

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cmd/envoy-probe/probe"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The package's tests build the listener and the probe (cmdtest.BuildCommand) and start NATS
// servers of their own (testnats).
func TestMain(m *testing.M) {
	os.Exit(cmdtest.Run(func() int { return testnats.Main(m) }))
}

// stallingClock is the real clock whose next timer, once a row asks, runs for the row's stall in
// place of its own span: the pacer's wait between two of its cycles held, as a harness the machine
// stopped holds it.
type stallingClock struct {
	clock.Clock

	mu    sync.Mutex
	stall time.Duration
	began chan time.Time
}

func (c *stallingClock) NewTimer(d time.Duration) clock.Timer {
	c.mu.Lock()
	stall, began := c.stall, c.began
	c.stall = 0
	c.mu.Unlock()
	if stall == 0 {
		return c.Clock.NewTimer(d)
	}
	began <- c.Now()
	return c.Clock.NewTimer(stall)
}

// stallNext makes the next timer run for d, and answers the channel the moment it is armed comes
// on.
func (c *stallingClock) stallNext(d time.Duration) <-chan time.Time {
	began := make(chan time.Time, 1)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stall, c.began = d, began
	return began
}

// sample is series as the /metrics answer at addr serves it.
func sample(t *testing.T, addr, series string) float64 {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, "http://"+addr+"/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("scrape the probe at %s: %v", addr, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("scrape the probe at %s: %d %v", addr, response.StatusCode, err)
	}
	for line := range strings.Lines(string(body)) {
		key, value, ok := strings.Cut(strings.TrimSpace(line), " ")
		if ok && key == series {
			parsed, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatalf("%s reads %q: %v", series, value, err)
			}
			return parsed
		}
	}
	t.Fatalf("the probe at %s serves no %s:\n%s", addr, series, body)
	return 0
}

func unixTime(seconds float64) time.Time {
	return time.Unix(0, int64(seconds*float64(time.Second)))
}

func pathSeries(name, path string) string { return name + `{path="` + path + `"}` }

func isSend(path string, n int) func(ProbeLine) bool {
	return func(l ProbeLine) bool {
		return l.Event == "send" && l.Path == path && strings.HasSuffix(l.ID, "-"+path+"-"+strconv.Itoa(n))
	}
}

// TestThePacedProbeClockFollowsTheWallClock runs the pacer for about 110 s on real processes: a
// NATS server of its own, the head's listener and the probe's observation build, each built with
// cmdtest.BuildCommand. Each path's send lines come 15 s apart by the wall clock; every read of
// the probe's clock is within 1 s of the wall clock; a receipt held 61 s counts once as overdue,
// 60 s after its send; the last-send gauge lies within 1 s of the last send line; a pacer stopped
// for 20 s lets no send through and its next read fails it; P4 ends the process with no read
// while it is down and seeds the restarted probe before its first send; and a move the probe does
// not answer fails at the one-second deadline.
func TestThePacedProbeClockFollowsTheWallClock(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	binary := cmdtest.BuildCommand(t, cmdtest.Command{
		Name: "envoy-probe", Dir: filepath.Join("..", "..", "cmd", "envoy-probe"), Flags: []string{"-tags", listenertest.ObservationTag},
	})
	_, natsURL := testnats.Start(t)
	token := id.New()
	listener := listenertest.Start(t, listenertest.Options{NATSURL: natsURL, MachineID: "probe-pacer", Token: token, OwnProcessGroup: true})
	listener.WaitForOutput(t, `"msg":"envoy-listener ready (NATS connected)"`)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's log:\n%s", listener.Output.String())
		}
	})
	tokenFile := filepath.Join(t.TempDir(), "listener-token")
	if err := os.WriteFile(tokenFile, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	clk := &stallingClock{Clock: clock.Real()}
	var mu sync.Mutex
	metrics := map[int]string{}
	start := func(ctx context.Context, generation int) (*ProbeProcess, error) {
		lines := NewProbeLines(clk)
		output := &cmdtest.LockedBuffer{}
		cmd := exec.Command(binary)
		cmd.Env = []string{
			probe.ListenerURLSetting + "=" + listener.URL,
			probe.NATSURLsSetting + "=" + natsURL,
			probe.SessionSetting + "=ses_probe_pacer",
			probe.SenderSetting + "=ses_probe_pacer_sender",
			probe.RoleSetting + "=probe-pacer",
			probe.MetricsAddrSetting + "=" + testport.LoopbackIP().String() + ":0",
			probe.TokenFileSetting + "=" + tokenFile,
			probe.ControlAddrSetting + "=" + testport.LoopbackIP().String() + ":0",
		}
		cmd.Stdout, cmd.Stderr = io.MultiWriter(lines, output), output
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		exited := make(chan struct{})
		go func() {
			_ = cmd.Wait()
			close(exited)
		}()
		t.Cleanup(func() {
			_ = cmd.Process.Kill()
			<-exited
			if t.Failed() {
				t.Logf("the probe's generation %d wrote:\n%s", generation, output.String())
			}
		})
		alive, cancel := context.WithCancelCause(ctx)
		defer cancel(nil)
		go func() {
			select {
			case <-exited:
				cancel(fmt.Errorf("the probe's generation %d exited", generation))
			case <-alive.Done():
			}
		}()
		control, err := lines.Await(alive, 0, "the line naming its control server", func(l ProbeLine) bool { return l.Event == "listening" && l.Server == "control" })
		if err != nil {
			return nil, err
		}
		served, err := lines.Await(alive, 0, "the line naming its metrics server", func(l ProbeLine) bool { return l.Event == "listening" && l.Server == "metrics" })
		if err != nil {
			return nil, err
		}
		mu.Lock()
		metrics[generation] = served.Addr
		mu.Unlock()
		return &ProbeProcess{Control: NewProbeControl(control.Addr, clk), Lines: lines, Kill: cmd.Process.Kill}, nil
	}

	paced, started, err := StartPacedProbe(ctx, clk, start, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(paced.Stop)
	first := paced.Current()
	if started.Generation != 1 || started.Resume.RequestAt.Before(started.FirstReadAt) || started.SeededAt.Before(started.Pause.RequestAt) {
		t.Fatalf("the first start is %+v, want its sends paused before its seed and resumed after its first read", started)
	}
	// The first direct message's receipt is held until it is 61 s old.
	if _, err := first.Control.HoldNextReceipt(ctx, probe.PathDirect, 61*time.Second); err != nil {
		t.Fatal(err)
	}
	await := func(lines *ProbeLines, what string, match func(ProbeLine) bool) ProbeLine {
		t.Helper()
		line, err := lines.Await(ctx, 0, what, match)
		if err != nil {
			t.Fatal(err)
		}
		return line
	}

	paths := []string{probe.PathDirect, probe.PathRole}
	sends := map[string][]ProbeLine{}
	for n := 1; n <= 5; n++ {
		for _, path := range paths {
			sends[path] = append(sends[path], await(first.Lines, fmt.Sprintf("send %d of %s", n, path), isSend(path, n)))
		}
	}
	for _, path := range paths {
		for i := 1; i < len(sends[path]); i++ {
			if gap := sends[path][i].ReadAt.Sub(sends[path][i-1].ReadAt); gap < 14*time.Second || gap > 16*time.Second {
				t.Errorf("the %s send lines %d and %d came %s apart by the wall clock, want 15 s within 1 s", path, i, i+1, gap)
			}
		}
	}

	directSend := sends[probe.PathDirect][0]
	overdue := await(first.Lines, "the overdue line of the held direct message", func(l ProbeLine) bool { return l.Event == "overdue" && l.ID == directSend.ID })
	if gap := overdue.ReadAt.Sub(directSend.ReadAt); gap < 59*time.Second || gap > 61*time.Second || overdue.At == nil || !overdue.At.Equal(directSend.SentAt.Add(60*time.Second)) {
		t.Errorf("the held message was counted overdue at %v, %s after its send line by the wall clock, want 60 s after its send within 1 s", overdue.At, gap)
	}
	receipt := await(first.Lines, "the receipt of the held direct message", func(l ProbeLine) bool { return l.Event == "receipt" && l.ID == directSend.ID })
	if receipt.Seconds == nil || *receipt.Seconds != 61 || !receipt.Overdue {
		t.Errorf("the held message's receipt is %+v, want it at 61 s, overdue", receipt)
	}
	firstMetrics := metrics[1]
	if got := sample(t, firstMetrics, pathSeries(probe.OverdueTotalMetric, probe.PathDirect)); got != 1 {
		t.Errorf("%s reads %v after the held message's receipt, want it counted once", pathSeries(probe.OverdueTotalMetric, probe.PathDirect), got)
	}
	for _, path := range paths {
		gauge := unixTime(sample(t, firstMetrics, pathSeries(probe.LastSendMetric, path)))
		var last ProbeLine
		for _, l := range first.Lines.All() {
			if l.Event == "send" && l.Path == path {
				last = l
			}
		}
		if gap := gauge.Sub(last.ReadAt).Abs(); gap > time.Second {
			t.Errorf("%s reads %s, %s from the wall time %s of the last %s send line, want within 1 s", pathSeries(probe.LastSendMetric, path), gauge, gap, last.ReadAt, path)
		}
	}

	// The pacer stopped for 20 s: the probe's clock stands, so no send comes, and the pacer's next
	// read finds the clock 20 s behind the wall clock and fails.
	stalled := testwait.Receive(t, "the pacer's next wait to stall", clk.stallNext(20*time.Second))
	testwait.Receive(t, "the stalled pacer to fail", paced.Done())
	if err := paced.Err(); err == nil || !strings.Contains(err.Error(), "1s") {
		t.Fatalf("the stalled pacer ended with %v, want a read past the 1s bound", err)
	}
	stopped := paced.Record().Generations[0]
	failed := stopped.Moves[len(stopped.Moves)-1]
	if failed.Kind != "read" || failed.OffsetS == nil || *failed.OffsetS > -19 || stopped.StoppedAt == nil || stopped.Failure == nil {
		t.Fatalf("the stalled pacer's last call is %+v in %+v, want a read about 20 s behind the wall clock that ended the generation", failed, stopped)
	}
	for _, l := range first.Lines.All() {
		if l.Event == "send" && !l.ReadAt.Before(stalled) && !l.ReadAt.After(*stopped.StoppedAt) {
			t.Fatalf("a send line came while the pacer stood still from %s to %s: %+v", stalled, *stopped.StoppedAt, l)
		}
	}

	// P4: the pacer stops and joins, the probe is killed, and nothing reads its clock while it is
	// down; the restarted probe's sends are paused before its seed and resumed after its first read.
	ended, err := paced.End()
	if err != nil {
		t.Fatal(err)
	}
	if err := clk.Sleep(ctx, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	restarted, err := paced.Restart(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	second := paced.Current()
	if restarted.Generation != 2 || restarted.SeededAt.Before(restarted.Pause.RequestAt) || restarted.Resume.RequestAt.Before(restarted.FirstReadAt) {
		t.Fatalf("the restart is %+v, want generation 2 paused before its seed and resumed after its first read", restarted)
	}

	// A move the probe does not answer fails at the one-second deadline: the listener stopped, the
	// move that passes the restarted probe's first send after its seed waits for that send's
	// answer.
	sendAt := restarted.FirstSendAt
	for !sendAt.After(restarted.SeededTo) {
		sendAt = sendAt.Add(probe.DefaultInterval)
	}
	if err := clk.Sleep(ctx, time.Until(sendAt.Add(-1500*time.Millisecond))); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Cmd.Process.Signal(syscall.SIGCONT) })
	listener.Signal(t, syscall.SIGSTOP)
	testwait.Receive(t, "the pacer's unanswered move to fail it", paced.Done())
	listener.Signal(t, syscall.SIGCONT)
	if err := paced.Err(); err == nil || !strings.Contains(err.Error(), "deadline") {
		t.Fatalf("the pacer whose move went unanswered ended with %v, want the move's deadline", err)
	}
	record := paced.Record()
	unanswered := record.Generations[1].Moves[len(record.Generations[1].Moves)-1]
	if unanswered.Kind != "move" || unanswered.Error == nil || unanswered.AnswerAt == nil {
		t.Fatalf("the restarted pacer's last call is %+v, want the move that went unanswered", unanswered)
	}
	if waited := unanswered.AnswerAt.Sub(unanswered.RequestAt); waited < time.Second || waited > 2*time.Second {
		t.Fatalf("the unanswered move failed %s after its request, want at its one-second deadline", waited)
	}

	firstSend := await(second.Lines, "the restarted probe's first send", func(l ProbeLine) bool { return l.Event == "send" })
	if firstSend.SentAt == nil || !firstSend.SentAt.After(restarted.SeededTo) || firstSend.ReadAt.Before(restarted.Resume.AnswerAt) {
		t.Fatalf("the restarted probe's first send is %+v, want it after its seed to %s and its resume at %s", firstSend, restarted.SeededTo, restarted.Resume.AnswerAt)
	}
	if record.Generations[0].StoppedAt.After(ended.KilledAt) {
		t.Fatalf("the first pacer stopped at %s, after the probe was killed at %s", record.Generations[0].StoppedAt, ended.KilledAt)
	}
	for _, generation := range record.Generations {
		for i, move := range generation.Moves {
			if move.RequestAt.After(ended.KilledAt) && move.RequestAt.Before(restarted.Pause.RequestAt) {
				t.Fatalf("the pacer's generation %d called the control at %s, while the probe was down from %s to %s", generation.Generation, move.RequestAt, ended.KilledAt, restarted.Pause.RequestAt)
			}
			// Every read but the one that failed its generation is within 1 s of the wall clock,
			// whichever moment of its request it read.
			if move.Kind != "read" || move.ClockAfter == nil || move.AnswerAt == nil || i == len(generation.Moves)-1 && generation.Failure != nil {
				continue
			}
			if move.ClockAfter.Sub(move.RequestAt).Abs() > time.Second || move.ClockAfter.Sub(*move.AnswerAt).Abs() > time.Second {
				t.Errorf("the pacer's generation %d read %s between %s and %s, more than 1 s from the wall clock", generation.Generation, move.ClockAfter, move.RequestAt, move.AnswerAt)
			}
		}
	}
}
