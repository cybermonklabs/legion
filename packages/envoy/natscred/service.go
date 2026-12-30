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

// CatchupStoreUser and CatchupAnswerUser are the two CONNECT users of the read service, which signs in
// with one token as both: its storage login holds the natsgrant.CatchupStore grant and its answering
// login the natsgrant.CatchupAnswer grant.
const (
	CatchupStoreUser  = "catchup-store"
	CatchupAnswerUser = "catchup-answer"
)

// CaptureReadUser selects an account's capture-read entry and its natsgrant.CaptureRead grant,
// separately from the default entry.
const CaptureReadUser = "capture-read"

// RoleServiceUser is the CONNECT user of the role service, whose one connection holds the
// natsgrant.RoleService grant.
const RoleServiceUser = "role-service"

// RoleStorageUser is the CONNECT user of the role service's storage identity. It selects an
// account's role-storage entry, so that one account can also hold the entry of the role service's
// other sign-in.
const RoleStorageUser = "role-storage"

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
// platform identity token: ServiceUser, StepDownUser, CaptureReadUser, RoleServiceUser,
// RoleStorageUser, AuditDrillUser, AuditDrillControlUser, CatchupStoreUser, CatchupAnswerUser,
// HoldCensusUser, or OperatorUserPrefix and one account word of lower-case letters, digits and '_'. Every other user is
// no service's, so the auth service reads no platform token beside it. Which entry a user asks for,
// and whether a step declares the store account an operator user names, is the auth service's to
// decide.
func IsServiceUser(user string) bool {
	switch user {
	case ServiceUser, StepDownUser, CaptureReadUser, RoleServiceUser, RoleStorageUser, AuditDrillUser,
		AuditDrillControlUser, CatchupStoreUser, CatchupAnswerUser, HoldCensusUser:
		return true
	}
	word, operator := strings.CutPrefix(user, OperatorUserPrefix)
	return operator && word != "" && !strings.ContainsFunc(word, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_'
	})
}

const ServiceRenewBefore = 10 * time.Minute

// ShortestCalloutLife is the shortest life that the hub's auth callout draws for a service's login with
// left to live: the longest that the callout keeps it, or the rest of its token, whichever is less. The
// callout draws evenly from here up to left, so that logins that began together need not end together.
// With less than two minutes left it draws nothing: a client that renews early would else sign in
// again and again at the end of a token that nobody renews.
func ShortestCalloutLife(left time.Duration) time.Duration {
	if left < 2*time.Minute {
		return left
	}
	return left * 7 / 10
}

const servicePoll = time.Second

const serviceProbeCutoff = 30 * time.Second

type TokenReader interface {
	Read() (string, error)
}

func Service(reader TokenReader) (nats.Option, Keeper) {
	return serviceCredentialOf(reader, ServiceUser)
}

// CatchupStore is the connection credential of the read service's storage login.
func CatchupStore(reader TokenReader) (nats.Option, Keeper) {
	return serviceCredentialOf(reader, CatchupStoreUser)
}

// CatchupAnswer is the connection credential of the read service's answering login.
func CatchupAnswer(reader TokenReader) (nats.Option, Keeper) {
	return serviceCredentialOf(reader, CatchupAnswerUser)
}

func StepDown(reader TokenReader) (nats.Option, Keeper) {
	return serviceCredentialOf(reader, StepDownUser)
}

// RoleService is the connection credential of the role service.
func RoleService(reader TokenReader) (nats.Option, Keeper) {
	return serviceCredentialOf(reader, RoleServiceUser)
}

func RoleStorage(reader TokenReader) (nats.Option, Keeper) {
	return serviceCredentialOf(reader, RoleStorageUser)
}

func serviceCredentialOf(reader TokenReader, user string) (nats.Option, Keeper) {
	credential := &serviceCredential{user: user, reader: reader}
	return allOf(nats.UserInfoHandler(credential.userInfo), nats.IgnoreAuthErrorAbort()), credential
}

type serviceCredential struct {
	user   string
	reader TokenReader
	clock  clock.Clock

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

// Failed does nothing: each login reads the token again.
func (c *serviceCredential) Failed(error) {}

func (c *serviceCredential) Keep(ctx context.Context, nc *nats.Conn) {
	ctx, stop := untilClosed(ctx, nc)
	defer stop()
	for {
		presented := c.token()
		expiry, err := ExpiryOf(presented)
		wait := servicePoll
		if err == nil {
			wait = expiry.Add(-ServiceRenewBefore).Sub(c.clk().Now())
		}
		if !c.sleep(ctx, wait) || nc.IsClosed() {
			return
		}
		if err != nil || c.token() != presented {
			continue
		}
		admitted, live := c.admitLater(ctx, nc, presented, expiry)
		if !live {
			return
		}
		if admitted && nc.ForceReconnect() != nil {
			return
		}
		for c.token() == presented {
			if !c.sleep(ctx, servicePoll) || nc.IsClosed() {
				return
			}
		}
	}
}

func (c *serviceCredential) admitLater(ctx context.Context, nc *nats.Conn, presented string, expiry time.Time) (admitted, live bool) {
	cutoff := expiry.Add(-serviceProbeCutoff)
	for c.clk().Now().Before(cutoff) && c.token() == presented {
		if token, err := c.reader.Read(); err == nil {
			if later, err := ExpiryOf(token); err == nil && later.After(expiry) && probe(nc, c.user, token) == nil {
				return true, true
			}
		}
		if !c.sleep(ctx, servicePoll) || nc.IsClosed() {
			return false, false
		}
	}
	return false, true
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

func (c *serviceCredential) sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := c.clk().NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C():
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
