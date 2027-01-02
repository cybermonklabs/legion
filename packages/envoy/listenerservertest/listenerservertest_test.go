package listenerservertest_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerservertest"
	"github.com/sjawhar/envoy/listenerwire"
)

const topic = "notifications.team.listener-test-server"

func TestMain(m *testing.M) { os.Exit(listenerservertest.Main(m)) }

func publish(t *testing.T, server *listenerservertest.Server, account, text string) (int, string, string) {
	t.Helper()
	body, err := json.Marshal(listenerwire.PublishRequest{Topic: topic, MessageBody: listenerwire.MessageBody{
		Source: "agent", Message: text, IdempotencyKey: text,
	}})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, server.URL+"/v1/messages/publish", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+server.Token(t, account))
	request.Header.Set("Content-Type", "application/json")
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		t.Fatalf("publish %q: %v", text, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer to the publish of %q: %v", text, err)
	}
	return response.StatusCode, response.Header.Get("Retry-After"), string(answer)
}

func TestTheServerRunsAListenerThatTakesDispatchsAccountAlone(t *testing.T) {
	t.Parallel()
	server := listenerservertest.Start(t)
	if status, _, body := publish(t, server, listenerservertest.DispatchPrincipal, "from Dispatch"); status != http.StatusOK {
		t.Fatalf("the publish on Dispatch's token: status %d %s, want 200", status, body)
	}
	if status, _, body := publish(t, server, "system:serviceaccount:example:other", "from another account"); status != http.StatusUnauthorized {
		t.Fatalf("the publish on a token of an account the listener does not list: status %d %s, want 401", status, body)
	}
	if stored := server.LastStored(t, topic).PayloadSummary; stored != "from Dispatch" {
		t.Fatalf("the stream last stored %q on the topic, want the message of Dispatch's account", stored)
	}
}

func TestAServerWhoseKeysFailAnswersDispatchsToken503(t *testing.T) {
	t.Parallel()
	server := listenerservertest.Start(t, listenerservertest.WithKeysFailing(http.StatusServiceUnavailable))
	status, retry, body := publish(t, server, listenerservertest.DispatchPrincipal, "unchecked")
	if status != http.StatusServiceUnavailable || retry != "1" || !strings.Contains(body, listenerwire.CodeIdentityUnchecked) {
		t.Fatalf("the publish on Dispatch's token while the key set cannot be read: status %d, Retry-After %q, %s; want 503, Retry-After 1, code %s",
			status, retry, body, listenerwire.CodeIdentityUnchecked)
	}
	js, err := testnats.Connect(t, server.NATSURL()).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if stored, err := js.GetLastMsg(bus.Stream, topic); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("the topic holds %v (%v) after a publish that the listener could not check, want nothing", stored, err)
	}
}
