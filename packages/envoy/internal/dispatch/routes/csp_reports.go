package routes

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/time/rate"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

// POST /api/csp-reports takes the reports a browser sends of what a page's report-only policy
// (pageReportPolicy) would have blocked, and logs and counts each one, so the policy can be
// enforced once the reports say the dashboard breaks none of it. It needs no credential and reads
// none: a browser sends a report with or without the reader's cookie and with an Origin of its own
// choice, from whatever page broke the policy, and the route writes nothing as anyone
// (enforceCookieOrigin lets it through).

const (
	// cspReportsRoute is the report route's path, which every page's policy names in report-uri.
	cspReportsRoute = api.CSPReportsPath
	// cspReportsMetric counts the reports the route took, by the directive each names and the
	// format it came in.
	cspReportsMetric = "envoy_dispatch_csp_reports_total"
	// cspReportsRefusedMetric counts the requests the route took no report of, by the reason.
	cspReportsRefusedMetric = "envoy_dispatch_csp_reports_refused_total"
	// cspReportMessage is the INFO line each report logs.
	cspReportMessage = "dispatch: CSP report"
	// cspReportFormat is the format of a report-uri report: one {"csp-report": {...}} object,
	// which a browser sends as application/csp-report, and some as application/json.
	cspReportFormat = "csp-report"
	// reportingAPIFormat is the format of a Reporting API body, application/reports+json: a list
	// of reports, which a browser sends to a policy's report-to endpoint.
	reportingAPIFormat = "reports+json"
	// maxCSPReportBytes bounds one request's body.
	maxCSPReportBytes = 64 << 10
	// cspReportsPerSecond and cspReportBurst are the reports the process takes from every caller
	// together (router.cspReportRate): a page load sends one report for each resource the policy
	// would refuse, so the burst holds ten readers who load at one time a page with ten refused
	// images, and a day at the rate is 864,000 lines.
	cspReportsPerSecond = rate.Limit(10)
	cspReportBurst      = 100
	// maxCSPReportPageBytes bounds the page path a report's line logs.
	maxCSPReportPageBytes = 256
	// maxCSPBlockedOriginBytes bounds the origin, or the scheme, a report's line logs of what was
	// blocked: a host name is at most 253 bytes (RFC 1035), so no origin a browser can load from
	// is longer, scheme and port included.
	maxCSPBlockedOriginBytes = 300
)

// cspDirectives are the directive names of CSP Level 3, the only values the counter's directive
// label takes besides "other": anyone who reaches the route writes the label, so its values are
// bounded.
var cspDirectives = []string{
	"base-uri", "child-src", "connect-src", "default-src", "fenced-frame-src", "font-src", "form-action",
	"frame-ancestors", "frame-src", "img-src", "manifest-src", "media-src", "object-src", "prefetch-src",
	"require-trusted-types-for", "script-src", "script-src-attr", "script-src-elem", "style-src",
	"style-src-attr", "style-src-elem", "trusted-types", "webrtc", "worker-src",
}

// cspBlockedKeywords are the blocked-uri values a browser writes in place of a URL, which a
// report's line logs as they are: CSP3 reports what it blocked of no URL by a keyword, and a URL
// of a scheme other than http or https by its scheme alone.
var cspBlockedKeywords = []string{
	"inline", "eval", "wasm-eval", "trusted-types-policy", "trusted-types-sink", "data", "blob", "filesystem",
}

// registerCSPReports adds the route's two counters to registry and answers them: reports, the
// reports it took, and refused, the requests it took none of. A nil registry adds none and
// answers nil for each, which counts nothing (metrics.Counter.Add).
func registerCSPReports(registry *metrics.Registry) (reports, refused *metrics.Counter) {
	if registry == nil {
		return nil, nil
	}
	return registry.NewCounter(cspReportsMetric, "CSP violation reports Dispatch took at POST /api/csp-reports, by the directive each names and the format it came in"),
		registry.NewCounter(cspReportsRefusedMetric, "Requests to POST /api/csp-reports Dispatch took no report of, by the reason it refused each")
}

// cspReport is one report as the route reads it: the directive it names, the URL of what was
// blocked or a keyword, the URL of the page, and the policy's disposition.
type cspReport struct {
	directive, blocked, page, disposition string
}

// cspReportBody is an application/csp-report body: CSP2's and CSP3's report-uri report.
type cspReportBody struct {
	Report *struct {
		DocumentURI        string `json:"document-uri"`
		ViolatedDirective  string `json:"violated-directive"`
		EffectiveDirective string `json:"effective-directive"`
		BlockedURI         string `json:"blocked-uri"`
		Disposition        string `json:"disposition"`
	} `json:"csp-report"`
}

// reportingAPIReport is one entry of an application/reports+json body. Its body is read only for
// a csp-violation entry, so an entry of another type is skipped whatever its body holds.
type reportingAPIReport struct {
	Type string          `json:"type"`
	URL  string          `json:"url"`
	Body json.RawMessage `json:"body"`
}

// cspViolationBody is the body of a Reporting API entry of type csp-violation.
type cspViolationBody struct {
	DocumentURL        string `json:"documentURL"`
	EffectiveDirective string `json:"effectiveDirective"`
	BlockedURL         string `json:"blockedURL"`
	Disposition        string `json:"disposition"`
}

// takeCSPReports is POST /api/csp-reports. A Content-Type other than application/csp-report,
// application/json or application/reports+json, or none, is 415 CSP_REPORT_TYPE_UNSUPPORTED; a
// body over maxCSPReportBytes is 413 CSP_REPORT_TOO_LARGE; a body that does not decode as its
// type's shape, or holds no report, is 400 CSP_REPORT_INVALID. The reports of a body are taken
// from the process's one limit (router.cspReportRate), all of them or none: a body of more
// reports than its burst, which the limit can never take at once, is 413 CSP_REPORT_TOO_LARGE
// too, and a body the limit has no room for now is 429 CSP_REPORTS_RATE_LIMITED with Retry-After.
// Each refusal counts once under its reason (refuseCSPReports) and logs no report. A body taken
// logs one line and counts one for each of its reports (noteCSPReport), skipping the entries that
// are no report, and is 204.
func (r *router) takeCSPReports(w http.ResponseWriter, req *http.Request) {
	format := cspReportFormatOf(req.Header.Get("Content-Type"))
	if format == "" {
		r.refuseCSPReports(w, http.StatusUnsupportedMediaType, "a CSP report is application/csp-report, application/json or application/reports+json",
			codeCSPReportTypeUnsupported, "content_type")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, maxCSPReportBytes))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		r.refuseCSPReports(w, http.StatusRequestEntityTooLarge, "a CSP report body is at most 64 KiB", codeCSPReportTooLarge, "too_large")
		return
	}
	if err != nil {
		r.refuseCSPReports(w, http.StatusBadRequest, "the CSP report body could not be read", codeCSPReportInvalid, "not_a_report")
		return
	}
	var reports []cspReport
	if format == reportingAPIFormat {
		reports, err = readReportingAPIReports(body)
	} else {
		reports, err = readCSPReport(body)
	}
	if err != nil || len(reports) == 0 {
		r.refuseCSPReports(w, http.StatusBadRequest, "the body holds no CSP report", codeCSPReportInvalid, "not_a_report")
		return
	}
	if len(reports) > cspReportBurst {
		r.refuseCSPReports(w, http.StatusRequestEntityTooLarge, "a CSP report body holds at most "+strconv.Itoa(cspReportBurst)+" reports",
			codeCSPReportTooLarge, "too_large")
		return
	}
	now := r.now()
	reservation := r.cspReportRate.ReserveN(now, len(reports))
	if wait := reservation.DelayFrom(now); wait > 0 {
		reservation.CancelAt(now)
		w.Header().Set("Retry-After", strconv.Itoa(ratelimit.RetryAfterSeconds(wait)))
		r.refuseCSPReports(w, http.StatusTooManyRequests, "too many CSP reports; retry later", codeCSPReportsRateLimited, "rate")
		return
	}
	for _, report := range reports {
		r.noteCSPReport(report, format)
	}
	w.WriteHeader(http.StatusNoContent)
}

// cspReportFormatOf is the format of a body of contentType, a request's Content-Type: csp-report
// for application/csp-report and for application/json, which some browsers send the same object
// as; reports+json for application/reports+json; "" for any other type, or none.
func cspReportFormatOf(contentType string) string {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return ""
	}
	switch mediaType {
	case "application/csp-report", "application/json":
		return cspReportFormat
	case "application/reports+json":
		return reportingAPIFormat
	}
	return ""
}

// refuseCSPReports answers a POST /api/csp-reports the route takes no report of, status and code
// with message, and counts it once under reason in envoy_dispatch_csp_reports_refused_total:
// too_large, not_a_report, content_type or rate.
func (r *router) refuseCSPReports(w http.ResponseWriter, status int, message, code, reason string) {
	r.ctx.cspReportsRefused.Inc([2]string{"reason", reason})
	writeCodeError(w, status, message, code)
}

// readCSPReport is the report of a csp-report body, or none where its report names no directive.
func readCSPReport(body []byte) ([]cspReport, error) {
	var decoded cspReportBody
	if err := json.Unmarshal(body, &decoded); err != nil {
		return nil, err
	}
	if decoded.Report == nil {
		return nil, nil
	}
	report := cspReport{
		directive:   cspDirective(decoded.Report.EffectiveDirective, decoded.Report.ViolatedDirective),
		blocked:     decoded.Report.BlockedURI,
		page:        decoded.Report.DocumentURI,
		disposition: decoded.Report.Disposition,
	}
	if report.directive == "" {
		return nil, nil
	}
	return []cspReport{report}, nil
}

// readReportingAPIReports is the reports of an application/reports+json body: each entry of type
// csp-violation whose body decodes and names a directive, the page its documentURL, else the
// entry's url. Any other entry is skipped. It stops decoding once it holds more than
// cspReportBurst reports, which takeCSPReports refuses whatever follows; the body cap
// (maxCSPReportBytes) bounds the entries it decodes before that, those it skips included.
func readReportingAPIReports(body []byte) ([]cspReport, error) {
	var entries []reportingAPIReport
	if err := json.Unmarshal(body, &entries); err != nil {
		return nil, err
	}
	var reports []cspReport
	for _, entry := range entries {
		if entry.Type != "csp-violation" {
			continue
		}
		var violation cspViolationBody
		if err := json.Unmarshal(entry.Body, &violation); err != nil {
			continue
		}
		report := cspReport{
			directive:   violation.EffectiveDirective,
			blocked:     violation.BlockedURL,
			page:        violation.DocumentURL,
			disposition: violation.Disposition,
		}
		if report.page == "" {
			report.page = entry.URL
		}
		if report.directive != "" {
			reports = append(reports, report)
			if len(reports) > cspReportBurst {
				break
			}
		}
	}
	return reports, nil
}

// cspDirective is the directive a csp-report body names: its effective directive, else the first
// word of its violated directive, which CSP2 writes with the directive's sources after it.
func cspDirective(effective, violated string) string {
	if effective != "" {
		return effective
	}
	directive, _, _ := strings.Cut(strings.TrimLeft(violated, " "), " ")
	return directive
}

// noteCSPReport logs report's one line and counts it under its directive and format. The line
// names the directive, the format, the origin of what was blocked, the path of the page and the
// disposition, and never a whole URL, a sample of the blocked code, a source file or the policy:
// a URL's path, query, fragment or userinfo can hold a reader's data.
func (r *router) noteCSPReport(report cspReport, format string) {
	directive := cspDirectiveLabel(report.directive)
	slog.Info(cspReportMessage,
		"directive", directive,
		"format", format,
		"blocked_origin", cspBlockedOrigin(report.blocked),
		"page", cspReportPage(report.page),
		"disposition", cspDisposition(report.disposition))
	r.ctx.cspReports.Inc([2]string{"directive", directive}, [2]string{"format", format})
}

// cspDirectiveLabel is directive lowercased where it is a directive of CSP Level 3
// (cspDirectives), and "other" for anything else.
func cspDirectiveLabel(directive string) string {
	directive = strings.ToLower(directive)
	if slices.Contains(cspDirectives, directive) {
		return directive
	}
	return "other"
}

// cspBlockedOrigin is what a report's line names of what was blocked: a keyword a browser writes
// in place of a URL (cspBlockedKeywords) as it is; an empty value as "none"; an http, https, ws
// or wss URL with a host as its origin, scheme://host[:port], lowercased; any other URL with a
// scheme as that scheme alone, with no colon, such as "data", "blob" or "chrome-extension";
// anything else, and an origin or scheme longer than maxCSPBlockedOriginBytes, as "other".
func cspBlockedOrigin(blocked string) string {
	if blocked == "" {
		return "none"
	}
	if slices.Contains(cspBlockedKeywords, blocked) {
		return blocked
	}
	parsed, err := url.Parse(blocked)
	if err != nil || parsed.Scheme == "" {
		return "other"
	}
	origin := parsed.Scheme
	switch parsed.Scheme {
	case "http", "https", "ws", "wss":
		if parsed.Host != "" {
			origin = parsed.Scheme + "://" + strings.ToLower(parsed.Host)
		}
	}
	if len(origin) > maxCSPBlockedOriginBytes {
		return "other"
	}
	return origin
}

// cspReportPage is the path of page, a report's page URL, escaped and so ASCII, with no query or
// fragment, cut to maxCSPReportPageBytes; "" for a URL that does not parse.
func cspReportPage(page string) string {
	parsed, err := url.Parse(page)
	if err != nil {
		return ""
	}
	path := parsed.EscapedPath()
	if len(path) > maxCSPReportPageBytes {
		path = path[:maxCSPReportPageBytes]
	}
	return path
}

// cspDisposition is a report's disposition: "report" or "enforce", and "other" for anything else.
func cspDisposition(disposition string) string {
	switch disposition {
	case "report", "enforce":
		return disposition
	}
	return "other"
}
