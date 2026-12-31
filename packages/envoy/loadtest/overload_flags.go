package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"path/filepath"
	"time"
)

const overloadReconnectFile = "overload-reconnect.json"

// overloadReconnect is the moment at which every live page lost its socket.
type overloadReconnect struct {
	At      time.Time `json:"at"`
	Sockets int       `json:"sockets"`
	Wanted  int       `json:"wanted"`
}

const (
	repeatsNone    = "none"
	repeatsClients = "clients"
)

type overloadFlags struct {
	fs                              *flag.FlagSet
	steps, repeats, stalls, control *string
	inflight                        *int64
	livePages                       *int
	closeLiveAt                     *time.Duration
}

func registerOverloadFlags(fs *flag.FlagSet) *overloadFlags {
	return &overloadFlags{fs: fs,
		steps: fs.String("steps", "", "with -source mix and -mix-hour HH: the window's parts as <name>=<whole minutes>m@<factor>,..., the rate of each a factor of -rate-multiple, in one run of at most an hour whose load goes on across each change; "+
			"their places go into "+overloadStepsFile),
		repeats: fs.String("repeats", repeatsNone, "with -source mix: "+repeatsClients+" sends a refused, failed or silent request again as the dispatch command and the page do, and writes each try to "+attemptsFile+"; "+repeatsNone+" sends each request once"),
		stalls: fs.String("stall", "", "with -source mix: stalls of the database inside the window, <kind>=<length>@<place in the window>,...: "+stallCommits+" has each commit wait for a standby that does not exist, "+
			stallDatabase+" freezes the proxy before Postgres; both need -proxy-control"),
		control:     fs.String("proxy-control", "", "the -control address of the loadgen proxy between Dispatch and Postgres, as http://host:port"),
		inflight:    fs.Int64("inflight-cap", 0, fmt.Sprintf("with -source mix: the most requests in flight, above which the run drops new ones (default %d)", maxRequestsInFlight)),
		livePages:   fs.Int("live-pages", -1, "with -source mix: live sockets that stand open during the whole run, in place of the mix's own mean"),
		closeLiveAt: fs.Duration("live-close-at", 0, "with -source mix: close every live socket at this place in the window, so that all of them connect again at once"),
	}
}

func (f *overloadFlags) run(fromMix, scheduled bool, duration *time.Duration) (*overloadRun, error) {
	given := map[string]bool{}
	f.fs.Visit(func(fl *flag.Flag) { given[fl.Name] = true })
	used := false
	for _, name := range []string{"steps", "repeats", "stall", "proxy-control", "inflight-cap", "live-pages", "live-close-at"} {
		if used = used || given[name]; given[name] && !fromMix {
			return nil, fmt.Errorf("-%s applies only to -source mix", name)
		}
	}
	if !used {
		return nil, nil
	}
	if *f.repeats != repeatsNone && *f.repeats != repeatsClients {
		return nil, fmt.Errorf("-repeats must be %s or %s, not %q", repeatsNone, repeatsClients, *f.repeats)
	}
	o := &overloadRun{repeats: *f.repeats == repeatsClients, inflightCap: *f.inflight, livePages: *f.livePages, closeLiveAt: *f.closeLiveAt, proxyControl: *f.control}
	if *f.steps != "" {
		if scheduled {
			return nil, errors.New("-steps cannot be used with -schedule: each sets the rate of every minute")
		}
		var err error
		if o.steps, err = parseOverloadSteps(*f.steps); err != nil {
			return nil, err
		}
		if given["duration"] && *duration != overloadLength(o.steps) {
			return nil, fmt.Errorf("-duration %s is not the length of -steps, %s", *duration, overloadLength(o.steps))
		}
		*duration = overloadLength(o.steps)
	}
	var err error
	if o.stalls, err = parseOverloadStalls(*f.stalls); err != nil {
		return nil, err
	}
	return o, o.check(*duration)
}

// schedule places the steps in the hour that -mix-hour names, on the day of the mix.
func (o *overloadRun) schedule(mixPath, hour string) (*mixScheduleInput, string, error) {
	h, err := parseMixHour(hour)
	if err != nil {
		return nil, "", err
	}
	if h < 0 {
		return nil, "", fmt.Errorf("-steps needs -mix-hour HH, not %s: the hour decides the mean rate that each factor multiplies", hour)
	}
	doc, _, err := readMixFile(mixPath)
	if err != nil {
		return nil, "", err
	}
	at := doc.Source.From.UTC().Truncate(time.Hour)
	for at.Hour() != h {
		at = at.Add(time.Hour)
	}
	return overloadSchedule(o.steps, at), hour, nil
}

func (a *api) closeAttempts() error {
	if a.attempts == nil {
		return nil
	}
	return a.attempts.close()
}

func (st *step) closeLivePages(ctx context.Context, d *dashboard) {
	o := st.cfg.overload
	if o == nil || o.closeLiveAt == 0 || !sleepUntil(ctx, st.winStart.Add(o.closeLiveAt)) {
		return
	}
	closed := overloadReconnect{At: time.Now().UTC(), Sockets: d.sockets.closeAll(), Wanted: max(0, o.livePages)}
	st.lg.Printf("live: closed %d sockets at once", closed.Sockets)
	writeJSONFile(filepath.Join(st.cfg.out, overloadReconnectFile), closed, 0o644, st.lg)
}
