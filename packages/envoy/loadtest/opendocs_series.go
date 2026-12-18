package main

import (
	"bytes"
	"context"
	"encoding/json"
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

// openDocsSeriesSchema is the schema version of series.json.
const openDocsSeriesSchema = 1

// openDocsKindDay and openDocsKindRun are the two series kinds open-docs-judge accepts.
const (
	openDocsKindDay = "day"
	openDocsKindRun = "run"
)

// Process end reasons recorded in series.json.
const (
	openDocsEndedRunning   = "running"
	openDocsEndedRollout   = "rollout"
	openDocsEndedRestart   = "restart"
	openDocsEndedOOMKilled = "oom_killed"
	openDocsEndedGone      = "gone"
)

// openDocsSeries is the recorded series form (series.json, schema 1) written by
// open-docs-day and open-docs-series and read by open-docs-judge.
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

// openDocsSeriesCadence holds the sampling cadences in seconds for memory and open documents.
type openDocsSeriesCadence struct {
	Memory    int `json:"memory"`
	Documents int `json:"documents"`
}

// openDocsSeriesWindow is an inclusive RFC 3339 UTC time range.
type openDocsSeriesWindow struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// openDocsSeriesDrive records the drive metadata for a run series; nil for a day series.
// CallerPrefix is the drive report's person_prefix as given: an access line is the drive's when
// its caller is the prefix itself or starts with the prefix and "-" (openDocsDriveCaller).
type openDocsSeriesDrive struct {
	CallerPrefix string  `json:"caller_prefix"`
	SeededAt     string  `json:"seeded_at"`
	Started      string  `json:"started"`
	WarmupS      float64 `json:"warmup_s"`
	DurationS    float64 `json:"duration_s"`
	Sockets      int     `json:"sockets"`
	LinesMissing int     `json:"lines_missing"`
}

// openDocsDocumentReading is one reading of concurrently open documents at instant At.
// For a day series, Drive is nil.
type openDocsDocumentReading struct {
	At    string `json:"at"`
	All   int    `json:"all"`
	Drive *int   `json:"drive"`
}

// openDocsProcessSeries holds one Dispatch process's memory readings over its observed life. First
// and Last are its first and last good sample in a run (its first and last point in a day), "" for
// a run's process of which cgroup.jsonl holds no good sample.
type openDocsProcessSeries struct {
	Name     string                  `json:"name"`
	First    string                  `json:"first"`
	Last     string                  `json:"last"`
	Ended    string                  `json:"ended"`
	Readings []openDocsMemoryReading `json:"readings"`
}

// openDocsMemoryReading is one memory reading for a Dispatch process. WorkingSet and Limit
// are nil when missing; LimitText is cgroup memory.max's text when it is not a number of bytes:
// "max" for no limit.
type openDocsMemoryReading struct {
	At         string `json:"at"`
	WorkingSet *int64 `json:"working_set"`
	Limit      *int64 `json:"limit"`
	LimitText  string `json:"limit_text,omitempty"`
}

// openDocsMarshalIndented encodes v as two-space indented JSON with HTML escaping disabled
// and a single trailing newline.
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

// openDocsWriteJSON writes v to path as indented JSON with mode 0644.
func openDocsWriteJSON(path string, v any) error {
	b, err := openDocsMarshalIndented(v)
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

// openDocsWriteSeries writes s to path as indented JSON.
func openDocsWriteSeries(path string, s openDocsSeries) error {
	if s.Documents == nil {
		s.Documents = []openDocsDocumentReading{}
	}
	if s.Processes == nil {
		s.Processes = []openDocsProcessSeries{}
	}
	return openDocsWriteJSON(path, s)
}

// openDocsReadSeries reads a series.json file from path (readJSONFile).
func openDocsReadSeries(path string) (openDocsSeries, error) {
	var s openDocsSeries
	if err := readJSONFile(path, &s); err != nil {
		return openDocsSeries{}, fmt.Errorf("read series: %w", err)
	}
	return s, nil
}

const (
	// openDocsRunCadence is a run's cadence of readings, of memory and of documents alike (R3).
	openDocsRunCadence = 15 * time.Second
	// openDocsRunLogSettle is -log-settle's default: how long after the drive's end Cloud Logging is
	// read, so that the lines of its last sockets, which Dispatch writes at their close, have arrived.
	openDocsRunLogSettle = 2 * time.Minute
	// openDocsRunLineMatch is how far an access line's close may be from the closed time of a drive's
	// socket record for the line to be that socket's (the completeness gate).
	openDocsRunLineMatch = 30 * time.Second
	// openDocsRunGoneAfter is how long before the drive's end a process's good samples may stop with
	// the process still running; samples that stop earlier make it gone.
	openDocsRunGoneAfter = 30 * time.Second
	// openDocsRunContainer is Dispatch's container in the copy, whose access lines Cloud Logging holds.
	openDocsRunContainer = "envoy-dispatch"
	// openDocsReasonOOMKilled is lastState.terminated.reason of a container the kernel killed for
	// its memory.
	openDocsReasonOOMKilled = "OOMKilled"
)

// openDocsSeriesDeps are where open-docs-series prints (its summary on stdout, its wait for Cloud
// Logging on stderr) and how it reads Cloud Logging, so that a test gives a fake server no pacing.
type openDocsSeriesDeps struct {
	stdout, stderr io.Writer
	loggingPace    time.Duration
}

// openDocsAccessLogs is -access-log's values, each <process>=<file>.
type openDocsAccessLogs []string

func (a *openDocsAccessLogs) String() string     { return strings.Join(*a, ",") }
func (a *openDocsAccessLogs) Set(v string) error { *a = append(*a, v); return nil }

// openDocsSeriesRun is `loadgen open-docs-series`: one run of the drive (open-docs) as the series
// form of kind run that open-docs-judge reads. Each 15 s from the drive's started to its ended, it
// gives each Dispatch process's working set and memory.max from the run's cgroup.jsonl, and the
// documents open by R1's rule from the run's own access lines: every document (all) and the drive's
// own (drive, by the caller of each line). The drive's report gives the window, the target and its
// socket records, each of which must have an access line (the completeness gate).
func openDocsSeriesRun(args []string) error {
	return openDocsSeriesRunWith(context.Background(), args, openDocsSeriesDeps{
		stdout: os.Stdout, stderr: os.Stderr, loggingPace: openDocsLoggingDefaultPace,
	})
}

func openDocsSeriesRunWith(ctx context.Context, args []string, deps openDocsSeriesDeps) error {
	fs := newCommandFlagSet("open-docs-series", "-cgroup <cgroup.jsonl> -drive <open-docs.json> (-project <p> -namespace <ns> -run <id> | -lines <file> | -access-log <process>=<file> ...) -out <dir> [flags]",
		`Turns one run of loadgen open-docs into series.json (kind run), the form open-docs-judge reads.
Each `+openDocsRunCadence.String()+` from the drive's started to its ended it reads, for each Dispatch process whose life
the interval (t - `+openDocsRunCadence.String()+`, t] overlaps (one pod of the role -role in cgroup.jsonl or in a
container snapshot), the highest working set (memory_current less inactive_file) of its good
samples in the interval, with that sample's memory_max as the limit; and the documents open at t:
every document (all) and the drive's own (drive), whose line's caller is the report's
person_prefix or starts with person_prefix-. A document is open while at least one 101 socket to
its room is open, counted once (open-docs-day -h gives the rule). The measured window is the
drive's started + warmup_s for duration_s, or -from to -to.

It takes exactly one source of access lines: Cloud Logging (-project, -namespace and -run: the
container `+openDocsRunContainer+` of the pods labelled dispatch-loadtest/run=<run>, from the drive's
seeding_started to -log-settle after its ended, which it waits for), an extract (-lines), or
Dispatch's own stderr text, one file a process (-access-log); a copied entry is dropped. It
refuses (exit 1) a source with a socket line that has no caller, naming the source and how many
lines have none. Its Google calls use the default credentials of the machine it runs on.

The completeness gate: each socket record of open-docs.json needs its access line, a 101 line of
its room and caller whose close is within `+openDocsRunLineMatch.String()+` of the record's closed, each line serving one
record at most; drive.lines_missing counts the records without one, and the command prints
"lines missing: <n> of the drive's <k> sockets" when it is not 0.

A process's ended comes first from the container snapshots (-snapshot-before, -snapshot-after;
cluster.sh's containers-before.tsv and containers-after.tsv): a restartCount that rose is
oom_killed when the second snapshot's lastState.terminated.reason is OOMKilled and restart
otherwise, and a pod in the first snapshot and not the second is gone. Then a process whose good
samples stop more than `+openDocsRunGoneAfter.String()+` before the drive's ended is gone, and any other is running.
With the snapshots a process lives from the first reading when the snapshot before names its pod,
else from its first good sample, to the last reading when the snapshot after names it, else to
its last good sample; a pod a snapshot names with no good sample is a process with every reading
missing. Without them (a VM, or -access-log), each pod a sample of the run names is a process that
lives over the whole run, so a read the sampler missed is a missing reading.

series.json, schema 1:
  kind       run (open-docs-series) or day (open-docs-day)
  source     where the access lines and the memory were read
  cadence_s  memory and documents: 15 and 15 in a run, 60 and 15 in a day
  target     the documents the drive held (a run) or the peak (a day)
  measured   from and to: the measured window (in a day, the peak's instant, both)
  drive      null in a day; in a run caller_prefix, seeded_at, started, warmup_s, duration_s,
             sockets (the report's records) and lines_missing
  documents  each reading: at, all, drive (null in a day)
  processes  each Dispatch process: name, first, last ("" for a pod with no good sample), ended
             (running, rollout, restart, oom_killed, gone) and readings, each at, working_set
             and limit in bytes (null where missing), and limit_text where memory.max is not a
             number (max).`)
	cgroupPath := fs.String("cgroup", "", "the run's cgroup.jsonl, the sampler's 5 s samples of each container (required)")
	role := fs.String("role", "dispatch", "the role of cgroup.jsonl whose containers are Dispatch's processes, one a pod")
	drivePath := fs.String("drive", "", "the drive's report, open-docs.json (required)")
	project := fs.String("project", "", "GCP project whose Cloud Logging holds the run's access lines, with -namespace and -run")
	namespace := fs.String("namespace", "", "the copy's Kubernetes namespace, for Cloud Logging")
	runID := fs.String("run", "", "the run id of the copy's pods (label dispatch-loadtest/run), for Cloud Logging")
	linesPath := fs.String("lines", "", "read the access lines from this extract file (open-docs-day -lines-out; gzip or plain)")
	var accessLogs openDocsAccessLogs
	fs.Var(&accessLogs, "access-log", "read the access lines of <process> from Dispatch's own stderr text in <file> "+
		"(kubectl logs, docker logs; gzip or plain), as <process>=<file>; once for each process")
	snapshotBefore := fs.String("snapshot-before", "", "cluster.sh's container snapshot at the run's start, with -snapshot-after")
	snapshotAfter := fs.String("snapshot-after", "", "cluster.sh's container snapshot at the run's end, with -snapshot-before")
	fromText := fs.String("from", "", "the measured window's start, RFC 3339, with -to (default: the drive's started + warmup_s)")
	toText := fs.String("to", "", "the measured window's end, RFC 3339, with -from (default: its start + the drive's duration_s)")
	settle := fs.Duration("log-settle", openDocsRunLogSettle, "read Cloud Logging no sooner than this after the drive's ended, so the lines of its last sockets have arrived")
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
	var before, after map[string]openDocsContainerState
	if *snapshotBefore != "" {
		if before, err = openDocsReadSnapshot(*snapshotBefore, *role); err != nil {
			return err
		}
		if after, err = openDocsReadSnapshot(*snapshotAfter, *role); err != nil {
			return err
		}
	}

	// The access lines, and for each line's pod the file or log it came from, which a refusal names.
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
	processes := openDocsRunProcesses(samples, times, ended, before, after)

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

// openDocsReportTime is the time `name` of the drive's report at path, which the series needs; a
// report whose drive never got that far has it null.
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

// openDocsDriveCaller says whether an access line's caller is one of the drive's sockets: the
// drive logs socket k of document d in as <person_prefix>-<d>-<k>, so a caller that is
// person_prefix itself or starts with person_prefix and "-" is the drive's, and person-10 is not
// person-1's.
func openDocsDriveCaller(caller, prefix string) bool {
	return caller == prefix || strings.HasPrefix(caller, prefix+"-")
}

// openDocsRequireCallers refuses socket lines that carry no caller, naming the source of each
// (sourceOf, by the line's pod): the drive's count tells its lines from another load's by the
// caller alone.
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

// openDocsLinesMissing is the completeness gate: how many of the drive's socket records have no
// access line. A record's line is a 101 line of its room (doc) and caller whose close is within
// openDocsRunLineMatch of the record's closed, and each line is the line of one record at most; a
// record that never closed has none. Within one room and caller, the records in order of their
// close each take the earliest line not yet taken that is in their reach, which matches as many
// records as any assignment can, since every record's reach is as wide.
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

// openDocsContainerState is one container's line of cluster.sh's container_snapshot: its
// restartCount and lastState.terminated.reason ("" for none, which the snapshot writes as "-").
type openDocsContainerState struct {
	restarts int
	reason   string
}

// openDocsReadSnapshot reads the containers of role, by pod, from a file of cluster.sh's
// container_snapshot: one tab-separated line a container of role, pod, container, restartCount and
// lastState.terminated.reason.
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

// openDocsRunProcesses is each process of the run by name, with before and after the container
// snapshots (nil without them). With them, the processes are each pod with a good sample of the
// run (one in (times[0] − 15 s, ended]) and each pod that a snapshot names. Its life runs from
// times[0] when before names its pod (it was there when the drive started), else from its first good
// sample, to the last of times when after names its pod (it was there when the drive ended), else
// to its last good sample; a pod with no good sample lives at times[0] alone when only before names
// it, and at the last of times alone when only after does. Without them, as on a VM, where nothing
// but the sampler says which processes ran, the processes are each pod that a sample of the run
// names, good or the sampler's error line (a line naming no pod says the sampler found none, and
// names no process), and each lives over the whole run, so a read the sampler missed is a missing
// reading; its end is still openDocsRunEnd's, from its good samples alone. Its
// readings are at each of times whose interval (t − 15 s, t] overlaps its life: the highest working
// set of the interval's good samples, with that sample's memory.max as the limit, or null for both
// when the interval holds none.
func openDocsRunProcesses(samples []cgroupSample, times []time.Time, ended time.Time, before, after map[string]openDocsContainerState) []openDocsProcessSeries {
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
		p.Ended = openDocsRunEnd(pod, last, ended, before, after)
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

// openDocsMemoryLimit is a sample's memory.max text as a reading's limit: digits are the limit in
// bytes; any other text ("max", no limit) is no limit, with the text kept for the judge to name;
// "" (a line without memory_max) is no limit and no text.
func openDocsMemoryLimit(text string) (*int64, string) {
	if text == "" {
		return nil, ""
	}
	if n, err := strconv.ParseInt(text, 10, 64); err == nil && n >= 0 {
		return &n, ""
	}
	return nil, text
}

// openDocsRunEnd is how the process of pod, its last good sample at last (the zero time for none),
// ended in the run that ended at ended. With the container snapshots (before and after, nil without
// them): a restartCount that rose is oom_killed when the after reason is OOMKilled and restart
// otherwise (a pod missing from before started during the run, at 0), and a pod in before that is
// not in after is gone. Then a process whose good samples stop more than openDocsRunGoneAfter before
// ended is gone, and any other, one with no good sample too, is running.
func openDocsRunEnd(pod string, last, ended time.Time, before, after map[string]openDocsContainerState) string {
	if before != nil {
		b, inBefore := before[pod]
		a, inAfter := after[pod]
		switch {
		case inAfter && a.restarts > b.restarts && a.reason == openDocsReasonOOMKilled:
			return openDocsEndedOOMKilled
		case inAfter && a.restarts > b.restarts:
			return openDocsEndedRestart
		case inBefore && !inAfter:
			return openDocsEndedGone
		}
	}
	if !last.IsZero() && ended.Sub(last) > openDocsRunGoneAfter {
		return openDocsEndedGone
	}
	return openDocsEndedRunning
}
