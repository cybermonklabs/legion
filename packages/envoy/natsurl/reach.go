package natsurl

import (
	"errors"
	"net"
	"net/url"
	"strings"
)

// AllowRemoteEnvVar names the variable a run sets to "1" to reach a NATS server that is not this
// machine's, or any NATS through a SOCKS5 proxy (ENVOY_NATS_SOCKS5_PROXY). Every connect refuses one
// otherwise, whether or not it owns the stream: a process that reaches another machine's bus
// publishes into an event stream every agent consumes, and one that owns the stream reconfigures a
// resource several deployments read.
//
// Nothing infers the reach, because nothing can tell the deployed Dispatch from the same binary
// run out of a checkout: both read envoy.natsUrls from the user envoy.json
// (${XDG_CONFIG_HOME:-~/.config}/legion/envoy.json), which on an agent's machine names
// production. Each deployment states its reach instead
// (packages/envoy/deploy/compose/*.compose.yml, the production deployment's listener and Dispatch
// service definitions, and the on-prem fleet's Pulumi), and it must be set there BEFORE a binary that
// reads it runs on that deployment: without it, this one refuses the shared NATS its deployment
// names and exits. Setting it early costs nothing, because a binary built before the variable
// ignores it.
const AllowRemoteEnvVar = "ENVOY_ALLOW_REMOTE_NATS"

// ErrRemoteNATS is what a connect refuses a NATS server this machine does not run with.
var ErrRemoteNATS = errors.New("bus: refusing a NATS server that is not this machine's")

// LocalNATSURL reports whether raw names a server on this machine. It reads the URL and never
// resolves it: a lookup would reach the network the refusal is about, and a name that resolves to
// a loopback address on one machine resolves to a shared server on another - the devbox's own
// envoy-nats is exactly such a name. A URL it cannot read names no server it can vouch for. It is
// LoopbackNATSServer's answer, so the two never read a URL differently.
func LocalNATSURL(raw string) bool {
	_, ok := LoopbackNATSServer(raw)
	return ok
}

// LoopbackNATSServer is LocalNATSURL's one reading of raw: the server raw names, its authority's
// host and port as the URL writes them (the host alone when it names no port), and whether that
// host is on this machine's loopback, read from the URL and never resolved. A URL with no scheme
// is read as nats://. For a URL it does not vouch for it answers "", so a caller that names the
// server it checked names nothing of a rejected URL: no user info, path, query or fragment, and
// no host, which a rejected URL can hold credential text in.
//
// raw is one server URL. nats.Connect(string) splits its argument on ",", while this reads a ","
// before the last "@" as part of the user info: a URL that writes a remote server, a "," and then
// a user info before a loopback server is that loopback server here and two servers there. So a
// caller that hands raw to nats.Connect(string) refuses a "," in it first.
func LoopbackNATSServer(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if !strings.Contains(trimmed, "://") {
		trimmed = "nats://" + trimmed
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", false
	}
	// A host name is case-insensitive and its root dot is not part of the name.
	host := strings.TrimSuffix(parsed.Hostname(), ".")
	if ip := net.ParseIP(host); strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback()) {
		return parsed.Host, true
	}
	return "", false
}
