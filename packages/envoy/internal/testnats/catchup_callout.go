//go:build unix

package testnats

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/sjawhar/envoy/internal/contracts"

	"github.com/sjawhar/envoy/natscred"
)

// catchupCalloutQueue is the queue group of the callout's responders, one on each member, so the
// members' requests are answered once.
const catchupCalloutQueue = "catchup-callout"

// catchupServiceAccount is the subject of the rig's token: catch-up's ServiceAccount, as a
// projected Kubernetes token names it.
const catchupServiceAccount = "system:serviceaccount:envoy:catchup"

// CatchupAnswerMode selects a catch-up cluster's issued-user policy (CatchupCallout.SetAnswerMode).
// SetSendingMode can override the policy for sending-user admissions.
type CatchupAnswerMode int32

const (
	// AnswerCapped admits the user until the earlier of the token's expiry and the request's iat
	// plus AnswerLife, or contracts.CatchupSendingLife while AnswerLife is 0.
	AnswerCapped CatchupAnswerMode = iota
	// AnswerNoExpiry admits the user with no expiry.
	AnswerNoExpiry
	// AnswerLongExpiry admits the user until the request's iat plus AnswerLife plus one minute.
	AnswerLongExpiry
	// AnswerSilent answers no request, of any user.
	AnswerSilent
	// AnswerRefused refuses every dial as the answering user.
	AnswerRefused
	// AnswerStoreOnlyCapped, selected with SetAnswerMode, gives answer users token expiry and
	// storage users the short sending lifetime, or AnswerLife if unset, with unchanged grants.
	AnswerStoreOnlyCapped
)

// CatchupCalloutRequest is one authorization request a catch-up cluster's callout read.
type CatchupCalloutRequest struct {
	Connection        string
	Expires           time.Time
	User, Name, Token string
	IssuedAt          time.Time
	Admitted          bool
	AuthorizationJWT  string
	IssuedUserJWT     string
}

// CatchupCallout is the auth callout of a catch-up cluster (CatchupClusterConfig.Callout), which
// the test process runs as the callout's service user. It admits a CONNECT as
// natscred.CatchupStoreUser or natscred.CatchupAnswerUser whose password is the cluster's token
// (CatchupCluster.TokenFile), placing the user in CatchupStoreAccount with its kind's grant
// (CatchupKindGrant), a storage user's replaced by the one SetStoreGrant gave where a test gave one,
// and refuses every other request: every other user of the cluster is static and never reaches it.
// A storage user expires with the token unless AnswerStoreOnlyCapped caps it, an answering user
// as its mode says.
type CatchupCallout struct {
	// AnswerLife is the most an answering user lives from its request's iat (AnswerCapped,
	// AnswerLongExpiry): zero uses contracts.CatchupSendingLife.
	AnswerLife time.Duration

	mode           atomic.Int32
	mu             sync.Mutex
	storeGrant     *Grant
	requests       []CatchupCalloutRequest
	sendingMode    atomic.Int32
	sendingModeSet atomic.Bool
	sendingLife    atomic.Int64
	watchers       []chan CatchupCalloutRequest
}

// SetAnswerMode selects the policy for later CONNECTs, including storage expiry under
// AnswerStoreOnlyCapped; it changes no user that was already admitted.
func (c *CatchupCallout) SetAnswerMode(mode CatchupAnswerMode) { c.mode.Store(int32(mode)) }

// SetStoreGrant is the grant of each later storage user in place of CatchupKindGrant's: a test's
// change of Cipher's grant.
func (c *CatchupCallout) SetStoreGrant(grant Grant) {
	c.mu.Lock()
	c.storeGrant = clonedGrant(grant)
	c.mu.Unlock()
}

func clonedGrant(grant Grant) *Grant {
	grant.Publish.Allow = slices.Clone(grant.Publish.Allow)
	grant.Publish.Deny = slices.Clone(grant.Publish.Deny)
	grant.Subscribe.Allow = slices.Clone(grant.Subscribe.Allow)
	grant.Subscribe.Deny = slices.Clone(grant.Subscribe.Deny)
	return &grant
}

// catchupKindGrants are the grants of catch-up's two kinds that UseCatchupKindGrants gave.
var catchupKindGrants struct {
	sync.Mutex
	store, answer *Grant
}

// UseCatchupKindGrants gives catch-up's two kinds their grants from now on (CatchupKindGrant):
// store, natsgrant.CatchupStore(), and answer, natsgrant.CatchupAnswer(CatchupIdentity), Cipher's
// own grants, which testnats cannot import, since natsgrant imports the bus, whose own tests import
// testnats. A test hands them in before a catch-up kind dials; they hold for every cluster of the
// process.
func UseCatchupKindGrants(store, answer Grant) {
	catchupKindGrants.Lock()
	defer catchupKindGrants.Unlock()
	catchupKindGrants.store, catchupKindGrants.answer = clonedGrant(store), clonedGrant(answer)
}

// SetSendingMode changes only envoy-catchup-send dials, leaving the endpoint client's admission
// available while a lease test refuses replacements.
func (c *CatchupCallout) SetSendingMode(mode CatchupAnswerMode) {
	c.sendingMode.Store(int32(mode))
	c.sendingModeSet.Store(true)
}

// SetSendingLife sets the short sending lifetime, also used for storage users under
// AnswerStoreOnlyCapped; it leaves endpoint clients' lifetime unchanged.
func (c *CatchupCallout) SetSendingLife(life time.Duration) {
	c.sendingLife.Store(int64(life))
}

// Requests are the authorization requests the callout read, in the order it read them.
func (c *CatchupCallout) Requests() []CatchupCalloutRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.requests)
}

// Watch takes each request the callout reads from now on, for a test that holds a channel quiet
// (testwait.Quiet); a request it has no room for is dropped from it, though Requests keeps it.
func (c *CatchupCallout) Watch() <-chan CatchupCalloutRequest {
	watcher := make(chan CatchupCalloutRequest, 1024)
	c.mu.Lock()
	c.watchers = append(c.watchers, watcher)
	c.mu.Unlock()
	return watcher
}

func (c *CatchupCallout) record(request CatchupCalloutRequest) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests = append(c.requests, request)
	for _, watcher := range c.watchers {
		select {
		case watcher <- request:
		default:
		}
	}
}

// answerExpiry is when an answering user admitted under mode expires, from its request's iat and
// tokenExpiry, the expiry of the token it presented; zero is none.
func (c *CatchupCallout) answerExpiry(mode CatchupAnswerMode, iat, tokenExpiry time.Time) time.Time {
	return c.expiry(mode, iat, tokenExpiry, c.AnswerLife)
}

func (c *CatchupCallout) expiry(mode CatchupAnswerMode, iat, tokenExpiry time.Time, life time.Duration) time.Time {
	if life == 0 {
		life = contracts.CatchupSendingLife
	}
	switch mode {
	case AnswerNoExpiry:
		return time.Time{}
	case AnswerLongExpiry:
		return iat.Add(life + time.Minute)
	case AnswerStoreOnlyCapped:
		return tokenExpiry
	}
	if capped := iat.Add(life); capped.Before(tokenExpiry) {
		return capped
	}
	return tokenExpiry
}

// CatchupKindGrant is the grant a callout gives a CONNECT as one of catch-up's kinds, by its user:
// the storage grant UseCatchupKindGrants gave to natscred.CatchupStoreUser and the answering grant
// to natscred.CatchupAnswerUser; false for any other user, and for a kind while no grant has been
// given, since a user claim with no allow list is allowed every subject.
func CatchupKindGrant(user string) (Grant, bool) {
	catchupKindGrants.Lock()
	defer catchupKindGrants.Unlock()
	var given *Grant
	switch user {
	case natscred.CatchupStoreUser:
		given = catchupKindGrants.store
	case natscred.CatchupAnswerUser:
		given = catchupKindGrants.answer
	}
	if given == nil {
		return Grant{}, false
	}
	return *clonedGrant(*given), true
}

// serve answers the members' authorization requests until the test ends: a connection on each
// member as the callout's service user, in one queue group, so each member's requests are taken by
// its own responder, and by another's while its own reconnects.
func (c *CatchupCallout) serve(t testing.TB, cluster *CatchupCluster) {
	t.Helper()
	issuer, err := nkeys.FromSeed([]byte(cluster.keys.IssuerSeed))
	if err != nil {
		t.Fatalf("read the catch-up callout's issuer: %v", err)
	}
	xkey, err := nkeys.FromCurveSeed([]byte(cluster.keys.XKeySeed))
	if err != nil {
		t.Fatalf("read the catch-up callout's curve key: %v", err)
	}
	reconnect := func(o *natsgo.Options) error {
		o.AllowReconnect, o.MaxReconnect = true, -1
		return nil
	}
	for i, url := range cluster.URLs() {
		conn, err := AwaitConnectSeed(t, url, cluster.keys.ServiceSeed, reconnect, natsgo.Name("catchup-callout"))
		if err != nil {
			t.Fatalf("connect the catch-up callout to member %s: %v", cluster.Name(i), err)
		}
		t.Cleanup(conn.Close)
		if _, err := conn.QueueSubscribe("$SYS.REQ.USER.AUTH", catchupCalloutQueue, func(msg *natsgo.Msg) {
			c.answer(msg, cluster, issuer, xkey)
		}); err != nil {
			t.Fatalf("subscribe the catch-up callout on member %s: %v", cluster.Name(i), err)
		}
		if err := conn.FlushWithContext(Context(t)); err != nil {
			t.Fatalf("flush the catch-up callout's subscription on member %s: %v", cluster.Name(i), err)
		}
	}
}

// answer answers msg, one authorization request, as the callout's mode says, sealed to the
// member's curve key when the member sent one.
func (c *CatchupCallout) answer(msg *natsgo.Msg, cluster *CatchupCluster, issuer, xkey nkeys.KeyPair) {
	serverXKey := msg.Header.Get("Nats-Server-Xkey")
	data := msg.Data
	if serverXKey != "" {
		opened, err := xkey.Open(data, serverXKey)
		if err != nil {
			return
		}
		data = opened
	}
	claims, err := jwt.DecodeAuthorizationRequestClaims(string(data))
	if err != nil {
		return
	}
	request := CatchupCalloutRequest{
		User:             claims.ConnectOptions.Username,
		Name:             claims.ConnectOptions.Name,
		Token:            claims.ConnectOptions.Password,
		IssuedAt:         time.Unix(claims.IssuedAt, 0),
		Connection:       strings.TrimPrefix(strings.SplitN(claims.ConnectOptions.Name, " ", 2)[0], "envoy-catchup-send-"),
		AuthorizationJWT: string(data),
	}
	mode := CatchupAnswerMode(c.mode.Load())
	if c.sendingModeSet.Load() && strings.HasPrefix(request.Name, "envoy-catchup-send") {
		mode = CatchupAnswerMode(c.sendingMode.Load())
	}
	sending := strings.HasPrefix(request.Name, "envoy-catchup-send")
	if mode == AnswerSilent {
		c.record(request)
		return
	}
	token, tokenExpiry := cluster.token()
	grant, kind := CatchupKindGrant(request.User)
	var (
		expires time.Time
		refusal string
	)
	switch {
	case request.Token != token || !time.Now().Before(tokenExpiry):
		refusal = "the password is not the catch-up cluster's live token"
	case !kind:
		refusal = "the user is no kind of catch-up's"
	case request.User == natscred.CatchupAnswerUser && mode == AnswerRefused:
		refusal = "the catch-up callout refuses every answering dial"
	case request.User == natscred.CatchupAnswerUser && sending && c.sendingLife.Load() > 0:
		expires = c.expiry(mode, request.IssuedAt, tokenExpiry, time.Duration(c.sendingLife.Load()))
	case request.User == natscred.CatchupAnswerUser:
		expires = c.answerExpiry(mode, request.IssuedAt, tokenExpiry)
	default:
		expires = tokenExpiry
		if mode == AnswerStoreOnlyCapped {
			life := time.Duration(c.sendingLife.Load())
			if life == 0 {
				life = c.AnswerLife
			}
			expires = c.expiry(AnswerCapped, request.IssuedAt, tokenExpiry, life)
		}
		c.mu.Lock()
		if c.storeGrant != nil {
			grant = *c.storeGrant
		}
		c.mu.Unlock()
	}
	request.Admitted = refusal == ""
	request.Expires = expires
	response := jwt.NewAuthorizationResponseClaims(claims.UserNkey)
	response.Audience = claims.Server.ID
	if request.Admitted {
		user := jwt.NewUserClaims(claims.UserNkey)
		// In configuration mode the account a user's audience names is the account it joins.
		user.Audience = CatchupStoreAccount
		user.Name = request.User
		if !expires.IsZero() {
			user.Expires = expires.Unix()
		}
		user.Pub.Allow.Add(grant.Publish.Allow...)
		user.Pub.Deny.Add(grant.Publish.Deny...)
		user.Sub.Allow.Add(grant.Subscribe.Allow...)
		user.Sub.Deny.Add(grant.Subscribe.Deny...)
		if response.Jwt, err = user.Encode(issuer); err != nil {
			c.record(request)
			return
		}
		request.IssuedUserJWT = response.Jwt
	} else {
		response.Error = refusal
	}
	c.record(request)
	encoded, err := response.Encode(issuer)
	if err != nil {
		return
	}
	out := []byte(encoded)
	if serverXKey != "" {
		if out, err = xkey.Seal(out, serverXKey); err != nil {
			return
		}
	}
	_ = msg.Respond(out)
}

// CatchupToken is a token in a projected ServiceAccount token's form, a JWT whose payload names
// catch-up's ServiceAccount and expires at expiry, which natscred reads as a token it presents; its
// signature is random, since the rig's callout compares the token whole.
func CatchupToken(t testing.TB, expiry time.Time) string {
	t.Helper()
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		t.Fatalf("make a catch-up token: %v", err)
	}
	header, err := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	if err != nil {
		t.Fatalf("make a catch-up token: %v", err)
	}
	payload, err := json.Marshal(map[string]any{"sub": catchupServiceAccount, "iat": time.Now().Unix(), "exp": expiry.Unix()})
	if err != nil {
		t.Fatalf("make a catch-up token: %v", err)
	}
	encode := base64.RawURLEncoding.EncodeToString
	return encode(header) + "." + encode(payload) + "." + encode(random)
}

// writeToken writes token to path in place of what it held, so a reader reads the old token or the
// new one, never a part of either.
func writeToken(t testing.TB, path, token string) {
	t.Helper()
	next := path + ".next"
	if err := os.WriteFile(next, []byte(token+"\n"), 0o600); err != nil {
		t.Fatalf("write the catch-up token: %v", err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatalf("write the catch-up token: %v", err)
	}
}

// RenewToken writes a fresh token, expiring TokenLife from now, into TokenFile in place of the
// token it held, as the kubelet rewrites a projected token; the callout admits only the new one
// from then on, and connections the old one admitted keep the users they have. A token names its
// expiry in whole seconds and a keeper moves a connection only to a token that expires later
// (natscred.ServiceAs), so RenewToken first waits until a token written now would not expire in
// the same second as the one it replaces, as a rewrite minutes later never does.
func (c *CatchupCluster) RenewToken(t testing.TB) {
	t.Helper()
	_, replaced := c.token()
	expiry := until(t, boundOf(t), "a token written now to expire in another second than the token it replaces", func() (time.Time, bool) {
		expiry := time.Now().Add(c.tokenLife)
		return expiry, expiry.Unix() != replaced.Unix()
	})
	c.WriteToken(t, CatchupToken(t, expiry), expiry)
}

// WriteToken writes token into TokenFile in place of the token it held, as RenewToken does, and
// has the callout admit it alone from then on until expiry, whatever token names: a test writes
// here a token whose expiry catch-up cannot read, or one that lapses sooner than TokenLife.
func (c *CatchupCluster) WriteToken(t testing.TB, token string, expiry time.Time) {
	t.Helper()
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()
	writeToken(t, c.tokenFile, token)
	c.liveToken, c.tokenExpiry = token, expiry
}

// token is the cluster's live token and when it expires.
func (c *CatchupCluster) token() (string, time.Time) {
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()
	return c.liveToken, c.tokenExpiry
}

// TokenFile is the path of the file that holds the cluster's live token, the projected token
// catch-up's program reads at each CONNECT (catchup.NATSTokenFileSetting).
func (c *CatchupCluster) TokenFile() string { return c.tokenFile }

// Callout is the cluster's auth callout, which a test switches between modes mid-test.
func (c *CatchupCluster) Callout() *CatchupCallout { return c.callout }

// ConnectCatchup is a connection to member's client URL as user, a catch-up kind's CONNECT user,
// with the cluster's live token as its password and opts after those, closed when the test ends.
// It waits for the member's answer as AwaitConnectSeed does, and fails the test on a refusal.
func (c *CatchupCluster) ConnectCatchup(t testing.TB, member int, user string, opts ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	token, _ := c.token()
	conn, err := AwaitConnectSeed(t, c.URLs()[member], "", append([]natsgo.Option{natsgo.UserInfo(user, token)}, opts...)...)
	if err != nil {
		t.Fatalf("connect to member %s as %s with the cluster's token: %v", c.Name(member), user, err)
	}
	t.Cleanup(conn.Close)
	return conn
}

// ReloadCallout reloads member with its configuration and one more static user that may do
// nothing: nats-server takes a change of the static users on a reload as a change of what its
// callout decides on, and closes every connection the callout admitted on that member
// (calloutInputsChanged, reloadAuthorization), as a hub reload that changes its users does, and
// each such client then dials again. It refuses a reload that changes the auth_callout block
// itself, so the extra user is no auth user of the callout's.
func (c *CatchupCluster) ReloadCallout(t testing.TB, member int) error {
	t.Helper()
	_, extra := User(t)
	return c.ReloadMember(t, member, c.authorization(t, c.config, extra))
}
