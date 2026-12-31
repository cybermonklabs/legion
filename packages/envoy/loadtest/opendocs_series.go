package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const openDocsSeriesSchema = 1

const (
	openDocsKindDay = "day"
	openDocsKindRun = "run"
)

const (
	openDocsEndedRunning   = "running"
	openDocsEndedRollout   = "rollout"
	openDocsEndedRestart   = "restart"
	openDocsEndedOOMKilled = "oom_killed"
	openDocsEndedGone      = "gone"
)

type openDocsSeries struct {
	Schema    int                       `json:"schema"`
	Kind      string                    `json:"kind"`
	Source    string                    `json:"source"`
	CadenceS  openDocsSeriesCadence     `json:"cadence_s"`
	Target    int                       `json:"target"`
	Measured  openDocsSeriesWindow      `json:"measured"`
	Drive     *openDocsSeriesDrive      `json:"drive"`
	Documents []openDocsDocumentReading `json:"documents"`
	Processes []openDocsProcessSeries   `json:"processes"`
}

type openDocsSeriesCadence struct {
	Memory    int `json:"memory"`
	Documents int `json:"documents"`
}

type openDocsSeriesWindow struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type openDocsSeriesDrive struct {
	CallerPrefix string  `json:"caller_prefix"`
	SeededAt     string  `json:"seeded_at"`
	Started      string  `json:"started"`
	WarmupS      float64 `json:"warmup_s"`
	DurationS    float64 `json:"duration_s"`
	Sockets      int     `json:"sockets"`
	LinesMissing int     `json:"lines_missing"`
	Markers      bool    `json:"markers,omitempty"`
}

type openDocsDocumentReading struct {
	At    string `json:"at"`
	All   int    `json:"all"`
	Drive *int   `json:"drive"`
}

type openDocsProcessSeries struct {
	Name     string                  `json:"name"`
	First    string                  `json:"first"`
	Last     string                  `json:"last"`
	Ended    string                  `json:"ended"`
	Readings []openDocsMemoryReading `json:"readings"`
}

type openDocsMemoryReading struct {
	At         string `json:"at"`
	WorkingSet *int64 `json:"working_set"`
	Limit      *int64 `json:"limit"`
	LimitText  string `json:"limit_text,omitempty"`
}

func openDocsMarshalIndented(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func openDocsWriteJSON(path string, v any) error {
	b, err := openDocsMarshalIndented(v)
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

func openDocsWriteSeries(path string, s openDocsSeries) error {
	if s.Documents == nil {
		s.Documents = []openDocsDocumentReading{}
	}
	if s.Processes == nil {
		s.Processes = []openDocsProcessSeries{}
	}
	return openDocsWriteJSON(path, s)
}

func openDocsReadSeries(path string) (openDocsSeries, error) {
	var s openDocsSeries
	if err := readJSONFile(path, &s); err != nil {
		return openDocsSeries{}, fmt.Errorf("read series: %w", err)
	}
	return s, nil
}

const (
	openDocsRunCadence      = 15 * time.Second
	openDocsRunLogSettle    = 2 * time.Minute
	openDocsRunLineMatch    = 30 * time.Second
	openDocsRunGoneAfter    = 30 * time.Second
	openDocsRunContainer    = "envoy-dispatch"
	openDocsReasonOOMKilled = "OOMKilled"
)

type openDocsSeriesDeps struct {
	stdout, stderr io.Writer
	loggingPace    time.Duration
}

type openDocsAccessLogs []string

func (a *openDocsAccessLogs) String() string     { return strings.Join(*a, ",") }
func (a *openDocsAccessLogs) Set(v string) error { *a = append(*a, v); return nil }

const openDocsSeriesHelp = `series.json, which open-docs-day writes too, holds:
  kind       run, or day (of open-docs-day)
  source     where the access lines and the memory were read
  cadence_s  the seconds between the readings of memory and of documents
  target     the number of documents in open-docs.json; in a day, the peak
  measured   from and to, the window that is judged: -from and -to, by default the drive's -duration
             after its -warmup; in a day, the time of the peak, twice
  drive      the drive's times and number of sockets, caller_prefix (-person-prefix), and
             lines_missing, its sockets with no access line; null in a day
  documents  each reading: at, all (every open document) and drive (the drive's own; null in a day)
  processes  each Dispatch process: name (its pod), first and last (its first and last good sample),
             ended, and readings: at, working_set and limit in bytes, each null when missing, and
             limit_text, the text of memory.max when it is not a number
ended is restart (its restart count rose), oom_killed (a run's container restarted after the kernel
killed it for its memory), gone (a run's pod that left, or whose good samples stop over 30 s before
the drive's end), rollout or running (none of these). In a run, restart, oom_killed
and a pod leaving come only from -snapshot-before and -snapshot-after (which cluster.sh passes);
without both snapshots, a restarted or OOM-killed process reads running, or gone when its good
samples stop over 30 s before the drive's end. A run's pod that -snapshot-rolled names, with no rise
in its restart count, reads rollout. A day infers rollout and
running from its samples: with no rise seen in the restart count, a last working-set sample at most
120 s before -to is running and an older one is rollout, so telemetry that was lost can read as a
rollout. Fewer than two samples of the restart count show no rise.`

func openDocsSeriesRun(args []string) error {
	return openDocsSeriesRunWith(context.Background(), args, openDocsSeriesDeps{
		stdout: os.Stdout, stderr: os.Stderr, loggingPace: openDocsLoggingDefaultPace,
	})
}

func openDocsSeriesRunWith(ctx context.Context, args []string, deps openDocsSeriesDeps) error {
	fs := newCommandFlagSet("open-docs-series", flag.ExitOnError)
	cgroupPath := fs.String("cgroup", "", "the run's cgroup.jsonl, the sampler's 5 s samples of each container (required)")
	role := fs.String("role", "dispatch", "the role of cgroup.jsonl whose containers are Dispatch's processes, one a pod")
	drivePath := fs.String("drive", "", "the drive's report, open-docs.json (required)")
	project := fs.String("project", "", "GCP project whose Cloud Logging holds the run's access lines, with -namespace and -run")
	namespace := fs.String("namespace", "", "the copy's Kubernetes namespace, for Cloud Logging")
	runID := fs.String("run", "", "the run id of the copy's pods (label dispatch-loadtest/run), for Cloud Logging")
	linesPath := fs.String("lines", "", "read the access lines from this extract file (open-docs-day -lines-out; gzip or plain)")
	var accessLogs openDocsAccessLogs
	fs.Var(&accessLogs, "access-log", "read the access lines of <process> from Dispatch's own stderr text in <file> "+
		"(kubectl logs, docker logs), as <process>=<file>; once for each process")
	snapshotBefore := fs.String("snapshot-before", "", "cluster.sh's container snapshot at the run's start, with -snapshot-after")
	snapshotAfter := fs.String("snapshot-after", "", "cluster.sh's container snapshot at the run's end, with -snapshot-before")
	snapshotRolled := fs.String("snapshot-rolled", "", "the pods that each roll of the run replaced, as cluster.sh saw them removed, "+
		"in the form of its container snapshots, with -snapshot-before")
	fromText := fs.String("from", "", "the measured window's start, RFC 3339, with -to (default: the drive's started + warmup_s)")
	toText := fs.String("to", "", "the measured window's end, RFC 3339, with -from (default: its start + the drive's duration_s)")
	settle := fs.Duration("log-settle", openDocsRunLogSettle, "read Cloud Logging no sooner than this after the drive's ended")
	apiBase := fs.String("api", "", "override Google API base URL (test servers; sends no token)")
	outDir := fs.String("out", "", "directory to write series.json in (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}

	cloud := *project != "" || *namespace != "" || *runID != ""
	sources := 0
	for _, named := range []bool{cloud, *linesPath != "", len(accessLogs) > 0} {
		if named {
			sources++
		}
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *cgroupPath == "" || *drivePath == "" || *outDir == "":
		return fmt.Errorf("-cgroup, -drive and -out are required")
	case *role == "":
		return fmt.Errorf("-role must not be empty")
	case sources != 1:
		return fmt.Errorf("name one source of access lines, not %d: -project with -namespace and -run (Cloud Logging), -lines, or -access-log", sources)
	case cloud && (*project == "" || *namespace == "" || *runID == ""):
		return fmt.Errorf("reading Cloud Logging needs -project, -namespace and -run together")
	case (*snapshotBefore == "") != (*snapshotAfter == ""):
		return fmt.Errorf("-snapshot-before and -snapshot-after go together")
	case *snapshotRolled != "" && *snapshotBefore == "":
		return fmt.Errorf("-snapshot-rolled needs -snapshot-before and -snapshot-after")
	case (*fromText == "") != (*toText == ""):
		return fmt.Errorf("-from and -to go together")
	case *settle < 0:
		return fmt.Errorf("-log-settle must be 0 or more")
	}

	var report openDocsReport
	if err := readJSONFile(*drivePath, &report); err != nil {
		return fmt.Errorf("read -drive: %w", err)
	}
	started, err := openDocsReportTime(*drivePath, "started", report.Started)
	if err != nil {
		return err
	}
	ended, err := openDocsReportTime(*drivePath, "ended", report.Ended)
	if err != nil {
		return err
	}
	switch {
	case ended.Before(started):
		return fmt.Errorf("%s: ended %s is before started %s", *drivePath, *report.Ended, *report.Started)
	case report.PersonPrefix == "":
		return fmt.Errorf("%s has no person_prefix, so the drive's access lines cannot be told from another load's", *drivePath)
	}
	seededAt := ""
	if report.SeededAt != nil {
		t, err := openDocsReportTime(*drivePath, "seeded_at", report.SeededAt)
		if err != nil {
			return err
		}
		seededAt = t.Format(time.RFC3339Nano)
	}
	measuredFrom := started.Add(time.Duration(report.WarmupS * float64(time.Second)))
	measuredTo := measuredFrom.Add(time.Duration(report.DurationS * float64(time.Second)))
	if *fromText != "" {
		if measuredFrom, err = time.Parse(time.RFC3339Nano, *fromText); err != nil {
			return fmt.Errorf("parse -from %q: %w", *fromText, err)
		}
		if measuredTo, err = time.Parse(time.RFC3339Nano, *toText); err != nil {
			return fmt.Errorf("parse -to %q: %w", *toText, err)
		}
		if measuredTo.Before(measuredFrom) {
			return fmt.Errorf("-to %s is before -from %s", *toText, *fromText)
		}
	}
	var before, after, rolled map[string]openDocsContainerState
	if *snapshotBefore != "" {
		if before, err = openDocsReadSnapshot(*snapshotBefore, *role); err != nil {
			return err
		}
		if after, err = openDocsReadSnapshot(*snapshotAfter, *role); err != nil {
			return err
		}
	}
	if *snapshotRolled != "" {
		if rolled, err = openDocsReadSnapshot(*snapshotRolled, *role); err != nil {
			return err
		}
	}

	var lines openDocsLineReadResult
	var lineSource string
	var sourceOf func(pod string) string
	switch {
	case *linesPath != "":
		if lines, err = openDocsReadLinesFile(*linesPath, false); err != nil {
			return err
		}
		lineSource = "lines:" + *linesPath
		sourceOf = func(string) string { return *linesPath }
	case len(accessLogs) > 0:
		if lines, err = openDocsReadAccessLogs(accessLogs, false); err != nil {
			return err
		}
		lineSource = "access-log:" + strings.Join(accessLogs, ",")
		files := map[string][]string{}
		for _, spec := range accessLogs {
			process, file, _ := strings.Cut(spec, "=")
			files[process] = append(files[process], file)
		}
		sourceOf = func(pod string) string { return strings.Join(files[pod], ", ") }
	default:
		seedingStarted, err := openDocsReportTime(*drivePath, "seeding_started", report.SeedingStarted)
		if err != nil {
			return err
		}
		readAt := ended.Add(*settle)
		if wait := time.Until(readAt); wait > 0 {
			fmt.Fprintf(deps.stderr, "open-docs-series: waiting %s, until %s (the drive's end and -log-settle %s), before reading Cloud Logging\n",
				wait.Round(time.Second), readAt.Format(time.RFC3339), *settle)
			if !sleepUntil(ctx, readAt) {
				return ctx.Err()
			}
		}
		client := &openDocsLoggingClient{API: *apiBase, Pace: deps.loggingPace}
		if lines, err = client.read(ctx, openDocsLogReadParams{
			Project: *project,
			openDocsLogFilter: openDocsLogFilter{
				Namespace: *namespace, Container: openDocsRunContainer, RunID: *runID,
				From: seedingStarted, To: readAt,
			},
		}); err != nil {
			return err
		}
		lineSource = fmt.Sprintf("cloud-logging:projects/%s namespace %s run %s", *project, *namespace, *runID)
		sourceOf = func(string) string { return lineSource }
	}
	if err := openDocsRequireCallers(lines.Sockets, sourceOf); err != nil {
		return err
	}

	var times []time.Time
	for t := started; !t.After(ended); t = t.Add(openDocsRunCadence) {
		times = append(times, t)
	}
	roles, err := readCgroupSamples(*cgroupPath, started.Add(-openDocsRunCadence), ended, ended)
	if err != nil {
		return err
	}
	var samples []cgroupSample
	if rs := roles[*role]; rs != nil {
		samples = rs.in
	}
	processes := openDocsRunProcesses(samples, times, ended, before, after, rolled)

	var driveSockets []openDocsSocket
	for _, s := range lines.Sockets {
		if openDocsDriveCaller(s.Caller, report.PersonPrefix) {
			driveSockets = append(driveSockets, s)
		}
	}
	all := openDocsCountAtTimes(lines.Sockets, times)
	drive := openDocsCountAtTimes(driveSockets, times)
	documents := make([]openDocsDocumentReading, len(times))
	for i, t := range times {
		documents[i] = openDocsDocumentReading{At: t.Format(time.RFC3339Nano), All: all[i], Drive: &drive[i]}
	}
	missing, err := openDocsLinesMissing(report.Sockets, lines.Sockets)
	if err != nil {
		return fmt.Errorf("%s: %w", *drivePath, err)
	}

	series := openDocsSeries{
		Schema: openDocsSeriesSchema,
		Kind:   openDocsKindRun,
		Source: lineSource + "; cgroup:" + *cgroupPath,
		CadenceS: openDocsSeriesCadence{
			Memory:    int(openDocsRunCadence / time.Second),
			Documents: int(openDocsRunCadence / time.Second),
		},
		Target: len(report.Documents),
		Measured: openDocsSeriesWindow{
			From: measuredFrom.UTC().Format(time.RFC3339Nano),
			To:   measuredTo.UTC().Format(time.RFC3339Nano),
		},
		Drive: &openDocsSeriesDrive{
			CallerPrefix: report.PersonPrefix,
			SeededAt:     seededAt,
			Started:      started.Format(time.RFC3339Nano),
			WarmupS:      report.WarmupS,
			DurationS:    report.DurationS,
			Sockets:      len(report.Sockets),
			LinesMissing: missing,
			Markers:      report.Markers,
		},
		Documents: documents,
		Processes: processes,
	}
	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		return fmt.Errorf("create -out: %w", err)
	}
	seriesPath := filepath.Join(*outDir, "series.json")
	if err := openDocsWriteSeries(seriesPath, series); err != nil {
		return fmt.Errorf("write %s: %w", seriesPath, err)
	}

	ends := make([]string, len(processes))
	for i, p := range processes {
		ends[i] = p.Name + " " + p.Ended
	}
	if len(ends) == 0 {
		ends = []string{fmt.Sprintf("none of role %s in %s", *role, *cgroupPath)}
	}
	fmt.Fprintf(deps.stdout, "open-docs-series: %d readings each %s from %s to %s; Dispatch processes (%d): %s\n",
		len(times), openDocsRunCadence, documents[0].At, documents[len(documents)-1].At, len(processes), strings.Join(ends, ", "))
	lowest := -1
	for i, t := range times {
		if !t.Before(measuredFrom) && !t.After(measuredTo) && (lowest < 0 || drive[i] < drive[lowest]) {
			lowest = i
		}
	}
	if lowest < 0 {
		fmt.Fprintf(deps.stdout, "open-docs-series: the measured window %s to %s holds no reading\n", series.Measured.From, series.Measured.To)
	} else {
		fmt.Fprintf(deps.stdout, "open-docs-series: lowest drive count in the measured window: %d of the target %d, at %s\n",
			drive[lowest], series.Target, documents[lowest].At)
	}
	if missing > 0 {
		fmt.Fprintf(deps.stdout, "lines missing: %d of the drive's %d sockets\n", missing, len(report.Sockets))
	} else {
		fmt.Fprintf(deps.stdout, "open-docs-series: each of the drive's %d sockets has its access line\n", len(report.Sockets))
	}
	fmt.Fprintf(deps.stdout, "open-docs-series: wrote %s\n", seriesPath)
	return nil
}

func openDocsReportTime(path, name string, text *string) (time.Time, error) {
	if text == nil {
		return time.Time{}, fmt.Errorf("%s has no %s: the drive did not get that far", path, name)
	}
	t, err := time.Parse(time.RFC3339Nano, *text)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s: %s: %w", path, name, err)
	}
	return t.UTC(), nil
}

func openDocsDriveCaller(caller, prefix string) bool {
	return caller == prefix || strings.HasPrefix(caller, prefix+"-")
}

func openDocsRequireCallers(sockets []openDocsSocket, sourceOf func(pod string) string) error {
	without, total := map[string]int{}, map[string]int{}
	for _, s := range sockets {
		source := sourceOf(s.Pod)
		total[source]++
		if !s.HasCaller {
			without[source]++
		}
	}
	if len(without) == 0 {
		return nil
	}
	var named []string
	for _, source := range slices.Sorted(maps.Keys(without)) {
		named = append(named, fmt.Sprintf("%s (%d of its %d socket lines)", source, without[source], total[source]))
	}
	return fmt.Errorf("socket lines with no caller in %s: the drive's count needs each line's caller to tell the drive's sockets from another load's",
		strings.Join(named, ", "))
}

func openDocsLinesMissing(records []openDocsReportSocket, sockets []openDocsSocket) (int, error) {
	type roomCaller struct{ room, caller string }
	lineCloses := map[roomCaller][]time.Time{}
	for _, s := range sockets {
		k := roomCaller{s.Room, s.Caller}
		lineCloses[k] = append(lineCloses[k], s.Close)
	}
	missing := 0
	recordCloses := map[roomCaller][]time.Time{}
	for i, r := range records {
		if r.Closed == "" {
			missing++
			continue
		}
		closed, err := time.Parse(time.RFC3339Nano, r.Closed)
		if err != nil {
			return 0, fmt.Errorf("sockets[%d].closed: %w", i, err)
		}
		k := roomCaller{r.Doc, r.Caller}
		recordCloses[k] = append(recordCloses[k], closed)
	}
	for k, closes := range recordCloses {
		slices.SortFunc(closes, time.Time.Compare)
		lines := lineCloses[k]
		slices.SortFunc(lines, time.Time.Compare)
		next := 0
		for _, closed := range closes {
			for next < len(lines) && lines[next].Before(closed.Add(-openDocsRunLineMatch)) {
				next++
			}
			if next < len(lines) && !lines[next].After(closed.Add(openDocsRunLineMatch)) {
				next++
				continue
			}
			missing++
		}
	}
	return missing, nil
}

type openDocsContainerState struct {
	restarts int
	reason   string
}

func openDocsReadSnapshot(path, role string) (map[string]openDocsContainerState, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read container snapshot: %w", err)
	}
	pods := map[string]openDocsContainerState{}
	n := 0
	for line := range strings.Lines(string(b)) {
		n++
		line = strings.TrimRight(line, "\r\n")
		if strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 5 {
			return nil, fmt.Errorf("%s line %d: %d tab-separated fields, want role, pod, container, restartCount and lastState.terminated.reason",
				path, n, len(f))
		}
		if f[0] != role {
			continue
		}
		restarts, err := strconv.Atoi(f[3])
		if err != nil {
			return nil, fmt.Errorf("%s line %d: restartCount %q is not a number", path, n, f[3])
		}
		reason := f[4]
		if reason == "-" {
			reason = ""
		}
		pods[f[1]] = openDocsContainerState{restarts: restarts, reason: reason}
	}
	return pods, nil
}

func openDocsRunProcesses(samples []cgroupSample, times []time.Time, ended time.Time, before, after, rolled map[string]openDocsContainerState) []openDocsProcessSeries {
	runFrom := times[0].Add(-openDocsRunCadence)
	byPod := map[string][]cgroupSample{}
	sampled := map[string]bool{}
	for _, s := range samples {
		if !s.At.After(runFrom) || s.At.After(ended) {
			continue
		}
		if s.Pod != "" {
			sampled[s.Pod] = true
		}
		if s.good() {
			byPod[s.Pod] = append(byPod[s.Pod], s)
		}
	}
	snapshots := before != nil
	pods := slices.Collect(maps.Keys(byPod))
	if !snapshots {
		pods = slices.Collect(maps.Keys(sampled))
	}
	pods = slices.AppendSeq(pods, maps.Keys(before))
	pods = slices.AppendSeq(pods, maps.Keys(after))
	slices.Sort(pods)
	pods = slices.Compact(pods)
	procs := make([]openDocsProcessSeries, 0, len(pods))
	for _, pod := range pods {
		good := byPod[pod]
		slices.SortStableFunc(good, func(a, b cgroupSample) int { return a.At.Compare(b.At) })
		_, inBefore := before[pod]
		_, inAfter := after[pod]
		p := openDocsProcessSeries{Name: pod}
		var last time.Time
		lifeFrom, lifeTo := times[0], times[len(times)-1]
		if len(good) > 0 {
			last = good[len(good)-1].At
			p.First, p.Last = good[0].At.UTC().Format(time.RFC3339Nano), last.UTC().Format(time.RFC3339Nano)
		}
		switch {
		case !snapshots:
		case len(good) > 0:
			if !inBefore {
				lifeFrom = good[0].At
			}
			if !inAfter {
				lifeTo = last
			}
		case !inAfter:
			lifeTo = lifeFrom
		case !inBefore:
			lifeFrom = lifeTo
		}
		p.Ended = openDocsRunEnd(pod, last, ended, before, after, rolled)
		p.Readings = make([]openDocsMemoryReading, 0, len(times))
		next := 0
		for _, t := range times {
			from := t.Add(-openDocsRunCadence)
			if lifeFrom.After(t) || !from.Before(lifeTo) {
				continue
			}
			for next < len(good) && !good[next].At.After(from) {
				next++
			}
			var highest *cgroupSample
			for i := next; i < len(good) && !good[i].At.After(t); i++ {
				if highest == nil || good[i].workingSet() > highest.workingSet() {
					highest = &good[i]
				}
			}
			r := openDocsMemoryReading{At: t.Format(time.RFC3339Nano)}
			if highest != nil {
				ws := highest.workingSet()
				r.WorkingSet = &ws
				r.Limit, r.LimitText = openDocsMemoryLimit(highest.MemoryMax)
			}
			p.Readings = append(p.Readings, r)
		}
		procs = append(procs, p)
	}
	return procs
}

func openDocsMemoryLimit(text string) (*int64, string) {
	if text == "" {
		return nil, ""
	}
	if n, err := strconv.ParseInt(text, 10, 64); err == nil && n >= 0 {
		return &n, ""
	}
	return nil, text
}

func openDocsRunEnd(pod string, last, ended time.Time, before, after, rolled map[string]openDocsContainerState) string {
	if before != nil {
		b, inBefore := before[pod]
		a, inAfter := after[pod]
		r, inRolled := rolled[pod]
		final := a
		if !inAfter {
			final = r
		}
		switch {
		case final.restarts > b.restarts && final.reason == openDocsReasonOOMKilled:
			return openDocsEndedOOMKilled
		case final.restarts > b.restarts:
			return openDocsEndedRestart
		case inRolled && !inAfter:
			return openDocsEndedRollout
		case inBefore && !inAfter:
			return openDocsEndedGone
		}
	}
	if !last.IsZero() && ended.Sub(last) > openDocsRunGoneAfter {
		return openDocsEndedGone
	}
	return openDocsEndedRunning
}
