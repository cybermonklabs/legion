package pace

import (
	"archive/tar"
	"bufio"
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

// MailboxMaxBytes caps the rig's ENVOY_MAILBOXES, which discards its oldest copies beyond it: above a
// filling and a load, and above a whole day's copies.
const MailboxMaxBytes = 32 << 30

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
	// Repeated says that an earlier run of the window ended as OnceMore, and Control that this is the control run.
	Repeated, Control bool
	// Ends is the latest end of the run, or zero for none. No load and no replica starts later than
	// leaves each its whole time.
	Ends time.Time
	// Lead is the server, n1 to n3, that gets the lead of the log, the mailboxes and fan-out's bucket before
	// anything is written, or empty where the leads stay where the servers put them.
	Lead string
	// Standing bounds the replica's start: its take of the slices, of the rows and of the lists in force.
	Standing time.Duration
	// Mailboxes names what the stores hold before the load: EmptyMailboxes, or FilledMailboxes with Fill, which
	// a run writes once the log holds the lists in force and before the replica starts.
	Mailboxes string
	Fill      *fanouttest.FillConfig
}

// EmptyMailboxes start a run with no copy stored, so no write of the run reads an older block.
const EmptyMailboxes = "empty"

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

// StandingWithin is the Standing of a replica that starts on empty stores.
const StandingWithin = 2 * time.Minute

// GiveUp is how long the arrangement's replica may run, whose start may take standing.
func GiveUp(a fanouttest.Arrangement, standing time.Duration) time.Duration {
	switch {
	case a.Paced:
		return standing + a.Lead + a.Span + fanouttest.LostAfter
	case a.Bars == fanouttest.RateBars:
		return standing + fanouttest.DayWithin
	}
	return fanouttest.LostAfter
}

// playClocks is how far the clocks of two machines can differ at the start of a play.
const playClocks = 20 * time.Millisecond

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
	if want := map[bool]string{true: EmptyMailboxes, false: FilledMailboxes}[cfg.Fill == nil]; cfg.Mailboxes != want {
		return fmt.Errorf("no way to start the mailboxes is called %q: want %s", cfg.Mailboxes, want)
	}
	if cfg.Fill != nil && !cfg.Arrangement.Paced {
		return fmt.Errorf("%s does not keep the day's pace, so it starts on empty mailboxes", cfg.Arrangement.Name)
	}
	r := &rec.Result
	r.Arrangement, r.QuietOpen, r.Servers.Mailboxes, r.Repeated, r.Control = cfg.Arrangement, max(cfg.QuietOpen, 1), cfg.Mailboxes, cfg.Repeated, cfg.Control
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
	var filling *fanouttest.Filling
	if cfg.Fill != nil {
		if filling, err = planFilling(cfg, w); err != nil {
			return fmt.Errorf("plan the filling: %w", err)
		}
		r.Filling = filling.Record()
	}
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
	if cfg.Fill != nil {
		takes += fillWithin
	}
	if err := cfg.requireTime("the load and the run", takes); err != nil {
		return err
	}
	r.From, r.End = w.From, w.To
	r.Limits.Procs = map[string]fanouttest.Procs{"loader": {GOMAXPROCS: runtime.GOMAXPROCS(0), Visible: runtime.NumCPU()}}
	r.Limits.Cores = map[string]string{}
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
	for {
		err := play(ctx, cfg, giveUp, start, rec, rig, filling)
		if !errors.Is(err, fanouttest.ErrVoid) || len(r.Filling.Void) == voidFillings {
			return err
		}
		if err := errors.Join(cfg.requireTime("another filling", takes), fanouttest.DeleteStores(ctx, rig.URLs)); err != nil {
			return err
		}
		void := r.Filling.Void
		r.Filling = filling.Record()
		r.Filling.Void = void
	}
}

// play makes the stores, fills them where the run starts on filled ones, and runs the replica over the load.
func play(ctx context.Context, cfg Config, giveUp time.Duration, start StartReplica, rec *Record, rig *fanouttest.Rig, filling *fanouttest.Filling) (err error) {
	r, w := &rec.Result, rec.window
	making, stopMaking := context.WithTimeout(ctx, startWithin)
	defer stopMaking()
	if err := fanouttest.MakeStores(making, rig.URLs, MailboxMaxBytes); err != nil {
		return fmt.Errorf("make the rig's stores: %w", err)
	}
	r.Servers.Leads = &LeadRecord{Server: cfg.Lead}
	if r.Servers.Leads.Made, err = placeLeads(making, rig, cfg.Lead); err != nil {
		return err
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
	replica := make(chan ran, 1)
	var wait func() (fanouttest.ReplicaRun, error)
	var stopEntries func() ([]fanouttest.StreamEntries, error)
	var stopUse func() ([]fanouttest.PlaceUse, error)
	var filled *fanouttest.Filled
	after := context.WithoutCancel(ctx)
	running, stopReplica := context.WithCancel(after)
	defer stopReplica()
	watching, stopWatching := context.WithCancel(after)
	defer stopWatching()
	loading, stopLoading := context.WithCancel(after)
	defer stopLoading()
	unplayed := context.AfterFunc(ctx, func() {
		stopLoading()
		stopReplica()
	})
	ended := make(chan struct{})
	played := func() {
		if r.NotPlayed = false; unplayed() {
			context.AfterFunc(ctx, func() { endReplica(ctx, rig.URLs, ended, stopReplica) })
		}
	}
	var began time.Time
	begin := func(ctx context.Context) (err error) {
		if err := cfg.requireTime("the run", giveUp+readWithin); err != nil {
			return err
		}
		if filling != nil {
			if filled, err = r.fill(ctx, rig, filling); err != nil {
				return fmt.Errorf("fill the stores: %w", err)
			}
			plan.Rows = filled.Rows
		}
		if stopEntries, err = rig.WatchEntries(watching); err != nil {
			return err
		}
		if stopUse, err = rig.WatchUse(ctx); err != nil {
			return err
		}
		now := time.Now()
		if plan.Known = w.Known(now); filling != nil {
			filling.Known(plan.Known, now, w.From.Add(-w.Arrangement.From), w.Start)
		}
		if wait, err = start(running, plan); err != nil {
			return err
		}
		began = now
		go func() {
			run, err := wait()
			close(ended)
			stopLoading()
			replica <- ran{run, err}
		}()
		return nil
	}
	atWindow := func() {}
	var load fanouttest.LoadConfig
	if cfg.Arrangement.Paced {
		load.Standing = func(loading context.Context, last uint64) error {
			if err := begin(ctx); err != nil {
				return err
			}
			waiting, stop := context.WithTimeout(loading, cfg.Standing)
			defer stop()
			if err := fanouttest.AwaitPlaces(waiting, rig.URLs, last); err != nil {
				return err
			}
			if filled != nil {
				if err := r.awaitCold(loading, rig, filled); err != nil {
					return err
				}
			} else if err := fanouttest.RequireNoCopies(loading, rig.URLs); err != nil {
				return fmt.Errorf("nothing is played: %w", err)
			}
			if err := r.Servers.awaitPlay(loading, rig, cfg); err != nil {
				return err
			}
			played()
			atWindow = r.readAtWindow(ctx, rig, filled)
			return nil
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
		if err := fanouttest.RequireNoCopies(ctx, rig.URLs); err != nil {
			return fmt.Errorf("nothing is played: %w", err)
		}
		if err := r.Servers.awaitPlay(ctx, rig, cfg); err != nil {
			return err
		}
		r.Servers.Leads.Window = r.Servers.Leads.Play
		if err := begin(ctx); err != nil {
			return err
		}
		played()
	}
	if loadErr != nil && loading.Err() == nil {
		stopReplica()
	}
	end := <-replica
	endedAt := time.Now()
	reading, stopReading := context.WithTimeout(after, readWithin)
	defer stopReading()
	r.Servers.Leads.End = readLeads(reading, rig)
	atWindow()
	r.readAfter(reading, rig)
	r.Run = end.run
	r.noteStop(ctx, began, endedAt, plan, end.err, loadErr)
	if r.Run.Stopped != "" && cfg.Arrangement.Paced {
		from := r.Run.TimesFrom + uint64(len(r.Run.LogTimes))
		times, err := fanouttest.ReadLogTimes(reading, rig.URLs, from, plan.LogLast)
		for _, at := range times {
			r.Run.LogTimes = append(r.Run.LogTimes, at-r.Run.Started.UnixNano())
		}
		rec.LogRead = err == nil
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
	if err := r.Servers.readStarts(reading, rig); err != nil {
		return err
	}
	rec.Loaded, rec.Known = loaded, plan.Known
	filledTo := uint64(0)
	if filled != nil {
		filledTo = filled.LastCopy
	}
	rec.Stored, err = fanouttest.ReadCopies(reading, rig.URLs, filledTo)
	rec.Read = err == nil
	return err
}

// placeLeads gives server the three leads, if one is named, and says who has them.
func placeLeads(ctx context.Context, rig *fanouttest.Rig, server string) (fanouttest.Leads, error) {
	if server == "" {
		return rig.ReadLeads(ctx)
	}
	return rig.MoveLeads(ctx, server)
}

// awaitPlay says who leads the rig's streams before the first message, and is an error where no message may
// be played.
func (s *Servers) awaitPlay(ctx context.Context, rig *fanouttest.Rig, cfg Config) error {
	apart := time.Duration(0)
	if rig.Apart() {
		apart = playClocks
	}
	leads, err := rig.Ready(ctx, cfg.Lead, apart, s.Starts)
	s.Leads.Play = &leads
	if err != nil {
		return fmt.Errorf("nothing is played: %w", err)
	}
	return nil
}

// leadsWithin is how long the run asks who leads the streams of servers of which one does not answer.
const leadsWithin = 10 * time.Second

func readLeads(ctx context.Context, rig *fanouttest.Rig) *fanouttest.Leads {
	reading, stop := context.WithTimeout(ctx, leadsWithin)
	defer stop()
	for {
		leads, err := rig.ReadLeads(reading)
		if err == nil {
			return &leads
		}
		select {
		case <-time.After(100 * time.Millisecond):
		case <-reading.Done():
			return nil
		}
	}
}

// readAtWindow reads at the window's start who leads the streams and what the machines hold of filled stores
// in memory. The function it gives ends the wait for that and returns once the record holds what was read.
func (r *Result) readAtWindow(ctx context.Context, rig *fanouttest.Rig, filled *fanouttest.Filled) (end func()) {
	waiting, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-time.After(r.Arrangement.Lead):
		case <-waiting.Done():
			return
		}
		if filled != nil {
			if reading, err := rig.ReadCache(ctx, r.Filling.Config.Newest, filled); err == nil {
				r.Filling.Window = &reading
			}
		}
		r.Servers.Leads.Window = readLeads(ctx, rig)
	}()
	return func() {
		stop()
		<-done
	}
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

// readStarts asks each server once more when it started, unless one ended by itself.
func (s *Servers) readStarts(ctx context.Context, rig *fanouttest.Rig) error {
	ended, err := rig.Ended(ctx)
	if err != nil || len(ended) > 0 {
		return err
	}
	s.Restarted, err = rig.Restarted(ctx, s.Starts)
	s.StartsRead = err == nil
	return err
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
