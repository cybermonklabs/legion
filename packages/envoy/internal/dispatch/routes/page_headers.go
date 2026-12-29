package routes

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"sync"

	"golang.org/x/net/html"
)

const (
	framedByNone          = "frame-ancestors 'none'"
	pageTransportSecurity = "max-age=31536000; includeSubDomains"
	maxPageScripts        = 64

	serviceWorkerPath  = "/sw.js"
	pushLabelPath      = "/push-label.js"
	compileWebAssembly = "'wasm-unsafe-eval'"
)

var conversationPagePath = regexp.MustCompile(`^/issues/[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*/conversation$`)

var policyHost = regexp.MustCompile(`^([A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*)(?::[0-9]+)?$`)

func setPageHeaders(h http.Header, host, scripts, frame string) {
	setContentPolicy(h, host, scripts, frame)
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
		return framedByNone, nil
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

func setContentPolicy(h http.Header, host, scripts, frame string) {
	named := policyHost.FindStringSubmatch(host)
	if named != nil {
		if address, err := netip.ParseAddr(named[1]); err == nil && address != netip.AddrFrom4([4]byte{127, 0, 0, 1}) {
			named = nil
		}
	}
	assets, pushLabel, worker := "'self'", "'self'", "'self'"
	if named != nil {
		assets = host + assetRoots[0] + "/"
		pushLabel = host + pushLabelPath
		worker = host + serviceWorkerPath
	}
	if scripts != "" {
		scripts += " "
	}
	h.Set("Content-Security-Policy", "default-src 'self'; script-src "+scripts+assets+" "+pushLabel+
		"; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'self'"+
		"; worker-src "+assets+" "+worker+
		"; object-src 'none'; base-uri 'none'; form-action 'self'; report-uri "+cspReportsRoute+"; "+frame)
	if named != nil {
		return
	}
	// Wildcard IP matching is observed in Chromium/Firefox/WebKit but not promised by
	// https://w3c.github.io/webappsec-csp/#match-hosts; a stricter browser fails closed
	// rather than admitting uploads.
	assets = "http://*:*" + assetRoots[0] + "/ https://*:*" + assetRoots[0] + "/"
	h.Add("Content-Security-Policy", "script-src "+scripts+assets+" http://*:*"+pushLabelPath+" https://*:*"+pushLabelPath+
		"; worker-src "+assets+" http://*:*"+serviceWorkerPath+" https://*:*"+serviceWorkerPath+
		"; report-uri "+cspReportsRoute)
}

func setWorkerPolicy(h http.Header, host, path string) {
	scripts := ""
	switch {
	case isReservedPath(path, assetRoots):
		scripts = compileWebAssembly
	case path != serviceWorkerPath:
		return
	}
	setContentPolicy(h, host, scripts, framedByNone)
}

type pageScripts struct {
	mu    sync.Mutex
	byTag map[string]string
}

func (p *pageScripts) sources(tag string, page []byte) string {
	p.mu.Lock()
	sources, ok := p.byTag[tag]
	p.mu.Unlock()
	if ok {
		return sources
	}
	sources = inlineScriptSources(page)
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.byTag) >= maxPageScripts {
		clear(p.byTag)
	}
	p.byTag[tag] = sources
	return sources
}

func inlineScriptSources(page []byte) string {
	var sources []byte
	var seen [][sha256.Size]byte
	tokens := html.NewTokenizer(bytes.NewReader(page))
	for {
		switch tokens.Next() {
		case html.ErrorToken:
			return string(sources)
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
