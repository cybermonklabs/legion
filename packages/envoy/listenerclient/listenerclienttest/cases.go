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
	c.Listener.Script(http.MethodPost, "/v1/messages/send", Answer{Body: `{"recipient":"target","state":"connected"}`})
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
