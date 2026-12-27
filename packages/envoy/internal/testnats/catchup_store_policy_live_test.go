//go:build natslive

package testnats

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestTheStoreOnlyCalloutPolicyAdmitsFreshKindsAndExpiresTheStorageSocket(t *testing.T) {
	const life = 3 * time.Second
	const allowance = 2 * time.Second
	cluster := startCatchupCluster(t, CatchupClusterConfig{
		ResponseThreshold: catchupTestThreshold,
		Callout:           &CatchupCallout{AnswerLife: life},
	})
	callout := cluster.Callout()
	callout.SetSendingLife(life)
	callout.SetAnswerMode(AnswerStoreOnlyCapped)
	selected := time.Now()
	t.Cleanup(func() { catchupStorePolicyLog(t, "REQUESTS", callout.Requests()) })
	token, tokenExpiry := cluster.token()
	catchupStorePolicyLog(t, "POLICY", struct {
		Mode            string
		SelectedAt      time.Time
		TokenExpiry     time.Time
		Life, Allowance time.Duration
	}{"store_only_capped", selected, tokenExpiry, life, allowance})
	answerGrant, err := natsgrant.CatchupAnswer(CatchupIdentity)
	if err != nil {
		t.Fatal(err)
	}
	type admission struct {
		conn    *natsgo.Conn
		request CatchupCalloutRequest
		socket  *natsserver.ConnInfo
	}
	var admitted []admission
	for _, row := range []struct {
		name, user string
		grant      Grant
	}{
		{"envoy-catchup-answer-policy-sacrificial", natscred.CatchupAnswerUser, builtGrant(answerGrant)},
		{"envoy-catchup-send-policy-sacrificial", natscred.CatchupAnswerUser, builtGrant(answerGrant)},
		{"envoy-catchup-store-policy-sacrificial", natscred.CatchupStoreUser, builtGrant(natsgrant.CatchupStore())},
	} {
		conn := cluster.ConnectCatchup(t, 0, row.user, natsgo.Name(row.name), natsgo.NoReconnect())
		if err := conn.FlushWithContext(Context(t)); err != nil {
			t.Fatalf("flush fresh %s admission: %v", row.name, err)
		}
		cid, err := conn.GetClientID()
		if err != nil {
			t.Fatal(err)
		}
		serverID := conn.ConnectedServerId()
		if serverID == "" || serverID != cluster.Servers[0].natsServer().ID() || conn.Stats().Reconnects != 0 {
			t.Fatalf("fresh %s socket has server %q and %d reconnects", row.name, serverID, conn.Stats().Reconnects)
		}
		connz, err := cluster.Servers[0].natsServer().Connz(&natsserver.ConnzOptions{CID: cid, Username: true})
		if err != nil {
			t.Fatal(err)
		}
		var socket *natsserver.ConnInfo
		for _, connection := range connz.Conns {
			if connection.Cid == cid {
				socket = connection
			}
		}
		if socket == nil || socket.Name != row.name || socket.Stop != nil || socket.IP == "" || socket.Port == 0 ||
			socket.Account != CatchupStoreAccount || socket.AuthorizedUser != row.user {
			t.Fatalf("fresh %s server/CID %s/%d has no matching open socket: %+v", row.name, serverID, cid, socket)
		}
		var requests []CatchupCalloutRequest
		for _, request := range callout.Requests() {
			if request.Name == row.name {
				requests = append(requests, request)
			}
		}
		if len(requests) != 1 {
			t.Fatalf("fresh %s socket has %d authorization requests, want one", row.name, len(requests))
		}
		request := requests[0]
		authorization, err := jwt.DecodeAuthorizationRequestClaims(request.AuthorizationJWT)
		if err != nil {
			t.Fatalf("decode actual %s authorization request: %v", row.name, err)
		}
		issued, err := jwt.DecodeUserClaims(request.IssuedUserJWT)
		if err != nil {
			t.Fatalf("decode actual %s issued user: %v", row.name, err)
		}
		catchupStorePolicyLog(t, "ADMISSION", struct {
			ServerID, ServerName, ServerURL string
			Request                         CatchupCalloutRequest
			Socket                          *natsserver.ConnInfo
			Issued                          *jwt.UserClaims
		}{serverID, conn.ConnectedServerName(), cluster.Servers[0].URL(), request, socket, issued})
		if !request.Admitted || request.User != row.user || request.Token != token ||
			authorization.ConnectOptions.Name != row.name || authorization.ConnectOptions.Username != row.user || authorization.ConnectOptions.Password != token ||
			authorization.Server.ID != serverID || authorization.Server.Name != conn.ConnectedServerName() ||
			authorization.ClientInformation.ID != cid || authorization.ClientInformation.Host != socket.IP ||
			!request.IssuedAt.Equal(time.Unix(authorization.IssuedAt, 0)) || request.IssuedAt.Before(selected.Truncate(time.Second)) {
			t.Errorf("fresh %s authorization does not identify its admitted server/CID/socket and selected policy", row.name)
		}
		if issued.Subject != authorization.UserNkey || issued.Name != row.user || issued.Audience != CatchupStoreAccount {
			t.Errorf("fresh %s issued user does not match the authorization identity and store account", row.name)
		}
		wantExpiry := tokenExpiry
		if row.user == natscred.CatchupStoreUser && request.IssuedAt.Add(life).Before(wantExpiry) {
			wantExpiry = request.IssuedAt.Add(life)
		}
		if issued.Expires != wantExpiry.Unix() || request.Expires.Unix() != wantExpiry.Unix() {
			t.Errorf("%s issued expiry = %d, recorded expiry = %s; want %d under store-only policy", row.user, issued.Expires, request.Expires.Format(time.RFC3339Nano), wantExpiry.Unix())
		}
		if !slices.Equal(issued.Pub.Allow, row.grant.Publish.Allow) || !slices.Equal(issued.Pub.Deny, row.grant.Publish.Deny) ||
			!slices.Equal(issued.Sub.Allow, row.grant.Subscribe.Allow) || !slices.Equal(issued.Sub.Deny, row.grant.Subscribe.Deny) || issued.Resp != nil {
			t.Errorf("%s issued grants changed under store-only policy: got %+v, want %+v", row.name, issued.Permissions, row.grant)
		}
		admitted = append(admitted, admission{conn, request, socket})
	}
	storage := admitted[2]
	expires := storage.request.IssuedAt.Add(life)
	due := expires.Add(allowance)
	if !due.Before(tokenExpiry) {
		t.Fatal("the sacrificial storage token does not outlive the short-storage observation")
	}
	closed := testwait.Until(t, "the exact sacrificial storage socket to close, or its expiry plus the server allowance", func() (*natsserver.ConnInfo, bool) {
		for _, connection := range cluster.Servers[0].Connections(t) {
			if connection.Cid == storage.socket.Cid {
				return connection, connection.Stop != nil || !time.Now().Before(due)
			}
		}
		return nil, !time.Now().Before(due)
	})
	catchupStorePolicyLog(t, "CLOSE", struct {
		ServerID                                     string
		ObservedAt, TokenExpiry, ExpectedExpiry, Due time.Time
		Before, After                                *natsserver.ConnInfo
	}{cluster.Servers[0].natsServer().ID(), time.Now(), tokenExpiry, expires, due, storage.socket, closed})
	if closed == nil || closed.Stop == nil {
		t.Error("the exact sacrificial storage socket stayed open past its short expiry and server allowance")
	} else {
		if closed.Name != storage.socket.Name || closed.IP != storage.socket.IP || closed.Port != storage.socket.Port || !closed.Start.Equal(storage.socket.Start) {
			t.Error("the storage close record identifies a different physical socket")
		}
		if closed.Reason != "Authentication Expired" || closed.Stop.Before(expires) || closed.Stop.After(due) || !closed.Stop.Before(tokenExpiry) {
			t.Errorf("the exact storage socket closed at %s with %q; want Authentication Expired between %s and %s, before token expiry %s", closed.Stop.Format(time.RFC3339Nano), closed.Reason, expires.Format(time.RFC3339Nano), due.Format(time.RFC3339Nano), tokenExpiry.Format(time.RFC3339Nano))
		}
	}
	if !time.Now().Before(tokenExpiry) || storage.conn.Stats().Reconnects != 0 {
		t.Error("the storage observation reached token expiry or the sacrificial client reconnected")
	}
	for _, answering := range admitted[:2] {
		if err := answering.conn.FlushWithContext(Context(t)); err != nil {
			t.Errorf("token-long %s did not survive the storage close: %v", answering.request.Name, err)
		}
		cid, err := answering.conn.GetClientID()
		if err != nil || cid != answering.socket.Cid || answering.conn.Stats().Reconnects != 0 || answering.conn.ConnectedServerId() != cluster.Servers[0].natsServer().ID() {
			t.Errorf("token-long %s changed or lost its physical socket: CID %d, error %v", answering.request.Name, cid, err)
		}
	}
}

func catchupStorePolicyLog(t *testing.T, event string, value any) {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("STORE_POLICY_%s %s", event, encoded)
}
