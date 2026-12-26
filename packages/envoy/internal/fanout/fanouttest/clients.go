//go:build unix

package fanouttest

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ClientsAccount is the account, with JetStream disabled, into which a rig's auth callout admits
// its clients (RigConfig.Clients), as the broker's callout admits Envoy's clients into CLIENTS.
const ClientsAccount = "CLIENTS"

// OperatorEntry is the name under which a rig's callout admits the operator entry of
// BROKER_NATS_SERVICES, the name the broker's callout gives that entry.
const OperatorEntry = "operator/system:serviceaccount:envoy-operator:envoy-operator"

// SessionClient is the name under which a rig's callout admits a client of session sid, the name
// the broker's callout gives a session's connection.
func SessionClient(sid string) string { return "session/" + sid }

type clients struct {
	keys  testnats.CalloutKeys
	token string
}

func newClients(t testing.TB) *clients {
	t.Helper()
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		t.Fatalf("draw the rig's client token: %v", err)
	}
	return &clients{keys: testnats.NewCalloutKeys(t), token: hex.EncodeToString(token[:])}
}

func (c *clients) account() string {
	return fmt.Sprintf("  %q {\n    jetstream: disabled\n    users = [\n      %s\n    ]\n    imports: [\n      { service: { account: %q, subject: %q }, to: %q, share: true }\n    ]\n  }\n",
		ClientsAccount, nativeaccounts.UserEntry(c.keys.ServicePublic, []string{"$SYS._INBOX.>"}, []string{"$SYS.REQ.USER.AUTH"}),
		nativeaccounts.FanoutAccount, listenerwire.MoveBackSubject, listenerwire.MoveBackSubject)
}

func (c *clients) authorization(static []string) string {
	users := []string{fmt.Sprintf("%q", c.keys.ServicePublic)}
	for _, public := range static {
		users = append(users, fmt.Sprintf("%q", public))
	}
	return fmt.Sprintf("authorization {\n  timeout: %d\n  auth_callout {\n    issuer: %q\n    account: %q\n    auth_users: [ %s ]\n    xkey: %q\n  }\n}\n",
		testnats.CalloutAuthTimeout, c.keys.IssuerPublic, ClientsAccount, strings.Join(users, ", "), c.keys.XKeyPublic)
}

func (r *Rig) serveClients(t testing.TB) {
	t.Helper()
	c := r.clients
	issuer, err := nkeys.FromSeed([]byte(c.keys.IssuerSeed))
	if err != nil {
		t.Fatalf("read the rig's callout issuer: %v", err)
	}
	xkey, err := nkeys.FromCurveSeed([]byte(c.keys.XKeySeed))
	if err != nil {
		t.Fatalf("read the rig's callout curve key: %v", err)
	}
	reconnect := func(o *natsgo.Options) error {
		o.AllowReconnect, o.MaxReconnect = true, -1
		return nil
	}
	for i, server := range r.Servers {
		conn, err := testnats.AwaitConnectSeed(t, server.URL(), c.keys.ServiceSeed, reconnect, natsgo.Name("fanouttest-callout"))
		if err != nil {
			t.Fatalf("connect the rig's callout to member %s: %v", r.Name(i), err)
		}
		t.Cleanup(conn.Close)
		if _, err := conn.QueueSubscribe("$SYS.REQ.USER.AUTH", "fanouttest-callout", func(msg *natsgo.Msg) {
			c.answer(msg, issuer, xkey)
		}); err != nil {
			t.Fatalf("subscribe the rig's callout on member %s: %v", r.Name(i), err)
		}
		if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the rig's callout subscription on member %s: %v", r.Name(i), err)
		}
	}
}

func (c *clients) answer(msg *natsgo.Msg, issuer, xkey nkeys.KeyPair) {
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
	name := claims.ConnectOptions.Username
	sid, session := strings.CutPrefix(name, SessionClient(""))
	response := jwt.NewAuthorizationResponseClaims(claims.UserNkey)
	response.Audience = claims.Server.ID
	if claims.ConnectOptions.Password == c.token && (name == OperatorEntry || session && native.ValidNativeSessionID(sid)) {
		user := jwt.NewUserClaims(claims.UserNkey)
		user.Audience = ClientsAccount
		user.Name = name
		user.Expires = time.Now().Add(time.Hour).Unix()
		user.Pub.Allow.Add(listenerwire.MoveBackSubject)
		user.Sub.Allow.Add(natsgo.InboxPrefix + ">")
		if response.Jwt, err = user.Encode(issuer); err != nil {
			return
		}
	} else {
		response.Error = "the rig's callout admits the operator entry and session clients, each with the rig's token, and no other client"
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

// ConnectClient is a connection to member as the client that the rig's callout admits into
// ClientsAccount under name (OperatorEntry or SessionClient), with opts after its own options,
// closed when the test ends. It fails the test on a refusal, and on a rig started without
// RigConfig.Clients.
func (r *Rig) ConnectClient(t testing.TB, member int, name string, opts ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	if r.clients == nil {
		t.Fatalf("the rig holds no %s account: start it with RigConfig.Clients", ClientsAccount)
	}
	conn, err := testnats.AwaitConnectSeed(t, r.Servers[member].URL(), "", append([]natsgo.Option{natsgo.UserInfo(name, r.clients.token)}, opts...)...)
	if err != nil {
		t.Fatalf("connect to member %s as the client %s: %v", r.Name(member), name, err)
	}
	t.Cleanup(conn.Close)
	return conn
}
