package routes

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"

	"golang.org/x/net/html"

	"github.com/sjawhar/envoy/dispatchwire"
)

// Every HTML page the router serves - the dashboard's pages (servePage) and the sign-in callback's
// refusal (writeSignInRefusedPage) - carries the headers setPageHeaders sets, as every answer of
// the secrets broker's approval page carries its own (internal/cipher/approval's setHeaders). The
// policy that restricts what a page loads and runs is report-only: a browser reports what it would
// block to POST /api/csp-reports (takeCSPReports) and blocks nothing.
const (
	// framedByNone is the enforced policy of every page but an issue's conversation page, beside
	// its report-only one: a browser ignores frame-ancestors in a report-only policy, so the
	// directive that lets no site frame the page goes in a policy of its own. X-Frame-Options: DENY
	// says the same to a browser that reads no frame-ancestors.
	framedByNone = "frame-ancestors 'none'"
	// pageTransportSecurity tells a browser to reach the page's host, and every host below it, over
	// HTTPS alone for a year. It goes on a page answered over plain HTTP too, where a browser
	// ignores it.
	pageTransportSecurity = "max-age=31536000; includeSubDomains"
	// maxPagePolicies bounds the report-only policies the router keeps (pagePolicies).
	maxPagePolicies = 64
)

// conversationPagePath is the path of an issue's conversation page as the browser sent it
// (req.URL.EscapedPath()), as the dashboard reads its conversation route (parseIssuePath,
// packages/dispatch/web/src/features/refs/page-routes.ts): /issues/, an issue key by the rule
// every Go reader of a key takes (dispatchwire.IssueKeyFragment), and /conversation, with nothing
// after it, not even a slash. The web app routes on the path the browser keeps, so a path that
// only cleans to this one, with an encoded slash or dot segments behind one, is another page and
// does not match.
var conversationPagePath = regexp.MustCompile(`^/issues/` + dispatchwire.IssueKeyFragment + `/conversation$`)

// unscriptedPagePolicy is the report-only policy of a page that holds no script, the sign-in
// callback's refusal (writeSignInRefusedPage), made once.
var unscriptedPagePolicy = pageReportPolicy(nil)

// setPageHeaders sets the headers every HTML page the router serves carries: policy, the page's
// report-only policy (pageReportPolicy), HSTS, nosniff, and frame, the page's enforced frame
// protection (pageFramePolicy), as Content-Security-Policy, none where frame is "". A page whose
// frame is framedByNone also carries X-Frame-Options: DENY; X-Frame-Options names no site, so a
// page that some sites may frame carries none.
func setPageHeaders(h http.Header, policy, frame string) {
	h.Set("Content-Security-Policy-Report-Only", policy)
	if frame != "" {
		h.Set("Content-Security-Policy", frame)
	}
	if frame == framedByNone {
		h.Set("X-Frame-Options", "DENY")
	}
	h.Set("Strict-Transport-Security", pageTransportSecurity)
	h.Set("X-Content-Type-Options", "nosniff")
}

// pageFramePolicy is the enforced frame protection of the dashboard page at sent, the request path
// as the browser sent it, never the cleaned path the file lookup reads: conversation
// (AppContext.conversationFrame) on an issue's conversation page (conversationPagePath), and
// framedByNone on every other page.
func pageFramePolicy(sent, conversation string) string {
	if conversationPagePath.MatchString(sent) {
		return conversation
	}
	return framedByNone
}

// conversationFramePolicy is the enforced frame protection of an issue's conversation page:
// frame-ancestors and each of origins, ConversationFrameOrigins, in the order given, or "" for
// none, which leaves the page with no frame protection. Each entry is an https origin
// weborigin.Parse takes (tableOrigins); BuildAppContext refuses any other, naming its place in the
// list.
func conversationFramePolicy(origins []string) (string, error) {
	if len(origins) == 0 {
		return "", nil
	}
	parsed, err := tableOrigins("ConversationFrameOrigins", origins)
	if err != nil {
		return "", err
	}
	policy := "frame-ancestors"
	for index, origin := range parsed {
		if origin.url.Scheme != "https" {
			return "", fmt.Errorf("ConversationFrameOrigins entry %d of %d: %s is no https origin", index+1, len(origins), origin.origin)
		}
		policy += " " + origin.origin
	}
	return policy, nil
}

// pageReportPolicy is the report-only policy of a page: scripts are the hash sources of its inline
// scripts (inlineScriptSources), joined by spaces, empty for a page with none, so script-src never
// names 'unsafe-inline', 'unsafe-eval' or a nonce. connect-src names 'self' alone, which CSP Level
// 3 matches a ws: or wss: socket of the page's own host with. style-src takes inline styles, such
// as the style attribute of the sign-in refusal page (writeSignInRefusedPage). The policy names
// its report route with report-uri alone, and no page carries Reporting-Endpoints: a browser that
// reads report-to ignores report-uri, and Playwright's Chromium sent no report through report-to
// in a local test, while Chrome, Firefox and Safari each send a report-uri report.
func pageReportPolicy(scripts []byte) string {
	var policy strings.Builder
	policy.WriteString("default-src 'self'; script-src 'self'")
	if len(scripts) > 0 {
		policy.WriteByte(' ')
		policy.Write(scripts)
	}
	policy.WriteString("; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'self'; " +
		"worker-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; report-uri " + cspReportsRoute)
	return policy.String()
}

// pagePolicies keeps the report-only policy of each page servePage served, by the page's pageTag,
// so a page is read for its scripts once, and a request for a page served before makes no
// allocation for its policy; a new build's page, other bytes under another tag, is read when it is
// first served. A process serves one build's few pages, index.html and any other .html file of the
// build, so the map holds every one of them far below maxPagePolicies; a map that reaches it, as
// a page rewritten again and again under the running server would make it, is cleared, and the
// pages served after fill it again.
type pagePolicies struct {
	mu    sync.Mutex
	byTag map[string]string
}

// policy is the report-only policy of page, whose pageTag is tag: the one kept for tag, else the
// one made from the page's inline scripts (pageReportPolicy of inlineScriptSources), kept.
func (p *pagePolicies) policy(tag string, page []byte) string {
	p.mu.Lock()
	policy, ok := p.byTag[tag]
	p.mu.Unlock()
	if ok {
		return policy
	}
	policy = pageReportPolicy(inlineScriptSources(page))
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.byTag) >= maxPagePolicies {
		clear(p.byTag)
	}
	p.byTag[tag] = policy
	return policy
}

// inlineScriptSources is the script-src hash source, 'sha256-<base64 of the SHA-256>', of each
// distinct inline script of page, in page order, joined by spaces; empty for a page with none. An
// inline script is a <script> element with no src attribute, and its hash is of the text a
// browser hashes: the element's raw text, which the tokenizer reads as a browser's parser does,
// with no character reference decoded and each CRLF or CR turned into LF. A script with no text
// runs nothing and needs no source. The tokenizer stops at the end of the page whatever the page
// holds, so a page that is not well-formed HTML gets the sources of what it does hold.
func inlineScriptSources(page []byte) []byte {
	var sources []byte
	var seen [][sha256.Size]byte
	tokens := html.NewTokenizer(bytes.NewReader(page))
	for {
		switch tokens.Next() {
		case html.ErrorToken:
			return sources
		case html.StartTagToken, html.SelfClosingTagToken:
			name, hasAttr := tokens.TagName()
			if string(name) != "script" || hasAttr && hasSrc(tokens) {
				continue
			}
			// After a <script> start tag the tokenizer reads raw text up to </script>: one text
			// token, or none for an empty script.
			if tokens.Next() != html.TextToken {
				continue
			}
			sum := sha256.Sum256(tokens.Text())
			if slices.Contains(seen, sum) {
				continue
			}
			seen = append(seen, sum)
			if len(sources) > 0 {
				sources = append(sources, ' ')
			}
			sources = append(sources, "'sha256-"...)
			sources = base64.StdEncoding.AppendEncode(sources, sum[:])
			sources = append(sources, '\'')
		}
	}
}

// hasSrc reports whether the tag tokens is at names a src attribute.
func hasSrc(tokens *html.Tokenizer) bool {
	for {
		key, _, more := tokens.TagAttr()
		if string(key) == "src" {
			return true
		}
		if !more {
			return false
		}
	}
}
