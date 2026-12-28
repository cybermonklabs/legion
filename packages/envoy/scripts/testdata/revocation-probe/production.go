package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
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

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/placeholder"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
)

// The variables production mode reads, each by its name.
const (
	inputAPIURL        = "CIPHER_CHECK_API_URL"
	inputProxyURL      = "CIPHER_CHECK_PROXY_URL"
	inputSessionDir    = "CIPHER_CHECK_SESSION_DIR"
	inputSecret        = "CIPHER_CHECK_SECRET"
	inputProject       = "CIPHER_MONITORING_PROJECT"
	inputFilter        = "CIPHER_MONITORING_FILTER"
	inputMonitoringURL = "CIPHER_MONITORING_API_URL"
	inputGitHubHost    = "CIPHER_CHECK_GITHUB_HOST"
	inputGitHubPath    = "CIPHER_CHECK_GITHUB_PATH"
	inputTarget        = "CIPHER_CHECK_TARGET"
)

// productionRequired is every input production mode refuses to run without.
var productionRequired = []string{inputAPIURL, inputProxyURL, inputSessionDir, inputSecret, inputProject, inputFilter}

var productionMetrics = []struct{ name, suffix, kind string }{
	{carriedCallsMetric, "gauge", "GAUGE"},
	{carriedGrantsMetric, "gauge", "GAUGE"},
	{"broker_airlock_value_entries", "gauge", "GAUGE"},
	{"broker_airlock_github_calls_total", "counter", "CUMULATIVE"},
}

func productionRows() []string {
	rows := []string{"production.grants", "production.warm", "production.eviction", "production.unaffected", "production.unknown-placeholder"}
	for _, metric := range productionMetrics {
		rows = append(rows, "production.monitoring."+metric.name)
	}
	return rows
}

type productionInputs struct {
	api, proxy, session, secret, project, filter, monitoring, host, path string
}

func productionEnvironment() (productionInputs, error) {
	for _, name := range productionRequired {
		if os.Getenv(name) == "" {
			return productionInputs{}, fmt.Errorf("%s is required", name)
		}
	}
	p := productionInputs{api: os.Getenv(inputAPIURL), proxy: os.Getenv(inputProxyURL),
		session: os.Getenv(inputSessionDir), secret: os.Getenv(inputSecret),
		project: os.Getenv(inputProject), filter: os.Getenv(inputFilter),
		monitoring: os.Getenv(inputMonitoringURL), host: os.Getenv(inputGitHubHost), path: os.Getenv(inputGitHubPath)}
	for name, value := range map[string]string{inputAPIURL: p.api, inputProxyURL: p.proxy} {
		u, err := url.Parse(value)
		if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") ||
			(u.Scheme != "http" && u.Scheme != "https") || (name == inputProxyURL && u.Scheme != "http") {
			return p, fmt.Errorf("%s must name an HTTP origin with no credentials, query or fragment (the proxy uses http)", name)
		}
		// The probe dials the proxy at the address its URL names, so that address carries the port.
		if name == inputProxyURL && u.Port() == "" {
			return p, fmt.Errorf("%s must name its port, http://<host>:<port>", name)
		}
	}
	if p.monitoring != "" {
		u, err := url.Parse(p.monitoring)
		if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") {
			return p, fmt.Errorf("%s must name an HTTP origin with no credentials, query or fragment", inputMonitoringURL)
		}
	}
	if p.host == "" {
		p.host = "api.github.com"
	}
	if p.path == "" {
		p.path = "/rate_limit"
	}
	if strings.ContainsAny(p.host, "/@?#:") || !strings.HasPrefix(p.path, "/") || strings.ContainsAny(p.path, "?#\r\n") {
		return p, fmt.Errorf("%s must be a host name and %s an absolute path without a query or fragment", inputGitHubHost, inputGitHubPath)
	}
	return p, nil
}

// productionSession reads only the dedicated test enrollment the caller supplied. It discovers no
// machine identity, registers no session and falls back to no other credential source.
func productionSession(dir string) (pod, error) {
	data, err := os.ReadFile(filepath.Join(dir, "key.pem"))
	if err != nil {
		return pod{}, fmt.Errorf("read CIPHER_CHECK_SESSION_DIR's key.pem: %w", redact.File(err))
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return pod{}, errors.New("CIPHER_CHECK_SESSION_DIR's key.pem is not PEM")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return pod{}, errors.New("CIPHER_CHECK_SESSION_DIR's key.pem is not a PKCS#8 private key")
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok {
		return pod{}, errors.New("CIPHER_CHECK_SESSION_DIR's key.pem is not an ECDSA private key")
	}
	id, err := os.ReadFile(filepath.Join(dir, "enrollment"))
	if err != nil {
		return pod{}, fmt.Errorf("read CIPHER_CHECK_SESSION_DIR's enrollment: %w", redact.File(err))
	}
	if strings.TrimSpace(string(id)) == "" {
		return pod{}, errors.New("CIPHER_CHECK_SESSION_DIR's enrollment is empty")
	}
	return pod{name: "dedicated revocation probe", key: key, enrollmentID: strings.TrimSpace(string(id))}, nil
}

// runProduction starts no listener and opens no database. All broker work uses the airlock
// probe's signed API calls and its kept-connection client. The supplied enrollment must be a
// dedicated test enrollment with no live worker sharing its grants.
func runProduction(ctx context.Context, rep *report, o options) error {
	p, err := productionEnvironment()
	if err != nil {
		return err
	}
	session, err := productionSession(p.session)
	if err != nil {
		return err
	}
	targets := strings.Fields(os.Getenv(inputTarget))
	session.locations, err = record.TargetLocations([]string{p.secret}, targets)
	if err != nil {
		return fmt.Errorf("%s: %w", inputTarget, err)
	}
	proxyURL, _ := url.Parse(p.proxy)
	w := &airlockWorld{b: newBroker(brokerRole{URL: p.api, Proxy: proxyURL.Host}), rep: rep}
	// The enrollment must start empty. This prevents revoking a live worker's reused grant and
	// makes the two explicit lifetimes below two new grants, not an existing grant handed back.
	self, err := w.b.signed(ctx, session, http.MethodGet, "/v1/enrollments/self", nil)
	if err != nil {
		return err
	}
	var own struct {
		Grants []json.RawMessage `json:"grants"`
	}
	if self.status != http.StatusOK || json.Unmarshal(self.body, &own) != nil || len(own.Grants) != 0 {
		return errors.New("the dedicated test enrollment must answer 200 and hold no grants before this run")
	}
	var grants []string
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		for _, grant := range grants {
			if err := w.b.revokeGrant(cleanup, session, grant); err != nil {
				rep.add("production.cleanup", false, "the probe's grants are revoked", errText(err), nil)
			}
		}
	}()
	grant := func(lifetime int) (proxied, released, error) {
		id, err := w.b.grantedFor(ctx, session, p.secret, &lifetime)
		if err != nil {
			return proxied{}, released{}, err
		}
		grants = append(grants, id)
		held, err := w.b.releaseAirlock(ctx, session, id, p.secret)
		return proxied{grant: id, password: held.password, placeholder: held.placeholder}, held, err
	}
	test, testRelease, errTest := grant(600)
	control, controlRelease, errControl := grant(660)
	w.roots = x509.NewCertPool()
	rootsOK := w.roots.AppendCertsFromPEM([]byte(testRelease.roots)) && w.roots.AppendCertsFromPEM([]byte(controlRelease.roots))
	if !rep.check("production.grants", errTest == nil && errControl == nil && test.grant != control.grant && rootsOK,
		"the empty dedicated enrollment obtains two distinct automatically permitted GitHub-read grants and their proxy roots",
		fmt.Sprintf("test grant: %s; unaffected grant: %s; distinct %t; proxy roots parsed %t", errText(errTest), errText(errControl), test.grant != control.grant, rootsOK), nil) {
		return nil
	}
	monitor, err := newProductionMonitoring(ctx, p)
	if err != nil {
		return err
	}
	defer monitor.client.CloseIdleConnections()
	c, unaffected := w.client(test, false), w.client(control, false)
	defer c.CloseIdleConnections()
	defer unaffected.CloseIdleConnections()
	first := w.get(ctx, c, test, http.MethodGet, p.host, p.path)
	kept := w.get(ctx, unaffected, control, http.MethodGet, p.host, p.path)
	if !rep.check("production.warm", first.status == http.StatusOK && first.forwarded == "true" && kept.status == http.StatusOK && kept.forwarded == "true",
		"both grants complete a forwarded 200 through their kept proxy connections", fmt.Sprintf("test: %s; unaffected: %s", first, kept), nil) {
		return nil
	}
	started := time.Now()
	errRevoke := w.b.revokeGrant(ctx, session, test.grant)
	if errRevoke != nil {
		rep.add("production.eviction", false, "the test grant's revocation succeeds", errText(errRevoke), nil)
		return nil
	}
	refused := w.get(ctx, c, test, http.MethodGet, p.host, p.path)
	took := time.Since(started)
	rep.check("production.eviction", refused.err == nil && refused.status == http.StatusProxyAuthRequired && refused.reused &&
		slices.Equal(refused.removed, []string{"1"}) && took <= carriedBound,
		"after successful revocation of only the test grant, the identical call and placeholder on the same established proxy connection receive 407 with Cipher-Proxy-Values-Removed: 1 within 15 s of the client's monotonic start immediately before submission",
		fmt.Sprintf("revocation succeeded; repeat: %s; same connection %t; response %.3f s after submission began", refused, refused.reused, took.Seconds()),
		map[string]any{"removal_bound_seconds": seconds(took), "same_connection": refused.reused})
	still := w.get(ctx, unaffected, control, http.MethodGet, p.host, p.path)
	rep.check("production.unaffected", still.status == http.StatusOK && still.forwarded == "true" && still.reused,
		"the unaffected grant still completes a forwarded 200 on its kept connection", still.String(), nil)
	status, removed, err := w.connectHost(ctx, placeholder.Prefix+randomText(16), p.host)
	rep.check("production.unknown-placeholder", err == nil && status == http.StatusProxyAuthRequired && len(removed) == 0,
		"an unknown placeholder receives 407 without a removal header", fmt.Sprintf("HTTP %d, removal headers %v: %s", status, removed, errText(err)), nil)
	metricDeadline := time.Now().Add(6 * time.Minute)
	for i, metric := range productionMetrics {
		before, err := monitor.read(ctx, i)
		if err != nil {
			rep.add("production.monitoring."+metric.name, false, "the typed metric is readable through every page", "read from "+monitor.base+": "+errText(err), nil)
			continue
		}
		var after monitoringRead
		var readErr error
		found := until(ctx, time.Until(metricDeadline), 15*time.Second, func() bool {
			after, readErr = monitor.read(ctx, i)
			return readErr != nil || after.newest.After(before.newest)
		})
		rep.check("production.monitoring."+metric.name, found && readErr == nil && after.points > 0 && after.newest.After(before.newest),
			"a fully paginated Cloud Monitoring read contains a later point of the deployed metric; this is metric evidence, not the eviction timestamp",
			fmt.Sprintf("%s/%s read from %s: %d series, %d points, %d pages; newest %s, preceding newest %s: %s", metric.name, metric.suffix, monitor.base,
				after.series, after.points, after.pages, after.newest.UTC().Format(time.RFC3339Nano), before.newest.UTC().Format(time.RFC3339Nano), errText(readErr)),
			map[string]any{"metric_type": "prometheus.googleapis.com/" + metric.name + "/" + metric.suffix, "base": monitor.base, "series": after.series, "points": after.points, "pages": after.pages, "samples": after.samples})
	}
	return nil
}

type productionMonitoring struct {
	base, project, filter string
	client                *http.Client
	token                 oauth2.TokenSource
}

func newProductionMonitoring(ctx context.Context, p productionInputs) (*productionMonitoring, error) {
	m := &productionMonitoring{base: strings.TrimRight(p.monitoring, "/"), project: p.project, filter: p.filter,
		client: &http.Client{Timeout: 30 * time.Second, Transport: newBroker(brokerRole{}).client.Transport,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	if m.base == "" {
		m.base = "https://monitoring.googleapis.com"
		var err error
		m.token, err = google.DefaultTokenSource(ctx, "https://www.googleapis.com/auth/monitoring.read")
		if err != nil {
			return nil, fmt.Errorf("Cloud Monitoring's authorized default identity: %w", redact.Class(err))
		}
	}
	return m, nil
}

type monitoringRead struct {
	series, points, pages int
	newest                time.Time
	samples               []monitoringSample
}

type monitoringSample struct {
	At    time.Time `json:"at"`
	Value float64   `json:"value"`
}

type monitoringPage struct {
	TimeSeries []struct {
		Metric struct {
			Type string `json:"type"`
		} `json:"metric"`
		MetricKind string `json:"metricKind"`
		Points     []struct {
			Interval struct {
				EndTime time.Time `json:"endTime"`
			} `json:"interval"`
			Value struct {
				DoubleValue *float64 `json:"doubleValue"`
				Int64Value  *string  `json:"int64Value"`
			} `json:"value"`
		} `json:"points"`
	} `json:"timeSeries"`
	NextPageToken string `json:"nextPageToken"`
}

func (m *productionMonitoring) read(ctx context.Context, index int) (monitoringRead, error) {
	metric := productionMetrics[index]
	metricType := "prometheus.googleapis.com/" + metric.name + "/" + metric.suffix
	end := time.Now().UTC()
	q := url.Values{"filter": {fmt.Sprintf("metric.type=%q AND (%s)", metricType, m.filter)},
		"interval.startTime": {end.Add(-time.Hour).Format(time.RFC3339Nano)}, "interval.endTime": {end.Format(time.RFC3339Nano)}, "pageSize": {"1000"}}
	read := monitoringRead{}
	seen := map[string]bool{}
	for {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, m.base+"/v3/projects/"+url.PathEscape(m.project)+"/timeSeries?"+q.Encode(), nil)
		if err != nil {
			return read, redact.Class(err)
		}
		if m.token != nil {
			token, err := m.token.Token()
			if err != nil {
				return read, fmt.Errorf("Cloud Monitoring's access token: %w", redact.Class(err))
			}
			request.Header.Set("Authorization", "Bearer "+token.AccessToken)
		}
		response, err := m.client.Do(request)
		if err != nil {
			return read, redact.Class(err)
		}
		data, readErr := io.ReadAll(io.LimitReader(response.Body, 8<<20))
		response.Body.Close()
		if readErr != nil {
			return read, redact.Class(readErr)
		}
		if response.StatusCode != http.StatusOK {
			return read, fmt.Errorf("Cloud Monitoring answered HTTP %d for %s", response.StatusCode, metric.name)
		}
		var page monitoringPage
		if json.Unmarshal(data, &page) != nil {
			return read, errors.New("Cloud Monitoring's timeSeries answer does not decode")
		}
		read.pages++
		read.series += len(page.TimeSeries)
		for _, series := range page.TimeSeries {
			if series.Metric.Type != metricType || series.MetricKind != metric.kind {
				return read, errors.New("Cloud Monitoring returned another metric type or kind")
			}
			var latest monitoringSample
			for _, point := range series.Points {
				if point.Interval.EndTime.IsZero() {
					return read, errors.New("Cloud Monitoring's point carries no end time")
				}
				var value float64
				if point.Value.DoubleValue != nil {
					value = *point.Value.DoubleValue
				} else {
					if point.Value.Int64Value == nil {
						return read, errors.New("Cloud Monitoring's point carries no numeric value")
					}
					n, err := strconv.ParseInt(*point.Value.Int64Value, 10, 64)
					if err != nil {
						return read, errors.New("Cloud Monitoring's point carries no numeric value")
					}
					value = float64(n)
				}
				if point.Interval.EndTime.After(latest.At) {
					latest = monitoringSample{At: point.Interval.EndTime, Value: value}
				}
				read.points++
				if point.Interval.EndTime.After(read.newest) {
					read.newest = point.Interval.EndTime
				}
			}
			if !latest.At.IsZero() {
				read.samples = append(read.samples, latest)
			}
		}
		if page.NextPageToken == "" {
			return read, nil
		}
		if seen[page.NextPageToken] || read.pages >= 100 {
			return read, errors.New("Cloud Monitoring's pagination repeated or exceeded 100 pages")
		}
		seen[page.NextPageToken] = true
		q.Set("pageToken", page.NextPageToken)
	}
}
