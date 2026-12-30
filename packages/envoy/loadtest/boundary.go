package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	boundaryRunLimit  = 80 * time.Second
	boundaryPipeLimit = time.Second
)

type boundaryState struct {
	DispatchCommit string          `json:"dispatch_commit"`
	Helper         boundaryHelper  `json:"helper"`
	Process        boundaryProcess `json:"dispatch_process"`
	Start          boundaryReading `json:"start"`
	End            boundaryReading `json:"end"`
	Log            boundaryLog     `json:"log"`
}

type boundaryHelper struct {
	DispatchCommit      string   `json:"dispatch_commit"`
	SourceSHA256        string   `json:"source_sha256"`
	BinarySHA256        *string  `json:"binary_sha256"`
	GoVersion           *string  `json:"go_version"`
	CoverageReportPools []string `json:"coverage_report_pools"`
	CoveragePoolsError  string   `json:"coverage_report_pools_error,omitempty"`
	Error               string   `json:"error,omitempty"`
}

type boundaryProcess struct {
	PID         int             `json:"pid"`
	Roles       *processSetting `json:"DISPATCH_ROLES"`
	VersionPass *processSetting `json:"DISPATCH_VERSION_PASS"`
	Error       string          `json:"error,omitempty"`
}

type processSetting struct {
	Set   bool    `json:"set"`
	Value *string `json:"value"`
}

type boundaryReading struct {
	DueAt      time.Time  `json:"due_at"`
	StartedAt  *time.Time `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
	boundaryAnswer
}

type boundaryAnswer struct {
	BM25        bm25Reading        `json:"bm25"`
	VersionRows versionRowsReading `json:"version_rows"`
}

type bm25Reading struct {
	StartedAt    *time.Time         `json:"started_at"`
	FinishedAt   *time.Time         `json:"finished_at"`
	Ranker       *string            `json:"ranker"`
	Version      *string            `json:"pg_textsearch_version"`
	LevelsReadAt *time.Time         `json:"levels_read_at"`
	Indexes      []bm25IndexReading `json:"indexes"`
	Error        string             `json:"error,omitempty"`
}

type bm25IndexReading struct {
	Index                 string     `json:"index"`
	Levels                []int32    `json:"levels"`
	NeedsCompaction       *bool      `json:"needs_compaction"`
	NeedsCompactionReadAt *time.Time `json:"needs_compaction_read_at"`
	Error                 string     `json:"error,omitempty"`
}

type versionRowsReading struct {
	StartedAt  *time.Time `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
	SnapshotAt *time.Time `json:"snapshot_at"`
	Left       *int       `json:"left"`
	Error      string     `json:"error,omitempty"`
}

type boundaryProbe struct {
	commit     string
	helper     boundaryHelper
	process    boundaryProcess
	read       func(ctx context.Context) boundaryAnswer
	start, end boundaryReading
}

func newBoundaryProbe(root, pg string, pid int) *boundaryProbe {
	build, _ := readDispatchBuild(root)
	path := filepath.Join(root, "bin", "boundary-state")
	helper, err := readBoundaryHelper(path, build.commit, pid)
	if err != nil {
		helper.Error = err.Error()
	}
	b := &boundaryProbe{commit: build.commit, helper: helper, process: readDispatchSettings(pid)}
	b.read = func(ctx context.Context) boundaryAnswer {
		if helper.Error != "" {
			return unreadBoundary(helper.Error)
		}
		return runBoundaryHelper(ctx, path, pg)
	}
	return b
}

func readBoundaryHelper(path, measured string, pid int) (boundaryHelper, error) {
	var h boundaryHelper
	record, err := os.ReadFile(path + ".json")
	if err != nil {
		return h, fmt.Errorf("no record of the boundary helper, which stack.sh setup builds under LOADTEST_BOUNDARY_STATE=1: %w", err)
	}
	if err := json.Unmarshal(record, &h); err != nil {
		return h, fmt.Errorf("the boundary helper's record %s.json: %w", path, err)
	}
	switch {
	case h.Error != "":
		return h, nil
	case pid <= 0:
		return h, errors.New("the Dispatch under test is not this stack's, so the commit it was built from is unknown")
	case measured == "" || h.DispatchCommit != measured:
		return h, fmt.Errorf("the boundary helper was built from commit %q and the Dispatch under test from %q", h.DispatchCommit, measured)
	case h.BinarySHA256 == nil:
		return h, errors.New("the boundary helper's record names no binary_sha256")
	}
	sum, err := fileSHA256(path)
	if err != nil {
		return h, fmt.Errorf("the boundary helper: %w", err)
	}
	if sum != *h.BinarySHA256 {
		return h, fmt.Errorf("the boundary helper has the sha256 %s and its record names %s", sum, *h.BinarySHA256)
	}
	return h, nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func (b *boundaryProbe) watch(ctx context.Context, wg *sync.WaitGroup, from, to time.Time) {
	wg.Go(func() { b.start = b.readAt(ctx, from, from.Add(min(boundaryRunLimit, to.Sub(from)))) })
	wg.Go(func() { b.end = b.readAt(ctx, to, to.Add(boundaryRunLimit)) })
}

func (b *boundaryProbe) readAt(ctx context.Context, due, over time.Time) boundaryReading {
	r := boundaryReading{DueAt: due}
	if !sleepUntil(ctx, due) {
		r.boundaryAnswer = unreadBoundary("the step ended before this boundary")
		return r
	}
	ctx, cancel := context.WithDeadline(ctx, over.Add(-boundaryPipeLimit))
	defer cancel()
	r.StartedAt = new(time.Now())
	r.boundaryAnswer = b.read(ctx)
	r.FinishedAt = new(time.Now())
	return r
}

func (b *boundaryProbe) summary(log string, from, to time.Time) *boundaryState {
	return &boundaryState{DispatchCommit: b.commit, Helper: b.helper, Process: b.process,
		Start: b.start, End: b.end, Log: readBoundaryLog(log, from, to)}
}

func unreadBoundary(why string) boundaryAnswer {
	return boundaryAnswer{BM25: bm25Reading{Error: why}, VersionRows: versionRowsReading{Error: why}}
}

func runBoundaryHelper(ctx context.Context, path, pg string) boundaryAnswer {
	killed, _ := ctx.Deadline()
	cmd := exec.CommandContext(ctx, path, "-timeout", (time.Until(killed) * 3 / 4).String())
	cmd.Env = []string{"DATABASE_URL=" + pg, "PGAPPNAME=loadgen-boundary"}
	cmd.WaitDelay = boundaryPipeLimit
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("%w: %w", ctx.Err(), err)
		}
		said := withoutPassword(strings.TrimSpace(stderr.String()), pg)
		return unreadBoundary(fmt.Sprintf("the boundary helper failed: %v: %s", err, trunc([]byte(said))))
	}
	var a boundaryAnswer
	if err := json.Unmarshal(stdout.Bytes(), &a); err != nil {
		return unreadBoundary(fmt.Sprintf("the boundary helper's answer is not its JSON: %v", err))
	}
	a.settle(pg)
	return a
}

func (a *boundaryAnswer) settle(pg string) {
	bm25, rows := &a.BM25, &a.VersionRows
	if bm25.Error == "" && bm25.Indexes == nil {
		bm25.Error = "the boundary helper gave neither the indexes nor an error"
	}
	if bm25.Error != "" {
		bm25.Indexes, bm25.Error = nil, withoutPassword(bm25.Error, pg)
	}
	for i := range bm25.Indexes {
		index := &bm25.Indexes[i]
		if index.Error == "" && (index.Levels == nil || index.NeedsCompaction == nil) {
			index.Error = "the boundary helper gave neither both of levels and needs_compaction nor an error"
		}
		if index.Error != "" {
			index.NeedsCompaction, index.Error = nil, withoutPassword(index.Error, pg)
		}
	}
	if rows.Error == "" && rows.Left == nil {
		rows.Error = "the boundary helper gave neither the rows left nor an error"
	}
	if rows.Error != "" {
		rows.Left, rows.Error = nil, withoutPassword(rows.Error, pg)
	}
}

func withoutPassword(text, pg string) string {
	text = strings.ReplaceAll(text, pg, redactPG(pg))
	if config, ok := parsePG(pg); ok && config.Password != "" {
		text = strings.ReplaceAll(text, config.Password, redacted)
	}
	return text
}

func readDispatchSettings(pid int) boundaryProcess {
	p := boundaryProcess{PID: pid}
	environ, why := readDispatchEnviron(pid)
	if why != "" {
		p.Error = why
		return p
	}
	p.Roles, p.VersionPass = settingOf(environ, "DISPATCH_ROLES"), settingOf(environ, "DISPATCH_VERSION_PASS")
	return p
}

func settingOf(environ, name string) *processSetting {
	if value, ok := environValue(environ, name); ok {
		return &processSetting{Set: true, Value: &value}
	}
	return &processSetting{}
}

type boundaryLog struct {
	Boots   []dispatchBoot `json:"boots"`
	Workers []workerLog    `json:"workers"`
	Error   string         `json:"error,omitempty"`
}

type dispatchBoot struct {
	At    time.Time `json:"at"`
	Roles string    `json:"roles,omitempty"`
	Jobs  []string  `json:"jobs"`
}

type workerLog struct {
	Job       string       `json:"job"`
	Started   *bool        `json:"started"`
	Lines     []loggedLine `json:"lines"`
	NotLogged string       `json:"not_logged"`
}

type loggedLine struct {
	At     time.Time         `json:"at"`
	Level  string            `json:"level"`
	Msg    string            `json:"msg"`
	Fields map[string]string `json:"fields"`
}

const (
	dispatchRolesLine = "dispatch: roles"
	dispatchJobsLine  = "dispatch: jobs"
)

type boundaryWorker struct {
	job       string
	logs      func(msg, lease string) bool
	notLogged string
}

var boundaryWorkers = []boundaryWorker{
	{
		job:       "version pass",
		logs:      func(msg, _ string) bool { return strings.HasPrefix(msg, "dispatch: version pass") },
		notLogged: "how long a pass took, and a pass that changed, marked and failed nothing, unless it finished the sweep, waited for a process or counted the rows left",
	},
	{
		job:       "search coverage counts",
		logs:      func(msg, _ string) bool { return strings.HasPrefix(msg, "dispatch embedqueue: coverage counts") },
		notLogged: "a fold that succeeded, and the rows that a fold or a recount counted",
	},
	{
		job: "search coverage report",
		logs: func(msg, lease string) bool {
			return strings.HasPrefix(msg, "dispatch embedqueue: search coverage") ||
				strings.HasPrefix(msg, "dispatch duty: ") && lease == "search-coverage-report"
		},
		notLogged: "how long a report took (at most the time from due to its `leased pass ran` line, which includes taking the lease), and the connection it read on",
	},
	{
		job: "search index compaction",
		logs: func(msg, _ string) bool {
			return strings.Contains(msg, "segments") && strings.Contains(msg, "search index")
		},
		notLogged: "a step of 5 s or less, whether it joined segments or not, a poll that took no step, and the job's early return where the database ranks without bm25 indexes",
	},
}

var boundaryLogMarks = [][]byte{
	[]byte(dispatchRolesLine), []byte(dispatchJobsLine), []byte("dispatch: version pass"),
	[]byte("dispatch embedqueue: "), []byte("dispatch duty: "), []byte("segments"),
}

func readBoundaryLog(path string, from, to time.Time) boundaryLog {
	l := boundaryLog{Workers: make([]workerLog, len(boundaryWorkers))}
	for i, w := range boundaryWorkers {
		l.Workers[i] = workerLog{Job: w.job, NotLogged: w.notLogged}
	}
	err := l.scan(path, from, to)
	jobs := l.jobsAt(from)
	var unstarted error
	if jobs == nil {
		unstarted = fmt.Errorf("%s holds no %q line from before the window, so which jobs had started is unknown", path, dispatchJobsLine)
	}
	if why := errors.Join(err, unstarted); why != nil {
		l.Error = why.Error()
	}
	for i := range l.Workers {
		w := &l.Workers[i]
		if jobs != nil {
			w.Started = new(slices.Contains(jobs, w.Job))
		}
		if err == nil && w.Lines == nil {
			w.Lines = []loggedLine{}
		}
	}
	return l
}

func (l *boundaryLog) scan(path string, from, to time.Time) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	var unread error
	for n := 1; scanner.Scan(); n++ {
		line := scanner.Bytes()
		if !slices.ContainsFunc(boundaryLogMarks, func(mark []byte) bool { return bytes.Contains(line, mark) }) {
			continue
		}
		if err := l.add(string(line), from, to); err != nil && unread == nil {
			unread = fmt.Errorf("line %d of %s: %w", n, path, err)
		}
	}
	return errors.Join(scanner.Err(), unread)
}

func (l *boundaryLog) add(line string, from, to time.Time) error {
	fields, err := lineFields(line)
	if err != nil {
		return err
	}
	msg := fields["msg"]
	worker := slices.IndexFunc(boundaryWorkers, func(w boundaryWorker) bool { return w.logs(msg, fields["lease"]) })
	if worker < 0 && msg != dispatchRolesLine && msg != dispatchJobsLine {
		return nil
	}
	at, err := time.Parse(time.RFC3339Nano, fields["time"])
	if err != nil {
		return err
	}
	switch {
	case msg == dispatchRolesLine:
		l.Boots = append(l.Boots, dispatchBoot{At: at, Roles: fields["roles"]})
	case msg == dispatchJobsLine:
		if n := len(l.Boots); n == 0 || l.Boots[n-1].Jobs != nil {
			l.Boots = append(l.Boots, dispatchBoot{At: at})
		}
		jobs := []string{}
		if fields["jobs"] != "" {
			jobs = strings.Split(fields["jobs"], ", ")
		}
		l.Boots[len(l.Boots)-1].Jobs = jobs
	case !at.Before(from) && !at.After(to):
		logged := loggedLine{At: at, Level: fields["level"], Msg: msg, Fields: fields}
		for _, name := range []string{"time", "level", "msg"} {
			delete(fields, name)
		}
		l.Workers[worker].Lines = append(l.Workers[worker].Lines, logged)
	}
	return nil
}

func (l *boundaryLog) jobsAt(at time.Time) []string {
	var jobs []string
	for _, boot := range l.Boots {
		if !boot.At.After(at) {
			jobs = boot.Jobs
		}
	}
	return jobs
}
