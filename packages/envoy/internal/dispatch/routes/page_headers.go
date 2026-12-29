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

	"github.com/sjawhar/envoy/internal/contracts/keyshape"
)

const (
	framedByNone          = "frame-ancestors 'none'"
	pageTransportSecurity = "max-age=31536000; includeSubDomains"
	maxPagePolicies       = 64
)

var conversationPagePath = regexp.MustCompile(`^/issues/` + keyshape.IssueKeyShape + `/conversation$`)

var unscriptedPagePolicy = pageReportPolicy(nil)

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

func pageFramePolicy(sent, conversation string) string {
	if conversationPagePath.MatchString(sent) {
		return conversation
	}
	return framedByNone
}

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

type pagePolicies struct {
	mu    sync.Mutex
	byTag map[string]string
}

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
