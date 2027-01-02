package listenerclienttest

import (
	"encoding/base64"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// TaskAlias is the address of a task subagent of owner, as the listener reads it
// (contracts.TaskSubagentOwner).
func TaskAlias(owner, child string) string {
	return contracts.TaskSubagentPrefix + base64.RawURLEncoding.EncodeToString([]byte(owner)) + "~" + child
}

// CredentialCase is required case C4. A client whose broker trade names Owner may send naming
// each of Accepted, and a send naming Mismatched (an alias of another owner) is refused before
// any request with CREDENTIAL_SESSION_MISMATCH. The control: a client with ControlBearer, which the
// fake listener binds to ControlSession, sends naming Owner; the request reaches the listener,
// which answers 403 as the listener does.
type CredentialCase struct {
	Listener       *Server
	Broker         *Broker
	Owner          string
	Accepted       []string
	Mismatched     string
	ControlBearer  string
	ControlSession string
}

// NewCredentialCase starts the fake listener and fake broker of case C4. The listener answers
// every send 200.
func NewCredentialCase(t testing.TB) CredentialCase {
	t.Helper()
	c := CredentialCase{
		Listener:       New(t),
		Broker:         NewBroker(t),
		Owner:          "owner",
		Mismatched:     TaskAlias("other", "task"),
		ControlBearer:  "control-token",
		ControlSession: "other",
	}
	c.Accepted = []string{c.Owner, TaskAlias(c.Owner, "task")}
	c.Listener.Script(http.MethodPost, "/v1/messages/send", Answer{Body: `{"event_id":"e-1","recipient":"target","state":"connected"}`})
	c.Listener.Credential("DPoP "+c.Broker.Token, c.Owner)
	c.Listener.Credential("Bearer "+c.ControlBearer, c.ControlSession)
	return c
}

// KeepCase is one publish of required case C12: Keep as the request sets it, and Member, the
// keep member's JSON the listener receives ("" for no keep member).
type KeepCase struct {
	Name   string
	Keep   *bool
	Member string
}

// KeepCases are the three publishes of case C12: no flag, --keep=false and --keep.
func KeepCases() []KeepCase {
	no, yes := false, true
	return []KeepCase{{"no flag", nil, ""}, {"keep false", &no, "false"}, {"keep true", &yes, "true"}}
}

// ReceiptCase is one 2xx answer of the listener to a message write: the Route written, the
// answer's Status and Body.
type ReceiptCase struct {
	Name   string
	Route  string
	Status int
	Body   string
}

// ReceiptsWithoutFields are 2xx answers to a send or publish that carry no listener receipt.
// Every receipt the listener writes embeds the stored message's envelope, whose event_id names
// the stored message; these have none, so a client takes none of them as a delivered (200) or
// kept (202) message.
func ReceiptsWithoutFields() []ReceiptCase {
	var cases []ReceiptCase
	for _, route := range []string{"/v1/messages/send", "/v1/messages/publish"} {
		for _, status := range []int{http.StatusOK, http.StatusAccepted} {
			for _, body := range []string{`{}`, `null`, `{"event_id":""}`, `{"recipient":"target","state":"connected","kept":true}`} {
				cases = append(cases, ReceiptCase{Name: route + " " + http.StatusText(status) + " " + body, Route: route, Status: status, Body: body})
			}
		}
	}
	return cases
}

// Receipts are 2xx answers that are listener receipts, the controls of ReceiptsWithoutFields: a
// delivered send (200), a kept send (202), a delivered publish (200) and a kept publish (202).
func Receipts() []ReceiptCase {
	return []ReceiptCase{
		{"a delivered send", "/v1/messages/send", http.StatusOK, `{"event_id":"e-1","recipient":"target","state":"connected"}`},
		{"a kept send", "/v1/messages/send", http.StatusAccepted, `{"event_id":"e-1","recipient":"target","holder":"held-by","kept":true,"kept_until":99}`},
		{"a delivered publish", "/v1/messages/publish", http.StatusOK, `{"event_id":"e-2","topic":"notifications.team.test","recipients":1}`},
		{"a kept publish", "/v1/messages/publish", http.StatusAccepted, `{"event_id":"e-2","topic":"notifications.team.test","kept":true}`},
	}
}
