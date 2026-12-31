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

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/logform"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

const (
	cspReportsRoute          = "/api/csp-reports"
	cspReportsMetric         = "envoy_dispatch_csp_reports_total"
	cspReportsRefusedMetric  = "envoy_dispatch_csp_reports_refused_total"
	cspReportMessage         = "dispatch: CSP report"
	cspReportFormat          = "csp-report"
	reportingAPIFormat       = "reports+json"
	maxCSPReportBytes        = 64 << 10
	cspReportsPerSecond      = rate.Limit(10)
	cspReportBurst           = 100
	maxCSPReportPageBytes    = 256
	maxCSPBlockedOriginBytes = 300
)

var cspDirectives = []string{
	"base-uri", "child-src", "connect-src", "default-src", "fenced-frame-src", "font-src", "form-action",
	"frame-ancestors", "frame-src", "img-src", "manifest-src", "media-src", "object-src", "prefetch-src",
	"require-trusted-types-for", "script-src", "script-src-attr", "script-src-elem", "style-src",
	"style-src-attr", "style-src-elem", "trusted-types", "webrtc", "worker-src",
}

var cspBlockedKeywords = []string{
	"inline", "eval", "wasm-eval", "trusted-types-policy", "trusted-types-sink", "data", "blob", "filesystem",
}

var pageWords = logform.WordsOf(append(text.PagePatterns(),
	"/settings", "/delivery", "/priorities/{id}", "/people/{login}", "/machines/{machine}", "/agents/workspace", "/agents/{session}/live",
	"/issues/{key}/dashboard", "/issues/{key}/threads", "/issues/{key}/ask/{id}", "/issues/{key}/comment/{id}", "/issues/{key}/message/{id}",
	"/projects/{key}/architecture", "/projects/{key}/access")...)

func registerCSPReports(registry *metrics.Registry) (reports, refused *metrics.Counter) {
	if registry == nil {
		return nil, nil
	}
	return registry.NewCounter(cspReportsMetric, "CSP violation reports Dispatch took at POST /api/csp-reports, by the directive each names and the format it came in"),
		registry.NewCounter(cspReportsRefusedMetric, "Requests to POST /api/csp-reports Dispatch took no report of, by the reason it refused each")
}

type cspReport struct {
	directive, blocked, page, disposition string
}

type cspReportBody struct {
	Report *struct {
		DocumentURI        string `json:"document-uri"`
		ViolatedDirective  string `json:"violated-directive"`
		EffectiveDirective string `json:"effective-directive"`
		BlockedURI         string `json:"blocked-uri"`
		Disposition        string `json:"disposition"`
	} `json:"csp-report"`
}

type reportingAPIReport struct {
	Type string          `json:"type"`
	URL  string          `json:"url"`
	Body json.RawMessage `json:"body"`
}

type cspViolationBody struct {
	DocumentURL        string `json:"documentURL"`
	EffectiveDirective string `json:"effectiveDirective"`
	BlockedURL         string `json:"blockedURL"`
	Disposition        string `json:"disposition"`
}

func (r *router) takeCSPReports(w http.ResponseWriter, req *http.Request) {
	format := cspReportFormatOf(req.Header.Get("Content-Type"))
	if format == "" {
		r.refuseCSPReports(w, req, apicode.CSPReportTypeUnsupported, "a CSP report is application/csp-report, application/json or application/reports+json", "content_type")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, maxCSPReportBytes))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		r.refuseCSPReports(w, req, apicode.CSPReportTooLarge, "a CSP report body is at most 64 KiB", "too_large")
		return
	}
	if err != nil {
		r.refuseCSPReports(w, req, apicode.CSPReportInvalid, "the CSP report body could not be read", "not_a_report")
		return
	}
	var reports []cspReport
	if format == reportingAPIFormat {
		reports, err = readReportingAPIReports(body)
	} else {
		reports, err = readCSPReport(body)
	}
	if err != nil || len(reports) == 0 {
		r.refuseCSPReports(w, req, apicode.CSPReportInvalid, "the body holds no CSP report", "not_a_report")
		return
	}
	if len(reports) > cspReportBurst {
		r.refuseCSPReports(w, req, apicode.CSPReportTooLarge, "a CSP report body holds at most "+strconv.Itoa(cspReportBurst)+" reports", "too_large")
		return
	}
	now := r.now()
	reservation := r.cspReportRate.ReserveN(now, len(reports))
	if wait := reservation.DelayFrom(now); wait > 0 {
		reservation.CancelAt(now)
		w.Header().Set("Retry-After", strconv.Itoa(ratelimit.RetryAfterSeconds(wait)))
		r.refuseCSPReports(w, req, apicode.CSPReportsRateLimited, "too many CSP reports; retry later", "rate")
		return
	}
	for _, report := range reports {
		r.noteCSPReport(report, format)
	}
	w.WriteHeader(http.StatusNoContent)
}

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

func (r *router) refuseCSPReports(w http.ResponseWriter, req *http.Request, code apicode.Code, message, reason string) {
	r.ctx.cspReportsRefused.Inc([2]string{"reason", reason})
	apirefusal.Write(w, req, apirefusal.V1, code, message)
}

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

func cspDirective(effective, violated string) string {
	if effective != "" {
		return effective
	}
	directive, _, _ := strings.Cut(strings.TrimLeft(violated, " "), " ")
	return directive
}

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

func cspDirectiveLabel(directive string) string {
	directive = strings.ToLower(directive)
	if slices.Contains(cspDirectives, directive) {
		return directive
	}
	return "other"
}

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

func cspReportPage(page string) string {
	parsed, err := url.Parse(page)
	if err != nil {
		return ""
	}
	path := pageWords.Path(parsed.EscapedPath())
	if len(path) > maxCSPReportPageBytes {
		path = path[:maxCSPReportPageBytes]
	}
	return path
}

func cspDisposition(disposition string) string {
	switch disposition {
	case "report", "enforce":
		return disposition
	}
	return "other"
}
