package envoy

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/testcheckout"
)

// sendMaybeStoredAnswers holds the listener's answers to a send whose publish went out and was
// never acknowledged, and to one that sent nothing, as cmd/listener's
// TestASendWhosePublishWasNeverAcknowledgedIsReadAsMaybeStored fixes them: their status, their
// Retry-After and their body, whose error is cut to the listener's prefix.
const sendMaybeStoredAnswers = "packages/envoy/cmd/listener/testdata/send-maybe-stored-answers.json"

// listenerAnswer is one of sendMaybeStoredAnswers' answers.
type listenerAnswer struct {
	Status     int             `json:"status"`
	RetryAfter string          `json:"retry_after"`
	Body       json.RawMessage `json:"body"`
}

// A send whose publish went out and was never acknowledged may be stored: the listener's send
// route answers it 503 with the code that says so (listenerwire.CodeMaybeStored), and this client
// reads it as ErrStoreUnconfirmed, a send that may have landed, and not as one that stored nothing
// or as a receipt timeout. The control is the listener's 503 for a send whose connection waited to
// reconnect and never published: no code, no ErrStoreUnconfirmed. Both answers are the listener's
// own, as cmd/listener's test of this name fixes them in sendMaybeStoredAnswers, served here as
// the listener wrote them, to a client whose clock stays still.
func TestASendWhosePublishWasNeverAcknowledgedIsReadAsMaybeStored(t *testing.T) {
	t.Parallel()
	var answers map[string]listenerAnswer
	data, err := os.ReadFile(filepath.Join(testcheckout.RepositoryRoot(t), sendMaybeStoredAnswers))
	if err == nil {
		err = json.Unmarshal(data, &answers)
	}
	if err != nil {
		t.Fatalf("read the listener's answers %s: %v", sendMaybeStoredAnswers, err)
	}
	send := func(t *testing.T, row string) error {
		t.Helper()
		answer, ok := answers[row]
		if !ok {
			t.Fatalf("%s holds no answer %q", sendMaybeStoredAnswers, row)
		}
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != sendRoute {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if answer.RetryAfter != "" {
				w.Header().Set("Retry-After", answer.RetryAfter)
			}
			w.WriteHeader(answer.Status)
			_, _ = w.Write(answer.Body)
		}))
		t.Cleanup(listener.Close)
		tokenFile, _ := identityTokenFile(t)
		_, err := New(listener.URL, WithClock(clocktest.Held()), WithAccountTokenFile(tokenFile)).Send(t.Context(), SendInput{
			TargetSession: "ses_maybe_stored", Message: "may be stored", Payload: json.RawMessage(`{}`), IdempotencyKey: "maybe-stored",
		})
		return err
	}

	t.Run("the publish went out and was never acknowledged: 503 maybe_stored, ErrStoreUnconfirmed", func(t *testing.T) {
		t.Parallel()
		if err := send(t, "maybe_stored"); !errors.Is(err, ErrStoreUnconfirmed) || errors.Is(err, ErrReceiptTimeout) || !errors.Is(err, ErrUnavailable) {
			t.Fatalf("Dispatch's client read it as %v; want ErrStoreUnconfirmed (and ErrUnavailable), not a receipt timeout", err)
		}
	})

	t.Run("control: a 503 that sent nothing carries no code and is no ErrStoreUnconfirmed", func(t *testing.T) {
		t.Parallel()
		if err := send(t, "sent_nothing"); errors.Is(err, ErrStoreUnconfirmed) || !errors.Is(err, ErrUnavailable) {
			t.Fatalf("Dispatch's client read it as %v; want ErrUnavailable and not ErrStoreUnconfirmed", err)
		}
	})
}
