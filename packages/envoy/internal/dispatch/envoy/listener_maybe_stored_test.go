package envoy

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"
)

const sendMaybeStoredAnswers = "packages/envoy/cmd/listener/testdata/send-maybe-stored-answers.json"

type listenerAnswer struct {
	Status     int            `json:"status"`
	RetryAfter string         `json:"retry_after"`
	Body       map[string]any `json:"body"`
}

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
		if !ok || answer.Status != http.StatusServiceUnavailable {
			t.Fatalf("%s holds %+v under %q, want a 503", sendMaybeStoredAnswers, answer, row)
		}
		whole := maps.Clone(answer.Body)
		whole["error"] = fmt.Sprintf("%s: context deadline exceeded", answer.Body["error"])
		body, err := json.Marshal(whole)
		if err != nil {
			t.Fatalf("encode the listener's answer %q: %v", row, err)
		}
		var served atomic.Int64
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != sendRoute {
				http.NotFound(w, r)
				return
			}
			served.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if answer.RetryAfter != "" {
				w.Header().Set("Retry-After", answer.RetryAfter)
			}
			w.WriteHeader(answer.Status)
			_, _ = w.Write(body)
		}))
		t.Cleanup(listener.Close)
		tokenFile, _ := identityTokenFile(t)
		_, err = New(listener.URL, WithClock(clocktest.Held()), WithAccountTokenFile(tokenFile)).Send(t.Context(), SendInput{
			TargetSession: "ses_maybe_stored", Message: "may be stored", Payload: json.RawMessage(`{}`), IdempotencyKey: "maybe-stored",
		})
		if served.Load() == 0 {
			t.Fatalf("the listener served its 503 to no request on %s, and Dispatch's client answered %v", sendRoute, err)
		}
		return err
	}

	t.Run("the publish went out and was never acknowledged: 503 maybe_stored, ErrStoreUnconfirmed", func(t *testing.T) {
		t.Parallel()
		if err := send(t, "maybe_stored"); !errors.Is(err, ErrStoreUnconfirmed) || errors.Is(err, ErrReceiptTimeout) || !errors.Is(err, ErrUnavailable) {
			t.Fatalf("Dispatch's client read it as %v; want ErrStoreUnconfirmed (and ErrUnavailable), not a receipt timeout", err)
		}
	})

	t.Run("control: a 503 that sent nothing says bus_unanswered, not maybe_stored, and is no ErrStoreUnconfirmed", func(t *testing.T) {
		t.Parallel()
		if err := send(t, "sent_nothing"); errors.Is(err, ErrStoreUnconfirmed) || !errors.Is(err, ErrUnavailable) {
			t.Fatalf("Dispatch's client read it as %v; want ErrUnavailable and not ErrStoreUnconfirmed", err)
		}
	})
}
