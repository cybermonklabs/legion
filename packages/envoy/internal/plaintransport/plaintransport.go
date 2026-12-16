// Package plaintransport holds the checks that keep what Envoy's first-party deployments write to
// plain TCP: the transport on which the bus's witness of a lost connection is prompt. Under TLS a
// close can lag a drop by close_notify's write deadline, 5 s (internal/bus, severableDialer). The
// infra generators' tests (envoy-infra's gcp and aws packages) and the deploy files' test
// (cmd/listener) each read their own output and hold it to these checks, and each shows its check
// failing on that output turned to TLS (ToTLS, TLSFlags), so a check that cannot fail is caught
// where it is used. The checks bound what first-party files and generators write; they ban no TLS
// a deployment supplies.
package plaintransport

import (
	"errors"
	"fmt"
	"strings"
)

// URLs is nil when every URL of list, one URL or a comma-separated NATS_URLS value, names the nats
// scheme, plain TCP, as nats.go reads the scheme. Only the scheme is read, so a Compose
// interpolation after it (${NATS_PORT:-4222}) is read as written. A URL naming tls, ws, wss or no
// scheme at all is refused by position and scheme: nats.go dials tls:// and wss:// over TLS
// (nats.go setupServerPool). An empty list has nothing to check and is refused too.
func URLs(list string) error {
	if strings.TrimSpace(list) == "" {
		return errors.New("no URL to check")
	}
	for i, raw := range strings.Split(list, ",") {
		scheme, _, found := strings.Cut(strings.TrimSpace(raw), "://")
		if !found {
			return fmt.Errorf("URL %d (%q) names no scheme, where every first-party URL names nats://", i, raw)
		}
		if !strings.EqualFold(scheme, "nats") {
			return fmt.Errorf("URL %d (%q) names %s://, where every first-party URL names nats:// (plain TCP)", i, raw, scheme)
		}
	}
	return nil
}

// ToTLS is list with each URL's scheme turned to tls://, what a generator or a file that named TLS
// would write.
func ToTLS(list string) string {
	urls := strings.Split(list, ",")
	for i, raw := range urls {
		if _, rest, found := strings.Cut(raw, "://"); found {
			urls[i] = "tls://" + rest
		}
	}
	return strings.Join(urls, ",")
}

// NoTLSFlags is nil when no argument of args is a nats-server TLS flag (--tls, --tlscert,
// --tlskey, --tlscacert, --tlsverify, with one dash or two, and with a value after = or not).
func NoTLSFlags(args []string) error {
	for i, arg := range args {
		if !strings.HasPrefix(arg, "-") {
			continue
		}
		name, _, _ := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if strings.HasPrefix(strings.ToLower(name), "tls") {
			return fmt.Errorf("argument %d (%q) asks nats-server for TLS", i, arg)
		}
	}
	return nil
}

// TLSFlags are the arguments a nats-server launched for TLS would carry, a new slice at each call.
func TLSFlags() []string {
	return []string{"--tls", "--tlscert=/etc/nats/tls/cert.pem", "--tlskey=/etc/nats/tls/key.pem"}
}
