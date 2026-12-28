package auth

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/netaddr"
)

func forwardedRequest(peer string, forwarded []string) *http.Request {
	request := httptest.NewRequest(http.MethodGet, "/api/v1/whoami", nil)
	request.RemoteAddr = peer
	for _, line := range forwarded {
		request.Header.Add("X-Forwarded-For", line)
	}
	return request
}

func TestAPeerOutsideEveryRangeKeepsTheRightmostEntry(t *testing.T) {
	const peer = "127.0.0.1:40000"
	for _, list := range []struct {
		name       string
		configured []netip.Prefix
	}{
		{"no range", nil},
		{"an empty list", []netip.Prefix{}},
		{"a range the peer is outside", []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}},
	} {
		for _, row := range []struct {
			name      string
			forwarded []string
			want      string
		}{
			{"one entry the caller wrote", []string{"198.51.100.66"}, "198.51.100.66"},
			{"a forged line of two entries", []string{"198.51.100.8, 198.51.100.66"}, "198.51.100.66"},
			{"a forged line of three entries", []string{"198.51.100.8, 203.0.113.7, 198.51.100.66"}, "198.51.100.66"},
			{"two lines", []string{"198.51.100.8", "203.0.113.7, 198.51.100.66"}, "198.51.100.66"},
			{"no header", nil, "127.0.0.1"},
		} {
			t.Run(list.name+", "+row.name, func(t *testing.T) {
				request := forwardedRequest(peer, row.forwarded)
				got, err := ResolveForwardedAddress(request, list.configured)
				if got != row.want || err != nil {
					t.Errorf("ResolveForwardedAddress from %s with X-Forwarded-For %q under %s = %q, %v; want %q, the rightmost entry (the connection's own address with none)", peer, row.forwarded, list.name, got, err, row.want)
				}
				if got := ForwardedAddress(request); got != row.want {
					t.Errorf("ForwardedAddress from %s with X-Forwarded-For %q and no resolved address = %q, want %q", peer, row.forwarded, got, row.want)
				}
			})
		}
	}
}

func TestAConfiguredPeerIsReadByForwardedClient(t *testing.T) {
	configured := []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}
	for _, row := range []struct {
		name, peer string
		forwarded  []string
		want       string
		refusal    error
	}{
		{"an IPv4 client", "192.0.2.10:443", []string{"203.0.113.7, 10.0.0.9"}, "203.0.113.7", nil},
		{"a client entry a caller wrote to the left", "192.0.2.10:443", []string{"198.51.100.66, 203.0.113.7, 10.0.0.9"}, "203.0.113.7", nil},
		{"an IPv4 client written as IPv6", "192.0.2.10:443", []string{"::ffff:203.0.113.7, 10.0.0.9"}, "203.0.113.7", nil},
		{"an IPv6 client, by its /64", "192.0.2.10:443", []string{"2001:db8:7:1::9, 10.0.0.9"}, "2001:db8:7:1::/64", nil},
		{"a peer written as IPv4-mapped IPv6", "[::ffff:192.0.2.10]:443", []string{"203.0.113.7, 10.0.0.9"}, "203.0.113.7", nil},
		{"one entry", "192.0.2.10:443", []string{"203.0.113.7"}, "", netaddr.ErrForwardedEntries},
		{"two lines", "192.0.2.10:443", []string{"198.51.100.8", "203.0.113.7, 10.0.0.9"}, "", netaddr.ErrForwardedLines},
		{"no header", "192.0.2.10:443", nil, "", netaddr.ErrForwardedLines},
		{"a second-to-last entry that is no address", "192.0.2.10:443", []string{"not-an-address, 10.0.0.9"}, "", netaddr.ErrForwardedAddress},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := ResolveForwardedAddress(forwardedRequest(row.peer, row.forwarded), configured)
			if got != row.want || !errors.Is(err, row.refusal) {
				t.Errorf("ResolveForwardedAddress from %s with X-Forwarded-For %q = %q, %v; want %q, %v", row.peer, row.forwarded, got, err, row.want, row.refusal)
			}
		})
	}
}
