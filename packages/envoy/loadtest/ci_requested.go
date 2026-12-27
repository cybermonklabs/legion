package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"debug/buildinfo"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

const crMeasuredDuration = 2 * time.Hour
const crAnswerBound = 10 * time.Minute

const (
	crEvidenceVersion    = 2
	crExitBound          = 10 * time.Second
	crStartBound         = 5 * time.Second
	crCatchUpBound       = 30 * time.Second
	crRetainBound        = 10 * time.Minute
	crMaxArrivalLateness = 10 * time.Second
	crPreflightScale     = 20
)

type crOptions struct {
	Mode                                       string
	Probe                                      bool
	Preflight                                  bool
	InheritRetryState                          bool
	RetainCommand                              string
	Scratch, StackRoot, Out                    string
	Binaries                                   crBinaries
	DispatchCommit, ListenerCommit, BaseCommit string
	Drain                                      time.Duration
	WebhookConcurrency                         int
	MaxArrivalLateness                         time.Duration
	Inputs                                     crInputs
}

type crTiming struct {
	Scale               int           `json:"scale"`
	PrepareFirst        time.Duration `json:"prepare_first_ns"`
	PrepareLast         time.Duration `json:"prepare_last_ns"`
	WarmTraffic         time.Duration `json:"warm_traffic_ns"`
	Kill                time.Duration `json:"kill_ns"`
	InjectedFailures    time.Duration `json:"injected_failures_ns"`
	Drain               time.Duration `json:"drain_ns"`
	ColdPreparationStep time.Duration `json:"cold_preparation_step_ns"`
	ColdSignal          time.Duration `json:"cold_signal_ns"`
	ColdTraffic         time.Duration `json:"cold_traffic_ns"`
}

func crScenarioTiming(drain, injected time.Duration, preflight bool) crTiming {
	t := crTiming{Scale: 1, PrepareFirst: crPrepareFirst, PrepareLast: crPrepareLast, WarmTraffic: crMeasuredDuration, Kill: time.Hour,
		InjectedFailures: injected, Drain: drain, ColdPreparationStep: time.Minute, ColdSignal: 9 * time.Minute, ColdTraffic: 30 * time.Minute}
	if !preflight {
		return t
	}
	s := time.Duration(crPreflightScale)
	return crTiming{Scale: crPreflightScale, PrepareFirst: t.PrepareFirst / s, PrepareLast: t.PrepareLast / s, WarmTraffic: t.WarmTraffic / s, Kill: t.Kill / s,
		InjectedFailures: t.InjectedFailures / s, Drain: t.Drain / s, ColdPreparationStep: t.ColdPreparationStep / s, ColdSignal: t.ColdSignal / s, ColdTraffic: t.ColdTraffic / s}
}

func runCIRequested(args []string) error {
	var o crOptions
	fs := flag.NewFlagSet("ci-requested", flag.ExitOnError)
	fs.StringVar(&o.Mode, "mode", "", "baseline or fixed (required except in -probe)")
	fs.BoolVar(&o.Probe, "probe", false, "boot prerequisites and check one actual verify/settlement; never a full-scenario pass")
	fs.BoolVar(&o.Preflight, "preflight", false, fmt.Sprintf("run the whole two-fault chronology on harness offsets %d times shorter to prove the machinery only; its verdict is PREFLIGHT_*, never a pass or a negative control", crPreflightScale))
	fs.BoolVar(&o.InheritRetryState, "inherit-retry-state", false, "a fixed pair head run that inherits the control's retry-state conditions: its reconcile samples decide validity, as in a baseline")
	fs.StringVar(&o.RetainCommand, "retain-command", "", "run once as /bin/sh -c CMD sh <archive path> warm-census-<sha256>.tar to copy the frozen warm census out of the pod before the appended phase; exit 0 retains it (required except in -probe)")
	fs.StringVar(&o.Scratch, "scratch-root", os.Getenv("TMPDIR"), "existing scratch root for every run path (required; defaults to TMPDIR)")
	fs.StringVar(&o.StackRoot, "stack-root", loadtestRoot(), "stack.sh setup installation, with stack.json, nats-server and the PostgreSQL installation it records; leave its services stopped")
	fs.StringVar(&o.Out, "out", "", "new result directory below -scratch-root (default ci-requested-<mode>-<time>)")
	fs.StringVar(&o.Binaries.Dispatch, "dispatch-bin", "", "tested Dispatch binary, used by every Dispatch process without overlays (required)")
	fs.StringVar(&o.Binaries.Listener, "listener-bin", "", "tested listener binary, independent of Dispatch's path (required)")
	fs.StringVar(&o.Binaries.NATS, "nats-bin", "", "nats-server binary (default <stack-root>/bin/nats-server)")
	fs.StringVar(&o.Binaries.PGBin, "pg-bin", "", "PostgreSQL bin directory with vector, btree_gin and pg_textsearch (default stack.json's pg_bindir, the installation stack.sh setup selected)")
	fs.StringVar(&o.DispatchCommit, "dispatch-commit", "", "full source commit the Dispatch binary was built from (required; checked against embedded VCS information when present)")
	fs.StringVar(&o.ListenerCommit, "listener-commit", "", "listener source commit (required)")
	fs.StringVar(&o.BaseCommit, "base-commit", "", "merge-base source commit; baseline requires dispatch-commit equal to this (required for baseline)")
	fs.DurationVar(&o.Drain, "drain", 31*time.Minute, "observation after each phase's last arrival: quiet 10m + read 10m + verify 10m (at least 31m)")
	fs.IntVar(&o.WebhookConcurrency, "webhook-concurrency", 8, "maximum heads whose webhook deliveries are in flight")
	fs.DurationVar(&o.MaxArrivalLateness, "max-arrival-lateness", crMaxArrivalLateness, "refuse a run whose driver starts an arrival later than this; the judge holds each late driver step to it, and a scored run takes only the default")
	o.Inputs.register(fs)
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err := o.check(); err != nil {
		return err
	}
	if err := os.Mkdir(o.Out, 0o700); err != nil {
		return fmt.Errorf("-out must be new: %w", err)
	}
	fmt.Fprintf(os.Stderr, "ci-requested: evidence=%s mode=%s probe=%t preflight=%t\n", o.Out, o.Mode, o.Probe, o.Preflight)
	record := crRunRecord{Version: crEvidenceVersion, Mode: o.Mode, Probe: o.Probe, Preflight: o.Preflight, InheritsRetryState: o.InheritRetryState,
		Timing: crScenarioTiming(o.Drain, o.Inputs.InjectedFailureWindow, o.Preflight), Started: time.Now().UTC(), Options: o, InputLines: o.Inputs.lines()}
	_ = crExecute(o, &record)
	if err := crWriteJSON(filepath.Join(o.Out, "run.json"), record); err != nil {
		return err
	}
	summary, err := crJudgeRun(o.Out)
	if err != nil {
		return fmt.Errorf("evidence retained at %s; judge: %w", o.Out, err)
	}
	if err := crSaveJudgment(o.Out, summary); err != nil {
		return err
	}
	fmt.Printf("ci-requested %s: %s\n", summary.Verdict, o.Out)
	for _, reason := range summary.Reasons {
		fmt.Fprintln(os.Stderr, "ci-requested: "+reason)
	}
	if !summary.OK {
		return fmt.Errorf("%s (see %s/summary.json)", summary.Verdict, o.Out)
	}
	return nil
}

func (o *crOptions) check() error {
	if o.Scratch == "" || !filepath.IsAbs(o.Scratch) {
		return errors.New("-scratch-root must be an absolute existing scratch directory; no /tmp or HOME fallback")
	}
	physical, err := filepath.EvalSymlinks(o.Scratch)
	if err != nil {
		return err
	}
	o.Scratch = physical
	if o.Probe && o.Preflight {
		return errors.New("-probe and -preflight are separate runs; choose one")
	}
	if o.Mode != "baseline" && o.Mode != "fixed" && !(o.Probe && o.Mode == "") {
		return errors.New("-mode must be baseline or fixed")
	}
	if o.Probe && o.Mode == "" {
		o.Mode = "probe"
	}
	if o.InheritRetryState && o.Mode != "fixed" {
		return errors.New("-inherit-retry-state marks a fixed pair head run; a baseline requires its retry-state samples already")
	}
	if !crCommit(o.DispatchCommit) || !crCommit(o.ListenerCommit) {
		return errors.New("-dispatch-commit and -listener-commit must be full 40-hex source commits")
	}
	if o.Mode == "baseline" && (!crCommit(o.BaseCommit) || o.DispatchCommit != o.BaseCommit) {
		return errors.New("baseline requires -dispatch-commit equal to the full -base-commit; every Dispatch process uses that binary")
	}
	if o.Binaries.Dispatch == "" || o.Binaries.Listener == "" {
		return errors.New("-dispatch-bin and -listener-bin are required")
	}
	if !o.Probe && strings.TrimSpace(o.RetainCommand) == "" {
		return errors.New("-retain-command is required: the frozen warm census must be copied out of the pod before the appended phase")
	}
	if o.Out == "" {
		o.Out = filepath.Join(o.Scratch, "ci-requested-"+o.Mode+"-"+time.Now().UTC().Format("20060102T150405.000000000"))
	}
	if !filepath.IsAbs(o.Out) {
		return errors.New("-out must be absolute and below -scratch-root")
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(o.Out))
	if err != nil {
		return fmt.Errorf("-out parent: %w", err)
	}
	o.Out = filepath.Join(parent, filepath.Base(o.Out))
	rel, err := filepath.Rel(o.Scratch, o.Out)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errors.New("-out must be a child of -scratch-root")
	}
	if o.Binaries.NATS == "" {
		o.Binaries.NATS = filepath.Join(o.StackRoot, "bin", "nats-server")
	}
	if o.Binaries.PGBin == "" {
		if o.Binaries.PGBin, err = crRecordedPGBin(o.StackRoot); err != nil {
			return err
		}
	}
	for _, path := range []*string{&o.StackRoot, &o.Binaries.Dispatch, &o.Binaries.Listener, &o.Binaries.NATS, &o.Binaries.PGBin} {
		abs, err := filepath.Abs(*path)
		if err != nil {
			return err
		}
		*path = abs
	}
	if o.Drain < crMinDrain {
		return errors.New("-drain must be at least 31m; production quiet/request/episode constants are never changed")
	}
	if o.WebhookConcurrency < 1 || o.MaxArrivalLateness <= 0 {
		return errors.New("-webhook-concurrency and -max-arrival-lateness must be positive")
	}
	if d := o.Inputs.departures(); !o.Probe && !o.Preflight && len(d) > 0 {
		return errors.New("a scored run takes Verification v28's inputs; overrides are for -probe and -preflight: " + strings.Join(d, "; "))
	}
	if d := o.latenessDeparture(); !o.Probe && !o.Preflight && d != "" {
		return errors.New(d)
	}
	if !o.Probe && !o.Preflight && o.Inputs.LatencyInputFile == "" {
		return errors.New("-latency-input is required for a full run; its measurement boundary is retained with the evidence")
	}
	if err := o.Inputs.check(); err != nil {
		return err
	}
	return o.Binaries.check()
}

func crCommit(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == 20
}

func (o crOptions) latenessDeparture() string {
	if o.MaxArrivalLateness == crMaxArrivalLateness {
		return ""
	}
	return fmt.Sprintf("-max-arrival-lateness is %s, not %s: a scored run holds each late driver step to that fixed bound, an appended preparation head's first webhook and a withheld head's completion among them", o.MaxArrivalLateness, crMaxArrivalLateness)
}

type crBinaryRecord struct {
	Path           string `json:"path"`
	SHA256         string `json:"sha256"`
	DeclaredCommit string `json:"declared_commit"`
	EmbeddedCommit string `json:"embedded_commit,omitempty"`
}

func crInspectBinary(path, declared string) (crBinaryRecord, error) {
	f, err := os.Open(path)
	if err != nil {
		return crBinaryRecord{}, err
	}
	defer f.Close()
	hash, err := crReaderSHA256(f)
	if err != nil {
		return crBinaryRecord{}, err
	}
	r := crBinaryRecord{Path: path, SHA256: hash, DeclaredCommit: declared}
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		return r, fmt.Errorf("read Go build identity of %s: %w", path, err)
	}
	for _, setting := range info.Settings {
		if setting.Key == "vcs.revision" {
			r.EmbeddedCommit = setting.Value
		}
		if setting.Key == "vcs.modified" && setting.Value == "true" {
			return r, fmt.Errorf("tested binary %s has vcs.modified=true; use a clean exported source without overlays", path)
		}
	}
	if r.EmbeddedCommit != "" && r.EmbeddedCommit != declared {
		return r, fmt.Errorf("binary %s embeds commit %s, not declared %s", path, r.EmbeddedCommit, declared)
	}
	return r, nil
}

type crKillRecord struct {
	Scheduled       time.Time     `json:"scheduled"`
	Sample          crLeaseSample `json:"sample"`
	SignalAt        time.Time     `json:"signal_at"`
	PID             int           `json:"pid"`
	Name            string        `json:"name"`
	Signal          string        `json:"signal"`
	ExitedAt        time.Time     `json:"exited_at"`
	ExitWithinBound bool          `json:"exit_within_bound"`
	Takeover        crLeaseSample `json:"takeover"`
}

type crColdRecord struct {
	Scheduled       time.Time     `json:"scheduled"`
	Sample          crLeaseSample `json:"sample"`
	SignalAt        time.Time     `json:"signal_at"`
	PID             int           `json:"pid"`
	Name            string        `json:"name"`
	Signal          string        `json:"signal"`
	ExitedAt        time.Time     `json:"exited_at"`
	ExitWithinBound bool          `json:"exit_within_bound"`
}

type crReplacementRecord struct {
	Name               string    `json:"name"`
	PID                int       `json:"pid"`
	Started            time.Time `json:"started"`
	Ready              time.Time `json:"ready"`
	StartedWithinBound bool      `json:"started_within_bound"`
}

type crInterval struct {
	From   time.Time `json:"from"`
	Until  time.Time `json:"until"`
	Reason string    `json:"reason,omitempty"`
}

type crIdentities struct {
	WarmPreparation [2]int `json:"warm_preparation"`
	Warm            [2]int `json:"warm"`
	ColdPreparation [2]int `json:"cold_preparation"`
	Cold            [2]int `json:"cold"`
}

type crProcessTime struct {
	Name string    `json:"name"`
	At   time.Time `json:"at"`
}

type crRunRecord struct {
	Version              int                 `json:"version"`
	View                 string              `json:"view,omitempty"`
	Mode                 string              `json:"mode"`
	Probe                bool                `json:"probe"`
	Preflight            bool                `json:"preflight"`
	InheritsRetryState   bool                `json:"inherits_retry_state"`
	Timing               crTiming            `json:"timing"`
	Started              time.Time           `json:"started"`
	Ended                time.Time           `json:"ended"`
	Options              crOptions           `json:"options"`
	InputLines           []crInputLine       `json:"inputs"`
	Resources            map[string]string   `json:"resources"`
	BinaryRecords        []crBinaryRecord    `json:"binaries"`
	Ports                crPorts             `json:"ports"`
	Schema               crSchemaRecord      `json:"schema"`
	Seeded               time.Time           `json:"seeded"`
	KVIdentity           int64               `json:"kv_stream_identity"`
	ObserverAttached     time.Time           `json:"observer_attached"`
	PreparationStart     time.Time           `json:"preparation_start"`
	T0                   time.Time           `json:"t0"`
	Healthy              []crProcessTime     `json:"dispatch_healthy"`
	MeasuredEnd          time.Time           `json:"measured_end"`
	WarmEnd              time.Time           `json:"warm_end"`
	WarmCensus           crWarmCensus        `json:"warm_census"`
	Retained             time.Time           `json:"retained"`
	ColdPreparationStart time.Time           `json:"cold_preparation_start"`
	Cold                 crColdRecord        `json:"cold"`
	Replacement          crReplacementRecord `json:"replacement"`
	NoDispatch           crInterval          `json:"no_dispatch"`
	ColdTrafficEnd       time.Time           `json:"cold_traffic_end"`
	ObservationEnd       time.Time           `json:"observation_end"`
	Identities           crIdentities        `json:"identities"`
	RealElapsedSeconds   float64             `json:"real_elapsed_seconds_from_t0"`
	Kill                 crKillRecord        `json:"kill"`
	KVObserver           crObserverRecord    `json:"kv_observer"`
	NotificationObserver crObserverRecord    `json:"notification_observer"`
	Processes            []crProcessRecord   `json:"processes"`
	Completed            bool                `json:"completed"`
	Errors               []crFaultRecord     `json:"errors"`
}

type crFault struct {
	At       time.Time
	Err      error
	Recorded bool
}

type crFaultRecord struct {
	At    time.Time `json:"at"`
	Error string    `json:"error"`
}

// UnmarshalJSON also reads a version 1 record's error, a bare string with no time.
func (f *crFaultRecord) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		*f = crFaultRecord{}
		return json.Unmarshal(b, &f.Error)
	}
	type plain crFaultRecord
	return json.Unmarshal(b, (*plain)(f))
}

func crFaultTexts(faults []crFaultRecord) []string {
	var out []string
	for _, f := range faults {
		out = append(out, f.Error)
	}
	return out
}

type crFaultLog struct {
	mu     sync.Mutex
	faults []crFaultRecord
	rows   *crJSONL
}

func (l *crFaultLog) add(f crFault) {
	r := crFaultRecord{At: f.At, Error: f.Err.Error()}
	l.mu.Lock()
	rows := l.rows
	l.mu.Unlock()
	if rows != nil && !f.Recorded {
		rows.write(func(at time.Time) any {
			r.At = at
			return crRecordRow{T: at, Fault: &r}
		})
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.faults = append(l.faults, r)
}

func (l *crFaultLog) attach(rows *crJSONL) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rows = rows
}

func (l *crFaultLog) all() []crFaultRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.faults)
}

func (l *crFaultLog) held() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.faults) > 0
}

var errCrFaulted = errors.New("the run stopped on a fault it recorded")

func crForward(ctx context.Context, faults <-chan crFault, fail func(crFault)) {
	select {
	case f := <-faults:
		fail(f)
	case <-ctx.Done():
	}
}

func crCloseLogs(faults *crFaultLog, writers map[string]*crJSONL) {
	for _, src := range crSources {
		if w := writers[src.file]; w != nil && w.close() != nil {
			faults.add(w.fault())
		}
	}
}

func crExecute(o crOptions, record *crRunRecord) (err error) {
	ctx, endSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer endSignals()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	timing := record.Timing
	faults := &crFaultLog{}
	writers := map[string]*crJSONL{}
	var supervisor *crSupervisor
	var nc *nats.Conn
	var fakeServer *crGitHubServer
	var kv, notifications *crStreamObserver
	var lease *crLeasePoller
	var prepareDone, driveDone, coldPrepareDone, coldDriveDone chan error
	var takeover chan crLeaseSample
	var ready chan time.Time
	var stopping atomic.Bool
	var t0Clock time.Time
	var snapshot func(change func(at time.Time))
	var sealExit func(change func(at time.Time))
	var ticks chan struct{}
	defer func() {
		if err != nil && !errors.Is(err, errCrFaulted) {
			faults.add(crFault{At: time.Now().UTC(), Err: err})
		}
		stopping.Store(true)
		cancel()
		if ticks != nil {
			<-ticks
		}
		switch {
		case sealExit != nil:
			sealExit(func(at time.Time) { record.Ended = at })
		case snapshot != nil:
			snapshot(func(at time.Time) { record.Ended = at })
		default:
			record.Ended = time.Now().UTC()
		}
		if !t0Clock.IsZero() {
			record.RealElapsedSeconds = time.Since(t0Clock).Seconds()
		}
		for _, done := range []chan error{prepareDone, driveDone, coldPrepareDone, coldDriveDone} {
			if done != nil {
				<-done
			}
		}
		if takeover != nil {
			<-takeover
		}
		if ready != nil {
			<-ready
		}
		if supervisor != nil {
			supervisor.stop(crDispatchA, crDispatchB, crDispatchC, "listener")
		}
		if lease != nil {
			lease.close()
		}
		for _, item := range []struct {
			observer *crStreamObserver
			target   *crObserverRecord
		}{
			{kv, &record.KVObserver}, {notifications, &record.NotificationObserver},
		} {
			if item.observer == nil {
				continue
			}
			seq, caught := item.observer.catchUp(context.Background(), crCatchUpBound)
			item.observer.stop()
			*item.target = item.observer.record(item.observer.filter)
			item.target.EndSeq, item.target.CaughtUp = seq, caught
		}
		if nc != nil {
			nc.Close()
		}
		if fakeServer != nil {
			if e := fakeServer.close(); e != nil {
				faults.add(crFault{At: time.Now().UTC(), Err: e})
			}
		}
		if supervisor != nil {
			supervisor.stop()
			record.Processes = supervisor.records()
			if e := os.RemoveAll(filepath.Join(o.Out, "runtime")); e != nil {
				faults.add(crFault{At: time.Now().UTC(), Err: fmt.Errorf("fixture cleanup: %w", e)})
			}
		}
		faults.attach(nil)
		crCloseLogs(faults, writers)
		record.Errors = faults.all()
	}()
	record.Resources, err = crResources(o.Out)
	if err != nil {
		return err
	}
	record.Ports, err = crLoadPorts(o.StackRoot)
	if err != nil {
		return err
	}
	p := record.Ports
	for _, pair := range []struct{ path, commit string }{{o.Binaries.Dispatch, o.DispatchCommit}, {o.Binaries.Listener, o.ListenerCommit}} {
		binary, err := crInspectBinary(pair.path, pair.commit)
		if err != nil {
			return err
		}
		record.BinaryRecords = append(record.BinaryRecords, binary)
	}
	if o.Inputs.LatencyInputFile != "" {
		raw, err := os.ReadFile(o.Inputs.LatencyInputFile)
		if err != nil {
			return err
		}
		if sha256Hex(raw) != o.Inputs.LatencyInputSHA256 {
			return errors.New("-latency-input changed since validation")
		}
		if err := writeFileAtomic(filepath.Join(o.Out, "latency-input.json"), raw, 0o600); err != nil {
			return err
		}
	}
	for _, line := range record.InputLines {
		fmt.Fprintf(os.Stderr, "ci-requested input %s=%s (%s)\n", line.Flag, line.Value, line.Source)
	}
	if err := crWriteJSON(filepath.Join(o.Out, "run.json"), record); err != nil {
		return err
	}
	for _, src := range crSources {
		if src.child {
			continue
		}
		w, err := crCreateJSONL(filepath.Join(o.Out, src.file))
		if err != nil {
			return err
		}
		writers[src.file] = w
	}
	recordLog := writers[crFileRecord]
	faults.attach(recordLog)
	recordAt := func(stamp time.Time, change func(at time.Time)) {
		recordLog.writeAt(stamp, func(at time.Time) any {
			if change != nil {
				change(at)
			}
			if !t0Clock.IsZero() {
				record.RealElapsedSeconds = time.Since(t0Clock).Seconds()
			}
			r := *record
			r.Processes, r.Errors = nil, nil
			return crRecordRow{T: at, Record: &r}
		})
	}
	snapshot = func(change func(at time.Time)) { recordAt(time.Time{}, change) }
	snapshot(nil)
	supervisor, err = newCrSupervisor(o.Out, recordLog)
	if err != nil {
		return err
	}
	fail := func(f crFault) {
		faults.add(f)
		cancel()
	}
	for _, w := range writers {
		w.onFail = fail
	}
	go crForward(ctx, supervisor.failed, fail)
	sealer, err := newCrSealer(o.Out, writers)
	if err != nil {
		return err
	}
	requestsLog, historyLog, kvLog, notificationLog := writers[crFileCalls], writers[crFileHistory], writers[crFileKV], writers[crFileNotifications]
	leaseLog, arrivalsLog, webhookLog, preparationLog := writers[crFileLease], writers[crFileArrivals], writers[crFileWebhooks], writers[crFilePreparation]
	coldPreparationLog, coldArrivalsLog := writers[crFileColdPreparation], writers[crFileColdArrivals]
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return err
	}
	appPEM := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	apiToken, err := crRandomSecret()
	if err != nil {
		return err
	}
	agentToken, err := crRandomSecret()
	if err != nil {
		return err
	}
	signingKey, err := crRandomSecret()
	if err != nil {
		return err
	}
	webhookSecret, err := crRandomSecret()
	if err != nil {
		return err
	}
	fake := newCrFake(&key.PublicKey, o.Inputs.GitHubLatency, requestsLog, historyLog)
	fakeServer, err = startCrGitHub(fake, crAddr(p.GitHub))
	if err != nil {
		return err
	}
	if err := supervisor.initPostgres(ctx, o.Binaries, p); err != nil {
		return err
	}
	if record.Schema, err = crMigrate(ctx, crDSN(p.Postgres, "ci-requested-migrate")); err != nil {
		return err
	}
	if !o.Probe {
		if err := crSeedHeads(ctx, crDSN(p.Postgres, "ci-requested-seed"), fake, o.Inputs); err != nil {
			return err
		}
		record.Seeded = time.Now().UTC()
	}
	_, err = supervisor.start("nats", o.Binaries.NATS, nil, false, "-js", "-a", "127.0.0.1", "-p", fmt.Sprint(p.NATS), "-m", fmt.Sprint(p.Monitor), "-sd", filepath.Join(o.Out, "runtime", "nats"))
	if err != nil {
		return err
	}
	if err := crEventually(ctx, time.Minute, func(ctx context.Context) error { return crHTTPReady(ctx, crURL(p.Monitor)+"/healthz", "", false) }); err != nil {
		return err
	}
	provision, err := nats.Connect("nats://"+crAddr(p.NATS), nats.Name("ci-requested-buckets"))
	if err != nil {
		return err
	}
	err = crProvisionBuckets(ctx, provision)
	provision.Close()
	if err != nil {
		return err
	}
	_, err = supervisor.start("listener", o.Binaries.Listener, []string{
		"PORT=" + fmt.Sprint(p.Listener), "ENVOY_LISTEN_HOST=127.0.0.1", "ENVOY_MACHINE_ID=ci-requested-fixture",
		"NATS_URLS=nats://" + crAddr(p.NATS), "ENVOY_API_TOKEN=" + apiToken,
		"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET=" + webhookSecret,
		"ENVOY_VERDICT_APP_ID=" + crVerdictAppID, "ENVOY_CI_VERIFY=on",
	}, false)
	if err != nil {
		return err
	}
	listener := &listenerclient.Client{URL: crURL(p.Listener), Token: apiToken, HTTP: &http.Client{Timeout: 10 * time.Second}}
	if err := crEventually(ctx, time.Minute, func(ctx context.Context) error {
		status, _, err := listener.Sessions(ctx)
		if err != nil {
			return err
		}
		if status != http.StatusOK {
			return fmt.Errorf("listener %s%s: HTTP %d", listener.URL, listenerclient.SessionsRoute, status)
		}
		return nil
	}); err != nil {
		return err
	}
	nc, err = nats.Connect("nats://"+crAddr(p.NATS), nats.Name("ci-requested-observer"), nats.MaxReconnects(0), nats.DisconnectErrHandler(func(_ *nats.Conn, e error) {
		if !stopping.Load() {
			fail(crFault{At: time.Now().UTC(), Err: fmt.Errorf("observer NATS disconnected: %v", e)})
		}
	}))
	if err != nil {
		return err
	}
	js, err := jetstream.New(nc)
	if err != nil {
		return err
	}
	if kv, err = startCrKVObserver(ctx, nc, js, kvLog, recordLog); err != nil {
		return err
	}
	stream := kv.stream
	record.KVIdentity = stream.CachedInfo().Created.UnixNano()
	notifications, err = startCrStreamObserver(ctx, js, bus.Stream, bus.Stream, crSettlementSubjects(), notificationLog, recordLog,
		func(seq uint64, t time.Time, subject string, header nats.Header, b []byte) any {
			return crDecodeNotification(seq, t, subject, header, b)
		})
	if err != nil {
		return err
	}
	record.ObserverAttached = time.Now().UTC()
	observers := []*crStreamObserver{kv, notifications}
	for _, obs := range observers {
		go crForward(ctx, obs.failed, fail)
	}
	sealNow := func(kind, archive string) error {
		_, err := sealer.boundary(kind, observers, nil, archive)
		return err
	}
	sealExit = func(change func(at time.Time)) {
		if _, err := sealer.boundary(crSealKindExit, observers, func(at time.Time) { recordAt(at, change) }, ""); err != nil {
			faults.add(crFault{At: time.Now().UTC(), Err: fmt.Errorf("seal the exit: %w", err)})
		}
	}
	lease, err = startCrLeasePoller(ctx, crDSN(p.Postgres, "ci-requested-lease-observer"), leaseLog)
	if err != nil {
		return err
	}
	go crForward(ctx, lease.failed, fail)
	faulted := func() error {
		if faults.held() {
			return errCrFaulted
		}
		return ctx.Err()
	}
	if !o.Probe {
		planned := time.Now().UTC().Add(timing.PrepareFirst + time.Second)
		record.PreparationStart = planned.Add(-timing.PrepareFirst)
		plan := crPreparationPlan(planned, timing.PrepareFirst, timing.PrepareLast, o.Inputs)
		record.Identities.WarmPreparation = crPlanRange(plan)
		snapshot(nil)
		prepareDone = make(chan error, 1)
		go func() {
			prepareDone <- crDrive(ctx, fake, crURL(p.Listener), webhookSecret, o.Inputs, plan, o.WebhookConcurrency, o.MaxArrivalLateness, preparationLog, webhookLog)
		}()
		atT0 := time.NewTimer(time.Until(planned))
		defer atT0.Stop()
		for waiting := true; waiting; {
			select {
			case <-ctx.Done():
				return faulted()
			case e := <-prepareDone:
				prepareDone = nil
				if e != nil {
					return fmt.Errorf("preparation: %w", e)
				}
			case <-atT0.C:
				waiting = false
			}
		}
	}
	t0Clock = time.Now()
	record.T0 = t0Clock.UTC()
	record.MeasuredEnd = record.T0.Add(timing.WarmTraffic)
	record.Kill.Scheduled = record.T0.Add(timing.Kill)
	fake.injectFailures(record.T0, record.T0.Add(timing.InjectedFailures))
	snapshot(nil)
	ticks = crTicker(ctx, time.Minute, func() error {
		if err := sealNow(crSealKindTick, ""); err != nil {
			return fmt.Errorf("seal the run at its tick: %w", err)
		}
		fresh, err := stream.Info(ctx)
		switch {
		case ctx.Err() != nil:
			return nil
		case err != nil:
			return fmt.Errorf("observe CI stream identity: %w", err)
		case fresh.Created.UnixNano() != record.KVIdentity:
			return errors.New("the CI stream was replaced during the run")
		}
		return nil
	}, func(err error) { fail(crFault{At: time.Now().UTC(), Err: err}) })
	a, err := supervisor.dispatch(crDispatchA, p.DispatchA, o.Binaries, p, appPEM, apiToken, agentToken, signingKey)
	if err != nil {
		return err
	}
	b, err := supervisor.dispatch(crDispatchB, p.DispatchB, o.Binaries, p, appPEM, apiToken, agentToken, signingKey)
	if err != nil {
		return err
	}
	if o.Probe {
		h := crNewHead(crKindSettled, crWarmArrivalBase, crHeadSHA(crWarmArrivalBase), o.Inputs.shape(), record.T0)
		fake.register(h)
		if err := crSendHead(ctx, fake, crURL(p.Listener), webhookSecret, h.SHA, webhookLog, nil); err != nil {
			return err
		}
	} else {
		plan := crArrivalPlan(record.T0, record.MeasuredEnd, o.Inputs, crWarmArrivalBase)
		record.Identities.Warm = crPlanRange(plan)
		snapshot(nil)
		driveDone = make(chan error, 1)
		go func() {
			driveDone <- crDrive(ctx, fake, crURL(p.Listener), webhookSecret, o.Inputs, plan, o.WebhookConcurrency, o.MaxArrivalLateness, arrivalsLog, webhookLog)
		}()
	}
	for _, d := range []struct {
		name string
		port int
	}{{crDispatchA, p.DispatchA}, {crDispatchB, p.DispatchB}} {
		if err := crEventually(ctx, 3*time.Minute, func(ctx context.Context) error { return crHTTPReady(ctx, crURL(d.port)+"/healthz", "", true) }); err != nil {
			return fmt.Errorf("%s: %w", d.name, err)
		}
		snapshot(func(at time.Time) { record.Healthy = append(record.Healthy, crProcessTime{Name: d.name, At: at}) })
	}
	if o.Probe {
		if err := crEventually(ctx, 3*time.Minute, func(context.Context) error {
			if notificationLog.count() == 0 {
				return errors.New("waiting for actual listener settlement notification")
			}
			return nil
		}); err != nil {
			return err
		}
		snapshot(func(at time.Time) { record.ObservationEnd, record.Completed = at, true })
		return nil
	}
	wait := func(until time.Time) error {
		timer := time.NewTimer(time.Until(until))
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return faulted()
			case <-timer.C:
				return nil
			case e := <-prepareDone:
				prepareDone = nil
				if e != nil {
					return fmt.Errorf("preparation: %w", e)
				}
			case e := <-driveDone:
				driveDone = nil
				if e != nil {
					return e
				}
			case e := <-coldPrepareDone:
				coldPrepareDone = nil
				if e != nil {
					return fmt.Errorf("appended preparation: %w", e)
				}
			case e := <-coldDriveDone:
				coldDriveDone = nil
				if e != nil {
					return fmt.Errorf("appended traffic: %w", e)
				}
			case s := <-takeover:
				takeover = nil
				snapshot(func(time.Time) { record.Kill.Takeover = s })
			case at := <-ready:
				ready = nil
				snapshot(func(time.Time) { record.Replacement.Ready = at })
			}
		}
	}
	if err := wait(record.Kill.Scheduled); err != nil {
		return err
	}
	survivor, err := crKillHolder(ctx, lease, a, b, &record.Kill)
	if err != nil {
		return err
	}
	snapshot(nil)
	takeover = make(chan crLeaseSample, 1)
	go func(name string, from time.Time) { takeover <- crWatchTakeover(ctx, lease, name, from) }(survivor.record.Name, record.Kill.SignalAt)
	if err := wait(record.MeasuredEnd.Add(timing.Drain)); err != nil {
		return err
	}
	if driveDone != nil || prepareDone != nil {
		return errors.New("the warm event driver did not finish by the end of the warm drain")
	}
	record.KVObserver, record.NotificationObserver = kv.record(kv.filter), notifications.record(notifications.filter)
	warm, err := sealer.boundary(crSealKindWarm, observers, func(at time.Time) {
		recordAt(at, func(at time.Time) { record.WarmEnd = at })
	}, "")
	if err != nil {
		return fmt.Errorf("seal W: %w", err)
	}
	census, err := crSealWarm(o.Out, warm)
	if err != nil {
		return fmt.Errorf("seal the warm census: %w", err)
	}
	snapshot(func(time.Time) { record.WarmCensus = census })
	if err := sealNow(crSealKindRetain, census.SHA256); err != nil {
		return fmt.Errorf("seal the warm census's digest before the copy: %w", err)
	}
	return crAfterRetention(ctx, record, func(ctx context.Context) crRetainRecord {
		return crRetain(ctx, o.RetainCommand, filepath.Join(o.Out, crWarmArchive), crRetainedName(record.WarmCensus.SHA256), crRetainBound)
	}, func(from time.Time) error {
		snapshot(func(time.Time) { record.ColdPreparationStart = from })
		coldPlan := crColdPreparationPlan(from, timing.ColdPreparationStep, o.Inputs)
		record.Identities.ColdPreparation = crPlanRange(coldPlan)
		coldPrepareDone = make(chan error, 1)
		go func() {
			coldPrepareDone <- crDrive(ctx, fake, crURL(p.Listener), webhookSecret, o.Inputs, coldPlan, o.WebhookConcurrency, o.MaxArrivalLateness, coldPreparationLog, webhookLog)
		}()
		snapshot(func(time.Time) { record.Cold.Scheduled = from.Add(timing.ColdSignal) })
		if err := wait(record.Cold.Scheduled); err != nil {
			return err
		}
		sample, err := lease.query(ctx)
		if err != nil {
			sample = crLeaseSample{T: time.Now().UTC(), Error: err.Error()}
		}
		atK := func(k time.Time) {
			record.ColdTrafficEnd = k.Add(timing.ColdTraffic)
			plan := crArrivalPlan(k, record.ColdTrafficEnd, o.Inputs, crColdArrivalBase)
			record.Identities.Cold = crPlanRange(plan)
			coldDriveDone = make(chan error, 1)
			go func() {
				coldDriveDone <- crDrive(ctx, fake, crURL(p.Listener), webhookSecret, o.Inputs, plan, o.WebhookConcurrency, o.MaxArrivalLateness, coldArrivalsLog, webhookLog)
			}()
		}
		if err := crColdSignal(ctx, sample, survivor, record, atK, func() { snapshot(nil) }, func() (*crChild, error) {
			return supervisor.dispatch(crDispatchC, p.DispatchC, o.Binaries, p, appPEM, apiToken, agentToken, signingKey)
		}); err != nil {
			return err
		}
		ready = make(chan time.Time, 1)
		go func() { ready <- crWatchReady(ctx, crURL(p.DispatchC)+"/healthz") }()
		if err := wait(record.ColdTrafficEnd.Add(timing.Drain)); err != nil {
			return err
		}
		if coldDriveDone != nil || coldPrepareDone != nil {
			return errors.New("the appended event driver did not finish by the end of the cold drain")
		}
		if _, err := sealer.boundary(crSealKindCold, observers, func(at time.Time) {
			recordAt(at, func(at time.Time) { record.ObservationEnd, record.Completed = at, true })
		}, ""); err != nil {
			return fmt.Errorf("seal O: %w", err)
		}
		return nil
	})
}

func crSignal(child *crChild) (time.Time, error) {
	child.expected.Store(true)
	at := time.Now().UTC()
	return at, child.signal(syscall.SIGKILL)
}

func crConfirmExit(ctx context.Context, child *crChild) (time.Time, error) {
	select {
	case <-child.done:
	case <-ctx.Done():
		return time.Time{}, ctx.Err()
	case <-time.After(30 * time.Second):
		return time.Time{}, fmt.Errorf("killed %s was not reaped within 30s", child.record.Name)
	}
	child.mu.Lock()
	defer child.mu.Unlock()
	return child.record.Exited, nil
}

func crKillHolder(ctx context.Context, lease *crLeasePoller, a, b *crChild, r *crKillRecord) (*crChild, error) {
	sample, err := lease.holder(ctx, time.Minute, crDispatchA, crDispatchB)
	if err != nil {
		return nil, err
	}
	child, survivor := a, b
	if sample.Holder == crDispatchB {
		child, survivor = b, a
	}
	r.Sample, r.Name, r.PID, r.Signal = sample, sample.Holder, child.cmd.Process.Pid, "SIGKILL"
	if r.SignalAt, err = crSignal(child); err == nil {
		r.ExitedAt, err = crConfirmExit(ctx, child)
	}
	if err != nil {
		return nil, fmt.Errorf("signal the observed ci-verify holder: %w", err)
	}
	r.ExitWithinBound = r.ExitedAt.Sub(r.SignalAt) <= crExitBound
	return survivor, nil
}

func crWatchTakeover(ctx context.Context, lease *crLeasePoller, survivor string, from time.Time) crLeaseSample {
	for deadline := from.Add(crAnswerBound); time.Now().Before(deadline); {
		if s, err := lease.query(ctx); err == nil && s.Holders == 1 && s.Holder == survivor {
			return s
		}
		if !sleepUntil(ctx, time.Now().Add(50*time.Millisecond)) {
			break
		}
	}
	return crLeaseSample{}
}

func crColdSignal(ctx context.Context, sample crLeaseSample, survivor *crChild, record *crRunRecord, atK func(k time.Time), save func(), start func() (*crChild, error)) error {
	c := &record.Cold
	c.Sample, c.Name, c.PID, c.Signal = sample, survivor.record.Name, survivor.cmd.Process.Pid, "SIGKILL"
	var err error
	if c.SignalAt, err = crSignal(survivor); err != nil {
		return fmt.Errorf("signal the surviving original Dispatch: %w", err)
	}
	atK(c.SignalAt)
	if c.ExitedAt, err = crConfirmExit(ctx, survivor); err != nil {
		return fmt.Errorf("confirm the surviving original Dispatch's exit: %w", err)
	}
	c.ExitWithinBound = c.ExitedAt.Sub(c.SignalAt) <= crExitBound
	replacement, err := start()
	if err != nil {
		return fmt.Errorf("start the replacement Dispatch: %w", err)
	}
	replacement.mu.Lock()
	started := replacement.record.Started
	replacement.mu.Unlock()
	record.Replacement = crReplacementRecord{Name: replacement.record.Name, PID: replacement.cmd.Process.Pid, Started: started,
		StartedWithinBound: started.Sub(c.ExitedAt) <= crStartBound}
	record.NoDispatch = crInterval{From: c.ExitedAt, Until: started}
	save()
	return nil
}

func crWatchReady(ctx context.Context, url string) time.Time {
	for {
		one, end := context.WithTimeout(ctx, 5*time.Second)
		err := crHTTPReady(one, url, "", true)
		end()
		if err == nil {
			return time.Now().UTC()
		}
		if !sleepUntil(ctx, time.Now().Add(250*time.Millisecond)) {
			return time.Time{}
		}
	}
}

func crRandomSecret() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func crWriteJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, append(b, '\n'), 0o600)
}

func crReaderSHA256(r io.Reader) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func crTicker(ctx context.Context, every time.Duration, tick func() error, fail func(error)) chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			if err := tick(); err != nil {
				fail(err)
				return
			}
		}
	}()
	return done
}
