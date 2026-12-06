package natsurl

import (
	"errors"
	"net"
	"net/netip"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/nkeyseed"
)

// SOCKS5ProxyEnvVar names the variable that sends every bus NATS connection through a SOCKS5
// proxy, as host:port. Unset, the bus dials each server directly. Set, the proxy is handed each
// server's host name as the URL spells it, never resolved here, so a proxy that knows names this
// process's resolver does not (tailscaled's SOCKS5 server and MagicDNS) connects to them.
const SOCKS5ProxyEnvVar = "ENVOY_NATS_SOCKS5_PROXY"

// CheckSOCKS5Proxy refuses a proxy address that is not host:port: one that holds an nkey seed
// (nkeyseed.HoldsSeed), whitespace around it, a scheme, an IPv6 address with a zone (every proxy a
// deployment names is loopback, and a zone is free text that could carry anything), a host that is
// neither an IP address nor a DNS name (dnsName), or a port that is not a number from 1 to 65535.
// Its error says what is wrong with the value and never prints it, since an operator can write a
// proxy with credentials in it and a refusal reaches the process's log; its caller names the
// setting. An address it admits is printed: a connect through it that fails names it, so an
// operator can debug the dial, which is why a seed, a valid DNS label, is refused here.
func CheckSOCKS5Proxy(value string) error {
	if value == "" {
		return errors.New("is empty; want host:port")
	}
	if nkeyseed.HoldsSeed(value) {
		return errors.New("holds an nkey seed, which is never a proxy address")
	}
	if strings.TrimSpace(value) != value {
		return errors.New("has whitespace around it; want host:port")
	}
	if strings.Contains(value, "://") {
		return errors.New("is a URL; want host:port, with no scheme")
	}
	host, port, err := net.SplitHostPort(value)
	if err != nil {
		return errors.New("is not host:port (an IPv6 host goes in brackets)")
	}
	if host == "" {
		return errors.New("names no host; want host:port")
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Zone() != "" {
			return errors.New("names an IPv6 address with a zone; want host:port with no zone")
		}
	} else if !dnsName(host) {
		return errors.New("names a host that is neither an IP address nor a DNS name; want host:port")
	}
	if port == "" || strings.Trim(port, "0123456789") != "" {
		return errors.New("has no port number; want host:port")
	}
	if number, err := strconv.ParseUint(port, 10, 64); err != nil || number == 0 || number > 65535 {
		return errors.New("has a port out of range 1-65535")
	}
	return nil
}

// dnsName reports whether host is a syntactic DNS name as Go's resolver reads one: at most 253
// bytes, one trailing dot allowed, of labels of 1 to 63 letters, digits, hyphens and underscores
// (a Compose service name can hold one).
func dnsName(host string) bool {
	host = strings.TrimSuffix(host, ".")
	if host == "" || len(host) > 253 {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if label == "" || len(label) > 63 {
			return false
		}
		for _, b := range []byte(label) {
			if !('a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || '0' <= b && b <= '9' || b == '-' || b == '_') {
				return false
			}
		}
	}
	return true
}
