package fanouttest

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/testexec"
)

func standIn(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "nats-server")
	if err := testexec.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func rigOf(t *testing.T, server string, dirs ...string) *Rig {
	t.Helper()
	cfg := RigConfig{Word: "the word"}
	for _, dir := range dirs {
		member := NewMember(MemberConfig{Server: server, Host: "127.0.0.1", Word: cfg.Word, Dir: dir, Node: "node of " + filepath.Base(dir)})
		host := httptest.NewServer(member)
		t.Cleanup(host.Close)
		cfg.Members = append(cfg.Members, strings.TrimPrefix(host.URL, "http://"))
	}
	r, err := OpenRig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Stop() })
	return r
}

func threeDirs(t *testing.T) []string {
	root := t.TempDir()
	return []string{filepath.Join(root, "a"), filepath.Join(root, "b"), filepath.Join(root, "c")}
}

func startAll(t *testing.T, r *Rig) {
	t.Helper()
	ports := make([]memberPorts, members)
	if err := r.askEach(t.Context(), askPorts, memberAsk{}, func(i int) any { return &ports[i] }); err != nil {
		t.Fatal(err)
	}
	if err := r.askEach(t.Context(), askStart, memberAsk{Cluster: "c", Routes: []string{ports[0].Cluster}, MaxFileStore: 1 << 20}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestEachStartGetsANewServerOnAnEmptyStore(t *testing.T) {
	dirs := threeDirs(t)
	r := rigOf(t, standIn(t, `echo "started with $2"; mkdir -p "$(dirname "$2")/store/jetstream"; exec sleep 60`), dirs...)
	for start := 1; start <= 2; start++ {
		startAll(t, r)
		name := []string{"", "start1", "start2"}[start]
		dir := filepath.Join(dirs[1], name)
		waiting, stop := context.WithTimeout(t.Context(), 10*time.Second)
		for _, own := range dirs {
			for !exists(filepath.Join(own, name, "store", "jetstream")) {
				select {
				case <-time.After(10 * time.Millisecond):
				case <-waiting.Done():
					t.Fatalf("start %d has no store of its own in %s", start, filepath.Join(own, name))
				}
			}
		}
		stop()
		logs, err := r.Logs(t.Context())
		if err != nil || logs[1] != "started with "+filepath.Join(dir, "nats.conf")+"\n" {
			t.Fatalf("the logs of start %d: %q, %v; want that of its own server alone", start, logs, err)
		}
		if ended, err := r.Ended(t.Context()); err != nil || len(ended) != 0 {
			t.Fatalf("the servers of start %d ended: %v, %v", start, ended, err)
		}
		own, err := AllowedCores("/proc/self/status")
		if err != nil {
			t.Fatal(err)
		}
		if cores, err := r.Cores(t.Context()); err != nil || cores[2] != own {
			t.Fatalf("the servers' cores: %q, %v; want this process's own %q for each", cores, err, own)
		}
	}
	conf, err := os.ReadFile(filepath.Join(dirs[2], "start2", "nats.conf"))
	if err != nil || !strings.Contains(string(conf), `server_name: "n3"`) || !strings.Contains(string(conf), `name: "c"`) {
		t.Fatalf("the third server's configuration: %s, %v; want its name and the run's cluster", conf, err)
	}
	if err := os.Mkdir(filepath.Join(dirs[0], "start3"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := r.askEach(t.Context(), askPorts, memberAsk{}, func(int) any { return &memberPorts{} }); err == nil || !strings.Contains(err.Error(), "empty store") {
		t.Fatalf("a start on a store that is there already: %v, want an error", err)
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestAServerThatEndsByItselfIsNamedWithItsLog(t *testing.T) {
	r := rigOf(t, standIn(t, `case "$2" in */b/*) echo "no room"; exit 3;; esac; exec sleep 60`), threeDirs(t)...)
	startAll(t, r)
	waiting, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	var ended []string
	for len(ended) == 0 {
		var err error
		if ended, err = r.Ended(waiting); err != nil {
			t.Fatal(err)
		}
	}
	if len(ended) != 1 || ended[0] != "n2: exit status 3" {
		t.Fatalf("the servers that ended: %q, want n2 with its exit status", ended)
	}
	if err := r.awaitReady(waiting); err == nil || !strings.Contains(err.Error(), "n2") || !strings.Contains(err.Error(), "no room") {
		t.Fatalf("a rig whose second server ended: %v, want an error with its name and its log", err)
	}
}

func TestAServerThatEndsDuringItsWatchIsStillNamedWithItsLog(t *testing.T) {
	r := rigOf(t, standIn(t, `case "$2" in */b/*) sleep 1.5; echo "no room"; exit 3;; esac; exec sleep 60`), threeDirs(t)...)
	startAll(t, r)
	stopUse, err := r.WatchUse(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(4 * time.Second)
	uses, err := stopUse()
	if err == nil || !strings.Contains(err.Error(), "n2") || len(uses) != 4 || uses[1].Process.Seconds == 0 || uses[3].Process.Seconds == 0 {
		t.Fatalf("the watch of a server that ended: %+v, %v; want an error that names n2, and what the others took", uses, err)
	}
	if ended, err := r.Ended(t.Context()); err != nil || len(ended) != 1 || ended[0] != "n2: exit status 3" {
		t.Fatalf("the servers that ended: %q, %v; want n2 with its exit status", ended, err)
	}
	if logs, err := r.Logs(t.Context()); err != nil || !strings.Contains(logs[1], "no room") {
		t.Fatalf("the servers' logs: %q, %v; want n2's last words", logs, err)
	}
}

func TestAServerThatEndsWhileItIsAskedForIsNamedAsEnded(t *testing.T) {
	cmd := exec.Command(standIn(t, "exit 3"))
	server := &memberServer{cmd: cmd, err: cmd.Run(), exited: make(chan struct{})}
	time.AfterFunc(50*time.Millisecond, func() { close(server.exited) })
	m := NewMember(MemberConfig{Dir: t.TempDir()})
	m.server = server
	if state, err := m.state(); err != nil || state.Ended != "exit status 3" {
		t.Fatalf("a server that is gone before its end is known: %+v, %v; want its exit status", state, err)
	}
}

func TestAServerThatLostAPortIsStartedOnceMore(t *testing.T) {
	r := rigOf(t, standIn(t, `echo "listen: address already in use"; exit 1`), threeDirs(t)...)
	startAll(t, r)
	waiting, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	if err := r.awaitReady(waiting); !errors.Is(err, errAddressInUse) {
		t.Fatalf("a server that found its port taken: %v, want that said for another start", err)
	}
}

func TestAMemberAnswersOnlyToItsWord(t *testing.T) {
	member := NewMember(MemberConfig{Server: standIn(t, ""), Host: "127.0.0.1", Word: "right", Dir: t.TempDir()})
	host := httptest.NewServer(member)
	defer host.Close()
	at := strings.TrimPrefix(host.URL, "http://")
	for _, word := range []string{"", "wrong"} {
		if _, err := OpenRig(t.Context(), RigConfig{Members: []string{at, at, at}, Word: word}); err == nil || !strings.Contains(err.Error(), "word") {
			t.Errorf("a rig with the word %q: %v, want it refused", word, err)
		}
	}
	if r, err := OpenRig(t.Context(), RigConfig{Members: []string{at, at, at}, Word: "right"}); err != nil || r.Apart() || r.About[0].Program.SHA256 == "" {
		t.Errorf("a rig with the right word: %v, want each member's program, on this machine", err)
	}
	if _, err := OpenRig(t.Context(), RigConfig{Members: []string{at, at}, Word: "right"}); err == nil {
		t.Error("a rig of two members was taken")
	}
}

func TestAMemberEndsOnceNobodyAsksIt(t *testing.T) {
	dir := t.TempDir()
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	at := free.Addr().String()
	if err := free.Close(); err != nil {
		t.Fatal(err)
	}
	alive := filepath.Join(dir, "alive")
	server := standIn(t, `trap 'rm "`+alive+`"; exit 0' TERM; touch "`+alive+`"; while :; do sleep 0.05; done`)
	var log bytes.Buffer
	ended := make(chan error, 1)
	const idle = 700 * time.Millisecond
	go func() {
		ended <- ServeMember(t.Context(), at, MemberConfig{Server: server, Host: "127.0.0.1", Word: "w", Dir: filepath.Join(dir, "m")}, idle, &log)
	}()
	r := &Rig{hosts: []string{at}, word: "w", client: &http.Client{}}
	for r.ask(t.Context(), 0, askPorts, memberAsk{Name: "n1"}, &memberPorts{}) != nil {
		time.Sleep(10 * time.Millisecond)
	}
	if err := r.ask(t.Context(), 0, askStart, memberAsk{Cluster: "c"}, nil); err != nil {
		t.Fatal(err)
	}
	for asked := time.Now(); time.Since(asked) < 2*idle || !exists(alive); time.Sleep(idle / 10) {
		if err := r.ask(t.Context(), 0, askState, memberAsk{}, &memberState{}); err != nil {
			t.Fatalf("the member ended while it was asked: %v", err)
		}
	}
	select {
	case err := <-ended:
		if err != nil || exists(alive) || !strings.Contains(log.String(), "nobody asked") {
			t.Fatalf("a member that nobody asks: %v, its server still runs %v, log %q; want both ended", err, exists(alive), log.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("a member that nobody asks did not end")
	}
}

func TestARigWatchesEachServerAndItsDisk(t *testing.T) {
	r := rigOf(t, standIn(t, `exec sleep 60`), threeDirs(t)...)
	startAll(t, r)
	stopUse, err := r.WatchUse(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ctx, end := context.WithCancel(t.Context())
	stopDisks, err := r.WatchDisks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.WatchDisks(t.Context()); err == nil || !strings.Contains(err.Error(), "watched already") {
		t.Fatalf("a second watch of the disks: %v, want it refused", err)
	}
	time.Sleep(1200 * time.Millisecond)
	end()
	disks, err := stopDisks()
	if err != nil || len(disks) != 3 || len(disks[2].Syncs) < 2 || disks[2].Disk == "" {
		t.Fatalf("the disks of a run that was stopped: %+v, %v; want the timed writes on each", disks, err)
	}
	uses, err := stopUse()
	if err != nil || len(uses) != 4 || uses[0].Process.Process != "loader" || uses[3].Process.Process != "n3" || uses[3].Process.PeakResidentBytes == 0 || len(uses[3].Machine.Marks) < 2 {
		t.Fatalf("what the servers took: %+v, %v; want the loader and three servers", uses, err)
	}
	if left, err := filepath.Glob(filepath.Join(disks[0].Dir, "sync-probe*")); err != nil || len(left) != 0 {
		t.Fatalf("the timed writes left %v, %v", left, err)
	}
}

func TestARunWaitsUntilTheServersMachinesAreSteady(t *testing.T) {
	r := rigOf(t, standIn(t, ""), t.TempDir(), t.TempDir(), t.TempDir())
	want := Steady{P99: time.Minute, PerSecond: 100, Clocks: time.Minute, Window: time.Second, Within: 10 * time.Second}
	windows, err := oneSet(r).AwaitSteady(t.Context(), want)
	if err != nil || len(windows) != 1 || windows[0].Disks[2].Syncs < 10 || windows[0].ClocksApart != 0 {
		t.Errorf("disks that are fast enough: %+v, %v; want one window of timed writes", windows, err)
	}
	slow := want
	slow.P99, slow.Window, slow.Within = time.Nanosecond, 100*time.Millisecond, 2*time.Second
	if windows, err := oneSet(r).AwaitSteady(t.Context(), slow); err == nil || !strings.Contains(err.Error(), "not steady") || len(windows) < 2 || len(windows) > 20 {
		t.Errorf("disks that are too slow: %+v, %v; want 2 to 20 windows and an error", windows, err)
	}
	half := slow
	half.P99, half.Median, half.Within = time.Minute, time.Nanosecond, 300*time.Millisecond
	if windows, err := oneSet(r).AwaitSteady(t.Context(), half); err == nil || !strings.Contains(err.Error(), "its median at most 1ns") || len(windows) == 0 {
		t.Errorf("disks of which half the writes are too slow: %+v, %v; want an error that names their own limit", windows, err)
	}
	r.Here = "another machine"
	apart := slow
	apart.P99, apart.Clocks = time.Minute, time.Nanosecond
	if windows, err := oneSet(r).AwaitSteady(t.Context(), apart); err == nil || len(windows) < 2 || len(windows) > 20 || windows[1].ClocksApart <= 0 {
		t.Errorf("clocks that are too far apart: %+v, %v; want 2 to 20 windows and an error", windows, err)
	}
	for _, wrong := range []Steady{{}, {P99: time.Second, PerSecond: 301, Clocks: time.Second, Window: time.Second, Within: time.Minute}, {P99: time.Second, PerSecond: 300, Clocks: time.Second, Window: time.Minute, Within: time.Second}} {
		if _, err := wrong.Writers(); err == nil {
			t.Errorf("%+v was taken as something to wait for", wrong)
		}
	}
}

func TestTheClocksAreReadAgainstThisMachines(t *testing.T) {
	r := rigOf(t, standIn(t, ""), t.TempDir(), t.TempDir(), t.TempDir())
	stop, err := oneSet(r).WatchClocks(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	readings, err := stop()
	if err != nil || len(readings) != 2 || len(readings[1].Ahead) != 3 {
		t.Fatalf("the readings: %+v, %v; want one before and one after, of each server's machine", readings, err)
	}
	if apart := ClocksApart(readings); apart <= 0 || apart > time.Second {
		t.Fatalf("one machine's clock against itself: %s apart, want no more than the answers took", apart)
	}
	for _, c := range []struct {
		name     string
		readings []ClockReading
		want     time.Duration
	}{
		{"one ahead and one behind", []ClockReading{{Ahead: []float64{0.010, -0.020, 0}, Unknown: []float64{0.001, 0.002, 0}}}, 33 * time.Millisecond},
		{"all ahead of this machine", []ClockReading{{Ahead: []float64{0.010, 0.020, 0.030}, Unknown: []float64{0, 0, 0}}}, 30 * time.Millisecond},
		{"far apart in one reading of two", []ClockReading{{Ahead: []float64{0}, Unknown: []float64{0.001}}, {Ahead: []float64{0.05}, Unknown: []float64{0}}}, 50 * time.Millisecond},
		{"no reading", nil, 0},
	} {
		if got := ClocksApart(c.readings); (got - c.want).Abs() > time.Microsecond {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}
