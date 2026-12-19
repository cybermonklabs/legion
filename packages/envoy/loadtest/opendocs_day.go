package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	openDocsDayDocCadence    = 15 * time.Second
	openDocsDayMemoryCadence = 60 * time.Second
)

// openDocsDayDeps lets tests inject stdout and zero logging pacing without altering production
// defaults.
type openDocsDayDeps struct {
	stdout      io.Writer
	loggingPace time.Duration
}

// openDocsDayRun is the main entrypoint for `loadgen open-docs-day`.
func openDocsDayRun(args []string) error {
	return openDocsDayRunWith(context.Background(), args, openDocsDayDeps{
		stdout:      os.Stdout,
		loggingPace: openDocsLoggingDefaultPace,
	})
}

func openDocsDayRunWith(ctx context.Context, args []string, deps openDocsDayDeps) error {
	fs := newCommandFlagSet("open-docs-day", "-project <p> -from <t> -to <t> [-view <view>] [-lines-out <file>] [-memory-out <file>] [-dispatch-url <url> -token-file <file> -mix-out <file> -reading-link <link>] -out <dir>",
		`Turns one production day into series.json (kind day), the form open-docs-judge reads, with
peak.json and, with -dispatch-url, the reading file that open-docs holds open.

It reads the document sockets' access lines from Cloud Logging (the container -container in the
namespace -namespace, from -from to -close-margin past -to, since a socket writes its line when it
closes; the project's _Default bucket keeps a line 30 days, and -view names the deployment's
longer request-log view for an older day) or from an extract (-lines). It reads each pod's memory
from Cloud Monitoring (kubernetes.io/container/memory/used_bytes with memory_type=non-evictable as
the working set, kubernetes.io/container/memory/limit_bytes as the limit, and
kubernetes.io/container/restart_count, from -from to -to) or from an extract (-memory). It keeps
the sockets whose close is in [-from, -to + -close-margin) and that opened before -to. Its Google
calls use the default credentials of the machine it runs on.

A document is open while at least one /ws/doc/{room} socket with status 101 to it is open, and it
counts once however many sockets and processes hold it. A socket is open from time - elapsed_ms to
time of its line; a refused upgrade (401, 503) is no socket. Documents are read each `+openDocsDayDocCadence.String()+` from
-from, memory each `+openDocsDayMemoryCadence.String()+` (Cloud Monitoring's points). An entry that copies another is
dropped: in Cloud Logging one with the same timestamp, pod and text; in an extract, the same line.
With -dispatch-url it reads the size of each document open at the peak as of the peak (GET
/api/v1/artifacts/{id}, the newest version created at or before it) and writes the reading file.

It prints "peak: <n> documents at <t> (<k> sockets; by_process <n> at <t>; instant_max <n> at <t>;
quietest_hour <t> peak <n>)", then the files it wrote.

peak.json:
  documents, at, sockets  the highest reading (the first on a tie), its instant, the sockets open
  by_process   count and at: the highest reading when a document counts once for each process
               that holds a socket to it
  instant_max  documents and at: the highest count at any instant, between the readings too
  quietest_hour  from and peak: the hour from -from whose highest reading is the lowest
  open         each document open at the peak: room (its artifact id) and sockets
The reading file (-mix-out): day; rule; source (log, query, view_after_30_days, sizes);
readings_s; peak (documents, at, sockets); rows (one per document open at the peak, largest first:
bytes and sockets, no id); bands (size bands under 4 KiB, 4-16 KiB, 16-64 KiB, 64-256 KiB, 256 KiB
or more, and socket bands 1, 2, 3, 4-6, 7 or more, each with label, min, max, documents, share
(percent, by largest remainder so a kind sums to 100.0) and for a size band sockets); reading.
The line extract (-lines-out, -lines) is one JSON object a line, {timestamp, time, pod, room,
status, elapsed_ms, caller}, of every socket-route line read, copies included, gzip when its name
ends in .gz. The memory extract (-memory-out, -memory) holds source, window, metrics, and
working_set, limit and restart_count, each a list of {pod, points} of [time, value] pairs.`)

	project := fs.String("project", "", "GCP project id (required to read Cloud Logging without -view, and Cloud Monitoring without -memory)")
	fromStr := fs.String("from", "", "the day's start, RFC 3339 (required)")
	toStr := fs.String("to", "", "the day's end, RFC 3339 (required), after -from by a whole number of "+openDocsDayDocCadence.String()+" cadences; the readings run from -from to one cadence before -to")
	closeMargin := fs.Duration("close-margin", 36*time.Hour, "how far past -to to read socket closes; 0 or more")
	view := fs.String("view", "", "whole Cloud Logging view name projects/<p>/locations/global/buckets/<b>/views/<v>, read in place of the project")
	linesPath := fs.String("lines", "", "read socket lines from JSONL extract file (gzip or plain) instead of Cloud Logging")
	memoryPath := fs.String("memory", "", "read pod memory from extract JSON file instead of Cloud Monitoring; only the window's points count, as from Cloud Monitoring")
	namespace := fs.String("namespace", "dispatch", "Kubernetes namespace, for Cloud Logging and Cloud Monitoring")
	container := fs.String("container", openDocsRunContainer, "Kubernetes container name, for Cloud Logging and Cloud Monitoring")
	apiBase := fs.String("api", "", "override Google API base URL (test servers; sends no token)")
	dispatchURL := fs.String("dispatch-url", "", "Dispatch base URL for fetching document sizes at the peak (requires -mix-out)")
	tokenFile := fs.String("token-file", "", "file holding the Dispatch bearer token, for the size reads (never printed)")
	mixOut := fs.String("mix-out", "", "output path for the reading file (requires -dispatch-url)")
	readingLink := fs.String("reading-link", "", "reading document link recorded in the reading file as reading")
	linesOut := fs.String("lines-out", "", "write every socket-route line read to this extract file")
	memoryOut := fs.String("memory-out", "", "write the memory extract read to this file")
	outDir := fs.String("out", "", "output directory for series.json and peak.json (required)")

	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}

	if *fromStr == "" || *toStr == "" {
		return fmt.Errorf("-from and -to are required")
	}
	if *outDir == "" {
		return fmt.Errorf("-out is required")
	}
	from, err := time.Parse(time.RFC3339Nano, *fromStr)
	if err != nil {
		return fmt.Errorf("parse -from %q: %w", *fromStr, err)
	}
	to, err := time.Parse(time.RFC3339Nano, *toStr)
	if err != nil {
		return fmt.Errorf("parse -to %q: %w", *toStr, err)
	}
	from = from.UTC()
	to = to.UTC()
	if !to.After(from) {
		return fmt.Errorf("-to (%s) must be after -from (%s)", to.Format(time.RFC3339), from.Format(time.RFC3339))
	}
	// The day's readings run each cadence from -from to one cadence before -to, so a span of whole
	// cadences ends one cadence after the last reading, where the judge takes the day's end to be.
	if span := to.Sub(from); span%openDocsDayDocCadence != 0 {
		return fmt.Errorf("the span from -from (%s) to -to (%s) is %s, which is not a whole number of the %s cadence of the day's readings",
			from.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano), span, openDocsDayDocCadence)
	}
	if *closeMargin < 0 {
		return fmt.Errorf("-close-margin must be non-negative")
	}
	if *view != "" {
		if err := openDocsValidateView(*view); err != nil {
			return err
		}
	}
	if *dispatchURL != "" && *mixOut == "" {
		return fmt.Errorf("-mix-out is required when -dispatch-url is set")
	}
	if *mixOut != "" && *dispatchURL == "" {
		return fmt.Errorf("-dispatch-url is required when -mix-out is set")
	}

	var dispatchToken string
	if err := readCredentials(credentialFile{"-token", "-token-file", *tokenFile, &dispatchToken}); err != nil {
		return err
	}

	logFilter := openDocsLogFilter{
		Namespace: *namespace,
		Container: *container,
		From:      from,
		To:        to.Add(*closeMargin),
	}
	keepLines := *linesOut != ""

	// Read access lines.
	var lineRes openDocsLineReadResult
	var lineSource string
	if *linesPath != "" {
		lineRes, err = openDocsReadLinesFile(*linesPath, keepLines)
		if err != nil {
			return err
		}
		lineSource = "lines:" + *linesPath
	} else {
		client := &openDocsLoggingClient{
			API:       *apiBase,
			Pace:      deps.loggingPace,
			KeepLines: keepLines,
		}
		lineRes, err = client.read(ctx, openDocsLogReadParams{
			Project:           *project,
			View:              *view,
			openDocsLogFilter: logFilter,
		})
		if err != nil {
			return err
		}
		if *view != "" {
			lineSource = "cloud-logging:" + *view
		} else {
			lineSource = "cloud-logging:projects/" + *project
		}
	}

	// Read memory series.
	var memExtract openDocsMemoryExtract
	var memSource string
	if *memoryPath != "" {
		if err := readJSONFile(*memoryPath, &memExtract); err != nil {
			return fmt.Errorf("read -memory: %w", err)
		}
		memSource = "memory:" + *memoryPath
	} else {
		client := &openDocsMonitoringClient{API: *apiBase}
		memExtract, err = client.read(ctx, openDocsMonitoringReadParams{
			Project:   *project,
			Namespace: *namespace,
			Container: *container,
			From:      from,
			To:        to,
		})
		if err != nil {
			return err
		}
		memSource = "cloud-monitoring:projects/" + *project
	}

	// Filter sockets to the day window and compute readings + peak.
	daySockets := openDocsFilterDaySockets(lineRes.Sockets, from, to, *closeMargin)
	docReadings, peak := openDocsAnalyzeDay(daySockets, from, to, openDocsDayDocCadence)
	procs := openDocsBuildDayProcesses(memExtract, from, to, openDocsDayMemoryCadence)

	series := openDocsSeries{
		Schema: openDocsSeriesSchema,
		Kind:   openDocsKindDay,
		Source: lineSource + "; " + memSource,
		CadenceS: openDocsSeriesCadence{
			Memory:    int(openDocsDayMemoryCadence / time.Second),
			Documents: int(openDocsDayDocCadence / time.Second),
		},
		Target: peak.Documents,
		Measured: openDocsSeriesWindow{
			From: peak.At,
			To:   peak.At,
		},
		Drive:     nil,
		Documents: docReadings,
		Processes: procs,
	}

	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		return fmt.Errorf("create output directory %s: %w", *outDir, err)
	}
	seriesPath := filepath.Join(*outDir, "series.json")
	peakPath := filepath.Join(*outDir, "peak.json")
	if err := openDocsWriteSeries(seriesPath, series); err != nil {
		return fmt.Errorf("write %s: %w", seriesPath, err)
	}
	if err := openDocsWriteJSON(peakPath, peak); err != nil {
		return fmt.Errorf("write %s: %w", peakPath, err)
	}
	written := []string{seriesPath, peakPath}

	if *linesOut != "" {
		if err := openDocsWriteLinesFile(*linesOut, lineRes.AllLines); err != nil {
			return err
		}
		written = append(written, *linesOut)
	}
	if *memoryOut != "" {
		if err := openDocsWriteJSON(*memoryOut, memExtract); err != nil {
			return fmt.Errorf("write %s: %w", *memoryOut, err)
		}
		written = append(written, *memoryOut)
	}

	if *dispatchURL != "" {
		peakAt, err := time.Parse(time.RFC3339Nano, peak.At)
		if err != nil {
			return fmt.Errorf("parse peak.at %q: %w", peak.At, err)
		}
		rows := make([]openDocsMixRow, 0, len(peak.Open))
		httpClient := &http.Client{Timeout: 30 * time.Second}
		for _, room := range peak.Open {
			sz, err := openDocsFetchArtifactSizeAt(ctx, httpClient, *dispatchURL, dispatchToken, room.Room, peakAt)
			if err != nil {
				return err
			}
			rows = append(rows, openDocsMixRow{Bytes: sz, Sockets: room.Sockets})
		}
		mix := openDocsBuildMix(
			openDocsSeriesWindow{
				From: from.Format(time.RFC3339Nano),
				To:   to.Format(time.RFC3339Nano),
			},
			logFilter.String(),
			int(openDocsDayDocCadence/time.Second),
			peak.At,
			rows,
			*readingLink,
		)
		if err := openDocsWriteJSON(*mixOut, mix); err != nil {
			return fmt.Errorf("write %s: %w", *mixOut, err)
		}
		written = append(written, *mixOut)
	}

	fmt.Fprintf(deps.stdout,
		"peak: %d documents at %s (%d sockets; by_process %d at %s; instant_max %d at %s; quietest_hour %s peak %d)\n",
		peak.Documents, peak.At, peak.Sockets,
		peak.ByProcess.Count, peak.ByProcess.At,
		peak.InstantMax.Documents, peak.InstantMax.At,
		peak.QuietestHour.From, peak.QuietestHour.Peak,
	)
	fmt.Fprintf(deps.stdout, "wrote: %s\n", strings.Join(written, ", "))
	return nil
}

type openDocsArtifactResponse struct {
	ID       string                    `json:"id"`
	Versions []openDocsArtifactVersion `json:"versions"`
}

type openDocsArtifactVersion struct {
	Number    int    `json:"number"`
	CreatedAt string `json:"created_at"`
	Size      int64  `json:"size"`
}

// openDocsFetchArtifactSizeAt fetches GET <baseURL>/api/v1/artifacts/{id} and returns the
// size of the newest version whose created_at is at or before peakAt.
func openDocsFetchArtifactSizeAt(
	ctx context.Context,
	httpClient *http.Client,
	baseURL, bearerToken, id string,
	peakAt time.Time,
) (int64, error) {
	endpoint := strings.TrimRight(baseURL, "/") + "/api/v1/artifacts/" + url.PathEscape(id)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, fmt.Errorf("artifact %s request: %w", id, err)
	}
	if bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+bearerToken)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, fmt.Errorf("fetch artifact %s: %w", id, err)
	}
	body, readErr := io.ReadAll(resp.Body)
	resp.Body.Close()
	if readErr != nil {
		return 0, fmt.Errorf("read artifact %s response: %w", id, readErr)
	}
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("fetch artifact %s: status %d: %s", id, resp.StatusCode, trunc(body))
	}
	var art openDocsArtifactResponse
	if err := json.Unmarshal(body, &art); err != nil {
		return 0, fmt.Errorf("decode artifact %s: %w", id, err)
	}

	found := false
	var bestTime time.Time
	var bestNumber int
	var bestSize int64
	for _, v := range art.Versions {
		ct, err := time.Parse(time.RFC3339Nano, v.CreatedAt)
		if err != nil {
			return 0, fmt.Errorf("artifact %s version %d created_at %q: %w", id, v.Number, v.CreatedAt, err)
		}
		ct = ct.UTC()
		if ct.After(peakAt) {
			continue
		}
		if !found || ct.After(bestTime) || (ct.Equal(bestTime) && v.Number > bestNumber) {
			found = true
			bestTime = ct
			bestNumber = v.Number
			bestSize = v.Size
		}
	}
	if !found {
		return 0, fmt.Errorf("artifact %s has no version at or before %s", id, peakAt.UTC().Format(time.RFC3339Nano))
	}
	return bestSize, nil
}
