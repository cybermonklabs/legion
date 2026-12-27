package natsversion

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

const FixedReleases = "v2.11.12, v2.12.4, or v2.14.0 and later"

func Refusal(serverVersion string) error {
	major, minor, patch, prerelease, ok := Parse(serverVersion)
	if !ok {
		return &RefusedRelease{Release: serverVersion, text: fmt.Sprintf("the NATS server reports version %q, which cannot be read; Envoy needs nats-server %s, whose scan of a consumer's stored messages reads every filter", serverVersion, FixedReleases)}
	}
	if fixed(major, minor, patch, prerelease) {
		return nil
	}
	return &RefusedRelease{Release: serverVersion, text: fmt.Sprintf("the NATS server is nats-server %s, which is not a release whose scan of a consumer's stored messages reads every filter: from v2.10.26, and in 2.11 before v2.11.12 and 2.12 before v2.12.4, a consumer filtering on a wildcard and a literal at the same token can skip a message; Envoy needs nats-server %s", serverVersion, FixedReleases)}
}

// RefusedRelease is the error Refusal answers for a server it refuses, so a caller that names the
// release apart from the text can read it (errors.As): the Envoy listener's start logs it beside
// FixedReleases at each try while it waits for a server it takes.
type RefusedRelease struct {
	Release string
	text    string
}

func (r *RefusedRelease) Error() string { return r.text }

func fixed(major, minor, patch int, prerelease bool) bool {
	if major != 2 {
		return major > 2
	}
	at := func(first int) bool { return patch > first || (patch == first && !prerelease) }
	switch minor {
	case 11:
		return at(12)
	case 12:
		return at(4)
	case 13:
		return true
	case 14:
		return at(0)
	default:
		return minor > 14
	}
}

func Parse(version string) (major, minor, patch int, prerelease, ok bool) {
	release, build, hasBuild := strings.Cut(strings.TrimPrefix(version, "v"), "+")
	core, pre, prerelease := strings.Cut(release, "-")
	if (prerelease && !identifiers(pre)) || (hasBuild && !identifiers(build)) {
		return 0, 0, 0, false, false
	}
	majorText, rest, _ := strings.Cut(core, ".")
	minorText, patchText, _ := strings.Cut(rest, ".")
	major, majorOK := component(majorText)
	minor, minorOK := component(minorText)
	patch, patchOK := component(patchText)
	if !majorOK || !minorOK || !patchOK {
		return 0, 0, 0, false, false
	}
	return major, minor, patch, prerelease, true
}

func component(text string) (int, bool) {
	if text == "" || (len(text) > 1 && text[0] == '0') {
		return 0, false
	}
	number := 0
	for i := range len(text) {
		digit := int(text[i]) - '0'
		if digit < 0 || digit > 9 || number > (math.MaxInt-digit)/10 {
			return 0, false
		}
		number = number*10 + digit
	}
	return number, true
}

func identifiers(text string) bool {
	for {
		identifier, rest, more := strings.Cut(text, ".")
		if identifier == "" || strings.ContainsFunc(identifier, func(r rune) bool {
			return r != '-' && (r < '0' || r > '9') && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z')
		}) {
			return false
		}
		if !more {
			return true
		}
		text = rest
	}
}

const VersionWait = time.Minute

const reconnectPoll = 20 * time.Millisecond

func ConnectedVersion(ctx context.Context, conn *nats.Conn) (string, error) {
	return connectedVersion(ctx, conn)
}

func ConnectedRefusal(ctx context.Context, conn *nats.Conn) error {
	return connectedRefusal(ctx, conn)
}

var ErrNotConnected = errors.New("the NATS connection is not connected")

type serverConn interface {
	ConnectedServerVersion() string
	IsClosed() bool
}

func connectedRefusal(ctx context.Context, conn serverConn) error {
	version, err := connectedVersion(ctx, conn)
	if err != nil {
		return fmt.Errorf("%w, so its server's version cannot be checked against nats-server %s", err, FixedReleases)
	}
	return Refusal(version)
}

func connectedVersion(ctx context.Context, conn serverConn) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, VersionWait)
	defer cancel()
	for {
		if version := conn.ConnectedServerVersion(); version != "" {
			return version, nil
		}
		if conn.IsClosed() {
			return "", fmt.Errorf("the NATS connection is closed and not connected (%w)", nats.ErrConnectionClosed)
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("%w: it reported no server version within the wait (%w)", ErrNotConnected, ctx.Err())
		case <-time.After(reconnectPoll):
		}
	}
}
