package routes

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

// readerMark is a reader's data a CSP report carries where the route must never log it: the
// userinfo, path, query and fragment of a blocked URL, a page URL's query and fragment, a sample,
// a source file and the policy.
const readerMark = "reader-data-7f3a"

// counterSeries is each series of the counter name registry holds, by its labels as the text
// format writes them: `directive="img-src",format="csp-report"`, say.
func counterSeries(t *testing.T, registry *metrics.Registry, name string) map[string]int64 {
	t.Helper()
	counts := map[string]int64{}
	for line := range strings.Lines(string(registry.Text(name))) {
		rest, ok := strings.CutPrefix(line, name+"{")
		if !ok {
			continue
		}
		labels, value, ok := strings.Cut(strings.TrimSpace(rest), "} ")
		count, err := strconv.ParseInt(value, 10, 64)
		if !ok || err != nil {
			t.Fatalf("a series of %s does not read as one: %q", name, line)
		}
		counts[labels] = count
	}
	return counts
}

// reportSeries is the labels of the report counter's series for directive and format.
func reportSeries(directive, format string) string {
	return `directive="` + directive + `",format="` + format + `"`
}

// refusedSeries is the labels of the refused counter's series for reason.
func refusedSeries(reason string) string {
	return `reason="` + reason + `"`
}

// cspReportLines is the fields of each CSP report line logs holds, in the order logged.
func cspReportLines(t *testing.T, logs *logtest.Buffer) []string {
	t.Helper()
	var lines []string
	for _, line := range logtest.JSONLines(t, logs.String()) {
		if line["msg"] == "dispatch: CSP report" {
			lines = append(lines, fmt.Sprintf("directive=%v format=%v blocked_origin=%v page=%v disposition=%v",
				line["directive"], line["format"], line["blocked_origin"], line["page"], line["disposition"]))
		}
	}
	return lines
}

// A browser's CSP report is taken at POST /api/csp-reports with no credential, a session cookie
// and another site's Origin included, in each form a browser sends - application/csp-report,
// application/json in the same shape, and a Reporting API list - and each report logs one line
// naming its directive, its format, the origin of what was blocked and the path of its page, and
// counts once under its directive and format, an unknown directive under "other"; an entry of a
// list that is no CSP report is skipped. No line holds a reader's data. A body too large, of
// another type, or holding no report, and a list of more reports than the burst, is refused, logs
// no report, counts no report and counts once under its reason. The process takes 100 reports at
// once, and a body past that is refused whole, 429 with Retry-After, and leaves the room it found.
// Any other method is the JSON 404 of a path no route serves.
func TestCSPReportsAreCountedAndLoggedWithoutAReadersData(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault).
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))
	registry := metrics.New()
	handler, context := newTestRouterWith(t, func(options *AppContextOptions) { options.Metrics = registry })
	// A held clock refills no room in the report limit, so it takes exactly its burst.
	held := time.Now()
	context.now = func() time.Time { return held }
	post := func(contentType, body string, header http.Header) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "http://dispatch.test/api/csp-reports", strings.NewReader(body))
		if contentType != "" {
			request.Header.Set("Content-Type", contentType)
		}
		for name, values := range header {
			request.Header[name] = values
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie("sami@d.example", 0, testSigningKey, true))
	if err != nil {
		t.Fatalf("parse session cookie: %v", err)
	}
	signedInElsewhere := http.Header{
		"Cookie":         {cookie.Name + "=" + cookie.Value},
		"Origin":         {"https://other.example.test"},
		"Sec-Fetch-Site": {"cross-site"},
	}
	mark := strings.NewReplacer("MARK", readerMark)
	// A blocked address that carries a reader's userinfo, path, query and fragment, built from its
	// parts: the repository's leak check refuses a pushed line that writes an address with a
	// userinfo whole, which it reads as a credential.
	blockedWithUserinfo := (&url.URL{
		Scheme: "https", User: url.UserPassword("MARK", "MARK"), Host: "Images.Example.com:8443",
		Path: "/MARK/photo.png", RawQuery: "MARK=MARK", Fragment: "MARK",
	}).String()

	var lines []string
	reports, refused := map[string]int64{}, map[string]int64{}
	taken := 0
	takes := func(what, contentType, body string, header http.Header, want []string, counts map[string]int64) {
		t.Helper()
		response := post(contentType, body, header)
		if response.Code != http.StatusNoContent || response.Body.Len() != 0 {
			t.Fatalf("%s: %d %s, want 204 with no body", what, response.Code, response.Body.String())
		}
		lines = append(lines, want...)
		taken += len(want)
		for series, added := range counts {
			reports[series] += added
		}
		if got := cspReportLines(t, &logs); !slices.Equal(got, lines) {
			t.Errorf("after %s the log's report lines are\n%q\nwant\n%q", what, got, lines)
		}
		if got := counterSeries(t, registry, "envoy_dispatch_csp_reports_total"); !maps.Equal(got, reports) {
			t.Errorf("after %s envoy_dispatch_csp_reports_total reads %v, want %v", what, got, reports)
		}
		if got := counterSeries(t, registry, "envoy_dispatch_csp_reports_refused_total"); !maps.Equal(got, refused) {
			t.Errorf("after %s envoy_dispatch_csp_reports_refused_total reads %v, want %v", what, got, refused)
		}
	}
	refuses := func(what string, response *httptest.ResponseRecorder, status int, code, reason string) {
		t.Helper()
		var body struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || response.Code != status || body.Code != code {
			t.Errorf("%s: %d %s, want %d %s", what, response.Code, response.Body.String(), status, code)
		}
		refused[refusedSeries(reason)]++
		if got := cspReportLines(t, &logs); !slices.Equal(got, lines) {
			t.Errorf("%s logged report lines: %q, want only %q", what, got, lines)
		}
		if got := counterSeries(t, registry, "envoy_dispatch_csp_reports_total"); !maps.Equal(got, reports) {
			t.Errorf("%s moved envoy_dispatch_csp_reports_total to %v from %v", what, got, reports)
		}
		if got := counterSeries(t, registry, "envoy_dispatch_csp_reports_refused_total"); !maps.Equal(got, refused) {
			t.Errorf("%s: envoy_dispatch_csp_reports_refused_total reads %v, want %v", what, got, refused)
		}
	}

	takes("a report-uri report with a session cookie and another site's Origin", "application/csp-report",
		mark.Replace(`{"csp-report":{"document-uri":"https://dispatch.test/issues/ACME-1?q=MARK#MARK","referrer":"",`+
			`"violated-directive":"img-src 'self' data:","effective-directive":"IMG-SRC","original-policy":"default-src 'self'; report-uri /api/csp-reports?MARK",`+
			`"disposition":"report","blocked-uri":"`+blockedWithUserinfo+`",`+
			`"script-sample":"MARK","source-file":"https://dispatch.test/assets/MARK.js","line-number":1,"status-code":200}}`),
		signedInElsewhere,
		[]string{"directive=img-src format=csp-report blocked_origin=https://images.example.com:8443 page=/issues/ACME-1 disposition=report"},
		map[string]int64{reportSeries("img-src", "csp-report"): 1})
	takes("a Reporting API list of two CSP reports and a deprecation", "application/reports+json",
		mark.Replace(`[{"type":"csp-violation","age":12,"url":"https://dispatch.test/projects/ACME?MARK#MARK","user_agent":"Mozilla/5.0",`+
			`"body":{"documentURL":"https://dispatch.test/projects/ACME?MARK#MARK","referrer":"","blockedURL":"wss://Sockets.Example.com/MARK?MARK=MARK#MARK",`+
			`"effectiveDirective":"connect-src","originalPolicy":"MARK","sourceFile":"https://dispatch.test/assets/MARK.js","sample":"MARK",`+
			`"disposition":"report","statusCode":200,"lineNumber":3,"columnNumber":9}},`+
			`{"type":"csp-violation","age":12,"url":"https://dispatch.test/people/sami@d.example?MARK#MARK","user_agent":"Mozilla/5.0",`+
			`"body":{"blockedURL":"inline","effectiveDirective":"script-src-elem","originalPolicy":"MARK","sample":"MARK","disposition":"enforce","statusCode":200}},`+
			`{"type":"deprecation","age":12,"url":"https://dispatch.test/MARK","user_agent":"Mozilla/5.0","body":{"id":"MARK","message":"MARK"}}]`),
		nil,
		[]string{
			"directive=connect-src format=reports+json blocked_origin=wss://sockets.example.com page=/projects/ACME disposition=report",
			"directive=script-src-elem format=reports+json blocked_origin=inline page=/people/sami@d.example disposition=enforce",
		},
		map[string]int64{reportSeries("connect-src", "reports+json"): 1, reportSeries("script-src-elem", "reports+json"): 1})
	takes("a CSP2 report of a directive CSP3 has no name for", "application/csp-report; charset=utf-8",
		mark.Replace(`{"csp-report":{"document-uri":"https://dispatch.test/issues/ACME-2/artifact/spec.md#MARK",`+
			`"violated-directive":"Made-Up-Src 'none'","blocked-uri":"data:image/png;base64,MARK","original-policy":"MARK"}}`),
		nil,
		[]string{"directive=other format=csp-report blocked_origin=data page=/issues/ACME-2/artifact/spec.md disposition=other"},
		map[string]int64{reportSeries("other", "csp-report"): 1})
	takes("a report-uri report sent as application/json", "application/json",
		mark.Replace(`{"csp-report":{"document-uri":"https://dispatch.test/issues/ACME-3/conversation?MARK","violated-directive":"font-src",`+
			`"blocked-uri":"chrome-extension://abcdefghijklmnop/MARK.woff2","disposition":"report"}}`),
		nil,
		[]string{"directive=font-src format=csp-report blocked_origin=chrome-extension page=/issues/ACME-3/conversation disposition=report"},
		map[string]int64{reportSeries("font-src", "csp-report"): 1})
	takes("a second report of a directive, of a blob URL", "application/csp-report",
		mark.Replace(`{"csp-report":{"document-uri":"https://dispatch.test/?MARK","effective-directive":"img-src",`+
			`"blocked-uri":"blob:https://dispatch.test/MARK","disposition":"report"}}`),
		nil,
		[]string{"directive=img-src format=csp-report blocked_origin=blob page=/ disposition=report"},
		map[string]int64{reportSeries("img-src", "csp-report"): 1})
	takes("a report of what was blocked in no URL", "application/csp-report",
		`{"csp-report":{"document-uri":"https://dispatch.test/","effective-directive":"script-src","blocked-uri":"","disposition":"report"}}`,
		nil,
		[]string{"directive=script-src format=csp-report blocked_origin=none page=/ disposition=report"},
		map[string]int64{reportSeries("script-src", "csp-report"): 1})
	takes("a report whose blocked URL's host is longer than any host name", "application/csp-report",
		`{"csp-report":{"document-uri":"https://dispatch.test/","effective-directive":"img-src",`+
			`"blocked-uri":"https://`+strings.Repeat("a", 400)+`.example/x.png","disposition":"report"}}`,
		nil,
		[]string{"directive=img-src format=csp-report blocked_origin=other page=/ disposition=report"},
		map[string]int64{reportSeries("img-src", "csp-report"): 1})

	report := `{"csp-report":{"document-uri":"https://dispatch.test/","effective-directive":"img-src","blocked-uri":"https://images.example.com/x.png","disposition":"report"}}`
	violation := `{"type":"csp-violation","url":"https://dispatch.test/","body":{"documentURL":"https://dispatch.test/","effectiveDirective":"img-src","blockedURL":"https://images.example.com/x.png","disposition":"report"}}`
	violations := func(n int) string { return "[" + strings.Repeat(violation+",", n-1) + violation + "]" }
	for _, refusal := range []struct {
		what, contentType, body string
		status                  int
		code, reason            string
	}{
		{"a body of 65 KiB", "application/csp-report",
			`{"csp-report":{"effective-directive":"img-src","blocked-uri":"https://images.example.com/` + strings.Repeat("a", 65<<10) + `"}}`,
			http.StatusRequestEntityTooLarge, "CSP_REPORT_TOO_LARGE", "too_large"},
		{"a text/plain body", "text/plain", report, http.StatusUnsupportedMediaType, "CSP_REPORT_TYPE_UNSUPPORTED", "content_type"},
		{"a body with no Content-Type", "", report, http.StatusUnsupportedMediaType, "CSP_REPORT_TYPE_UNSUPPORTED", "content_type"},
		{"an object that is no report", "application/csp-report", `{"x":1}`, http.StatusBadRequest, "CSP_REPORT_INVALID", "not_a_report"},
		{"a list sent as one report", "application/csp-report", "[" + report + "]", http.StatusBadRequest, "CSP_REPORT_INVALID", "not_a_report"},
		{"an empty list", "application/reports+json", `[]`, http.StatusBadRequest, "CSP_REPORT_INVALID", "not_a_report"},
		{"a list of no CSP report", "application/reports+json", `[{"type":"deprecation"}]`, http.StatusBadRequest, "CSP_REPORT_INVALID", "not_a_report"},
		{"a list of 101 reports, more than the limit's burst", "application/reports+json", violations(101),
			http.StatusRequestEntityTooLarge, "CSP_REPORT_TOO_LARGE", "too_large"},
	} {
		refuses(refusal.what, post(refusal.contentType, refusal.body, nil), refusal.status, refusal.code, refusal.reason)
	}

	// A list refused for its count is read no further than the report past the burst, so a body of
	// a thousand small reports costs no more decodes than one of 101.
	if read, err := readReportingAPIReports([]byte(violations(1000))); err != nil || len(read) != cspReportBurst+1 {
		t.Errorf("readReportingAPIReports of a list of 1000 reports: %d reports, error %v; want %d and none", len(read), err, cspReportBurst+1)
	}

	// The process takes 100 reports at once from every caller together, and the held clock gives
	// it no more: a list of all but one of what is left is taken, a list of two is then refused
	// whole, the one report it leaves room for is still taken, and the next report is refused.
	fill := cspReportBurst - taken - 1
	filled := make([]string, fill)
	for index := range filled {
		filled[index] = "directive=img-src format=reports+json blocked_origin=https://images.example.com page=/ disposition=report"
	}
	takes(fmt.Sprintf("a list of %d reports, all but one of the room left", fill), "application/reports+json", violations(fill), nil,
		filled, map[string]int64{reportSeries("img-src", "reports+json"): int64(fill)})
	limited := post("application/reports+json", violations(2), signedInElsewhere)
	refuses("a list of two reports past the limit", limited, http.StatusTooManyRequests, "CSP_REPORTS_RATE_LIMITED", "rate")
	if retry := limited.Header().Get("Retry-After"); retry != "1" {
		t.Errorf("a list of two reports past the limit: Retry-After %q, want 1", retry)
	}
	takes("the last report the limit has room for", "application/csp-report", report, nil,
		[]string{"directive=img-src format=csp-report blocked_origin=https://images.example.com page=/ disposition=report"},
		map[string]int64{reportSeries("img-src", "csp-report"): 1})
	limited = post("application/csp-report", report, nil)
	refuses("a report past the limit", limited, http.StatusTooManyRequests, "CSP_REPORTS_RATE_LIMITED", "rate")
	if retry := limited.Header().Get("Retry-After"); retry != "1" {
		t.Errorf("a report past the limit: Retry-After %q, want 1", retry)
	}

	get := httptest.NewRecorder()
	handler.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "http://dispatch.test/api/csp-reports", nil))
	if get.Code != http.StatusNotFound || !strings.HasPrefix(get.Header().Get("Content-Type"), "application/json") || !strings.Contains(get.Body.String(), `"code":"NOT_FOUND"`) {
		t.Errorf("GET /api/csp-reports: %d %q %s, want the JSON 404 NOT_FOUND of a path no route serves", get.Code, get.Header().Get("Content-Type"), get.Body.String())
	}

	if leaked := logs.Lines(readerMark); leaked != "" {
		t.Errorf("the log holds a reader's data:\n%s", leaked)
	}
}
