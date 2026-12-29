package weborigin

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fold"
)

var (
	labelRule    = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	defaultPorts = map[string]int{"http": 80, "https": 443}
)

func Parse(raw string) (*url.URL, error) {
	origin := strings.TrimSuffix(raw, "/")
	parsed, err := url.Parse(origin)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.Path != "" ||
		parsed.User != nil || strings.ContainsAny(origin, "?#") {
		return nil, errors.New("must be an absolute http or https URL with no path, user, query or fragment, as an origin is (not echoed)")
	}
	host := parsed.Hostname()
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if len(label) > 63 || !labelRule.MatchString(label) {
			return nil, fmt.Errorf("host label %q is not a lowercase DNS label", label)
		}
		if err := ReservedLabel(label); err != nil {
			return nil, err
		}
	}
	if NumericLabel(labels[len(labels)-1]) {
		if addr, err := netip.ParseAddr(host); err != nil || !addr.Is4() {
			return nil, fmt.Errorf("host %s ends in a number and is no IPv4 address in its canonical form, which a browser refuses or rewrites", host)
		}
	}
	canonical := parsed.Scheme + "://" + host
	if port := parsed.Port(); port != "" || strings.HasSuffix(parsed.Host, ":") {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return nil, fmt.Errorf("port %q is not a port 1-65535 written without a leading zero", port)
		}
		if n != defaultPorts[parsed.Scheme] {
			canonical += ":" + port
		}
	}
	if origin != canonical {
		return nil, fmt.Errorf("must be written as a browser writes this origin, %s: a lowercase scheme and no default port", canonical)
	}
	return &url.URL{Scheme: parsed.Scheme, Host: parsed.Host}, nil
}

func WithoutDefaultPort(scheme, host string) string {
	port, known := defaultPorts[fold.ASCII(scheme)]
	if !known {
		return host
	}
	var suffix [len(":65535")]byte
	host, _ = strings.CutSuffix(host, string(strconv.AppendInt(append(suffix[:0], ':'), int64(port), 10)))
	return host
}

func SameHost(a, b *url.URL) bool {
	aPort, aBare := hostPort(a.Scheme, a.Host)
	bPort, bBare := hostPort(b.Scheme, b.Host)
	return hostName(a.Host) == hostName(b.Host) && (aPort == bPort || aBare && bBare)
}

func SameHostName(a, b *url.URL) bool {
	return hostName(a.Host) == hostName(b.Host)
}

func hostName(host string) string {
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	return strings.TrimSuffix(fold.ASCII(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")), ".")
}

func hostPort(scheme, host string) (int, bool) {
	written := ""
	if _, port, err := net.SplitHostPort(host); err == nil {
		written = port
	}
	defaultPort, known := defaultPorts[fold.ASCII(scheme)]
	if written == "" {
		return defaultPort, known
	}
	port, err := strconv.Atoi(written)
	if err != nil || strings.Trim(written, "0123456789") != "" {
		return -1, false
	}
	return port, known && port == defaultPort
}

func ReservedLabel(label string) error {
	if len(label) < 4 || label[2:4] != "--" {
		return nil
	}
	if strings.HasPrefix(label, "xn--") {
		if ascii, err := idna.Lookup.ToASCII(label); err == nil && ascii == label {
			return nil
		}
		return fmt.Errorf("host label %q is an xn-- label the IDNA lookup profile refuses, a Fake A-label (RFC 5890 section 2.3.1)", label)
	}
	return fmt.Errorf("host label %q has \"--\" as its third and fourth characters, a reserved form (RFC 5890 section 2.3.1) public certificate authorities refuse to issue for", label)
}

func NumericLabel(label string) bool {
	if hex, ok := strings.CutPrefix(label, "0x"); ok {
		return strings.Trim(hex, "0123456789abcdef") == ""
	}
	return label != "" && strings.Trim(label, "0123456789") == ""
}

func GoogleRedirectHost(host string) error {
	if net.ParseIP(host) != nil {
		return fmt.Errorf("host %s is an IP address, which Google refuses as the host of an OAuth redirect URI, so browser sign-in at it could not complete: name the origin by a DNS name", host)
	}
	dot := strings.LastIndexByte(host, '.')
	if dot < 0 {
		return fmt.Errorf("host %s is a single label, with no top-level domain on the public suffix list, which Google requires of an OAuth redirect URI's host, so browser sign-in at it could not complete", host)
	}
	if tld := host[dot+1:]; !tldOnPublicSuffixList(tld) {
		return fmt.Errorf("host %s ends in %s, no top-level domain on the public suffix list, which Google requires of an OAuth redirect URI's host, so browser sign-in at it could not complete", host, tld)
	}
	return nil
}

func tldOnPublicSuffixList(tld string) bool {
	_, icann := publicsuffix.PublicSuffix("x." + tld)
	return icann
}
