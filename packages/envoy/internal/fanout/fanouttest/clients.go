//go:build unix

package fanouttest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// ClientsUser is the user every credential of BROKER_NATS_SERVICES connects as; the rig's auth
// callout reads the entry it admits from the password.
const ClientsUser = "service"

// clientsCalloutQueue is the queue group of the callout's responders, one on each member, so each
// member's requests are answered once.
const clientsCalloutQueue = "clients-callout"

// OperatorEntry is the name under which a rig's callout admits the operator entry of
// BROKER_NATS_SERVICES, the name the broker's callout gives that entry.
const OperatorEntry = "operator/system:serviceaccount:envoy-operator:envoy-operator"

// SessionClientName is the name under which a rig's callout admits a client of session sid, the
// name the broker's callout gives a session's connection.
func SessionClientName(sid string) string { return "session/" + sid }

// sessionPasswordPrefix begins the password of a rig session token (Rig.ConnectSession): the prefix
// and the session's id.
const sessionPasswordPrefix = "rig-session-token/"

// ConnectSession is a connection to member's client URL as session sid's client, with opts after its
// own, closed when the test ends: user ClientsUser with a session token of the rig's, which the
// rig's auth callout admits into nativeaccounts.ClientsAccount under SessionClientName(sid), held to
// natsgrant.Session(sid), as Cipher's session decision admits a legacy session. Its subscriptions
// take the listener's relay frames and connection probes on bus.DeliverSubject(sid) and its
// publishes answer them.
func (r *Rig) ConnectSession(t testing.TB, member int, sid string, opts ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	r.clients.Do(func() { r.serveClientsCallout(t) })
	conn, err := testnats.AwaitConnectSeed(t, r.Servers[member].URL(), "", append([]natsgo.Option{natsgo.UserInfo(ClientsUser, sessionPasswordPrefix+sid), natsgo.Name(SessionClientName(sid))}, opts...)...)
	if err != nil {
		t.Fatalf("connect to member %s as session %s's client: %v", r.Name(member), sid, err)
	}
	t.Cleanup(conn.Close)
	return conn
}

// ConnectClients is a connection to member's client URL as the entry of BROKER_NATS_SERVICES that
// entry names, with opts after the entry's own, closed when the test ends: user ClientsUser and the
// entry as its password, which the rig's auth callout admits into nativeaccounts.ClientsAccount
// under the entry's name, held to nativeaccounts.ClientsGrant, as the broker's callout names each
// entry it admits. nats-server then gives the client the entry as its user and its name tag
// (server/auth_callout.go at v2.15.4). The rig answers its callout from the first call on.
func (r *Rig) ConnectClients(t testing.TB, member int, entry string, opts ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	r.clients.Do(func() { r.serveClientsCallout(t) })
	conn, err := testnats.AwaitConnectSeed(t, r.Servers[member].URL(), "", append([]natsgo.Option{natsgo.UserInfo(ClientsUser, entry), natsgo.Name(entry)}, opts...)...)
	if err != nil {
		t.Fatalf("connect to member %s as the entry %s of BROKER_NATS_SERVICES: %v", r.Name(member), entry, err)
	}
	t.Cleanup(conn.Close)
	return conn
}

// CatchupTokenFile is the path of a file holding the rig's catch-up token, a projected
// ServiceAccount token (testnats.CatchupToken), which catch-up's program presents at each CONNECT
// (catchup.NATSTokenFileSetting), one connection for each of its kinds: the rig's auth callout
// admits a CONNECT as natscred.CatchupAnswerUser or natscred.CatchupStoreUser with the token as its
// password into that kind's nativeaccounts.CatchupAccount, held to the grant testnats' catch-up
// callout gives the kind (testnats.CatchupKindGrant), until the token expires. The rig answers its
// callout from the first call on.
func (r *Rig) CatchupTokenFile(t testing.TB) string {
	t.Helper()
	r.clients.Do(func() { r.serveClientsCallout(t) })
	r.catchupFile.Do(func() {
		r.catchupTokenPath = filepath.Join(t.TempDir(), "catchup-token")
		if err := os.WriteFile(r.catchupTokenPath, []byte(r.catchupToken), 0o600); err != nil {
			t.Fatalf("write the rig's catch-up token: %v", err)
		}
	})
	return r.catchupTokenPath
}

// serveClientsCallout answers the members' authorization requests until the test ends, on a
// connection to each member as the callout's service user, in one queue group.
func (r *Rig) serveClientsCallout(t testing.TB) {
	t.Helper()
	issuer, err := nkeys.FromSeed([]byte(r.callout.IssuerSeed))
	if err != nil {
		t.Fatalf("read the CLIENTS callout's issuer: %v", err)
	}
	xkey, err := nkeys.FromCurveSeed([]byte(r.callout.XKeySeed))
	if err != nil {
		t.Fatalf("read the CLIENTS callout's curve key: %v", err)
	}
	reconnect := func(o *natsgo.Options) error {
		o.AllowReconnect, o.MaxReconnect = true, -1
		return nil
	}
	for i, server := range r.Servers {
		conn, err := testnats.AwaitConnectSeed(t, server.URL(), r.callout.ServiceSeed, reconnect, natsgo.Name("clients-callout"))
		if err != nil {
			t.Fatalf("connect the CLIENTS callout to member %s: %v", r.Name(i), err)
		}
		t.Cleanup(conn.Close)
		if _, err := conn.QueueSubscribe("$SYS.REQ.USER.AUTH", clientsCalloutQueue, func(msg *natsgo.Msg) {
			r.answer(msg, issuer, xkey)
		}); err != nil {
			t.Fatalf("subscribe the CLIENTS callout on member %s: %v", r.Name(i), err)
		}
		if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the CLIENTS callout's subscription on member %s: %v", r.Name(i), err)
		}
	}
}

// answer answers msg, one authorization request, sealed to the member's curve key where the member
// sent one: it admits a CONNECT as ClientsUser with a listener entry's token as its password
// (Rig.ListenerTokenFile) into nativeaccounts.ClientsAccount under the entry's name, held to the
// entry's grant until the token expires, as Cipher's callout admits a listener; one as ClientsUser
// with a rig session token (Rig.ConnectSession) into nativeaccounts.ClientsAccount under
// SessionClientName, held to natsgrant.Session of the token's session; one as ClientsUser with
// another password into nativeaccounts.ClientsAccount under the password's name, held to
// nativeaccounts.ClientsGrant of the rig's layout; and one as a kind of catch-up's with the rig's
// catch-up token as its password into the kind's nativeaccounts.CatchupAccount, under the kind's
// name, held to testnats.CatchupKindGrant's grant until the token expires; it refuses every other.
func (u Users) answer(msg *natsgo.Msg, issuer, xkey nkeys.KeyPair) {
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
	response := jwt.NewAuthorizationResponseClaims(claims.UserNkey)
	response.Audience = claims.Server.ID
	username, password := claims.ConnectOptions.Username, claims.ConnectOptions.Password
	catchupAccount, catchup := nativeaccounts.CatchupAccount(username)
	grant, kind := testnats.CatchupKindGrant(username)
	entry, listener := u.listenerOf(password)
	user := jwt.NewUserClaims(claims.UserNkey)
	// In configuration mode the account a user's audience names is the account it joins.
	switch {
	case username == ClientsUser && listener && time.Now().Before(u.catchupExpiry):
		permissions := entry.Grant()
		user.Audience, user.Name, user.Expires = nativeaccounts.ClientsAccount, entry.Name(), u.catchupExpiry.Unix()
		user.Pub.Allow.Add(permissions.Publish...)
		user.Pub.Deny.Add(permissions.PublishDeny...)
		user.Sub.Allow.Add(permissions.Subscribe...)
		user.Sub.Deny.Add(permissions.SubscribeDeny...)
	case username == ClientsUser && strings.HasPrefix(password, sessionPasswordPrefix):
		sid := strings.TrimPrefix(password, sessionPasswordPrefix)
		permissions, err := natsgrant.Session(sid)
		if err != nil {
			response.Error = err.Error()
			break
		}
		user.Audience, user.Name = nativeaccounts.ClientsAccount, SessionClientName(sid)
		user.Pub.Allow.Add(permissions.Publish...)
		user.Pub.Deny.Add(permissions.PublishDeny...)
		user.Sub.Allow.Add(permissions.Subscribe...)
		user.Sub.Deny.Add(permissions.SubscribeDeny...)
	case username == ClientsUser && password != "":
		user.Audience, user.Name = nativeaccounts.ClientsAccount, password
		publish, subscribe := nativeaccounts.ClientsGrant(u.clientsDirectGet)
		user.Pub.Allow.Add(publish...)
		user.Sub.Allow.Add(subscribe...)
	case catchup && kind && password == u.catchupToken && time.Now().Before(u.catchupExpiry):
		user.Audience, user.Name, user.Expires = catchupAccount, username, u.catchupExpiry.Unix()
		user.Pub.Allow.Add(grant.Publish.Allow...)
		user.Pub.Deny.Add(grant.Publish.Deny...)
		user.Sub.Allow.Add(grant.Subscribe.Allow...)
		user.Sub.Deny.Add(grant.Subscribe.Deny...)
	default:
		response.Error = "the rig's callout admits only " + ClientsUser + " with an entry's name, and catch-up's kinds with the rig's catch-up token"
	}
	if response.Error == "" {
		if response.Jwt, err = user.Encode(issuer); err != nil {
			return
		}
	}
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
