package nativeclient_test

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

type sendCase struct {
	Name  string `json:"name"`
	Reply struct {
		Status    string `json:"status"`
		ErrorCode string `json:"error_code"`
		Body      string `json:"body"`
	} `json:"reply"`
	Want struct {
		Outcome  native.SessionSendState `json:"outcome"`
		Reason   string                  `json:"reason"`
		Repeat   bool                    `json:"repeat"`
		Sequence uint64                  `json:"sequence"`
		EventID  string                  `json:"event_id"`
	} `json:"want"`
}

func (c sendCase) reply() *postReply {
	switch {
	case c.Reply.ErrorCode != "":
		return &postReply{err: &nativeclient.ServiceError{Code: c.Reply.ErrorCode}}
	case c.Reply.Status == "503" && c.Reply.Body == "":
		return &postReply{err: nativeclient.ErrNoAnswer}
	}
	return &postReply{body: []byte(c.Reply.Body)}
}

// Each answer of the cases that the two languages share ends the message, or keeps it, as the case says.
func TestOwnSend_EachSharedAnswerCounts(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../contracts/fixtures/envoy-native/session-send.json")
	if err != nil {
		t.Fatal(err)
	}
	var shared struct {
		AgentReplies []sendCase `json:"agent_replies"`
		RoleReplies  []sendCase `json:"role_replies"`
		Lines        []struct {
			State, ID, Line string
		} `json:"lines"`
	}
	if err := json.Unmarshal(raw, &shared); err != nil {
		t.Fatal(err)
	}
	if len(shared.AgentReplies) == 0 || len(shared.RoleReplies) == 0 || len(shared.Lines) != 2 {
		t.Fatalf("the shared cases hold %d, %d and %d", len(shared.AgentReplies), len(shared.RoleReplies), len(shared.Lines))
	}
	names := native.SessionSendNames{ID: shared.Lines[0].ID}
	for kind, side := range map[string]struct {
		cases []sendCase
		send  func(*rig) (*nativeclient.OwnSend, error)
	}{
		"agent": {shared.AgentReplies, func(r *rig) (*nativeclient.OwnSend, error) {
			return r.SendToAgent(sender, toOther, secretText, names)
		}},
		"role": {shared.RoleReplies, func(r *rig) (*nativeclient.OwnSend, error) {
			return r.SendToRole(sender, toReviewer, secretText, names)
		}},
	} {
		for _, c := range side.cases {
			t.Run(kind+"/"+c.Name, func(t *testing.T) {
				plays(t, func(t *testing.T) {
					r, box := newSendRig(t, "ACME")
					box.answer(func(*post, int) *postReply { return c.reply() })
					r.start(t)
					after(time.Second)
					m, err := side.send(r)
					if err != nil {
						t.Fatal(err)
					}
					after(native.SessionSendPauseFirstMs * time.Millisecond / 2)
					isAgain := c.Want.Outcome == native.SessionSendAgain
					wantSend(t, m, c.Want.Outcome, c.Want.Reason, !isAgain, isAgain && c.Want.Reason != native.SessionSendWaitStreamFull)
					if got := m.Result(); got.Sequence != c.Want.Sequence || got.Repeat != c.Want.Repeat || got.EventID != c.Want.EventID {
						t.Errorf("the message stands at %+v, want %+v", got, c.Want)
					}
					if isAgain {
						wantSendLines(t, r, shared.Lines[0].Line)
					} else {
						wantSendLines(t, r)
					}
				})
			})
		}
	}
}
