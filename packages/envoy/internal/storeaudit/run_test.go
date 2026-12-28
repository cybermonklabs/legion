package storeaudit_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	grantRelease = "release"
	grantReduced = "reduced"

	hubFirst   = "first"
	hubApplied = "applied"
	hubStart   = "start"
	hubEmpty   = "empty"

	window      = 75 * time.Second
	startWindow = 120 * time.Second
	servingWait = 90 * time.Second
	sampleEvery = 2 * time.Second
	tick        = 100 * time.Millisecond
)

type run struct {
	name    string
	process process
	hub     string
	fill    []string
	kept    []string
	starts  int
	window  time.Duration
	plain   bool
	lacks   string
}

func (c *cluster) execute(t testing.TB, r run) *report {
	t.Helper()
	began := time.Now()
	tokens := t.TempDir()
	l := c.launch(t, r.process, tokens, !r.plain)
	rep := &report{
		Run: r.name, Process: r.process.name, ProgramSHA256: l.sha256(t), Settings: l.settings, user: r.process.user(),
		Hub: r.hub, Grant: grantRelease, Window: span(r.window), Lacks: r.lacks, Fill: r.fill,
	}
	grants := ""
	if r.kept != nil {
		grant, removed, err := reducedGrant(r.process.releaseGrant(), r.kept)
		if err != nil {
			t.Fatal(err)
		}
		grants = writeGrant(t, r.process.kind, grant)
		rep.Grant = fmt.Sprintf("%s less %q", grantRelease, removed)
	}
	conn := c.connect(t, 0)
	rep.Held = c.stores(t, conn)
	heard, marks := c.listen(t), c.outputMarks()
	c.elsewhere = true
	c.startCallout(t, grants, l)
	for i := range r.starts {
		rep.Starts = append(rep.Starts, c.observe(t, r, rep, l, conn, i))
	}
	c.StopCallout(t)
	c.drain(t, heard)
	c.readRecords(t, rep, heard, marks, began)
	rep.Took = span(time.Since(began))
	return rep
}

func writeGrant(t testing.TB, kind string, grant natsgrant.Permissions) string {
	t.Helper()
	raw, err := json.Marshal(grant)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, kind+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func (c *cluster) observe(t testing.TB, r run, rep *report, l *launch, conn *nats.Conn, i int) startReport {
	t.Helper()
	s := l.start(t, fmt.Sprintf("%s start %d", r.name, i+1))
	start := startReport{Began: s.began}
	var served, named, sampled time.Time
	var servedAt, read int
	bound := map[string]bool{}
	onHub := map[string]bool{}
	sample := func() {
		sampled = time.Now()
		for durable, subscribed := range c.durables(t, conn, rep.Held) {
			onHub[durable] = true
			if subscribed {
				bound[durable] = true
			}
		}
		at := time.Since(served).Round(time.Millisecond)
		if status, answer := s.call(t, http.MethodGet, l.process.readiness.path, "", nil, l.process.readiness.timeout); status < 200 || status > 299 {
			start.Unready = append(start.Unready, fmt.Sprintf("%s %s after the serving point: %d %s", l.process.readiness.path, at, status, answer))
		}
	}
	end, bounded := testwait.GiveUpAt(t)
	over := func() bool {
		switch now := time.Now(); {
		case s.exited() || bounded && !now.Before(end):
			return true
		case served.IsZero() && named.IsZero():
			return now.Sub(s.began) >= servingWait
		default:
			return now.Sub(served) >= r.window && now.Sub(named) >= r.window
		}
	}
	ticks := time.NewTicker(tick)
	defer ticks.Stop()
	for ; !over(); <-ticks.C {
		if served.IsZero() && l.serves(t, s) {
			served, servedAt = time.Now(), len(s.Output.String())
			if i == 0 {
				rep.Events = c.drive(t, r, l, s)
			}
		}
		if named.IsZero() && (r.lacks != "" || r.hub == hubEmpty) {
			output := s.Output.String()
			fresh := output[read : strings.LastIndexByte(output, '\n')+1]
			read += len(fresh)
			if namesMissing(fresh, r.lacks) {
				named = time.Now()
			}
		}
		if !served.IsZero() && !s.exited() && time.Since(sampled) >= sampleEvery {
			sample()
		}
	}
	ended := time.Now()
	if !served.IsZero() {
		start.Served, start.ServedAfter, start.ServedFor = true, span(served.Sub(s.began)), span(ended.Sub(served))
		start.KeptServing = l.serves(t, s)
	}
	if !named.IsZero() {
		start.NamedFor = span(ended.Sub(named))
	}
	exited, output := s.stop(t)
	start.Exited, start.ExitCode = exited, s.Cmd.ProcessState.ExitCode()
	if !start.Served {
		servedAt = len(output)
	}
	start.Named, start.Logged = readOutput(output, servedAt, l.process.passes)
	start.NotFound = notFoundLines(output)
	start.Durables, start.Bound = slices.Sorted(maps.Keys(onHub)), slices.Sorted(maps.Keys(bound))
	keepOutput(t, fmt.Sprintf("%s.start-%d.log", fileName(r.name), i+1), []byte(s.Output.String()))
	t.Logf("%s start %d, its output's last lines:\n%s", r.name, i+1, lastLines(s.Output.String(), 60))
	return start
}

func namesMissing(output, store string) bool {
	for line := range strings.Lines(output) {
		if stores := missingStores(line); len(stores) > 0 && (store == "" || slices.Contains(stores, store)) {
			return true
		}
	}
	return false
}

func (c *cluster) drive(t testing.TB, r run, l *launch, s *started) []eventReport {
	t.Helper()
	var reports []eventReport
	for _, event := range r.process.events {
		steps, err := event.drive(c, t, l, s)
		driven := eventReport{Name: event.name, Steps: strings.Join(steps, "; "), Judged: r.lacks == "" || r.lacks == r.process.leavesUnnamed}
		if err != nil {
			driven.Failed = err.Error()
		}
		reports = append(reports, driven)
	}
	return reports
}

func lastLines(out string, n int) string {
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}
