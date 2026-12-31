package slackpost

import (
	"net/netip"
	"regexp"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// The patterns of slack-post.ts, each anchored at a start the caller has already checked against
// the pattern's look-behind; Go's leftmost-first matching picks the match a backtracking
// JavaScript engine picks. bareHost consumes its look-ahead character outside group 1.
var (
	urlCandidate = regexp.MustCompile("^[A-Za-z][A-Za-z0-9+.-]{0,31}://" +
		"[^\t\n\v\f\r \u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000\ufeff<>|\"'`]+")
	webScheme = regexp.MustCompile(`^[Hh][Tt][Tt][Pp][Ss]?://`)
	bareHost  = regexp.MustCompile(`^(((?:[A-Za-z0-9-]{1,63}\.)*[A-Za-z0-9-]{1,63})\.?(:[0-9]{1,5})?)(?:[^A-Za-z0-9_-]|$)`)
	bareIPv6  = regexp.MustCompile(`^\[([0-9A-Fa-f:.]{2,45})(?:%[A-Za-z0-9_.-]{1,32})?\](?::[0-9]{1,5})?`)
)

const (
	urlLookBehind  = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789+.-"
	bareLookBehind = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_@./:%-"
)

var clusterPrefixes = func() []netip.Prefix {
	var prefixes []netip.Prefix
	for _, prefix := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16",
		"::/96", "fc00::/7", "fe80::/10",
	} {
		prefixes = append(prefixes, netip.MustParsePrefix(prefix))
	}
	return prefixes
}()

// match is one match of a global pattern: the whole match, where it starts and ends in the
// text, and its groups, each with whether it took part.
type match struct {
	text       string
	start, end int
	groups     []string
	took       []bool
}

// matchAll is String.prototype.matchAll of a global pattern whose first character has the
// look-behind (?<![lookBehind]); group whole of pattern is the match.
func matchAll(s string, pattern *regexp.Regexp, lookBehind string, whole int) []match {
	var matches []match
	for p := 0; p < len(s); {
		if p == 0 || !strings.ContainsRune(lookBehind, rune(s[p-1])) {
			if at := pattern.FindStringSubmatchIndex(s[p:]); at != nil {
				m := match{text: s[p+at[2*whole] : p+at[2*whole+1]], start: p + at[2*whole], end: p + at[2*whole+1]}
				for g := whole + 1; g < len(at)/2; g++ {
					took := at[2*g] >= 0
					m.took = append(m.took, took)
					if took {
						m.groups = append(m.groups, s[p+at[2*g]:p+at[2*g+1]])
					} else {
						m.groups = append(m.groups, "")
					}
				}
				matches = append(matches, m)
				p = m.end
				continue
			}
		}
		_, size := utf8.DecodeRuneInString(s[p:])
		p += size
	}
	return matches
}

// linkInsideCluster is the first link of text to an address inside the cluster, as written;
// found is false when it links none.
func linkInsideCluster(text string, lookup func(string) (string, bool)) (link string, found bool) {
	apiURL, _ := lookup("DISPATCH_URL")
	publicURL, _ := lookup("DISPATCH_PUBLIC_URL")
	apiHost, apiOK := hostOf(apiURL)
	publicHost, publicOK := hostOf(publicURL)
	dispatchHost := ""
	if apiOK && publicOK && apiHost != publicHost {
		dispatchHost = apiHost
	}
	decoded := strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(text, "&lt;", "<"), "&gt;", ">"), "&amp;", "&")
	urls := matchAll(decoded, urlCandidate, urlLookBehind, 0)
	for _, url := range urls {
		if !webScheme.MatchString(url.text) {
			continue
		}
		written := []string{url.text}
		if trimmed := withoutTrailingPunctuation(url.text); trimmed != url.text {
			written = append(written, trimmed)
		}
		for _, candidate := range written {
			if host, ok := hostOf(candidate); ok && insideCluster(host, dispatchHost, true) {
				return candidate, true
			}
		}
	}
	var prose strings.Builder
	last := 0
	for _, url := range urls {
		prose.WriteString(decoded[last:url.start])
		prose.WriteString(strings.Repeat(" ", len(utf16.Encode([]rune(url.text)))))
		last = url.end
	}
	prose.WriteString(decoded[last:])
	for _, m := range matchAll(prose.String(), bareIPv6, bareLookBehind, 0) {
		if insideCluster("["+m.groups[0]+"]", dispatchHost, false) {
			return m.text, true
		}
	}
	for _, m := range matchAll(prose.String(), bareHost, bareLookBehind, 1) {
		host := strings.ToLower(m.groups[0])
		if !strings.Contains(host, ".") && !m.took[1] {
			continue
		}
		if insideCluster(host, dispatchHost, false) {
			return m.text, true
		}
	}
	return "", false
}

func withoutTrailingPunctuation(url string) string {
	return strings.TrimRight(url, ".,;:!?)]}")
}

// hostOf is new URL(value).hostname in lower case, without one final dot; ok is false when value
// is empty, is not a URL, or names no host.
func hostOf(value string) (string, bool) {
	if value == "" {
		return "", false
	}
	_, host, ok := parseURL(value)
	if !ok {
		return "", false
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	return host, host != ""
}

func insideCluster(host, dispatchHost string, fromURL bool) bool {
	if dispatchHost != "" && host == dispatchHost {
		return true
	}
	if strings.HasSuffix(host, ".svc") || strings.Contains(host, ".svc.") || strings.HasSuffix(host, ".cluster.local") {
		return true
	}
	address := host
	if strings.HasPrefix(host, "[") {
		address = ""
		if len(host) >= 2 {
			address = host[1 : len(host)-1]
		}
	}
	if ip, err := netip.ParseAddr(address); err == nil {
		return clusterAddress(ip.WithZone(""))
	}
	return fromURL && !strings.Contains(host, ".")
}

// clusterAddress is the BlockList of slack-post.ts: an IPv4-mapped IPv6 address matches the IPv4
// ranges too.
func clusterAddress(ip netip.Addr) bool {
	for _, prefix := range clusterPrefixes {
		if prefix.Contains(ip) || ip.Is4In6() && prefix.Contains(ip.Unmap()) {
			return true
		}
	}
	return false
}
