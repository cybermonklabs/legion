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

// ShortestCalloutLife is the shortest login the hub's auth callout gives a service whose token has
// left to live, left being at most LoginLife: seven tenths of left, or all of left when less than two
// minutes are left. A hub that draws the length of each login draws evenly from here up to left, so
// that logins that began together need not end together, and it draws nothing in a token's last two
// minutes, where a client that renews early would sign in again and again. A service's keeper counts
// each login's end from here, so it logs in again before the shortest login ends whether or not the
// hub draws. A callout that draws takes its shortest draw from this function, so the two agree.
func ShortestCalloutLife(left time.Duration) time.Duration {
	if left < 2*time.Minute {
		return left
	}
	return left * 7 / 10
}

// ServiceLoginRenewBefore is how long before the shortest login the hub can give ends
// (ShortestCalloutLife) a service's keeper starts to log in again, on the same token or a later one:
// the hub ends each login at most LoginLife after it began however long the token lives, and NATS
// renews no login on a live connection. From then the keeper probes once a second until the hub
// admits a token or the connection logs in again.
const ServiceLoginRenewBefore = 2 * time.Minute

const servicePoll = time.Second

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
	// life and renewBefore stand in for LoginLife and ServiceLoginRenewBefore when set.
	life, renewBefore time.Duration

	mu sync.Mutex
	// presented holds each token the credential presented that has not expired, by token. One
	// credential can serve several connections, each of which presents the token the reader holds
	// when it logs in. last is the last token presented, whether or not it reads as one.
	presented map[string]presentation
	last      string
}

type presentation struct {
	first, last, expiry time.Time
}

func (c *serviceCredential) userInfo() (string, string) {
	token, err := c.reader.Read()
	if err != nil {
		token = ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clk().Now()
	c.last = token
	for each, held := range c.presented {
		if !held.expiry.After(now) {
			delete(c.presented, each)
		}
	}
	if expiry, err := expiryOf(token); err == nil && expiry.After(now) {
		held, seen := c.presented[token]
		if !seen {
			held = presentation{first: now, expiry: expiry}
		}
		held.last = now
		if c.presented == nil {
			c.presented = map[string]presentation{}
		}
		c.presented[token] = held
	}
	return c.user, token
}

// presentedFor is the token a connection that read itself connected at loggedIn logged in with, as
// far as the credential can tell: of the tokens presented by loggedIn, and again after since, the
// keeper's login before this one, the one that expires first among those that had not expired at
// loggedIn; or the last token presented when none had. One credential can serve several
// connections, each of which presents the token the reader holds when it logs in, and nats.go
// names no connection to the handler that reads it, so another connection may have presented the
// one chosen, even one that expires within seconds. A keeper then logs in again earlier than its
// own token needs, never later, since admitLater probes until the hub admits a later token. A
// first login passes no since.
func (c *serviceCredential) presentedFor(since, loggedIn time.Time) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	chosen, earliest := "", time.Time{}
	for token, held := range c.presented {
		if held.first.After(loggedIn) || !held.last.After(since) || !held.expiry.After(loggedIn) {
			continue
		}
		if chosen == "" || held.expiry.Before(earliest) {
			chosen, earliest = token, held.expiry
		}
	}
	if chosen == "" {
		return c.last
	}
	return chosen
}

func (c *serviceCredential) clk() clock.Clock {
	return cmp.Or[clock.Clock](c.clock, clock.Real())
}

// loginEnd is the soonest the hub ends a login made at loggedIn on a token that expires at expiry:
// ShortestCalloutLife of LoginLife, or of the rest of the token when that is less. The hub counts
// the login from its own request, which comes before the connection reads itself connected.
func (c *serviceCredential) loginEnd(loggedIn, expiry time.Time) time.Time {
	return loggedIn.Add(ShortestCalloutLife(min(cmp.Or(c.life, LoginLife), expiry.Sub(loggedIn))))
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
	// The first login's token was presented before Keep began; each later one's, after the login
	// before it.
	loggedIn, since := c.clk().Now(), time.Time{}
	mine := c.presentedFor(since, loggedIn)
	login := func() {
		since, loggedIn = loggedIn, c.clk().Now()
		mine = c.presentedFor(since, loggedIn)
	}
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
			login()
			continue
		case err != nil:
			mine = c.presentedFor(since, c.clk().Now())
			continue
		}
		relogged, live = c.admitLater(ctx, nc, connected, loggedIn, expiry)
		if !live {
			return
		}
		if !relogged && (nc.ForceReconnect() != nil || !awaitLogin(ctx, connected)) {
			return
		}
		login()
	}
}

// admitLater probes the token the reader holds, once a second, until the hub admits one that lets
// nc log in for longer than the login made at loggedIn on a token that expires at expiry, or nc logs
// in again by itself (relogged). A later token always does. The same token does while the login
// ends before the token and the token is not yet due for renewal itself (ServiceRenewBefore): a
// login on a token with less left than that would end sooner each time, so the keeper waits for a
// later token then. A reconnect that came while the probe ran answers relogged, so the keeper does
// not cut the login it just made. It probes past the end of the login it counted: that login may be
// another connection's (presentedFor), or the hub may have drawn a longer one, and a reconnect then
// costs less than the hub's cut. While nc is not connected, or drains, it probes nothing and waits
// for the login nats.go makes by itself, or for nc to close, so it adds no login to nats.go's own
// tries. It reads the status again after an admitted probe, so a drain that began during the probe
// is not cut; one that begins between that read and the reconnect still is.
func (c *serviceCredential) admitLater(ctx context.Context, nc *nats.Conn, connected <-chan nats.Status,
	loggedIn, expiry time.Time) (relogged, live bool) {
	ends := c.loginEnd(loggedIn, expiry)
	usable := func() bool { return nc.Status() == nats.CONNECTED }
	for {
		if !usable() {
			live := awaitLogin(ctx, connected)
			return live, live
		}
		again := ends.Before(expiry) && c.clk().Now().Before(expiry.Add(-ServiceRenewBefore))
		if token, err := c.reader.Read(); err == nil {
			if offered, err := expiryOf(token); err == nil && (offered.After(expiry) || again && offered.Equal(expiry)) &&
				usable() && probe(nc, c.user, token) == nil {
				select {
				case <-connected:
					return true, ctx.Err() == nil
				default:
				}
				if !usable() {
					live := awaitLogin(ctx, connected)
					return live, live
				}
				return false, ctx.Err() == nil
			}
		}
		relogged, live := c.await(ctx, connected, servicePoll)
		if !live || nc.IsClosed() {
			return false, false
		}
		if relogged {
			return true, true
		}
	}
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
