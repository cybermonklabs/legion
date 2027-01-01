//go:build natslive

package pace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/fanouttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/unanswered"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/testexec"
)

var filledRest = flag.Duration("filled-rest", time.Second, "how long a play on filled stores rests after its filling; above two minutes the servers must read old blocks from the disk")

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

type livePlay struct {
	cfg     Config
	ahead   atomic.Int64
	before  func(ctx context.Context, plan fanouttest.ReplicaConfig) error
	losing  atomic.Int64
	looking func(monitor string) error
	server  string
	dirs    []string
}

func listedMessage(t *testing.T, at time.Duration) string {
	t.Helper()
	const subject = "notifications.agent.a"
	return stagedDay(t, []string{"a"},
		fanouttest.ReplayRecord{List: &fanouttest.ReplayList{Time: stagedFrom, Session: "a", Kind: fanouttest.ListKind, Topics: []string{subject}}},
		fanouttest.ReplayRecord{Message: &fanouttest.ReplayMessage{Seq: 7, Time: stagedFrom.Add(at), Subject: subject, Source: "agent", DataBytes: 600, To: []int32{0}}})
}

func losesItsFirstPort(t *testing.T, server string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "nats-server")
	script := fmt.Sprintf("#!/bin/sh\ncase \"$2\" in */start1/*) echo 'listen: address already in use'; exit 1;; esac\nexec '%s' \"$@\"\n", server)
	if err := testexec.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func newPlay(t *testing.T, losing ...int) *livePlay {
	t.Helper()
	return newPlayIn(t, t.TempDir, losing...)
}

func newPlayIn(t *testing.T, dir func() string, losing ...int) *livePlay {
	t.Helper()
	a := fanouttest.Arrangement{Name: fanouttest.Smoke, From: time.Minute, Lead: time.Second, Span: 2 * time.Second, Sets: 1, Paced: true, NoConditions: true}
	p := &livePlay{cfg: Config{Arrangement: a, Word: "the word", Replay: listedMessage(t, a.From+time.Second), Out: t.TempDir(), Lead: "n2", Standing: 30 * time.Second, Mailboxes: EmptyMailboxes, Steady: fanouttest.Steady{Clocks: time.Second}},
		before: func(context.Context, fanouttest.ReplicaConfig) error { return nil }, looking: func(string) error { return nil }}
	p.server = cmdtest.BuildCommand(t, cmdtest.Command{Name: "nats-server", Dir: "../../../..", Target: "github.com/nats-io/nats-server/v2"})
	for i := range 3 {
		p.dirs = append(p.dirs, filepath.Join(dir(), "stores"))
		server := p.server
		if slices.Contains(losing, i) {
			server = losesItsFirstPort(t, server)
		}
		member := fanouttest.NewMember(fanouttest.MemberConfig{Server: server, Host: testport.LoopbackIP().String(), Word: p.cfg.Word, Dir: p.dirs[i]})
		var client atomic.Pointer[string]
		host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/clock":
				_ = json.NewEncoder(w).Encode(time.Now().Add(time.Duration(p.ahead.Load())))
			case "/ports":
				answer := httptest.NewRecorder()
				member.ServeHTTP(answer, r)
				var ports struct{ Client, Cluster, Monitor string }
				if err := json.Unmarshal(answer.Body.Bytes(), &ports); err != nil {
					t.Error(err)
				}
				client.Store(&ports.Client)
				if i == 2 {
					ports.Monitor = p.lookedAt(t, ports.Monitor)
				}
				_ = json.NewEncoder(w).Encode(map[string]string{"client": ports.Client, "cluster": ports.Cluster, "monitor": ports.Monitor})
			case "/files":
				body, err := io.ReadAll(r.Body)
				var ask struct{ Firsts bool }
				if err := errors.Join(err, json.Unmarshal(body, &ask)); err != nil {
					t.Error(err)
				}
				if i == 0 && ask.Firsts && p.losing.Add(-1) >= 0 {
					if err := moveLead(testnats.Context(t), []string{"nats://" + *client.Load()}, "KV_"+native.FanoutBucket, "n3"); err != nil {
						t.Error(err)
					}
				}
				r.Body = io.NopCloser(bytes.NewReader(body))
				member.ServeHTTP(w, r)
			case "/about":
				_ = json.NewEncoder(w).Encode(fanouttest.MemberAbout{Machine: string(rune('a' + i))})
			default:
				member.ServeHTTP(w, r)
			}
		}))
		t.Cleanup(func() {
			host.Close()
			_ = member.Stop()
		})
		p.cfg.Members = append(p.cfg.Members, strings.TrimPrefix(host.URL, "http://"))
	}
	return p
}

func (p *livePlay) onFilled(t *testing.T) {
	t.Helper()
	p.cfg.Arrangement.Span = 3 * time.Second
	sessions := []string{"lead", "w0", "w1", "w2", "w3"}
	var lists, messages []fanouttest.ReplayRecord
	for i, session := range sessions {
		subject := "notifications.agent." + session
		lists = append(lists, fanouttest.ReplayRecord{List: &fanouttest.ReplayList{Time: stagedFrom, Session: session, Kind: fanouttest.ListKind, Topics: []string{subject}}})
		at := p.cfg.Arrangement.From - 200*time.Millisecond
		if i > 0 {
			at = p.cfg.Arrangement.From + 900*time.Millisecond + time.Duration(i)*200*time.Millisecond
		}
		messages = append(messages, fanouttest.ReplayRecord{Message: &fanouttest.ReplayMessage{Seq: uint64(7 + i), Time: stagedFrom.Add(at), Subject: subject, Source: "agent", DataBytes: 40_000 + 1000*i, To: []int32{int32(i)}}})
	}
	p.cfg.Replay = stagedDay(t, sessions, append(lists, messages...)...)
	p.cfg.Mailboxes, p.cfg.Fill = FilledMailboxes, &fanouttest.FillConfig{Seed: 7, Rows: 40, Blocks: 10, BlockBytes: 8 << 20, Newest: 16 << 20, Rest: *filledRest}
}

func (p *livePlay) run(t *testing.T) *Record {
	t.Helper()
	return p.runUntil(testnats.Context(t), t)
}

func (p *livePlay) runUntil(ctx context.Context, t *testing.T) *Record {
	t.Helper()
	rec := &Record{}
	Measure(ctx, p.cfg, GiveUp(p.cfg.Arrangement, p.cfg.Standing), func(ctx context.Context, plan fanouttest.ReplicaConfig) (func() (fanouttest.ReplicaRun, error), error) {
		if err := p.before(ctx, plan); err != nil {
			return nil, err
		}
		return func() (fanouttest.ReplicaRun, error) {
			run, err := fanouttest.RunReplica(ctx, plan)
			if err := errors.Join(err, ctx.Err()); err != nil {
				return fanouttest.ReplicaRun{}, err
			}
			return run, nil
		}, nil
	}, rec)
	return rec
}

func (p *livePlay) lookedAt(t *testing.T, monitor string) string {
	t.Helper()
	forward := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: monitor})
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/varz" {
			if err := p.looking("http://" + monitor); err != nil {
				t.Error(err)
			}
		}
		forward.ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	return strings.TrimPrefix(front.URL, "http://")
}

func (p *livePlay) restart(ctx context.Context, t *testing.T, i int, monitor string) error {
	t.Helper()
	var args []string
	lines, err := filepath.Glob("/proc/[0-9]*/cmdline")
	if err != nil {
		return err
	}
	killed := 0
	for _, path := range lines {
		line, err := os.ReadFile(path)
		runs := strings.Split(strings.TrimSuffix(string(line), "\x00"), "\x00")
		if err != nil || len(runs) != 3 || runs[0] != p.server || !strings.HasPrefix(runs[2], p.dirs[i]+"/") {
			continue
		}
		args = runs
		pid, err := strconv.Atoi(filepath.Base(filepath.Dir(path)))
		if err != nil {
			return err
		}
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
			return err
		}
		killed++
	}
	if killed != 1 {
		return fmt.Errorf("%d processes run %s on a store in %s, want one", killed, p.server, p.dirs[i])
	}
	for {
		again := exec.Command(args[0], args[1:]...)
		if err := again.Start(); err != nil {
			return err
		}
		exited := make(chan struct{})
		go func() {
			defer close(exited)
			_ = again.Wait()
		}()
		t.Cleanup(func() {
			_ = again.Process.Kill()
			<-exited
		})
		for running := true; running; {
			if answer, err := http.Get(monitor + "/varz"); err == nil {
				return answer.Body.Close()
			}
			select {
			case <-time.After(50 * time.Millisecond):
			case <-exited:
				running = false
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
}

func moveLead(ctx context.Context, urls []string, stream, to string) error {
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
		info, err := js.StreamInfo(stream, nats.MaxWait(time.Second))
		if err == nil && info.Cluster.Leader == to {
			return nil
		}
		answer, asked := conn.Request("$JS.API.STREAM.LEADER.STEPDOWN."+stream, []byte(`{"placement":{"preferred":"`+to+`"}}`), time.Second)
		select {
		case <-time.After(100 * time.Millisecond):
		case <-ctx.Done():
			if info != nil {
				err = errors.Join(err, fmt.Errorf("%s leads, with %+v", info.Cluster.Leader, info.Cluster.Replicas))
			}
			if answer != nil {
				asked = fmt.Errorf("the last answer is %s", answer.Data)
			}
			return errors.Join(ctx.Err(), fmt.Errorf("%s does not get the lead of %s", to, stream), err, asked)
		}
	}
}

func TestARunMovesTheLeadsAndSaysWhoHasThem(t *testing.T) {
	t.Parallel()
	rec := newPlay(t).run(t)
	r := rec.Result
	if r.Ended != "" || r.NotPlayed || len(rec.Stored) != 1 {
		t.Fatalf("the run ended with %q, played nothing: %v, and stored %d copies, want its one", r.Ended, r.NotPlayed, len(rec.Stored))
	}
	leads := r.Servers.Leads
	for when, at := range map[string]*fanouttest.Leads{"once the stores were made": &leads.Made, "before the first message": leads.Play, "at the window's start": leads.Window, "at the end": leads.End} {
		if at == nil || at.NotLed("n2") != "" || at.Streams[native.MailboxStream].Since.IsZero() {
			t.Errorf("%s: %+v, want n2 with the three leads and since when", when, at)
		}
	}
	if moved := leads.moved(); moved != "" {
		t.Errorf("no lead moved, and the record says %q", moved)
	}
	at := fanouttest.ReadersAtEnd(*leads.Play, r.Run, r.Servers.restarted)
	if len(at) != native.FanoutSlices || len(r.Run.Slices) != len(at) {
		t.Fatalf("the servers of the log's readers: %q of %d slices, want one for each of %d", at, len(r.Run.Slices), native.FanoutSlices)
	}
	for _, s := range r.Run.Slices {
		if readsAnew := slices.ContainsFunc(s.Notes, func(n fanouttest.Note) bool { return n.Kind == unanswered.Restarted }); at[s.Slice] == "" && !readsAnew {
			t.Errorf("no server for the log's reader of slice %d, which noted no new reader: %q", s.Slice, at)
		}
	}
}

func TestARunOnFilledStoresKnowsThemAndReadsTheirOldBlocks(t *testing.T) {
	t.Parallel()
	p := newPlay(t)
	p.onFilled(t)
	p.losing.Store(1)
	rec := p.run(t)
	r := rec.Result
	if r.Filling == nil || len(r.Filling.Void) != 1 || !strings.Contains(r.Filling.Void[0], "moved from n2 to n3") {
		t.Fatalf("the run ended with %q; the filling: %+v; want one before it that is void, since a lead moved", r.Ended, r.Filling)
	}
	if r.Filling.Play == nil {
		t.Fatalf("the run ended with %q before it looked at the servers' file caches", r.Ended)
	}
	if over := r.Filling.Play.OverShare(); over != "" {
		if !r.NotPlayed || !strings.Contains(r.Ended, "nothing is played: after 4 drops") {
			t.Fatalf("the machine keeps the old blocks in memory (%s), and the run ended with %q", over, r.Ended)
		}
		t.Logf("this kernel does not drop files from memory, so nothing was played: %s", r.Ended)
		return
	}
	if r.Ended != "" || r.NotPlayed || len(rec.Stored) != 5 || r.Run.StandingRows != 40 {
		t.Fatalf("the run ended with %q, played nothing: %v, stored %d copies and knew %d rows; want 5 copies and 40 rows", r.Ended, r.NotPlayed, len(rec.Stored), r.Run.StandingRows)
	}
	summary, _ := rec.Judge(runProcesses, p.cfg.Out)
	t.Log("\n" + summary)
	data, err := os.ReadFile(filepath.Join(p.cfg.Out, "result.json"))
	if err != nil {
		t.Fatal(err)
	}
	var judged Result
	if err := json.Unmarshal(data, &judged); err != nil {
		t.Fatal(err)
	}
	if f := judged.Filling; f.OldSessions != 4 || f.OldBlocks != 4 || f.OldBlocksRead == nil || (*f.OldBlocksRead == 4) != (*filledRest > 2*time.Minute) || f.After.Server != "n2" || f.Window == nil || f.Window.Seconds <= 0 || f.Newest != nil || judged.Judged.FirstRefused != 0 || judged.Judged.Copies.Unowed != 0 {
		t.Errorf("%d sessions first quiet in the window need %d old blocks, by %+v, with %d first copies refused and %d copies not owed; want 4 that need 4, read by n2 only after a rest of over two minutes, and none", f.OldSessions, f.OldBlocks, f, judged.Judged.FirstRefused, judged.Judged.Copies.Unowed)
	}
	if read := judged.Servers.ReadBytes; len(read) != 3 || *filledRest > 2*time.Minute && read[1] < 4*(7<<20) {
		t.Errorf("the servers read %v bytes in the window, want those of all three, and after a rest of %s four old blocks by the leader", read, *filledRest)
	}
}

func TestARunEndsAfterTwoFillingsThatLostTheirLeads(t *testing.T) {
	t.Parallel()
	p := newPlay(t)
	p.onFilled(t)
	p.losing.Store(2)
	rec := p.run(t)
	if r := rec.Result; !r.NotPlayed || rec.Loaded != nil || len(r.Filling.Void) != 2 || !strings.Contains(r.Ended, "the filling is void") {
		t.Fatalf("two fillings lost their leads: ended with %q, played nothing: %v, void %q", r.Ended, r.NotPlayed, r.Filling.Void)
	}
}

func TestARunPlaysNothingOnceALeadLeftItsServer(t *testing.T) {
	t.Parallel()
	p := newPlay(t)
	bucket := "KV_" + native.FanoutBucket
	p.before = func(ctx context.Context, plan fanouttest.ReplicaConfig) error {
		return moveLead(ctx, plan.URLs, bucket, "n3")
	}
	rec := p.run(t)
	if r := rec.Result; !r.NotPlayed || rec.Loaded != nil || !strings.Contains(r.Ended, "nothing is played: n3 leads "+bucket+", not n2") {
		t.Fatalf("the lead moved before the first message: ended with %q, played nothing: %v; want no play", r.Ended, r.NotPlayed)
	}
}

func TestARunPlaysNothingOnceAServerRestarted(t *testing.T) {
	t.Parallel()
	p := newPlay(t, 2)
	var replicaRuns atomic.Bool
	p.before = func(context.Context, fanouttest.ReplicaConfig) error {
		replicaRuns.Store(true)
		return nil
	}
	p.looking = func(monitor string) error {
		if !replicaRuns.Swap(false) {
			return nil
		}
		return p.restart(testnats.Context(t), t, 2, monitor)
	}
	rec := p.run(t)
	if r := rec.Result; !r.NotPlayed || rec.Loaded != nil || !strings.Contains(r.Ended, "nothing is played: a server restarted since the run began: n3 at ") {
		t.Fatalf("a server restarted before the first message: ended with %q, played nothing: %v; want no play", r.Ended, r.NotPlayed)
	}
}

func TestARunPlaysNothingOnceTheClocksAreTooFarApart(t *testing.T) {
	t.Parallel()
	p := newPlay(t)
	p.before = func(context.Context, fanouttest.ReplicaConfig) error {
		p.ahead.Store(int64(2 * p.cfg.Steady.Clocks))
		return nil
	}
	rec := p.run(t)
	_, apart, told := strings.Cut(rec.Result.Ended, "nothing is played: the machines' clocks can differ by ")
	apart, limit, _ := strings.Cut(apart, " ms, over ")
	differ, err := strconv.ParseFloat(apart, 64)
	if r := rec.Result; !r.NotPlayed || rec.Loaded != nil || !told || err != nil || differ < 2000 || !strings.HasPrefix(limit, p.cfg.Steady.Clocks.String()) {
		t.Fatalf("the clocks moved apart before the first message: ended with %q, played nothing: %v; want no play, over the run's own limit of %s", r.Ended, r.NotPlayed, p.cfg.Steady.Clocks)
	}
}
