package natscred

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/natsconn"
)

const ServiceUser = "service"

const StepDownUser = "stepdown"

// CaptureReadUser selects an account's capture-read entry and its natsgrant.CaptureRead grant,
// separately from the default entry.
const CaptureReadUser = "capture-read"

// AuditDrillUser and AuditDrillControlUser select an account's audit-drill and audit-drill-control
// entries, so one account can hold both beside its default entry.
const (
	AuditDrillUser        = "audit-drill"
	AuditDrillControlUser = "audit-drill-control"
)

const ClickHouseUser = "clickhouse"

// HoldCensusUser is the CONNECT user of the writer hold's census reader, which the auth service
// admits only while the hold row reads held, in the system account.
const HoldCensusUser = "hold-census"

// OperatorUserPrefix begins the CONNECT user of the held operator's user in each store account
// of the account layout, operator-<account word>, which the auth service admits only while the
// hold row reads held, in that account.
const OperatorUserPrefix = "operator-"

// IsServiceUser reports whether user is a CONNECT user that a service presents beside its
// platform identity token: ServiceUser, StepDownUser, CaptureReadUser, AuditDrillUser,
// AuditDrillControlUser, HoldCensusUser, or OperatorUserPrefix and one account word of lower-case
// letters, digits and '_'. Every other user is no service's, so the auth service reads no platform
// token beside it. Which entry a user asks for, and whether a step declares the store account an
// operator user names, is the auth service's to decide.
func IsServiceUser(user string) bool {
	switch user {
	case ServiceUser, StepDownUser, CaptureReadUser, AuditDrillUser, AuditDrillControlUser, HoldCensusUser:
		return true
	}
	word, operator := strings.CutPrefix(user, OperatorUserPrefix)
	return operator && word != "" && !strings.ContainsFunc(word, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_'
	})
}

// ServiceRenewBefore is how long before its token expires a service's keeper starts to log in again
// on a later token.
const ServiceRenewBefore = 10 * time.Minute

// LoginLife is the longest the hub's auth callout keeps a user it admits, whatever its credential
// allows; natsgrant.CalloutUserLife is this. nats-server closes a connection when its user ends.
const LoginLife = 900 * time.Second

// ServiceLoginRenewBefore is how long before the hub ends a login a service's keeper starts to log
// in again, on the same token or a later one: the hub ends each login at most LoginLife after it
// began however long the token lives, and NATS renews no login on a live connection. It leaves the
// keeper 90 seconds of probes, one a second, before serviceProbeCutoff.
const ServiceLoginRenewBefore = 2 * time.Minute

const servicePoll = time.Second

const serviceProbeCutoff = 30 * time.Second

type TokenReader interface {
	Read() (string, error)
}

func Service(reader TokenReader) (nats.Option, Keeper) {
	return serviceCredentialOf(reader, ServiceUser)
}

func StepDown(reader TokenReader) (nats.Option, Keeper) {
	return serviceCredentialOf(reader, StepDownUser)
}

func serviceCredentialOf(reader TokenReader, user string) (nats.Option, Keeper) {
	credential := &serviceCredential{user: user, reader: reader}
	return allOf(nats.UserInfoHandler(credential.userInfo), nats.IgnoreAuthErrorAbort()), credential
}

type serviceCredential struct {
	user   string
	reader TokenReader
	clock  clock.Clock
	// life, renewBefore and cutoff stand in for LoginLife, ServiceLoginRenewBefore and
	// serviceProbeCutoff when set.
	life, renewBefore, cutoff time.Duration

	mu        sync.Mutex
	presented string
}

func (c *serviceCredential) userInfo() (string, string) {
	token, err := c.reader.Read()
	if err != nil {
		token = ""
	}
	c.mu.Lock()
	c.presented = token
	c.mu.Unlock()
	return c.user, token
}

func (c *serviceCredential) token() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.presented
}

func (c *serviceCredential) clk() clock.Clock {
	return cmp.Or[clock.Clock](c.clock, clock.Real())
}

// loginEnd is the latest the hub ends a login made at loggedIn on a token that expires at expiry:
// LoginLife after it began, or the token's expiry when that is sooner. The hub counts the login from
// its own request, which comes before the connection reads itself connected.
func (c *serviceCredential) loginEnd(loggedIn, expiry time.Time) time.Time {
	return loggedIn.Add(min(cmp.Or(c.life, LoginLife), expiry.Sub(loggedIn)))
}

// renewal is when the keeper of a login made at loggedIn on a token that expires at expiry starts to
// log in again: ServiceLoginRenewBefore before the login ends, or ServiceRenewBefore before the
// token expires, whichever is first.
func (c *serviceCredential) renewal(loggedIn, expiry time.Time) time.Time {
	token, login := expiry.Add(-ServiceRenewBefore), c.loginEnd(loggedIn, expiry).Add(-cmp.Or(c.renewBefore, ServiceLoginRenewBefore))
	if login.Before(token) {
		return login
	}
	return token
}

// Failed does nothing: each login reads the token again.
func (c *serviceCredential) Failed(error) {}

// Keep logs nc in again before the hub ends its login: at the renewal of the token nc last logged
// in with, it probes the token the reader holds, and moves nc onto it with a reconnect once the hub
// admits the probe. It counts each login from the moment nc reads itself connected, so a reconnect
// nats.go makes by itself starts the count again.
func (c *serviceCredential) Keep(ctx context.Context, nc *nats.Conn) {
	ctx, stop := untilClosed(ctx, nc)
	defer stop()
	connected := nc.StatusChanged(nats.CONNECTED)
	defer nc.RemoveStatusListener(connected)
	loggedIn, mine := c.clk().Now(), c.token()
	for {
		expiry, err := expiryOf(mine)
		wait := servicePoll
		if err == nil {
			wait = c.renewal(loggedIn, expiry).Sub(c.clk().Now())
		}
		relogged, live := c.await(ctx, connected, wait)
		switch {
		case !live || nc.IsClosed():
			return
		case relogged:
			loggedIn, mine = c.clk().Now(), c.token()
			continue
		case err != nil:
			mine = c.token()
			continue
		}
		admitted, relogged, live := c.admitLater(ctx, nc, connected, loggedIn, expiry)
		if !live {
			return
		}
		if !relogged {
			if admitted && nc.ForceReconnect() != nil {
				return
			}
			if !awaitLogin(ctx, connected) {
				return
			}
		}
		loggedIn, mine = c.clk().Now(), c.token()
	}
}

// admitLater probes the token the reader holds, once a second, until the hub admits one that lets
// nc log in for longer than the login made at loggedIn on a token that expires at expiry, nc logs in
// again by itself (relogged), or serviceProbeCutoff before that login ends. A later token always
// does; the same token does while the login ends before the token and the token is not due for
// renewal itself.
func (c *serviceCredential) admitLater(ctx context.Context, nc *nats.Conn, connected <-chan nats.Status,
	loggedIn, expiry time.Time) (admitted, relogged, live bool) {
	ends := c.loginEnd(loggedIn, expiry)
	cutoff := ends.Add(-cmp.Or(c.cutoff, serviceProbeCutoff))
	for now := c.clk().Now(); now.Before(cutoff); now = c.clk().Now() {
		again := ends.Before(expiry) && now.Before(expiry.Add(-ServiceRenewBefore))
		if token, err := c.reader.Read(); err == nil {
			if offered, err := expiryOf(token); err == nil && (offered.After(expiry) || again && offered.Equal(expiry)) &&
				probe(nc, c.user, token) == nil {
				return true, false, true
			}
		}
		relogged, live := c.await(ctx, connected, servicePoll)
		if !live || nc.IsClosed() {
			return false, false, false
		}
		if relogged {
			return false, true, true
		}
	}
	return false, false, true
}

func probe(nc *nats.Conn, user, token string) error {
	from := &nc.Opts
	opts := nats.GetDefaultOptions()
	opts.Url, opts.Servers, opts.NoRandomize, opts.IgnoreDiscoveredServers = from.Url, from.Servers, from.NoRandomize, from.IgnoreDiscoveredServers
	opts.InProcessServer = from.InProcessServer
	opts.Name = strings.TrimSpace(from.Name + " probe")
	opts.Secure, opts.TLSConfig, opts.TLSHandshakeFirst = from.Secure, from.TLSConfig, from.TLSHandshakeFirst
	opts.TLSCertCB, opts.RootCAsCB = from.TLSCertCB, from.RootCAsCB
	opts.Timeout, opts.Dialer, opts.CustomDialer, opts.SkipHostLookup = from.Timeout, from.Dialer, from.CustomDialer, from.SkipHostLookup
	opts.ProxyPath, opts.Compression = from.ProxyPath, from.Compression
	opts.WebSocketConnectionHeaders, opts.WebSocketConnectionHeadersHandler = from.WebSocketConnectionHeaders, from.WebSocketConnectionHeadersHandler
	opts.User, opts.Password = user, token
	opts.AllowReconnect = false
	conn, err := natsconn.Connect("", func(o *nats.Options) error {
		*o = opts
		return nil
	})
	if err != nil {
		return err
	}
	conn.Close()
	return nil
}

// await waits d and answers early, relogged, once nc reads itself connected again, or with live
// false once ctx ends. A reconnect that came before the wait answers it at once.
func (c *serviceCredential) await(ctx context.Context, connected <-chan nats.Status, d time.Duration) (relogged, live bool) {
	select {
	case <-connected:
		return true, true
	default:
	}
	if d <= 0 {
		return false, ctx.Err() == nil
	}
	timer := c.clk().NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false, false
	case <-connected:
		return true, true
	case <-timer.C():
		return false, true
	}
}

// awaitLogin waits until nc reads itself connected again, and answers false once ctx ends first.
func awaitLogin(ctx context.Context, connected <-chan nats.Status) bool {
	select {
	case <-ctx.Done():
		return false
	case <-connected:
		return true
	}
}

func ServiceFile(path, setting string) TokenReader {
	return serviceFile{path: path, setting: setting}
}

type serviceFile struct {
	path, setting string
}

func (f serviceFile) Read() (string, error) {
	contents, err := os.ReadFile(f.path)
	if err != nil {
		return "", fmt.Errorf("natscred: %s names a service token file that could not be read: %w", f.setting, redact.File(err))
	}
	token := strings.TrimSpace(string(contents))
	if token == "" {
		return "", fmt.Errorf("natscred: the service token file %s, which %s names, is empty", f.path, f.setting)
	}
	return token, nil
}

const googleReadTimeout = 10 * time.Second

func ServiceGoogle(audience, setting string) TokenReader {
	return serviceGoogle{audience: audience, setting: setting}
}

type serviceGoogle struct {
	audience, setting string
}

func (g serviceGoogle) Read() (string, error) {
	return ReadServiceGoogle(context.Background(), g.audience, g.setting)
}

// ReadServiceGoogle reads this machine's Google service identity token within ctx.
func ReadServiceGoogle(ctx context.Context, audience, setting string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, googleReadTimeout)
	defer cancel()
	token, err := googleidentity.Token(ctx, audience)
	if err != nil {
		g := serviceGoogle{audience: audience, setting: setting}
		return "", fmt.Errorf("natscred: read %s: %w", g.describe(), err)
	}
	return token, nil
}

func (g serviceGoogle) describe() string {
	audience := "the audience " + g.setting + " names"
	if redact.Clean(g.audience) {
		audience = g.audience + " (" + g.setting + ")"
	}
	return "this machine's Google identity token for " + audience + " (" + googleidentity.MetadataHostVar + " names the metadata server)"
}
