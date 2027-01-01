package auth

import (
	"context"
	"crypto/subtle"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/dispatch/text/logform"
)

const (
	PreviousTokenLogWindow   = callerLogWindow
	PreviousTokenCallerBytes = callerFieldBytes
	PreviousTokenCallers     = callerLogBound
)

func BearerToken(r *http.Request) (token string, present bool) {
	authorization := strings.TrimSpace(r.Header.Get("Authorization"))
	if authorization == "" {
		return "", false
	}
	token, isBearer := strings.CutPrefix(authorization, "Bearer ")
	if !isBearer {
		return "", true
	}
	return token, true
}

type SharedAgentTokens struct {
	values [][]byte

	callers CallerLog
}

func ParseSharedAgentTokens(setting string) (*SharedAgentTokens, error) {
	entries, err := parseSettingEntries(setting)
	if err != nil {
		return nil, err
	}
	tokens := &SharedAgentTokens{values: make([][]byte, 0, len(entries))}
	for _, entry := range entries {
		tokens.values = append(tokens.values, []byte(entry))
	}
	return tokens, nil
}

func parseSettingEntries(setting string) ([]string, error) {
	entries := splitAtEachSpace(strings.TrimSpace(setting))
	positions := make(map[string]int, len(entries))
	for index, entry := range entries {
		if entry == "" {
			return nil, fmt.Errorf("entry %d of %d is empty: separate the values with one space or one line feed", index+1, len(entries))
		}
		if earlier, repeated := positions[entry]; repeated {
			return nil, fmt.Errorf("entry %d of %d repeats entry %d", index+1, len(entries), earlier)
		}
		positions[entry] = index + 1
	}
	return entries, nil
}

func splitAtEachSpace(s string) []string {
	var entries []string
	start := 0
	for index := 0; index < len(s); {
		r, size := utf8.DecodeRuneInString(s[index:])
		if unicode.IsSpace(r) {
			entries = append(entries, s[start:index])
			start = index + size
		}
		index += size
	}
	return append(entries, s[start:])
}

func MatchesSharedAgentToken(r *http.Request, token string, tokens *SharedAgentTokens) bool {
	if tokens == nil {
		return false
	}
	bearer := []byte(token)
	entry := 0
	for index, value := range tokens.values {
		entry = subtle.ConstantTimeSelect(subtle.ConstantTimeCompare(bearer, value), index+1, entry)
	}
	if entry > 1 {
		tokens.notePreviousToken(r, entry)
	}
	return entry != 0
}

func (t *SharedAgentTokens) notePreviousToken(r *http.Request, entry int) {
	address, userAgent, due, _ := t.callers.Due(r, time.Now())
	if !due {
		return
	}
	slog.Warn("dispatch: request authenticated with a previous shared agent token",
		"entry", entry, "address", address, "user_agent", userAgent, "path", clipCallerField(logform.Path(servedPath(r), r.URL.EscapedPath())))
}

func servedPath(r *http.Request) string {
	if _, path, method := strings.Cut(r.Pattern, " "); method {
		return path
	}
	return r.Pattern
}

func ForwardedAddress(r *http.Request) string {
	if address, resolved := r.Context().Value(forwardedAddressKey{}).(string); resolved {
		return address
	}
	address, _ := ResolveForwardedAddress(r, nil)
	return address
}

func ResolveForwardedAddress(r *http.Request, configured []netip.Prefix) (string, error) {
	peer := PeerAddress(r)
	forwarded := r.Header.Values("X-Forwarded-For")
	if inRanges(peer, configured) {
		return cipheraddr.ForwardedClient(forwarded)
	}
	if len(forwarded) > 0 {
		last := forwarded[len(forwarded)-1]
		if comma := strings.LastIndexByte(last, ','); comma >= 0 {
			last = last[comma+1:]
		}
		if address := strings.TrimSpace(last); address != "" {
			return address, nil
		}
	}
	return peer, nil
}

// ConnectionAddress answers the caller address that the request's connection vouches for: from a
// trusted proxy, the client address that proxy appended (ResolveForwardedAddress); from any other
// peer, the peer's own address, whatever X-Forwarded-For says. A limit that an anonymous caller
// must not move or spread across addresses counts this address.
func ConnectionAddress(r *http.Request, trusted []netip.Prefix) string {
	peer := PeerAddress(r)
	if !inRanges(peer, trusted) {
		return peer
	}
	if address, err := ResolveForwardedAddress(r, trusted); err == nil && address != "" {
		return address
	}
	return peer
}

type forwardedAddressKey struct{}

func WithForwardedAddress(ctx context.Context, address string) context.Context {
	return context.WithValue(ctx, forwardedAddressKey{}, address)
}

// PeerAddress is the address of r's connection, without its port where it has one.
func PeerAddress(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

func inRanges(address string, ranges []netip.Prefix) bool {
	if len(ranges) == 0 {
		return false
	}
	addr, err := netip.ParseAddr(address)
	if err != nil {
		return false
	}
	addr = cipheraddr.Canonical(addr)
	return slices.ContainsFunc(ranges, func(prefix netip.Prefix) bool { return prefix.Contains(addr) })
}
