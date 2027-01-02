//go:build testhooks

package writes_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// takeBackDrivers drive the take-back entries of recipientstest.Rows: a person answers a session's
// ask, the session leaves the ask, and the person takes the answer back. The take-back's write
// records whom the answer reached: the asker, which no longer follows the ask, and each party the
// answer's text named.
func takeBackDrivers() map[string]func(t *testing.T) testserver.AtCommitCase {
	return map[string]func(t *testing.T) testserver.AtCommitCase{
		"ask follower ask.opened": atCommitTakeBack("Ship it.", map[apitest.AtCommitAddressee]string{
			apitest.SessionAddressee(atCommitAsker): "follower",
		}),
		"answer party ask.opened": atCommitTakeBack(
			"Ship it. "+apitest.MentionLink("session:"+atCommitParty)+" and "+apitest.MentionLink("role:"+atCommitRole)+" take it from here.",
			map[apitest.AtCommitAddressee]string{
				apitest.SessionAddressee(atCommitAsker): "follower",
				apitest.SessionAddressee(atCommitParty): "answer-party",
				roleAddressee(atCommitRole):             "answer-party",
			}),
	}
}

func atCommitTakeBack(text string, want map[apitest.AtCommitAddressee]string) func(t *testing.T) testserver.AtCommitCase {
	return func(t *testing.T) testserver.AtCommitCase {
		w := newAtCommitWorld(t, testserver.TestServerOptions{})
		key, _ := w.Issue(t)
		ask := w.Ask(t, key, atCommitAsker)
		apitest.AnswerWithText(t, w.Handler, ask, text, nil)
		var answeredAt string
		if err := w.Database.Pool.QueryRow(context.Background(), `select answer->>'at' from asks where id = $1`, ask).Scan(&answeredAt); err != nil {
			t.Fatalf("read the time of the answer of ask %s: %v", ask, err)
		}
		w.Must(t, http.MethodDelete, "/api/v1/asks/"+ask+"/followers/"+atCommitAsker, nil, "alice")
		since := w.Since(t)
		w.Must(t, http.MethodPut, "/api/v2/asks/"+ask+"/state", map[string]any{"state": "open", "expected_answer_at": answeredAt}, "alice")
		return w.Single(t, "ask.opened", since, want)
	}
}
