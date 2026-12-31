package main

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

const searchTimesFile = "search-times.csv"

var searchTimesColumns = []string{"time", "route", "status", "elapsed_ms", searchDegradedField, searchMeaningPartialField, searchShapeField, searchFallbackField}

func runSearchTimes(args []string) error {
	return searchTimesCommand(context.Background(), args, os.Stdout, googleTokenSource, loggingQuota)
}

func searchTimesCommand(ctx context.Context, args []string, stdout io.Writer, tokenSource func(context.Context) (oauth2.TokenSource, error), pacing loggingPacing) error {
	fs := newCommandFlagSet("search-times", "-step <dir> -project <p> -view <view> -namespace <ns> -pod-prefix <run's Job name>-",
		"Reads a judged run's search request lines from a view of Cloud Logging, whole or as loadgen server-log writes them, and writes one row a line to the step's\n"+
			searchTimesFile+": "+strings.Join(searchTimesColumns, ", ")+". No row holds a search's text or its caller.\n"+
			"It reads the window that the step's "+reportFile+" gives, by each line's own time, and prints each route's rows\n"+
			"and how many were slower than 2.5 s or marked degraded, beside the answers that "+judgeInputFile+" counted\n"+
			"and, for lines of server-log, how many answers the servers numbered.")
	step := fs.String("step", "", "the judged run's directory (required)")
	project := fs.String("project", "", "the Google project that the pods ran in (required)")
	view := fs.String("view", "", "the log view that holds the pods' lines, projects/<p>/locations/<l>/buckets/<b>/views/<v> (required)")
	namespace := fs.String("namespace", "", "the pods' namespace (required)")
	prefix := fs.String("pod-prefix", "", "what each Dispatch pod of the run starts with (required)")
	loggingAPI := fs.String("logging-api", loggingBase, "Cloud Logging's base URL, for a test server")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if *step == "" || *project == "" || *namespace == "" || *prefix == "" || fs.NArg() > 0 {
		return errors.New("-step, -project, -namespace and -pod-prefix are required, and no argument")
	}
	if err := loggingViewGiven(*view); err != nil {
		return err
	}
	rep, _, err := readStepFile[report](filepath.Join(*step, reportFile), "report", "a judge report", false)
	if err != nil {
		return err
	}
	in, _, err := readStepFile[judgeInputJSON](filepath.Join(*step, judgeInputFile), "judge input", "judge-input's output", false)
	if err != nil {
		return err
	}
	tokens, err := tokenSource(ctx)
	if err != nil {
		return err
	}
	lr := &loggingReader{client: &http.Client{Timeout: 2 * time.Minute}, base: *loggingAPI, tokens: tokens, views: []string{*view}, pacing: pacing}
	path := filepath.Join(*step, searchTimesFile)
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	counts, numbered, err := writeSearchTimes(ctx, lr, f, searchTimesFilter(*namespace, *prefix), rep.Run.Window)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	rows, slow := 0, 0
	for _, route := range sortedKeys(counts) {
		c := counts[route]
		rows, slow = rows+c.rows, slow+c.slow
		_, _ = fmt.Fprintf(stdout, "%s: %d rows, %d slower than 2.5 s or degraded\n", route, c.rows, c.slow)
	}
	if rows == 0 {
		return lr.noLine(ctx, *view, fmt.Sprintf("a search answer of the pods %s* from %s to %s", *prefix,
			rep.Run.Window.From.UTC().Format(time.RFC3339), rep.Run.Window.To.UTC().Format(time.RFC3339)))
	}
	if len(numbered) > 0 {
		answers, read := numbered.totals()
		_, _ = fmt.Fprintf(stdout, "the servers numbered %d search answers from the first to the last line read of each, and %d of them were read\n", answers, read)
	}
	judged := "no search answers counted"
	if in.Void != nil && in.Void.SearchDegraded != nil {
		judged = fmt.Sprintf("%d search answers counted", in.Void.SearchDegraded.Answers)
	}
	_, err = fmt.Fprintf(stdout, "%s: %d rows, %d slower than 2.5 s or degraded; %s: %s\n", path, rows, slow, judgeInputFile, judged)
	return err
}

func searchTimesFilter(namespace, podPrefix string) string {
	var routes []string
	for _, m := range familyMounts(familySearch) {
		routes = append(routes, routeFilter(m.Method, m.Pattern))
	}
	return fmt.Sprintf(`resource.type="k8s_container" resource.labels.namespace_name=%q resource.labels.container_name="envoy-dispatch" resource.labels.pod_name:%q (%s)`,
		namespace, podPrefix, strings.Join(routes, " OR "))
}

type searchTimesCount struct{ rows, slow int }

func writeSearchTimes(ctx context.Context, lr *loggingReader, w io.Writer, filter string, window reportWindow) (map[string]*searchTimesCount, searchExtractSpans, error) {
	out := csv.NewWriter(w)
	if err := out.Write(searchTimesColumns); err != nil {
		return nil, nil, err
	}
	numbered := searchExtractSpans{}
	counts := map[string]*searchTimesCount{}
	var failed error
	err := lr.read(ctx, filter+" "+timeFilter(window.From.Add(-time.Minute), window.To.Add(2*time.Minute)), loggingPageSize, func(entries []loggingEntry) bool {
		for _, e := range entries {
			line, ok := parseRequestLine(time.Time{}, e.line())
			if !ok {
				// A logging agent can take a JSON line's time out of it, into the entry's timestamp.
				line, ok = parseRequestLine(e.Timestamp, e.line())
			}
			if !ok {
				failed = fmt.Errorf("the entry %s at %s is no request line", e.InsertID, e.Timestamp.UTC().Format(time.RFC3339Nano))
				return false
			}
			number, extract, err := searchExtractNumberOf(e.line())
			if err != nil {
				failed = fmt.Errorf("the entry %s at %s is no line of loadgen server-log: %w", e.InsertID, e.Timestamp.UTC().Format(time.RFC3339Nano), err)
				return false
			}
			if line.At.Before(window.From) || !line.At.Before(window.To) {
				continue
			}
			if extract {
				pod := ""
				if e.Resource != nil {
					pod = e.Resource.Labels["pod_name"]
				}
				numbered.add(pod, number)
			}
			route := line.Method + " " + line.Route
			c := counts[route]
			if c == nil {
				c = &searchTimesCount{}
				counts[route] = c
			}
			c.rows++
			if line.ElapsedMS > 2500 || line.degradedClass() != "" {
				c.slow++
			}
			if failed = out.Write([]string{line.At.UTC().Format(time.RFC3339Nano), route, strconv.Itoa(line.Status), strconv.FormatInt(line.ElapsedMS, 10),
				line.SearchDegraded, line.SearchMeaningPartial, line.SearchShape, line.SearchFallback}); failed != nil {
				return false
			}
		}
		return true
	})
	out.Flush()
	return counts, numbered, errors.Join(err, failed, out.Error())
}
