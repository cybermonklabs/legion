package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

const failoverProbeSession = "loadtest-failover-probe"

type failoverProbe struct {
	Sent     time.Time `json:"sent"`
	Answered time.Time `json:"answered"`
	OK       bool      `json:"ok"`
	Why      string    `json:"-"`
}

type probeLog struct {
	mu      sync.Mutex
	answers []failoverProbe
}

func (l *probeLog) add(sent time.Time, res callResult) {
	probe := failoverProbe{Sent: sent.UTC(), Answered: time.Now().UTC(), OK: res.ok()}
	if !probe.OK {
		probe.Why = answerOf(res)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.answers = append(l.answers, probe)
}

func (l *probeLog) lastFailed() (sent time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, a := range l.answers {
		if !a.OK && a.Sent.After(sent) {
			sent = a.Sent
		}
	}
	return sent
}

func (l *probeLog) firstOK(after time.Time) (first *failoverProbe) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, a := range l.answers {
		if a.OK && a.Sent.After(after) && (first == nil || a.Sent.Before(first.Sent)) {
			first = &a
		}
	}
	return first
}

func eachTick(ctx context.Context, wg *sync.WaitGroup, every time.Duration, attempt func(sent time.Time)) {
	wg.Go(func() {
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			wg.Go(func() { attempt(time.Now()) })
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	})
}

const (
	directDatabase  = "the database at its own address"
	proxiedDatabase = "the database through the Auth Proxy"

	// One operation of Cloud SQL can start PostgreSQL twice: where it did, the starts were 28 s apart.
	failoverSecondStart = time.Minute
)

type databaseServer struct {
	Read              time.Time `json:"read"`
	Started           time.Time `json:"started"`
	InRecovery        bool      `json:"in_recovery"`
	Database          string    `json:"database"`
	SynchronousCommit string    `json:"synchronous_commit"`
	SystemIdentifier  string    `json:"system_identifier"`
	Address           string    `json:"address"`
	// WALSinceRedo is what PostgreSQL would read again after a crash at this moment; nil in recovery.
	WALSinceRedo *int64 `json:"wal_since_redo_bytes"`
}

func readDatabaseServer(ctx context.Context, cfg *pgx.ConnConfig) (databaseServer, error) {
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return databaseServer{}, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	var s databaseServer
	err = conn.QueryRow(ctx, `select pg_postmaster_start_time(), pg_is_in_recovery(), current_database(), current_setting('synchronous_commit'), system_identifier::text, host(inet_server_addr()),
		case when not pg_is_in_recovery() then pg_wal_lsn_diff(pg_current_wal_lsn(), redo_lsn)::bigint end
		from pg_control_system(), pg_control_checkpoint()`).Scan(&s.Started, &s.InRecovery, &s.Database, &s.SynchronousCommit, &s.SystemIdentifier, &s.Address, &s.WALSinceRedo)
	s.Read, s.Started = time.Now().UTC(), s.Started.UTC()
	return s, err
}

type webServer struct {
	name, url string
}

type webServers []webServer

func (s *webServers) String() string { return "" }

func (s *webServers) Set(text string) error {
	name, address, ok := strings.Cut(text, "=")
	if !ok {
		return fmt.Errorf("%q is not NAME=URL", text)
	}
	if parsed, err := url.Parse(address); err != nil || parsed.Host == "" {
		return fmt.Errorf("%s names no URL of a web server", name)
	}
	if slices.ContainsFunc(*s, func(w webServer) bool { return w.name == name || w.url == address }) {
		return fmt.Errorf("web server %s is given twice", name)
	}
	*s = append(*s, webServer{name: name, url: address})
	return nil
}

type probeConfig struct {
	direct       *pgx.ConnConfig
	proxied      *pgx.ConnConfig
	before       databaseServer
	behindProxy  databaseServer
	servers      []webServer
	issues       []string
	token        string
	every        time.Duration
	writeEvery   time.Duration
	timeout      time.Duration
	journal      *writeJournal
	markerPrefix int64
	written      *atomic.Int64
}

type databaseStart struct {
	Started  time.Time `json:"started"`
	Answered time.Time `json:"first_answered"`
	Asked    time.Time `json:"last_asked"`
}

func joinStarts(starts []databaseStart, more ...databaseStart) []databaseStart {
	for _, s := range more {
		i := slices.IndexFunc(starts, func(o databaseStart) bool { return o.Started.Equal(s.Started) })
		if i < 0 {
			starts = append(starts, s)
			continue
		}
		o := &starts[i]
		if s.Answered.Before(o.Answered) {
			o.Answered = s.Answered
		}
		if s.Asked.After(o.Asked) {
			o.Asked = s.Asked
		}
	}
	return starts
}

type databaseWatch struct {
	mu       sync.Mutex
	without  []failoverProbe
	accepted *failoverProbe
	firstNew *time.Time
	starts   []databaseStart

	before, firstGood *databaseServer
}

func (d *databaseWatch) add(sent, answered time.Time, before, server databaseServer, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	probe := failoverProbe{Sent: sent.UTC(), Answered: answered.UTC(), OK: err == nil}
	if err != nil || server.Started.Equal(before.Started) {
		probe.Why = "the old server answered"
		if err != nil {
			probe.Why = err.Error()
		}
		d.without = append(d.without, probe)
		return
	}
	if d.accepted == nil || probe.Sent.Before(d.accepted.Sent) {
		d.accepted, d.firstGood = &probe, &server
	}
	if d.firstNew == nil || probe.Answered.Before(*d.firstNew) {
		d.firstNew = &probe.Answered
	}
	d.starts = joinStarts(d.starts, databaseStart{Started: server.Started.UTC(), Answered: probe.Answered, Asked: probe.Sent})
}

func (d *databaseWatch) times() databaseTimes {
	d.mu.Lock()
	defer d.mu.Unlock()
	t := databaseTimes{Accepted: d.accepted, FirstNew: d.firstNew, Starts: slices.Clone(d.starts), Before: d.before, FirstGood: d.firstGood}
	old := time.Time{}
	for _, probe := range d.without {
		if probe.OK {
			t.LastOld = later(t.LastOld, &probe.Sent)
		}
		if d.accepted == nil || probe.Sent.Before(d.accepted.Sent) {
			t.LastWithout = later(t.LastWithout, &probe.Sent)
			if probe.OK && probe.Sent.After(old) {
				old = probe.Sent
			}
		}
	}
	for _, probe := range d.without {
		if !probe.OK && probe.Sent.After(old) && (d.accepted == nil || probe.Sent.Before(d.accepted.Sent)) && (t.Refused == nil || probe.Answered.Before(*t.Refused)) {
			t.Refused = &probe.Answered
		}
	}
	return t
}

type webWatch struct {
	webServer
	reads, writes probeLog
}

func (s *webWatch) times(started time.Time) webServerTimes {
	failed := s.reads.lastFailed()
	if at := s.writes.lastFailed(); at.After(failed) {
		failed = at
	}
	times, after := webServerTimes{Name: s.name}, started.Add(-1)
	if !failed.IsZero() {
		times.LastFailed = &failed
		if failed.After(after) {
			after = failed
		}
	}
	times.Served, times.Acknowledged = s.reads.firstOK(after), s.writes.firstOK(after)
	return times
}

type failoverProbes struct {
	direct, proxied *databaseWatch
	servers         []*webWatch
	wg              sync.WaitGroup
	stop            context.CancelFunc
	ended           time.Time
}

func startFailoverProbes(ctx context.Context, cfg probeConfig) *failoverProbes {
	ctx, stop := context.WithCancel(ctx)
	p := &failoverProbes{direct: &databaseWatch{before: &cfg.before}, proxied: &databaseWatch{before: &cfg.behindProxy}, stop: stop}
	bounded := func(attempt func(context.Context, time.Time)) func(time.Time) {
		return func(sent time.Time) {
			one, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.timeout)
			defer cancel()
			attempt(one, sent)
		}
	}
	for _, database := range []struct {
		watch *databaseWatch
		at    *pgx.ConnConfig
	}{{p.direct, cfg.direct}, {p.proxied, cfg.proxied}} {
		eachTick(ctx, &p.wg, cfg.every, bounded(func(ctx context.Context, sent time.Time) {
			server, err := readDatabaseServer(ctx, database.at)
			database.watch.add(sent, time.Now(), cfg.before, server, err)
		}))
	}
	for i, server := range cfg.servers {
		watch := &webWatch{webServer: server}
		p.servers = append(p.servers, watch)
		a := newAPI(server.url, cfg.token, driverIdleConns)
		a.journal = cfg.journal
		issue := "/api/v1/issues/" + cfg.issues[i]
		var turn atomic.Int64
		eachTick(ctx, &p.wg, cfg.every, bounded(func(ctx context.Context, sent time.Time) {
			watch.reads.add(sent, a.call(ctx, http.MethodGet, issue, who{}, nil))
		}))
		eachTick(ctx, &p.wg, cfg.writeEvery, bounded(func(ctx context.Context, sent time.Time) {
			at := (i + int(turn.Add(1))*len(cfg.servers)) % len(cfg.issues)
			body := mixActor(map[string]any{"body": markerTag(cfg.markerPrefix, cfg.written.Add(1)) + " a write probe of the failover run"}, failoverProbeSession)
			watch.writes.add(sent, a.call(ctx, http.MethodPost, "/api/v1/issues/"+cfg.issues[at]+"/comments", who{}, body))
		}))
	}
	return p
}

type laterFailure struct {
	Name        string    `json:"name"`
	Failed      int       `json:"failed_probes"`
	First       time.Time `json:"first"`
	Last        time.Time `json:"last"`
	FirstReason string    `json:"first_reason"`
	LastReason  string    `json:"last_reason"`
}

func failuresOf(name string, probes []failoverProbe, from, until time.Time) []laterFailure {
	probes = slices.DeleteFunc(slices.Clone(probes), func(p failoverProbe) bool {
		return p.Sent.Before(from) || (!until.IsZero() && p.Sent.After(until))
	})
	if len(probes) == 0 {
		return nil
	}
	slices.SortFunc(probes, func(a, b failoverProbe) int { return a.Sent.Compare(b.Sent) })
	first, last := probes[0], probes[len(probes)-1]
	return []laterFailure{{Name: name, Failed: len(probes), First: first.Sent, Last: last.Sent, FirstReason: first.Why, LastReason: last.Why}}
}

func (p *failoverProbes) databaseFailures(from, until time.Time) []laterFailure {
	// The wait also lasts until the operation's answer is read, long after a path can have recovered and failed again.
	if recovered := p.ended.Add(failoverLimit); !p.ended.IsZero() && recovered.Before(from) {
		from = recovered
	}
	times := failoverTimes{Direct: p.direct.times(), Proxied: p.proxied.times()}
	second := times.secondStart()
	recovered := func(path databaseTimes) time.Time {
		for _, s := range path.Starts {
			if second != nil && !p.ended.IsZero() && s.Started.Equal(second.Started) && s.Answered.After(from) {
				return s.Answered
			}
		}
		return from
	}
	return slices.Concat(failuresOf(directDatabase, p.direct.without, recovered(times.Direct), until), failuresOf(proxiedDatabase, p.proxied.without, recovered(times.Proxied), until))
}

func (p *failoverProbes) failures(until time.Time) []laterFailure {
	failed := p.databaseFailures(time.Time{}, until)
	for _, s := range p.servers {
		without := slices.DeleteFunc(slices.Concat(s.reads.answers, s.writes.answers), func(a failoverProbe) bool { return a.OK })
		failed = append(failed, failuresOf("web server "+s.name, without, time.Time{}, until)...)
	}
	return failed
}

func joinFailures(tail, rest []laterFailure) []laterFailure {
	joined := slices.Clone(tail)
	for _, f := range rest {
		i := slices.IndexFunc(joined, func(j laterFailure) bool { return j.Name == f.Name })
		if i < 0 {
			joined = append(joined, f)
			continue
		}
		j := &joined[i]
		j.Failed += f.Failed
		if f.First.Before(j.First) {
			j.First, j.FirstReason = f.First, f.FirstReason
		}
		if f.Last.After(j.Last) {
			j.Last, j.LastReason = f.Last, f.LastReason
		}
	}
	return joined
}

func (p *failoverProbes) findReturns(servers []webServerTimes) {
	for i, watch := range p.servers {
		s := servers[i]
		if _, back := s.again(); back {
			continue
		}
		var after time.Time
		if s.LastFailed != nil {
			after = *s.LastFailed
		}
		if s.Served == nil {
			s.Served = watch.reads.firstOK(after)
		}
		if s.Acknowledged == nil {
			s.Acknowledged = watch.writes.firstOK(after)
		}
		if at, back := s.again(); back {
			servers[i].Returned = &at
		}
	}
}

type failoverEnd struct {
	earliest, latest time.Time
	by               string
}

func (t failoverTimes) end() (end failoverEnd, known bool) {
	if back := t.Direct.Accepted; back != nil {
		end, known = failoverEnd{t.Started, back.Answered, "the first connection that the database itself accepted again"}, true
		if t.Direct.LastWithout != nil && t.Direct.LastWithout.After(t.Started) {
			end.earliest = *t.Direct.LastWithout
		}
	}
	if operation, ok := t.Operation.end(); ok {
		if !known || operation.Before(end.earliest) {
			end = failoverEnd{operation, operation, "the endTime that Google gives the failover's operation"}
		} else if operation.Before(end.latest) {
			end.latest = operation
		}
		return end, true
	}
	end.earliest = t.Started
	return end, known
}

func (t failoverTimes) starts() []databaseStart {
	starts := joinStarts(slices.Clone(t.Direct.Starts), t.Proxied.Starts...)
	slices.SortFunc(starts, func(a, b databaseStart) int { return a.Started.Compare(b.Started) })
	return starts
}

func (t failoverTimes) secondStart() *databaseStart {
	if starts := t.starts(); len(starts) > 1 && starts[1].Started.Sub(starts[0].Started) <= failoverSecondStart {
		return &starts[1]
	}
	return nil
}

func (t failoverTimes) lost() time.Time {
	if t.Direct.Refused != nil {
		return *t.Direct.Refused
	}
	return t.Started
}

type databaseTimes struct {
	Refused     *time.Time      `json:"refused"`
	LastWithout *time.Time      `json:"last_without"`
	LastOld     *time.Time      `json:"old_server_last_asked"`
	Accepted    *failoverProbe  `json:"accepted"`
	FirstNew    *time.Time      `json:"new_server_first_answered"`
	Starts      []databaseStart `json:"server_starts"`

	Before         *databaseServer `json:"before"`
	FirstGood      *databaseServer `json:"first_good"`
	WindowEnd      *databaseServer `json:"window_end"`
	WindowEndError string          `json:"window_end_error,omitempty"`
}

type databasePath struct {
	name string
	databaseTimes
}

func (t failoverTimes) paths() []databasePath {
	return []databasePath{{directDatabase, t.Direct}, {proxiedDatabase, t.Proxied}}
}

type failoverTimes struct {
	Started         time.Time          `json:"started"`
	Direct          databaseTimes      `json:"direct"`
	Proxied         databaseTimes      `json:"proxied"`
	ServerBefore    time.Time          `json:"server_before"`
	Operation       *failoverOperation `json:"operation"`
	OperationRead   *time.Time         `json:"operation_read"`
	OperationError  string             `json:"operation_error,omitempty"`
	ProbeEvery      time.Duration      `json:"probe_every_ns"`
	WriteProbeEvery time.Duration      `json:"write_probe_every_ns"`
	Servers         []webServerTimes   `json:"servers"`
}

type webServerTimes struct {
	Name         string         `json:"name"`
	LastFailed   *time.Time     `json:"last_failed"`
	Served       *failoverProbe `json:"served"`
	Acknowledged *failoverProbe `json:"acknowledged"`
	Returned     *time.Time     `json:"returned_after_load,omitempty"`
}

func (s webServerTimes) again() (time.Time, bool) {
	if s.Returned != nil {
		return *s.Returned, true
	}
	if s.Served == nil || s.Acknowledged == nil {
		return time.Time{}, false
	}
	return *later(&s.Served.Answered, &s.Acknowledged.Answered), true
}

type serverReturn struct {
	server        webServerTimes
	atMost, least time.Duration
}

func (t failoverTimes) slowest() (slowest serverReturn, known bool) {
	end, ended := t.end()
	if !ended {
		return serverReturn{}, false
	}
	for _, s := range t.Servers {
		again, ok := s.again()
		if !ok {
			return serverReturn{server: s}, false
		}
		if after := max(0, again.Sub(end.earliest)); !known || after > slowest.atMost {
			slowest, known = serverReturn{s, after, max(0, again.Sub(end.latest))}, true
		}
	}
	return slowest, known
}

func (t failoverTimes) complete() bool {
	_, known := t.slowest()
	return known && t.Direct.Accepted != nil && t.Proxied.Accepted != nil && t.OperationRead != nil
}

func (p *failoverProbes) read(t failoverTimes) failoverTimes {
	t.Direct, t.Proxied, t.Servers = p.direct.times(), p.proxied.times(), nil
	for _, s := range p.servers {
		t.Servers = append(t.Servers, s.times(t.Started))
	}
	if end, known := t.end(); known {
		p.ended = end.latest
	}
	return t
}

func later(a, b *time.Time) *time.Time {
	if a == nil || (b != nil && b.After(*a)) {
		return b
	}
	return a
}

const (
	failoverOperationLine  = "operation {"
	failoverOperationClock = "sqladmin.googleapis.com"
	failoverOperationType  = "FAILOVER"
)

type failoverOperation struct {
	Clock         string  `json:"clock"`
	EndTime       *string `json:"endTime"`
	Instance      string  `json:"instance"`
	Operation     string  `json:"operation"`
	OperationType *string `json:"operationType"`
}

func (o *failoverOperation) end() (time.Time, bool) {
	if o == nil || o.EndTime == nil {
		return time.Time{}, false
	}
	end, err := time.Parse(time.RFC3339Nano, *o.EndTime)
	return end, err == nil
}

func readFailoverOperation(output, instance string, started, read time.Time) (*failoverOperation, error) {
	var lines []string
	for line := range strings.Lines(output) {
		if strings.HasPrefix(line, failoverOperationLine) {
			lines = append(lines, strings.TrimSpace(strings.TrimPrefix(line, "operation ")))
		}
	}
	if len(lines) != 1 {
		return nil, fmt.Errorf("the failover's command printed %d lines of an operation, and one operation has one", len(lines))
	}
	var o failoverOperation
	if err := json.Unmarshal([]byte(lines[0]), &o); err != nil {
		return nil, fmt.Errorf("the operation does not parse: %w", err)
	}
	end, ended := o.end()
	switch {
	case o.Clock != failoverOperationClock:
		return nil, fmt.Errorf("the operation's clock is %q and not %s", o.Clock, failoverOperationClock)
	case o.Instance != instance:
		return nil, fmt.Errorf("the operation is of the instance %q and not of %s", o.Instance, instance)
	case o.Operation == "":
		return nil, errors.New("the operation has no name")
	case o.OperationType == nil:
		return nil, errors.New("the operation has no operationType")
	case *o.OperationType != failoverOperationType:
		return nil, fmt.Errorf("the operation is a %s and not a %s", *o.OperationType, failoverOperationType)
	case o.EndTime == nil:
		return nil, errors.New("the operation has no endTime")
	case !ended:
		return nil, fmt.Errorf("the operation's endTime %q is no time", *o.EndTime)
	case end.Before(started) || end.After(read):
		return nil, fmt.Errorf("the operation's endTime %s is not between the failover's start %s and the reading of its end %s",
			*o.EndTime, started.Format(time.RFC3339Nano), read.Format(time.RFC3339Nano))
	}
	return &o, nil
}

type commandEnd struct {
	read   time.Time
	output string
	err    error
}

func startFailoverCommand(ctx context.Context, command string, output io.Writer) <-chan commandEnd {
	ended := make(chan commandEnd, 1)
	go func() {
		var printed bytes.Buffer
		cmd := exec.CommandContext(ctx, "sh", "-c", command)
		cmd.Stdout, cmd.Stderr = io.MultiWriter(&printed, output), output
		err := cmd.Run()
		ended <- commandEnd{read: time.Now().UTC(), output: printed.String(), err: err}
	}()
	return ended
}
