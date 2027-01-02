package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	failoverWindowEnd     = "window.end"
	failoverCommandLog    = "failover.log"
	failoverProbesLead    = 2 * time.Second
	failoverFirstWait     = 20 * time.Minute
	failoverPreflightWait = 2 * time.Minute
	failoverRegional      = "REGIONAL"
	failoverIssueTries    = 200
	failoverProbeIssues   = 60
	failoverDatabase      = "dispatch"
)

var failoverInstanceFields = []string{"name", "tier", "edition", "availabilityType", "dataDiskType", "dataDiskSizeGb", "databaseFlags"}

type failoverTarget struct {
	instance, prefix, prodAddress, dsnFile string
}

func (t *failoverTarget) register(fs *flag.FlagSet, name, what string) {
	fs.StringVar(&t.instance, name+"instance", "", "name of the Cloud SQL instance of "+what+", which must start with -instance-prefix (required)")
	fs.StringVar(&t.dsnFile, name+"dsn-file", "", "file holding the Postgres URL of the database dispatch of "+what+", at the instance's own address (required)")
}

func (t failoverTarget) open(ctx context.Context) (*pgx.ConnConfig, []string, error) {
	var dsn string
	if err := readCredentials(credentialFile{"-dsn", "-dsn-file", t.dsnFile, &dsn}); err != nil {
		return nil, nil, err
	}
	target := cloudSQLCopyTarget{DSN: dsn, Instance: t.instance, ProdAddress: t.prodAddress, InstancePrefix: t.prefix}
	if _, err := target.hostAddr(); err != nil {
		return nil, nil, err
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, nil, errors.New("the DSN does not parse")
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, nil, fmt.Errorf("connect to %s: %w", t.instance, err)
	}
	defer pool.Close()
	probe := pgCopyProbe{pool: store.NewPool(pool)}
	if _, err := target.guard(ctx, probe); err != nil {
		return nil, nil, err
	}
	databases, err := probe.listDatabases(ctx)
	if err != nil {
		return nil, nil, err
	}
	if cfg.Database != failoverDatabase {
		return nil, nil, fmt.Errorf("the DSN of %s names the database %q, not %s", t.instance, cfg.Database, failoverDatabase)
	}
	return cfg, databases, nil
}

func (t failoverTarget) alone(databases []string) error {
	for _, database := range databases {
		if database != failoverDatabase && !neighbourSystemDatabases[database] {
			return fmt.Errorf("instance %s holds the database %q: the failover run needs %s and the system databases alone", t.instance, database, failoverDatabase)
		}
	}
	return nil
}

type failoverMatchFlags struct {
	out          string
	target       failoverTarget
	earlier      failoverTarget
	proxyAddress string
}

func (f *failoverMatchFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&f.out, "out", "", "directory of the journal, the record and the report (required)")
	f.target.register(fs, "", "the run")
	f.earlier.register(fs, "earlier-", "the control: a copy of the data made before the load")
	fs.StringVar(&f.target.prefix, "instance-prefix", "", "prefix of every scratch instance's name (required)")
	fs.StringVar(&f.target.prodAddress, "prod-address", "", "production's Cloud SQL address, which is refused (required)")
	fs.StringVar(&f.proxyAddress, "proxy-address", "", "HOST:PORT of the Cloud SQL Auth Proxy, through which this program, the load and the servers reach the instance (required)")
}

func (f *failoverMatchFlags) required() []requiredFlag {
	f.earlier.prefix, f.earlier.prodAddress = f.target.prefix, f.target.prodAddress
	return []requiredFlag{{"out", f.out}, {"instance", f.target.instance}, {"dsn-file", f.target.dsnFile}, {"earlier-instance", f.earlier.instance},
		{"earlier-dsn-file", f.earlier.dsnFile}, {"instance-prefix", f.target.prefix}, {"prod-address", f.target.prodAddress}, {"proxy-address", f.proxyAddress}}
}

type requiredFlag struct{ name, value string }

func refuseMissing(flags []requiredFlag) error {
	var missing []string
	for _, f := range flags {
		if f.value == "" {
			missing = append(missing, "-"+f.name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("required: %s", strings.Join(missing, ", "))
	}
	return nil
}

type failoverFlags struct {
	failoverMatchFlags
	instanceFile     string
	servers          webServers
	command          string
	workers          int
	proxyImage       string
	lead, tail, wait time.Duration
	probeEvery       time.Duration
	writeProbeEvery  time.Duration
	probeTimeout     time.Duration
	harnessCommit    string
	intakeMerge      string
	intakeRule       string
}

func runFailover(args []string) error {
	own, load := args, []string(nil)
	if at := slices.Index(args, "--"); at >= 0 {
		own, load = args[:at], args[at+1:]
	}
	fs := newCommandFlagSet("failover", "-out <dir> -instance <name> ... -- <flags of loadgen run -source mix>", fmt.Sprintf(`Fails a scratch Cloud SQL instance over under the load of a saved mix, and tells
whether Dispatch lost a write that it acknowledged and how long it took to serve again.

The flags after -- are those of loadgen run -source mix, with its rate multiple. This
command runs that load itself, adds -window-end-file to it, and writes each write the
load sends to %s or %s in -out.
Then it runs -failover-command, asks the database for a new connection and each web
server for a read and a write until each has answered again, ends the load, and looks
for the row of each write. The result is %s, its record %s.

With -schedule among the load's flags the load is not ended: it runs its whole -duration,
in which a probe that fails after the failover's recovery makes the run not judged.

Exit status: 0 passed, %d failed, %d not judged; 1 and 2 refused before the load.`,
		journalAcknowledgedFile, journalUnacknowledgedFile, failoverReportFile, failoverRecordFile, failoverExitFailed, failoverExitNotJudged))
	var f failoverFlags
	f.register(fs)
	fs.StringVar(&f.instanceFile, "instance-file", "", "JSON object of the instance as the deployment's tool prints it: name, availabilityType, tier, edition, data disk and flags (required)")
	fs.Var(&f.servers, "web", "NAME=URL of one web server, asked past the Service so each server's own return is seen; give it once for each (required)")
	fs.StringVar(&f.command, "failover-command", "", "shell command that starts Cloud SQL's failover of the instance, ends when that operation has ended, and prints one line of it on standard output: operation {\"clock\": ..., \"endTime\": ..., \"instance\": ..., \"operation\": ..., \"operationType\": ...} (required)")
	fs.IntVar(&f.workers, "workers", 0, "worker processes that run beside the web servers, for the record (required)")
	fs.StringVar(&f.proxyImage, "proxy-image", "", "image of the Cloud SQL Auth Proxy in front of the servers and of this program, for the record (required)")
	fs.DurationVar(&f.lead, "lead", 3*time.Minute, "load between the end of its -warmup, counted from its first acknowledged write, and the failover")
	fs.DurationVar(&f.tail, "tail", 2*time.Minute, "load after every web server has served again")
	fs.DurationVar(&f.wait, "wait", 15*time.Minute, "the longest wait, from the failover's start, for the operation's end and every web server's return")
	fs.DurationVar(&f.probeEvery, "probe-every", 250*time.Millisecond, "time between two new connections to the database, and between two reads of each web server")
	fs.DurationVar(&f.writeProbeEvery, "write-probe-every", time.Second, "time between two writes to each web server; attempts overlap up to -probe-timeout, so one server must do -probe-timeout over this many comments at once")
	fs.DurationVar(&f.probeTimeout, "probe-timeout", 10*time.Second, "the longest wait for one probe's answer")
	fs.StringVar(&f.harnessCommit, "harness-commit", "", "commit this loadgen was built from (required)")
	fs.StringVar(&f.intakeMerge, "intake-merge", "", "the merge that gives the servers the requirement of -intake-requirement, or "+failoverNoIntakeMerge+" where they do not hold it (required)")
	fs.StringVar(&f.intakeRule, "intake-requirement", "", "the requirement that no GitHub event of the delivery intake is lost in a failover, in the words that the result names it with (required)")
	if err := parseCommandFlags(fs, own); err != nil {
		return err
	}
	if err := f.check(fs.Args(), load); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return f.run(ctx, load)
}

func (f *failoverFlags) check(positional, load []string) error {
	required := append(f.required(), requiredFlag{"instance-file", f.instanceFile}, requiredFlag{"failover-command", f.command}, requiredFlag{"proxy-image", f.proxyImage},
		requiredFlag{"harness-commit", f.harnessCommit}, requiredFlag{"intake-merge", f.intakeMerge}, requiredFlag{"intake-requirement", f.intakeRule})
	if err := refuseMissing(required); err != nil {
		return err
	}
	for name, d := range map[string]time.Duration{"lead": f.lead, "tail": f.tail, "wait": f.wait,
		"probe-every": f.probeEvery, "write-probe-every": f.writeProbeEvery, "probe-timeout": f.probeTimeout} {
		if d <= 0 {
			return fmt.Errorf("-%s must be more than 0", name)
		}
	}
	switch {
	case f.workers <= 0:
		return errors.New("-workers must be more than 0")
	case len(positional) > 0:
		return fmt.Errorf("%q is no flag: the load's flags follow --", positional[0])
	case len(f.servers) == 0:
		return errors.New("required: -web NAME=URL, once for each web server")
	case loadFlag(load, "source") != sourceMix:
		return fmt.Errorf("the load after -- must be -source %s", sourceMix)
	}
	for _, name := range []string{"out", "rate-multiple", "pg-file", "token-file", "url"} {
		if loadFlag(load, name) == "" {
			return fmt.Errorf("the load after -- needs -%s", name)
		}
	}
	if loadFlag(load, "probe") != "" {
		return errors.New("the load takes no -probe: the access probe's writes are not in the journal")
	}
	if _, err := loadWarmup(load); err != nil {
		return err
	}
	if loadFlag(load, "window-end-file") != "" {
		return errors.New("-window-end-file is this command's own: it ends the load")
	}
	schedule, err := loadSchedule(load)
	if err != nil || schedule == nil {
		return err
	}
	if whole := f.lead + f.wait + f.tail; whole > schedule.Planned {
		return fmt.Errorf("the load's -duration %s is under -lead, -wait and -tail together (%s), so it could end before the servers serve again", schedule.Planned, whole)
	}
	return nil
}

func loadSchedule(load []string) (*failoverSchedule, error) {
	if loadFlag(load, "schedule") == "" {
		return nil, nil
	}
	given := map[string]string{"schedule-start-minute": "0", "duration": loadDurationDefault.String()}
	var args []string
	for _, name := range []string{"schedule", "schedule-start-minute", "duration", "mix", "mix-hour"} {
		if value := loadFlag(load, name); value != "" && (name != "mix-hour" || value != mixHourPeak) {
			given[name], args = value, append(args, "-"+name+"="+value)
		}
	}
	if err := runScheduleCheck(args, io.Discard); err != nil {
		return nil, err
	}
	in, err := readMixSchedule(given["schedule"])
	if err != nil {
		return nil, err
	}
	start, err := strconv.Atoi(given["schedule-start-minute"])
	if err != nil {
		return nil, fmt.Errorf("the load's -schedule-start-minute: %w", err)
	}
	planned, err := time.ParseDuration(given["duration"])
	if err != nil {
		return nil, fmt.Errorf("the load's -duration: %w", err)
	}
	return &failoverSchedule{Name: in.name, SHA256: in.sha256, Hour: in.doc.Hour, StartMinute: start, Planned: planned}, nil
}

func loadWarmup(load []string) (time.Duration, error) {
	text := loadFlag(load, "warmup")
	if text == "" {
		return loadWarmupDefault, nil
	}
	warmup, err := time.ParseDuration(text)
	if err != nil {
		return 0, fmt.Errorf("the load's -warmup: %w", err)
	}
	return warmup, nil
}

func loadFlag(args []string, name string) string {
	found := ""
	for i, arg := range args {
		given, value, hasValue, ok := flagIn(arg)
		switch {
		case !ok || given != name:
		case hasValue:
			found = value
		case i+1 < len(args):
			found = args[i+1]
		}
	}
	return found
}

type failoverRun struct {
	failoverFlags
	lg      *log.Logger
	record  *failoverRecord
	direct  *pgx.ConnConfig
	proxied *pgx.ConnConfig
	earlier *pgx.ConnConfig
	token   string
	issues  []string
	journal *writeJournal
	later   *failoverProbes
}

func (f failoverFlags) run(ctx context.Context, load []string) error {
	if err := os.MkdirAll(f.out, 0o700); err != nil {
		return err
	}
	r := &failoverRun{failoverFlags: f, lg: newLogger("failover", os.Stderr), record: &failoverRecord{HarnessCommit: f.harnessCommit, IntakeMerge: f.intakeMerge, IntakeRule: f.intakeRule, Workers: f.workers, ProxyImage: f.proxyImage}}
	if err := r.preflight(ctx, load); err != nil {
		return fmt.Errorf("refused before the load: %w", err)
	}
	var err error
	if r.record.Load.Schedule, err = loadSchedule(load); err != nil {
		return err
	}
	if s := r.record.Load.Schedule; s != nil {
		s.PlannedMinute = s.StartMinute + int((f.lead+failoverProbesLead)/time.Minute)
	}
	if r.journal, err = openWriteJournal(f.out); err != nil {
		return err
	}
	r.record.judge()
	if err := r.record.save(f.out); err != nil {
		return err
	}
	r.drive(ctx, load)
	if err := r.journal.finish(); err != nil {
		r.record.JournalError = err.Error()
	}
	r.record.judge()
	if err := r.record.save(f.out); err != nil {
		return err
	}
	return settleFailover(context.WithoutCancel(ctx), r.lg, f.out, r.record, r.proxied, r.earlier, f.failoverMatchFlags)
}

func (r *failoverRun) preflight(ctx context.Context, load []string) error {
	ctx, cancel := context.WithTimeout(ctx, failoverPreflightWait)
	defer cancel()
	if _, err := os.Stat(filepath.Join(r.out, journalAcknowledgedFile)); err == nil {
		return fmt.Errorf("%s holds the journal of another run", r.out)
	}
	direct, databases, err := r.target.open(ctx)
	if err != nil {
		return err
	}
	r.direct = direct
	r.record.Databases = databases
	if err := r.target.alone(databases); err != nil {
		return err
	}
	if err := r.readInstance(); err != nil {
		return err
	}
	if r.earlier, _, err = r.failoverMatchFlags.earlier.open(ctx); err != nil {
		return fmt.Errorf("the control's earlier copy: %w", err)
	}
	if err := proveProxyInstance(ctx, direct.ConnString(), r.proxyAddress, r.lg); err != nil {
		return err
	}
	if r.proxied, err = proxyConfig(direct.ConnString(), r.proxyAddress); err != nil {
		return err
	}
	var loadDSN string
	if err := readCredentials(credentialFile{"-pg", "-pg-file", loadFlag(load, "pg-file"), &loadDSN},
		credentialFile{"-token", "-token-file", loadFlag(load, "token-file"), &r.token}); err != nil {
		return err
	}
	loads, err := pgx.ParseConfig(loadDSN)
	if err != nil {
		return errors.New("the load's -pg-file does not parse")
	}
	if loads.Host != r.proxied.Host || loads.Port != r.proxied.Port {
		return fmt.Errorf("the load's -pg-file names %s:%d and not the Auth Proxy at %s", loads.Host, loads.Port, r.proxyAddress)
	}
	if err := r.readServers(ctx); err != nil {
		return err
	}
	return r.chooseIssues(ctx)
}

func (r *failoverRun) readInstance() error {
	text, err := os.ReadFile(r.instanceFile)
	if err != nil {
		return err
	}
	var instance map[string]any
	if err := json.Unmarshal(text, &instance); err != nil {
		return fmt.Errorf("read -instance-file: %w", err)
	}
	if instance["name"] != r.target.instance {
		return fmt.Errorf("-instance-file describes %v and not %s", instance["name"], r.target.instance)
	}
	if kind := instance["availabilityType"]; kind != failoverRegional {
		return fmt.Errorf("instance %s is %v and not %s: it has no standby to fail over to", r.target.instance, kind, failoverRegional)
	}
	r.record.Instance = map[string]any{}
	for _, field := range failoverInstanceFields {
		if value, ok := instance[field]; ok {
			r.record.Instance[field] = value
		}
	}
	return nil
}

func (r *failoverRun) readServers(ctx context.Context) error {
	for _, server := range r.servers {
		status, body, err := guardGet(ctx, http.DefaultClient, server.url+"/healthz", "")
		var health struct {
			DB     bool   `json:"db"`
			Commit string `json:"commit"`
		}
		if err == nil && (status != http.StatusOK || json.Unmarshal(body, &health) != nil || !health.DB) {
			err = fmt.Errorf("GET /healthz answered %d %s", status, trunc(body))
		}
		if err != nil {
			return fmt.Errorf("web server %s: %w", server.name, err)
		}
		commit := cmp.Or(health.Commit, "unknown")
		if r.record.ServerCommit != "" && r.record.ServerCommit != commit {
			return fmt.Errorf("web server %s serves commit %s and another serves %s", server.name, commit, r.record.ServerCommit)
		}
		r.record.ServerCommit = commit
	}
	return nil
}

func (r *failoverRun) chooseIssues(ctx context.Context) error {
	conn, err := pgx.ConnectConfig(ctx, r.proxied)
	if err != nil {
		return fmt.Errorf("connect through the Auth Proxy: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	rows, err := conn.Query(ctx, `select key from public.issues where closed_at is null order by created_at desc, key limit $1`, failoverIssueTries)
	if err != nil {
		return err
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	a := newAPI(r.servers[0].url, r.token, 1)
	defer a.client.CloseIdleConnections()
	for _, key := range keys {
		if len(r.issues) == max(failoverProbeIssues, len(r.servers)) {
			break
		}
		if a.call(ctx, http.MethodGet, "/api/v1/issues/"+key, who{}, nil).ok() {
			r.issues = append(r.issues, key)
		}
	}
	if len(r.issues) < len(r.servers) {
		return fmt.Errorf("web server %s serves %d of the newest %d open issues, and the write probes need %d", r.servers[0].name, len(r.issues), len(keys), len(r.servers))
	}
	return nil
}

func (r *failoverRun) drive(ctx context.Context, load []string) {
	windowEnd := filepath.Join(r.out, failoverWindowEnd)
	r.record.Load.Multiple, r.record.Load.Began = loadFlag(load, "rate-multiple"), time.Now().UTC()
	loadEnded := make(chan error, 1)
	go func() {
		loadEnded <- runLoadJournaled(append(slices.Clone(load), "-window-end-file", windowEnd), r.journal)
	}()
	warmup, _ := loadWarmup(load)
	cut := r.failOver(ctx, loadEnded, warmup+r.lead)
	if cut == nil {
		r.record.Load.Asked = time.Now().UTC()
		if r.later != nil {
			cut = r.wholeWindow(ctx, loadEnded)
		}
	}
	if cut != nil {
		r.record.Interrupted = cut.why
	}
	var err error
	if cut != nil && cut.over {
		err = cut.err
	} else {
		if err := os.WriteFile(windowEnd, nil, 0o600); err != nil {
			r.lg.Printf("ending the load: %v", err)
		}
		err = <-loadEnded
		if cut != nil {
			err = errors.Join(cut.err, err)
		}
	}
	r.record.Load.Ended = time.Now().UTC()
	if !r.record.Times.Started.IsZero() {
		r.readWindowEnd(ctx)
	}
	if err != nil {
		r.record.Load.Error = err.Error()
	}
	r.readLoad(filepath.Join(loadFlag(load, "out"), "summary.json"))
	if r.later != nil {
		r.later.stop()
		r.later.wg.Wait()
		r.record.Later = joinFailures(r.record.Later, r.later.failures(r.record.Load.Window.End))
		r.later.findReturns(r.record.Times.Servers)
	}
}

func (r *failoverRun) readWindowEnd(ctx context.Context) {
	for _, path := range []struct {
		at    *pgx.ConnConfig
		times *databaseTimes
	}{{r.direct, &r.record.Times.Direct}, {r.proxied, &r.record.Times.Proxied}} {
		one, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.probeTimeout)
		server, err := readDatabaseServer(one, path.at)
		cancel()
		if err != nil {
			path.times.WindowEndError = err.Error()
			continue
		}
		path.times.WindowEnd = &server
	}
}

func (r *failoverRun) wholeWindow(ctx context.Context, loadEnded <-chan error) *cutShort {
	r.lg.Printf("the load goes on to the end of its schedule's window")
	cut := &cutShort{}
	select {
	case cut.err = <-loadEnded:
		cut.over = true
	case <-ctx.Done():
		cut.err = ctx.Err()
	}
	// The signal stops the probes, so the load's last seconds have none even where its end is seen first.
	if ctx.Err() != nil {
		cut.why = "the run was stopped before the load's end"
	}
	return cut
}

type cutShort struct {
	why  string
	err  error
	over bool
}

func (r *failoverRun) failOver(run context.Context, loadEnded <-chan error, lead time.Duration) *cutShort {
	ctx, stop := context.WithCancel(run)
	defer stop()
	pause := func(until <-chan struct{}, bound time.Duration, before string) *cutShort {
		timer := time.NewTimer(bound)
		defer timer.Stop()
		select {
		case err := <-loadEnded:
			return &cutShort{why: "the load ended before " + before, err: err, over: true}
		case <-ctx.Done():
			return &cutShort{why: "the run was stopped before " + before, err: ctx.Err()}
		case <-timer.C:
		case <-until:
		}
		return nil
	}
	if end := pause(r.journal.firstAcknowledged, failoverFirstWait, "its first acknowledged write"); end != nil {
		return end
	}
	if r.journal.acknowledged.Load() == 0 {
		return &cutShort{why: fmt.Sprintf("the load had no write acknowledged in %s", failoverFirstWait)}
	}
	r.lg.Printf("the load writes; the failover starts in %s", lead)
	if end := pause(nil, lead, "the failover"); end != nil {
		return end
	}

	before, err := readDatabaseServer(ctx, r.direct)
	if err != nil {
		return &cutShort{why: "the database refused a connection before the failover", err: err}
	}
	behindProxy, err := readDatabaseServer(ctx, r.proxied)
	if err != nil {
		return &cutShort{why: "the database refused a connection through the Auth Proxy before the failover", err: err}
	}
	cfg := probeConfig{direct: r.direct, proxied: r.proxied, before: before, behindProxy: behindProxy, servers: r.servers, issues: r.issues, token: r.token,
		every: r.probeEvery, writeEvery: r.writeProbeEvery, timeout: r.probeTimeout, journal: r.journal, markerPrefix: newMarkerNonce(), written: &atomic.Int64{}}
	schedule := r.record.Load.Schedule
	if schedule != nil {
		schedule.ProbeNonce = cfg.markerPrefix
	}
	probes := startFailoverProbes(ctx, cfg)
	times := failoverTimes{ServerBefore: before.Started, ProbeEvery: r.probeEvery, WriteProbeEvery: r.writeProbeEvery}
	var waited time.Time
	defer func() {
		probes.stop()
		probes.wg.Wait()
		r.record.Times = probes.read(times)
		if schedule != nil && !waited.IsZero() {
			r.record.Later = probes.databaseFailures(waited, time.Time{})
		}
	}()
	if end := pause(nil, failoverProbesLead, "the failover"); end != nil {
		return end
	}

	output, err := os.OpenFile(filepath.Join(r.out, failoverCommandLog), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return &cutShort{why: "the failover's log could not be opened", err: err}
	}
	defer output.Close()
	times.Started = time.Now().UTC()
	r.lg.Printf("starting the failover, with %d writes acknowledged", r.journal.acknowledged.Load())
	command := startFailoverCommand(ctx, r.command, io.MultiWriter(output, os.Stderr))
	for until := times.Started.Add(r.wait); !probes.read(times).complete() && time.Now().Before(until); {
		if end := pause(nil, r.probeEvery, "every web server had served again"); end != nil {
			return end
		}
		select {
		case ended := <-command:
			times.OperationRead = &ended.read
			var unread error
			times.Operation, unread = readFailoverOperation(ended.output, r.target.instance, times.Started, ended.read)
			if err := errors.Join(ended.err, unread); err != nil {
				times.Operation, times.OperationError = nil, err.Error()
			}
		default:
		}
	}
	waited = time.Now()
	r.record.Waited = waited.Sub(times.Started)
	r.lg.Printf("the wait for the failover ended after %s; the load goes on for %s", r.record.Waited.Round(time.Millisecond), r.tail)
	cut := pause(nil, r.tail, "its last "+r.tail.String()+" were over")
	if cut == nil && schedule != nil {
		r.later = startFailoverProbes(run, cfg)
	}
	return cut
}

func (r *failoverRun) readLoad(path string) {
	text, err := os.ReadFile(path)
	var sum struct {
		Requests requestsSummary `json:"requests"`
		Mix      struct {
			Entries  []mixEntryRecord  `json:"entries"`
			Schedule mixScheduleRecord `json:"schedule"`
		} `json:"mix"`
		Warmup  warmupRecord     `json:"warmup"`
		Window  windowRecord     `json:"window"`
		Minutes []minuteFailures `json:"minutes"`
	}
	if err == nil {
		err = json.Unmarshal(text, &sum)
	}
	if err != nil {
		r.record.Load.SummaryError = err.Error()
		return
	}
	r.record.Load.SentPerS, r.record.Load.Window, r.record.Load.Minutes = sum.Requests.SentPerS, sum.Window, sum.Minutes
	var mean, writes float64
	for _, e := range sum.Mix.Entries {
		mean += e.PerSecond
		if e.Kind == kindWrite {
			writes += e.PerSecond
		}
	}
	r.record.Load.OfferedPerS = mean
	if s := r.record.Load.Schedule; s != nil {
		s.WindowStart, s.Minutes = sum.Warmup.End, sum.Mix.Schedule.Minutes
		for _, e := range routesOf(sum.Mix.Entries) {
			if float64(e.Sent) < mixUnmeasuredBelow*float64(e.Offered) {
				s.Unmeasured = append(s.Unmeasured, shortEntry{Entry: e.Name, Method: e.Method, Route: e.Route, Offered: e.Offered, Sent: e.Sent})
			}
			if e.Offered < failoverRouteRequests {
				s.Rare.Offered, s.Rare.Sent = s.Rare.Offered+e.Offered, s.Rare.Sent+e.Sent
				if e.Kind == kindWrite {
					s.Rare.WritesOffered, s.Rare.WritesSent = s.Rare.WritesOffered+e.Offered, s.Rare.WritesSent+e.Sent
				}
			}
		}
		var offered int64
		for _, minute := range s.Minutes {
			offered += minute.Offered
			if minute.Sent > 0 {
				s.MinutesSent++
			}
		}
		r.record.Load.OfferedPerS = 0
		if lasted := s.lasted(sum.Window); lasted > 0 && mean > 0 {
			r.record.Load.OfferedPerS, s.WriteShare = float64(offered)/lasted.Seconds(), writes/mean
		}
	}
}

// A top-up gives a route a second entry, and each can be under a limit that the route is over.
func routesOf(entries []mixEntryRecord) (routes []mixEntryRecord) {
	for _, e := range entries {
		i := slices.IndexFunc(routes, func(r mixEntryRecord) bool { return r.Method == e.Method && r.Route == e.Route })
		if i < 0 {
			i = len(routes)
			routes = append(routes, mixEntryRecord{Name: e.Method + " " + e.Route, Method: e.Method, Route: e.Route, Kind: e.Kind})
		}
		routes[i].Offered, routes[i].Sent = routes[i].Offered+e.Offered, routes[i].Sent+e.Sent
	}
	return routes
}

func runFailoverMatch(args []string) error {
	fs := newCommandFlagSet("failover-match", "-out <dir> -instance <name> ...", fmt.Sprintf(`Judges again a run of loadgen failover from the files it left in -out: it looks for the
row of each write of the journal, runs both controls, and writes %s and %s anew.
Use it where the run died before its match, or where a control had no copy to read.

The exit status is that of loadgen failover.`, failoverReportFile, failoverRecordFile))
	var f failoverMatchFlags
	f.register(fs)
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if err := refuseMissing(f.required()); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	lg := newLogger("failover", os.Stderr)
	record, err := readFailoverRecord(f.out)
	if err != nil {
		return err
	}
	direct, _, err := f.target.open(ctx)
	if err != nil {
		return err
	}
	earlier, _, err := f.earlier.open(ctx)
	if err != nil {
		return fmt.Errorf("the control's earlier copy: %w", err)
	}
	if err := proveProxyInstance(ctx, direct.ConnString(), f.proxyAddress, lg); err != nil {
		return err
	}
	proxied, err := proxyConfig(direct.ConnString(), f.proxyAddress)
	if err != nil {
		return err
	}
	return settleFailover(ctx, lg, f.out, record, proxied, earlier, f)
}

func settleFailover(ctx context.Context, lg *log.Logger, out string, record *failoverRecord, database, earlier *pgx.ConnConfig, f failoverMatchFlags) error {
	record.Match, record.MatchError, record.Double, record.DoubleError, record.Earlier, record.EarlierError = nil, "", nil, "", nil, ""
	record.MatchedServer = nil
	if err := matchFailover(ctx, lg, out, record, database, earlier, f); err != nil {
		record.MatchError = err.Error()
	}
	record.judge()
	if err := record.save(out); err != nil {
		return err
	}
	fmt.Print(record.markdown())
	return record.exit()
}

func matchFailover(ctx context.Context, lg *log.Logger, out string, record *failoverRecord, database, earlier *pgx.ConnConfig, f failoverMatchFlags) error {
	writes, cut, err := readWriteJournal(out)
	if err != nil {
		return err
	}
	record.JournalCut = cut
	record.moments(writes)
	lg.Printf("matching %d writes with the database", len(writes))
	base, err := readEarlierCopy(ctx, earlier, writes)
	if err != nil {
		return fmt.Errorf("read the earlier copy: %w", err)
	}
	var proof *failoverLog
	if err := inDiscardedTx(ctx, database, func(tx pgx.Tx) (err error) {
		if err := tx.QueryRow(ctx, `select pg_postmaster_start_time()`).Scan(&record.MatchedServer); err != nil {
			return err
		}
		proof = record.proof()
		record.Match, err = matchJournal(ctx, tx, writes, base, proof)
		return err
	}); err != nil {
		return fmt.Errorf("match the journal: %w", err)
	}
	if record.Double, err = matchWithDouble(ctx, database, writes, base, proof, record.Match, failoverDoubleWait); err != nil {
		record.Double, record.DoubleError = nil, err.Error()
	}
	found, err := matchDatabase(ctx, earlier, writes, base, proof)
	if err != nil {
		record.EarlierError = err.Error()
		return nil
	}
	record.Earlier = &earlierControl{Instance: f.earlier.instance, Total: found.Total, Blind: blindRoutes(record.Match, found)}
	return nil
}
