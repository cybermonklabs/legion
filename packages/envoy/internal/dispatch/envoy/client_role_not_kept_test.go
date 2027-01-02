package envoy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The listener's 404 to a send marked with a role that kept nothing carries the code role_not_kept
// (listenerwire.CodeRoleNotKept), and the client reads it as ErrRoleNotKept, its text the
// listener's own reason, word for word, so a delivery records what it recorded before. A 404 that
// names a lapsed holder carries that claim's holder_epoch too, which the client
// ignores: it reads the same ErrRoleNotKept with the same text. The controls are the same 404 with
// no code, which a role publish's refusal and a listener of an earlier release answer, and a 404
// for a session the listener does not know: each is the plain refusal it was, never
// ErrRoleNotKept.
func TestSendReadsARoleSendThatKeptNothingByItsCode(t *testing.T) {
	const reason = "no holder for role R; nothing was kept, because the send names no source_session: " +
		"a kept copy that no session took within its hour would expire with no notice to its sender"
	for _, row := range []struct {
		name, body  string
		roleNotKept bool
	}{
		{"changed: the 404 with code role_not_kept", `{"code":"role_not_kept","error":"` + reason + `","reason":"unclaimed","claim_revision":0}`, true},
		{"changed: the 404 with code role_not_kept naming a lapsed holder and its holder_epoch", `{"code":"role_not_kept","error":"` + reason + `","reason":"holder_lapsed","holder":"ses_gone","holder_epoch":1764786000000000,"holder_state":"gone","claim_revision":3,"claim_released":false}`, true},
		{"preserved: the same 404 with no code", `{"error":"` + reason + `","reason":"unclaimed","claim_revision":0}`, false},
		{"preserved: a 404 for a session the listener does not know", `{"error":"no live session s1"}`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(row.body))
			}))
			defer listener.Close()
			// A send for a role is made on Dispatch's own identity alone (Client.Send).
			path := filepath.Join(t.TempDir(), "listener-account-token")
			writeAccountToken(t, path, accountToken(t, "system:serviceaccount:dispatch:example-dispatch", time.Now().Add(time.Hour)))
			_, err := New(listener.URL, WithAccountTokenFile(path), WithCallDeadline(clock.DeadlineAt(testwait.GiveUpAt(t)))).Send(context.Background(), SendInput{
				TargetSession: "s1", Message: "for the role", IdempotencyKey: "role-not-kept:steer", Role: "R",
				ControllerDelivery: testDeliberateDelivery,
			})
			if err == nil {
				t.Fatalf("the send answered 404 %s succeeded", row.body)
			}
			if got := errors.Is(err, ErrRoleNotKept); got != row.roleNotKept {
				t.Fatalf("the send answered 404 %s gave %v, ErrRoleNotKept %v; want %v", row.body, err, got, row.roleNotKept)
			}
			if errors.Is(err, ErrUnavailable) || errors.Is(err, ErrReceiptTimeout) {
				t.Fatalf("the send answered 404 %s gave %v, an outage; want the listener's refusal", row.body, err)
			}
			if row.roleNotKept && err.Error() != reason {
				t.Fatalf("the refusal reads %q, want the listener's reason %q", err.Error(), reason)
			}
		})
	}
}
