package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/clock"
	"golang.org/x/oauth2"
)

const (
	linkDirect, linkProxy                    = "direct", "proxy"
	linkIdle, linkLarge, linkSmall, linkWork = "idle", "large", "small", "work"
	linkCostFileName                         = "link-cost.json"
)

// linkLoads are answers that the server makes itself, over no table, so neither the disk nor the cache
// is in what they cost: 1 MB, 1 kB, and a second of arithmetic with nothing to send.
var linkLoads = map[string]string{
	linkIdle:  "",
	linkLarge: `select repeat('x', 100000) from generate_series(1, 10)`,
	linkSmall: `select repeat('x', 1000)`,
	linkWork:  serverSpeedSQL,
}

type linkPhase struct {
	Route    string    `json:"route"`
	Load     string    `json:"load"`
	Start    time.Time `json:"start"`
	End      time.Time `json:"end"`
	Conns    int       `json:"conns"`
	RatePerS float64   `json:"rate_per_s"`
	Calls    int64     `json:"calls"`
	Bytes    int64     `json:"bytes"`
}

func runLinkLoad(args []string) error { return linkLoadCommand(args, os.Stdout) }

func linkLoadCommand(args []string, out io.Writer) error {
	fs := newCommandFlagSet("link-load", "-dsn-file <file> -route direct|proxy -load idle|large|small|work [-rate <n>] [-conns <n>] [-duration <d>]",
		"Sends one load at a steady rate to an instance that does nothing else, and prints when, how many calls\n"+
			"and how many bytes as JSON, one phase of what loadgen link-cost reads. Each load is an answer that the\n"+
			"server makes itself: 1 MB (large), 1 kB (small), a second of arithmetic (work) or none (idle). Send each\n"+
			"load at the same rate over each route, for at least 7 minutes, since Cloud Monitoring gives whole minutes.")
	dsnFile := fs.String("dsn-file", "", "file holding the login as a Postgres DSN, the instance's address or the proxy's (required)")
	route := fs.String("route", "", "the route that -dsn-file takes: direct or proxy (required)")
	load := fs.String("load", "", "the load: "+strings.Join(slices.Sorted(maps.Keys(linkLoads)), ", ")+" (required)")
	rate := fs.Float64("rate", 100, "how many calls a second are due over every connection together")
	conns := fs.Int("conns", 32, "how many connections send them")
	duration := fs.Duration("duration", 8*time.Minute, "how long the load is sent")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	sql, known := linkLoads[*load]
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *dsnFile == "":
		return errors.New("-dsn-file is required: the file that holds the login")
	case *route != linkDirect && *route != linkProxy:
		return fmt.Errorf("-route must be %s or %s, not %q", linkDirect, linkProxy, *route)
	case !known:
		return fmt.Errorf("-load must be one of %s, not %q", strings.Join(slices.Sorted(maps.Keys(linkLoads)), ", "), *load)
	case *rate <= 0 || *conns < 1 || *duration <= 0:
		return fmt.Errorf("-rate, -conns and -duration must be above 0, not %g, %d and %s", *rate, *conns, *duration)
	}
	dsn, err := readNeighbourDSN(*dsnFile)
	if err != nil {
		return err
	}
	phase, err := sendLinkLoad(context.Background(), dsn, sql, *rate, *conns, *duration)
	if err != nil {
		return err
	}
	phase.Route, phase.Load = *route, *load
	return json.NewEncoder(out).Encode(phase)
}

func sendLinkLoad(ctx context.Context, dsn, sql string, rate float64, conns int, duration time.Duration) (linkPhase, error) {
	var read, due, calls atomic.Int64
	cfg, err := countedConfig(dsn, &read)
	if err != nil {
		return linkPhase{}, err
	}
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	var open []*pgx.Conn
	defer func() {
		for _, c := range open {
			_ = c.Close(context.WithoutCancel(ctx))
		}
	}()
	for range conns {
		c, err := pgx.ConnectConfig(ctx, cfg)
		if err != nil {
			return linkPhase{}, fmt.Errorf("connect to the instance: %w", err)
		}
		open = append(open, c)
	}
	start, before := time.Now(), read.Load()
	end := start.Add(duration)
	var wg sync.WaitGroup
	for _, c := range open {
		wg.Go(func() {
			for sql != "" {
				at := start.Add(time.Duration(float64(due.Add(1)-1) / rate * float64(time.Second)))
				if !at.Before(end) || sleepNetwork(ctx, time.Until(at)) != nil || !time.Now().Before(end) {
					return
				}
				if err := takeServerRows(ctx, c, sql); err != nil {
					stop(fmt.Errorf("take the answer of a call: %w", err))
					return
				}
				calls.Add(1)
			}
		})
	}
	err = sleepNetwork(ctx, duration)
	wg.Wait()
	if err == nil {
		err = context.Cause(ctx)
	}
	return linkPhase{Start: start.UTC(), End: time.Now().UTC(), Conns: conns, RatePerS: rate, Calls: calls.Load(), Bytes: read.Load() - before}, err
}

// linkReading is every phase of one load over one route: means over the whole minutes inside them.
type linkReading struct {
	Route      string  `json:"route"`
	Load       string  `json:"load"`
	Minutes    int     `json:"minutes"`
	CPUPerS    float64 `json:"cpu_s_per_s"`
	AboveIdle  float64 `json:"cpu_above_idle_s_per_s"`
	CallsPerS  float64 `json:"calls_per_s"`
	TakenBytes float64 `json:"taken_bytes_per_s"`
	SentBytes  float64 `json:"sent_bytes_per_s"`
}

type linkCostFile struct {
	Project                  string         `json:"project"`
	Instance                 string         `json:"instance"`
	Phases                   []*linkReading `json:"phases"`
	ProxyCPUPerGB            *float64       `json:"proxy_cpu_s_per_gb"`
	ProxyCPUPerThousandCalls *float64       `json:"proxy_cpu_s_per_thousand_calls"`
	WorkRatio                *float64       `json:"work_proxy_over_direct"`
}

func runLinkCost(args []string) error { return linkCostCommand(args, googleTokenSource) }

func linkCostCommand(args []string, tokenSource func(context.Context) (oauth2.TokenSource, error)) error {
	fs := newCommandFlagSet("link-cost", "-phases <file>,... -project <project> -instance <name> [-out <file>]",
		`Reads from Cloud Monitoring, as this process's Google identity, the CPU of the whole instance
(cpu/usage_time, which holds the proxy's process on the instance and every session) and the bytes it sent
in each whole minute of each phase that loadgen link-load printed. It writes what the proxy costs the
instance more than a direct connection: CPU seconds for a gigabyte (proxy_cpu_s_per_gb) and for a
thousand calls (proxy_cpu_s_per_thousand_calls), solved from the loads large and small, whose bytes and
calls differ, and what the same arithmetic costs through the proxy over a direct connection
(work_proxy_over_direct). The table to post goes beside -out, with .md in place of .json.`)
	phasePaths := fs.String("phases", "", "comma-separated files, each one phase of loadgen link-load: idle once, and large, small and work over each route (required)")
	project := fs.String("project", "", "the Google project of the instance (required)")
	instance := fs.String("instance", "", "the Cloud SQL instance (required)")
	out := fs.String("out", linkCostFileName, "where the file is written, a name ending in .json")
	api := fs.String("api", cloudsqlMonitoringBase, "Cloud Monitoring's base URL, for a test server")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *phasePaths == "" || *project == "" || *instance == "":
		return errors.New("-phases, -project and -instance are required")
	case !strings.HasSuffix(*out, ".json"):
		return fmt.Errorf("-out must end in .json, not %q", *out)
	}
	var phases []linkPhase
	for _, path := range strings.Split(*phasePaths, ",") {
		p, _, err := readStepFile[linkPhase](path, "phase", "loadgen link-load's output", false)
		if err != nil {
			return err
		}
		phases = append(phases, p)
	}
	if err := checkLinkPhases(phases); err != nil {
		return err
	}
	ctx := context.Background()
	tokens, err := tokenSource(ctx)
	if err != nil {
		return err
	}
	f := linkCostFile{Project: *project, Instance: *instance}
	for _, p := range phases {
		if err := readMonitoring(ctx, clock.Real(), p.End, func() error { return f.add(ctx, *api, tokens, p) }); err != nil {
			return fmt.Errorf("the phase %s over %s from %s: %w", p.Load, p.Route, stampUTC(p.Start), err)
		}
	}
	f.solve()
	if err := writeIndentedJSON(*out, f); err != nil {
		return err
	}
	return os.WriteFile(strings.TrimSuffix(*out, ".json")+".md", []byte(f.markdown()), 0o644)
}

func (p linkPhase) wholeMinutes() (from, to time.Time) {
	from, to = p.Start.Truncate(time.Minute), p.End.Truncate(time.Minute)
	if from.Before(p.Start) {
		from = from.Add(time.Minute)
	}
	return from, to
}

func checkLinkPhases(phases []linkPhase) error {
	held := map[string]bool{}
	for _, p := range phases {
		if from, to := p.wholeMinutes(); !to.After(from) {
			return fmt.Errorf("the phase %s over %s holds no whole minute, from %s to %s", p.Load, p.Route, stampUTC(p.Start), stampUTC(p.End))
		}
		held[p.Load+" over "+p.Route] = true
		if p.Load == linkIdle {
			held[linkIdle] = true
		}
	}
	want := []string{linkIdle}
	for _, load := range []string{linkLarge, linkSmall, linkWork} {
		want = append(want, load+" over "+linkDirect, load+" over "+linkProxy)
	}
	want = slices.DeleteFunc(want, func(w string) bool { return held[w] })
	if len(want) > 0 {
		return fmt.Errorf("-phases lacks %s", strings.Join(want, ", "))
	}
	return nil
}

func (f *linkCostFile) add(ctx context.Context, api string, tokens oauth2.TokenSource, p linkPhase) error {
	from, to := p.wholeMinutes()
	minutes := int(to.Sub(from) / time.Minute)
	databaseID := cloudsqlDatabaseID(f.Project, f.Instance)
	sum := func(metric string) (float64, error) {
		points, err := readCloudSQLSeries(ctx, shortClient, api, tokens, f.Project, metric, cloudsqlAlignSum, databaseID, from, to)
		if err != nil {
			return 0, err
		}
		var total float64
		held := map[int]bool{}
		for _, point := range points {
			if m, ok := minuteIndex(from, point.At); ok && m < minutes {
				held[m] = true
				total += point.Value
			}
		}
		if len(held) < minutes {
			return 0, fmt.Errorf("%w: %s holds %d of the phase's %d whole minutes", errMonitoringLate, metric, len(held), minutes)
		}
		return total, nil
	}
	cpu, err := sum(neighbourCPUUsageMetric)
	if err != nil {
		return err
	}
	sent, err := sum(cloudsqlSentBytesMetric)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(f.Phases, func(r *linkReading) bool { return r.Load == p.Load && r.Route == p.Route })
	if i < 0 {
		i = len(f.Phases)
		f.Phases = append(f.Phases, &linkReading{Route: p.Route, Load: p.Load})
	}
	r := f.Phases[i]
	before, seconds, took := float64(r.Minutes*60), float64(minutes*60), p.End.Sub(p.Start).Seconds()
	mean := func(was *float64, total float64) { *was = (*was*before + total) / (before + seconds) }
	mean(&r.CPUPerS, cpu)
	mean(&r.SentBytes, sent)
	mean(&r.CallsPerS, float64(p.Calls)/took*seconds)
	mean(&r.TakenBytes, float64(p.Bytes)/took*seconds)
	r.Minutes += minutes
	return nil
}

// solve takes the direct cost of a load at the rate that the proxy's phase reached, so a phase that fell
// behind its rate is compared by the call.
func (f *linkCostFile) solve() {
	of := func(load, route string) *linkReading {
		return f.Phases[slices.IndexFunc(f.Phases, func(r *linkReading) bool { return r.Load == load && (route == "" || r.Route == route) })]
	}
	idle := of(linkIdle, "").CPUPerS
	for _, r := range f.Phases {
		r.AboveIdle = r.CPUPerS - idle
	}
	more := func(load string) (cpu, gb, thousands float64) {
		d, p := of(load, linkDirect), of(load, linkProxy)
		return p.AboveIdle - d.AboveIdle*ratio(p.CallsPerS, d.CallsPerS), p.TakenBytes / 1e9, p.CallsPerS / 1000
	}
	largeCPU, largeGB, largeCalls := more(linkLarge)
	smallCPU, smallGB, smallCalls := more(linkSmall)
	if det := largeGB*smallCalls - smallGB*largeCalls; det != 0 {
		f.ProxyCPUPerGB = new((largeCPU*smallCalls - smallCPU*largeCalls) / det)
		f.ProxyCPUPerThousandCalls = new((largeGB*smallCPU - smallGB*largeCPU) / det)
	}
	d, p := of(linkWork, linkDirect), of(linkWork, linkProxy)
	if one := ratio(d.AboveIdle, d.CallsPerS); one > 0 && p.CallsPerS > 0 {
		f.WorkRatio = new(p.AboveIdle / p.CallsPerS / one)
	}
}

func (f *linkCostFile) markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "| Load | Route | Whole minutes | Calls/s | Taken, MB/s | Sent by the instance, MB/s | CPU, s/s | Above idle, s/s |\n| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	for _, r := range f.Phases {
		fmt.Fprintf(&b, "| %s | %s | %d | %.0f | %.1f | %.1f | %.2f | %.2f |\n", r.Load, r.Route, r.Minutes, r.CallsPerS, r.TakenBytes/1e6, r.SentBytes/1e6, r.CPUPerS, r.AboveIdle)
	}
	fmt.Fprintf(&b, "\nThe proxy costs the instance %s CPU seconds more for a gigabyte and %s for a thousand calls. The same arithmetic costs %s times as much through it.\n",
		fmtFloatPtr(f.ProxyCPUPerGB), fmtFloatPtr(f.ProxyCPUPerThousandCalls), fmtFloatPtr(f.WorkRatio))
	return b.String()
}
