package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const acceptEvery = time.Second

const (
	procNetTCP    = "/proc/net/tcp"
	procNetTCP6   = "/proc/net/tcp6"
	procNetSNMP   = "/proc/net/snmp"
	procSomaxconn = "/proc/sys/net/core/somaxconn"
	procVersion   = "/proc/version"
)

var procNetTCPFiles = []string{procNetTCP, procNetTCP6}

type acceptSampler struct {
	readFile   func(string) ([]byte, error)
	port       int
	backlogErr string
	limit      *int64
	limitErr   string
	readings   []acceptReading
	failed     int
}

type acceptReading struct {
	At               time.Time `json:"at"`
	InWindow         bool      `json:"in_window"`
	RxQueue          *int64    `json:"rx_queue"`
	TxQueue          *int64    `json:"tx_queue"`
	ActiveOpens      *int64    `json:"active_opens"`
	PassiveOpens     *int64    `json:"passive_opens"`
	ActiveOpensPerS  *float64  `json:"active_opens_per_s"`
	PassiveOpensPerS *float64  `json:"passive_opens_per_s"`
	Error            string    `json:"error,omitempty"`
}

type acceptFile struct {
	Port         int             `json:"port"`
	Limit        *int64          `json:"limit"`
	LimitSource  string          `json:"limit_source"`
	LimitError   string          `json:"limit_error,omitempty"`
	BacklogError string          `json:"backlog_error,omitempty"`
	Readings     []acceptReading `json:"readings"`
}

type acceptSummary struct {
	Port                int      `json:"port"`
	Readings            int      `json:"readings"`
	BacklogMax          *int64   `json:"backlog_max"`
	BacklogLimit        *int64   `json:"backlog_limit"`
	SecondsAboveHalf    *int     `json:"seconds_above_half"`
	BacklogError        string   `json:"backlog_error,omitempty"`
	LimitError          string   `json:"limit_error,omitempty"`
	ActiveOpensMaxPerS  *float64 `json:"active_opens_max_per_s"`
	PassiveOpensMaxPerS *float64 `json:"passive_opens_max_per_s"`
	OpensError          string   `json:"opens_error,omitempty"`
}

func newAcceptSampler(dispatchURL string) *acceptSampler {
	return newAcceptSamplerWithReader(dispatchURL, os.ReadFile)
}

func newAcceptSamplerWithReader(dispatchURL string, readFile func(string) ([]byte, error)) *acceptSampler {
	a := &acceptSampler{readFile: readFile}
	if v, err := a.readInt(procSomaxconn); err != nil {
		a.limitErr = err.Error()
	} else {
		a.limit = &v
	}
	u, err := url.Parse(dispatchURL)
	if err == nil {
		a.port, err = strconv.Atoi(u.Port())
	}
	if err != nil || a.port <= 0 {
		a.backlogErr = fmt.Sprintf("the Dispatch URL %s names no port to find its LISTEN socket by", redactURL(dispatchURL))
		return a
	}
	if why, ok := a.gvisorKernel(procVersion); ok {
		a.backlogErr = why
	}
	return a
}

func (a *acceptSampler) gvisorKernel(versionFile string) (string, bool) {
	b, err := a.readFile(versionFile)
	if err != nil || !strings.Contains(strings.ToLower(string(b)), "gvisor") {
		return "", false
	}
	return fmt.Sprintf("this kernel is gVisor (%s: %q), whose /proc/net/tcp reads every LISTEN socket's queue as 0 and lists no connection before its accept, so the accept backlog is not measured here",
		versionFile, strings.TrimSpace(string(b))), true
}

func (a *acceptSampler) readInt(path string) (int64, error) {
	b, err := a.readFile(path)
	if err != nil {
		return 0, err
	}
	v, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", path, err)
	}
	return v, nil
}

func (a *acceptSampler) loop(ctx context.Context, from, to time.Time, window knownWindow, lg *log.Logger) {
	if a.backlogErr != "" {
		lg.Printf("accept backlog: not read: %s", a.backlogErr)
	}
	a.failed = poll(ctx, from, to, acceptEvery, "accept backlog", lg, func(context.Context) error {
		now := time.Now()
		winStart, winEnd, _ := window(now)
		return a.read(now, winStart, winEnd)
	})
}

func (a *acceptSampler) read(now, winStart, winEnd time.Time) error {
	r := acceptReading{At: now, InWindow: inWindow(now, winStart, winEnd)}
	var errs []error
	if a.backlogErr == "" {
		if rx, tx, err := a.listenQueues(); err != nil {
			errs = append(errs, err)
		} else {
			r.RxQueue, r.TxQueue = &rx, &tx
		}
	}
	if b, err := a.readFile(procNetSNMP); err != nil {
		errs = append(errs, err)
	} else if active, passive, err := snmpOpens(string(b)); err != nil {
		errs = append(errs, fmt.Errorf("%s: %w", procNetSNMP, err))
	} else {
		r.ActiveOpens, r.PassiveOpens = &active, &passive
		if prev := a.lastOpens(); prev != nil {
			if dt := now.Sub(prev.At).Seconds(); dt > 0 {
				ap, pp := float64(active-*prev.ActiveOpens)/dt, float64(passive-*prev.PassiveOpens)/dt
				r.ActiveOpensPerS, r.PassiveOpensPerS = &ap, &pp
			}
		}
	}
	err := errors.Join(errs...)
	if err != nil {
		r.Error = err.Error()
	}
	a.readings = append(a.readings, r)
	return err
}

func (a *acceptSampler) lastOpens() *acceptReading {
	for i := len(a.readings) - 1; i >= 0; i-- {
		if a.readings[i].ActiveOpens != nil {
			return &a.readings[i]
		}
	}
	return nil
}

func (a *acceptSampler) listenQueues() (rx, tx int64, err error) {
	read, found := 0, false
	var errs []error
	for _, f := range procNetTCPFiles {
		b, err := a.readFile(f)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		read++
		r, t, ok, err := listenQueues(string(b), a.port)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", f, err))
			continue
		}
		if ok {
			rx, tx, found = rx+r, tx+t, true
		}
	}
	switch {
	case read == 0:
		return 0, 0, errors.Join(errs...)
	case !found:
		errs = append(errs, fmt.Errorf("no LISTEN socket on port %d in %s", a.port, strings.Join(procNetTCPFiles, " or ")))
		return 0, 0, errors.Join(errs...)
	}
	return rx, tx, nil
}

func listenQueues(text string, port int) (rx, tx int64, found bool, err error) {
	for i, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] == "sl" {
			continue
		}
		if len(fields) < 5 {
			return 0, 0, false, fmt.Errorf("line %d has %d fields, not the 5 or more of a socket: %q", i+1, len(fields), line)
		}
		if fields[3] != "0A" {
			continue
		}
		local := fields[1]
		p, err := strconv.ParseUint(local[strings.LastIndexByte(local, ':')+1:], 16, 16)
		if err != nil {
			return 0, 0, false, fmt.Errorf("line %d: local address %q: %w", i+1, local, err)
		}
		if int(p) != port {
			continue
		}
		txText, rxText, ok := strings.Cut(fields[4], ":")
		t, terr := strconv.ParseInt(txText, 16, 64)
		r, rerr := strconv.ParseInt(rxText, 16, 64)
		if !ok || terr != nil || rerr != nil {
			return 0, 0, false, fmt.Errorf("line %d: queues %q are not tx_queue:rx_queue in hex", i+1, fields[4])
		}
		rx, tx, found = rx+r, tx+t, true
	}
	return rx, tx, found, nil
}

func snmpOpens(text string) (active, passive int64, err error) {
	var names []string
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "Tcp:" {
			continue
		}
		if names == nil {
			names = fields[1:]
			continue
		}
		values := fields[1:]
		if len(values) != len(names) {
			return 0, 0, fmt.Errorf("the Tcp lines hold %d names and %d values", len(names), len(values))
		}
		got := 0
		for i, n := range names {
			var dst *int64
			switch n {
			case "ActiveOpens":
				dst = &active
			case "PassiveOpens":
				dst = &passive
			default:
				continue
			}
			if *dst, err = strconv.ParseInt(values[i], 10, 64); err != nil {
				return 0, 0, fmt.Errorf("Tcp %s: %w", n, err)
			}
			got++
		}
		if got != 2 {
			return 0, 0, fmt.Errorf("the Tcp lines name no ActiveOpens or no PassiveOpens")
		}
		return active, passive, nil
	}
	return 0, 0, fmt.Errorf("no Tcp: counters")
}

func (a *acceptSampler) file() acceptFile {
	return acceptFile{Port: a.port, Limit: a.limit, LimitSource: procSomaxconn, LimitError: a.limitErr,
		BacklogError: a.backlogErr, Readings: a.readings}
}

func (a *acceptSampler) summary() acceptSummary {
	s := acceptSummary{Port: a.port, BacklogLimit: a.limit, LimitError: a.limitErr}
	var backlogWhy, opensWhy string
	above := 0
	for _, r := range a.readings {
		if !r.InWindow {
			continue
		}
		s.Readings++
		if r.RxQueue != nil {
			if s.BacklogMax == nil || *r.RxQueue > *s.BacklogMax {
				s.BacklogMax = r.RxQueue
			}
			if a.limit != nil && 2**r.RxQueue > *a.limit {
				above++
			}
		} else if backlogWhy == "" {
			backlogWhy = r.Error
		}
		if r.ActiveOpensPerS != nil {
			if s.ActiveOpensMaxPerS == nil || *r.ActiveOpensPerS > *s.ActiveOpensMaxPerS {
				s.ActiveOpensMaxPerS = r.ActiveOpensPerS
			}
			if s.PassiveOpensMaxPerS == nil || *r.PassiveOpensPerS > *s.PassiveOpensMaxPerS {
				s.PassiveOpensMaxPerS = r.PassiveOpensPerS
			}
		} else if opensWhy == "" && r.Error != "" {
			opensWhy = r.Error
		}
	}
	if s.BacklogMax != nil && a.limit != nil {
		s.SecondsAboveHalf = &above
	}
	switch {
	case a.backlogErr != "":
		s.BacklogError = a.backlogErr
	case s.BacklogMax == nil && backlogWhy != "":
		s.BacklogError = "no reading in the window read the queue: " + backlogWhy
	case s.BacklogMax == nil:
		s.BacklogError = "no reading in the window"
	}
	switch {
	case s.ActiveOpensMaxPerS == nil && opensWhy != "":
		s.OpensError = "no two readings in the window read the opens: " + opensWhy
	case s.ActiveOpensMaxPerS == nil:
		s.OpensError = "fewer than two readings of the opens"
	}
	return s
}

func optInt64(v *int64) string {
	if v == nil {
		return "-"
	}
	return num(float64(*v), 0)
}

func (s *acceptSummary) backlogCell() string {
	if s == nil || s.BacklogMax == nil {
		return "-"
	}
	return optInt64(s.BacklogMax) + " / " + optInt64(s.BacklogLimit)
}

func (s *acceptSummary) aboveHalfCell() string {
	if s == nil || s.SecondsAboveHalf == nil {
		return "-"
	}
	return num(float64(*s.SecondsAboveHalf), 0)
}

func (s *acceptSummary) opensCell() string {
	if s == nil || s.ActiveOpensMaxPerS == nil {
		return "-"
	}
	return num(*s.ActiveOpensMaxPerS, 0) + " / " + num(*s.PassiveOpensMaxPerS, 0)
}

func (s *acceptSummary) text() string {
	t := fmt.Sprintf("port %d, %d readings in the window; backlog max / limit %s, %s s above half the limit; opens max/s active / passive %s",
		s.Port, s.Readings, s.backlogCell(), s.aboveHalfCell(), s.opensCell())
	for _, why := range []string{s.BacklogError, s.LimitError, s.OpensError} {
		if why != "" {
			t += "; " + why
		}
	}
	return t
}
