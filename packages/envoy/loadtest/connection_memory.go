package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/clock"
)

const connectionMemoryFile = "connection-memory.json"

// A raw sample this close to a state's edge can hold memory of the state beside it.
const memorySampleMargin = 5 * time.Second

const (
	memorySampleLate    = 2 * time.Minute
	memoryRefilledShare = 4
)

type connectionMemory struct {
	Project    string                 `json:"project,omitempty"`
	Instance   string                 `json:"instance,omitempty"`
	QuotaBytes float64                `json:"quota_bytes,omitempty"`
	HugePages  *hugePages             `json:"huge_pages,omitempty"`
	Hour       *connectionMemoryHour  `json:"hour,omitempty"`
	Split      *connectionMemorySplit `json:"split,omitempty"`
}

type connectionMemoryHour struct {
	Group        string                    `json:"group"`
	At           time.Time                 `json:"at"`
	Sessions     int                       `json:"sessions"`
	Pools        map[string]int            `json:"pools"`
	DropMiB      *float64                  `json:"drop_mib,omitempty"`
	MiB          *float64                  `json:"mib,omitempty"`
	Why          string                    `json:"why,omitempty"`
	FileCache    *connectionMemoryCache    `json:"file_cache,omitempty"`
	FileCacheWhy string                    `json:"file_cache_why,omitempty"`
	States       []connectionMemoryReading `json:"states,omitempty"`
}

type connectionMemoryCache struct {
	At    time.Time `json:"at"`
	GiB   float64   `json:"gib"`
	Share float64   `json:"share"`
}

// connectionMemorySplit divides each of two drops by the sessions that went. Fresh shared sessions hide some
// of the first drop, so SharedMiB is low by what they took: SharedMiBAtMost takes each for one of the others.
type connectionMemorySplit struct {
	Group           string                    `json:"group"`
	SharedEnded     int                       `json:"shared_ended"`
	SharedFresh     int                       `json:"shared_fresh"`
	OtherSessions   int                       `json:"other_sessions"`
	Sessions        int                       `json:"sessions"`
	SharedMiB       *float64                  `json:"shared_mib,omitempty"`
	SharedMiBAtMost *float64                  `json:"shared_mib_at_most,omitempty"`
	SharedWhy       string                    `json:"shared_why,omitempty"`
	OtherMiB        *float64                  `json:"other_mib,omitempty"`
	OtherWhy        string                    `json:"other_why,omitempty"`
	MiB             *float64                  `json:"mib,omitempty"`
	Why             string                    `json:"why,omitempty"`
	States          []connectionMemoryReading `json:"states,omitempty"`
}

type connectionMemoryReading struct {
	Name    string    `json:"name"`
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
	Samples int       `json:"samples"`
	UsedMiB *float64  `json:"used_mib,omitempty"`
	why     string
}

func memoryReadingOf(readings []connectionMemoryReading, name string) connectionMemoryReading {
	if i := slices.IndexFunc(readings, func(r connectionMemoryReading) bool { return r.Name == name }); i >= 0 {
		return readings[i]
	}
	return connectionMemoryReading{Name: name, why: "the step holds no state " + name}
}

// memoryDrop is what the instance's memory in use fell by from a state to a later one, shared buffers, which
// stay in use in both, cancelling out.
func memoryDrop(from, to connectionMemoryReading) (float64, string) {
	if why := cmp.Or(from.why, to.why); why != "" {
		return 0, why
	}
	drop := *from.UsedMiB - *to.UsedMiB
	if drop <= 0 {
		return 0, fmt.Sprintf("the memory in use did not fall from %s (%.0f MiB) to %s (%.0f MiB)", from.Name, *from.UsedMiB, to.Name, *to.UsedMiB)
	}
	return drop, ""
}

func memoryEach(drop float64, sessions int, why string) (*float64, string) {
	switch {
	case why != "":
		return nil, why
	case sessions == 0:
		return nil, "no session went"
	}
	return new(drop / float64(sessions)), ""
}

// memoryParts is the instance's memory by component: usage, what its processes hold, shared buffers among
// it; cache, the operating system's file cache; and free.
type memoryParts map[string][]cloudsqlPoint

var memoryPartNames = []string{"usage", "cache", "free"}

// shares gives the parts in use and in the file cache of all three together, over the samples that keep takes.
func (m memoryParts) shares(keep func(at time.Time) bool) (used, cache float64, samples int) {
	means := map[string]float64{}
	for i, name := range memoryPartNames {
		sum, n := 0.0, 0
		for _, p := range m[name] {
			if keep(p.At) {
				sum, n = sum+p.Value, n+1
			}
		}
		if n == 0 {
			return 0, 0, 0
		}
		means[name] = sum / float64(n)
		if i == 0 || n < samples {
			samples = n
		}
	}
	all := means["usage"] + means["cache"] + means["free"]
	if all <= 0 {
		return 0, 0, 0
	}
	return means["usage"] / all, means["cache"] / all, samples
}

type memoryReader struct {
	api, project, instance string
	tokens                 oauth2.TokenSource
	now                    func() time.Time
}

func (r memoryReader) parts(ctx context.Context, aligner string, from, to time.Time) (memoryParts, float64, error) {
	databaseID := cloudsqlDatabaseID(r.project, r.instance)
	series, err := readCloudSQLSeriesBy(ctx, shortClient, r.api, r.tokens, r.project, cloudsqlMemoryComponentsMetric, aligner, databaseID, cloudsqlMemoryComponentLabel, from, to)
	if err != nil {
		return nil, 0, err
	}
	parts := memoryParts{}
	for name, points := range series {
		parts[strings.ToLower(name)] = points
	}
	quota, err := readCloudSQLSeries(ctx, shortClient, r.api, r.tokens, r.project, cloudsqlMemoryQuotaMetric, aligner, databaseID, from, to)
	if err != nil {
		return nil, 0, err
	}
	bytes, ok := maxOfPoints(quota)
	if !ok {
		return nil, 0, errNoCloudSQLSample(cloudsqlMemoryQuotaMetric, databaseID, from, to)
	}
	return parts, bytes, nil
}

func (r memoryReader) hour(ctx context.Context, states []connectionMemoryState, windowEnd time.Time) (*connectionMemoryHour, float64, error) {
	if len(states) == 0 || len(states[0].Counts) == 0 {
		return nil, 0, errors.New("the measured step's " + connectionMemoryStatesFile + " holds no count of Dispatch's sessions")
	}
	end := states[len(states)-1].To
	to := end.Add(memorySampleLate)
	if now := r.now(); now.Before(to) {
		to = now
	}
	parts, quota, err := r.parts(ctx, "", windowEnd.Add(-memorySampleLate), to)
	if err != nil {
		return nil, 0, err
	}
	if !slices.ContainsFunc(parts["usage"], func(p cloudsqlPoint) bool { return !p.At.Before(end) }) {
		return nil, 0, fmt.Errorf("%w: no sample of %s follows %s, the end of the step's last state", errMonitoringLate, cloudsqlMemoryComponentsMetric, end.UTC().Format(time.RFC3339))
	}
	count := states[0].Counts[0]
	h := &connectionMemoryHour{Group: count.group(), At: count.At, Sessions: count.total(), Pools: map[string]int{}}
	for pool, sessions := range count.Pools {
		h.Pools[pool] = len(sessions)
	}
	for _, s := range states {
		reading := connectionMemoryReading{Name: s.Name, From: s.From, To: s.To}
		used, _, samples := parts.shares(func(at time.Time) bool {
			return !at.Before(s.From.Add(memorySampleMargin)) && !at.After(s.To.Add(-memorySampleMargin))
		})
		if reading.Samples = samples; samples > 0 {
			reading.UsedMiB = new(mib(used * quota))
		} else {
			reading.why = fmt.Sprintf("no sample lies 5 s inside %s, from %s to %s", s.Name, s.From.UTC().Format(time.RFC3339), s.To.UTC().Format(time.RFC3339))
		}
		h.States = append(h.States, reading)
	}
	drop, why := memoryDrop(memoryReadingOf(h.States, memoryStateDrain), memoryReadingOf(h.States, memoryStateStopped))
	if h.MiB, h.Why = memoryEach(drop, h.Sessions, why); h.Why == "" {
		h.DropMiB = new(drop)
	}
	var last time.Time
	for _, p := range parts["cache"] {
		if p.At.After(windowEnd.Add(-memorySampleLate)) && !p.At.After(windowEnd) {
			last = p.At
		}
	}
	if _, cache, samples := parts.shares(last.Equal); samples > 0 {
		h.FileCache = &connectionMemoryCache{At: last, GiB: cache * quota / (1 << 30), Share: cache}
	} else {
		h.FileCacheWhy = fmt.Sprintf("no sample lies in the %s before the window's end at %s", memorySampleLate, windowEnd.UTC().Format(time.RFC3339))
	}
	return h, quota, nil
}

func (r memoryReader) minutes(ctx context.Context, states []connectionMemoryState) ([]connectionMemoryReading, float64, error) {
	if len(states) == 0 {
		return nil, 0, nil
	}
	parts, quota, err := r.parts(ctx, cloudsqlAlignMean, states[0].From.Truncate(time.Minute), states[len(states)-1].To.Truncate(time.Minute))
	if err != nil {
		return nil, 0, err
	}
	var readings []connectionMemoryReading
	for _, s := range states {
		reading := connectionMemoryReading{Name: s.Name, From: s.From, To: s.To}
		first := wholeMinuteFrom(s.From).Add(cloudsqlAlignment)
		for at := first; !at.After(s.To); at = at.Add(cloudsqlAlignment) {
			if _, _, held := parts.shares(at.Equal); held == 0 {
				return nil, 0, fmt.Errorf("%w: no whole sample of %s for the minute to %s of %s", errMonitoringLate, cloudsqlMemoryComponentsMetric, at.UTC().Format(time.RFC3339), s.Name)
			}
		}
		used, _, samples := parts.shares(func(at time.Time) bool { return !at.Before(first) && !at.After(s.To) })
		if reading.Samples = samples; samples > 0 {
			reading.UsedMiB = new(mib(used * quota))
		} else {
			reading.why = fmt.Sprintf("%s holds no whole minute, from %s to %s", s.Name, s.From.UTC().Format(time.RFC3339), s.To.UTC().Format(time.RFC3339))
		}
		readings = append(readings, reading)
	}
	return readings, quota, nil
}

func connectionMemorySplitOf(states []connectionMemoryState, readings []connectionMemoryReading) *connectionMemorySplit {
	counts := map[string][]sessionCount{}
	for _, s := range states {
		counts[s.Name] = s.Counts
	}
	last := func(name string) sessionCount {
		if c := counts[name]; len(c) > 0 {
			return c[len(c)-1]
		}
		return sessionCount{}
	}
	before, after := last(memoryStateStepEnd), last(memoryStateSharedEnded)
	p := &connectionMemorySplit{Group: before.group(), Sessions: before.total(), OtherSessions: after.total() - len(after.shared()), States: readings}
	for i, c := range counts[memoryStateSharedEnded] {
		if i == 0 {
			p.SharedEnded = len(sessionsWithout(before.shared(), c.shared()))
		}
		p.SharedFresh = max(p.SharedFresh, len(sessionsWithout(c.shared(), before.shared())))
	}
	stepEnd, sharedEnded, stopped := memoryReadingOf(readings, memoryStateStepEnd), memoryReadingOf(readings, memoryStateSharedEnded), memoryReadingOf(readings, memoryStateStopped)
	all, why := memoryDrop(stepEnd, stopped)
	p.MiB, p.Why = memoryEach(all, p.Sessions, why)
	if memoryRefilledShare*p.SharedFresh > p.SharedEnded && p.SharedFresh > 0 {
		p.SharedWhy = fmt.Sprintf("the shared pool filled again with %d fresh sessions, more than a quarter of the %d ended", p.SharedFresh, p.SharedEnded)
		p.OtherWhy = p.SharedWhy
		return p
	}
	second, why := memoryDrop(sharedEnded, stopped)
	p.OtherMiB, p.OtherWhy = memoryEach(second, after.total(), why)
	first, why := memoryDrop(stepEnd, sharedEnded)
	if p.SharedMiB, p.SharedWhy = memoryEach(first, p.SharedEnded, why); p.SharedMiB != nil && p.OtherMiB != nil {
		p.SharedMiBAtMost = new((first + float64(p.SharedFresh)**p.OtherMiB) / float64(p.SharedEnded))
	}
	return p
}

func (r memoryReader) read(ctx context.Context, measured, split *connectionMemoryStates, windowEnd time.Time) (connectionMemory, error) {
	f := connectionMemory{Project: r.project, Instance: r.instance}
	if measured != nil {
		h, quota, err := r.hour(ctx, measured.States, windowEnd)
		if err != nil {
			return f, err
		}
		f.HugePages, f.Hour, f.QuotaBytes = measured.HugePages, h, quota
	}
	if split != nil {
		readings, quota, err := r.minutes(ctx, split.States)
		if err != nil {
			return f, err
		}
		f.Split, f.QuotaBytes = connectionMemorySplitOf(split.States, readings), max(f.QuotaBytes, quota)
	}
	return f, nil
}

func runConnectionMemory(args []string) error {
	return connectionMemoryCommand(args, googleTokenSource)
}

func connectionMemoryCommand(args []string, tokenSource func(context.Context) (oauth2.TokenSource, error)) error {
	fs := newCommandFlagSet("connection-memory", "-step <step dir> -project <project> -instance <name> [-out <file>]",
		`Reads what one of Dispatch's database sessions takes of a shape run's instance, and what is left for the file
cache, from Cloud Monitoring (`+cloudsqlMemoryComponentsMetric+` and
`+cloudsqlMemoryQuotaMetric+`) as this process's Google identity, and writes
`+connectionMemoryFile+`. No verdict reads it.

hour, from the step's `+connectionMemoryStatesFile+`: Dispatch's sessions by pool as the measured step's drain
started, what the memory in use fell by from the drain to the time after the servers' stop (drop_mib), that over
the sessions (mib), and the file cache at the window's last sample. It takes the metric's samples as they are,
one a minute, that lie 5 s or more inside each state, and says how many.

split, from `+connectionMemorySplitStatesFile+`, a run with --connection-memory-split: the first drop over the
shared pool's sessions that went (shared_mib), the second over the other pools' and the shared pool's that were
there by then (other_mib), and both over all sessions (mib), by the whole minutes inside each state. Fresh shared
sessions (shared_fresh) hide some of the first drop: shared_mib_at_most takes each for one of the others. Where
more than a quarter of the ended came again, only the mean of all is given.

huge_pages, from `+connectionMemoryStatesFile+` too: the instance's huge_pages_status, or why it was not read (error).
Without huge pages the page tables of each session are part of what one takes.

A figure that cannot be given has its why beside it.`)
	step := fs.String("step", "", "the run's directory, with the states of its sessions' memory and meta.json (required)")
	project := fs.String("project", "", "the Google project of the run's instance (required)")
	instance := fs.String("instance", "", "the run's Cloud SQL instance (required)")
	out := fs.String("out", "", "where the JSON is written (default <step>/"+connectionMemoryFile+")")
	api := fs.String("api", cloudsqlMonitoringBase, "Cloud Monitoring's base URL, for a test server")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *step == "":
		return errors.New("-step is required: the run's directory")
	case *project == "":
		return errors.New("-project is required: the Google project of the run's instance")
	case *instance == "":
		return errors.New("-instance is required: the run's Cloud SQL instance")
	}
	var measured, split *connectionMemoryStates
	var end, windowEnd time.Time
	for name, into := range map[string]**connectionMemoryStates{connectionMemoryStatesFile: &measured, connectionMemorySplitStatesFile: &split} {
		states, found, err := readStepFile[connectionMemoryStates](filepath.Join(*step, name), "states", "the states of the sessions' memory", true)
		if err != nil {
			return err
		}
		if !found {
			continue
		}
		*into = &states
		for _, s := range states.States {
			end = maxTime(end, s.To)
		}
	}
	if measured == nil && split == nil {
		return fmt.Errorf("-step %s holds neither %s nor %s", *step, connectionMemoryStatesFile, connectionMemorySplitStatesFile)
	}
	if measured != nil {
		var err error
		if _, windowEnd, _, err = readStepWindow(*step); err != nil {
			return err
		}
	}
	ctx := context.Background()
	tokens, err := tokenSource(ctx)
	if err != nil {
		return err
	}
	c := clock.Real()
	var f connectionMemory
	if err := readMonitoring(ctx, c, end, func() (err error) {
		f, err = memoryReader{api: *api, project: *project, instance: *instance, tokens: tokens, now: c.Now}.read(ctx, measured, split, windowEnd)
		return err
	}); err != nil {
		return err
	}
	path := cmp.Or(*out, filepath.Join(*step, connectionMemoryFile))
	if err := writeIndentedJSON(path, f); err != nil {
		return err
	}
	logger := newLogger("connection-memory")
	each := func(v *float64, why string) string {
		if v == nil {
			return "none (" + why + ")"
		}
		return fmt.Sprintf("%.0f MiB", *v)
	}
	if h := f.Hour; h != nil {
		logger.Printf("%d sessions of Dispatch at the hour's end, for one %s", h.Sessions, each(h.MiB, h.Why))
	}
	if p := f.Split; p != nil {
		logger.Printf("the split: one %s session %s, one other %s, one of all %s", p.Group, each(p.SharedMiB, p.SharedWhy), each(p.OtherMiB, p.OtherWhy), each(p.MiB, p.Why))
	}
	logger.Printf("wrote %s", path)
	return nil
}
