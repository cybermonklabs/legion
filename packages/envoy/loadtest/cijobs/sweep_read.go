package cijobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

type SweepOptions struct {
	Dir           string
	Project       string
	RelayServices []string
	Window        ReadingWindow
}

// SweepReader follows the Google token, retry and pagination conventions in loadtest's
// openDocsGoogleCall and readCloudSQLSeries, which are package-main implementations.
// TokenSource is in-memory only; production defaults to this pod's Google identity (ADC).
type SweepReader struct {
	Client      *http.Client
	TokenSource oauth2.TokenSource
	Now         func() time.Time
	Sleep       func(context.Context, time.Duration) error
}

type sweepReadSession struct {
	reader  *SweepReader
	options SweepOptions
	result  *SweepReadings
	client  *http.Client
	tokens  oauth2.TokenSource
}

func (r *SweepReader) Read(ctx context.Context, o SweepOptions) (result SweepReadings, err error) {
	result = SweepReadings{Version: 1, Window: o.Window, Complete: false, Causes: []string{"source reads have not completed"}}
	if o.Dir == "" || o.Project == "" || len(o.RelayServices) == 0 || !o.Window.valid() {
		return result, errors.New("set -dir, -project, at least one -relay-service, and -from before -to")
	}
	if err = os.MkdirAll(o.Dir, 0700); err != nil {
		return result, err
	}
	manifest, createErr := os.OpenFile(filepath.Join(o.Dir, "sweep-readings.json"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if createErr != nil {
		return result, fmt.Errorf("create a new sweep evidence directory: %w", createErr)
	}
	if err = manifest.Close(); err != nil {
		return result, err
	}
	// Preserve the manifest and every raw answer even if a later source refuses access.
	defer func() {
		if err != nil {
			result.Complete = false
			result.Causes = []string{err.Error()}
		}
		err = errors.Join(err, atomicJSON(filepath.Join(o.Dir, "sweep-readings.json"), &result))
	}()
	ts := r.TokenSource
	if ts == nil {
		ts, err = google.DefaultTokenSource(ctx, "https://www.googleapis.com/auth/cloud-platform")
		if err != nil {
			return result, fmt.Errorf("Google default read identity: %w", err)
		}
	}
	client := r.Client
	if client == nil {
		client = &http.Client{Timeout: ReadTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	session := sweepReadSession{reader: r, options: o, result: &result, client: client, tokens: ts}
	logs, e := session.logging(ctx)
	if e != nil {
		return result, e
	}
	start, e := session.sequences(ctx, o.Window.From)
	if e != nil {
		return result, e
	}
	end, e := session.sequences(ctx, o.Window.To)
	if e != nil {
		return result, e
	}
	deliveries, points, e := session.monitoring(ctx)
	if e != nil {
		return result, e
	}
	evidence := result.Evidence
	sources := make([]string, len(evidence))
	for i, e := range evidence {
		sources[i] = e.Name
	}
	argv := []string{"ci-jobs", "sweep-readings", "-from", o.Window.From.Format(time.RFC3339Nano), "-to", o.Window.To.Format(time.RFC3339Nano), "-project", o.Project, "-dir", o.Dir}
	for _, service := range o.RelayServices {
		argv = append(argv, "-relay-service", service)
	}
	commandJSON, err := json.Marshal(argv)
	if err != nil {
		return result, err
	}
	command := string(commandJSON)
	result, err = SummarizeSweep(SweepInputs{Window: o.Window, Logs: logs, StartSequences: start, EndSequences: end, RelayDeliveries: deliveries, RelayPoints: points, Sources: sources, Command: command})
	result.Evidence = evidence
	return result, err
}

func (s *sweepReadSession) call(ctx context.Context, method, endpoint, purpose string, body []byte, out any) error {
	for attempt := range 4 {
		req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
		if err != nil {
			return err
		}
		token, err := s.tokens.Token()
		if err != nil {
			return fmt.Errorf("Google read token: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+token.AccessToken)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		now := time.Now().UTC()
		if s.reader.Now != nil {
			now = s.reader.Now().UTC()
		}
		response, readErr := s.client.Do(req)
		a := Answer{Call: endpoint, At: now, Purpose: purpose, Seq: uint64(len(s.result.Evidence) + 1)}
		if readErr == nil {
			raw, e := io.ReadAll(response.Body)
			response.Body.Close()
			readErr = e
			header := http.Header{}
			for _, key := range []string{"Content-Type", "Date", "Retry-After"} {
				if values := response.Header.Values(key); len(values) > 0 {
					header[key] = slices.Clone(values)
				}
			}
			redactor := HTTPTransport{bearer: token.AccessToken}
			a = redactor.answer(endpoint, now, response.StatusCode, header, raw)
			a.Seq = uint64(len(s.result.Evidence) + 1)
			a.Purpose = purpose
		}
		if readErr != nil {
			a.ErrorKind = FailureTransport
			a.Error = (&HTTPTransport{bearer: token.AccessToken}).redact(readErr.Error())
		}
		name := fmt.Sprintf("sweep-raw-%05d.json", a.Seq)
		var encoded bytes.Buffer
		if err = EncodeAnswer(&encoded, a); err != nil {
			return err
		}
		rawFile, err := os.OpenFile(filepath.Join(s.options.Dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		_, writeErr := encoded.WriteTo(rawFile)
		if writeErr == nil {
			writeErr = rawFile.Sync()
		}
		err = errors.Join(writeErr, rawFile.Close())
		if err != nil {
			return err
		}
		size, hash, err := partDigest(filepath.Join(s.options.Dir, name))
		if err != nil {
			return err
		}
		s.result.Evidence = append(s.result.Evidence, SweepEvidence{Name: name, Size: size, SHA256: hash, Method: method, Call: endpoint, Request: bytes.Clone(body), Status: a.Status})
		if err = atomicJSON(filepath.Join(s.options.Dir, "sweep-readings.json"), s.result); err != nil {
			return err
		}
		if readErr == nil && a.Status == http.StatusOK {
			if err = json.Unmarshal(a.Body, out); err != nil {
				return fmt.Errorf("decode %s answer: %w", purpose, err)
			}
			return nil
		}
		retry := readErr != nil || a.Status == http.StatusTooManyRequests || a.Status >= 500
		if !retry || attempt == 3 {
			if readErr != nil {
				return fmt.Errorf("%s %s: %s", method, endpoint, a.Error)
			}
			return fmt.Errorf("%s %s: status %d: %s%s", method, endpoint, a.Status, strings.TrimSpace(string(a.Body)), a.BodyText)
		}
		delay := time.Second << attempt
		if d, ok := a.RetryAfter(now); ok {
			delay = min(d, time.Minute)
		}
		if s.reader.Sleep != nil {
			err = s.reader.Sleep(ctx, delay)
		} else {
			err = (&Engine{}).sleep(ctx, delay)
		}
		if err != nil {
			return err
		}
	}
	return errors.New("Google read retry bound reached")
}
func (s *sweepReadSession) logging(ctx context.Context) ([]SweepLogEntry, error) {
	// Name the monitored-resource type so Logging can use its container index, and read the
	// newest entries first; SummarizeSweep orders the observations itself.
	filter := fmt.Sprintf(`resource.type="k8s_container" AND resource.labels.container_name="envoy-dispatch" AND textPayload:"webhook redelivery sweep" AND timestamp>=%q AND timestamp<%q`, s.options.Window.From.Format(time.RFC3339Nano), s.options.Window.To.Format(time.RFC3339Nano))
	var entries []SweepLogEntry
	token := ""
	seen := map[string]bool{}
	for {
		request := struct {
			Resources []string `json:"resourceNames"`
			Filter    string   `json:"filter"`
			Order     string   `json:"orderBy"`
			PageSize  int      `json:"pageSize"`
			Token     string   `json:"pageToken,omitempty"`
		}{[]string{"projects/" + s.options.Project}, filter, "timestamp desc", 1000, token}
		body, err := json.Marshal(request)
		if err != nil {
			return nil, err
		}
		var page struct {
			Entries []SweepLogEntry `json:"entries"`
			Token   string          `json:"nextPageToken"`
		}
		if err = s.call(ctx, http.MethodPost, "https://logging.googleapis.com/v2/entries:list", "sweep-logging", body, &page); err != nil {
			return nil, err
		}
		entries = append(entries, page.Entries...)
		if page.Token == "" {
			return entries, nil
		}
		if seen[page.Token] {
			return nil, errors.New("Cloud Logging repeated a page token")
		}
		seen[page.Token] = true
		token = page.Token
	}
}
func (s *sweepReadSession) sequences(ctx context.Context, at time.Time) (map[string]float64, error) {
	q := url.Values{"query": {`max by (pod) (nats_stream_last_seq{namespace="envoy",stream_name="KV_envoy_webhook_redelivery"})`}, "time": {at.Format(time.RFC3339Nano)}}
	endpoint := "https://monitoring.googleapis.com/v1/projects/" + url.PathEscape(s.options.Project) + "/location/global/prometheus/api/v1/query?" + q.Encode()
	var raw json.RawMessage
	if err := s.call(ctx, http.MethodGet, endpoint, "sweep-prometheus", nil, &raw); err != nil {
		return nil, err
	}
	return prometheusSequences(raw)
}

type monitoringValue struct {
	Double  *float64 `json:"doubleValue"`
	Integer *string  `json:"int64Value"`
}

func (v monitoringValue) number() (float64, error) {
	if v.Double != nil && v.Integer != nil {
		return 0, errors.New("Monitoring point carries both numeric value forms")
	}
	if v.Double != nil && finiteNonnegative(*v.Double) {
		return *v.Double, nil
	}
	if v.Integer != nil {
		n, err := strconv.ParseFloat(*v.Integer, 64)
		if err == nil && finiteNonnegative(n) {
			return n, nil
		}
	}
	return 0, errors.New("Monitoring point has no finite nonnegative doubleValue or int64Value")
}
func (s *sweepReadSession) monitoring(ctx context.Context) (float64, int, error) {
	services := slices.Clone(s.options.RelayServices)
	slices.Sort(services)
	services = slices.Compact(services)
	filters := make([]string, len(services))
	for i, service := range services {
		filters[i] = fmt.Sprintf("resource.labels.service_name=%q", service)
	}
	filter := `metric.type="run.googleapis.com/request_count" AND (` + strings.Join(filters, " OR ") + ")"
	token := ""
	seen := map[string]bool{}
	total := 0.0
	points := 0
	for {
		q := url.Values{"filter": {filter}, "interval.startTime": {s.options.Window.From.Format(time.RFC3339Nano)}, "interval.endTime": {s.options.Window.To.Format(time.RFC3339Nano)}, "pageSize": {"1000"}}
		if token != "" {
			q.Set("pageToken", token)
		}
		var page struct {
			Series []struct {
				Points []struct {
					Interval struct {
						Start time.Time `json:"startTime"`
						End   time.Time `json:"endTime"`
					} `json:"interval"`
					Value monitoringValue `json:"value"`
				} `json:"points"`
			} `json:"timeSeries"`
			Token string `json:"nextPageToken"`
		}
		endpoint := "https://monitoring.googleapis.com/v3/projects/" + url.PathEscape(s.options.Project) + "/timeSeries?" + q.Encode()
		if err := s.call(ctx, http.MethodGet, endpoint, "sweep-monitoring", nil, &page); err != nil {
			return 0, 0, err
		}
		for _, series := range page.Series {
			for _, point := range series.Points {
				if point.Interval.End.IsZero() {
					return 0, 0, errors.New("Monitoring point has no interval end")
				}
				// A DELTA point belongs to (start,end]. The point ending exactly at From is outside.
				if !point.Interval.End.After(s.options.Window.From) || point.Interval.End.After(s.options.Window.To) {
					continue
				}
				if point.Interval.Start.Before(s.options.Window.From) {
					return 0, 0, errors.New("Monitoring interval crosses the window start; cannot assign a partial request count")
				}
				n, err := point.Value.number()
				if err != nil {
					return 0, 0, err
				}
				total += n
				points++
			}
		}
		if page.Token == "" {
			return total, points, nil
		}
		if seen[page.Token] {
			return 0, 0, errors.New("Cloud Monitoring repeated a page token")
		}
		seen[page.Token] = true
		token = page.Token
	}
}
