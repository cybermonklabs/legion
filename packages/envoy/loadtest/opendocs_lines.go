package main

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

const (
	openDocsLoggingDefaultAPI  = "https://logging.googleapis.com"
	openDocsCloudScope         = "https://www.googleapis.com/auth/cloud-platform"
	openDocsLoggingPageSize    = 1000
	openDocsLoggingDefaultPace = 2 * time.Second
	// Cloud Logging's read quota is a count a minute that every reader of the project shares, so
	// the retries' backoff (openDocsRetryDelay: 1 s, doubling, at most 60 s) spans more than two
	// minutes.
	openDocsLoggingMaxRetries = 8
	openDocsRetryDefaultBase  = time.Second
	openDocsDocRoute          = "/ws/doc/{room}"
	openDocsDocPathPrefix     = "/ws/doc/"
)

// openDocsSocket is one parsed document-socket access line returned by every line reader.
type openDocsSocket struct {
	Timestamp time.Time
	Pod       string
	Room      string
	Status    int
	ElapsedMS int64
	Caller    string
	HasCaller bool
	Open      time.Time
	Close     time.Time
}

// openDocsExtractLine is one JSON line in the extract form (-lines, -lines-out).
// Caller is omitted when the source did not provide one.
type openDocsExtractLine struct {
	Timestamp string  `json:"timestamp"`
	Time      string  `json:"time"`
	Pod       string  `json:"pod"`
	Room      string  `json:"room"`
	Status    int     `json:"status"`
	ElapsedMS int64   `json:"elapsed_ms"`
	Caller    *string `json:"caller,omitempty"`
}

// openDocsLineReadResult holds the parsed sockets and raw extract lines returned by a reader.
type openDocsLineReadResult struct {
	// Sockets holds de-duplicated status=101 socket lines.
	Sockets []openDocsSocket
	// AllLines holds every socket-route line read, of any status and with copies preserved,
	// in the order read (populated only when requested for -lines-out).
	AllLines []openDocsExtractLine
	// DroppedCopies is the count of exact-copy entries dropped by de-duplication.
	DroppedCopies int
	// RefusedCount is the count of distinct non-101 socket-route lines (e.g. 401, 503).
	RefusedCount int
}

func (r *openDocsLineReadResult) add(sock openDocsSocket, line openDocsExtractLine, keepLines, copied bool) {
	if keepLines {
		r.AllLines = append(r.AllLines, line)
	}
	if copied {
		r.DroppedCopies++
		return
	}
	if sock.Status != http.StatusSwitchingProtocols {
		r.RefusedCount++
		return
	}
	r.Sockets = append(r.Sockets, sock)
}

// openDocsLogFilter builds a Cloud Logging filter for Dispatch document-socket lines.
// Both open-docs-day and open-docs-series reuse it.
type openDocsLogFilter struct {
	Namespace string
	Container string
	RunID     string
	From      time.Time
	To        time.Time
}

// String renders the Cloud Logging filter expression.
func (f openDocsLogFilter) String() string {
	parts := []string{
		`resource.type="k8s_container"`,
		fmt.Sprintf(`resource.labels.namespace_name=%q`, f.Namespace),
		fmt.Sprintf(`resource.labels.container_name=%q`, f.Container),
	}
	if f.RunID != "" {
		parts = append(parts, fmt.Sprintf(`labels."k8s-pod/dispatch-loadtest/run"=%q`, f.RunID))
	}
	parts = append(parts,
		`(textPayload:"route=/ws/doc/{room}" OR jsonPayload.route="/ws/doc/{room}")`,
		fmt.Sprintf(`timestamp>=%q`, f.From.UTC().Format(time.RFC3339Nano)),
		fmt.Sprintf(`timestamp<%q`, f.To.UTC().Format(time.RFC3339Nano)),
	)
	return strings.Join(parts, " AND ")
}

// openDocsValidateView checks that view has the whole Cloud Logging view shape:
// projects/<project>/locations/global/buckets/<bucket>/views/<view>.
func openDocsValidateView(view string) error {
	parts := strings.Split(view, "/")
	if len(parts) != 8 ||
		parts[0] != "projects" || parts[1] == "" ||
		parts[2] != "locations" || parts[3] != "global" ||
		parts[4] != "buckets" || parts[5] == "" ||
		parts[6] != "views" || parts[7] == "" {
		return fmt.Errorf("invalid -view %q: expected projects/<project>/locations/global/buckets/<bucket>/views/<view>", view)
	}
	for _, p := range parts {
		if strings.ContainsAny(p, " \t\r\n") {
			return fmt.Errorf("invalid -view %q: whitespace in view name", view)
		}
	}
	return nil
}

// openDocsParseLogfmt splits a logfmt line into key=value pairs, unquoting double-quoted values.
func openDocsParseLogfmt(line string) map[string]string {
	fields := make(map[string]string, 16)
	i := 0
	n := len(line)
	for i < n {
		for i < n && (line[i] == ' ' || line[i] == '\t' || line[i] == '\r' || line[i] == '\n') {
			i++
		}
		if i >= n {
			break
		}
		keyStart := i
		for i < n && line[i] != '=' && line[i] != ' ' && line[i] != '\t' {
			i++
		}
		key := line[keyStart:i]
		if i >= n || line[i] != '=' {
			continue
		}
		i++ // skip '='
		if i < n && line[i] == '"' {
			valStart := i
			i++
			for i < n {
				if line[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if line[i] == '"' {
					i++
					break
				}
				i++
			}
			raw := line[valStart:i]
			if unq, err := strconv.Unquote(raw); err == nil {
				fields[key] = unq
			} else {
				fields[key] = strings.Trim(raw, `"`)
			}
		} else {
			valStart := i
			for i < n && line[i] != ' ' && line[i] != '\t' && line[i] != '\r' && line[i] != '\n' {
				i++
			}
			fields[key] = line[valStart:i]
		}
	}
	return fields
}

// openDocsAccessFields is the fields of one Dispatch access-log line in either form Dispatch
// writes: one JSON object (logging.NewCloudHandler), each string member as it is and any other
// member as its JSON text, or the logfmt of slog's text handler, which a build before it writes.
func openDocsAccessFields(line string) map[string]string {
	if !strings.HasPrefix(line, "{") {
		return openDocsParseLogfmt(line)
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal([]byte(line), &members); err != nil {
		return nil
	}
	fields := make(map[string]string, len(members))
	for key, raw := range members {
		var text string
		if json.Unmarshal(raw, &text) != nil {
			text = string(raw)
		}
		fields[key] = text
	}
	return fields
}

// openDocsParseAccessLine parses one Dispatch access-log line in either form
// (openDocsAccessFields): a JSON entry's jsonPayload or a raw JSON line, or a text line. Lines
// whose route is not /ws/doc/{room} return ok=false with a nil error.
func openDocsParseAccessLine(entryTimestamp, pod, line string) (openDocsSocket, bool, error) {
	fields := openDocsAccessFields(line)
	if fields["route"] != openDocsDocRoute {
		return openDocsSocket{}, false, nil
	}
	path := fields["path"]
	if !strings.HasPrefix(path, openDocsDocPathPrefix) {
		return openDocsSocket{}, false, nil
	}
	room := strings.TrimPrefix(path, openDocsDocPathPrefix)
	if q := strings.IndexByte(room, '?'); q >= 0 {
		room = room[:q]
	}
	if room == "" {
		return openDocsSocket{}, false, nil
	}

	lineTimeStr := fields["time"]
	lineTime, err := time.Parse(time.RFC3339Nano, lineTimeStr)
	if err != nil {
		return openDocsSocket{}, false, fmt.Errorf("parse access line time %q: %w", lineTimeStr, err)
	}
	lineTime = lineTime.UTC()

	ts := lineTime
	if entryTimestamp != "" {
		ts, err = time.Parse(time.RFC3339Nano, entryTimestamp)
		if err != nil {
			return openDocsSocket{}, false, fmt.Errorf("parse entry timestamp %q: %w", entryTimestamp, err)
		}
		ts = ts.UTC()
	}

	status, err := strconv.Atoi(fields["status"])
	if err != nil {
		return openDocsSocket{}, false, fmt.Errorf("parse status %q: %w", fields["status"], err)
	}
	elapsedMS, err := strconv.ParseInt(fields["elapsed_ms"], 10, 64)
	if err != nil {
		return openDocsSocket{}, false, fmt.Errorf("parse elapsed_ms %q: %w", fields["elapsed_ms"], err)
	}
	caller, hasCaller := fields["caller"]

	return openDocsSocket{
		Timestamp: ts,
		Pod:       pod,
		Room:      room,
		Status:    status,
		ElapsedMS: elapsedMS,
		Caller:    caller,
		HasCaller: hasCaller,
		Open:      lineTime.Add(-time.Duration(elapsedMS) * time.Millisecond),
		Close:     lineTime,
	}, true, nil
}

func openDocsSocketToExtract(s openDocsSocket, rawTS string) openDocsExtractLine {
	ts := rawTS
	if ts == "" {
		ts = s.Timestamp.UTC().Format(time.RFC3339Nano)
	}
	el := openDocsExtractLine{
		Timestamp: ts,
		Time:      s.Close.UTC().Format(time.RFC3339Nano),
		Pod:       s.Pod,
		Room:      s.Room,
		Status:    s.Status,
		ElapsedMS: s.ElapsedMS,
	}
	if s.HasCaller {
		c := s.Caller
		el.Caller = &c
	}
	return el
}

// openDocsGoogleBaseAndToken resolves the API base URL and obtains Google default credentials
// when api is empty (production); a non-empty api override (test servers) sends no token.
func openDocsGoogleBaseAndToken(ctx context.Context, api, defaultAPI string) (string, oauth2.TokenSource, error) {
	if base := strings.TrimRight(api, "/"); base != "" {
		return base, nil, nil
	}
	ts, err := google.DefaultTokenSource(ctx, openDocsCloudScope)
	if err != nil {
		return "", nil, fmt.Errorf("google default token source: %w", err)
	}
	return defaultAPI, ts, nil
}

// openDocsGoogleCall executes one Google API request with retries on transport errors, 429 and 5xx,
// decoding a 200 JSON response into out.
func openDocsGoogleCall(
	ctx context.Context,
	httpClient *http.Client,
	ts oauth2.TokenSource,
	maxRetries int,
	call, service string,
	newReq func() (*http.Request, error),
	out any,
) error {
	for attempt := range maxRetries + 1 {
		req, err := newReq()
		if err != nil {
			return err
		}
		if ts != nil {
			tok, err := ts.Token()
			if err != nil {
				return fmt.Errorf("google token: %w", err)
			}
			req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			if attempt == maxRetries {
				return fmt.Errorf("%s: %w", call, err)
			}
			if !sleepUntil(ctx, time.Now().Add(openDocsRetryDelay(nil, attempt))) {
				return ctx.Err()
			}
			continue
		}
		body, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			return fmt.Errorf("read %s response: %w", service, readErr)
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			if attempt == maxRetries {
				return fmt.Errorf("%s: status %d: %s", call, resp.StatusCode, trunc(body))
			}
			if !sleepUntil(ctx, time.Now().Add(openDocsRetryDelay(resp, attempt))) {
				return ctx.Err()
			}
			continue
		}
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("%s: status %d: %s", call, resp.StatusCode, trunc(body))
		}
		if err := json.Unmarshal(body, out); err != nil {
			return fmt.Errorf("decode %s page: %w", service, err)
		}
		return nil
	}
	return nil
}

// openDocsRetryDelay computes the wait duration for a retryable HTTP response.
func openDocsRetryDelay(resp *http.Response, attempt int) time.Duration {
	if resp != nil {
		if ra := strings.TrimSpace(resp.Header.Get("Retry-After")); ra != "" {
			if secs, err := strconv.Atoi(ra); err == nil && secs > 0 {
				return min(time.Duration(secs)*time.Second, 60*time.Second)
			}
		}
	}
	return min(openDocsRetryDefaultBase<<attempt, 60*time.Second)
}

// openDocsLogReadParams names the source and filter for a Cloud Logging entries:list read.
type openDocsLogReadParams struct {
	Project string
	View    string
	openDocsLogFilter
}

// openDocsLoggingClient reads Dispatch access lines from Cloud Logging's entries:list API.
type openDocsLoggingClient struct {
	API       string
	Pace      time.Duration
	KeepLines bool
}

type openDocsLogListRequest struct {
	ResourceNames []string `json:"resourceNames"`
	Filter        string   `json:"filter"`
	OrderBy       string   `json:"orderBy"`
	PageSize      int      `json:"pageSize"`
	PageToken     string   `json:"pageToken,omitempty"`
}

type openDocsLogListResponse struct {
	Entries       []openDocsLogEntry `json:"entries"`
	NextPageToken string             `json:"nextPageToken"`
}

// openDocsLogEntry is one Cloud Logging entry: a line of the JSON form is its jsonPayload, one of
// the text form its textPayload.
type openDocsLogEntry struct {
	TextPayload string          `json:"textPayload"`
	JSONPayload json.RawMessage `json:"jsonPayload"`
	Timestamp   string          `json:"timestamp"`
	Resource    struct {
		Labels map[string]string `json:"labels"`
	} `json:"resource"`
}

// payload is the entry's line: its jsonPayload where it has one, else its textPayload.
func (e openDocsLogEntry) payload() string {
	if len(e.JSONPayload) > 0 {
		return string(e.JSONPayload)
	}
	return e.TextPayload
}

type openDocsLogDedupKey struct {
	timestamp string
	pod       string
	text      string
}

func (c *openDocsLoggingClient) read(ctx context.Context, p openDocsLogReadParams) (openDocsLineReadResult, error) {
	var resourceNames []string
	if p.View != "" {
		if err := openDocsValidateView(p.View); err != nil {
			return openDocsLineReadResult{}, err
		}
		resourceNames = []string{p.View}
	} else {
		if p.Project == "" {
			return openDocsLineReadResult{}, fmt.Errorf("-project is required when reading Cloud Logging without -view")
		}
		resourceNames = []string{"projects/" + p.Project}
	}

	base, ts, err := openDocsGoogleBaseAndToken(ctx, c.API, openDocsLoggingDefaultAPI)
	if err != nil {
		return openDocsLineReadResult{}, err
	}

	httpClient := &http.Client{Timeout: 2 * time.Minute}
	filter := p.openDocsLogFilter.String()
	endpoint := base + "/v2/entries:list"
	seen := make(map[openDocsLogDedupKey]struct{})
	var res openDocsLineReadResult
	var pageToken string
	var lastReq time.Time

	for {
		if !lastReq.IsZero() && c.Pace > 0 {
			if wait := c.Pace - time.Since(lastReq); wait > 0 {
				if !sleepUntil(ctx, time.Now().Add(wait)) {
					return openDocsLineReadResult{}, ctx.Err()
				}
			}
		}

		reqBody, err := json.Marshal(openDocsLogListRequest{
			ResourceNames: resourceNames,
			Filter:        filter,
			OrderBy:       "timestamp asc",
			PageSize:      openDocsLoggingPageSize,
			PageToken:     pageToken,
		})
		if err != nil {
			return openDocsLineReadResult{}, fmt.Errorf("marshal entries:list request: %w", err)
		}

		var page openDocsLogListResponse
		err = openDocsGoogleCall(ctx, httpClient, ts, openDocsLoggingMaxRetries, "cloud logging entries:list", "cloud logging", func() (*http.Request, error) {
			lastReq = time.Now()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(reqBody))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Content-Type", "application/json")
			return req, nil
		}, &page)
		if err != nil {
			return openDocsLineReadResult{}, err
		}

		for _, entry := range page.Entries {
			pod := entry.Resource.Labels["pod_name"]
			payload := entry.payload()
			sock, ok, err := openDocsParseAccessLine(entry.Timestamp, pod, payload)
			if err != nil {
				return openDocsLineReadResult{}, err
			}
			if !ok {
				continue
			}
			var el openDocsExtractLine
			if c.KeepLines {
				el = openDocsSocketToExtract(sock, entry.Timestamp)
			}
			key := openDocsLogDedupKey{
				timestamp: entry.Timestamp,
				pod:       pod,
				text:      payload,
			}
			_, dup := seen[key]
			if !dup {
				seen[key] = struct{}{}
			}
			res.add(sock, el, c.KeepLines, dup)
		}
		if page.NextPageToken == "" {
			break
		}
		if page.NextPageToken == pageToken {
			return openDocsLineReadResult{}, fmt.Errorf("cloud logging entries:list repeated page token")
		}
		pageToken = page.NextPageToken
	}

	return res, nil
}

// openDocsOpenMaybeGzip opens path and transparently wraps it in gzip.Reader when the first
// two bytes match the gzip magic header (0x1f 0x8b).
func openDocsOpenMaybeGzip(path string) (io.Reader, func() error, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	br := bufio.NewReaderSize(f, 64*1024)
	magic, err := br.Peek(2)
	if err == nil && len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		gz, err := gzip.NewReader(br)
		if err != nil {
			f.Close()
			return nil, nil, err
		}
		return gz, func() error {
			err1 := gz.Close()
			err2 := f.Close()
			if err1 != nil {
				return err1
			}
			return err2
		}, nil
	}
	return br, f.Close, nil
}

// openDocsReadLinesFile reads a JSONL extract file (gzip or plain) and de-duplicates identical lines.
func openDocsReadLinesFile(path string, keepLines bool) (openDocsLineReadResult, error) {
	r, closeFn, err := openDocsOpenMaybeGzip(path)
	if err != nil {
		return openDocsLineReadResult{}, fmt.Errorf("open lines %s: %w", path, err)
	}
	defer closeFn()

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	seen := make(map[string]struct{})
	var res openDocsLineReadResult
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		raw := strings.TrimRight(scanner.Text(), "\r\n")
		if strings.TrimSpace(raw) == "" {
			continue
		}
		var el openDocsExtractLine
		if err := json.Unmarshal([]byte(raw), &el); err != nil {
			return openDocsLineReadResult{}, fmt.Errorf("decode %s line %d: %w", path, lineNum, err)
		}
		_, dup := seen[raw]
		if !dup {
			seen[raw] = struct{}{}
		}

		closeTime, err := time.Parse(time.RFC3339Nano, el.Time)
		if err != nil {
			return openDocsLineReadResult{}, fmt.Errorf("parse %s line %d time %q: %w", path, lineNum, el.Time, err)
		}
		closeTime = closeTime.UTC()
		ts := closeTime
		if el.Timestamp != "" {
			ts, err = time.Parse(time.RFC3339Nano, el.Timestamp)
			if err != nil {
				return openDocsLineReadResult{}, fmt.Errorf("parse %s line %d timestamp %q: %w", path, lineNum, el.Timestamp, err)
			}
			ts = ts.UTC()
		}

		sock := openDocsSocket{
			Timestamp: ts,
			Pod:       el.Pod,
			Room:      el.Room,
			Status:    el.Status,
			ElapsedMS: el.ElapsedMS,
			HasCaller: el.Caller != nil,
			Open:      closeTime.Add(-time.Duration(el.ElapsedMS) * time.Millisecond),
			Close:     closeTime,
		}
		if el.Caller != nil {
			sock.Caller = *el.Caller
		}
		res.add(sock, el, keepLines, dup)
	}
	if err := scanner.Err(); err != nil {
		return openDocsLineReadResult{}, fmt.Errorf("read %s: %w", path, err)
	}
	return res, nil
}

// openDocsWriteLinesFile writes every extract line in order. If path ends in .gz, it writes gzip.
func openDocsWriteLinesFile(path string, lines []openDocsExtractLine) error {
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create lines output %s: %w", path, err)
	}
	var out io.Writer = f
	var gzw *gzip.Writer
	if strings.HasSuffix(path, ".gz") {
		gzw = gzip.NewWriter(f)
		out = gzw
	}
	bw := bufio.NewWriterSize(out, 64*1024)
	enc := json.NewEncoder(bw)
	enc.SetEscapeHTML(false)
	for _, l := range lines {
		if err := enc.Encode(l); err != nil {
			if gzw != nil {
				gzw.Close()
			}
			f.Close()
			return fmt.Errorf("write lines output %s: %w", path, err)
		}
	}
	if err := bw.Flush(); err != nil {
		if gzw != nil {
			gzw.Close()
		}
		f.Close()
		return fmt.Errorf("flush lines output %s: %w", path, err)
	}
	if gzw != nil {
		if err := gzw.Close(); err != nil {
			f.Close()
			return fmt.Errorf("close gzip lines output %s: %w", path, err)
		}
	}
	return f.Close()
}

type openDocsRawDedupKey struct {
	process string
	line    string
}

// openDocsReadAccessLogs reads Dispatch's raw stderr logs given as <process>=<file> specs, each
// line in either form (openDocsAccessFields).
func openDocsReadAccessLogs(specs []string, keepLines bool) (openDocsLineReadResult, error) {
	seen := make(map[openDocsRawDedupKey]struct{})
	var res openDocsLineReadResult
	for _, spec := range specs {
		eq := strings.IndexByte(spec, '=')
		if eq <= 0 || eq == len(spec)-1 {
			return openDocsLineReadResult{}, fmt.Errorf("invalid -access-log %q: expected <process>=<file>", spec)
		}
		proc, path := spec[:eq], spec[eq+1:]
		r, closeFn, err := openDocsOpenMaybeGzip(path)
		if err != nil {
			return openDocsLineReadResult{}, fmt.Errorf("open access log %s: %w", path, err)
		}
		scanner := bufio.NewScanner(r)
		scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for scanner.Scan() {
			raw := strings.TrimRight(scanner.Text(), "\r\n")
			if !strings.Contains(raw, openDocsDocRoute) {
				continue
			}
			sock, ok, err := openDocsParseAccessLine("", proc, raw)
			if err != nil {
				closeFn()
				return openDocsLineReadResult{}, fmt.Errorf("%s: %w", path, err)
			}
			if !ok {
				continue
			}
			var el openDocsExtractLine
			if keepLines {
				el = openDocsSocketToExtract(sock, "")
			}
			key := openDocsRawDedupKey{process: proc, line: raw}
			_, dup := seen[key]
			if !dup {
				seen[key] = struct{}{}
			}
			res.add(sock, el, keepLines, dup)
		}
		scanErr := scanner.Err()
		closeErr := closeFn()
		if scanErr != nil {
			return openDocsLineReadResult{}, fmt.Errorf("read access log %s: %w", path, scanErr)
		}
		if closeErr != nil {
			return openDocsLineReadResult{}, fmt.Errorf("close access log %s: %w", path, closeErr)
		}
	}
	return res, nil
}

// openDocsFilterDaySockets keeps sockets whose close is in [from, to+closeMargin) and whose
// open is strictly before to.
func openDocsFilterDaySockets(sockets []openDocsSocket, from, to time.Time, closeMargin time.Duration) []openDocsSocket {
	closeEnd := to.Add(closeMargin)
	out := make([]openDocsSocket, 0, len(sockets))
	for _, s := range sockets {
		if s.Close.Before(from) || !s.Close.Before(closeEnd) {
			continue
		}
		if !s.Open.Before(to) {
			continue
		}
		out = append(out, s)
	}
	return out
}

type openDocsSweepEvent struct {
	t     time.Time
	delta int // -1 for close, +1 for open
	room  string
	pod   string
}

type openDocsPodRoom struct {
	pod  string
	room string
}

func openDocsBuildSweepEvents(sockets []openDocsSocket) []openDocsSweepEvent {
	events := make([]openDocsSweepEvent, 0, len(sockets)*2)
	for _, s := range sockets {
		if !s.Open.Before(s.Close) {
			continue
		}
		events = append(events,
			openDocsSweepEvent{t: s.Open, delta: 1, room: s.Room, pod: s.Pod},
			openDocsSweepEvent{t: s.Close, delta: -1, room: s.Room, pod: s.Pod},
		)
	}
	slices.SortFunc(events, func(a, b openDocsSweepEvent) int {
		// Close (-1) before open (+1) at the same instant because [open, close) is half-open.
		return cmp.Or(a.t.Compare(b.t), cmp.Compare(a.delta, b.delta))
	})
	return events
}

// openDocsCountAtTimes counts distinct open documents (R1's rule: open <= t < close, once
// across processes) at each instant in times. times need not be sorted.
func openDocsCountAtTimes(sockets []openDocsSocket, times []time.Time) []int {
	if len(times) == 0 {
		return nil
	}
	type indexedTime struct {
		t   time.Time
		idx int
	}
	order := make([]indexedTime, len(times))
	for i, t := range times {
		order[i] = indexedTime{t: t, idx: i}
	}
	slices.SortFunc(order, func(a, b indexedTime) int {
		return cmp.Or(a.t.Compare(b.t), cmp.Compare(a.idx, b.idx))
	})

	events := openDocsBuildSweepEvents(sockets)
	roomCount := make(map[string]int)
	activeDocs := 0
	evIdx := 0
	counts := make([]int, len(times))
	for _, qt := range order {
		for evIdx < len(events) && !events[evIdx].t.After(qt.t) {
			ev := events[evIdx]
			prev := roomCount[ev.room]
			next := prev + ev.delta
			roomCount[ev.room] = next
			if prev == 0 && next > 0 {
				activeDocs++
			} else if prev > 0 && next == 0 {
				activeDocs--
			}
			evIdx++
		}
		counts[qt.idx] = activeDocs
	}
	return counts
}

// openDocsDayPeak is the peak.json summary written by open-docs-day.
type openDocsDayPeak struct {
	Documents    int                  `json:"documents"`
	At           string               `json:"at"`
	Sockets      int                  `json:"sockets"`
	ByProcess    openDocsByProcessMax `json:"by_process"`
	InstantMax   openDocsInstantMax   `json:"instant_max"`
	QuietestHour openDocsQuietestHour `json:"quietest_hour"`
	Open         []openDocsPeakRoom   `json:"open"`
}

type openDocsByProcessMax struct {
	Count int    `json:"count"`
	At    string `json:"at"`
}

type openDocsInstantMax struct {
	Documents int    `json:"documents"`
	At        string `json:"at"`
}

type openDocsQuietestHour struct {
	From string `json:"from"`
	Peak int    `json:"peak"`
}

type openDocsPeakRoom struct {
	Room    string `json:"room"`
	Sockets int    `json:"sockets"`
}

// openDocsAnalyzeDay sweeps sockets over [from, to) at cadence (15 s for a day), producing
// each document reading and peak.json's summary fields.
func openDocsAnalyzeDay(sockets []openDocsSocket, from, to time.Time, cadence time.Duration) ([]openDocsDocumentReading, openDocsDayPeak) {
	from = from.UTC()
	to = to.UTC()
	var readingTimes []time.Time
	for t := from; t.Before(to); t = t.Add(cadence) {
		readingTimes = append(readingTimes, t)
	}
	readings := make([]openDocsDocumentReading, len(readingTimes))
	if len(readingTimes) == 0 {
		return readings, openDocsDayPeak{
			At:           from.Format(time.RFC3339Nano),
			ByProcess:    openDocsByProcessMax{At: from.Format(time.RFC3339Nano)},
			InstantMax:   openDocsInstantMax{At: from.Format(time.RFC3339Nano)},
			QuietestHour: openDocsQuietestHour{From: from.Format(time.RFC3339Nano)},
			Open:         []openDocsPeakRoom{},
		}
	}

	events := openDocsBuildSweepEvents(sockets)
	roomCount := make(map[string]int)
	podRoomCount := make(map[openDocsPodRoom]int)
	activeDocs := 0
	activeByProc := 0
	activeSockets := 0

	apply := func(ev openDocsSweepEvent) {
		activeSockets += ev.delta
		prevR := roomCount[ev.room]
		nextR := prevR + ev.delta
		roomCount[ev.room] = nextR
		if prevR == 0 && nextR > 0 {
			activeDocs++
		} else if prevR > 0 && nextR == 0 {
			activeDocs--
		}

		pr := openDocsPodRoom{pod: ev.pod, room: ev.room}
		prevPR := podRoomCount[pr]
		nextPR := prevPR + ev.delta
		podRoomCount[pr] = nextPR
		if prevPR == 0 && nextPR > 0 {
			activeByProc++
		} else if prevPR > 0 && nextPR == 0 {
			activeByProc--
		}
	}

	evIdx := 0
	// Apply all events at or before from so active state matches instant from.
	for evIdx < len(events) && !events[evIdx].t.After(from) {
		apply(events[evIdx])
		evIdx++
	}

	instantMax := activeDocs
	instantMaxAt := from

	peakDocs := -1
	peakAt := from
	peakSockets := 0
	byProcMax := -1
	byProcAt := from

	numHours := int((to.Sub(from) + time.Hour - 1) / time.Hour)
	if numHours < 1 {
		numHours = 1
	}
	hourPeaks := make([]int, numHours)
	hourSeen := make([]bool, numHours)

	recordReading := func(idx int, t time.Time) {
		readings[idx] = openDocsDocumentReading{
			At:    t.UTC().Format(time.RFC3339Nano),
			All:   activeDocs,
			Drive: nil,
		}
		if activeDocs > peakDocs {
			peakDocs = activeDocs
			peakAt = t
			peakSockets = activeSockets
		}
		if activeByProc > byProcMax {
			byProcMax = activeByProc
			byProcAt = t
		}
		h := int(t.Sub(from) / time.Hour)
		if h >= 0 && h < numHours {
			if !hourSeen[h] || activeDocs > hourPeaks[h] {
				hourPeaks[h] = activeDocs
				hourSeen[h] = true
			}
		}
	}

	recordReading(0, readingTimes[0])

	for i := 1; i < len(readingTimes); i++ {
		rt := readingTimes[i]
		for evIdx < len(events) && !events[evIdx].t.After(rt) {
			evT := events[evIdx].t
			for evIdx < len(events) && events[evIdx].t.Equal(evT) {
				apply(events[evIdx])
				evIdx++
			}
			if activeDocs > instantMax {
				instantMax = activeDocs
				instantMaxAt = evT
			}
		}
		recordReading(i, rt)
	}

	// Process remaining events strictly before to for instant_max.
	for evIdx < len(events) && events[evIdx].t.Before(to) {
		evT := events[evIdx].t
		for evIdx < len(events) && events[evIdx].t.Equal(evT) {
			apply(events[evIdx])
			evIdx++
		}
		if activeDocs > instantMax {
			instantMax = activeDocs
			instantMaxAt = evT
		}
	}

	// Collect rooms open at peakAt with their socket counts.
	openAtPeakMap := make(map[string]int)
	for _, s := range sockets {
		if !peakAt.Before(s.Open) && peakAt.Before(s.Close) {
			openAtPeakMap[s.Room]++
		}
	}
	openAtPeak := make([]openDocsPeakRoom, 0, len(openAtPeakMap))
	for room, count := range openAtPeakMap {
		openAtPeak = append(openAtPeak, openDocsPeakRoom{Room: room, Sockets: count})
	}
	slices.SortFunc(openAtPeak, func(a, b openDocsPeakRoom) int {
		if a.Sockets != b.Sockets {
			return b.Sockets - a.Sockets
		}
		return strings.Compare(a.Room, b.Room)
	})

	quietHour := 0
	quietPeak := 0
	firstQuiet := true
	for h := range numHours {
		if !hourSeen[h] {
			continue
		}
		if firstQuiet || hourPeaks[h] < quietPeak {
			quietHour = h
			quietPeak = hourPeaks[h]
			firstQuiet = false
		}
	}

	peak := openDocsDayPeak{
		Documents: peakDocs,
		At:        peakAt.UTC().Format(time.RFC3339Nano),
		Sockets:   peakSockets,
		ByProcess: openDocsByProcessMax{
			Count: byProcMax,
			At:    byProcAt.UTC().Format(time.RFC3339Nano),
		},
		InstantMax: openDocsInstantMax{
			Documents: instantMax,
			At:        instantMaxAt.UTC().Format(time.RFC3339Nano),
		},
		QuietestHour: openDocsQuietestHour{
			From: from.Add(time.Duration(quietHour) * time.Hour).UTC().Format(time.RFC3339Nano),
			Peak: quietPeak,
		},
		Open: openAtPeak,
	}
	return readings, peak
}
