//go:build unix

package fanouttest

import (
	"testing"

	"github.com/nats-io/jwt/v2"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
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
			answerClients(msg, issuer, xkey)
		}); err != nil {
			t.Fatalf("subscribe the CLIENTS callout on member %s: %v", r.Name(i), err)
		}
		if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the CLIENTS callout's subscription on member %s: %v", r.Name(i), err)
		}
	}
}

// answerClients answers msg, one authorization request, sealed to the member's curve key where the
// member sent one: it admits a CONNECT as ClientsUser with a password into
// nativeaccounts.ClientsAccount under the password's name, and refuses every other.
func answerClients(msg *natsgo.Msg, issuer, xkey nkeys.KeyPair) {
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
	if entry := claims.ConnectOptions.Password; claims.ConnectOptions.Username == ClientsUser && entry != "" {
		user := jwt.NewUserClaims(claims.UserNkey)
		// In configuration mode the account a user's audience names is the account it joins.
		user.Audience = nativeaccounts.ClientsAccount
		user.Name = entry
		publish, subscribe := nativeaccounts.ClientsGrant()
		user.Pub.Allow.Add(publish...)
		user.Sub.Allow.Add(subscribe...)
		if response.Jwt, err = user.Encode(issuer); err != nil {
			return
		}
	} else {
		response.Error = "the CLIENTS callout admits only " + ClientsUser + " with an entry's name"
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
