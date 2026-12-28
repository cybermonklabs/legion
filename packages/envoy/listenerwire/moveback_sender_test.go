package listenerwire_test

import (
	"encoding/json"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

// requestInfo is a Nats-Request-Info value as nats-server writes it on a request it carries across
// an import: the client's account, its service import's account, its user and its user's name tag,
// among the fields the check does not read.
func requestInfo(t *testing.T, acc, svc, user, nameTag string) string {
	t.Helper()
	value, err := json.Marshal(map[string]any{
		"start": "2026-12-24T08:00:00.000000001Z", "host": "10.0.0.7", "id": 41, "acc": acc, "svc": svc, "user": user,
		"name_tag": nameTag, "rtt": "1.5ms", "server": "hub-0", "cluster": "hub", "kind": "Client", "client_type": "nats",
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(value)
}

const capturedOperatorBlock = "NATS/1.0\r\nNats-Request-Info: {\"start\":\"2026-12-24T17:33:41.705927972Z\",\"host\":\"127.109.240.78\",\"id\":10,\"acc\":\"CLIENTS\",\"user\":\"operator/system:serviceaccount:envoy-operator:envoy-operator\",\"lang\":\"go\",\"ver\":\"1.56.0\",\"rtt\":900650,\"server\":\"NBEZWJITUSA47HYHL3FWQRO3K327M36VLDQ6MPLDCMM23YE56W5LAV6H\",\"issuer_key\":\"CLIENTS\",\"name_tag\":\"operator/system:serviceaccount:envoy-operator:envoy-operator\",\"kind\":\"Client\",\"client_type\":\"nats\"}\r\n\r\n"

// The move-back endpoint acts only on a request whose raw header block nats.go decodes whole and
// whose one Nats-Request-Info names the operator entry of BROKER_NATS_SERVICES: account CLIENTS, a
// name tag under operator/, a user equal to that name tag and no service import's account. Each
// block below is the raw block the subscription receives, decoded by nats.go as a core
// subscription decodes it, with its raw length as Msg.Size() less the subject, the reply and the
// payload gives it. capturedOperatorBlock is the block, 435 bytes, that nats-server 2.15.4 appended
// to a request with no headers of its own that the operator entry, admitted by the broker's auth
// callout, sent across CLIENTS' shared import of envoy.fanout.v1.moveback.
func TestTheMoveBackSenderCheckActsOnlyOnTheOperatorEntrysWholeBlock(t *testing.T) {
	const operatorName = "operator/system:serviceaccount:envoy-operator:envoy-operator"
	operator := requestInfo(t, "CLIENTS", "", operatorName, operatorName)
	for _, row := range []struct {
		name   string
		raw    string
		accept bool
	}{
		{name: "the block a live server wrote for the operator entry", raw: capturedOperatorBlock, accept: true},
		{name: "a retire whose user is its name tag", raw: "NATS/1.0\r\nNats-Request-Info: " + operator + "\r\n\r\n", accept: true},
		{name: "an empty line planted before the server's own line",
			raw: "NATS/1.0\r\nNats-Request-Info: " + operator + "\r\n\r\n" +
				"Nats-Request-Info: " + requestInfo(t, "CLIENTS", "", "session/ses_7", "session/ses_7") + "\r\n\r\n"},
		{name: "a value whose spaces nats.go trims", raw: "NATS/1.0\r\nNats-Request-Info:    " + operator + "\r\n\r\n"},
		{name: "no Nats-Request-Info", raw: "NATS/1.0\r\nX-Retire: 1\r\n\r\n"},
		{name: "no header block", raw: ""},
		{name: "two Nats-Request-Info lines",
			raw: "NATS/1.0\r\nNats-Request-Info: " + operator + "\r\nNats-Request-Info: " + operator + "\r\n\r\n"},
		{name: "a direct get's answer crossing back to the subject",
			raw: "NATS/1.0\r\nNats-Stream: ENVOY_SESSION_ENDS\r\nNats-Subject: x\r\nNats-Sequence: 4\r\nNats-Time-Stamp: 2026-12-24T08:00:00Z\r\nNats-Request-Info: " + operator + "\r\n\r\n"},
		{name: "a key beside Nats-Request-Info", raw: "NATS/1.0\r\nNats-Msg-Id: 1\r\nNats-Request-Info: " + operator + "\r\n\r\n"},
		{name: "the key in another case", raw: "NATS/1.0\r\nnats-request-info: " + operator + "\r\n\r\n"},
		{name: "another account", raw: "NATS/1.0\r\nNats-Request-Info: " + requestInfo(t, "STORE", "", "operator/x", "operator/x") + "\r\n\r\n"},
		{name: "the CONNECT user service under an operator/ name tag", raw: "NATS/1.0\r\nNats-Request-Info: " + requestInfo(t, "CLIENTS", "", "service", "operator/x") + "\r\n\r\n"},
		{name: "a user other than its name tag", raw: "NATS/1.0\r\nNats-Request-Info: " + requestInfo(t, "CLIENTS", "", "operator/y", "operator/x") + "\r\n\r\n"},
		{name: "no user", raw: "NATS/1.0\r\nNats-Request-Info: " + requestInfo(t, "CLIENTS", "", "", "operator/x") + "\r\n\r\n"},
		{name: "a name tag of another entry", raw: "NATS/1.0\r\nNats-Request-Info: " + requestInfo(t, "CLIENTS", "", "probe/x", "probe/x") + "\r\n\r\n"},
		{name: "a name tag that only contains operator/", raw: "NATS/1.0\r\nNats-Request-Info: " + requestInfo(t, "CLIENTS", "", "probe/operator/x", "probe/operator/x") + "\r\n\r\n"},
		{name: "a service import's request", raw: "NATS/1.0\r\nNats-Request-Info: " + requestInfo(t, "CLIENTS", "STORE", "operator/x", "operator/x") + "\r\n\r\n"},
		{name: "a value that is no JSON object", raw: "NATS/1.0\r\nNats-Request-Info: operator\r\n\r\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var header natsgo.Header
			if row.raw != "" {
				decoded, err := natsgo.DecodeHeadersMsg([]byte(row.raw))
				if err != nil {
					t.Fatalf("nats.go decodes the block %q: %v", row.raw, err)
				}
				header = decoded
			}
			err := listenerwire.CheckMoveBackSender(header, len(row.raw))
			if row.accept && err != nil {
				t.Fatalf("the check refused %q, decoded as %v: %v", row.raw, header, err)
			}
			if !row.accept && err == nil {
				t.Fatalf("the check accepted %q, decoded as %v", row.raw, header)
			}
		})
	}
}
