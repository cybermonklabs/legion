package pace

import (
	"archive/tar"
	"bufio"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	// Server is the nats-server binary, and Commit the start of the source commit it must report, or empty.
	Server, Commit string
	// Replay is the staged day, Dir holds the rig's stores and Out takes the run's records.
	Replay, Dir, Out string
	QuietOpen        int
	// Repeated says that an earlier run of the window ended as OnceMore.
	Repeated bool
	// Mailboxes is what ENVOY_MAILBOXES holds before the load: EmptyMailboxes.
	Mailboxes string
}

// EmptyMailboxes start a run with no copy stored, so no write of the run reads an older block.
const EmptyMailboxes = "empty"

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

// Measure starts the rig of three server processes, makes its stores, loads the arrangement's window
// and runs the replica: over the whole load at once, or from before the first message of a window that
// keeps the day's pace. It records what the run did and what its stores hold, and judges nothing.
func Measure(ctx context.Context, cfg Config, giveUp time.Duration, start StartReplica, rec *Record) {
	if err := measure(ctx, cfg, giveUp, start, rec); err != nil {
		rec.Result.Ended = err.Error()
	}
}

func measure(ctx context.Context, cfg Config, giveUp time.Duration, start StartReplica, rec *Record) (err error) {
	if cfg.Mailboxes != EmptyMailboxes {
		return fmt.Errorf("no way to start the mailboxes is called %q: want %s", cfg.Mailboxes, EmptyMailboxes)
	}
	r := &rec.Result
	r.Arrangement, r.QuietOpen, r.Servers.Mailboxes, r.Repeated = cfg.Arrangement, max(cfg.QuietOpen, 1), cfg.Mailboxes, cfg.Repeated
	if r.Replay, err = hashed(cfg.Replay); err != nil {
		return err
	}
	w, err := readWindow(cfg.Replay, cfg.Arrangement)
	if err != nil {
		return err
	}
	rec.window = w
	r.From, r.End = w.From, w.To
	r.Limits.Procs = map[string]fanouttest.Procs{"loader": {GOMAXPROCS: runtime.GOMAXPROCS(0), Visible: runtime.NumCPU()}}
	r.Limits.Cores = map[string]string{}
	rig, err := fanouttest.StartRig(ctx, fanouttest.RigConfig{Server: cfg.Server, Dir: cfg.Dir})
	if err != nil {
		return fmt.Errorf("start the rig of %s: %w", cfg.Server, err)
	}
	defer func() {
		r.Servers.Ended = rig.Ended()
		err = errors.Join(err, stopRig(rig, cfg))
	}()
	if err := r.Servers.read(ctx, rig, cfg, r.Limits.Procs); err != nil {
		return err
	}
	if err := fanouttest.MakeStores(ctx, rig.URLs, MailboxMaxBytes); err != nil {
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
	var stopUse func() (fanouttest.Use, error)
	running, stopReplica := context.WithCancel(ctx)
	defer stopReplica()
	begin := func(ctx context.Context) (err error) {
		if stopEntries, err = rig.WatchEntries(ctx); err != nil {
			return err
		}
		if stopUse, err = rig.WatchUse(ctx, cfg.Dir); err != nil {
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
		return fmt.Errorf("load the window: %w", loadErr)
	}
	if loadErr == nil && (loaded.FirstSeq != plan.LogFirst || loaded.LastSeq != plan.LogLast) {
		return fmt.Errorf("the load took %d to %d of the log, want %d to %d", loaded.FirstSeq, loaded.LastSeq, plan.LogFirst, plan.LogLast)
	}
	r.Load = Load{Messages: loaded.Messages * int64(cfg.Arrangement.Sets), LeadMessages: w.LeadMessages * int64(cfg.Arrangement.Sets), Lists: loaded.Lists, Grown: loaded.Grown,
		FirstSeq: loaded.FirstSeq, LastSeq: loaded.LastSeq, Seconds: loaded.Seconds}
	if !cfg.Arrangement.Paced {
		if err := begin(ctx); err != nil {
			return err
		}
	}
	if loadErr != nil && loading.Err() == nil {
		stopReplica()
	}
	end := <-replica
	r.Run = end.run
	if r.Run.Stopped == "" {
		r.Run.Stopped = cmp.Or(errorText(end.err), errorText(loadErr))
	}
	for slice := len(r.Run.Slices); slice < native.FanoutSlices; slice++ {
		r.Run.Slices = append(r.Run.Slices, fanouttest.SliceRun{Slice: slice})
	}
	if r.Servers.Entries, err = stopEntries(); err != nil {
		return err
	}
	if r.Servers.Use, err = stopUse(); err != nil {
		return err
	}
	rec.Loaded, rec.Known = loaded, plan.Known
	rec.Stored, err = fanouttest.ReadCopies(ctx, rig.URLs)
	rec.Read = err == nil
	return err
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (s *Servers) read(ctx context.Context, rig *fanouttest.Rig, cfg Config, procs map[string]fanouttest.Procs) error {
	var err error
	if s.Disk, err = fanouttest.DiskOf(cfg.Dir); err != nil {
		return err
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
		procs[fmt.Sprintf("nats n%d", i+1)] = fanouttest.Procs{GOMAXPROCS: about.GOMAXPROCS, Visible: about.Cores}
	}
	s.SyncAlways = true
	if cfg.Arrangement.Name == fanouttest.Smoke {
		return nil
	}
	s.Wait, err = rig.RequireLeaderWait(ctx)
	return err
}

func stopRig(rig *fanouttest.Rig, cfg Config) error {
	rig.Stop()
	logs, err := filepath.Glob(filepath.Join(cfg.Dir, "attempt*", "n*", "nats.log"))
	if err != nil {
		return err
	}
	var errs []error
	for _, log := range logs {
		member := filepath.Dir(log)
		data, err := os.ReadFile(log)
		if err == nil {
			err = os.WriteFile(filepath.Join(cfg.Out, fmt.Sprintf("nats-%s-%s.log", filepath.Base(filepath.Dir(member)), filepath.Base(member))), data, 0o644)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

type serverAbout struct {
	Version    string `json:"version"`
	GitCommit  string `json:"git_commit"`
	Cores      int    `json:"cores"`
	GOMAXPROCS int    `json:"gomaxprocs"`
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

func hashed(path string) (Replay, error) {
	file, err := os.Open(path)
	if err != nil {
		return Replay{}, fmt.Errorf("open the staged day: %w", err)
	}
	defer file.Close()
	sum := sha256.New()
	n, err := io.Copy(sum, file)
	if err != nil {
		return Replay{}, fmt.Errorf("read the staged day: %w", err)
	}
	return Replay{Path: path, Bytes: n, SHA256: hex.EncodeToString(sum.Sum(nil))}, nil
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

// UnpackServer writes the nats-server binary of a release's tar.gz archive into dir and gives its path.
func UnpackServer(archive, dir string) (string, error) {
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
