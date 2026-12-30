package pace

import (
	"archive/tar"
	"bufio"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// MailboxMaxBytes caps the rig's ENVOY_MAILBOXES, which discards its oldest copies beyond it, so a
// whole day's copies fit the run's disk.
const MailboxMaxBytes = 16 << 30

// Config is one run of the measurement.
type Config struct {
	Arrangement fanouttest.Arrangement
	// Members are the addresses of the three `pace server` that run the servers, each beside its own, and
	// Word is what they want to hear. Without them this process runs the servers, from the nats-server
	// binary Server and with their files in Dir. Archive is then the release archive that Server was
	// unpacked from, or empty.
	Members              []string
	Word                 string
	Server, Archive, Dir string
	// Commit is the start of the source commit that each server must report, or empty.
	Commit string
	// Replay is the staged day, and Out takes the run's records.
	Replay, Out string
	// Steady is what the servers' machines must show before the servers start, or its zero value for nothing.
	Steady    fanouttest.Steady
	QuietOpen int
	// Repeated says that an earlier run of the window ended as OnceMore.
	Repeated bool
	// Ends is the latest end of the run, or zero for none. No load and no replica starts later than
	// leaves each its whole time.
	Ends time.Time
	// Mailboxes names what the stores hold before the load: EmptyMailboxes, or what Fill puts there.
	Mailboxes string
	// Fill fills the stores once the log holds the lists in force and before the replica starts, or is nil.
	Fill func(ctx context.Context, rig *fanouttest.Rig, w *fanouttest.Window, servers *Servers) (Filled, error)
}

// EmptyMailboxes start a run with no copy stored, so no write of the run reads an older block.
const EmptyMailboxes = "empty"

// Filled is what the stores hold after a Fill: the rows that stand, and the number of the newest entry of
// ENVOY_MAILBOXES, past which each is the run's.
type Filled struct {
	Rows     map[string]fanouttest.StandingRow
	LastCopy uint64
}

// Arrange is the load called name as a run asks for it: with its copies to quiet sessions judged or not,
// and cut to a short play where short is above 0.
func Arrange(name string, judgeQuiet bool, short time.Duration) (fanouttest.Arrangement, error) {
	a, err := fanouttest.ArrangementOf(name)
	if err != nil {
		return a, err
	}
	if short < 0 || short > 0 && name == fanouttest.Smoke {
		return a, fmt.Errorf("a short play of %s of %s: want a time above 0 of a measured load", short, name)
	}
	if a.JudgeQuiet = judgeQuiet; short > 0 {
		a = a.Cut(short)
	}
	return a, nil
}

// StartReplica starts the replica that plan describes. The function it gives waits for the replica's
// end and gives what it did.
type StartReplica func(ctx context.Context, plan fanouttest.ReplicaConfig) (wait func() (fanouttest.ReplicaRun, error), err error)

// standingWithin bounds the replica's start: its take of the slices and of the lists in force.
const standingWithin = 2 * time.Minute

// GiveUp is how long the arrangement's replica may run.
func GiveUp(a fanouttest.Arrangement) time.Duration {
	switch {
	case a.Paced:
		return standingWithin + a.Lead + a.Span + fanouttest.LostAfter
	case a.Bars == fanouttest.RateBars:
		return standingWithin + fanouttest.DayWithin
	}
	return fanouttest.LostAfter
}

// readWithin is far above the time that reading the whole day's copies from their mailboxes takes,
// loadWithin above that of its load, and startWithin above that of a rig and its stores, whose servers
// can leave a request to make a stream without an answer.
const (
	startWithin = 2 * time.Minute
	readWithin  = 5 * time.Minute
	loadWithin  = 30 * time.Minute
)

func (cfg Config) requireTime(what string, takes time.Duration) error {
	if left := time.Until(cfg.Ends); !cfg.Ends.IsZero() && left < takes {
		return fmt.Errorf("%s of %s may take %s, and the run ends in %s: not started", what, cfg.Arrangement.Name, takes, left.Round(time.Second))
	}
	return nil
}

// Measure starts the rig of three server processes, makes its stores, loads the arrangement's window
// and runs the replica: over the whole load at once, or from before the first message of a window that
// keeps the day's pace. It records what the run did and what its stores hold, and judges nothing.
func Measure(ctx context.Context, cfg Config, giveUp time.Duration, start StartReplica, rec *Record) {
	if err := measure(ctx, cfg, giveUp, start, rec); err != nil {
		rec.Result.Ended = err.Error()
	}
}

func measure(ctx context.Context, cfg Config, giveUp time.Duration, start StartReplica, rec *Record) (err error) {
	rec.Result.NotPlayed = true
	if (cfg.Mailboxes == EmptyMailboxes) != (cfg.Fill == nil) {
		return fmt.Errorf("no way to start the mailboxes is called %q: want %s", cfg.Mailboxes, EmptyMailboxes)
	}
	r := &rec.Result
	r.Arrangement, r.QuietOpen, r.Servers.Mailboxes, r.Repeated = cfg.Arrangement, max(cfg.QuietOpen, 1), cfg.Mailboxes, cfg.Repeated
	if r.Replay, err = fanouttest.HashFile(cfg.Replay); err != nil {
		return err
	}
	at := fanouttest.RigConfig{Members: cfg.Members, Word: cfg.Word, Server: cfg.Server, Dir: cfg.Dir}
	if cfg.Archive != "" {
		if at.Archive, err = fanouttest.HashFile(cfg.Archive); err != nil {
			return err
		}
	}
	w, err := readWindow(cfg.Replay, cfg.Arrangement)
	if err != nil {
		return err
	}
	rec.window = w
	rig, err := fanouttest.OpenRig(ctx, at)
	if err != nil {
		return fmt.Errorf("meet the servers: %w", err)
	}
	defer func() { err = errors.Join(err, rig.Stop()) }()
	r.Servers.Members, r.Servers.Apart = rig.About, rig.Apart()
	if r.Servers.Steady = cfg.Steady; cfg.Steady.P99 > 0 {
		if r.Servers.Before, err = rig.AwaitSteady(ctx, cfg.Steady); err != nil {
			return err
		}
	}
	takes := giveUp + readWithin
	if !cfg.Arrangement.Paced {
		takes += loadWithin
	}
	if err := cfg.requireTime("the load and the run", takes); err != nil {
		return err
	}
	r.From, r.End = w.From, w.To
	r.Limits.Procs = map[string]fanouttest.Procs{"loader": {GOMAXPROCS: runtime.GOMAXPROCS(0), Visible: runtime.NumCPU()}}
	r.Limits.Cores = map[string]string{}
	r.NotPlayed = false
	starting, stopStarting := context.WithTimeout(ctx, startWithin)
	defer stopStarting()
	defer func() { err = errors.Join(err, r.Servers.leave(context.WithoutCancel(ctx), rig, cfg.Out)) }()
	if err := rig.Start(starting); err != nil {
		return fmt.Errorf("start the servers: %w", err)
	}
	stopDisks, err := rig.WatchDisks(ctx)
	if err != nil {
		return err
	}
	defer func() {
		var diskErr error
		r.Servers.DiskUse, diskErr = stopDisks()
		err = errors.Join(err, diskErr)
	}()
	stopClocks, err := rig.WatchClocks(ctx)
	if err != nil {
		return err
	}
	defer func() {
		var clockErr error
		r.Servers.Clocks, clockErr = stopClocks()
		err = errors.Join(err, clockErr)
	}()
	if err := r.Servers.read(starting, rig, cfg, r.Limits); err != nil {
		return err
	}
	if err := fanouttest.MakeStores(starting, rig.URLs, MailboxMaxBytes); err != nil {
		return fmt.Errorf("make the rig's stores: %w", err)
	}

	conn, err := nats.Connect(rig.URL(), nats.Name("fanout-pace loader"))
	if err != nil {
		return fmt.Errorf("connect the loader: %w", err)
	}
	defer conn.Close()
	standing, all := w.Numbers()
	first, last := w.Bounds()
	plan := fanouttest.ReplicaConfig{
		URLs: rig.URLs, Process: "fanout-pace-replica", LogFirst: 1, LogLast: all, Marks: []uint64{first, last},
		InstructionsFrom: time.Now(), GiveUp: giveUp, QuietOpen: cfg.QuietOpen,
		TimesFrom: standing + 1, Reads: cfg.Arrangement.Paced, Pause: cfg.Arrangement.Bars == fanouttest.RateBars,
	}
	type ran struct {
		run fanouttest.ReplicaRun
		err error
	}
	loading, stopLoading := context.WithCancel(ctx)
	defer stopLoading()
	replica := make(chan ran, 1)
	var wait func() (fanouttest.ReplicaRun, error)
	var stopEntries func() ([]fanouttest.StreamEntries, error)
	var stopUse func() ([]fanouttest.PlaceUse, error)
	var filled Filled
	running, stopReplica := context.WithCancel(ctx)
	defer stopReplica()
	begin := func(ctx context.Context) (err error) {
		if err := cfg.requireTime("the run", giveUp+readWithin); err != nil {
			return err
		}
		if cfg.Fill != nil {
			if filled, err = cfg.Fill(ctx, rig, w, &r.Servers); err != nil {
				return fmt.Errorf("fill the stores: %w", err)
			}
			plan.Rows = filled.Rows
		}
		if stopEntries, err = rig.WatchEntries(ctx); err != nil {
			return err
		}
		if stopUse, err = rig.WatchUse(ctx); err != nil {
			return err
		}
		plan.Known = w.Known(time.Now())
		if wait, err = start(running, plan); err != nil {
			return err
		}
		go func() {
			run, err := wait()
			stopLoading()
			replica <- ran{run, err}
		}()
		return nil
	}
	var load fanouttest.LoadConfig
	if cfg.Arrangement.Paced {
		load.Standing = func(loading context.Context, last uint64) error {
			if err := begin(ctx); err != nil {
				return err
			}
			waiting, stop := context.WithTimeout(loading, standingWithin)
			defer stop()
			return fanouttest.AwaitPlaces(waiting, rig.URLs, last)
		}
	}
	loaded, loadErr := fanouttest.Load(loading, conn, w, load)
	if loadErr != nil && (wait == nil || loaded == nil) {
		if wait != nil {
			stopReplica()
			end := <-replica
			loadErr = errors.Join(loadErr, end.err)
		}
		return fmt.Errorf("load the window: %w", loadErr)
	}
	if loadErr == nil && (loaded.FirstSeq != plan.LogFirst || loaded.LastSeq != plan.LogLast) {
		return fmt.Errorf("the load took %d to %d of the log, want %d to %d", loaded.FirstSeq, loaded.LastSeq, plan.LogFirst, plan.LogLast)
	}
	r.Load = Load{Messages: loaded.Messages * int64(cfg.Arrangement.Sets), LeadMessages: w.LeadMessages * int64(cfg.Arrangement.Sets), Lists: loaded.Lists, Grown: loaded.Grown,
		FirstSeq: loaded.FirstSeq, LastSeq: loaded.LastSeq, Seconds: loaded.Seconds, Refused: loaded.Refused, Repeated: loaded.Repeated}
	if errors.Is(loadErr, fanouttest.ErrAnswer) {
		r.Load.Failed = loadErr.Error()
	}
	if !cfg.Arrangement.Paced {
		if err := begin(ctx); err != nil {
			return err
		}
	}
	if loadErr != nil && loading.Err() == nil {
		stopReplica()
	}
	end := <-replica
	ended := time.Now()
	r.Run = end.run
	if stopped := cmp.Or(errorText(end.err), errorText(loadErr)); r.Run.Stopped == "" && stopped != "" {
		r.Run.Stopped, r.Run.StoppedOutside = stopped, ended
	}
	for slice := len(r.Run.Slices); slice < native.FanoutSlices; slice++ {
		r.Run.Slices = append(r.Run.Slices, fanouttest.SliceRun{Slice: slice})
	}
	if cfg.Arrangement.Paced && r.Run.Stopped == "" {
		pastWindow := loaded.Began.Add(cfg.Arrangement.Lead + cfg.Arrangement.Span + fanouttest.WatchedPast)
		select {
		case <-time.After(time.Until(pastWindow)):
		case <-ctx.Done():
		}
	}
	if r.Servers.Entries, err = stopEntries(); err != nil {
		return err
	}
	if r.Servers.Use, err = stopUse(); err != nil {
		return err
	}
	if err := r.Servers.readStarts(ctx, rig); err != nil {
		return err
	}
	rec.Loaded, rec.Known = loaded, plan.Known
	rec.Stored, err = fanouttest.ReadCopies(ctx, rig.URLs, filled.LastCopy)
	rec.Read = err == nil
	return err
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (s *Servers) read(ctx context.Context, rig *fanouttest.Rig, cfg Config, limits Limits) error {
	cores, err := rig.Cores(ctx)
	if err != nil {
		return fmt.Errorf("read the servers' cores: %w", err)
	}
	for i, monitor := range rig.Monitors {
		about, err := readServer(ctx, monitor)
		if err != nil {
			return err
		}
		if !strings.HasPrefix(about.GitCommit, cfg.Commit) {
			return fmt.Errorf("the server reports the commit %q, want %s", about.GitCommit, cfg.Commit)
		}
		s.Versions = append(s.Versions, fmt.Sprintf("nats-server v%s, git commit %s", about.Version, about.GitCommit))
		s.Starts = append(s.Starts, about.Start)
		name := fmt.Sprintf("nats n%d", i+1)
		if about.GOMAXPROCS == 0 || about.Cores == 0 {
			return fmt.Errorf("%s does not report its GOMAXPROCS and its cores", name)
		}
		limits.Procs[name], limits.Cores[name] = fanouttest.Procs{GOMAXPROCS: about.GOMAXPROCS, Visible: about.Cores}, cores[i]
	}
	s.SyncAlways = true
	if cfg.Arrangement.Name == fanouttest.Smoke {
		return nil
	}
	s.Wait, err = rig.RequireLeaderWait(ctx)
	return err
}

// readStarts asks each server that still runs once more when it started. A server that restarted reads the
// old block of each quiet session again before its next copy.
func (s *Servers) readStarts(ctx context.Context, rig *fanouttest.Rig) error {
	ended, err := rig.Ended(ctx)
	if err != nil || len(ended) > 0 {
		return err
	}
	for i, monitor := range rig.Monitors {
		about, err := readServer(ctx, monitor)
		if err != nil {
			return err
		}
		if !about.Start.Equal(s.Starts[i]) {
			s.Restarted = append(s.Restarted, fmt.Sprintf("n%d at %s", i+1, about.Start.Format(time.RFC3339Nano)))
		}
	}
	s.StartsRead = true
	return nil
}

// leave keeps the servers' logs in out, and notes which servers ended by themselves.
func (s *Servers) leave(ctx context.Context, rig *fanouttest.Rig, out string) error {
	var errs [2]error
	var logs []string
	s.Ended, errs[0] = rig.Ended(ctx)
	logs, errs[1] = rig.Logs(ctx)
	err := errors.Join(errs[:]...)
	for i, log := range logs {
		err = errors.Join(err, os.WriteFile(filepath.Join(out, fmt.Sprintf("nats-n%d.log", i+1)), []byte(log), 0o644))
	}
	return err
}

type serverAbout struct {
	Version    string    `json:"version"`
	GitCommit  string    `json:"git_commit"`
	Start      time.Time `json:"start"`
	Cores      int       `json:"cores"`
	GOMAXPROCS int       `json:"gomaxprocs"`
}

func readServer(ctx context.Context, monitor string) (serverAbout, error) {
	var about serverAbout
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, monitor+"/varz", nil)
	if err != nil {
		return about, err
	}
	response, err := client.Do(request)
	if err != nil {
		return about, fmt.Errorf("read what the rig's server reports of itself: %w", err)
	}
	defer response.Body.Close()
	if err := json.NewDecoder(response.Body).Decode(&about); err != nil {
		return about, fmt.Errorf("decode the rig's /varz: %w", err)
	}
	return about, nil
}

func readWindow(path string, a fanouttest.Arrangement) (*fanouttest.Window, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open the staged day: %w", err)
	}
	w, err := fanouttest.ReadWindow(bufio.NewReaderSize(file, 1<<20), a)
	if err := errors.Join(err, file.Close()); err != nil {
		return nil, fmt.Errorf("read the window of the staged day: %w", err)
	}
	return w, nil
}

// UnpackServer writes the nats-server binary of a release's tar.gz archive into dir and gives its path. It
// refuses an archive of another sha256 than want, where want is not empty.
func UnpackServer(archive, want, dir string) (string, error) {
	if want != "" {
		if is, err := fanouttest.HashFile(archive); err != nil {
			return "", err
		} else if is.SHA256 != want {
			return "", fmt.Errorf("the server's archive %s has the sha256 %s, want %s", archive, is.SHA256, want)
		}
	}
	file, err := os.Open(archive)
	if err != nil {
		return "", err
	}
	defer file.Close()
	unpacked, err := gzip.NewReader(file)
	if err != nil {
		return "", fmt.Errorf("unpack %s: %w", archive, err)
	}
	for entries := tar.NewReader(unpacked); ; {
		entry, err := entries.Next()
		if err != nil {
			return "", fmt.Errorf("find nats-server in %s: %w", archive, err)
		}
		if entry.Typeflag != tar.TypeReg || filepath.Base(entry.Name) != "nats-server" {
			continue
		}
		path := filepath.Join(dir, "nats-server")
		server, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
		if err != nil {
			return "", err
		}
		_, err = io.Copy(server, entries)
		return path, errors.Join(err, server.Close())
	}
}
