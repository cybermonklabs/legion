package main

import (
	"context"
	"flag"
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

type openDocsDayDeps struct {
	stdout      io.Writer
	loggingPace time.Duration
}

const openDocsDayHelp = `series.json is described by loadgen open-docs-series --help. peak.json holds the peak of the day's
open documents, read each 15 s from -from:
  documents, at, sockets  the highest reading (the first on a tie), its time and its open sockets
  by_process              count and at: the highest reading when a document counts once for each
                          process that holds a socket to it
  instant_max             documents and at: the highest count at any time, between readings too
  quietest_hour           from and peak: the hour, counted from -from, whose highest reading is the
                          lowest (the first on a tie), and that reading
  open                    each document open at the peak: room (its id) and sockets, most first
The reading file of -mix-out holds day, rule (when a document counts as open), source, readings_s
(the seconds between the readings), peak, rows (bytes and sockets of each document open at the peak,
the largest first), bands (the rows by size and by sockets) and reading (-reading-link).`

func openDocsDayRun(args []string) error {
	return openDocsDayRunWith(context.Background(), args, openDocsDayDeps{
		stdout:      os.Stdout,
		loggingPace: openDocsLoggingDefaultPace,
	})
}

func openDocsDayRunWith(ctx context.Context, args []string, deps openDocsDayDeps) error {
	fs := newCommandFlagSet("open-docs-day", flag.ExitOnError)

	project := fs.String("project", "", "GCP project id (required when calling Cloud Logging without -view, or Cloud Monitoring)")
	fromStr := fs.String("from", "", "day start timestamp (RFC 3339, required)")
	toStr := fs.String("to", "", "day end timestamp (RFC 3339, required)")
	closeMargin := fs.Duration("close-margin", 36*time.Hour, "how far past -to to read socket closes")
	view := fs.String("view", "", "whole Cloud Logging view name projects/<p>/locations/global/buckets/<b>/views/<v>")
	linesPath := fs.String("lines", "", "read socket lines from JSONL extract file (gzip or plain) instead of Cloud Logging")
	memoryPath := fs.String("memory", "", "read pod memory from extract JSON file instead of Cloud Monitoring")
	namespace := fs.String("namespace", "dispatch", "Kubernetes namespace")
	container := fs.String("container", openDocsRunContainer, "Kubernetes container name")
	apiBase := fs.String("api", "", "override Google API base URL (test servers; sends no token)")
	dispatchURL := fs.String("dispatch-url", "", "Dispatch base URL for fetching document sizes at the peak")
	tokenFile := fs.String("token-file", "", "file holding the Dispatch bearer token (never printed)")
	mixOut := fs.String("mix-out", "", "output path for the reading file (requires -dispatch-url)")
	readingLink := fs.String("reading-link", "", "reading document link recorded in the reading file")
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

type openDocsArtifactVersion struct {
	Number    int    `json:"number"`
	CreatedAt string `json:"created_at"`
	Size      int64  `json:"size"`
}

func openDocsFetchArtifactSizeAt(
	ctx context.Context,
	httpClient *http.Client,
	baseURL, bearerToken, id string,
	peakAt time.Time,
) (int64, error) {
	var versions []openDocsArtifactVersion
	for {
		endpoint := fmt.Sprintf("%s/api/v2/artifacts/%s/versions?limit=200&offset=%d",
			strings.TrimRight(baseURL, "/"), url.PathEscape(id), len(versions))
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
		items, total, err := pageItems[openDocsArtifactVersion](body)
		if err != nil {
			return 0, fmt.Errorf("decode artifact %s: %w", id, err)
		}
		versions = append(versions, items...)
		if len(items) == 0 || len(versions) >= total {
			break
		}
	}

	found := false
	var bestTime time.Time
	var bestNumber int
	var bestSize int64
	for _, v := range versions {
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
