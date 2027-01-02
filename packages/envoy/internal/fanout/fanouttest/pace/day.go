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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// MailboxMaxBytes caps the rig's ENVOY_MAILBOXES, which discards its oldest copies beyond it: above a
// filling and a load, and above a whole day's copies.
const MailboxMaxBytes = 32 << 30

// Config is one run of the measurement. Log are the log's own servers, if it has some, and the other servers
// are then those of the mailboxes and of fan-out's bucket, whose lead Lead names. Each Commit is the start of
// the source commit that the servers of a set must report. Lacks are what those servers' build may be without,
// StoreLimit is how many bytes each of them may store, or 0 for the rig's own limit, and Slow is which of them
// are slowed once their stores are filled.
type Config struct {
	Arrangement          fanouttest.Arrangement
	Members              []string
	Word                 string
	Server, Archive, Dir string
	Commit               string
	Log                  *fanouttest.RigConfig
	LogCommit            string
	Replay, Out          string
	Steady               fanouttest.Steady
	QuietOpen            int
	Repeated, Control    bool
	Ends                 time.Time
	Lead                 string
	Lacks                Lacks
	StoreLimit           int64
	Slow                 Slowed
	Standing             time.Duration
	Mailboxes            string
	Fill                 *fanouttest.FillConfig
}

// BeganFile is the file in a run's directory that holds, as soon as the play begins, the time at which it did. A
// record whose day is already in the log has the time at which that load began.
const BeganFile = "began.txt"

func tellsBegan(out string, failed *error) func(at time.Time) {
	return func(at time.Time) {
		*failed = os.WriteFile(filepath.Join(out, BeganFile), []byte(at.Format(time.RFC3339Nano)+"\n"), 0o644)
	}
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
	if a.JudgeQuiet = a.JudgeQuiet || judgeQuiet; short > 0 {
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

type servedSet struct {
	*Servers
	rig    *fanouttest.Rig
	commit string
}

func (r *Result) served(sets *fanouttest.Sets, cfg Config) []servedSet {
	r.Servers.Lacks = cfg.Lacks
	if r.Servers.Slowed = nil; len(cfg.Slow.Servers) > 0 {
		r.Servers.Slowed = &Slowed{Servers: cfg.Slow.Servers, By: cfg.Slow.By}
	}
	served := []servedSet{{&r.Servers, sets.Mailboxes, cfg.Commit}}
	if sets.Two() {
		served = append(served, servedSet{r.LogServers, sets.Log, cfg.LogCommit})
	}
	return served
}

// Measure starts the servers, three for each set, makes their stores, loads the arrangement's window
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
	at := fanouttest.RigConfig{Members: cfg.Members, Word: cfg.Word, Server: cfg.Server, Dir: cfg.Dir, Held: cfg.Slow.Servers, StoreLimit: cfg.StoreLimit}
	if cfg.Archive != "" {
		if at.Archive, err = fanouttest.HashFile(cfg.Archive); err != nil {
			return err
		}
	}
	var logAt *fanouttest.RigConfig
	if cfg.Log != nil {
		own := *cfg.Log
		if logAt = &own; own.Archive.Path != "" {
			if own.Archive, err = fanouttest.HashFile(own.Archive.Path); err != nil {
				return err
			}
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
	sets, err := fanouttest.OpenSets(ctx, at, logAt)
	if err != nil {
		return fmt.Errorf("meet the servers: %w", err)
	}
	defer func() { err = errors.Join(err, sets.Stop()) }()
	if sets.Two() {
		r.LogServers = &Servers{OfLog: true}
	}
	served := r.served(sets, cfg)
	for _, on := range served {
		on.Members, on.Apart = on.rig.About, sets.Apart()
	}
	if r.Servers.Slowed != nil {
		if err := sets.Mailboxes.Slow(ctx, 0); err != nil {
			return fmt.Errorf("slow the servers: %w", err)
		}
	}
	if r.Servers.Steady = cfg.Steady; cfg.Steady.P99 > 0 {
		if r.Servers.Before, err = sets.AwaitSteady(ctx, cfg.Steady); err != nil {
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
	if len(cfg.Slow.Servers) > 0 {
		takes += 2 * (cfg.Steady.Window + startWithin)
	}
	if err := cfg.requireTime("the load and the run", takes); err != nil {
		return err
	}
	r.From, r.End = w.From, w.To
	r.Limits.Procs = map[string]fanouttest.Procs{"loader": {GOMAXPROCS: runtime.GOMAXPROCS(0), Visible: runtime.NumCPU()}}
	r.Limits.Cores = map[string]string{}
	starting, stopStarting := context.WithTimeout(ctx, startWithin)
	defer stopStarting()
	defer func() {
		for _, on := range served {
			err = errors.Join(err, on.leave(context.WithoutCancel(ctx), cfg.Out))
		}
	}()
	if err := sets.Start(starting); err != nil {
		return fmt.Errorf("start the servers: %w", err)
	}
	for _, on := range served {
		stopDisks, watchErr := on.rig.WatchDisks(ctx)
		if watchErr != nil {
			return watchErr
		}
		defer func() {
			var diskErr error
			on.DiskUse, diskErr = stopDisks()
			err = errors.Join(err, diskErr)
		}()
	}
	stopClocks, err := sets.WatchClocks(ctx)
	if err != nil {
		return err
	}
	defer func() {
		var clockErr error
		r.Servers.Clocks, clockErr = stopClocks()
		err = errors.Join(err, clockErr)
	}()
	for _, on := range served {
		if err := on.read(starting, cfg, r.Limits); err != nil {
			return err
		}
	}
	for {
		err := play(ctx, cfg, giveUp, start, rec, sets, filling)
		if !errors.Is(err, fanouttest.ErrVoid) || len(r.Filling.Void) == voidFillings {
			return err
		}
		if err := errors.Join(cfg.requireTime("another filling", takes), sets.DeleteStores(ctx)); err != nil {
			return err
		}
		void := r.Filling.Void
		r.Filling = filling.Record()
		r.Filling.Void = void
	}
}

func play(ctx context.Context, cfg Config, giveUp time.Duration, start StartReplica, rec *Record, sets *fanouttest.Sets, filling *fanouttest.Filling) (err error) {
	r, w := &rec.Result, rec.window
	served := r.served(sets, cfg)
	log, err := sets.Of(bus.Stream)
	if err != nil {
		return err
	}
	mailboxes, err := sets.Of(native.MailboxStream)
	if err != nil {
		return err
	}
	making, stopMaking := context.WithTimeout(ctx, startWithin)
	defer stopMaking()
	if err := sets.MakeStores(making, MailboxMaxBytes); err != nil {
		return fmt.Errorf("make the rig's stores: %w", err)
	}
	if err := fanouttest.KeepNewestCopies(making, mailboxes.URLs); err != nil {
		return fmt.Errorf("have the rig's mailboxes keep their newest copies: %w", err)
	}
	for _, on := range served {
		on.Leads = &LeadRecord{}
		if !on.OfLog {
			on.Leads.Server = cfg.Lead
		}
		if on.Leads.Made, err = placeLeads(making, on.rig, on.Leads.Server); err != nil {
			return err
		}
	}

	conn, err := nats.Connect(log.URL(), nats.Name("fanout-pace loader"))
	if err != nil {
		return fmt.Errorf("connect the loader: %w", err)
	}
	defer conn.Close()
	standing, all := w.Numbers()
	first, last := w.Bounds()
	plan := fanouttest.ReplicaConfig{
		URLs: log.URLs, Process: "fanout-pace-replica", LogFirst: 1, LogLast: all, Marks: []uint64{first, last},
		InstructionsFrom: time.Now(), GiveUp: giveUp, QuietOpen: r.QuietOpen,
		TimesFrom: standing + 1, Reads: cfg.Arrangement.Paced, Pause: cfg.Arrangement.Bars == fanouttest.RateBars,
	}
	if sets.Two() {
		plan.MailboxURLs = mailboxes.URLs
	}
	type ran struct {
		run fanouttest.ReplicaRun
		err error
	}
	replica := make(chan ran, 1)
	var wait func() (fanouttest.ReplicaRun, error)
	var stops []func() error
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
			context.AfterFunc(ctx, func() { endReplica(ctx, mailboxes.URLs, ended, stopReplica) })
		}
	}
	var began time.Time
	begin := func(ctx context.Context) (err error) {
		if err := cfg.requireTime("the run", giveUp+readWithin); err != nil {
			return err
		}
		if filling != nil {
			if filled, err = r.fill(ctx, sets, filling); err != nil {
				return fmt.Errorf("fill the stores: %w", err)
			}
			plan.Rows = filled.Rows
		}
		if err := r.Servers.slow(ctx, mailboxes, cfg.Steady); err != nil {
			return fmt.Errorf("nothing is played: %w", err)
		}
		for _, on := range served {
			stop, err := on.rig.WatchEntries(watching)
			if err != nil {
				return err
			}
			stops = append(stops, func() (err error) { on.Entries, err = stop(); return err })
		}
		for _, on := range served {
			stop, err := on.rig.WatchUse(ctx)
			if err != nil {
				return err
			}
			stops = append(stops, func() (err error) { on.Use, err = stop(); return err })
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
			if err := fanouttest.AwaitPlaces(waiting, mailboxes.URLs, last); err != nil {
				return err
			}
			if filled != nil {
				if err := r.awaitCold(loading, mailboxes, filled); err != nil {
					return err
				}
			} else if err := requireNoCopies(loading, mailboxes.URLs, startWithin); err != nil {
				return err
			}
			if err := awaitPlay(loading, sets, served, cfg); err != nil {
				return err
			}
			played()
			atWindow = r.readAtWindow(ctx, served, filled)
			return nil
		}
	}
	var toldBegan error
	load.Began = tellsBegan(cfg.Out, &toldBegan)
	loaded, loadErr := fanouttest.Load(loading, conn, w, load)
	if loadErr != nil && (wait == nil || loaded == nil) {
		if wait != nil {
			stopReplica()
			end := <-replica
			loadErr = errors.Join(loadErr, end.err)
		}
		return fmt.Errorf("load the window: %w", loadErr)
	}
	if toldBegan != nil {
		return fmt.Errorf("say when the play began: %w", toldBegan)
	}
	if loadErr == nil && (loaded.FirstSeq != plan.LogFirst || loaded.LastSeq != plan.LogLast) {
		return fmt.Errorf("the load took %d to %d of the log, want %d to %d", loaded.FirstSeq, loaded.LastSeq, plan.LogFirst, plan.LogLast)
	}
	r.noteLoad(w, loaded, loadErr)
	if !cfg.Arrangement.Paced {
		if err := requireNoCopies(ctx, mailboxes.URLs, startWithin); err != nil {
			return err
		}
		if err := awaitPlay(ctx, sets, served, cfg); err != nil {
			return err
		}
		for _, on := range served {
			on.Leads.Window = on.Leads.Play
		}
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
	for _, on := range served {
		on.Leads.End = readLeads(reading, on.rig)
	}
	atWindow()
	r.readAfter(reading, mailboxes)
	r.Run = end.run
	r.noteStop(ctx, began, endedAt, plan, end.err, loadErr)
	if r.Run.Stopped != "" && cfg.Arrangement.Paced {
		from := r.Run.TimesFrom + uint64(len(r.Run.LogTimes))
		times, err := fanouttest.ReadLogTimes(reading, log.URLs, from, plan.LogLast)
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
	for _, stop := range stops {
		if err := stop(); err != nil {
			return err
		}
	}
	for _, on := range served {
		if err := on.readStarts(reading); err != nil {
			return err
		}
	}
	rec.Loaded, rec.Known = loaded, plan.Known
	filledTo := uint64(0)
	if filled != nil {
		filledTo = filled.LastCopy
	}
	rec.Stored, err = fanouttest.ReadCopies(reading, mailboxes.URLs, filledTo)
	rec.Read = err == nil
	return errors.Join(err, r.Servers.endSlow(ctx, mailboxes, cfg.Steady))
}

func (r *Result) noteLoad(w *fanouttest.Window, loaded *fanouttest.Loaded, ended error) {
	sets := int64(w.Arrangement.Sets)
	r.Load = Load{Messages: loaded.Messages * sets, LeadMessages: w.LeadMessages * sets, Lists: loaded.Lists, Grown: loaded.Grown,
		FirstSeq: loaded.FirstSeq, LastSeq: loaded.LastSeq, Seconds: loaded.Seconds, Refused: loaded.Refused, Repeated: loaded.Repeated}
	if errors.Is(ended, fanouttest.ErrAnswer) {
		r.Load.Failed = ended.Error()
	}
}

func requireNoCopies(ctx context.Context, urls []string, within time.Duration) error {
	asking, stop := context.WithTimeout(ctx, within)
	defer stop()
	if err := fanouttest.RequireNoCopies(asking, urls); err != nil {
		return fmt.Errorf("nothing is played: %w", err)
	}
	return nil
}

func placeLeads(ctx context.Context, rig *fanouttest.Rig, server string) (fanouttest.Leads, error) {
	if server == "" {
		return rig.ReadLeads(ctx)
	}
	return rig.MoveLeads(ctx, server)
}

func awaitPlay(ctx context.Context, sets *fanouttest.Sets, served []servedSet, cfg Config) error {
	for _, on := range served {
		leads, err := on.rig.Ready(ctx, on.Leads.Server, on.Starts)
		on.Leads.Play = &leads
		if err != nil {
			return fmt.Errorf("nothing is played: %w", err)
		}
	}
	if err := sets.RequireClocks(ctx, cfg.Steady.Clocks); err != nil {
		return fmt.Errorf("nothing is played: %w", err)
	}
	return nil
}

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

func (r *Result) readAtWindow(ctx context.Context, served []servedSet, filled *fanouttest.Filled) (end func()) {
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
			if reading, err := served[0].rig.ReadCache(ctx, r.Filling.Config.Newest, filled); err == nil {
				r.Filling.Window = &reading
			}
		}
		for _, on := range served {
			on.Leads.Window = readLeads(ctx, on.rig)
		}
	}()
	return func() {
		stop()
		<-done
	}
}

func (s servedSet) read(ctx context.Context, cfg Config, limits Limits) error {
	cores, err := s.rig.Cores(ctx)
	if err != nil {
		return fmt.Errorf("read the servers' cores: %w", err)
	}
	for i, monitor := range s.rig.Monitors {
		about, err := readServer(ctx, monitor)
		if err != nil {
			return err
		}
		if !strings.HasPrefix(about.GitCommit, s.commit) {
			return fmt.Errorf("the server %s reports the commit %q, want %s", s.name(i), about.GitCommit, s.commit)
		}
		s.Versions = append(s.Versions, fmt.Sprintf("nats-server v%s, git commit %s", about.Version, about.GitCommit))
		s.Starts = append(s.Starts, about.Start)
		name := processOf(s.name(i))
		if about.GOMAXPROCS == 0 || about.Cores == 0 {
			return fmt.Errorf("%s does not report its GOMAXPROCS and its cores", name)
		}
		limits.Procs[name], limits.Cores[name] = fanouttest.Procs{GOMAXPROCS: about.GOMAXPROCS, Visible: about.Cores}, cores[i]
	}
	s.SyncAlways, s.StoreLimit = true, s.rig.StoreLimit
	if cfg.Arrangement.Name == fanouttest.Smoke {
		return nil
	}
	s.Wait, err = s.rig.RequireLeaderWait(ctx)
	return s.judgeWait(err)
}

func (s servedSet) readStarts(ctx context.Context) error {
	ended, err := s.rig.Ended(ctx)
	if err != nil || len(ended) > 0 {
		return err
	}
	s.Restarted, err = s.rig.Restarted(ctx, s.Starts)
	s.StartsRead = err == nil
	return err
}

func (s servedSet) leave(ctx context.Context, out string) error {
	var errs [2]error
	var logs []string
	s.Ended, errs[0] = s.rig.Ended(ctx)
	logs, errs[1] = s.rig.Logs(ctx)
	err := errors.Join(errs[:]...)
	for i, log := range logs {
		err = errors.Join(err, os.WriteFile(filepath.Join(out, fmt.Sprintf("nats-%s.log", s.name(i))), []byte(log), 0o644))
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
